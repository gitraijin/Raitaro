"""The apps that use the Lightning wallet, with real payments: ./test.sh lightning-apps, and
LIGHTNING=cln for Core Lightning. BTCPay is paid and pays, NWC runs, and Ride The
Lightning (Core Lightning) or ThunderHub (lnd) sees the node; then all of it once more
on the other machine, after a planned switch and after a power cut. Needs the internet
for the images."""
import base64, hashlib, http.cookiejar, json, sys, time, urllib.error, urllib.request
from lan import HOST, Lan, Peer
from ours import CLN, KIND, SETUP, address, channel, coins, connect, open_channel
from vm import VM, Web, wait

IMAGE, VIP, passed, began = sys.argv[1], "10.55.0.99", 0, time.time()
APPS = ["btcpay", "nwc", "rtl" if CLN else "thunderhub"]


def check(what, ok, detail=""):
    global passed
    if not ok:
        raise AssertionError(f"{what} {detail}")
    passed += 1
    print(f"ok   {time.time() - began:4.0f}s {what}", flush=True)


lan, peer = Lan(router=True), Peer()
one, two, three = (VM(n, IMAGE, ram=r, lan=lan) for n, r in (("one", 3584), ("two", 3584), ("three", 1024)))
status = lambda vm: json.loads(vm.ssh("raitaro status --json", timeout=15))
member = lambda vm, name: next(m for m in status(vm)["cluster"]["members"] if m["name"] == name)
runs = lambda vm, app: vm.ssh(f"sudo docker ps -q --filter label=com.docker.compose.project=raitaro-{app} --filter status=running | wc -l") != "0"
installed = lambda vm, app: vm.ssh(f"sudo test -f /data/raitaro/apps/{app}/.env && echo yes || echo no") == "yes"
app = lambda vm, args, t=900, **k: vm.ssh(f"sudo raitaro app {args}", timeout=t, **k)


def opens(port, host):
    """Is there an answer from the LAN?"""
    try: urllib.request.urlopen(f"http://{host}:{port}/", timeout=4); return True
    except urllib.error.HTTPError: return True
    except OSError: return False


def btcpay(method, path, body=None, user=True):
    """BTCPay's API at the address of the cluster (or of the node, before)."""
    h = {"Content-Type": "application/json"}
    if user: h["Authorization"] = "token " + btcpay.key if btcpay.key else "Basic " + base64.b64encode(b"shop@example.com:Raitaro-test-1").decode()
    r = urllib.request.Request(f"http://{btcpay.host}:23000/api/v1{path}", method=method, headers=h, data=json.dumps(body).encode() if body is not None else None)
    try:
        with urllib.request.urlopen(r, timeout=60) as a: text = a.read().decode()
    except urllib.error.HTTPError as e:
        raise RuntimeError(f"{method} {path}: {e.code} {e.read().decode()[:400]}")
    return json.loads(text) if text else None


btcpay.key = None


class RTL:
    """A browser at Ride The Lightning: session, CSRF token, login."""
    def __init__(self, host, password):
        self.base, self.jar, self.token = f"http://{host}:8890/rtl", http.cookiejar.CookieJar(), ""
        self.open = urllib.request.build_opener(urllib.request.HTTPCookieProcessor(self.jar)).open
        self.open(self.base + "/", timeout=10).read()
        r = self.call("POST", "/authenticate", {"authenticateWith": "PASSWORD", "authenticationValue": hashlib.sha256(password.encode()).hexdigest()})
        self.token = r["token"]
        self.conf = self.call("GET", "/conf")

    def call(self, method, path, body=None):
        h = {"Content-Type": "application/json", "Authorization": "Bearer " + self.token}
        h |= {"X-XSRF-TOKEN": urllib.request.unquote(c.value) for c in self.jar if c.name == "XSRF-TOKEN"}
        r = urllib.request.Request(self.base + "/api" + path, method=method, headers=h, data=json.dumps(body).encode() if body is not None else None)
        try:
            with self.open(r, timeout=60) as a: return json.loads(a.read())
        except urllib.error.HTTPError as e:
            raise RuntimeError(f"{method} {path}: {e.code} {e.read().decode()[:400]}")


def join_chain(vm):
    """regtest has no way to find nodes."""
    wait("bitcoind", lambda: status(vm)["bitcoin"]["ready"], 120)
    vm.ssh(f"sudo raitaro btc addnode {HOST}:18444 add || true", check=False)
    wait("chain", lambda: status(vm)["bitcoin"]["blocks"] == int(peer.btc("getblockcount")), 60)


def paid_by_stranger(invoice): return peer.ln("payinvoice", "--force", "--json", "--timeout=30s", invoice)["status"] == "SUCCEEDED"


