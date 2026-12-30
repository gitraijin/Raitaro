"""End-to-end test of an image: ./test.sh. Real boots, regtest coins, and a
short look at the real signet."""
import hashlib, json, os, socket, ssl, subprocess, sys, time
import vm as machines
from ours import CLN, KIND, address, coins
from vm import VM, Web


def wait(what, f, seconds):  # Core Lightning looks for new blocks every 30 seconds only
    return machines.wait(what, f, seconds + 60 if CLN else seconds)


IMAGE = sys.argv[1]
passed = 0
METRIC = "cln" if CLN else "lnd"


def check(what, ok, detail=""):
    global passed
    if not ok:
        raise AssertionError(f"{what} {detail}")
    passed += 1
    print(f"ok   {what}", flush=True)


def scan(vm, name):
    """Read the QR code off a photo of the screen, like a phone does."""
    r = subprocess.run(["zbarimg", "-q", "--raw", str(vm.screenshot(name))], capture_output=True, text=True)
    return r.stdout.strip()


def btc(vm, args): return vm.ssh(f"sudo raitaro btc {args}")
def ln(vm, args): return json.loads(vm.ssh(f"sudo raitaro ln {args}"))
def failed(vm): return vm.ssh("systemctl list-units --failed --plain --no-legend")


def lnd_network(vm, access):
    # Lightning on the network (Phase C review): alias apart from the
    # name, announced addresses, REST beyond loopback for the tailnet only.
    vm.ssh("raitaro use alias RaijinHub")
    vm.ssh("raitaro use external-ip 203.0.113.56:9735,[2001:db8::1]:9735")
    vm.ssh("raitaro use lnd-rest tailnet")
    vm.ssh("raitaro use min-channel 500k")
    vm.ssh("raitaro use keysend on")
    info = lambda: ln(vm, "getinfo")
    # The browser was signed out above (unpair); ask over ssh.
    nstatus = lambda: json.loads(vm.ssh("raitaro status --json"))
    wait("lnd back with alias and addresses", lambda: nstatus()["lightning"]["state"] == "ready"
         and info()["alias"] == "RaijinHub" and len(info().get("uris") or []) == 3, 180)
    check("lnd: alias and announced addresses", "@203.0.113.56:9735" in " ".join(info()["uris"]), info())
    onion = vm.ssh("sudo cat /var/lib/tor/lnd-p2p/hostname")
    check("lnd: its onion address is announced", f"@{onion}:9735" in " ".join(info()["uris"]), (onion, info()["uris"]))
    dbg = vm.ssh("sudo raitaro ln getdebuginfo")
    check("lnd: keysend, AMP and the gossip ban threshold are loaded",
          all(f'"{k}": "{v}"' in dbg for k, v in [("accept-keysend", "true"), ("accept-amp", "true"), ("gossip.ban-threshold", "10000")]),
          [l for l in dbg.splitlines() if "keysend" in l or "accept-amp" in l or "ban-threshold" in l])
    check("lnd: min-channel reaches lnd.conf", "minchansize=500000" in vm.ssh("sudo grep minchansize /data/lnd/lnd.conf", check=False))
    conn = vm.ssh("sudo raitaro connect invoice 2>/dev/null", check=False)
    check("connect: an lndconnect link over Tor for the invoice macaroon",
          any(l.startswith("tor:     lndconnect://") and ".onion:8080?macaroon=" in l for l in conn.splitlines()), conn[:200])
    check("connect: refuses an unknown macaroon", "no such macaroon" in vm.ssh("sudo raitaro connect ../x 2>&1", check=False))
    conn = vm.ssh("sudo raitaro connect --host 100.64.0.88 invoice 2>/dev/null", check=False)
    check("connect --host: the address goes into the tailnet link",
          all(not l.startswith("tailnet:") or l.startswith("tailnet: lndconnect://100.64.0.88:8080?cert=") for l in conn.splitlines())
          and "--host" in vm.ssh("sudo raitaro connect --host 'a b' 2>&1", check=False), conn[:120])
    check("lnd: the image's defaults are loaded (wumbo, taproot, random coins, 3 pending, invoice gc, wtclient, 2-year cert)",
          all(f'"{k}": "{v}"' in dbg for k, v in [("protocol.wumbo-channels", "true"), ("protocol.simple-taproot-chans", "true"),
              ("coin-selection-strategy", "random"), ("maxpendingchannels", "3"), ("gc-canceled-invoices-on-startup", "true"),
              ("gc-canceled-invoices-on-the-fly", "true"), ("wtclient.active", "true"), ("tlscertduration", "17520h0m0s")]),
          [l for l in dbg.splitlines() if any(k in l for k in ("wumbo", "taproot", "coin-selection", "maxpending", "gc-canceled", "wtclient.active", "tlscertduration"))])
    check("lnd: the watchtower client answers", "towers" in vm.ssh("sudo raitaro ln wtclient towers", check=False))
    check("watchtower: tor is refused", "tailnet and lan only" in vm.ssh("raitaro use watchtower tor 2>&1", check=False))
    vm.ssh("raitaro use watchtower tailnet")
    # lnd answers tower info once unlocked, but listens only after its chain sync
    tower = lambda: [l.split()[3] for l in vm.ssh("sudo ss -Htln", check=False).splitlines()
                     if l.split()[3].endswith(":9911") and not l.split()[3].startswith(("127.", "[::1]"))]
    check("watchtower: lnd runs the tower on 9911",
          bool(wait("tower on 9911", tower, 180)) and '"pubkey"' in vm.ssh("sudo raitaro ln tower info", check=False),
          (tower(), vm.ssh("sudo ss -Htln | grep 9911", check=False)))
    check("firewall: the watchtower open to the tailnet only",
          bool(wait("9911 rule", lambda: 'iifname "tailscale0" tcp dport 9911 accept' in access()
                    and "private4 tcp dport 9911" not in access(), 30)), access())
    vm.ssh("raitaro use watchtower off")
    wait("lnd back without its watchtower", lambda: nstatus()["lightning"]["state"] == "ready"
         and not tower(), 180)
    check("wallet channel-backup writes the backup", int(vm.ssh("sudo raitaro wallet channel-backup | wc -c")) > 0)
    check("lnd: REST listens beyond loopback", "0.0.0.0:8080" in vm.ssh("sudo ss -Htln"))
    check("firewall: lnd REST open to the tailnet only",
          bool(wait("8080 rule", lambda: 'iifname "tailscale0" tcp dport 8080 accept comment "lnd rest"' in access()
                    and "private4 tcp dport 8080" not in access(), 30)), access())
    vm.ssh("raitaro use lnd-rest off")
    wait("REST back on loopback", lambda: "127.0.0.1:8080" in vm.ssh("sudo ss -Htln", check=False)
         and "dport 8080" not in access(), 180)
    check("lnd-rest off: loopback again, rule gone", True)


