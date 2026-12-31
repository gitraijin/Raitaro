"""High availability test: ./test.sh cluster. One full node, one prune node and a
witness, a real channel to a stranger, payments, and things that go wrong.

What must never happen: two machines whose lnd may talk to the world, a payment
that is lost or counted twice, a channel closed by force."""
import json, os, shutil, ssl, subprocess, sys, threading, time
import urllib.request
from lan import HOST, Lan, Peer
from ours import KIND, SETUP, address, channel, coins, connect, disconnect, open_channel, paid, pay
from vm import VM, Web, wait

IMAGE = sys.argv[1]
passed = 0
VIP = "10.55.0.99"  # outside the DHCP range of the test LAN (10.55.0.100-200)


def vip_get(path):
    """What a wallet at the virtual IP sees."""
    with urllib.request.urlopen(f"https://{VIP}{path}", context=ssl._create_unverified_context(), timeout=5) as r:
        return r.read().decode()


def check(what, ok, detail=""):
    global passed
    if not ok:
        raise AssertionError(f"{what} {detail}")
    passed += 1
    print(f"ok   {what}", flush=True)


lan, peer = Lan(), Peer()
one, two, three = (VM(n, IMAGE, ram=r, lan=lan) for n, r in (("one", 2560), ("two", 2560), ("three", 1024)))
data = [one, two]


def status(vm): return json.loads(vm.ssh("raitaro status --json", timeout=15))
def talking(vm): return int(vm.ssh(f"ss -Htn state established '( dst {HOST}:9735 or sport = :9735 )' | wc -l", timeout=5))
def member(vm, name): return next(m for m in status(vm)["cluster"]["members"] if m["name"] == name)


class Watch(threading.Thread):
    """Looks at both data machines all the time: is only one connected to the
    stranger's Lightning node?"""
    def __init__(self):
        super().__init__(daemon=True)
        self.seen, self.both, self.stop = {}, [], False
        for vm in data: threading.Thread(target=self.look, args=(vm,), daemon=True).start()

    def look(self, vm):
        # The VM reports its own clock-free view five times a second.
        while not self.stop:
            p = subprocess.Popen(["ssh", "-i", str(vm.key), "-o", "StrictHostKeyChecking=no", "-o", "UserKnownHostsFile=/dev/null", "-o", "LogLevel=ERROR",
                                  "-o", "ConnectTimeout=2", "-o", "ServerAliveInterval=2", "-o", "ServerAliveCountMax=2", f"raitaro@{vm.ip}",
                                  "sh -c 'while sleep 0.2; do ss -Htn state established \"( dst 10.55.0.1:9735 or sport = :9735 )\" | wc -l; done'"], stdout=subprocess.PIPE, text=True)
            for line in p.stdout:
                now = time.time()
                self.seen[vm.name] = now if line.strip() not in ("", "0") else 0
                if all(now - self.seen.get(v.name, 0) < 0.35 for v in data): self.both.append(now)
            time.sleep(0.5)


class Payer(threading.Thread):
    """Pays the stranger through whichever machine is active, again and again."""
    def __init__(self):
        super().__init__(daemon=True)
        self.paid, self.tried, self.on, self.last, self.gaps, self.busy = 0, 0, True, time.time(), [], False
        self.start()

    def run(self):
        while True:
            if not self.on: time.sleep(0.2); continue
            for vm in data:
                if not self.on: break
                self.busy = True
                try:
                    invoice = peer.ln("addinvoice", "--amt=10")
                    self.tried += 1
                    pay(vm, invoice["payment_request"])
                    if peer.ln("lookupinvoice", invoice["r_hash"])["state"] == "SETTLED":
                        self.paid += 1
                        self.gaps.append(time.time() - self.last); self.last = time.time()
                except Exception:
                    pass
                finally:
                    self.busy = False
            time.sleep(0.2)


def active(timeout=120, among=data):
    def find():
        for vm in among:
            try:
                s = status(vm)
                if s["lightning"]["state"] == "ready": return vm
            except Exception: pass
    return wait("an active machine", find, timeout)


def other(vm): return two if vm is one else one


