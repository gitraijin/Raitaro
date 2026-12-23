"""Five machines: ./test.sh cluster-five. A full node, three pruned ones and a witness.
The machine that is active loses its power as soon as the cluster is complete, then the
one that took over does, too. Both times another one must go on as the same node."""
import json, sys, time
from lan import Lan
from vm import VM, Web, wait

IMAGE = sys.argv[1]
passed, began, seen = 0, time.time(), []
DATA = ("one", "two", "three", "four")


def check(what, ok, detail=""):
    global passed
    if not ok:
        raise AssertionError(f"{what} {detail}")
    passed += 1
    print(f"ok   {time.time() - began:4.0f}s {what}", flush=True)


def status(vm): return json.loads(vm.ssh("raitaro status --json", timeout=20))
def members(vm): return {m["name"]: m for m in status(vm)["cluster"]["members"]}


lan = Lan(router=True)
vms = {n: VM(n, IMAGE, ram=r, lan=lan) for n, r in (("one", 2560), ("two", 1792), ("three", 1792), ("four", 1792), ("five", 1024))}
one, five = vms["one"], vms["five"]
for vm in vms.values(): vm.start()
for vm in vms.values(): vm.wait_ssh(300)
one.ssh("raitaro setup --chain full --network signet --name one", timeout=120)
wait("setup", lambda: status(one)["lightning"]["state"] == "no-wallet", 300)
web = Web(one)
code = next(l.split("Code")[1].split()[0] for l in one.ssh("raitaro pair").splitlines() if "Code" in l)
web.call("POST", "/pair", {"code": code})
seed = web.call("POST", "/wallet/seed")[1]
web.call("POST", "/wallet/confirm", {"words": [seed["words"][i - 1] for i in seed["ask"]]})
wait("wallet", lambda: status(one)["lightning"]["state"] == "ready", 180)
node = status(one)["lightning"]["pubkey"]
check("a node with a wallet", node)
one.ssh("raitaro cluster init", timeout=300)
for name, chain in (("two", "prune"), ("three", "prune"), ("four", "prune"), ("five", "witness")):
    code = next(w for w in one.ssh("raitaro cluster invite").split() if w.count("/") == 2)
    vms[name].ssh(f"raitaro cluster join {code} --chain {chain} --name {name}", timeout=300)


def complete(dead):
    """One is active, one is ready to take over, the others copy; all vote. Returns the active one."""
    def f():
        global seen
        seen = m = members(vms[next(n for n in reversed(DATA) if n not in dead)])
        active = [n for n in m if m[n]["active"]]
        alive = [n for n in m if n not in dead]
        if len(m) == 5 and len(active) == 1 and active[0] in alive and all(m[n]["online"] for n in alive) \
                and all(x["voter"] for x in m.values()) and any(m[n]["in_sync"] for n in alive):
            return active[0]
    try:
        return wait("the cluster", f, 300 if not dead else 120)
    except TimeoutError:
        print(json.dumps(seen, indent=1)); raise


active, dead = complete([]), []
check("five machines are a cluster, one is ready to take over", active == "one", active)
wait("the witness", lambda: all(m["online"] for m in members(five).values()), 30)
check("the witness sees that all are there", True)
for nth in ("the first", "the second"):
    vms[active].stop()
    dead.append(active)
    since, old = time.time(), active
    active = complete(dead)
    wait("lightning", lambda: status(vms[active])["lightning"]["state"] == "ready", 120)
    check(f"{nth} active machine lost its power: {active} went on after {time.time() - since:.0f}s",
          status(vms[active])["lightning"]["pubkey"] == node)
print(f"\n{passed} checks passed")
