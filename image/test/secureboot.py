"""Secure Boot test: the image boots with its own signing key, enrolls it on
the first boot and stays locked afterwards. Works with the test key and with
release keys (RAITARO_SIGN_KEY/RAITARO_SIGN_CERT). Used by ./test.sh
secureboot, inside the build container, with the OVMF firmware that carries
the Secure Boot variables (the plain one does not create them, and then
nothing enrolls)."""
import hashlib, os, pathlib, struct, subprocess, sys
from vm import VM, wait, db_auth_cert

IMAGE = sys.argv[1]
passed = 0
EXPECTED_FP = os.environ.get("RAITARO_EXPECTED_CERT_SHA256", "").lower()


def check(what, ok, detail=""):
    global passed
    if not ok:
        raise AssertionError(f"{what} {detail}")
    passed += 1
    print(f"ok   {what}", flush=True)


def sh(*a):
    subprocess.run([str(x) for x in a], check=True)


def push(vm, local, remote):
    """Copy a file to the machine (vm.ssh is text-only, this is not)."""
    with open(local, "rb") as f:
        subprocess.run(["ssh", "-i", str(vm.key), "-p", str(vm.ssh_port),
                        "-o", "StrictHostKeyChecking=no", "-o", "UserKnownHostsFile=/dev/null",
                        "-o", "LogLevel=ERROR", "-o", "ConnectTimeout=5",
                        f"raitaro@{vm.ip}", f"cat > {remote}"],
                       stdin=f, check=True, timeout=300)


def var_hex(vm, name):
    return vm.ssh(f"sudo od -An -tx1 /sys/firmware/efi/efivars/{name}-* 2>/dev/null | tr -d ' \\n'",
                  check=False)


vm = VM("secureboot", IMAGE, ram=2560, ssh=2226, web=4444,
        firmware="OVMF_CODE_4M.secboot.fd").start()
try:
    # The first boot enrolls the signing keys and reboots itself (systemd-boot);
    # wait_ssh waits through that.
    vm.wait_ssh(240)
    check("the machine came up after enrolling its keys", True)

    check("Secure Boot is on", var_hex(vm, "SecureBoot").endswith("01"), var_hex(vm, "SecureBoot"))
    # The image carries its signing certificate in /boot/loader/keys/auto/db.auth;
    # whatever key signed the build, that certificate is what db must hold. With
    # RAITARO_EXPECTED_CERT_SHA256 set (test.sh passes it), the certificate must
    # also be the expected key, so a green run says which key signed the image.
    raw = bytes.fromhex(vm.ssh("sudo od -An -tx1 /boot/loader/keys/auto/db.auth | tr -d ' \\n'"))
    sig_type, list_size, header_size, data_size, cert = db_auth_cert(raw)
    check("db.auth holds one x509 certificate",
          header_size == 0 and list_size == data_size + 28
          and data_size == len(cert) + 16
          and sig_type.hex() == "a159c0a5e494a74a87b5ab155c2bf072",
          f"type={sig_type.hex()} list={list_size} data={data_size} cert={len(cert)}")
    subject = subprocess.run(["openssl", "x509", "-noout", "-subject", "-inform", "DER"],
                             input=cert, capture_output=True).stdout.decode().strip()
    print(f"     the signing certificate is: {subject}", flush=True)
    if EXPECTED_FP:
        fp = hashlib.sha256(cert).hexdigest()
        check("the certificate is the expected signing key", fp == EXPECTED_FP,
              f"sha256 {fp}, expected {EXPECTED_FP}")
    else:
        print("     no expected fingerprint given, the key is not pinned", flush=True)
    check("the signing certificate is in db", cert[:120].hex() in var_hex(vm, "db"), subject)
    check("the kernel knows it", "Secure boot enabled" in
          vm.ssh("sudo journalctl -b -k --no-pager -o cat", check=False))
    check("no failed units", not vm.ssh("systemctl list-units --failed --plain --no-legend"))
    serial = (vm.dir / "serial.log").read_text(errors="replace")
    check("systemd-boot enrolled the keys", "successfully enrolled" in serial)

    vm.reboot()
    vm.wait_ssh(120)
    check("it boots locked and stays up",
          var_hex(vm, "SecureBoot").endswith("01")
          and not vm.ssh("systemctl list-units --failed --plain --no-legend"))

    # The modules built by image/nvidia.sh carry the key of the image; without a
    # card the driver finds nothing to do, but the kernel has to let it in.
    out = vm.ssh("sudo modprobe nvidia 2>&1", check=False)
    check("the kernel takes the NVIDIA modules", "No such device" in out, out)

    # A boot image signed with another key must be refused by the firmware.
    work = vm.dir / "otherkey"
    work.mkdir()
    uki = pathlib.Path(IMAGE).with_suffix(".efi")
    data = bytearray(uki.read_bytes())
    pe = struct.unpack_from("<I", data, 0x3C)[0]
    # the certificate table sits at data directory entry 4, at the file's end
    cert_rva = struct.unpack_from("<I", data, pe + 24 + 112 + 32)[0]
    (work / "uki.efi").write_bytes(bytes(data[:cert_rva]))
    sh("openssl", "req", "-new", "-x509", "-newkey", "rsa:2048", "-sha256", "-days", "30", "-nodes",
       "-keyout", work / "b.key", "-out", work / "b.crt", "-subj", "/CN=Other Test Key")
    sh("sbsign", "--key", work / "b.key", "--cert", work / "b.crt",
       "--output", work / "uki-b.efi", work / "uki.efi")
    name = vm.ssh("sudo ls /boot/EFI/Linux/ | head -1")
    push(vm, work / "uki-b.efi", "/tmp/uki-b.efi")
    vm.ssh(f"sudo cp /tmp/uki-b.efi /boot/EFI/Linux/{name} && sync")
    # this reboot must not come back up -- no waiting for a boot id here
    vm.ssh("sudo systemctl reboot", check=False)
    try:
        vm.wait_ssh(90)
        refused = False
    except TimeoutError:
        refused = True
    check("a boot image with another key is refused", refused)

    print(f"\n{passed} checks passed")
finally:
    vm.stop()