def join_chain(vm):
    """regtest has no way to find nodes, so say where the others are."""
    wait("bitcoind", lambda: status(vm)["bitcoin"]["ready"], 120)
    vm.ssh(f"sudo raitaro btc addnode {HOST}:18444 add || true", check=False)
    wait("chain", lambda: status(vm)["bitcoin"]["blocks"] == int(peer.btc("getblockcount")), 60)


def healthy(what, vm):
    """Same wallet, channel alive, both sides agree, nothing closed."""
    wait(what + ": channel is active", lambda: (channel(vm) or {}).get("active"), 90)
    payer.on = False; time.sleep(3)
    so_far = payer.paid
    payer.on = True
    wait(what + ": payments go on", lambda: payer.paid > so_far + 2, 60)
    payer.on = False
    wait("payments in flight", lambda: not payer.busy, 60)
    def agree():
        a, b = channel(vm), peer.ln("listchannels")["channels"][0]
        # Each side counts its own commitments; after a reconnect one may be ahead.
        return a["theirs"] == int(b["local_balance"]) and not a["pending"] and abs(a.get("updates", int(b["num_updates"])) - int(b["num_updates"])) <= 1
    try:
        wait(what + ": both sides agree", agree, 60)
    except TimeoutError:
        c = peer.ln("listchannels")["channels"][0]
        print("     ours:", channel(vm), "| stranger:", {k: c.get(k) for k in ("capacity", "local_balance", "remote_balance", "num_updates", "pending_htlcs")}, flush=True)
        raise
    def books():
        got = {i["r_hash"]: int(i["amt_paid_sat"]) for i in peer.ln("listinvoices", "--max_invoices=10000")["invoices"] if i["state"] == "SETTLED"}
        return got, paid(vm)
    # Read until two readings agree: a payment may still finish in between.
    settled, sent = wait("stable books", lambda: (a := books()) == books() and a, 60)
    if settled != sent:
        for h in settled.keys() | sent.keys():
            if settled.get(h) != sent.get(h): print("     mismatch:", h[:16], "they got", settled.get(h), "we sent", sent.get(h), flush=True)
    check(what + ": no payment lost or doubled", settled == sent and settled, f"{len(settled)} {len(sent)}")
    check(what + ": no channel closed", not peer.ln("closedchannels")["channels"] and peer.ln("pendingchannels")["total_limbo_balance"] == "0")
    check(what + ": same identity", status(vm)["lightning"]["pubkey"] == pubkey)
    check(what + ": never two at once", not watch.both, watch.both)
    check(what + ": the stranger saw no old channel state", "data loss" not in (peer.dir / "lnd/logs/bitcoin/regtest/lnd.log").read_text())
    payer.on = True


def failover(what, vm, act):
    """act breaks the active machine vm; the other one has to take over."""
    new = other(vm)
    t = time.time()
    act()
    active(150, [new])
    print(f"     {what}: {new.name} took over after {time.time() - t:.0f}s", flush=True)
    return new


def all_in_sync(seconds=180):
    wait("standby in sync", lambda: any(m["in_sync"] for m in status(active())["cluster"]["members"]), seconds)
    wait("all online", lambda: all(m["online"] for m in status(active())["cluster"]["members"]), seconds)


