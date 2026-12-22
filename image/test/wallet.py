"""The Bitcoin and Lightning windows against a real lnd: ./test.sh wallet. One node, a
stranger with coins and a channel, and every action of the desktop, the wrong ones too.
RAITARO_BIN=DIR puts raitarod from there over the one of the image."""
import base64, json, os, pathlib, sys, time
from lan import HOST, Lan, Peer
from vm import VM, Web, wait

IMAGE = sys.argv[1]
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


def main():
    one.start(); one.wait_ssh()
    if d := os.environ.get("RAITARO_BIN"):
        one.ssh("base64 -d > /tmp/raitarod && chmod 755 /tmp/raitarod && sudo mv /tmp/raitarod /var/raitarod && sudo mount --bind /var/raitarod /usr/bin/raitarod && sudo systemctl restart raitarod",
                stdin=base64.b64encode(pathlib.Path(d, "raitarod").read_bytes()).decode())
        wait("raitarod", status, 30)
    one.ssh("raitaro setup --chain full --network regtest --name one")
    wait("wallet", lambda: status()["lightning"]["state"] == "no-wallet", 120)
    one.ssh(f"sudo raitaro btc addnode {HOST}:18444 add || true", check=False)
    wait("chain", lambda: status()["bitcoin"]["blocks"] == int(peer.btc("getblockcount")), 60)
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
    wait("lnd", lambda: status()["lightning"]["synced"], 60)
    view = lambda: good("view")
    v = view()
    check("an empty wallet is an empty list, not nothing", v["channels"] == [] and v["history"] == [] and v["chain"] == 0, v)

    c = web.call("GET", "/chain")[1]
    top = int(peer.btc("getblockcount"))
    check("the six newest blocks, the newest first", [b["height"] for b in c["blocks"]] == list(range(top, top - 6, -1)) and c["height"] == top and c["blocks"][0]["reward"] > 0, c)
    check("strangers see nothing of it", Web(one).call("POST", "/lightning/view", {})[0] == 401 and Web(one).call("GET", "/chain")[0] == 401)

    address = good("address")["Address"]
    check("an address nobody used stays the same", good("address")["Address"] == address)
    peer.btc("sendtoaddress", address, 0.2)
    wait("unconfirmed", lambda: view()["unconfirmed"] == 20_000_000, 30); peer.mine(3)
    wait("coins", lambda: view()["chain"] == 20_000_000, 30)
    check("coins arrive on-chain", view()["history"][0]["amount"] == 20_000_000, view()["history"])
    wait("a new block", lambda: web.call("GET", "/chain")[1]["height"] == top + 3, 30)

    # A channel from the desktop.
    check("a peer that is none", do("open", peer="nobody@x:1", amount=1_000_000, rate=2)[0] == 400)
    r = do("open", peer="02" + "ab" * 32 + f"@{HOST}:9735", amount=1_000_000, rate=2)
    check("a peer that is not there", r[0] == 400 and "cannot be reached" in r[1]["error"], r)
    good("open", peer=f"{peer.pubkey}@{HOST}:9735", amount=5_000_000, rate=2)
    c = view()["channels"]
    check("the channel is being opened", len(c) == 1 and c[0]["state"] == "opening", c)
    wait("funding transaction", lambda: json.loads(peer.btc("getrawmempool")), 60); peer.mine(6)
    wait("channel", lambda: (c := view()["channels"]) and c[0]["state"] == "open" and c[0]["active"], 60)
    v = view()
    check("the balance is in the channel now", 4_900_000 < v["local"] < 5_000_000 and v["remote"] < 1000 and v["chain"] < 15_000_000, v)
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
    print(f"\n{passed} checks passed")


try:
    main()
except BaseException:
    print(one.ssh("sudo journalctl -b -u raitarod -u lnd --no-pager | tail -40", check=False))
    raise
finally:
    one.stop()
