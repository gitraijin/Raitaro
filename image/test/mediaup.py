"""Transmission and Jellyfin from before the network of the media apps: installed on the old
version, then the node and the apps are updated: ./test.sh store-media FROM TO. Needs the internet."""
import json, pathlib, sys, time
from abupdate import uki_roothash, upload, wait_verdict
from vm import VM, wait

OUT = pathlib.Path("/work/image/out")
FROM, TO = sys.argv[1:3]
began = time.time()
vm = VM("mediaup", str(OUT / f"raitaro_{FROM}-test.qcow2"), ram=5120)
app = lambda args, **k: vm.ssh(f"sudo raitaro app {args} 2>&1", timeout=1500, **k)
box = lambda id: {"jellyfin": "raitaro-jellyfin-jellyfin-1"}.get(id, f"raitaro-{id}-web-1")
state = lambda id: vm.ssh(f"sudo docker ps --filter name=raitaro-{id}- --format '{{{{.Names}}}}'").split()


def check(what, ok, detail=""):
    if not ok: raise AssertionError(f"{what} {str(detail)[:1500]}")
    print(f"ok   {time.time() - began:5.0f}s {what}", flush=True)


def nets(id): return vm.ssh(f"sudo docker inspect -f '{{{{json .NetworkSettings.Networks}}}}' {state(id)[0]}")


def port(p):
    return vm.ssh(f"bash -c 'exec 3<>/dev/tcp/127.0.0.1/{p}; printf \"GET / HTTP/1.0\\r\\nHost: x\\r\\n\\r\\n\" >&3; timeout 10 head -1 <&3'", check=False).startswith("HTTP/")


def both(when):
    for id, p in (("transmission", 9091), ("jellyfin", 8096)): wait(f"{when}: {id} answers", lambda: port(p), 240)
    check(f"{when}: both apps answer", True)
    check(f"{when}: their data is there", vm.ssh("sudo cat /data/apps/transmission/kept.txt /data/apps/jellyfin/kept.txt").split() == ["hello", "hello"])


try:
    vm.start(); vm.wait_ssh()
    vm.ssh("raitaro setup --chain prune --network regtest --name node")
    wait("wallet", lambda: json.loads(vm.ssh("raitaro status --json", timeout=20))["lightning"]["state"] == "no-wallet", 180)
    for a in ("transmission", "jellyfin"): app(f"install {a}"); vm.ssh(f"echo hello | sudo tee /data/apps/{a}/kept.txt >/dev/null")
    both(FROM); secret = app("password transmission")
    d, files = f"/data/upgrade-{TO}", [OUT / f"raitaro_{TO}-test{s}" for s in (".root-x86-64.raw", ".root-x86-64-verity.raw", ".efi")]
    vm.ssh(f"sudo mkdir -p {d} && sudo chown raitaro: {d}")
    for f in files: upload(vm, f, f"{d}/{f.name}")
    boot = vm.ssh("cat /proc/sys/kernel/random/boot_id")
    vm.ssh(f"sudo raitaro update {d} 2>&1", check=False, timeout=1500)
    wait("the new system", lambda: vm.ssh("cat /proc/sys/kernel/random/boot_id", check=False) not in ("", boot), 600); vm.wait_ssh(300)
    check(f"{TO} runs", vm.ssh("raitaro version").startswith(TO) and uki_roothash(files[2]) in vm.ssh("cat /proc/cmdline"))
    both(f"{TO}, apps not updated yet")
    check("they are not in the network yet", "raitaro-media" not in nets("transmission") + nets("jellyfin"))
    app("install radarr"); wait("radarr", lambda: port(7878), 200)
    for a in ("transmission", "jellyfin"): print(app(f"update {a}"), flush=True)
    both(f"{TO}, apps updated")
    check("now they are", "raitaro-media" in nets("transmission") and "raitaro-media" in nets("jellyfin"))
    check("the password is the same", app("password transmission") == secret)
    seen = {to: vm.ssh(f"sudo docker exec raitaro-radarr-web-1 curl --noproxy '*' -s -m 5 -o /dev/null -w '%{{http_code}}' {to}", check=False) for to in ("http://transmission:9091/", "http://jellyfin:8096/health")}
    check("Radarr reaches both", seen["http://transmission:9091/"] in ("301", "401") and seen["http://jellyfin:8096/health"] == "200", seen)
    st = wait_verdict(vm); check("the update has proven itself", st and st["state"] == "done", st)
    print("ALL PASSED")
except BaseException:
    print(vm.ssh("sudo docker ps -a --format '{{.Names}} {{.Image}} {{.Status}}'; sudo docker network ls; sudo journalctl -b -u raitarod --no-pager | tail -25 | cut -c1-250", check=False)); raise
finally:
    vm.stop()
