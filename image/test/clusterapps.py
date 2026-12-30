"""Apps in a cluster: ./test.sh cluster-apps. A full node, a prune node and a
witness; an app of the image that moves with Lightning (NWC), an added one
(examples/blockclock) and one with a copy on each machine (monitoring).

What must never happen: an app that follows the active machine runs on two, its
data is lost in a planned switch, an added app gets out of its box, a witness
decides what the others run. Needs the internet for the images."""
import base64, json, re, ssl, subprocess, sys, time, urllib.request
from lan import HOST, Lan
from ours import SETUP
from vm import VM, Web, sh, wait

IMAGE, VIP, passed = sys.argv[1], "10.55.0.99", 0


def check(what, ok, detail=""):
    global passed
    if not ok:
        raise AssertionError(f"{what} {detail}")
    passed += 1
    print(f"ok   {time.time() - began:4.0f}s {what}", flush=True)


began = time.time()
lan = Lan(router=True)
one, two, three = (VM(n, IMAGE, ram=r, lan=lan) for n, r in (("one", 3072), ("two", 3072), ("three", 1024)))
status = lambda vm: json.loads(vm.ssh("raitaro status --json", timeout=15))
member = lambda vm, name: next(m for m in status(vm)["cluster"]["members"] if m["name"] == name)
runs = lambda vm, app: vm.ssh(f"sudo docker ps -q --filter label=com.docker.compose.project=raitaro-{app} --filter status=running | wc -l") != "0"
installed = lambda vm, app: vm.ssh(f"sudo test -f /data/raitaro/apps/{app}/.env && echo yes || echo no") == "yes"
looks = lambda vm: int(vm.ssh("sudo cat /data/apps/blockclock/data/looks"))
app = lambda vm, args, t=600, **k: vm.ssh(f"sudo raitaro app {args}", timeout=t, **k)


def page(host):
    with urllib.request.urlopen(f"http://{host}:3399/", timeout=4) as r:
        return r.read().decode()


def lnd_ready(vm, seconds=150):
    wait(f"lnd on {vm.name}", lambda: status(vm)["lightning"]["state"] == "ready", seconds)


def followed(vm, off=None):
    """Both following apps run on vm and nowhere else."""
    for a in ("nwc", "blockclock"):
        wait(f"{a} runs on {vm.name}", lambda: runs(vm, a), 60)
        if off: wait(f"{a} is off on {off.name}", lambda: not runs(off, a), 30)


