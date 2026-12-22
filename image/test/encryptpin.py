"""TPM-with-PIN encryption test. The setup prepares the encryption with a PIN
and shows the recovery key once; the machine reboots, and early on that boot
raitaro-encrypt.service encrypts /var and /data, enrolling the TPM with the
chosen PIN -- cryptenroll reads the new PIN from the NEWPIN environment
variable, because with no terminal it would otherwise wait at the password
agent forever. The recovery key still opens the volumes. Used by
./test.sh encrypt-pin, inside the build container."""
import re, sys, time
from vm import VM, wait

IMAGE = sys.argv[1]
PIN = "123456"
passed = 0


def check(what, ok, detail=""):
    global passed
    if not ok:
        raise AssertionError(f"{what} {detail}")
    passed += 1
    print(f"ok   {what}", flush=True)


vm = VM("encryptpin", IMAGE, ram=2560, ssh=2230, web=4449, tpm=True).start()
try:
    vm.wait_ssh(240)
    check("the machine came up with a TPM", "tpm0" in vm.ssh("ls /dev/"))

    out = vm.ssh(f"sudo raitaro setup --chain full --name Enctest "
                 f"--encrypt tpm-pin --encrypt-pin {PIN}", timeout=120)
    m = re.search(r"[0-9a-f]{4}(?:-[0-9a-f]{4}){7}", out)
    check("the setup shows the recovery key", bool(m), out[-120:])
    recovery = m.group(0) if m else ""

    # The setup reboots; the encryption happens early on that boot, and the
    # TPM is enrolled with the PIN from the NEWPIN environment.
    boot1 = vm.ssh("cat /proc/sys/kernel/random/boot_id")
    wait("the setup reboot",
         lambda: (b := vm.ssh("cat /proc/sys/kernel/random/boot_id", check=False)) and b != boot1,
         240)
    vm.wait_ssh(180)
    check("the machine came up encrypted",
          "/dev/mapper/raitaro-var" in vm.ssh("grep ' /var ' /proc/mounts")
          and "/dev/mapper/raitaro-data" in vm.ssh("grep ' /data ' /proc/mounts"))
    check("the encryption unit ran",
          "active" in vm.ssh("systemctl is-active raitaro-encrypt.service"))
    dump = vm.ssh("sudo cryptsetup luksDump /dev/disk/by-partlabel/raitaro-var 2>/dev/null")
    check("the TPM was enrolled on the volume", "tpm2" in dump.lower(), dump[-160:])
    vm.ssh(f"echo {recovery} | sudo cryptsetup open --test-passphrase "
           "/dev/disk/by-partlabel/raitaro-var")
    check("the recovery key opens the volume", True)
    check("no failed units on the encryption boot",
          not vm.ssh("systemctl list-units --failed --plain --no-legend"))

    # The steady state: a reset boots the encrypted system; the cryptsetup
    # units unlock through the TPM, which for tpm-pin also wants the PIN, so
    # the machine waits at the console instead of coming up on its own.
    vm.qmp({"execute": "system_reset"})
    asked = False
    for _ in range(24):
        time.sleep(5)
        if "token PIN" in (vm.dir / "serial.log").read_text(errors="replace"):
            asked = True
            break
    check("the steady-state boot waits for the PIN at the console", asked)

    print(f"\n{passed} checks passed")
finally:
    vm.stop()