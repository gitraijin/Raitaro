"""Disks for the data: /data moves onto a RAID of its own while the node works,
the array loses a disk, gets a new one and grows, and what goes wrong before the
change leaves the old data in charge. With "encrypted" the same move on a
machine with encrypted disks. Used by ./test.sh storage, in the build container."""
import json, pathlib, re, sys, time
from vm import VM, sh, wait, STATE

IMAGE = sys.argv[1]
DISKS = pathlib.Path("/work/image/test/state-disks")


def check(what, ok, detail=""):
    if not ok:
        raise AssertionError(f"{what} {detail}")
    print(f"ok   {what}", flush=True)


def disks(name, n, size="5G"):
    DISKS.mkdir(exist_ok=True)
    out = []
    for i in range(n):
        p = DISKS / f"{name}{i}.qcow2"
        p.unlink(missing_ok=True)
        sh("qemu-img", "create", "-q", "-f", "qcow2", p, size)
        out.append(p)
    return out


def raitaro(vm, args, **kw):
    return vm.ssh("sudo raitaro " + args, **kw)


ASK = """import http.client, socket, sys
c = http.client.HTTPConnection("x", timeout=30)
c.sock = socket.socket(socket.AF_UNIX)
c.sock.connect("/run/raitaro/api.sock")
c.request("GET", "/api/v1" + sys.argv[1])
print(c.getresponse().read().decode())"""


def api(vm, path):
    return json.loads(vm.ssh(f"sudo python3 - {path}", stdin=ASK))


def storage(vm):
    return api(vm, "/storage")[0]


def job_ends(vm, phase=None, seconds=240):
    def f():
        j = storage(vm).get("job")
        if j and j.get("error"):
            raise SystemExit("the job failed: " + j["error"])
        return (j or {}).get("phase") == phase
    wait(f"the disks ({phase or 'idle'})", f, seconds)


def source(vm):
    return vm.ssh("findmnt -no SOURCE /data", check=False)


def ready(vm):
    wait("lnd asks for a wallet", lambda: api(vm, "/status")["lightning"]["state"] == "no-wallet", 240)


def hard_reboot_wait(vm, boots=1, seconds=300):
    """After "disks finish": the boot that moves, and the one after it."""
    wait("the machine on its new disks", lambda: "md" in source(vm) or "raitaro-pool" in source(vm), seconds)
    vm.wait_ssh(120)


def move(vm, what):
    raitaro(vm, "disks finish")
    hard_reboot_wait(vm)
    ready(vm)
    check(f"{what}: /data comes from the new disks", True)


def plain():
    extra = disks("plain", 4)
    vm = VM("storage", IMAGE, ram=3072, ssh=2231, web=4451, extra_disks=extra).start()
    try:
        vm.wait_ssh(240)
        vm.ssh("sudo raitaro setup --chain prune --network regtest --name Disks", timeout=120)
        ready(vm)
        vm.ssh("sudo sh -c 'mkdir -p /data/files; head -c 300M /dev/urandom > /data/files/big; chown 1000:1000 /data/files/big; python3 -c \"import os; os.setxattr(\\\"/data/files/big\\\", \\\"user.x\\\", b\\\"1\\\")\"; ln /data/files/big /data/files/link'")
        total = vm.ssh("sha256sum /data/files/big").split()[0]
        s = storage(vm)
        check("the disks are listed, the system one apart", [d.get("use", "") for d in s["disks"]] == ["system", "", "", "", ""], s["disks"])
        check("a disk in use is refused", "in use" in raitaro(vm, "disks create single vda 2>&1", check=False))
        check("too few disks are refused", "needs 3" in raitaro(vm, "disks create raid5 vdb vdc 2>&1", check=False))
        check("finish without a copy is refused", "not ready" in raitaro(vm, "disks finish 2>&1", check=False))

        raitaro(vm, "disks create raid1 vdb vdc")
        job_ends(vm, "ready")
        check("the copy is made while the node works", "vda" in source(vm) and storage(vm)["pool"]["level"] == "raid1")
        raitaro(vm, "disks cancel")
        job_ends(vm)
        check("given up: the disks are free again", [d.get("use", "") for d in storage(vm)["disks"]][1:3] == ["", ""])

        raitaro(vm, "disks create raid1 vdb vdc")
        job_ends(vm, "ready")
        # A plan with a wrong file system: the move cannot work.
        vm.ssh("sudo sh -c 'cp /boot/raitaro-storage.conf /var/lib/good.conf; sed -i s/^uuid=.*/uuid=0000/ /boot/raitaro-storage.conf'")
        boot = vm.ssh("cat /proc/sys/kernel/random/boot_id")
        # A round of the copy ran before the edit, so the job still says ready.
        raitaro(vm, "disks finish")
        wait("the reboot", lambda: vm.ssh("cat /proc/sys/kernel/random/boot_id") != boot, 200)
        ready(vm)
        s = storage(vm)
        check("a move that fails leaves the old data in charge", "vda" in source(vm) and s["plan"] == "copy" and s["job"]["error"], s)
        vm.ssh("sudo sh -c 'cp /var/lib/good.conf /boot/raitaro-storage.conf; echo later > /data/files/later'")
        raitaro(vm, "disks copy")
        job_ends(vm, "ready")
        vm.ssh("sudo sh -c 'echo last > /data/files/last'")
        move(vm, "raid1")
        check("everything came along", vm.ssh("sha256sum /data/files/big").split()[0] == total
              and vm.ssh("cat /data/files/later /data/files/last") == "later\nlast"
              and vm.ssh("stat -c '%u %h' /data/files/big") == "1000 2" and vm.ssh("sudo python3 -c 'import os; print(os.listxattr(\"/data/files/big\"))'") == "['user.x']")
        check("no failed units", not (f := vm.ssh("systemctl list-units --failed --plain --no-legend")), f)
        wait("the first copy is done", lambda: storage(vm)["pool"].get("doing", "") == "", 300)

        # Swap one while everything works, then lose one.
        raitaro(vm, "disks replace vdc vdd")
        job_ends(vm)
        s = storage(vm)
        check("a disk is swapped", s["pool"]["state"] == "ok" and s["pool"]["disks"] == 2 and [d.get("use", "") for d in s["disks"]][2:4] == ["", "pool"], s)
        vm.stop()
        gone, vm.extra_disks[0] = vm.extra_disks[0], str(disks("fresh", 1)[0])
        vm.start()
        vm.wait_ssh(240)
        ready(vm)
        s = storage(vm)
        check("it starts with a disk missing, and says so", s["pool"]["state"] == "degraded" and s["pool"]["missing"] == 1
              and "missing" in vm.ssh("sudo raitaro status 2>&1", check=False), s)
        raitaro(vm, "disks add vdb")
        job_ends(vm)
        check("a new disk takes the place", storage(vm)["pool"]["state"] == "ok", storage(vm))
        raitaro(vm, "disks add vdc")
        job_ends(vm)
        check("a third mirror joins", storage(vm)["pool"]["disks"] == 3)
        vm.reboot()
        ready(vm)
        check("after a restart all is there", storage(vm)["pool"]["state"] == "ok" and vm.ssh("sha256sum /data/files/big").split()[0] == total)
        # All of them gone: /data must not come from the old partition.
        wait("the old copy is wiped", lambda: "old=wiped" in vm.ssh("sudo cat /boot/raitaro-storage.conf"), 800)
        check("the old partition is empty", not vm.ssh("sudo blkid -p -s TYPE -o value /dev/disk/by-partlabel/raitaro-data", check=False))
        vm.stop()
        vm.extra_disks = []
        vm.start()
        vm.wait_ssh(300)
        time.sleep(20)
        check("without its disks nothing starts on an old copy", source(vm) == ""
              and vm.ssh("systemctl is-active lnd bitcoind raitaro-postgres", check=False).split() == ["inactive"] * 3,
              source(vm) + vm.ssh("systemctl is-active lnd bitcoind raitaro-postgres", check=False))
        check("and the status says why", "did not come up" in vm.ssh("sudo raitaro status 2>&1", check=False), vm.ssh("sudo raitaro status 2>&1", check=False))
    finally:
        vm.stop()


