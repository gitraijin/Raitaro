"""Installer test. Starts the ISO as a disc and as a USB stick, each with an empty
disk beside it: once a person answers the questions on the screen, once it goes
over ssh. Both machines must then come up on their own. Used by ./test.sh
installer, inside the build container."""
import concurrent.futures, hashlib, os, sys, time
from vm import VM, wait, db_auth_cert

ISO = sys.argv[1]
EXPECTED_FP = os.environ.get("RAITARO_EXPECTED_CERT_SHA256", "").lower()
passed = 0


def check(what, ok, detail=""):
    global passed
    if not ok:
        raise AssertionError(f"{what} {detail}")
    passed += 1
    print(f"ok   {what}", flush=True)


def first(vm, how):
    """The installed machine: the medium is out, the disk starts."""
    vm.stop()
    vm.iso = None
    vm.start()
    vm.wait_ssh(300)
    check(f"{how}: the installed machine comes up", True)
    wait("services", lambda: vm.ssh("systemctl is-active raitarod docker") == "active\nactive", 90)
    mounts = vm.ssh("cut -d' ' -f2 /proc/mounts").split("\n")
    check(f"{how}: it has /var and /data, and nothing failed", "/var" in mounts and "/data" in mounts
          and not vm.ssh("systemctl list-units --failed --plain --no-legend"))
    if EXPECTED_FP:
        auth = bytes.fromhex(vm.ssh("sudo od -An -tx1 /boot/loader/keys/auto/db.auth | tr -d ' \\n'"))
        check(f"{how}: it carries the expected signing key", hashlib.sha256(db_auth_cert(auth)[4]).hexdigest() == EXPECTED_FP)


def disc():
    vm = VM("install-disc", None, ram=2048, ssh=2228, web=4447, iso=ISO).start()
    try:
        vm.wait_ssh(240)
        check("disc: the installer starts with 2 GB of memory", True)
        wait("the screen", lambda: vm.ssh("systemctl is-active raitaro-installer@tty1") == "active", 30)
        time.sleep(3)
        screen = vm.ssh("sudo cat /dev/vcs1 | fold -w \"$(sudo stty -F /dev/tty1 size | cut -d' ' -f2)\"")
        check("disc: the screen offers the empty disk and nothing else", "1) /dev/vda" in screen and "2) " not in screen, screen)
        vm.screenshot("questions")
        vm.keys("1\n")
        time.sleep(1)
        vm.keys("n\n")   # no: nothing happens
        time.sleep(1)
        check("disc: a no leaves the disk alone", not vm.ssh("sudo head -c 1M /dev/vda | tr -d '\\0' | head -c 9"))
        vm.keys("\n1\n")
        time.sleep(1)
        vm.keys("y\n")
        wait("the copy", lambda: "Take the installer out" in vm.ssh("sudo cat /dev/vcs1"), 900)
        vm.screenshot("done")
        check("disc: installed from the screen", True)
        first(vm, "disc")
    finally:
        vm.stop()


def stick():
    vm = VM("install-stick", None, ram=2048, ssh=2229, web=4448, iso=ISO, usb=True).start()
    try:
        vm.wait_ssh(240)
        wait("the medium", lambda: vm.ssh("mountpoint -q /run/raitaro/medium && echo yes") == "yes", 60)
        own = vm.ssh("findmnt -no SOURCE /run/raitaro/medium")
        check("stick: the installer starts and finds its image", own.startswith("/dev/sd"), own)
        # A login can be faster than a slow stick: the installer waits for its medium.
        vm.ssh("sudo systemctl stop run-raitaro-medium.mount && ! mountpoint -q /run/raitaro/medium")
        r = vm.ssh("printf '1\\nn\\n' | sudo raitaro-install 2>&1", check=False)
        check("stick: it does not offer itself", "/dev/vda" in r and "/dev/sd" not in r, r)
        out = vm.ssh("sudo raitaro-install --disk /dev/vda --yes", timeout=900)
        check("stick: installed over ssh", "is ready" in out, out[-200:])
        first(vm, "stick")
    finally:
        vm.stop()


with concurrent.futures.ThreadPoolExecutor() as pool:
    for f in [pool.submit(disc), pool.submit(stick)]:
        f.result()
print(f"\n{passed} checks passed")