def cln_network(vm, access):
    """The same for Core Lightning, with what it knows of it."""
    vm.ssh("raitaro use alias RaijinHub")
    vm.ssh("raitaro use external-ip 203.0.113.56:9735,[2001:db8::1]:9735")
    vm.ssh("raitaro use min-channel 500k")
    vm.ssh("raitaro use keysend on")
    info = lambda: ln(vm, "getinfo")
    conf = lambda: ln(vm, "listconfigs")["configs"]
    nstatus = lambda: json.loads(vm.ssh("raitaro status --json"))
    wait("back with alias and addresses", lambda: nstatus()["lightning"]["state"] == "ready"
         and info()["alias"] == "RaijinHub" and len(info()["address"]) == 3 and conf()["min-capacity-sat"]["value_int"] == 500000, 180)
    said = [f"{a['address']}:{a['port']}" for a in info()["address"]]
    onion = vm.ssh("sudo cat /var/lib/tor/lnd-p2p/hostname")
    check("cln: alias and announced addresses, the onion one too", "203.0.113.56:9735" in said and f"{onion}:9735" in said, (onion, said))
    check("cln: min-channel arrives", True)
    plugins = lambda: [p["name"].rsplit("/", 1)[-1] for p in ln(vm, "plugin list")["plugins"] if p["active"]]
    on = plugins()
    check("cln: keysend is on, what would load programs or ask the internet is not", "keysend" in on
          and not {"cln-grpc", "recklessrpc", "cln-currencyrate", "wss-proxy"} & set(on), on)
    vm.ssh("raitaro use keysend off")
    wait("keysend off", lambda: nstatus()["lightning"]["state"] == "ready" and "keysend" not in plugins(), 180)
    check("cln: keysend off", True)
    for what in ("lnd-rest tailnet", "watchtower tailnet"):
        out = vm.ssh(f"raitaro use {what} 2>&1; echo rc=$?", check=False)
        check(f"cln: {what.split()[0]} is lnd's", "rc=0" not in out, out)
    listens = vm.ssh("sudo ss -Htln | awk '{print $4}'").split()
    check("wallet channel-backup writes the backup", int(vm.ssh("sudo raitaro wallet channel-backup | wc -c")) > 0)
    check("cln: its REST listens on this machine only", [l for l in listens if l.endswith(":3010")] == ["127.0.0.1:3010"], listens)


