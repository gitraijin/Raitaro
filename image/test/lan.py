"""A virtual switch for test VMs, with cables that can be pulled, and a
Lightning peer that is not part of the cluster."""
import fcntl, json, os, pathlib, select, shutil, socket, struct, subprocess, threading
from vm import STATE, sh, wait

BIN = "/work/image/cache/bin/"
HOST = "10.55.0.1"


class Lan:
    def __init__(self, router=False):
        """router: the VMs reach the internet through this container."""
        self.vms, self.socks, self.cut = [], {}, set()
        self.tap = os.open("/dev/net/tun", os.O_RDWR)
        fcntl.ioctl(self.tap, 0x400454CA, struct.pack("16sH", b"lan0", 0x0002 | 0x1000))  # TAP, no header
        sh("ip", "addr", "add", HOST + "/24", "dev", "lan0")
        sh("ip", "link", "set", "lan0", "up")
        STATE.mkdir(parents=True, exist_ok=True)
        gateway = ["--dhcp-option=3"]
        if router:
            pathlib.Path("/proc/sys/net/ipv4/ip_forward").write_text("1")
            subprocess.run(["nft", "-f", "-"], check=True, text=True, input="table ip lan {\nchain p {\ntype nat hook postrouting priority 100;\nip saddr 10.55.0.0/24 oifname != lan0 masquerade\n}\nchain d {\ntype nat hook prerouting priority -100;\niifname lan0 ip daddr != 10.55.0.0/24 meta l4proto tcp redirect to :3129\n}\n}\n")
            subprocess.Popen(["python3", "/work/image/test/relay.py"])  # see there
            # A fast download fills the switch below, and everything else is lost.
            sh("tc", "qdisc", "replace", "dev", "lan0", "root", "tbf", "rate", "150mbit", "burst", "256k", "latency", "50ms")
            dns = next(l.split()[1] for l in open("/etc/resolv.conf") if l.startswith("nameserver"))
            gateway = [f"--dhcp-option=3,{HOST}", f"--dhcp-option=6,{dns}"]
        subprocess.Popen(["dnsmasq", "-k", "--port=0", "--interface=lan0", "--bind-interfaces", "--user=root", "--dhcp-range=10.55.0.100,10.55.0.200",
                          f"--dhcp-leasefile={STATE}/leases", *gateway] + [f"--dhcp-host=52:54:00:55:00:{10 + i},10.55.0.{10 + i}" for i in range(9)],
                         stderr=open(STATE / "dnsmasq.log", "w"))
        threading.Thread(target=self.run, daemon=True).start()

    def add(self, vm):
        n = len(self.vms)
        s = socket.socket(socket.AF_INET, socket.SOCK_DGRAM)
        s.bind(("127.0.0.1", 20000 + n))
        self.vms.append(vm)
        self.socks[n] = s
        return n

    def isolate(self, vm, *others):
        """Pull the cable between vm and other VMs. The test host still sees all."""
        for o in others: self.cut.add(frozenset((vm.n, o.n)))

    def heal(self): self.cut.clear()

    def run(self):
        while True:
            socks = dict(self.socks)
            fds = {s.fileno(): n for n, s in socks.items()}
            for fd in select.select([self.tap, *fds], [], [], 0.5)[0]:
                src = fds.get(fd)
                try:
                    frame = os.read(self.tap, 65536) if src is None else socks[src].recv(65536)
                except OSError:
                    continue
                dst, direct = frame[:5], frame[5] - 10
                known = dst == b"\x52\x54\x00\x55\x00"
                direct = int(f"{frame[5]:x}") - 10 if known else None
                for n, s in socks.items():
                    if n != src and (not known or n == direct) and frozenset((src, n)) not in self.cut:
                        try: s.sendto(frame, ("127.0.0.1", 21000 + n))
                        except OSError: pass
                if src is not None and not (known and direct in socks):
                    try: os.write(self.tap, frame)
                    except OSError: pass


class Peer:
    """bitcoind (regtest) and an lnd of somebody else."""
    def __init__(self):
        d = self.dir = STATE / "peer"
        shutil.rmtree(d, ignore_errors=True)
        (d / "btc").mkdir(parents=True)
        self.btc_args = [f"-datadir={d}/btc", "-regtest", "-rpcuser=u", "-rpcpassword=p"]
        subprocess.Popen([BIN + "bitcoind", *self.btc_args, "-server", "-txindex", "-fallbackfee=0.00001", f"-bind={HOST}:18444", "-rpcbind=127.0.0.1",
                          "-rpcallowip=127.0.0.1", "-zmqpubrawblock=tcp://127.0.0.1:28332", "-zmqpubrawtx=tcp://127.0.0.1:28333", "-printtoconsole=0"])
        wait("peer bitcoind", lambda: self.btc("getblockcount") == "0", 30)
        self.btc("createwallet", "w")
        self.mine(101)
        subprocess.Popen([BIN + "lnd", f"--lnddir={d}/lnd", "--bitcoin.regtest", "--bitcoin.node=bitcoind", "--bitcoind.rpchost=127.0.0.1:18443",
                          "--bitcoind.rpcuser=u", "--bitcoind.rpcpass=p", "--bitcoind.zmqpubrawblock=tcp://127.0.0.1:28332",
                          "--bitcoind.zmqpubrawtx=tcp://127.0.0.1:28333", "--noseedbackup", f"--listen={HOST}:9735", "--alias=stranger"],
                         stdout=open(d / "lnd.log", "w"), stderr=subprocess.STDOUT)
        self.pubkey = wait("peer lnd", lambda: self.ln("getinfo")["identity_pubkey"], 60)

    def btc(self, *a):
        return subprocess.run([BIN + "bitcoin-cli", *self.btc_args, *map(str, a)], check=True, capture_output=True, text=True).stdout.strip()

    def ln(self, *a):
        r = subprocess.run([BIN + "lncli", f"--lnddir={self.dir}/lnd", "--network=regtest", *map(str, a)], capture_output=True, text=True, timeout=60)
        if r.returncode: raise RuntimeError(r.stderr)
        return json.loads(r.stdout)

    def mine(self, n): self.btc("generatetoaddress", n, self.btc("getnewaddress"))
