"""Runs a Raitaro image in QEMU. Used by boot.py, inside the build container."""
import base64, http.client, json, pathlib, shutil, socket, ssl, subprocess, time

STATE = pathlib.Path("/work/image/test/state")


class VM:
    def __init__(self, name, image, size="60G", ram=4096, ssh=2222, web=4443, lan=None,
                 firmware="OVMF_CODE_4M.fd", tpm=False, extra_disks=None, boot_disk=None,
                 iso=None, usb=False):
        self.dir = STATE / name
        shutil.rmtree(self.dir, ignore_errors=True)
        self.dir.mkdir(parents=True)
        self.ram, self.ssh_port, self.web_port, self.proc = ram, ssh, web, None
        self.name, self.lan, self.ip = name, lan, "127.0.0.1"
        self.firmware, self.tpm = firmware, tpm
        if lan:
            self.n = lan.add(self)
            self.ip, self.ssh_port, self.web_port = f"10.55.0.{10 + self.n}", 22, 443
        self.key = self.dir / "key"
        sh("ssh-keygen", "-q", "-t", "ed25519", "-N", "", "-f", self.key)
        # extra_disks are further disks this machine sees (the installer test
        # gives it an empty disk to write Raitaro to); boot_disk starts from a
        # disk that already exists instead of a fresh copy of an image.
        self.extra_disks = [str(p) for p in (extra_disks or [])]
        # iso: the installer, as a disc or as a stick, next to an empty disk.
        # The disk has a place in the boot order from the start: the firmware puts one that
        # was empty at first behind its own shell.
        self.iso, self.usb, self.first = iso, usb, ",bootindex=1" if iso else ""
        if iso:
            self.disk = self.dir / "disk.qcow2"
            sh("qemu-img", "create", "-q", "-f", "qcow2", self.disk, size)
        elif boot_disk:
            self.disk = pathlib.Path(boot_disk)
        else:
            self.disk = self.dir / "disk.qcow2"
            sh("qemu-img", "create", "-q", "-f", "qcow2", "-F", "qcow2", "-b", image, self.disk, size)
        shutil.copy("/usr/share/OVMF/OVMF_VARS_4M.fd", self.dir / "vars.fd")

    def start(self):
        if self.lan:
            nic = ["-netdev", f"dgram,id=lan,local.type=inet,local.host=127.0.0.1,local.port={21000 + self.n},"
                   f"remote.type=inet,remote.host=127.0.0.1,remote.port={20000 + self.n}",
                   "-device", f"virtio-net-pci,netdev=lan,mac=52:54:00:55:00:{10 + self.n}"]
        else:
            nic = ["-nic", f"user,model=virtio,hostfwd=tcp:127.0.0.1:{self.ssh_port}-:22,hostfwd=tcp:127.0.0.1:{self.web_port}-:443"]
        cred = base64.b64encode((self.dir / "key.pub").read_bytes()).decode()
        if self.tpm:
            # The software TPM, the way the qemu docs say it: qemu talks to
            # the control socket; the data channel travels over it.
            (self.dir / "swtpm-state").mkdir()
            self.swtpm = subprocess.Popen([
                "swtpm", "socket", "--tpm2", "--tpmstate", f"dir={self.dir}/swtpm-state",
                "--ctrl", f"type=unixio,path={self.dir}/swtpm.ctrl",
                "--log", f"file={self.dir}/swtpm.log"])
            wait("swtpm socket", lambda: (self.dir / "swtpm.ctrl").exists(), 30)
            tpm = ["-chardev", f"socket,id=chrtpm,path={self.dir}/swtpm.ctrl",
                   "-tpmdev", "emulator,id=tpm0,chardev=chrtpm",
                   "-device", "tpm-tis,tpmdev=tpm0"]
        else:
            tpm = []
        medium = []
        if self.iso:
            medium = ["-drive", f"if=none,id=medium,format=raw,readonly=on,file={self.iso}", "-device",
                      *(["qemu-xhci", "-device", "usb-storage,drive=medium,bootindex=0"] if self.usb else ["ide-cd,drive=medium,bootindex=0"])]
        self.proc = subprocess.Popen([str(a) for a in (
            "qemu-system-x86_64", "-machine", "q35,accel=kvm", "-cpu", "host", "-smp", 4, "-m", self.ram,
            "-uuid", f"5f0c2a52-0c1e-4c1b-9d0a-7a1f1d7e2b{getattr(self, 'n', 1):02}",
            "-drive", f"if=pflash,format=raw,readonly=on,file=/usr/share/OVMF/{self.firmware}",
            "-drive", f"if=pflash,format=raw,file={self.dir}/vars.fd",
            "-drive", f"if=none,id=disk,format=qcow2,file={self.disk},discard=unmap,detect-zeroes=unmap,cache=unsafe",
            "-device", f"virtio-blk-pci,drive=disk{self.first}",
            *(x for ed in self.extra_disks
              for x in ("-drive", f"if=virtio,format=qcow2,file={ed},discard=unmap,detect-zeroes=unmap,cache=unsafe")),
            *medium, *nic, *tpm,
            "-smbios", f"type=11,value=io.systemd.credential.binary:raitaro.ssh_key={cred}",
            "-device", "virtio-rng-pci", "-vga", "std", "-display", "none",
            "-serial", f"file:{self.dir}/serial.log",
            "-qmp", f"unix:{self.dir}/qmp.sock,server=on,wait=off")],
            stdout=open(self.dir / "qemu.log", "a"), stderr=subprocess.STDOUT)
        return self

    def qmp(self, *commands):
        with socket.socket(socket.AF_UNIX) as s:
            s.connect(str(self.dir / "qmp.sock"))
            f = s.makefile("rw")
            f.readline()
            for c in ({"execute": "qmp_capabilities"},) + commands:
                f.write(json.dumps(c) + "\n"); f.flush()
                while "event" in (r := json.loads(f.readline())):
                    pass
                if "error" in r:
                    raise RuntimeError(r["error"])

    def keys(self, text):
        names = {"\n": "ret", " ": "spc", "-": "minus"}
        for ch in text:
            self.qmp({"execute": "send-key", "arguments": {"keys": [{"type": "qcode", "data": names.get(ch, ch)}]}})
            time.sleep(0.05)

    def screenshot(self, name):
        path = self.dir / f"{name}.png"
        self.qmp({"execute": "screendump", "arguments": {"filename": str(path), "format": "png"}})
        return path

    def ssh(self, command, check=True, stdin=None, timeout=60):
        r = subprocess.run(["ssh", "-i", str(self.key), "-p", str(self.ssh_port), "-o", "StrictHostKeyChecking=no",
                            "-o", "UserKnownHostsFile=/dev/null", "-o", "LogLevel=ERROR", "-o", "ConnectTimeout=5",
                            f"raitaro@{self.ip}", command], input=stdin, capture_output=True, text=True, timeout=timeout)
        if check and r.returncode:
            raise RuntimeError(f"{command}: exit {r.returncode}: {r.stdout}{r.stderr}")
        return r.stdout.strip()

    def wait_ssh(self, seconds=120):
        wait("ssh", lambda: self.ssh("echo up") == "up", seconds)

    def reboot(self):
        boot = self.ssh("cat /proc/sys/kernel/random/boot_id")
        self.ssh("sudo systemctl reboot", check=False)
        wait("reboot", lambda: self.ssh("cat /proc/sys/kernel/random/boot_id") not in ("", boot), 180)

    def stop(self):
        if self.proc and self.proc.poll() is None:
            self.proc.kill()
            self.proc.wait()
        if getattr(self, "swtpm", None) and self.swtpm.poll() is None:
            self.swtpm.kill()
            self.swtpm.wait()


