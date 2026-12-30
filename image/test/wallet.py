"""The Bitcoin and Lightning windows against a real lnd: ./test.sh wallet. One node, a
stranger with coins and a channel, and every action of the desktop, the wrong ones too.
RAITARO_BIN=DIR puts raitarod and raitaro from there over those of the image."""
import base64, json, os, pathlib, sys, time
from lan import HOST, Lan, Peer
from ours import CLN, KIND, SETUP
import vm as machines
from vm import VM, Web

IMAGE = sys.argv[1]


def wait(what, f, seconds):  # Core Lightning looks for new blocks every 30 seconds only
    return machines.wait(what, f, seconds + 60 if CLN else seconds)


# Parts that do not need each other; test.sh runs them side by side. All without PART.
PARTS = os.environ.get("PART", "fund limit pay restore").split()
passed = 0


def check(what, ok, detail=""):
    global passed
    if not ok:
        raise AssertionError(f"{what} {detail}")
    passed += 1
    print(f"ok   {what}", flush=True)


lan, peer = Lan(), Peer()
one = VM("one", IMAGE, ram=2560, lan=lan)
status = lambda: json.loads(one.ssh("raitaro status --json"))


def fresh(vm):
    if d := os.environ.get("RAITARO_BIN"):
        for name in ("raitarod", "raitaro"):
            vm.ssh(f"base64 -d > /tmp/{name} && chmod 755 /tmp/{name} && sudo mv /tmp/{name} /var/{name} && sudo mount --bind /var/{name} /usr/bin/{name}",
                    stdin=base64.b64encode(pathlib.Path(d, name).read_bytes()).decode())
        vm.ssh("sudo systemctl restart raitarod")
        wait("raitarod", lambda: vm.ssh("raitaro status --json"), 30)