def grow():
    vm = VM("grow", IMAGE, ram=3072, ssh=2232, web=4452, extra_disks=disks("grow", 4)).start()
    try:
        vm.wait_ssh(240)
        vm.ssh("sudo raitaro setup --chain prune --network regtest --name Grow", timeout=120)
        ready(vm)
        raitaro(vm, "disks create raid5 vdb vdc vdd")
        job_ends(vm, "ready")
        move(vm, "raid5")
        wait("the first round is done", lambda: storage(vm)["pool"].get("doing", "") == "", 400)
        before = storage(vm)["total"]
        raitaro(vm, "disks add vde")
        job_ends(vm, seconds=900)
        s = storage(vm)
        check("raid5 grows by a disk", s["pool"]["disks"] == 4 and s["total"] > before * 1.3, s)
        check("no failed units", not (f := vm.ssh("systemctl list-units --failed --plain --no-legend")), f)
    finally:
        vm.stop()


def encrypted():
    vm = VM("stocrypt", IMAGE, ram=3072, ssh=2233, web=4453, tpm=True, extra_disks=disks("crypt", 2)).start()
    try:
        vm.wait_ssh(240)
        boot = vm.ssh("cat /proc/sys/kernel/random/boot_id")
        vm.ssh("sudo raitaro setup --chain prune --network regtest --name Crypt --encrypt tpm", timeout=120)
        wait("the reboot of the setup", lambda: vm.ssh("cat /proc/sys/kernel/random/boot_id") != boot, 300)
        ready(vm)
        out = raitaro(vm, "disks create single vdb")
        m = re.search(r"[0-9a-f]{4}(?:-[0-9a-f]{4}){7}", out)
        check("the recovery key of the new disks is shown", bool(m), "no key in the output")
        job_ends(vm, "ready")
        move(vm, "encrypted")
        s = storage(vm)
        check("the new disks are encrypted", source(vm) == "/dev/mapper/raitaro-pool" and s["pool"]["encrypted"], s)
        vm.ssh("sudo cryptsetup open --test-passphrase /dev/md/raitaro-data", stdin=m.group(0))
        check("the recovery key opens them", True)
        raitaro(vm, "disks add vdc")
        job_ends(vm)
        s = storage(vm)
        check("a single disk becomes a mirror", s["pool"]["level"] == "raid1" and s["pool"]["disks"] == 2 and s["pool"]["state"] == "ok", s)
        check("no failed units", not (f := vm.ssh("systemctl list-units --failed --plain --no-legend")), f)
    finally:
        vm.stop()


for part in sys.argv[2:] or ["plain", "grow", "encrypted"]:
    {"plain": plain, "grow": grow, "encrypted": encrypted}[part]()
print("all good")
for p in DISKS.glob("*.qcow2"):
    if p.name.startswith(tuple({"encrypted": "crypt"}.get(a, a) for a in sys.argv[2:]) or ("plain", "grow", "crypt", "fresh")):
        p.unlink()
