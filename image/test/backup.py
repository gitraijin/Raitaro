"""Backups: a disk that is erased for it, a network share, SFTP and the app
Backup Server, all in one machine; then what comes back, and what goes wrong.
Used by ./test.sh backup, inside the build container."""
import json, os, pathlib, re, sys, time
from vm import VM, sh, wait

IMAGE = sys.argv[1]
ASK = """import http.client, json, socket, sys
c = http.client.HTTPConnection("x", timeout=100)
c.sock = socket.socket(socket.AF_UNIX)
c.sock.connect("/run/raitaro/api.sock")
c.request(sys.argv[1], "/api/v1" + sys.argv[2], sys.argv[3] if len(sys.argv) > 3 else None, {"Content-Type": "application/json"})
print(c.getresponse().read().decode())"""


def check(what, ok, detail=""):
    if not ok:
        raise AssertionError(f"{what} {detail}")
    print(f"ok   {what}", flush=True)


disk = pathlib.Path("/work/image/test/state-backup.qcow2")
disk.unlink(missing_ok=True)
sh("qemu-img", "create", "-q", "-f", "qcow2", disk, "6G")
vm = VM("backup", IMAGE, ram=3072, ssh=2234, web=4454, extra_disks=[disk]).start()


def api(method, path, body=None):
    vm.ssh("cat > /tmp/ask.py", stdin=ASK)
    return json.loads(vm.ssh(f"sudo python3 /tmp/ask.py {method} {path} " + (f"'{json.dumps(body)}'" if body is not None else ""), timeout=120))


def raitaro(args, stdin=None, check=True):
    return vm.ssh(f"sudo raitaro {args} 2>&1", stdin=stdin, check=check, timeout=600)


def app(name):
    raitaro("app install " + name)
    wait(name, lambda: any(a["id"] == name and a.get("running") and not a.get("job") for a in api("GET", "/apps")), 400)


def idle(seconds=240):
    def f():
        j = api("GET", "/backup")["machines"][0].get("job")
        if j and j.get("error"):
            raise SystemExit("the job failed: " + j["error"])
        return not j
    wait("the backup", f, seconds)


def state(target):
    return api("GET", "/backup")["machines"][0]["states"].get(target, {})


def target(kind):
    return next(t["id"] for t in api("GET", "/backup")["targets"] if t["kind"] == kind)


