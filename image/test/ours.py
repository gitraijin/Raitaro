"""Our side of the tests in one language, whatever runs there: lnd, or Core Lightning
with LIGHTNING=cln. The stranger stays an lnd."""
import json, os

KIND = os.environ.get("LIGHTNING", "lnd")
CLN = KIND == "cln"
SETUP = f"--lightning {KIND}"


def ln(vm, args, timeout=60): return json.loads(vm.ssh(f"sudo raitaro ln {args}", timeout=timeout))


def address(vm): return ln(vm, "newaddr p2tr")["p2tr"] if CLN else ln(vm, "newaddress p2tr")["address"]


def coins(vm):
    if CLN: return sum(o["amount_msat"] // 1000 for o in ln(vm, "listfunds")["outputs"] if o["status"] == "confirmed")
    return int(ln(vm, "walletbalance")["confirmed_balance"])


def connect(vm, pubkey, host): vm.ssh(f"sudo raitaro ln connect {pubkey}@{host}")


def disconnect(vm, pubkey): vm.ssh(f"sudo raitaro ln disconnect {pubkey}" + (" true" if CLN else ""), check=False)


def open_channel(vm, pubkey, amount, push):
    if CLN: return ln(vm, f"-k fundchannel id={pubkey} amount={amount} push_msat={push * 1000} feerate=2000perkb", timeout=90)
    return ln(vm, f"openchannel --node_key {pubkey} --local_amt {amount} --push_amt {push}")


def channel(vm):
    """The first one: is it active, what does the other side have, is something on its way."""
    if CLN:
        c = ln(vm, "listpeerchannels")["channels"]
        return c and {"active": c[0]["state"] == "CHANNELD_NORMAL" and c[0]["peer_connected"] and c[0].get("reestablished", True), "state": c[0]["state"],
                      "theirs": (c[0]["total_msat"] - c[0]["to_us_msat"]) // 1000, "pending": c[0].get("htlcs", [])} or None
    c = ln(vm, "listchannels")["channels"]
    return c and {"active": c[0]["active"], "theirs": int(c[0]["remote_balance"]), "pending": c[0]["pending_htlcs"], "updates": int(c[0]["num_updates"])} or None


def pay(vm, invoice, timeout=25):
    vm.ssh(f"sudo raitaro ln -k xpay invstring={invoice} retry_for=10" if CLN else f"sudo raitaro ln payinvoice --force --json --timeout 10s {invoice}", timeout=timeout)


def paid(vm):
    """{payment hash: sat} of everything that arrived, as we see it."""
    if CLN:
        return {p["payment_hash"]: p.get("amount_msat", p.get("amount_sent_msat", 0)) // 1000 for p in ln(vm, "listpays")["pays"] if p["status"] == "complete"}
    return {p["payment_hash"]: int(p["value_sat"]) for p in ln(vm, "listpayments --include_incomplete --max_payments=10000")["payments"] if p["status"] == "SUCCEEDED"}