def regtest():
    vm = VM("regtest", IMAGE).start()
    try:
        vm.wait_ssh()
        check("first boot: no failed units", not failed(vm), failed(vm))
        parts = vm.ssh("lsblk -rno PARTLABEL /dev/vda").split()
        check("partitions: two system slots, state, data", parts.count("_empty") == 2 and {"raitaro-var", "raitaro-data"} <= set(parts), parts)
        check("system is read-only and verified", "verity" in vm.ssh("lsblk -rno TYPE,FSTYPE,MOUNTPOINTS /dev/mapper/root; sudo dmsetup table root")
              and vm.ssh("sudo touch /usr/x 2>&1", check=False).endswith("Read-only file system"))
        check("boots one UKI", vm.ssh("sudo ls /boot/EFI/Linux").endswith(".efi") and "initrd=" not in vm.ssh("cat /proc/cmdline"), vm.ssh("cat /proc/cmdline"))
        check("image ships no ssh host key", vm.ssh("ls /etc/ssh/ssh_host_* 2>/dev/null; true") == "")
        check("the ports of our programs are not given to others", "32838" in vm.ssh("cat /proc/sys/net/ipv4/ip_local_reserved_ports"))
        check("no database before setup", "inactive" in vm.ssh("systemctl is-active raitaro-postgres", check=False))
        # The product image limits the raitaro login's sudo to what an admin
        # needs (journalctl, systemctl status|restart for the Raitaro units,
        # reboot, poweroff). Test builds add full rights on top, through
        # sudoers.d/raitaro-test; the product image does not have that file.
        rules = vm.ssh("cat /etc/sudoers.d/raitaro")
        test_build = vm.ssh("test -e /etc/sudoers.d/raitaro-test && echo yes", check=False) == "yes"
        check("sudo is limited to what an admin needs",
              "NOPASSWD: ALL" not in rules and "journalctl" in rules and "/usr/bin/raitaro *" in rules
              and "rc=0" in vm.ssh("sudo -n journalctl -n1 >/dev/null; echo rc=$?", check=False)
              and ("rc=0" in vm.ssh("sudo -n true; echo rc=$?", check=False)) == test_build)

        url = wait("QR code on the screen", lambda: scan(vm, "qr"), 30)
        check("QR code can be scanned", url.startswith("https://10.0.2.15/#"), url)
        code = url.split("#")[1]
        web = Web(vm)
        check("strangers see nothing", web.call("GET", "/hello")[1] == {"product": "raitaro", "configured": False, "paired": False}
              and web.call("GET", "/status")[0] == 401 and web.call("POST", "/setup", {"chain": "full"})[0] == 401)
        fp = json.loads(vm.ssh("raitaro status --json"))["fingerprint"].replace(":", "").lower()
        check("fingerprint is the certificate's", hashlib.sha256(web.cert).hexdigest() == fp)
        check("wrong code is refused", web.call("POST", "/pair", {"code": "AAAAAAAA"})[0] == 400)
        time.sleep(1.1)
        check("pairing with the QR code", web.call("POST", "/pair", {"code": code})[0] == 200 and web.call("GET", "/status")[0] == 200)
        time.sleep(1.1)
        check("a code works once", Web(vm).call("POST", "/pair", {"code": code})[0] == 400)

        check("mainnet is refused", web.call("POST", "/setup", {"chain": "full", "network": "mainnet"})[0] == 400)
        r = web.call("POST", "/setup", {"name": "Test 1", "chain": "prune", "prune_gb": 5, "network": "regtest", "lightning": KIND})
        check("setup from the browser", r[0] == 200, r)
        check("setup works once", web.call("POST", "/setup", {"chain": "full", "network": "regtest"})[0] == 400)
        status = lambda: web.call("GET", "/status")[1]
        t = time.time()
        wait("Lightning asks for a wallet", lambda: status()["lightning"]["state"] == "no-wallet", 120)
        check(f"services up ({time.time() - t:.0f}s)", True)
        seed = web.call("POST", "/wallet/seed")[1]
        check("wrong seed words are refused", web.call("POST", "/wallet/confirm", {"words": ["x", "y", "z"]})[0] == 400)
        r = web.call("POST", "/wallet/confirm", {"words": [seed["words"][i - 1] for i in seed["ask"]]})
        check("wallet created", r[0] == 200, r)
        # The choices: defaults fit the chain, a change follows the same rules,
        # and the wallet fixes the lightning one.
        st = status()["setup"]
        check("the choices are recorded",
              st["bitcoin"] == "core-32" and st["lightning"] == KIND and st["electrum"] == "none", st)
        check("a prune node gets no Electrum server of its own",
              web.call("POST", "/use", {"what": "electrum", "value": "fulcrum"})[0] == 400)
        check("an external Electrum server fits",
              web.call("POST", "/use", {"what": "electrum", "value": "external"})[0] == 200)
        check("the command line changes a choice too, with its limits",
              "is now core-31" in (out := vm.ssh("raitaro use bitcoin core-31")) and "data format" in out, out)
        check("the lightning choice is made with the wallet",
              web.call("POST", "/use", {"what": "lightning", "value": "lnd" if CLN else "cln"})[0] == 400)
        # Through stdin: sudo logs its arguments.
        hits = vm.ssh("sudo grep -rlaFf - /data /var 2>/dev/null; true", stdin=" ".join(seed["words"][:4]) + "\n")
        if CLN:  # it keeps its words in the file of the key
            check("the words are in the key file only, and that is closed", hits == "/data/cln/regtest/hsm_secret"
                  and vm.ssh(f"sudo stat -c '%U %a' {hits}") == "cln 400", hits)
        else:
            check("the seed is not on the disk", hits == "", hits)
        btc(vm, "generatetoaddress 1 bcrt1qw508d6qejxtdg4y5r3zarvary0c5xw7kygt080")
        wait("lnd ready", lambda: status()["lightning"]["state"] == "ready" and status()["lightning"]["synced"], 120)
        btc(vm, f"generatetoaddress 101 {address(vm)}")
        balance = lambda: coins(vm)
        # All 102 blocks: what is seen of them later would change the balance.
        wait("coins", lambda: ln(vm, "getinfo")["blockheight" if CLN else "block_height"] == 102 and balance() > 0, 60)
        check("the wallet receives coins", True)
        files = vm.ssh(f"sudo find /data/{KIND} -name '*.db' -o -name '*.sqlite*'")
        check("the state is in Postgres, not in files", int(vm.ssh(
            f"cd / && sudo -u postgres psql -h /run/raitaro-pg -XAtc \"select count(*) from pg_tables where schemaname='public'\" {KIND}")) > 5
            and files == "", files)
        check("bitcoind prunes", status()["bitcoin"]["pruned"])
        check("ssh, web and lightning are open", sorted(set(vm.ssh(
            "sudo ss -Htln | awk '{print $4}' | grep -vE '^(127\\.|\\[::1\\]|\\[fe80|10\\.0\\.2\\.15.*:5355)' | sed 's/.*://'").split())) in (["22", "443", "9735"], ["22", "443", "5355", "9735"]),
            vm.ssh("sudo ss -Htln"))

        before = (status()["lightning"]["pubkey"], balance(), vm.ssh("cat /etc/machine-id; cat /var/lib/raitaro/ssh/ssh_host_ed25519_key.pub"))
        now = lambda: (status()["lightning"]["pubkey"], balance(), vm.ssh("cat /etc/machine-id; cat /var/lib/raitaro/ssh/ssh_host_ed25519_key.pub"))
        def same():
            # Core Lightning reads the last blocks again at every start; until then its newest coins do not count.
            if CLN: wait("all blocks read", lambda: ln(vm, "getinfo")["blockheight"] == 102, 60)
            if (n := now()) != before: print("     before:", before, "\n     now:", n, flush=True)
            return n == before

        check("free blocks go back to the disk every week", vm.ssh("systemctl is-active fstrim.timer", check=False) == "active")
        vm.ssh("sudo systemctl start fstrim.service")
        out = vm.ssh("sudo journalctl -b -u fstrim.service -o cat --no-pager")
        check("trimming reaches /data", "/data: " in out and "trimmed" in out, out)
        vm.ssh("sudo systemctl kill -s KILL raitaro-postgres")
        time.sleep(1)
        check("Lightning stops when the database dies", vm.ssh(f"systemctl is-active {KIND}", check=False) != "active")
        wait("recovery", lambda: status()["lightning"]["state"] == "ready", 120)
        check("recovers from a database crash", same())

        vm.reboot()
        wait("after reboot", lambda: status()["lightning"]["state"] == "ready", 120)
        check("reboot: same wallet, identity and session", same())
        check("reboot: no failed units", not failed(vm), failed(vm))
        vm.screenshot("running")

        vm.stop(); vm.start()
        wait("after power cut", lambda: status()["lightning"]["state"] == "ready", 180)
        check("power cut: same wallet and identity", same())
        check("power cut: no failed units", not failed(vm), failed(vm))

        vm.keys("c")
        url = wait("QR code for another device", lambda: scan(vm, "qr2"), 15)
        check("another device can pair", Web(vm).call("POST", "/pair", {"code": url.split("#")[1]})[0] == 200)
        vm.ssh("raitaro unpair")
        check("unpair signs everybody out", web.call("GET", "/status")[0] == 401)

        # Apps and the firewall around them (Claude's review, 2026-12-19):
        # the ports from point 1, the root-owned configuration from point 2
        # and the Docker data root from point 3, plus one app end to end.
        rules = vm.ssh("sudo nft list ruleset")
        check("firewall: the Tailscale app port is open", "udp dport 41641 accept" in rules, rules)
        check("firewall: ssh and web stay open to private networks",
              "ip saddr @private4 tcp dport { 22, 443 } accept" in rules, rules)
        check("docker keeps its data on /data, not on the 4 GB /var",
              "/data/docker" in vm.ssh("sudo docker info 2>/dev/null | grep -i 'docker root dir'"))

        vm.ssh("sudo raitaro app install fulcrum")
        check("an app cannot replace its own configuration",
              "Permission denied" in vm.ssh("sudo -u fulcrum ls /data/raitaro/apps/fulcrum 2>&1", check=False))
        vm.ssh("sudo raitaro app start fulcrum")
        serves = lambda: "50001" in vm.ssh("sudo ss -Htl", check=False)
        wait("fulcrum serves", serves, 300)
        check("fulcrum: installed, started, serves", True)
        vm.ssh("sudo raitaro app restart fulcrum")
        wait("fulcrum serves after a restart", serves, 120)
        check("fulcrum: survives a restart", True)
        vm.ssh("sudo raitaro app stop fulcrum")
        check("fulcrum: stops", not serves())
        access = lambda: vm.ssh("sudo nft list chain inet raitaro access")
        check("firewall: an installed app's ports open by zone",
              bool(wait("access chain", lambda: 'iifname "tailscale0" tcp dport 50001 accept' in access(), 30)), access())
        check("firewall: lan access leaves out the tailnet and the cluster link",
              'iifname != { "tailscale0", "wg-raitaro" } ip saddr @private4 tcp dport 50001 accept' in access(), access())
        vm.ssh("sudo nft flush chain inet raitaro access")
        check("firewall: the access chain comes back after a flush",
              bool(wait("access chain refilled", lambda: "dport 50001" in access(), 90)), access())

        (cln_network if CLN else lnd_network)(vm, access)
        check("no failed units after the changes", not failed(vm), failed(vm))

        # The monitoring app: both exporters answer, their ports open to the
        # tailnet; without a Loki URL Alloy does not run.
        vm.ssh("sudo raitaro app install monitoring")
        vm.ssh("sudo raitaro app start monitoring")
        # No curl in the image: plain HTTP over bash's /dev/tcp.
        get = "exec 3<>/dev/tcp/127.0.0.1/{0}; printf 'GET /metrics HTTP/1.0\\r\\n\\r\\n' >&3; cat <&3"
        metrics = lambda port, word: word in vm.ssh(f'bash -c "{get.format(port)}"', check=False)
        check("monitoring: node-exporter serves",
              bool(wait("node-exporter", lambda: metrics(9100, "node_filesystem_avail_bytes"), 300)))
        check("monitoring: process-exporter serves",
              bool(wait("process-exporter", lambda: metrics(9256, 'namedprocess_namegroup_num_procs{groupname="bitcoind"}'), 120)))
        def soon(f, seconds):
            try:
                return bool(wait("condition", f, seconds))
            except TimeoutError:
                return False
        # raitarod's own metrics ride on node-exporter (textfile collector),
        # with the names the RaijinHub dashboards and alerts use.
        check("monitoring: bitcoind and Lightning metrics from raitarod",
              soon(lambda: metrics(9100, "raitaro_bitcoind_up 1") and metrics(9100, f"raitaro_{METRIC}_up 1"), 120)
              and (CLN or metrics(9100, 'raitaro_lnd_channels{state="active"}')),
              vm.ssh("sudo ls -la /run/raitaro-metrics; sudo head -c 600 /run/raitaro-metrics/raitaro.prom; "
                     "sudo journalctl -u raitarod --no-pager | grep -i metrics | tail -3", check=False))
        # This node is a prune node with an external Electrum server: Fulcrum's
        # ports are open, so its counters exist, but no server of its own is asked.
        check("monitoring: container state for the ContainerNotRunning alert",
              soon(lambda: metrics(9100, 'docker_container_running{name="raitaro-monitoring-node-exporter-1"} 1'), 90))
        check("monitoring: connection counters per app and zone",
              metrics(9100, 'raitaro_fulcrum_connections_total{via="lan"}') and metrics(9100, 'raitaro_fulcrum_connections_total{via="onion"}')
              and not metrics(9100, "raitaro_fulcrum_clients"),
              vm.ssh("sudo nft list counters table inet raitaro", check=False))
        check("monitoring: no alloy without a Loki URL",
              "alloy" not in vm.ssh("sudo docker ps --format '{{.Names}}'", check=False))
        check("firewall: exporter ports open to the tailnet",
              bool(wait("9100 rule", lambda: "dport 9100" in access() and "dport 9256" in access(), 30)), access())
        vm.ssh("sudo raitaro app stop monitoring")

        # BlindBit: built from its pinned commit, reads blocks over bitcoind's
        # REST, serves 7000 to the tailnet.
        check("bitcoind REST answers", '"chain":"regtest"' in vm.ssh(
            "bash -c \"exec 3<>/dev/tcp/127.0.0.1/8332; printf 'GET /rest/chaininfo.json HTTP/1.0\\\\r\\\\n\\\\r\\\\n' >&3; cat <&3\"").replace(" ", ""))
        vm.ssh("sudo raitaro app install blindbit", timeout=900)
        vm.ssh("sudo raitaro app start blindbit")
        check("blindbit: built, started, serves",
              bool(wait("blindbit on 7000", lambda: ":7000" in vm.ssh("sudo ss -Htln", check=False), 300)))
        check("firewall: blindbit open to the tailnet only",
              bool(wait("7000 rule", lambda: 'iifname "tailscale0" tcp dport 7000 accept' in access()
                        and "private4 tcp dport 7000" not in access(), 30)), access())
        vm.ssh("sudo raitaro app stop blindbit")

        # An app that follows Lightning (ThunderHub, Ride The Lightning) is restarted
        # when it comes back, so it subscribes to its events again.
        hub = "rtl" if CLN else "thunderhub"
        name = f"raitaro-{hub}-{hub}-1"
        vm.ssh(f"sudo raitaro app install {hub}", timeout=300)
        vm.ssh(f"sudo raitaro app start {hub}", timeout=600)
        started = lambda: vm.ssh("sudo docker inspect -f '{{.State.StartedAt}}' " + name)
        wait(f"{hub} runs", lambda: "running" in vm.ssh("sudo docker inspect -f '{{.State.Status}}' " + name, check=False), 120)
        time.sleep(15)  # raitarod has seen it active by now
        before = started()
        vm.ssh(f"sudo systemctl restart {KIND}")
        check(f"follows {KIND}: {hub} restarts once it is back", bool(wait(f"{hub} restarted", lambda: started() != before, 180)))
        # 443 passes thunderhub.raijinhub.com on to ThunderHub's Caddy only
        # from the tailnet (its 8443 is tailnet only): from the LAN the name
        # gets the node's own web app. The way through is tested in
        # node/internal/server/sni_test.go.
        def served_cn(name):
            ctx = ssl.create_default_context()
            ctx.check_hostname, ctx.verify_mode = False, ssl.CERT_NONE
            with socket.create_connection(("127.0.0.1", vm.web_port), timeout=10) as raw:
                with ctx.wrap_socket(raw, server_hostname=name) as t:
                    der = t.getpeercert(binary_form=True)
            return subprocess.run(["openssl", "x509", "-inform", "DER", "-noout", "-subject"], input=der, capture_output=True).stdout.decode()
        check("443: thunderhub.raijinhub.com from the LAN stays with the web app", "Raitaro node" in served_cn("thunderhub.raijinhub.com"),
              served_cn("thunderhub.raijinhub.com"))
        vm.ssh(f"sudo raitaro app stop {hub}")

        # Tailscale: kernel networking on the fixed port (point 1). The dummy
        # key cannot join a tailnet, but tailscaled still starts in kernel
        # mode: it creates tailscale0 and binds 41641 before the login fails,
        # and the container then restarts -- which is fine for a test.
        vm.ssh("echo tskey-auth-dummy | sudo raitaro secret set tailscale-auth-key")
        check("secrets: set as root-only file", vm.ssh("sudo stat -c '%U %a' /data/raitaro/secrets/tailscale-auth-key") == "root 600")
        check("secrets: only the handed-in ones can be set",
              "takes" in vm.ssh("echo x | sudo raitaro secret set lnd-wallet-password 2>&1", check=False))
        check("secrets: no reading the node's own", "takes" in vm.ssh("sudo raitaro secret show bitcoin-rpc 2>&1", check=False))
        vm.ssh("sudo raitaro app install tailscale")
        vm.ssh("sudo raitaro app start tailscale")
        # It is up only for a moment before each restart, and Docker waits longer
        # and longer in between: look closely, and at both in the same moment.
        kernel_net = lambda: "both" in vm.ssh("for i in $(seq 40); do ip -br a | grep -q tailscale0 && sudo ss -uln | grep -q 41641 && echo both && break; sleep .2; done", check=False)
        check("tailscale: kernel networking (tailscale0) on the fixed port 41641",
              bool(wait("tailscale0 and 41641", kernel_net, 180)), vm.ssh("sudo docker logs --tail 20 raitaro-tailscale 2>&1", check=False))
        vm.ssh("sudo raitaro app restart tailscale")
        check("tailscale: the container comes back",
              "tailscale" in vm.ssh("sudo docker ps -a --format '{{.Names}}'", check=False))
        vm.ssh("sudo raitaro app stop tailscale")
        check("tailscale: stops",
              "tailscale" not in vm.ssh("sudo docker ps -a --format '{{.Names}}'", check=False))
    except BaseException:
        dump(vm)
        raise
    finally:
        vm.stop()


