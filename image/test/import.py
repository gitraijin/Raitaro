"""Wallet import test: ./test.sh import. An lnd of the old kind -- bbolt, on the
test host, with a wallet password file like the old Raitaro line -- gets coins,
a channel to a stranger and payments both ways, then stops for good. Its
lnddir goes into a fresh Raitaro, "raitaro wallet import" moves it into
Postgres, and the node goes on as the same node: same key, same channel and
funds, its old invoices, its TLS certificate and macaroons, payments both ways,
nothing closed -- also after a reboot."""
import base64, json, ssl, subprocess, sys, time, urllib.request
from lan import BIN, HOST, Lan, Peer
from vm import STATE, VM, wait

IMAGE = sys.argv[1]
passed = 0


def check(what, ok, detail=""):
    global passed
    if not ok:
        raise AssertionError(f"{what} {detail}")
    passed += 1
    print(f"ok   {what}", flush=True)


def onion_key():
    """An lnd v3 onion key file and its address: the expanded ed25519 key Tor
    hands out, and the address computed from it (pure Python, no libraries)."""
    import hashlib, os
    q = 2**255 - 19
    d = -121665 * pow(121666, q - 2, q) % q
    inv = lambda x: pow(x, q - 2, q)

    def add(P, Q):
        (x1, y1), (x2, y2) = P, Q
        t = d * x1 * x2 * y1 * y2
        return ((x1 * y2 + x2 * y1) * inv(1 + t) % q, (y1 * y2 + x1 * x2) * inv(1 - t) % q)

    By = 4 * inv(5) % q
    xx = (By * By - 1) * inv(d * By * By + 1) % q
    Bx = pow(xx, (q + 3) // 8, q)
    if (Bx * Bx - xx) % q: Bx = Bx * pow(2, (q - 1) // 4, q) % q
    if Bx % 2: Bx = q - Bx
    h = bytearray(hashlib.sha512(os.urandom(32)).digest())
    h[0] &= 248; h[31] &= 127; h[31] |= 64
    a, R, P = int.from_bytes(h[:32], "little"), (0, 1), (Bx, By)
    while a:
        if a & 1: R = add(R, P)
        P, a = add(P, P), a >> 1
    pub = (R[1] | (R[0] & 1) << 255).to_bytes(32, "little")
    chk = hashlib.sha3_256(b".onion checksum" + pub + b"\x03").digest()[:2]
    onion = base64.b32encode(pub + chk + b"\x03").decode().lower() + ".onion"
    return "ED25519-V3:" + base64.b64encode(bytes(h)).decode(), onion


class Old:
    """lnd with bbolt on the test host: the node that moves."""
    PW = "the old wallet password"

    def __init__(self):
        self.dir = STATE / "old"
        subprocess.run(["rm", "-rf", str(self.dir)], check=True)
        (self.dir / "lnd").mkdir(parents=True)
        (self.dir / "lnd" / ".wallet-password").write_text(self.PW + "\n")
        self.proc = subprocess.Popen([
            BIN + "lnd", f"--lnddir={self.dir}/lnd", "--bitcoin.regtest", "--bitcoin.node=bitcoind",
            "--bitcoind.rpchost=127.0.0.1:18443", "--bitcoind.rpcuser=u", "--bitcoind.rpcpass=p",
            "--bitcoind.zmqpubrawblock=tcp://127.0.0.1:28332", "--bitcoind.zmqpubrawtx=tcp://127.0.0.1:28333",
            f"--listen={HOST}:9737", "--rpclisten=127.0.0.1:10019", "--restlisten=127.0.0.1:8091", "--alias=old",
            f"--wallet-unlock-password-file={self.dir}/lnd/.wallet-password", "--wallet-unlock-allow-create"],
            stdout=open(self.dir / "lnd.log", "w"), stderr=subprocess.STDOUT)
        wait("old lnd asks for a wallet", lambda: self.rest("GET", "/v1/state")["state"] == "NON_EXISTING", 60)
        self.words = words = self.rest("GET", "/v1/genseed")["cipher_seed_mnemonic"]
        self.rest("POST", "/v1/initwallet", {"wallet_password": base64.b64encode(self.PW.encode()).decode(),
                                             "cipher_seed_mnemonic": words})
        # getinfo answers before the server is up; synced_to_chain comes after.
        info = wait("old lnd", lambda: (i := self.ln("getinfo"))["synced_to_chain"] and i, 120)
        self.pubkey = info["identity_pubkey"]

    def rest(self, method, path, body=None):
        req = urllib.request.Request("https://127.0.0.1:8091" + path, method=method,
                                     data=json.dumps(body).encode() if body is not None else None)
        with urllib.request.urlopen(req, context=ssl._create_unverified_context(), timeout=30) as r:
            return json.loads(r.read() or b"{}")

    def ln(self, *a):
        r = subprocess.run([BIN + "lncli", f"--lnddir={self.dir}/lnd", "--network=regtest", "--rpcserver=127.0.0.1:10019",
                            *map(str, a)], capture_output=True, text=True, timeout=60)
        if r.returncode: raise RuntimeError(r.stderr)
        return json.loads(r.stdout)

    def stop(self):
        try: self.ln("stop")
        except Exception: pass
        try: self.proc.wait(60)
        except subprocess.TimeoutExpired: self.proc.kill(); self.proc.wait()


lan, peer = Lan(), Peer()
new = VM("new", IMAGE, ram=3072, lan=lan)


def status(): return json.loads(new.ssh("raitaro status --json", timeout=15))
def ln(args, timeout=60): return json.loads(new.ssh(f"sudo raitaro ln {args}", timeout=timeout))


def push_dir(local, remote):
    """The old lnddir into the machine, as tar over ssh."""
    tar = subprocess.Popen(["tar", "-C", str(local.parent), "-c", local.name], stdout=subprocess.PIPE)
    subprocess.run(["ssh", "-i", str(new.key), "-o", "StrictHostKeyChecking=no", "-o", "UserKnownHostsFile=/dev/null",
                    "-o", "LogLevel=ERROR", f"raitaro@{new.ip}", f"sudo mkdir -p {remote} && sudo tar -C {remote} -x"],
                   stdin=tar.stdout, check=True, timeout=300)
    tar.wait()


def pays_both_ways(pay, invoice_from):
    """The node pays the stranger, the stranger pays the node; each tried
    until it settles (a link can take a moment after a (re)connect).
    Returns the hash of the node's settled invoice."""
    wait("stranger sees the channel active", lambda: (peer.ln("listchannels")["channels"] or [{}])[0].get("active"), 120)

    def out():
        inv = peer.ln("addinvoice", "--amt=100000")  # lifts the stranger above its channel reserve
        try: pay(inv["payment_request"])
        except Exception: pass
        return peer.ln("lookupinvoice", inv["r_hash"])["state"] == "SETTLED"
    wait("node pays the stranger", out, 120)

    def back():
        inv = invoice_from(2000)
        try: peer.ln("payinvoice", "--force", "--json", inv["payment_request"])
        except Exception: return None
        return inv["r_hash"]
    return wait("stranger pays the node", back, 120)


def main():
    new.start(); new.wait_ssh()
    new.ssh("raitaro setup --chain full --network regtest --name new")
    wait("bitcoind", lambda: status()["bitcoin"]["ready"], 120)
    new.ssh(f"sudo raitaro btc addnode {HOST}:18444 add || true", check=False)
    wait("chain", lambda: status()["bitcoin"]["blocks"] == int(peer.btc("getblockcount")), 60)
    wait("new lnd asks for a wallet", lambda: status()["lightning"]["state"] == "no-wallet", 180)

    # The old node: coins, a channel, payments both ways, an invoice left
    # behind that must survive the move.
    old = Old()
    peer.btc("sendtoaddress", old.ln("newaddress", "p2tr")["address"], 1); peer.mine(6)
    wait("old coins", lambda: old.ln("walletbalance")["confirmed_balance"] != "0", 60)
    wait("old connects to the stranger", lambda: old.ln("connect", f"{peer.pubkey}@{HOST}:9735") is not None, 60)
    point = old.ln("openchannel", f"--node_key={peer.pubkey}", "--local_amt=5000000", "--push_amt=1000000")["funding_txid"]
    wait("funding transaction", lambda: json.loads(peer.btc("getrawmempool")), 60); peer.mine(6)
    wait("old channel", lambda: (old.ln("listchannels")["channels"] or [{}])[0].get("active"), 60)
    kept = pays_both_ways(lambda pr: old.ln("payinvoice", "--force", "--json", pr),
                          lambda amt: old.ln("addinvoice", f"--amt={amt}", "--memo=before the move"))
    check("old node: channel and payments both ways", old.ln("lookupinvoice", kept)["state"] == "SETTLED")
    before = {
        "chan": old.ln("listchannels")["channels"][0],
        "onchain": old.ln("walletbalance")["confirmed_balance"],
        "cert": (old.dir / "lnd/tls.cert").read_text().strip(),
        "macaroon": (old.dir / "lnd/data/chain/bitcoin/regtest/admin.macaroon").read_bytes().hex(),
    }
    old.stop()
    check("old node is off", old.proc.poll() is not None)
    # The old node had an onion address (lnd keeps its key in the lnddir).
    key, onion = onion_key()
    (old.dir / "lnd/v3_onion_private_key").write_text(key)

    push_dir(old.dir / "lnd", "/data/oldnode")
    src = "/data/oldnode/lnd"
    refused = new.ssh(f"sudo raitaro wallet import {src} 2>&1", check=False)
    check("an import needs the word that the old node is off", "--old-node-is-off" in refused, refused)
    out = new.ssh(f"sudo raitaro wallet import {src} --old-node-is-off 2>&1", timeout=1900)
    check("import reports the old node key", old.pubkey in out, out)

    st = status()
    check("same node key", st["lightning"]["state"] == "ready" and st["lightning"]["pubkey"] == old.pubkey, st["lightning"])
    check("lnd state is in Postgres, not in bbolt files",
          new.ssh("sudo find /data/lnd -name '*.db' | grep -E 'channel.db|wallet.db' || true") == "")
    check("the staging copy is gone", new.ssh("sudo test -e /data/lnd/import && echo yes || echo no") == "no")
    check("same TLS certificate (pinned by clients)", new.ssh("sudo cat /data/lnd/tls.cert") == before["cert"])
    check("same macaroons", new.ssh("sudo od -An -tx1 /data/lnd/data/chain/bitcoin/regtest/admin.macaroon | tr -d ' \\n'")
          == before["macaroon"])
    chan = lambda: (ln("listchannels")["channels"] or [{}])[0]
    wait("channel active again", lambda: chan().get("active"), 180)
    check("same channel and balance", chan()["channel_point"] == before["chan"]["channel_point"]
          and chan()["local_balance"] == before["chan"]["local_balance"], chan())
    check("same on-chain funds", ln("walletbalance")["confirmed_balance"] == before["onchain"])
    check("the old invoice moved along", ln(f"lookupinvoice {kept}")["state"] == "SETTLED")
    kept2 = pays_both_ways(lambda pr: new.ssh(f"sudo raitaro ln payinvoice --force --json {pr}", timeout=90),
                           lambda amt: ln(f"addinvoice --amt={amt}"))
    check("payments both ways after the move", ln(f"lookupinvoice {kept2}")["state"] == "SETTLED")
    pending = ln("pendingchannels")
    check("nothing closed or closing", not ln("closedchannels")["channels"]
          and not any(pending.get(k) for k in ("pending_open_channels", "pending_force_closing_channels", "waiting_close_channels")), pending)
    again = new.ssh(f"sudo raitaro wallet import {src} --old-node-is-off 2>&1", check=False)
    check("a second import is refused", "already exists" in again, again)
    check("Tor serves the old onion address", new.ssh("sudo cat /var/lib/tor/lnd-p2p/hostname") == onion)
    wait("lnd announces the old onion address", lambda: any(onion in u for u in ln("getinfo").get("uris") or []), 120)
    check("lnd announces the old onion address", True)
    refused = new.ssh("sudo raitaro wallet remove-import /data/lnd 2>&1", check=False)
    check("remove-import never touches lnd's own folder", "own folder" in refused, refused)
    new.ssh(f"sudo raitaro wallet remove-import {src}")
    check("remove-import deletes the old databases", new.ssh(f"sudo test -e {src} && echo yes || echo no") == "no")

    new.reboot()
    wait("after reboot", lambda: status()["lightning"]["state"] == "ready", 180)
    wait("channel after reboot", lambda: chan().get("active"), 180)
    check("reboot: same node, channel active", status()["lightning"]["pubkey"] == old.pubkey)
    check("no failed units", not new.ssh("systemctl list-units --failed --plain --no-legend"))

    # Total loss: the node is gone. A fresh machine gets the 24 words and the
    # last channel backup; the stranger closes the channel and the funds come
    # back on-chain.
    backup = subprocess.run(["ssh", "-i", str(new.key), "-o", "StrictHostKeyChecking=no", "-o", "UserKnownHostsFile=/dev/null",
                             "-o", "LogLevel=ERROR", f"raitaro@{new.ip}", "sudo raitaro wallet channel-backup"],
                            capture_output=True, check=True, timeout=60).stdout
    check("channel backup taken off the machine", len(backup) > 100)
    lost = {"onchain": int(ln("walletbalance")["confirmed_balance"]), "chan": int(chan()["local_balance"])}
    new.stop()
    fresh = VM("fresh", IMAGE, ram=3072, lan=lan)
    fresh.start(); fresh.wait_ssh()
    fst = lambda: json.loads(fresh.ssh("raitaro status --json", timeout=15))
    fln = lambda args: json.loads(fresh.ssh(f"sudo raitaro ln {args}", timeout=60))
    fresh.ssh("raitaro setup --chain full --network regtest --name fresh")
    wait("fresh bitcoind", lambda: fst()["bitcoin"]["ready"], 120)
    fresh.ssh(f"sudo raitaro btc addnode {HOST}:18444 add || true", check=False)
    wait("fresh chain", lambda: fst()["bitcoin"]["blocks"] == int(peer.btc("getblockcount")), 120)
    wait("fresh lnd asks for a wallet", lambda: fst()["lightning"]["state"] == "no-wallet", 180)
    subprocess.run(["ssh", "-i", str(fresh.key), "-o", "StrictHostKeyChecking=no", "-o", "UserKnownHostsFile=/dev/null",
                    "-o", "LogLevel=ERROR", f"raitaro@{fresh.ip}", "cat > /tmp/channel.backup"], input=backup, check=True, timeout=60)
    bad = fresh.ssh("echo 'only three words' | raitaro wallet restore 2>&1", check=False)
    check("a restore needs all 24 words", "24 words" in bad, bad)
    out = fresh.ssh("sudo raitaro wallet restore /tmp/channel.backup 2>&1", stdin=" ".join(old.words) + "\n", timeout=120)
    check("restore from words and channel backup", "Restored" in out, out)
    wait("restored lnd", lambda: fst()["lightning"]["state"] == "ready", 300)
    check("restore: same node key", fst()["lightning"]["pubkey"] == old.pubkey)

    # The wallet's on-chain funds come back by the rescan; the channel is
    # closed by the stranger on the backup's request, and the restored node
    # follows that close. (Sweeping the channel's output back into the wallet
    # needs fee estimates, which regtest's bitcoind does not have; on mainnet
    # it does.)
    wait("on-chain funds back", lambda: int(fln("walletbalance")["confirmed_balance"]) >= lost["onchain"], 300)
    check("restore: on-chain funds are back", True)

    def closing():
        peer.mine(1)
        p = fln("pendingchannels")
        return (any(p.get(k) for k in ("pending_force_closing_channels", "waiting_close_channels"))
                or fln("closedchannels")["channels"])
    wait("the stranger closes the channel", closing, 300)
    check("restore: the channel is closed by the stranger and followed here", True)
    print(f"\n{passed} checks passed")


def dump():
    for vm in lan.vms:
        print(f"\n===== {vm.name}")
        try:
            print(vm.ssh("raitaro status; systemctl --failed --no-pager --plain | head;"
                         "sudo cat /data/lnd/import.log 2>/dev/null | tail -30 | cut -c1-300;"
                         "sudo journalctl -b --no-pager -u raitarod | grep -v pam_unix | tail -30 | cut -c1-250;"
                         "sudo journalctl -b --no-pager -u lnd | grep -E 'ERR|CRT|WRN|SQL|migrat' | grep -v bootstrap | tail -30 | cut -c1-300",
                         check=False, timeout=30))
        except Exception as e:
            print("no details:", e)


try:
    main()
except BaseException:
    dump()
    raise
finally:
    for vm in lan.vms: vm.stop()