def main():
    one.start(); one.wait_ssh()
    fresh(one)
    one.ssh(f"raitaro setup --chain full --network regtest --name one {SETUP}")
    wait("wallet", lambda: status()["lightning"]["state"] == "no-wallet", 120)
    def join():
        one.ssh(f"sudo raitaro btc addnode {HOST}:18444 add || true", check=False)
        wait("chain", lambda: status()["bitcoin"]["blocks"] == int(peer.btc("getblockcount")), 60)
    early = CLN and "restore" in PARTS  # there the wallet is made before the blocks are there
    if not early: join()
    web = Web(one)

    def pair():
        code = next(l.split("Code")[1].split()[0] for l in one.ssh("raitaro pair").splitlines() if "Code" in l)
        return web.call("POST", "/pair", {"code": code})
    pair()
    do = lambda action, **body: web.call("POST", "/lightning/" + action, body)

    def good(action, **body):
        code, answer = do(action, **body)
        if code != 200: raise AssertionError(f"{action}: {code} {answer}")
        return answer
    seed = web.call("POST", "/wallet/seed")[1]
    web.call("POST", "/wallet/confirm", {"words": [seed["words"][i - 1] for i in seed["ask"]]})
    if early:
        wait("it waits", lambda: status()["lightning"]["state"] == "chain", 30)
        time.sleep(15)
        check("a new wallet waits for the blocks", one.ssh("systemctl is-active cln", check=False) == "inactive")
        join()
    wait("lnd", lambda: status()["lightning"]["synced"], 60)
    if early:
        first = int(one.ssh("sudo runuser -u postgres -- psql -h /run/raitaro-pg -XAtq -d cln -c 'SELECT min(height) FROM blocks'"))
        check("and does not go through the old ones", first > int(peer.btc("getblockcount")) - 32, first)  # it goes back 30 on a test network
    view = lambda: good("view")
    v = view()
    check("an empty wallet is an empty list, not nothing", v["channels"] == [] and v["history"] == [] and v["chain"] == 0, v)

    c = web.call("GET", "/chain")[1]
    top = int(peer.btc("getblockcount"))
    check("the six newest blocks, the newest first", [b["height"] for b in c["blocks"]] == list(range(top, top - 6, -1)) and c["height"] == top and c["blocks"][0]["reward"] > 0, c)
    check("strangers see nothing of it", Web(one).call("POST", "/lightning/view", {})[0] == 401 and Web(one).call("GET", "/chain")[0] == 401)

    relayed = lambda: json.loads(peer.btc("getrawmempool"))
    if "fund" in PARTS:
        # A channel paid for by another wallet, as with a hardware wallet: this node has nothing.
        def signed(to, sat, sign=True, final=False, version=2):  # the format of the PSBT: 0 or 2
            made = json.loads(peer.btc("walletcreatefundedpsbt", "[]", json.dumps([{to: f"{sat / 1e8:.8f}"}]), 0, json.dumps({"fee_rate": 2}), "true", 2, version))["psbt"]
            return json.loads(peer.btc("walletprocesspsbt", made, "true", "ALL", "true", "true" if final else "false"))["psbt"] if sign else made
        to_peer = f"{peer.pubkey}@{HOST}:9735"
        check("no payout to an address of another network", do("fund", peer=to_peer, amount=3_000_000, address="bc1qw508d6qejxtdg4y5r3zarvary0c5xw7kv8f3t4")[0] == 400)
        cold = peer.btc("getnewaddress")
        r = do("fund", peer=to_peer, amount=3_000_000, address=cold)
        check("without a reserve it says so before anybody signs", r[0] == 400 and "small reserve" in r[1]["error"], r)
        peer.btc("sendtoaddress", good("address")["Address"], 0.001); wait("relayed", relayed, 30); peer.mine(1)
        wait("reserve", lambda: view()["chain"] == 100_000, 30)
        f = good("fund", peer=to_peer, amount=3_000_000, address=cold)
        check("it names an address and waits", f["address"].startswith("bcrt1") and f["amount"] == 3_000_000 and view()["funding"]["id"] == f["id"], f)
        no = lambda text, psbt, **more: (r := do("funded", **{"hash": f["id"], "psbt": psbt, **more})) and check(text[0], r[0] == 400 and text[1] in r[1]["error"], r)
        no(("no PSBT", "not a PSBT"), "hello")
        no(("one without a signature", "not signed"), signed(f["address"], 3_000_000, sign=False))
        no(("one with another amount", "exact amount"), signed(f["address"], 2_999_999))
        no(("one to somebody else", "exact amount"), signed(cold, 3_000_000))
        no(("one for another channel", "not waiting"), signed(f["address"], 3_000_000), hash="ab" * 32)
        check("nothing was sent until now", relayed() == [])
        r = good("funded", hash=f["id"], psbt=signed(f["address"], 3_000_000))
        wait("funding from elsewhere", lambda: relayed() == [r["txid"]], 60)
        check("the node sends the payment", not view().get("funding") and view()["channels"][0]["state"] == "opening", view())
        peer.mine(6)
        c = wait("channel", lambda: (c := view()["channels"]) and c[0]["state"] == "open" and c[0]["active"] and c[0], 60)
        check("the channel knows where it pays out", c["pay_to"] == cold and c["local"] > 2_900_000, c)

        def shut(**more):
            good("close", point=view()["channels"][0]["point"], rate=2, **more)
            wait("closing transaction", relayed, 60); peer.mine(6)
            wait("closed", lambda: view()["channels"] == [], 60)
        shut()
        check("closed, it goes straight there", float(peer.btc("getreceivedbyaddress", cold)) > 0.029 and view()["chain"] == 100_000, view())
        f = good("fund", peer=to_peer, amount=1_000_000)
        good("unfund", hash=f["id"])
        check("given up", not view().get("funding"))
        no(("too late", "not waiting"), signed(f["address"], 1_000_000))
        f = good("fund", peer=to_peer, amount=1_000_000)
        good("funded", hash=f["id"], psbt=signed(f["address"], 1_000_000, final=True, version=0))
        wait("the second one", relayed, 60); peer.mine(6)
        wait("channel", lambda: (c := view()["channels"]) and c[0]["state"] == "open" and c[0]["active"], 60)
        cold = peer.btc("getnewaddress")
        shut(address=cold)
        check("an address can be named when it is closed", float(peer.btc("getreceivedbyaddress", cold)) > 0.0098 and view()["chain"] == 100_000, view())
    before = view()["chain"]
    top = int(peer.btc("getblockcount"))

    address = good("address")["Address"]
    check("an address nobody used stays the same", good("address")["Address"] == address)
    peer.btc("sendtoaddress", address, 0.2)
    if CLN: wait("relayed", relayed, 30)  # it knows coins only once they are in a block
    else: wait("unconfirmed", lambda: view()["unconfirmed"] == 20_000_000, 30)
    peer.mine(3)
    wait("coins", lambda: view()["chain"] == before + 20_000_000, 30)
    check("coins arrive on-chain", view()["history"][0]["amount"] == 20_000_000, view()["history"])
    wait("a new block", lambda: web.call("GET", "/chain")[1]["height"] == top + 3, 30)

    if "limit" in PARTS:
        # A hint when there is more than its owner wants here; off until it is set.
        check("no limit at first", v["limit"] == {"on": False, "sats": 0}, v["limit"])
        check("a limit of nothing is none", do("limit", on=True, amount=0)[0] == 400)
        good("limit", on=True, amount=50_000)
        check("the limit is kept", view()["limit"] == {"on": True, "sats": 50_000})
        heard = lambda: [x["kind"] for x in web.call("GET", "/notices")[1] if "more bitcoin on the node" in x.get("text", "")]
        wait("the hint", heard, 540)
        check("the bell tells it, without the amount", heard() == ["trouble"] and "50" not in str([x for x in web.call("GET", "/notices")[1] if x["kind"] == "trouble"][0]["text"]))
        good("limit", on=False, amount=50_000)
        check("turned off, the number stays", view()["limit"] == {"on": False, "sats": 50_000})
        wait("over", lambda: "over" in heard(), 300)
        check("and the hint is over", True)
        pair()

    if "pay" in PARTS:
        # A channel from the desktop.
        check("a peer that is none", do("open", peer="nobody@x:1", amount=1_000_000, rate=2)[0] == 400)
        r = do("open", peer="02" + "ab" * 32 + f"@{HOST}:9735", amount=1_000_000, rate=2)
        check("a peer that is not there", r[0] == 400 and "cannot be reached" in r[1]["error"], r)
        good("open", peer=f"{peer.pubkey}@{HOST}:9735", amount=5_000_000, rate=2)
        c = view()["channels"]
        check("the channel is being opened", len(c) == 1 and c[0]["state"] == "opening", c)
        w = view()
        check("what pays for it counts once", 19_990_000 < w["chain"] + w["unconfirmed"] + w["pending"] + (w["reserved"] if CLN else 0) <= 20_000_000, w)
        wait("funding transaction", lambda: json.loads(peer.btc("getrawmempool")), 60); peer.mine(6)
        wait("channel", lambda: (c := view()["channels"]) and c[0]["state"] == "open" and c[0]["active"], 60)
        v = view()
        check("the balance is in the channel now", 4_900_000 < v["local"] < 5_000_000 and v["remote"] < 1000 and v["chain"] < 15_100_000, v)
        check("both sides see the same channel", peer.ln("listchannels")["channels"][0]["channel_point"] == v["channels"][0]["point"])

        # Pay, and be paid.
        time.sleep(4)  # lnd's router learns of a new channel a moment after it is active
        inv = peer.ln("addinvoice", "--amt=100000", "--memo=two rolls")
        d = good("decode", text="LIGHTNING:" + inv["payment_request"].upper())
        check("an invoice is read before it is paid", d["amount"] == 100_000 and d["text"] == "two rolls" and d["hash"] == inv["r_hash"], d)
        check("another amount than shown is refused", do("pay", text=inv["payment_request"], amount=5)[0] == 400)
        r = good("pay", text=inv["payment_request"], amount=100_000)
        check("a payment arrives", r["fee"] == 0 and peer.ln("lookupinvoice", inv["r_hash"])["state"] == "SETTLED", r)
        r = do("pay", text=inv["payment_request"], amount=100_000)
        check("the same invoice is not paid twice", r[0] == 400 and "already paid" in r[1]["error"], r)
        big = peer.ln("addinvoice", "--amt=9000000")
        r = do("pay", text=big["payment_request"], amount=9_000_000)
        check("more than there is", r[0] == 400 and "not enough" in r[1]["error"], r)
        free = peer.ln("addinvoice", "--amt=0")
        check("the payer decides", do("pay", text=free["payment_request"])[0] == 400 and good("pay", text=free["payment_request"], amount=777) is not None)
        mine = good("invoice", amount=2500, text="Kaffee ☕")
        check("not paid yet", good("paid", hash=mine["hash"])["paid"] is False)
        time.sleep(1.5)  # the list knows seconds only
        peer.ln("payinvoice", "--force", "--json", mine["request"])
        check("paid", wait("paid", lambda: good("paid", hash=mine["hash"])["paid"], 20))
        h = view()["history"]
        check("the list tells it all", [(e["kind"], e["amount"], e.get("text", "")) for e in h if e["kind"] != "chain"] == [("invoice", 2500, "Kaffee ☕"), ("pay", -777, ""), ("pay", -100_000, "")], h)

        # On-chain.
        to = peer.btc("getnewaddress")
        check("no address of another network", do("send", address="bc1qw508d6qejxtdg4y5r3zarvary0c5xw7kv8f3t4", amount=10_000, rate=2)[0] == 400)
        before = view()["chain"]
        good("send", address=to, amount=1_000_000, rate=2)
        check("on its way", any(e.get("waiting") and e["amount"] < -1_000_000 + 1 for e in view()["history"]), view()["history"])
        wait("relayed", lambda: json.loads(peer.btc("getrawmempool")), 60)
        peer.mine(3)
        check("coins arrive there", float(peer.btc("getreceivedbyaddress", to)) == 0.01)
        wait("the rest is back", lambda: before - 1_001_000 < view()["chain"] < before - 1_000_000, 30)

        # Closing. Whoever has not confirmed lately is asked first.
        point = view()["channels"][0]["point"]
        good("close", point=point, rate=2)
        wait("closing", lambda: view()["channels"][0]["state"] == "closing", 30)
        wait("closing transaction", lambda: json.loads(peer.btc("getrawmempool")), 60); peer.mine(6)
        wait("closed", lambda: view()["channels"] == [], 60)
        good("send", address=to, all=True, rate=2)
        wait("relayed", lambda: json.loads(peer.btc("getrawmempool")), 60)
        peer.mine(3)
        wait("everything sent", lambda: view()["chain"] < 1000, 30)
        check("closed, and everything sent on", True)
    if "restore" in PARTS:
        # The machine is gone. What is left: the words, and the channel backup.
        good("open", peer=f"{peer.pubkey}@{HOST}:9735", amount=5_000_000, rate=2)
        wait("funding transaction", relayed, 60); peer.mine(6)
        wait("channel", lambda: (c := view()["channels"]) and c[0]["state"] == "open" and c[0]["active"], 60)
        had = view()
        backup = one.ssh("sudo raitaro wallet channel-backup | base64 -w0")
        one.stop()
        peer.mine(5)
        two = VM("two", IMAGE, ram=2560, lan=lan).start(); two.wait_ssh(); fresh(two)
        two.ssh(f"raitaro setup --chain full --network regtest --name two {SETUP}")
        state = lambda: json.loads(two.ssh("raitaro status --json"))
        wait("no wallet", lambda: state()["lightning"]["state"] == "no-wallet", 120)
        two.ssh(f"sudo raitaro btc addnode {HOST}:18444 add || true", check=False)
        wait("chain", lambda: state()["bitcoin"]["blocks"] == int(peer.btc("getblockcount")), 60)
        two.ssh("base64 -d > /tmp/backup", stdin=backup)
        words = seed["words"]
        say = lambda w: two.ssh("sudo raitaro wallet restore /tmp/backup 2>&1", check=False, stdin=" ".join(w) + "\n", timeout=120)
        check("words in the wrong order are refused", "Restored" not in say([words[1], words[0], *words[2:]]))
        check("the right ones are taken", "Restored" in (r := say(words)), r)
        wait("the same node", lambda: state()["lightning"].get("pubkey") == had["pubkey"], 120)
        two.vm_web = Web(two)
        code = next(l.split("Code")[1].split()[0] for l in two.ssh("raitaro pair").splitlines() if "Code" in l)
        two.vm_web.call("POST", "/pair", {"code": code})
        look = lambda: two.vm_web.call("POST", "/lightning/view", {})[1]
        wait("coins", lambda: look().get("chain", 0) == had["chain"], 180)
        check("the coins on-chain are back", True)
        wait("the peer closes", relayed, 180)
        check("the stranger closed the channel", True)
        def back():
            # lnd replaces its payment after every block. Blocks as fast as here would
            # always come before a new one has reached the other bitcoind.
            for _ in range(15):
                if relayed(): break
                time.sleep(1)
            peer.mine(1); time.sleep(2)
            return look().get("chain", 0) > had["chain"] + had["local"] - 50_000
        wait("the money of the channel", back, 400)
        check("the money of the channel is back", True)
    print(f"\n{' '.join(PARTS)}: {passed} checks passed")


try:
    main()
except BaseException:
    print(one.ssh("sudo journalctl -b -u raitarod -u lnd -u cln --no-pager | tail -40", check=False))
    raise
finally:
    for vm in lan.vms: vm.stop()