class Web:
    """A browser with a cookie."""
    def __init__(self, vm): self.vm, self.cookie, self.cert = vm, "", b""
    def call(self, method, path, body=None):
        c = http.client.HTTPSConnection(self.vm.ip, self.vm.web_port, context=ssl._create_unverified_context(), timeout=90)
        c.connect()
        self.cert = c.sock.getpeercert(True)
        h = {"Content-Type": "application/json"}
        if self.cookie: h["Cookie"] = self.cookie
        c.request(method, "/api/v1" + path, json.dumps(body) if body is not None else None, h)
        r = c.getresponse()
        if sc := r.getheader("Set-Cookie"): self.cookie = sc.split(";")[0]
        return r.status, json.loads(r.read())


def sh(*a):
    subprocess.run([str(x) for x in a], check=True)


def wait(what, f, seconds):
    end, last = time.time() + seconds, None
    while time.time() < end:
        try:
            if r := f():
                return r
        except Exception as e:
            last = e
        time.sleep(1)
    raise TimeoutError(f"{what}: not after {seconds}s ({last})")


def db_auth_cert(auth):
    """The certificate an sbvarsign .auth file carries, as an image keeps it in
    /boot/loader/keys/auto/db.auth. The file is an EFI time, a monotonic counter,
    a PKCS#7 auth info of dwLength bytes, and then the EFI signature list that
    gets enrolled: the x509 GUID, the list size, a zero header size, the
    signature data size, a zero owner GUID, and the DER to the end of the file.
    Returns (sig_type, list_size, header_size, data_size, cert)."""
    esl = 16 + int.from_bytes(auth[16:20], "little")
    sig_type = auth[esl:esl + 16]
    list_size = int.from_bytes(auth[esl + 16:esl + 20], "little")
    header_size = int.from_bytes(auth[esl + 20:esl + 24], "little")
    data_size = int.from_bytes(auth[esl + 24:esl + 28], "little")
    return sig_type, list_size, header_size, data_size, auth[esl + 44:]