def main():
    for vm in (one, two, three): vm.start()
    for vm in (one, two, three): vm.wait_ssh()
    one.ssh(f"raitaro setup --chain full --network regtest --name one {SETUP}")
    wait("wallet", lambda: status(one)["lightning"]["state"] == "no-wallet", 120)
    web = Web(one)
    code = next(l.split("Code")[1].split()[0] for l in one.ssh("raitaro pair").splitlines() if "Code" in l)
    web.call("POST", "/pair", {"code": code})
    seed = web.call("POST", "/wallet/seed")[1]
    web.call("POST", "/wallet/confirm", {"words": [seed["words"][i - 1] for i in seed["ask"]]})
    one.ssh("sudo raitaro btc generatetoaddress 1 bcrt1qw508d6qejxtdg4y5r3zarvary0c5xw7kygt080")
    lnd_ready(one)

    # Somebody else's app on a single node.
    package = subprocess.run(["tar", "cz", "-C", "/work/examples", "blockclock"], capture_output=True, check=True).stdout
    one.ssh("base64 -d > /tmp/p.tgz", stdin=base64.b64encode(package).decode())
    try: refused = web.call("POST", "/packages", {"data": base64.b64encode(package).decode()})[0] >= 400
    except json.JSONDecodeError: refused = True  # a plain 404 page
    check("a browser cannot add an app", refused and "blockclock" not in app(one, "list"))
    out = app(one, "add /tmp/p.tgz")
    check("an app is added, and says what it may do", "read the chain" in out, out)
    bad = one.ssh("mkdir -p /tmp/bad/x && tar xzf /tmp/p.tgz -C /tmp/bad && cd /tmp/bad/blockclock && sed -i 's/^  web:/&\\n    privileged: true/' compose.yml && raitaro app check . 2>&1", check=False)
    check("a package that wants more is refused", "privileged" in bad and "valid package" not in bad, bad)
    listed = next(a for a in web.call("GET", "/apps")[1] if a["id"] == "blockclock")
    check("the browser sees it", listed["added"] and listed["needs"] == ["bitcoind"] and not listed.get("open"), listed)
    check("installed from the browser", web.call("POST", "/apps/blockclock/install", {})[0] == 200)
    wait("block clock", lambda: ">1<" in page(one.ip), 120)
    check("it reads the chain and its page answers in the LAN", True)
    app(one, "install nwc"); app(one, "start nwc", check=False)
    wait("nwc", lambda: runs(one, "nwc"), 60); time.sleep(4)
    check("NWC runs without a certificate being pushed", "Up" in one.ssh("sudo docker ps --filter name=raitaro-nwc --format '{{.Status}}'"))

    # What the box keeps in.
    def inside(command):
        return one.ssh(f"sudo docker exec raitaro-blockclock-clock-1 sh -c '{command}' 2>&1", check=False)
    gw = re.search(r"http://([\d.]+):8332", one.ssh("sudo cat /data/raitaro/apps/blockclock/compose.json"))[1]
    tries = " ".join(f"{h}:{p}" for h, p in [(gw, 22), (gw, 443), (gw, 8080), (gw, 9050), (one.ip, 22), (one.ip, 443), (one.ip, 8332), (one.ip, 7447), (two.ip, 22), (HOST, 53), ("1.1.1.1", 443)])
    got = inside(f"for t in {tries}; do nc -z -w 2 ${{t%:*}} ${{t#*:}} && echo open $t; done; nc -z -w 2 {gw} 8332 && echo granted")
    check("from inside: only what was granted", got.split() == ["granted"], got)
    call = lambda method: inside(f'wget -qO- --post-data "{{\\"method\\":\\"{method}\\"}}" http://{gw}:8332/ || echo refused')
    check("bitcoind answers harmless calls only", "result" in call("getblockcount") and "refused" in call("stop") and "refused" in call("getpeerinfo"), call("stop"))
    check("no privileges", "0000000000000000" in inside("grep CapEff /proc/self/status") and "1" in inside("grep NoNewPrivs /proc/self/status"))

    # From one machine to three. The apps come along.
    one.ssh("raitaro cluster init")
    wait("active", lambda: status(one)["cluster"]["active"] == "one", 120)
    invite = lambda: next(w for w in one.ssh("raitaro cluster invite").split() if w.count("/") == 2)
    two.ssh(f"raitaro cluster join {invite()} --chain prune --prune-gb 5 --name two")
    wait("two in sync", lambda: member(one, "two")["in_sync"], 180)
    three.ssh(f"raitaro cluster join {invite()} --chain witness --name three")
    wait("three votes", lambda: sum(m["voter"] for m in status(one)["cluster"]["members"]) == 3, 120)
    lnd_ready(one)
    one.ssh(f"raitaro cluster vip {VIP}")
    wait("the standby has both apps", lambda: installed(two, "nwc") and installed(two, "blockclock"), 900)
    check("the standby installs what follows, the added app too", True)
    time.sleep(5)
    check("and does not run it", not runs(two, "nwc") and not runs(two, "blockclock"))
    followed(one)
    one.ssh("sudo raitaro nwc new phone --budget 1000")
    links = lambda vm: vm.ssh("sudo find /data/apps/nwc/state -type f -exec cat {} + | sha256sum")
    wait("the standby has a copy", lambda: looks(two) > 0 and links(one) == links(two), 90)
    check("the data is copied", two.ssh("sudo stat -c %u:%a /data/apps/blockclock/data") == one.ssh("sudo stat -c %u:%a /data/apps/blockclock/data"))
    wait("the address of the cluster", lambda: ">1<" in page(VIP), 30)
    check("the app answers at the virtual IP", True)

    # One with its own data on each, chosen by hand.
    app(two, "install monitoring")
    check("installed where it was asked for", runs(two, "monitoring") and not installed(one, "monitoring"))
    app(one, "place monitoring one two")
    wait("monitoring on both", lambda: runs(one, "monitoring") and runs(two, "monitoring"), 120)
    check("and on a second machine", True)
    out = app(one, "place fulcrum two 2>&1", check=False) + app(one, "place nwc one 2>&1", check=False)
    check("Lightning apps stay with Lightning", "active machine" in out, out)

    # An app of the image that was set up by an older Raitaro.
    mark = lambda vm: vm.ssh("sudo cat /data/raitaro/apps/nwc/image", check=False)
    new = mark(one)
    for vm in (one, two): vm.ssh("echo 'older 0.0.1' | sudo tee /data/raitaro/apps/nwc/image")
    app(one, "update nwc")
    wait("both have the newer one", lambda: new and mark(one) == new == mark(two), 240)
    wait("nwc runs", lambda: runs(one, "nwc"), 60)
    check("an update of an app reaches every machine that has it, and it runs on one", not runs(two, "nwc"))

    # A planned switch loses nothing.
    before = looks(one); wallet = links(one)
    t = time.time(); one.ssh("raitaro cluster switchover two", timeout=180)
    lnd_ready(two); followed(two, one)
    print(f"     planned switch with apps: {time.time() - t:.0f}s", flush=True)
    check("switch: the app goes on where it was", looks(two) >= before, f"{before} {looks(two)}")
    check("switch: NWC keeps its connections", links(two) == wallet or "phone" in two.ssh("sudo raitaro nwc list"))
    wait("page", lambda: ">" in page(VIP), 30)
    check("switch: same address", True)

    # A witness that writes what it likes.
    key = three.ssh("sudo sh -c '. /data/etcd/etcd.env; echo $ETCD_LISTEN_CLIENT_URLS'")
    b64 = lambda s: base64.b64encode(s.encode()).decode()
    forged = json.dumps({"id": "nwc", "mode": "on", "on": [1, 2], "rev": 9999999999999, "mac": "00"})
    put = lambda path, body: three.ssh(f"sudo python3 -c 'import sys,urllib.request as u; print(u.urlopen(u.Request(sys.argv[1], sys.stdin.read().encode())).status)' {key}{path} 2>&1 || true", stdin=json.dumps(body), check=False)
    if "200" in put("/v3/kv/put", {"key": b64("/raitaro/apps/nwc"), "value": b64(forged)}):
        put("/v3/kv/deleterange", {"key": b64("/raitaro/apps/blockclock")})
        time.sleep(12)
        check("a forged and a deleted record change nothing", not runs(one, "nwc") and runs(two, "nwc") and runs(two, "blockclock") and not runs(one, "blockclock"))
    else:
        print("SKIP the witness has no tool to write to etcd", flush=True)

    # Power cut on the active machine.
    wait("one in sync", lambda: member(two, "one")["in_sync"], 180)
    time.sleep(35)  # one round of copies
    # In the middle of a copy: that must not hold up the machine that takes over.
    two.ssh("sudo dd if=/dev/urandom of=/data/apps/blockclock/data/big bs=1M count=1500 status=none", timeout=120)
    end = time.time() + 90
    while one.ssh("sudo du -sm /data/apps/.copy-blockclock 2>/dev/null | cut -f1", check=False) in ("", "0", "1"):
        if time.time() > end: raise TimeoutError("no copy came under way")
        time.sleep(.2)
    before = looks(two); t = time.time(); two.stop()
    lnd_ready(one); followed(one)
    print(f"     power cut with apps: {time.time() - t:.0f}s, block clock {before} -> {looks(one)}", flush=True)
    check("power cut: at most the last copy is missing", looks(one) >= before - 40)
    check("power cut: NWC keeps its connections", "phone" in one.ssh("sudo raitaro nwc list"))
    two.start(); two.wait_ssh()
    wait("two is back", lambda: member(one, "two")["in_sync"], 240)
    followed(one, two)
    check("the old machine does not run them a second time", not runs(two, "nwc") and not runs(two, "blockclock"))

    # Another place: the data comes along, the old machine stops first.
    before = looks(one)
    app(one, "place blockclock two")
    wait("it runs on two", lambda: runs(two, "blockclock"), 60)
    check("another machine: the data came along", looks(two) >= before and not installed(one, "blockclock"), f"{before} {looks(two)}")
    before = looks(two)
    app(two, "place blockclock follow")
    followed(one, two)
    check("back to the active machine, with its data", looks(one) >= before, f"{before} {looks(one)}")
    wait("two has a copy again", lambda: installed(two, "blockclock") and looks(two) >= before, 90)
    check("and the other one is a standby again", True)
    record = lambda vm: json.loads(vm.ssh("sudo cat /data/raitaro/placements/blockclock.json"))["placement"]
    check("nothing is left to fetch", "from" not in record(one) and "from" not in record(two))

    # Who can reach it.
    rules = lambda vm: vm.ssh("sudo nft list chain inet raitaro access")
    lan_open = lambda vm, port: any(f"dport {port} accept" in l and "private4" in l for l in rules(vm).splitlines())
    check("open to the LAN as its app.yml says, NWC is not", lan_open(one, 3399) and not lan_open(one, 7447), rules(one))
    app(one, "reach blockclock tailnet"); app(one, "reach nwc lan")
    wait("closed on both", lambda: not lan_open(one, 3399) and not lan_open(two, 3399) and lan_open(one, 7447) and lan_open(two, 7447), 30)
    check("the choice counts on every machine", True)
    app(one, "reach blockclock lan"); app(one, "reach nwc tailnet")
    wait("as before", lambda: lan_open(two, 3399) and not lan_open(two, 7447), 30)

    # A name of its own.
    host = lambda vm: vm.ssh("sudo jq -r .relay_url /data/apps/nwc/config.json; sudo openssl x509 -in /data/apps/nwc/tls/fullchain.pem -noout -ext subjectAltName")
    check("without a name NWC goes by the address of the cluster", f"wss://{VIP}:7447" in host(one) and VIP in host(one).split("\n", 1)[1], host(one))
    app(one, "name nwc nwc.example.com")
    wait("the new name is on both", lambda: all("wss://nwc.example.com:7447" in host(vm) and "DNS:nwc.example.com" in host(vm) for vm in (one, two)), 120)
    wait("NWC runs under it", lambda: runs(one, "nwc") and not runs(two, "nwc"), 60)
    check("NWC has a name of its own, on both machines", True)

    app(one, "stop blockclock")
    check("stopped everywhere", not runs(one, "blockclock") and not runs(two, "blockclock"))
    app(one, "start blockclock")
    app(two, "remove blockclock")
    wait("removed on both", lambda: not installed(one, "blockclock") and not installed(two, "blockclock"), 60)
    check("removed everywhere, the data stays", looks(one) > 0 and looks(two) > 0)
    app(one, "drop blockclock")
    check("out of the store everywhere", "blockclock" not in app(one, "list") + app(two, "list"))
    print(f"\n{passed} checks passed", flush=True)


try:
    main()
except BaseException:
    for vm in (one, two):
        try: print(f"--- {vm.name}\n" + vm.ssh("sudo raitaro app status nwc; sudo raitaro app status blockclock; sudo docker ps -a; sudo journalctl -u raitarod -n 40 --no-pager -o cat", check=False), flush=True)
        except Exception as e: print(vm.name, e, flush=True)
    raise
finally:
    for vm in (one, two, three): vm.stop()
