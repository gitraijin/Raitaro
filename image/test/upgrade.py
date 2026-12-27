"""A node in use changes to another version and back: ./test.sh upgrade FROM TO. A channel
to a stranger, payments both ways and every app of the image with something in it; then the
update, and then the way back to the old version with what the new one has written.

What must never happen: a channel closed, a payment or coin lost, an app that does not come
back or has forgotten something. Needs the internet for the apps' images."""
import base64, json, pathlib, sys, time
from abupdate import uki_roothash, upload, wait_verdict
from lan import HOST, Lan, Peer
from vm import VM, Web, wait

OUT = pathlib.Path("/work/image/out")
FROM, TO = sys.argv[1:3]
APPS = ("btcpay", "thunderhub", "fulcrum", "nwc", "monitoring", "blindbit")
LOGIN = "test@example.com:upgrade-test-1"
key = ""  # BTCPay takes the password on its API only until its next start
passed, began = 0, time.time()


def check(what, ok, detail=""):
    global passed
    if not ok:
        raise AssertionError(f"{what} {detail}")
    passed += 1
    print(f"ok   {time.time() - began:5.0f}s {what}", flush=True)


lan = Lan(router=True)
peer = Peer()
vm = VM("node", str(OUT / f"raitaro_{FROM}-test.qcow2"), ram=5120, lan=lan)
status = lambda: json.loads(vm.ssh("raitaro status --json", timeout=20))
ln = lambda args, t=90: json.loads(vm.ssh(f"sudo raitaro ln {args}", timeout=t))
app = lambda args, t=1200, **k: vm.ssh(f"sudo raitaro app {args} 2>&1", timeout=t, **k)
chan = lambda: (ln("listchannels")["channels"] or [{}])[0]


def http(port, path="/", host="127.0.0.1", login="", token="", body=None, tls=False):
    """(status, body) as somebody on the machine gets it; the image has no curl."""
    head = [f"{'GET' if body is None else 'POST'} {path} HTTP/1.0", f"Host: {host}"]
    if login: head.append("Authorization: Basic " + base64.b64encode(login.encode()).decode())
    if token: head.append("Authorization: token " + token)
    if body is not None: head += ["Content-Type: application/json", f"Content-Length: {len(body)}"]
    asks = base64.b64encode(("\r\n".join(head) + "\r\n\r\n" + (body or "")).encode()).decode()
    if tls: line = f"(echo {asks} | base64 -d; sleep 3) | timeout 20 openssl s_client -quiet -connect 127.0.0.1:{port} -servername {host} 2>/dev/null"
    else: line = f"bash -c 'exec 3<>/dev/tcp/127.0.0.1/{port}; echo {asks} | base64 -d >&3; timeout 20 cat <&3'"
    answer = vm.ssh(line, check=False)
    top, _, rest = answer.replace("\r\n", "\n").partition("\n\n")
    return int(top.split()[1]) if top.startswith("HTTP/") else 0, rest


def containers():
    """Name and state of what the apps run, without the health in brackets."""
    out = vm.ssh("sudo docker ps -a --format '{{.Names}} {{.State}} {{.Status}}'")
    return {l.split()[0]: "running" if l.split()[1] == "running" and "unhealthy" not in l else l for l in out.splitlines()}


def restarts():
    return vm.ssh("sudo docker inspect -f '{{.Name}} {{.RestartCount}}' $(sudo docker ps -aq) | sort")


def steady(names):
    """All containers run, and none of them again and again."""
    wait("apps run", lambda: (c := containers()).keys() >= names and set(c.values()) == {"running"}, 300)
    before = restarts(); time.sleep(20)
    return restarts() == before and set(containers().values()) == {"running"}


def pays_both_ways():
    wait("the stranger sees the channel", lambda: (peer.ln("listchannels")["channels"] or [{}])[0].get("active"), 180)

    def out():
        inv = peer.ln("addinvoice", "--amt=50000")
        vm.ssh(f"sudo raitaro ln payinvoice --force --json {inv['payment_request']}", check=False, timeout=90)
        return peer.ln("lookupinvoice", inv["r_hash"])["state"] == "SETTLED"
    wait("node pays", out, 120)

    def back():
        inv = ln("addinvoice --amt=2000")
        try: peer.ln("payinvoice", "--force", "--json", inv["payment_request"])
        except Exception: return False
        return ln(f"lookupinvoice {inv['r_hash']}")["state"] == "SETTLED"
    return wait("node is paid", back, 120)