try:
    vm.wait_ssh(240)
    raitaro("setup --chain prune --network regtest --name Backup")
    wait("lnd asks for a wallet", lambda: api("GET", "/status")["lightning"]["state"] == "no-wallet", 240)
    app("vaultwarden")
    app("shares")
    app("backup-server")
    vm.ssh("sudo sh -c 'echo precious > /data/apps/vaultwarden/data/note; echo photo > /data/files/photo; echo x > /data/lnd/channel.db'")
    secret = vm.ssh("sudo cat /data/raitaro/secrets/app-vaultwarden")

    check("a disk with no file system is refused", "erased" in raitaro("backup add disk vdb", check=False))
    out = raitaro("backup add disk vdb erase")
    key = re.search(r"[0-9a-f]{4}(?:-[0-9a-f]{4}){7}", out)
    check("the key is shown once a target is there", bool(key))
    disk_id = target("disk")
    raitaro("backup run", check=False)
    wait("the first backup", lambda: state(disk_id).get("at"), 200)
    idle()
    s = state(disk_id)
    check("the first backup is complete and checked", s["verified"] and not s.get("error") and {"node", "vaultwarden", "shares", "_files"} <= set(s["sets"]), s)
    check("the disk is let go after it", "raitaro-backup" not in vm.ssh("cat /proc/mounts; sudo nsenter -t $(systemctl show -P MainPID raitarod) -m cat /proc/mounts"))
    check("the disk of the backups is not offered for data", api("GET", "/storage")[0]["disks"][1]["use"] == "backup")
    rounds = api("POST", "/backup/list", {"target": {"id": disk_id}})["rounds"]
    check("the app is not left paused", "Paused" not in vm.ssh("sudo docker ps -a --format '{{.Status}}'"))

    # What must not be in it.
    vm.ssh("sudo mkdir -p /run/b && sudo mount /dev/vdb1 /run/b")
    names = vm.ssh("sudo sh -c 'read k; RESTIC_PASSWORD=$k restic -r /run/b/raitaro-backup ls latest --tag node'", stdin=key.group(0) + "\n")
    vm.ssh("sudo umount /run/b")
    check("no database of the wallet is in it", "node.json" in names and not re.search(r"\.db$|sqlite", names, re.M), names[-300:])

    vm.ssh("sudo sh -c 'echo ruined > /data/apps/vaultwarden/data/note; echo later > /data/apps/vaultwarden/data/later; echo other > /data/raitaro/secrets/app-vaultwarden; rm /data/files/photo'")
    raitaro(f"backup restore {disk_id} vaultwarden")
    idle()
    check("the app is as it was", vm.ssh("sudo sh -c 'cat /data/apps/vaultwarden/data/note; ls /data/apps/vaultwarden/data | grep -c later; cat /data/raitaro/secrets/app-vaultwarden'", check=False).split() == ["precious", "0", secret])
    check("what it had is put aside", "ruined" in vm.ssh("sudo sh -c 'cat /data/restored/before-*/vaultwarden/data/note'"))
    wait("it runs again", lambda: any(a["id"] == "vaultwarden" and a.get("running") for a in api("GET", "/apps")), 60)
    raitaro(f"backup restore {disk_id} shared-files")
    idle()
    check("the shared files come next to the present ones", vm.ssh("sudo sh -c 'cat /data/files/restored-*/photo'") == "photo")

    # The share is the node's own, the server too: enough to see that they work.
    ip = api("GET", "/status")["addresses"][0]
    raitaro(f"backup add smb raitaro@{ip}:4450 Shared/keep", stdin="wrong\n", check=False)
    check("a wrong password is refused", len(api("GET", "/backup")["targets"]) == 1)
    raitaro(f"backup add smb raitaro@{ip}:4450 Shared", stdin=vm.ssh("sudo cat /data/raitaro/secrets/app-shares") + "\n")
    raitaro(f"backup add rest backup@http://{ip}:8010", stdin=vm.ssh("sudo cat /data/raitaro/secrets/app-backup-server") + "\n")
    pub = raitaro("backup ssh-key")
    raitaro(f"ssh-key add '{pub}'")
    raitaro(f"backup add sftp raitaro@{ip} sftp-backup")
    check("the server is remembered", "sftp" in json.dumps(api("GET", "/backup")["targets"]))
    raitaro("backup run", check=False)
    for kind in ("smb", "rest", "sftp"):
        wait(kind, lambda: state(target(kind)).get("at"), 300)
        idle(300)
        check(f"{kind}: backed up and checked", state(target(kind))["verified"] and not state(target(kind)).get("error"), state(target(kind)))
    check("an app that takes the backup in is left out of it", "shares" not in state(target("smb"))["sets"] and "_files" not in state(target("smb"))["sets"]
          and "backup-server" not in state(target("rest"))["sets"] and "shares" in state(target("rest"))["sets"])

    # The channel backup goes out by itself, and again as soon as it changes.
    channels = "/data/lnd/data/chain/bitcoin/regtest"
    vm.ssh(f"sudo sh -c 'mkdir -p {channels}; echo one > {channels}/channel.backup'")
    wait("the channel backup", lambda: state(target("sftp")).get("channels_at"), 420)
    first = state(target("sftp"))
    check("the channel backup went out by itself", first["channels_at"] == first["channels_tried"], first)
    check("the command line says when", "channel backup 20" in raitaro("backup") and "did not get through" not in raitaro("backup"))
    vm.ssh(f"sudo sh -c 'echo two > {channels}/channel.backup'")
    wait("the changed channel backup", lambda: state(target("sftp"))["channels_at"] > first["channels_at"], 420)
    check("a changed one goes out again", True)

    # The disk is gone: it says so, and makes no new one.
    vm.stop()
    vm.extra_disks = []
    vm.start()
    vm.wait_ssh(240)
    wait("up", lambda: api("GET", "/status")["data_ready"], 120)
    raitaro("backup run", check=False)
    wait("it notices", lambda: "not plugged in" in state(disk_id).get("error", ""), 200)
    check("a missing disk is reported", True)

    # A node that knows nothing takes the backup up again with its key.
    rest = target("rest")
    for t in [t["id"] for t in api("GET", "/backup")["targets"]]:
        raitaro("backup remove " + t)
    vm.ssh("sudo rm /var/lib/raitaro/private/backup.json")
    password = vm.ssh("sudo cat /data/raitaro/secrets/app-backup-server")
    check("without the key it stays shut", "does not open" in raitaro(f"backup add rest backup@http://{ip}:8010", stdin=password + "\n", check=False))
    out = raitaro(f"backup add rest backup@http://{ip}:8010 --key", stdin=password + "\n" + key.group(0) + "\n")
    check("with the key it is taken up again", "already" in out and not re.search(r"[0-9a-f]{4}-[0-9a-f]{4}-", out), out)
    check("and shows what is in it", any("vaultwarden" in r["sets"] for r in api("POST", "/backup/list", {"target": {"id": target("rest")}})["rounds"]))
    print("\nall good")
except BaseException:
    print(json.dumps(api("GET", "/backup"), indent=1)[:4000])
    print(vm.ssh("sudo journalctl -b -u raitarod -n 25 --no-pager -o cat; sudo dmesg | tail -n 8", check=False))
    if os.environ.get("KEEP"):
        print("kept for an hour", flush=True)
        time.sleep(3600)
    raise
finally:
    vm.stop()
    disk.unlink(missing_ok=True)