def money(what, vm):
    """Both ways, through every app that can."""
    wait(what + ": the channel is active", lambda: (channel(vm) or {}).get("active"), 180)
    wait(what + ": BTCPay reaches the node", lambda: btcpay("GET", f"/stores/{store}/lightning/BTC/info")["blockHeight"] > 0, 240)
    sale = btcpay("POST", f"/stores/{store}/invoices", {"amount": "0.0001", "currency": "BTC"})["id"]
    bolt11 = wait("the invoice of the shop", lambda: next(m["destination"] for m in btcpay("GET", f"/stores/{store}/invoices/{sale}/payment-methods") if m["paymentMethodId"] == "BTC-LN"), 30)
    check(what + ": a customer pays in the shop", paid_by_stranger(bolt11))
    wait("settled", lambda: btcpay("GET", f"/stores/{store}/invoices/{sale}")["status"] == "Settled", 60)
    check(what + ": BTCPay sees it paid", True)
    out = peer.ln("addinvoice", "--amt=1234")
    r = btcpay("POST", f"/stores/{store}/lightning/BTC/invoices/pay", {"BOLT11": out["payment_request"]})
    check(what + ": BTCPay pays an invoice", peer.ln("lookupinvoice", out["r_hash"])["state"] == "SETTLED", r)
    check(what + ": and sees its payments", any(p["status"] == "Complete" for p in btcpay("GET", f"/stores/{store}/lightning/BTC/payments")))
    check(what + ": NWC runs", runs(vm, "nwc") and "phone" in vm.ssh("sudo raitaro nwc list"))
    log = lambda: vm.ssh("sudo docker logs --tail 30 $(sudo docker ps -q --filter label=com.docker.compose.project=raitaro-nwc) 2>&1", check=False)
    check(what + ": NWC started", "wallet service" in log(), log())
    if CLN:
        rtl = wait("RTL", lambda: RTL(btcpay.host, secret), 180)
        info = wait("RTL's node", lambda: rtl.call("GET", "/cln/getinfo"), 60)
        check(what + ": RTL signs in and sees the node", info["id"] == pubkey, info)
        inv = rtl.call("POST", "/cln/invoices", {"amount_msat": 5000000, "label": f"rtl-{time.time()}", "description": "rtl", "expiry": 3600})
        check(what + ": an invoice made in RTL is paid", paid_by_stranger(inv["bolt11"]))
        out = peer.ln("addinvoice", "--amt=777")
        r = rtl.call("POST", "/cln/payments", {"paymentType": "INVOICE", "bolt11": out["payment_request"], "saveToDB": False})
        check(what + ": RTL pays an invoice", peer.ln("lookupinvoice", out["r_hash"])["state"] == "SETTLED", r)
        check(what + ": RTL lists channels", len(rtl.call("GET", "/cln/channels/listPeerChannels")) == 1)
        try: RTL(btcpay.host, "wrong"); wrong = True
        except RuntimeError: wrong = False
        check(what + ": RTL refuses a wrong password", not wrong)


def runes(vm):
    """What each app may do is what its rune says, whatever the app asks for."""
    ask = lambda name, method, body="{}": vm.ssh("sudo sh -s", stdin=f"""r=$(sed 's/^LIGHTNING_RUNE=//; s/"//g' /data/apps/{name})
python3 - "$r" {method} '{body}' <<'P'
import ssl, sys, urllib.request, urllib.error
q = urllib.request.Request("https://127.0.0.1:3010/v1/" + sys.argv[2], sys.argv[3].encode(), {{"Rune": sys.argv[1], "Content-Type": "application/json"}})
try: print("yes", urllib.request.urlopen(q, context=ssl._create_unverified_context(), timeout=20).status)
except urllib.error.HTTPError as e: print("no", e.code)
P""", check=False)
    for name, may, not_ in (("btcpay/cln/btcpay.rune", "getinfo", "withdraw"), ("rtl/cln/rtl.rune", "listfunds", "exposesecret"), ("rtl/cln/rtl.rune", "getinfo", "createrune")):
        a, b = ask(name, may), ask(name, not_)
        check(f"the rune of {name.split('/')[0]} allows {may}, not {not_}", a.startswith("yes") and b.startswith("no 4"), (a, b))
    check("the runes are root's (NWC's its own)", {vm.ssh(f"sudo stat -c '%U %a' /data/apps/{f}") for f in ("btcpay/cln/btcpay.rune", "rtl/cln/rtl.rune")} <= {"root 640", "root 600", "root 440", "root 400"})


def followed(vm, off=None):
    for a in APPS:
        wait(f"{a} runs on {vm.name}", lambda: runs(vm, a), 180)
        if off: wait(f"{a} is off on {off.name}", lambda: not runs(off, a), 60)