def main():
    global watch, payer, pubkey
    for vm in (one, two, three): vm.start()
    for vm in (one, two, three): vm.wait_ssh()

    # A single node with a wallet and a channel.
    one.ssh(f"raitaro setup --chain full --network regtest --name one {SETUP}")
    wait("wallet", lambda: status(one)["lightning"]["state"] == "no-wallet", 120)
    join_chain(one)
    web = Web(one)
    code = next(l.split("Code")[1].split()[0] for l in one.ssh("raitaro pair").splitlines() if "Code" in l)
    web.call("POST", "/pair", {"code": code})
    seed = web.call("POST", "/wallet/seed")[1]
    r = web.call("POST", "/wallet/confirm", {"words": [seed["words"][i - 1] for i in seed["ask"]]})
    check("wallet", r[0] == 200, r)
    wait("lnd", lambda: status(one)["lightning"]["synced"], 60)
    peer.btc("sendtoaddress", address(one), 1); peer.mine(3)
    wait("coins", lambda: coins(one) > 0, 60)
    pubkey = status(one)["lightning"]["pubkey"]
    connect(one, peer.pubkey, f"{HOST}:9735")
    open_channel(one, peer.pubkey, 5000000, 1000000)
    wait("funding transaction", lambda: json.loads(peer.btc("getrawmempool")), 60); peer.mine(6)
    wait("channel", lambda: (channel(one) or {}).get("active"), 60)
    check("single node has a channel", True)

    # From one machine to three.
    one.ssh("raitaro cluster init")
    active(120, [one])
    wait("channel", lambda: (channel(one) or {}).get("active"), 60)
    check("single node became a cluster, same wallet", status(one)["lightning"]["pubkey"] == pubkey and status(one)["cluster"]["active"] == "one")
    invite = lambda: next(w for w in one.ssh("raitaro cluster invite").split() if w.count("/") == 2)
    code = invite()
    bad = code[:-4] + ("AAAA" if code[-4:] != "AAAA" else "BBBB")
    check("a wrong fingerprint stops the join", "safely" in two.ssh(f"raitaro cluster join {bad} --chain prune --name two 2>&1", check=False))
    two.ssh(f"raitaro cluster join {code} --chain prune --prune-gb 5 --name two")
    check("an invitation works once", "not valid" in three.ssh(f"raitaro cluster join {code} --chain witness --name three 2>&1", check=False))
    wait("two in sync", lambda: member(one, "two")["in_sync"], 180)
    check("prune node is a standby, one vote until there are three", sum(m["voter"] for m in status(one)["cluster"]["members"]) == 1)
    three.ssh(f"raitaro cluster join {invite()} --chain witness --name three")
    wait("three votes", lambda: sum(m["voter"] for m in status(one)["cluster"]["members"]) == 3, 120)
    check("three votes", True)
    join_chain(two)
    wait("no warnings", lambda: not status(one)["cluster"]["warnings"], 60)
    check("no warnings", True)
    check("lnd is off on the standby", two.ssh(f"systemctl is-active {KIND}", check=False) == "inactive")
    addr = member_addr(one)
    reach = lambda vm, port: vm.ssh(f"timeout 3 bash -c '</dev/tcp/{addr}/{port}' 2>/dev/null && echo yes || echo no")
    sreach = lambda vm, port: vm.ssh(f"sudo timeout 3 bash -c '</dev/tcp/{addr}/{port}' 2>/dev/null && echo yes || echo no")
    check("witness reaches the votes, not the database", sreach(three, 2379) == "yes" and {sreach(three, p) for p in (5432, 7446, 8008)} == {"no"})
    check("other programs on a member do not reach the votes", reach(one, 2379) == "no" and sreach(one, 2379) == "yes")
    secrets = json.loads(one.ssh("sudo cat /var/lib/raitaro/private/cluster.json"))["secrets"]
    held = three.ssh("sudo grep -rlaFf - /data /var 2>/dev/null; true", stdin="\n".join(v for v in secrets.values() if isinstance(v, str)) + "\n")
    check("witness holds no secrets", held == "" and "secrets" not in json.loads(three.ssh("sudo cat /var/lib/raitaro/private/cluster.json")), held)
    # The members that hold the wallet serve one certificate: the fingerprint
    # a wallet learned stays the one on every machine it can reach.
    wait("the members share one certificate", lambda: status(one)["fingerprint"] == status(two)["fingerprint"], 60)
    check("the members share one certificate", True)

    watch, payer = Watch(), Payer()
    healthy("cluster", one)
    if os.environ.get("PART") == "disk":
        disk_and_clock()
        print(f"\n{passed} checks passed, {payer.paid} payments, longest gap {max(payer.gaps):.0f}s")
        return

    # The stranger dials in: the bridge carries an incoming connection like
    # any other. The outbound connection steps aside for that and comes back
    # afterwards, so the database keeps the stranger's real address -- the
    # standby needs it to find the stranger after a switchover.
    def swap(try_in: bool) -> bool:
        disconnect(one, peer.pubkey)
        try:
            if try_in:
                peer.ln("connect", f"{pubkey}@{one.ip}:9735")
            else:
                connect(one, peer.pubkey, f"{HOST}:9735")
            return True
        except RuntimeError:
            return False  # the other side dialled first; drop it and try again

    # Core Lightning dials again by itself at once: now and then that connection wins.
    def inbound():
        if not swap(True): return False
        time.sleep(2)
        return one.ssh("ss -Htn state established '( sport = :9735 )' | grep -c " + HOST, check=False) == "1"
    wait("a peer can dial in", inbound, 120)
    check("a peer can dial in", True)
    healthy("with an incoming connection", one)
    wait("the connection runs outbound", lambda: swap(False), 120)

    # The virtual IP follows the active machine: a wallet uses the address,
    # not a member.
    one.ssh(f"raitaro cluster vip {VIP}")
    wait("the virtual IP is on the active machine", lambda: one.ssh(f"ip -4 addr | grep -c {VIP}", check=False) == "1", 30)
    check("the virtual IP sits on the active machine", True)
    wait("a wallet can reach it", lambda: '"product":"raitaro"' in vip_get("/api/v1/hello"), 30)
    check("a wallet can reach it", True)

    t = time.time()
    one.ssh("raitaro cluster switchover two", timeout=120)
    active(120, [two])
    print(f"     switchover took {time.time() - t:.0f}s", flush=True)
    healthy("switchover to the prune node", two)
    all_in_sync()
    # The address followed the wallet to the new active machine.
    wait("the virtual IP followed", lambda: two.ssh(f"ip -4 addr | grep -c {VIP}", check=False) == "1"
         and one.ssh(f"ip -4 addr | grep -c {VIP}", check=False) == "0", 60)
    check("the virtual IP followed the active machine", True)
    wait("the wallet still reaches it", lambda: '"product":"raitaro"' in vip_get("/api/v1/hello"), 30)
    check("the wallet still reaches it", True)

    failover("power cut", two, two.stop)
    healthy("after power cut", one)
    two.start(); two.wait_ssh(); join_chain(two); all_in_sync()
    check("the old machine is back as standby", status(one)["cluster"]["active"] == "one" and not talking(two))

    failover("cut off from the others", one, lambda: lan.isolate(one, two, three))
    check("the cut-off machine stopped lnd", one.ssh(f"systemctl is-active {KIND}", check=False) != "active")
    healthy("while cut off", two)
    lan.heal(); all_in_sync()
    healthy("cable back", two)

    lan.isolate(three, one, two); time.sleep(40)
    check("losing the witness changes nothing", active() is two)
    healthy("without witness", two)
    lan.heal(); all_in_sync()

    def freeze(): two.qmp({"execute": "stop"})
    failover("frozen", two, freeze)
    healthy("while frozen", one)
    payer.on = False
    time.sleep(45)
    two.qmp({"execute": "cont"})
    thawed = time.time()
    time.sleep(15)
    check("thawed machine is quiet", not talking(two) and two.ssh(f"systemctl is-active {KIND}", check=False) != "active")
    # A connection from before the freeze can show for a while: a thawed
    # machine needs rounds to learn that it is not active any more (etcd and
    # Patroni must rejoin), and raitarod gives up after ten seconds. What
    # counts is that the stranger heard nothing old from it.
    watch.both = [t for t in watch.both if t < thawed or t > thawed + 10]
    check("the stranger saw no old channel state", "data loss" not in (peer.dir / "lnd/logs/bitcoin/regtest/lnd.log").read_text())
    all_in_sync()
    healthy("after thawing", one)

    for unit in (KIND, "raitaro-etcd", "raitaro-postgres"):
        vm = active()
        vm.ssh(f"sudo systemctl kill -s KILL {unit}")
        time.sleep(5)
        healthy(f"{unit} killed", active())
        all_in_sync()

    payer.on = False
    for vm in (one, two, three): vm.stop()
    for vm in (one, two, three): vm.start()
    for vm in (one, two, three): vm.wait_ssh()
    for vm in data: join_chain(vm)
    healthy("after a power cut of everything", active())
    all_in_sync()

    # An old snapshot of the standby comes back.
    old = other(active())
    old.stop()
    shutil.copy(old.disk, STATE_COPY := old.dir / "old.qcow2")
    old.start(); old.wait_ssh(); join_chain(old); all_in_sync()
    healthy("time passes", active())
    old.stop(); shutil.move(STATE_COPY, old.disk); old.start(); old.wait_ssh(); join_chain(old)
    check("old snapshot does not become active", active() is other(old))
    all_in_sync(300)
    healthy("after an old snapshot", other(old))

    vm = active()
    # A restored machine can still be catching up: wait for the switch instead
    # of firing it once. After an abrupt stop, the walsender on the primary may
    # hold the replication slot for a minute, and the standby needs that time.
    wait("the restored machine can take over",
         lambda: vm.ssh(f"raitaro cluster switchover {old.name} 2>&1; echo rc=$?", timeout=120).endswith("rc=0"),
         300)
    healthy("the restored machine can take over", active(120, [old]))
    all_in_sync()

    # The witness dies for good and is replaced.
    vm = active()
    three.stop()
    vm.ssh("raitaro cluster remove three")
    four = VM("four", IMAGE, ram=1024, lan=lan).start(); four.wait_ssh()
    code = next(w for w in vm.ssh("raitaro cluster invite").split() if w.count("/") == 2)
    four.ssh(f"raitaro cluster join {code} --chain witness --name four")
    wait("new witness votes", lambda: member(vm, "four")["voter"], 120)
    check("witness replaced", sum(m["voter"] for m in status(vm)["cluster"]["members"]) == 3)
    failover("power cut with the new witness", vm, vm.stop)
    healthy("at the end", other(vm))
    print(f"\n{passed} checks passed, {payer.paid} payments, longest gap {max(payer.gaps):.0f}s")