def book():
    """What has to be the same after a change of the version."""
    c = chan()
    return {"pubkey": status()["lightning"]["pubkey"], "point": c.get("channel_point"),
            "local": c.get("local_balance"), "remote": c.get("remote_balance"),
            "chain": ln("walletbalance")["confirmed_balance"],
            "payments": len(ln("listpayments")["payments"]), "invoices": len(ln("listinvoices --max_invoices 0")["invoices"]),
            "nwc": vm.ssh("sudo raitaro nwc list")}


def secrets():
    return set(vm.ssh("sudo sh -c 'cd /data/raitaro/secrets && find . -type f -exec sha256sum {} +'").splitlines())


def apps_answer(when, lightning=True):
    who = lambda: json.loads(http(23000, "/api/v1/users/me", token=key)[1])["email"]
    check(f"{when}: BTCPay knows its user", wait("btcpay", who, 300) == LOGIN.split(":")[0])
    if lightning:
        node = lambda: json.loads(http(23000, "/api/v1/server/lightning/BTC/info", token=key)[1])["nodeURIs"][0]
        check(f"{when}: BTCPay reaches lnd", wait("btcpay and lnd", node, 60).startswith(status()["lightning"]["pubkey"]))
    tip = str(status()["bitcoin"]["blocks"])
    wait("nbxplorer", lambda: json.loads(http(23000, "/api/v1/health")[1])["synchronized"], 180)
    check(f"{when}: BTCPay is in step with the chain", True)
    electrum = """bash -c 'exec 3<>/dev/tcp/127.0.0.1/50001; echo "{\\"id\\":1,\\"method\\":\\"blockchain.headers.subscribe\\",\\"params\\":[]}" >&3; timeout 5 head -1 <&3'"""
    wait("fulcrum", lambda: f'"height":{tip}' in vm.ssh(electrum, check=False).replace(" ", ""), 180)
    check(f"{when}: Fulcrum serves block {tip}", True)
    for name in ("thunderhub", "btcpay"):
        host = f"{name}.raijinhub.com"
        for port in (8443, 443):
            wait(f"{host}:{port}", lambda: http(port, host=host, tls=True)[0] in (200, 302), 180)
    check(f"{when}: ThunderHub and BTCPay by name, on 8443 and through 443", True)
    wait("exporters", lambda: "node_load1" in http(9100, "/metrics")[1], 60)
    check(f"{when}: the exporters answer", True)


def change(version):
    before, kept, names, boot = book(), secrets(), containers().keys(), vm.ssh("cat /proc/sys/kernel/random/boot_id")
    d, files = f"/data/upgrade-{version}", [OUT / f"raitaro_{version}-test{s}" for s in (".root-x86-64.raw", ".root-x86-64-verity.raw", ".efi")]
    vm.ssh(f"sudo mkdir -p {d} && sudo chown raitaro: {d}")
    for f in files: upload(vm, f, f"{d}/{f.name}")
    out = vm.ssh(f"sudo raitaro update {d} 2>&1", check=False, timeout=1500)
    try: wait("the new system", lambda: vm.ssh("cat /proc/sys/kernel/random/boot_id", check=False) not in ("", boot), 600)
    except TimeoutError: raise AssertionError(out)
    vm.wait_ssh(300)
    check(f"{version}: it runs", vm.ssh("raitaro version").startswith(version)
          and uki_roothash(files[2]) in vm.ssh("cat /proc/cmdline"))
    wait("lnd", lambda: status()["lightning"]["state"] == "ready", 300)
    wait("channel", lambda: chan().get("active"), 300)
    after = book()
    check(f"{version}: same node, channel, coins, payments and NWC links", after == before,
          [k for k in before if before[k] != after[k]])
    check(f"{version}: no secret lost or changed", kept <= secrets())
    pays_both_ways()
    check(f"{version}: payments both ways", True)
    check(f"{version}: every app came back by itself", steady(names), containers())
    # Back on the old version BTCPay is still the newer one until it is updated, too:
    # up to 0.4.3 that one did not accept lnd's certificate.
    apps_answer(version, lightning=version != FROM)
    st = wait_verdict(vm)
    check(f"{version}: the update has proven itself", st and st["state"] == "done", st)
    vm.ssh(f"sudo rm -r {d}")
    pending = ln("pendingchannels")
    check(f"{version}: nothing closed", not ln("closedchannels")["channels"]
          and not any(pending.get(k) for k in ("pending_force_closing_channels", "waiting_close_channels")), pending)
    # Set up and started again by this version. Up to 0.2.9 that was "install" once
    # more, later it is "update".
    for a in APPS:
        if version.startswith("0.2."): app(f"install {a}"); app(f"restart {a}")
        else: app(f"update {a}", check=False)  # not every version brings newer apps; see below
    if not version.startswith("0.2."):
        left = [a for a in APPS if "no newer version" not in app(f"update {a}", check=False)]
        check(f"{version}: the updates of its apps were offered and are taken", not left, left)
    check(f"{version}: every app installed again over the old one", steady(names), containers())
    apps_answer(f"{version}, installed again")
    check(f"{version}: the NWC links are still there", vm.ssh("sudo raitaro nwc list") == before["nwc"])
    failed = vm.ssh("systemctl list-units --failed --plain --no-legend")
    check(f"{version}: no failed unit", not failed, failed)