def main():
    global store, secret, pubkey
    for vm in (one, two, three): vm.start()
    for vm in (one, two, three): vm.wait_ssh()
    one.ssh(f"raitaro setup --chain full --network regtest --name one {SETUP}")
    wait("wallet", lambda: status(one)["lightning"]["state"] == "no-wallet", 120)
    join_chain(one)
    web = Web(one)
    code = next(l.split("Code")[1].split()[0] for l in one.ssh("raitaro pair").splitlines() if "Code" in l)
    web.call("POST", "/pair", {"code": code})
    blocked = lambda: {a["id"]: a.get("blocked") or "" for a in web.call("GET", "/apps")[1]}
    b = blocked()
    check("without a wallet the apps say so", all(b[a] == "wallet" for a in APPS), b)
    seed = web.call("POST", "/wallet/seed")[1]
    web.call("POST", "/wallet/confirm", {"words": [seed["words"][i - 1] for i in seed["ask"]]})
    wait("synced", lambda: status(one)["lightning"]["synced"], 120)
    b = blocked()
    check("what fits the other Lightning only is not offered", all(b[a] == "" for a in APPS)
          and (b["thunderhub"], b["lndg"], b["rtl"]) == (("cln", "cln", "") if CLN else ("", "", "lnd")), b)
    wrong = "thunderhub" if CLN else "rtl"
    out = app(one, f"install {wrong} 2>&1", check=False)
    check(f"and cannot be installed ({wrong})", not installed(one, wrong), out)
    peer.btc("sendtoaddress", address(one), 1); peer.mine(3)
    wait("coins", lambda: coins(one) > 0, 120)
    pubkey = status(one)["lightning"]["pubkey"]
    connect(one, peer.pubkey, f"{HOST}:9735")
    open_channel(one, peer.pubkey, 5000000, 1000000)
    wait("funding transaction", lambda: json.loads(peer.btc("getrawmempool")), 60); peer.mine(6)
    wait("channel", lambda: (channel(one) or {}).get("active"), 120)

    for a in APPS: app(one, f"install {a}"); app(one, f"start {a}")
    one.ssh("sudo raitaro nwc new phone --budget 1000")
    check("installed and started", all(runs(one, a) for a in APPS))
    btcpay.host = one.ip
    wait("BTCPay", lambda: opens(23000, one.ip), 300)
    btcpay("POST", "/users", {"email": "shop@example.com", "password": "Raitaro-test-1", "isAdministrator": True}, user=False)
    # BTCPay takes the password at its API for the first five minutes of an account only.
    btcpay.key = btcpay("POST", "/api-keys", {"label": "test", "permissions": ["unrestricted"]})["apiKey"]
    store = btcpay("POST", "/stores", {"name": "Shop"})["id"]
    btcpay("PUT", f"/stores/{store}/payment-methods/BTC-LN", {"enabled": True, "config": {"connectionString": "Internal Node"}})
    if CLN:
        check("RTL is not open to the LAN", not opens(8890, one.ip))
        app(one, "reach rtl lan")
        secret = one.ssh("sudo raitaro secret show rtl-password").split()[-1]
        wait("RTL in the LAN, as chosen", lambda: opens(8890, one.ip), 60)
        runes(one)
    money("single node", one)

    one.ssh("raitaro cluster init")
    wait("active", lambda: status(one)["cluster"]["active"] == "one", 120)
    invite = lambda: next(w for w in one.ssh("raitaro cluster invite").split() if w.count("/") == 2)
    two.ssh(f"raitaro cluster join {invite()} --chain prune --prune-gb 5 --name two")
    wait("two in sync", lambda: member(one, "two")["in_sync"], 180)
    three.ssh(f"raitaro cluster join {invite()} --chain witness --name three")
    wait("three votes", lambda: sum(m["voter"] for m in status(one)["cluster"]["members"]) == 3, 120)
    join_chain(two)
    one.ssh(f"raitaro cluster vip {VIP}")
    wait("the standby has the apps", lambda: all(installed(two, a) for a in APPS), 1200)
    time.sleep(5)
    check("the standby installs them and runs none", not any(runs(two, a) for a in APPS))
    followed(one); btcpay.host = VIP
    money("cluster", one)
    time.sleep(65)  # two rounds of copies

    t = time.time(); one.ssh("raitaro cluster switchover two", timeout=180)
    followed(two, one)
    print(f"     planned switch: {time.time() - t:.0f}s", flush=True)
    check("switch: the shop kept its sales", len(btcpay_when_up()) >= 2)
    money("after a switch", two)

    wait("one in sync", lambda: member(two, "one")["in_sync"], 240)
    time.sleep(65)
    t = time.time(); two.stop()
    wait("one takes over", lambda: status(one)["lightning"]["state"] == "ready", 180)
    followed(one)
    print(f"     power cut: {time.time() - t:.0f}s", flush=True)
    check("power cut: the shop kept its sales", len(btcpay_when_up()) >= 3)
    money("after a power cut", one)
    print(f"\n{passed} checks passed", flush=True)


def btcpay_when_up():
    return wait("BTCPay", lambda: [i for i in btcpay("GET", f"/stores/{store}/invoices") if i["status"] == "Settled"], 300)


try:
    main()
except BaseException:
    for vm in (one, two):
        if vm.proc is None or vm.proc.poll() is not None: continue
        try: print(f"--- {vm.name}\n" + vm.ssh("sudo docker ps -a; for a in " + " ".join(APPS) + "; do for c in $(sudo docker ps -aq --filter label=com.docker.compose.project=raitaro-$a); do echo == $a; sudo docker logs --tail 40 $c 2>&1; done; done; sudo journalctl -u raitarod -u " + KIND + " -n 60 --no-pager -o cat", check=False, timeout=90), flush=True)
        except Exception as e: print(vm.name, e, flush=True)
    raise
finally:
    for vm in (one, two, three): vm.stop()