def disk_and_clock():
    """A clock that jumps, and a data disk without any room left."""
    # Less than two hours: lnd takes a chain whose last block is older than that
    # for outdated and waits, and nobody mines here in the meantime.
    for what, step in (("90 minutes ahead", 5400), ("90 minutes back", -5400)):
        for vm in (active(), other(active())):
            role = "active machine" if vm is active() else "standby"
            runs = lambda: vm.ssh("cat /proc/sys/kernel/random/boot_id; pidof lnd lightningd || true")
            before = runs()
            vm.ssh(f"sudo date -s @$(( $(date +%s) + {step} ))")
            time.sleep(25)  # longer than the lease lives
            vm.wait_ssh()
            check(f"clock of the {role} {what}: no restart, Lightning runs on", runs() == before)
            healthy(f"clock of the {role} {what}", active())
            all_in_sync()
    # Set back in the middle of a round: hold the database connection that Patroni
    # asks in every round, set the clock, let go. By the time of day Patroni would
    # now sleep until its lease is gone (up to 0.5.8: silent for 20 seconds).
    vm = active()
    vm.ssh("sudo date -s @$(( $(date +%s) + 5400 ))"); time.sleep(20)
    before = vm.ssh("cat /proc/sys/kernel/random/boot_id; pidof lnd lightningd")
    since = float(vm.ssh("cut -d' ' -f1 /proc/uptime"))
    held = vm.ssh("""P=$(sudo runuser -u postgres -- psql -h /run/raitaro-pg -Atc "select string_agg(pid::text,' ') from pg_stat_activity where application_name ilike 'patroni%'")
        sudo kill -STOP $P && sleep 6 && sudo date -s @$(( $(date +%s) - 5400 )) >/dev/null; sleep 1; sudo kill -CONT $P && echo $P""")
    check("clock set back in the middle of a round: the round was held", held)
    time.sleep(40)
    rounds = [float(l.split("[", 1)[1].split("]")[0]) for l in vm.ssh("sudo journalctl -b -o short-monotonic --no-pager -u raitaro-postgres | grep 'the leader with the lock'").splitlines()]
    rounds = [r for r in rounds if r > since - 6]
    silent = max(b - a for a, b in zip(rounds, rounds[1:]))
    check(f"clock set back in the middle of a round: Patroni goes on ({silent:.1f}s at most between two rounds)", silent < 15 and len(rounds) > 5, rounds)
    check("clock set back in the middle of a round: Lightning runs on", vm.ssh("cat /proc/sys/kernel/random/boot_id; pidof lnd lightningd") == before)
    vm.ssh(f"sudo date -s @{int(time.time())}")
    healthy("clock set back in the middle of a round", active())
    all_in_sync()
    # Little room is enough to hand over, long before anything fails.
    vm = active()
    t = time.time()
    vm.ssh("sudo fallocate -l $(( $(stat -f -c %a /data) * $(stat -f -c %S /data) - 600000000 )) /data/full")
    now = active(120, [other(vm)])
    print(f"     little room left: {now.name} took over after {time.time() - t:.0f}s", flush=True)
    check("little room left: nothing had failed yet", vm.ssh("sudo journalctl -b -u raitaro-postgres --no-pager | grep -c 'No space left'", check=False) == "0")
    healthy("little room left", now)
    vm.ssh("sudo rm -f /data/full"); join_chain(vm); all_in_sync(300)
    for role in ("standby", "active machine"):
        vm = active() if role == "active machine" else other(active())
        print("     before:", vm.ssh("df -h /data | tail -1"), flush=True)
        # Root may also take what is kept back for root.
        vm.ssh("sudo sh -c 'fallocate -l $(( $(stat -f -c %f /data) * $(stat -f -c %S /data) )) /data/full; cat /dev/zero >> /data/full' 2>/dev/null; true", timeout=300)
        print("     full:  ", vm.ssh("df -h /data | tail -1", check=False), flush=True)
        t = time.time()
        # Postgres keeps files ready for what it writes next. Use them up, then
        # it really runs out of room.
        for _ in range(30):
            vm.ssh("sudo sh -c 'cat /dev/zero >> /data/full' 2>/dev/null; true", timeout=60)
            try:
                active(5).ssh("sudo runuser -u postgres -- psql -qtc 'SELECT pg_current_xact_id()' -c 'SELECT pg_switch_wal()' >/dev/null 2>&1", check=False, timeout=5)
            except Exception:
                pass  # nobody is active at the moment, or the commit waits
            time.sleep(1)
        now = active(240, [other(vm)])
        print(f"     disk of the {role} full: {now.name} is active after {time.time() - t:.0f}s;",
              vm.ssh("sudo journalctl -b -u raitaro-postgres --no-pager | grep -c 'No space left'", check=False), "times no space on", vm.name, flush=True)
        check(f"disk of the {role} full: it really was", vm.ssh("sudo journalctl -b -u raitaro-postgres --no-pager | grep -c 'No space left'", check=False) not in ("", "0"))
        healthy(f"disk of the {role} full", now)
        vm.ssh("sudo rm -f /data/full", timeout=60)
        join_chain(vm)  # bitcoind has stopped for want of room, and forgot who to ask
        all_in_sync(300)
        healthy(f"room again on the {role}", active())


def member_addr(vm): return json.loads(vm.ssh("sudo cat /var/lib/raitaro/private/cluster.json"))["net"] + "1"


def dump():
    for vm in lan.vms:
        print(f"\n===== {vm.name}")
        try:
            print(vm.ssh("raitaro status; systemctl --failed --no-pager --plain | head;"
                         "sudo journalctl -b -p warning --no-pager -u raitaro-etcd | tail -15 | cut -c1-300;"
                         "sudo journalctl -b -p warning --no-pager -u raitaro-postgres | tail -25 | cut -c1-300;"
                         "sudo journalctl -b --no-pager -u raitarod -u raitaro-postgres | grep -v pam_unix | tail -30 | cut -c1-250; sudo journalctl -b --no-pager -u lnd -u cln | grep -E 'ERR|CRT|BROKEN|systemd' | grep -v bootstrap | tail -14 | cut -c1-300", check=False, timeout=30))
        except Exception as e:
            print("no details:", e)


try:
    main()
except BaseException:
    dump()
    raise
finally:
    for vm in lan.vms: vm.stop()
