"""USB installer test. Boots the installer image with an empty disk beside it,
writes Raitaro to that disk, and boots what it wrote: the stick installs a
machine that comes up on its own. Used by ./test.sh installer, inside the
build container."""
import hashlib, os, pathlib, sys
from vm import VM, wait, sh, STATE, db_auth_cert

INSTALLER = sys.argv[1]
TARGET = STATE / "installer-target.qcow2"
passed = 0
EXPECTED_FP = os.environ.get("RAITARO_EXPECTED_CERT_SHA256", "").lower()


def check(what, ok, detail=""):
    global passed
    if not ok:
        raise AssertionError(f"{what} {detail}")
    passed += 1
    print(f"ok   {what}", flush=True)


# A fresh, empty disk is what the installer writes to.
if TARGET.exists():
    TARGET.unlink()
sh("qemu-img", "create", "-q", "-f", "qcow2", TARGET, "60G")

vm = VM("install-a", INSTALLER, ram=2048, ssh=2228, web=4447,
        extra_disks=[TARGET]).start()
try:
    vm.wait_ssh(240)
    check("the installer came up", True)
    check("the installer sees the empty disk to write to",
          vm.ssh("test -b /dev/vdb && echo yes") == "yes")

    out = vm.ssh("sudo raitaro-install --disk /dev/vdb --yes", timeout=600)
    check("the install writes the seed and reports the disk ready",
          "is ready" in out, out[-200:])
    # What was written carries a bootable system: the disk now begins with the
    # GUID partition table the seed brought. dd and head are coreutils, which
    # every Raitaro has; reading the device needs sudo.
    sig = vm.ssh("sudo dd if=/dev/vdb bs=512 skip=1 count=1 2>/dev/null | head -c 8")
    check("the new disk starts with the seed's partition table",
          sig == "EFI PART", repr(sig))
    vm.ssh("sync")
finally:
    vm.stop()

# Boot what was written: it must come up as a Raitaro machine of its own.
vm2 = VM("install-b", None, ram=4096, ssh=2229, web=4448, boot_disk=TARGET).start()
try:
    vm2.wait_ssh(300)
    check("the installed machine comes up", True)
    var = vm2.ssh("grep -c ' /var ' /proc/mounts")
    data = vm2.ssh("grep -c ' /data ' /proc/mounts")
    check("it mounted /var and /data", var == "1" and data == "1", f"var={var} data={data}")
    check("its node service is running",
          "active" in vm2.ssh("systemctl is-active raitarod"))
    check("no unit failed on it",
          not vm2.ssh("systemctl list-units --failed --plain --no-legend"))
    # What was written must carry the signing key the tests expect -- the seed
    # may have been built with another key (test.sh pins the expected one).
    if EXPECTED_FP:
        auth = bytes.fromhex(vm2.ssh("sudo od -An -tx1 /boot/loader/keys/auto/db.auth | tr -d ' \\n'"))
        fp = hashlib.sha256(db_auth_cert(auth)[4]).hexdigest()
        check("the installed machine carries the expected signing key",
              fp == EXPECTED_FP, f"sha256 {fp}, expected {EXPECTED_FP}")
    else:
        print("     no expected fingerprint given, the seed's key is not pinned",
              flush=True)
    print(f"\n{passed} checks passed")
finally:
    vm2.stop()