"""Store apps that got a newer version, on a node in use: ./test.sh store-apps FROM TO.
They are installed on the old version and get something to remember; then the node
changes to the new version and the apps take their update from it. Needs the internet."""
import json, pathlib, sys, time
from abupdate import uki_roothash, upload, wait_verdict
from vm import VM, wait

OUT = pathlib.Path("/work/image/out")
FROM, TO = sys.argv[1:3]
APPS = ("files", "pihole", "hermes", "ollama")
passed, began = 0, time.time()


def check(what, ok, detail=""):
    global passed
    if not ok:
        raise AssertionError(f"{what} {detail}")
    passed += 1
    print(f"ok   {time.time() - began:5.0f}s {what}", flush=True)


vm = VM("storeapps", str(OUT / f"raitaro_{FROM}-test.qcow2"), ram=7168)
status = lambda: json.loads(vm.ssh("raitaro status --json", timeout=20))
app = lambda args, **k: vm.ssh(f"sudo raitaro app {args} 2>&1", timeout=1500, **k)
password = lambda id: app(f"password {id}").split()[-1]


def http(port, path, body=None, headers=()):
    """(status, headers, body) as somebody on the machine gets it; the image has no curl."""
    data = b"" if body is None else json.dumps(body).encode()
    lines = [f"{'GET' if body is None else 'POST'} {path} HTTP/1.0", "Host: 127.0.0.1", *headers]
    if body is not None: lines += ["Content-Type: application/json", f"Content-Length: {len(data)}"]
    ask = "\r\n".join(lines) + "\r\n\r\n" + data.decode()
    out = vm.ssh(f"bash -c 'exec 3<>/dev/tcp/127.0.0.1/{port}; cat >&3; timeout 20 cat <&3'", stdin=ask, check=False)
    top, _, rest = out.replace("\r\n", "\n").partition("\n\n")
    return (int(top.split()[1]) if top.startswith("HTTP/") else 0), top, rest


USER = {"name": "A", "email": "a@example.com", "password": "Store-test-1"}


def remember():
    vm.ssh("echo hello | sudo tee /data/files/kept.txt >/dev/null && sudo chown 1000:1000 /data/files/kept.txt")
    sid = json.loads(http(8053, "/api/auth", {"password": password("pihole")})[2])["session"]["sid"]
    got = http(8053, "/api/domains/deny/exact", {"domain": "blocked.example.com"}, [f"X-FTL-SID: {sid}"])
    check("Pi-hole takes a domain to block", got[0] == 201, got)
    got = http(11435, "/api/v1/auths/signup", USER)
    check("Open WebUI has an account", got[0] == 200, got)
    vm.ssh("echo hello | sudo tee /data/apps/hermes/data/kept.txt >/dev/null")


def answer(when):
    wait("files", lambda: http(8085, "/health")[0] == 200, 180)
    good = http(8085, "/api/auth/login?username=admin", {}, [f"X-Password: {password('files')}"])
    token = good[2].strip().strip('"')
    check(f"{when}: Files lets its password in, and no other", good[0] == 200
          and http(8085, "/api/auth/login?username=admin", {}, ["X-Password: wrong"])[0] == 401, good[:2])
    seen = http(8085, "/api/resources?path=/&source=Files", headers=[f"Authorization: Bearer {token}"])
    check(f"{when}: Files shows the shared folder", "kept.txt" in seen[2], seen)
    wait("pihole", lambda: http(8053, "/admin/login")[0] == 200, 180)
    sid = json.loads(http(8053, "/api/auth", {"password": password("pihole")})[2])["session"]["sid"]
    check(f"{when}: Pi-hole knows the blocked domain", "blocked.example.com" in http(8053, "/api/domains/deny/exact", headers=[f"X-FTL-SID: {sid}"])[2])
    wait("hermes", lambda: http(9119, "/login")[0] == 200, 240)
    login = lambda p: http(9119, "/auth/password-login", {"provider": "basic", "username": "admin", "password": p})[0]
    check(f"{when}: Hermes lets its password in, and no other", login(password("hermes")) == 200 and login("wrong") == 401)
    check(f"{when}: Hermes has its data", vm.ssh("sudo cat /data/apps/hermes/data/kept.txt") == "hello")
    wait("open webui", lambda: http(11435, "/health")[0] == 200, 240)
    check(f"{when}: Open WebUI knows its account", http(11435, "/api/v1/auths/signin", USER)[0] == 200)
    check(f"{when}: Ollama answers", "version" in http(11434, "/api/version")[2])
    before = vm.ssh("sudo docker inspect -f '{{.Name}} {{.RestartCount}}' $(sudo docker ps -aq) | sort"); time.sleep(20)
    check(f"{when}: nothing starts again and again", before == vm.ssh("sudo docker inspect -f '{{.Name}} {{.RestartCount}}' $(sudo docker ps -aq) | sort"))


def main():
    vm.start(); vm.wait_ssh()
    vm.ssh("raitaro setup --chain prune --network regtest --name node")
    wait("wallet", lambda: status()["lightning"]["state"] == "no-wallet", 180)
    for a in APPS: print(f"     {time.time() - began:5.0f}s {a}", flush=True); app(f"install {a}")
    wait("open webui", lambda: http(11435, "/health")[0] == 200, 240)
    wait("pihole", lambda: http(8053, "/admin/login")[0] == 200, 180)
    remember(); answer(FROM)
    d, files = f"/data/upgrade-{TO}", [OUT / f"raitaro_{TO}-test{s}" for s in (".root-x86-64.raw", ".root-x86-64-verity.raw", ".efi")]
    vm.ssh(f"sudo mkdir -p {d} && sudo chown raitaro: {d}")
    for f in files: upload(vm, f, f"{d}/{f.name}")
    boot = vm.ssh("cat /proc/sys/kernel/random/boot_id")
    vm.ssh(f"sudo raitaro update {d} 2>&1", check=False, timeout=1500)
    wait("the new system", lambda: vm.ssh("cat /proc/sys/kernel/random/boot_id", check=False) not in ("", boot), 600)
    vm.wait_ssh(300)
    check(f"{TO} runs", vm.ssh("raitaro version").startswith(TO) and uki_roothash(files[2]) in vm.ssh("cat /proc/cmdline"))
    answer(f"{TO}, apps not updated yet")
    images = vm.ssh("sudo docker ps --format '{{.Image}}' | sort")
    for a in APPS: print(f"     {time.time() - began:5.0f}s update {a}", flush=True); app(f"update {a}")
    now = vm.ssh("sudo docker ps --format '{{.Image}}' | sort")
    print(now, flush=True)
    check("the updates brought other images", len(set(now.split()) - set(images.split())) >= len(APPS), now)
    answer(f"{TO}, apps updated")
    st = wait_verdict(vm)
    check("the update has proven itself", st and st["state"] == "done", st)
    print(f"\n{passed} checks passed: {FROM} -> {TO}")


try:
    main()
except BaseException:
    print(vm.ssh("sudo docker ps -a --format '{{.Names}} {{.Image}} {{.Status}}'; for c in $(sudo docker ps -aq); do sudo docker inspect -f '== {{.Name}}' $c;"
                 "sudo docker logs --tail 8 $c 2>&1 | cut -c1-250; done; sudo journalctl -b -u raitarod --no-pager | tail -25 | cut -c1-250; df -h /data", check=False))
    raise
finally:
    vm.stop()