def main():
    vm.start(); vm.wait_ssh()
    check(f"a node with {FROM}", vm.ssh("raitaro version").startswith(FROM))
    vm.ssh("raitaro setup --chain full --network regtest --name node")
    wait("wallet", lambda: status()["lightning"]["state"] == "no-wallet", 180)
    vm.ssh(f"sudo raitaro btc addnode {HOST}:18444 add || true", check=False)
    wait("chain", lambda: status()["bitcoin"]["blocks"] == int(peer.btc("getblockcount")), 90)
    web = Web(vm)
    code = next(l.split("Code")[1].split()[0] for l in vm.ssh("raitaro pair").splitlines() if "Code" in l)
    web.call("POST", "/pair", {"code": code})
    seed = web.call("POST", "/wallet/seed")[1]
    web.call("POST", "/wallet/confirm", {"words": [seed["words"][i - 1] for i in seed["ask"]]})
    wait("lnd", lambda: status()["lightning"]["synced"], 90)
    peer.btc("sendtoaddress", ln("newaddress p2tr")["address"], 1); peer.mine(6)
    wait("coins", lambda: ln("walletbalance")["confirmed_balance"] == "100000000", 60)
    wait("connect", lambda: ln(f"connect {peer.pubkey}@{HOST}:9735") is not None, 60)
    ln(f"openchannel --node_key={peer.pubkey} --local_amt=5000000 --push_amt=1000000")
    wait("funding", lambda: json.loads(peer.btc("getrawmempool")), 60); peer.mine(6)
    wait("channel", lambda: chan().get("active"), 90)
    pays_both_ways()
    check("a channel, and payments both ways", True)

    for a in APPS: print(f"     {time.time() - began:5.0f}s {a}", flush=True); app(f"install {a}")
    # Certificates by the names, as install-cert gets them: from an authority. One that
    # signed itself is what Raitaro makes when there is none, and it may replace that.
    vm.ssh("openssl req -x509 -newkey rsa:2048 -nodes -days 30 -subj /CN=test-ca -keyout /tmp/ca.key -out /tmp/ca.pem 2>/dev/null")
    for name in ("thunderhub", "btcpay", "nwc"):
        vm.ssh(f"mkdir -p /tmp/{name} && openssl req -x509 -newkey rsa:2048 -nodes -days 30 -subj /CN={name}.raijinhub.com -CA /tmp/ca.pem -CAkey /tmp/ca.key "
               f"-addext subjectAltName=DNS:{name}.raijinhub.com -addext basicConstraints=critical,CA:FALSE -keyout /tmp/{name}/privkey.pem -out /tmp/{name}/fullchain.pem 2>/dev/null"
               f" && sudo install-cert /tmp/{name}")
    for a in APPS: app(f"start {a}")
    wait("btcpay", lambda: "synchronized" in http(23000, "/api/v1/health")[1], 300)
    email, password = LOGIN.split(":")
    made = http(23000, "/api/v1/users", body=json.dumps({"email": email, "password": password, "isAdministrator": True}))
    check("BTCPay has a user", made[0] in (200, 201) and email in made[1], made)
    global key
    key = json.loads(http(23000, "/api/v1/api-keys", login=LOGIN, body=json.dumps({"label": "test", "permissions": ["btcpay.user.canviewprofile", "btcpay.server.canuseinternallightningnode"]}))[1])["apiKey"]
    vm.ssh("sudo raitaro nwc new kinko-test --budget 1000")
    check("every app runs", steady({n for n in containers()}), containers())
    print("     " + " ".join(sorted(containers())), flush=True)
    apps_answer(FROM)
    change(TO)
    change(FROM)
    print(f"\n{passed} checks passed: {FROM} -> {TO} -> {FROM}")


try:
    main()
except BaseException:
    print(vm.ssh("raitaro status; sudo docker ps -a --format '{{.Names}} {{.Status}}'; sudo cat /var/lib/raitaro/update.json;"
                 "for c in $(sudo docker ps -aq); do sudo docker inspect -f '== {{.Name}}' $c; sudo docker logs --tail 6 $c 2>&1 | cut -c1-250; done;"
                 "sudo journalctl -b -u raitarod -u lnd --no-pager | tail -40 | cut -c1-250", check=False))
    raise
finally:
    vm.stop()
