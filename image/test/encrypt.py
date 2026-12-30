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


def no_failed(what):
    units = [l.split()[0] for l in vm.ssh("systemctl list-units --failed --plain --no-legend").splitlines()]
    check(what, not units, "\n".join(f"{u}:\n" + vm.ssh(f"sudo journalctl -b -u {u} --no-pager -o short-monotonic | tail -12", check=False) for u in units))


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
    order = vm.ssh("sudo journalctl -b --no-pager -o cat")
    check("it began after bootctl was done with /boot", 0 < order.find("Finished systemd-boot-random-seed.service") < order.find("Starting raitaro-encrypt.service"))
    check("the secrets are gone from the plain disk",
          vm.ssh("test ! -e /var/lib/raitaro/encrypt-secret && echo gone") == "gone")
    vm.ssh(f"echo {recovery} | sudo cryptsetup open --test-passphrase "
           "/dev/disk/by-partlabel/raitaro-var")
    check("the recovery key opens the volume", True)
    check("the node survived the encryption",
          "Enctest" in vm.ssh("sudo raitaro status", check=False))
    no_failed("no failed units on the encryption boot")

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
    no_failed("no failed units after the reboot")

finally:
    vm.stop()

# A plan that was not carried out, as versions up to 0.5.7 left it behind: it must
# never run on a node that has been in use since, for it formats /data.
vm = VM("encstale", IMAGE, ram=2560, ssh=2231, web=4449, tpm=True).start()
try:
    vm.wait_ssh(240)
    vm.ssh("sudo raitaro setup --chain full --name Enctest --encrypt off", timeout=120)
    vm.ssh("""sudo sh -c 'echo precious > /data/marker
id() { blkid -s PARTUUID -o value /dev/disk/by-partlabel/raitaro-$1; }
printf "mode=tpm\\nvar-partuuid=$(id var)\\ndata-partuuid=$(id data)\\n" > /boot/raitaro-encrypt.conf
umask 077; printf "mode=tpm\\nrecovery=0000-1111-2222-3333-4444-5555-6666-7777\\n" > /var/lib/raitaro/encrypt-secret; sync'""")
    for again in ("the next boot", "the boot after it"):
        vm.reboot()
        vm.wait_ssh(180)
        check(f"an old plan: {again} leaves /data alone", vm.ssh("sudo cat /data/marker", check=False) == "precious"
              and "mapper" not in vm.ssh("findmnt -no SOURCE /data"))
        check("and the plan is gone", vm.ssh("sudo ls /boot/raitaro-encrypt.conf /var/lib/raitaro/encrypt-secret 2>/dev/null", check=False) == "")
        check("the desktop says that the disks are plain", "not encrypted" in vm.ssh("raitaro status --json"))
        no_failed("no failed units")
    print(f"\n{passed} checks passed")
finally:
    vm.stop()