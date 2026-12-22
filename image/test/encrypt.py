"""Disk encryption test (TPM mode, software TPM): the setup prepares the
encryption and shows the recovery key once; the machine reboots, and early on
that boot raitaro-encrypt.service turns /var and /data into LUKS volumes
before anything holds them; the boot comes up encrypted. A later boot shows
the steady state: the generator's cryptsetup units unlock through the TPM
with nothing asked. Used by ./test.sh encrypt, inside the build container."""
import re, sys
from vm import VM, wait

IMAGE = sys.argv[1]
passed = 0


def check(what, ok, detail=""):
    global passed
    if not ok:
        raise AssertionError(f"{what} {detail}")
    passed += 1
    print(f"ok   {what}", flush=True)


vm = VM("encrypt", IMAGE, ram=2560, ssh=2227, web=4445, tpm=True).start()
try:
    vm.wait_ssh(240)
    check("the machine came up with a TPM", "tpm0" in vm.ssh("ls /dev/"))

    # The setup chooses the encryption, stages the plan, and shows the key.
    out = vm.ssh("sudo raitaro setup --chain full --name Enctest --encrypt tpm", timeout=120)
    m = re.search(r"[0-9a-f]{4}(?:-[0-9a-f]{4}){7}", out)
    check("the setup shows the recovery key", bool(m), out[-120:])
    recovery = m.group(0) if m else ""

    # The setup reboots the machine; the encryption happens early on that
    # boot, and the boot comes up encrypted.
    boot1 = vm.ssh("cat /proc/sys/kernel/random/boot_id")
    wait("the setup reboot",
         lambda: (b := vm.ssh("cat /proc/sys/kernel/random/boot_id", check=False)) and b != boot1,
         240)
    vm.wait_ssh(120)
    check("the machine came up encrypted",
          "/dev/mapper/raitaro-var" in vm.ssh("grep ' /var ' /proc/mounts")
          and "/dev/mapper/raitaro-data" in vm.ssh("grep ' /data ' /proc/mounts"))
    check("the encryption unit ran",
          "active" in vm.ssh("systemctl is-active raitaro-encrypt.service"))
    check("the secrets are gone from the plain disk",
          vm.ssh("test ! -e /var/lib/raitaro/encrypt-secret && echo gone") == "gone")
    vm.ssh(f"echo {recovery} | sudo cryptsetup open --test-passphrase "
           "/dev/disk/by-partlabel/raitaro-var")
    check("the recovery key opens the volume", True)
    check("the node survived the encryption",
          "Enctest" in vm.ssh("sudo raitaro status", check=False))
    check("no failed units on the encryption boot",
          not vm.ssh("systemctl list-units --failed --plain --no-legend"))

    # The steady state: a reboot unlocks through the TPM, asked of nothing.
    vm.reboot()
    vm.wait_ssh(120)
    check("after a reboot /var and /data unlock through the TPM",
          "/dev/mapper/raitaro-var" in vm.ssh("grep ' /var ' /proc/mounts")
          and "/dev/mapper/raitaro-data" in vm.ssh("grep ' /data ' /proc/mounts"))
    check("the cryptsetup units did the unlocking",
          "active" in vm.ssh("systemctl is-active systemd-cryptsetup@raitaro-var.service")
          and "active" in vm.ssh("systemctl is-active systemd-cryptsetup@raitaro-data.service"))
    check("the node is still set up", "Enctest" in vm.ssh("sudo raitaro status", check=False))
    check("no failed units after the reboot",
          not vm.ssh("systemctl list-units --failed --plain --no-legend"))

    print(f"\n{passed} checks passed")
finally:
    vm.stop()