def signet():
    """A full node, set up with the keyboard, on the real signet."""
    vm = VM("signet", IMAGE, ssh=2223, web=4444).start()
    try:
        vm.wait_ssh()
        wait("console", lambda: scan(vm, "setup"), 30)
        vm.keys("s"); time.sleep(2)
        vm.keys("keyboard\n"); time.sleep(1)
        vm.keys("full\n")
        for answer in ("cln" if CLN else "", "", "", "", ""):  # lightning; electrum server, bitcoin node, disk encryption, counting: the defaults
            time.sleep(1)
            vm.keys(answer + "\n")
        status = lambda: json.loads(vm.ssh("raitaro status --json"))
        wait("setup", lambda: status()["configured"], 20)
        check("setup with the keyboard",
              status()["setup"] == {"name": "keyboard", "network": "signet", "chain": "full", "prune_gb": 0,
                                    "bitcoin": "core-32", "lightning": KIND, "electrum": "fulcrum"},
              status()["setup"])
        wait("signet peers and headers", lambda: status()["bitcoin"]["peers"] > 0 and status()["bitcoin"]["headers"] > 1000, 300)
        check("signet sync runs", True)
        wait("tor", lambda: "Bootstrapped 100%" in vm.ssh("sudo journalctl -b -u tor@default --no-pager"), 180)
        check("tor is connected", True)
        check("signet: Lightning asks for a wallet", bool(wait("Lightning", lambda: status()["lightning"]["state"] == "no-wallet", 120)))
        check("txindex is on", "txindex" in btc(vm, "getindexinfo"))
        vm.keys("b"); time.sleep(4)
        vm.screenshot("syncing")
    except BaseException:
        dump(vm)
        raise
    finally:
        vm.stop()


def dump(vm):
    try:
        vm.screenshot("failure")
        print(vm.ssh("raitaro status --json; systemctl --failed --no-pager; sudo journalctl -b -p warning --no-pager | tail -30; "
                     "sudo journalctl -b -u raitarod -u lnd -u cln -u bitcoind -u raitaro-postgres --no-pager | tail -60", check=False))
    except Exception as e:
        print("no details:", e)


# Two machines that do not need each other: test.sh runs them side by side.
for part in os.environ.get("PART", "regtest signet").split():
    {"regtest": regtest, "signet": signet}[part]()
print(f"\n{passed} checks passed")
