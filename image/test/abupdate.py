"""A/B update chain test: ./test.sh update.

Moves a node through the available -test artifact sets in out/, the way a real
node moves from version to version, and checks what the 0.2.6 incident taught
us to check (report 2026-12-21-raitaro-claude-bericht, section 9.1):

- every cycle really boots the new system: the roothash in /proc/cmdline
  becomes the artifact's roothash, `raitaro version` agrees, and the slot took
  the new hash as its partition UUID (slots are chosen by UUID; the GPT labels
  are not maintained and must stay as they are),
- the ESP stays bounded: a raitarod >= 0.2.7 clears /boot/EFI/Raitaro before
  an update, so at most two boot images (~340 MiB) sit on it; an older
  raitarod keeps the images it moved aside and may reach ~660 MiB -- the limit
  of a cycle follows the version that runs the update,
- the machine is healthy after every cycle (no failed unit, the update state
  ends "done" -- or, when an older raitarod keeps no state file, the machine
  simply stays up on the new system),
- and once, with a raitarod that can roll back (>= 0.2.7), the ESP is filled
  with junk so the next update must die in the boot step: it aborts, puts the
  running boot image back, does not reboot -- and succeeds once the junk is
  gone. That is the 0.2.6 failure, reproduced on purpose.

Usage: python3 abupdate.py [start-version] [out-dir]
(default: from 0.2.0 or the oldest complete set found; out-dir /work/image/out)
"""
import json, pathlib, re, subprocess, sys, time
from vm import VM, wait

OUT = pathlib.Path(sys.argv[2]) if len(sys.argv) > 2 else pathlib.Path("/work/image/out")
START = sys.argv[1] if len(sys.argv) > 1 else ""
ESP_LIMIT_NEW = 450 * 1024 * 1024  # a raitarod >= FIXED clears the keep dir: two boot images max
ESP_LIMIT_OLD = 750 * 1024 * 1024  # an older raitarod accumulates kept images
FIXED = (0, 2, 7)                  # the version whose raitarod clears and rolls back
BOOT_ID = "cat /proc/sys/kernel/random/boot_id"
ART = "/data/raitaro-abtest"       # /var is 4G and the artifacts are ~4.3G

passed = 0


def check(what, ok, detail=""):
    global passed
    if not ok:
        raise AssertionError(f"{what} {detail}")
    passed += 1
    print(f"ok   {what}", flush=True)


def failed(vm):
    return vm.ssh("systemctl list-units --failed --plain --no-legend", check=False)


def vtuple(v):
    return tuple(int(x) for x in re.findall(r"\d+", v)[:3])


def discover():
    """Every complete -test artifact set in OUT, sorted by version."""
    found = {}
    for p in OUT.glob("raitaro_*-test.root-x86-64.raw"):
        v = p.name[len("raitaro_"):-len("-test.root-x86-64.raw")]
        d = {"version": v, "root": p,
             "verity": OUT / f"raitaro_{v}-test.root-x86-64-verity.raw",
             "uki": OUT / f"raitaro_{v}-test.efi",
             "image": OUT / f"raitaro_{v}-test.qcow2"}
        if all(d[k].exists() for k in ("root", "verity", "uki", "image")):
            found[v] = d
    return [found[v] for v in sorted(found, key=vtuple)]


def uki_roothash(uki):
    r = subprocess.run(["grep", "-aoE", "roothash=[0-9a-f]{64}", str(uki)],
                       capture_output=True, text=True)
    return r.stdout.strip().split("=", 1)[-1] if r.stdout.strip() else ""


def uki_version(uki):
    r = subprocess.run(["grep", "-aoE", 'VERSION="[0-9][^"]*"', str(uki)],
                       capture_output=True, text=True)
    for line in r.stdout.splitlines():
        v = line.split('"')[1]
        if re.match(r"^\d+\.\d+", v):
            return v
    return ""


def guid(hex32):
    """The partition UUID a slot gets: update.go stores GUID(ParseGUID(hex)),
    and the two byte swaps cancel -- so the UUID is the hex itself, grouped
    8-4-4-4-12 (gpt.go spells it that way after the round trip)."""
    h = hex32.lower()
    return "-".join((h[0:8], h[8:12], h[12:16], h[16:20], h[20:32]))


def roothash(vm):
    return vm.ssh("grep -o 'roothash=[0-9a-f]*' /proc/cmdline | cut -d= -f2", check=False)


def esp_used(vm):
    return int(vm.ssh("df -B1 --output=used /boot | tail -1", check=False))


def uki_count(vm):
    return vm.ssh("sudo ls /boot/EFI/Linux | grep -c '\\.efi$' || true", check=False).strip()


def slot_uuids(vm):
    return set(vm.ssh("lsblk -rno PARTUUID /dev/vda | tail -n +2", check=False).split()) - {""}


def state(vm):
    raw = vm.ssh("sudo cat /var/lib/raitaro/update.json 2>/dev/null || true", check=False)
    try:
        return json.loads(raw) if raw else None
    except Exception:
        return None


def upload(vm, src, dst):
    with open(src, "rb") as f:
        r = subprocess.run(["ssh", "-i", str(vm.key), "-p", str(vm.ssh_port),
                            "-o", "StrictHostKeyChecking=no", "-o", "UserKnownHostsFile=/dev/null",
                            "-o", "LogLevel=ERROR", f"raitaro@{vm.ip}", f"cat > {dst}"],
                           stdin=f, capture_output=True, text=True, timeout=1800)
    if r.returncode:
        raise RuntimeError(f"upload {src.name}: {r.stderr.strip()}")


def prepare(vm, d, dst):
    vm.ssh(f"sudo mkdir -p {d} && sudo chown raitaro: {d}")
    for f in (dst["root"], dst["verity"], dst["uki"]):
        upload(vm, f, f"{d}/{f.name}")


def wait_verdict(vm, seconds=420):
    """The update state once the new system has proven itself (updateGrace).
    The state file carries lowercase keys (json:"state", json:"to_roothash")."""
    end = time.time() + seconds
    while time.time() < end:
        st = state(vm)
        if st and st.get("state") in ("done", "rolled-back"):
            return st
        time.sleep(5)
    return state(vm)


def cycle(vm, src_ver, dst):
    v = dst["version"]
    print(f"--- update {src_ver} -> {v}", flush=True)
    exp_hash, exp_ver = uki_roothash(dst["uki"]), uki_version(dst["uki"])
    check(f"{v}: the artifact carries a roothash and a version", bool(exp_hash) and bool(exp_ver),
          (exp_hash, exp_ver))
    limit = ESP_LIMIT_NEW if vtuple(src_ver) >= FIXED else ESP_LIMIT_OLD
    boot0, h0, uuids0 = vm.ssh(BOOT_ID), roothash(vm), slot_uuids(vm)
    check(f"{v}: the machine runs something else now", h0 != exp_hash and guid(h0[:32]) in uuids0,
          (h0, exp_hash, uuids0))
    d = f"{ART}/upd-{v}"
    prepare(vm, d, dst)
    # The CLI polls the state and prints the steps; when the machine reboots
    # the connection drops (that is the expected case, no rc to read). It
    # returns non-zero only when the update was refused or stopped.
    out = vm.ssh(f"sudo raitaro update {d} 2>&1; echo UPDATE_RC=$?", check=False, timeout=1500)
    if "UPDATE_RC=" in out:
        rc = out.rsplit("UPDATE_RC=", 1)[1].strip()
        if rc != "0":
            raise RuntimeError(f"{v}: the update did not start or stopped (rc {rc}):\n{out}")
        # rc 0: the CLI already saw the machine go down for the reboot
    wait(f"{v}: the update reboots into the new system",
         lambda: vm.ssh(BOOT_ID, check=False) not in ("", boot0), 600)
    vm.wait_ssh(300)
    boot1 = vm.ssh(BOOT_ID)
    check(f"{v}: /proc/cmdline carries the new roothash", roothash(vm) == exp_hash, roothash(vm))
    ver = vm.ssh("raitaro version 2>/dev/null || true", check=False)
    check(f"{v}: raitaro version is {exp_ver}", ver.startswith(exp_ver), ver)
    uuids1 = slot_uuids(vm)
    # An aborted ESP-full attempt has already pointed the target slot at the
    # new hash (the GPT swap happens before the boot step; bootFail only puts
    # the boot image back -- "the slot is ready, run the update again"), so
    # the new UUID may well be on the disk before the cycle. What counts: it
    # is there afterwards, and the machine booted from it (roothash above).
    check(f"{v}: the slot took the new hash as its UUID",
          guid(exp_hash[:32]) in uuids1 and guid(exp_hash[32:]) in uuids1, (uuids0, uuids1))
    used = esp_used(vm)
    check(f"{v}: the ESP stays under {limit // (1024 * 1024)} MiB (used {used // (1024 * 1024)} MiB)",
          used < limit, used)
    check(f"{v}: one boot image on the ESP", uki_count(vm) == "1", uki_count(vm))
    check(f"{v}: no failed unit after the update", not failed(vm), failed(vm))
    st = wait_verdict(vm)
    if st is not None and st.get("state") == "done":
        check(f"{v}: the update state is done", True)
        check(f"{v}: the state recorded the new hash", st.get("to_roothash") == exp_hash,
              st.get("to_roothash"))
    elif st is not None and st.get("state") == "rolled-back":
        raise AssertionError(f"{v}: the machine fell back to the old system: {json.dumps(st)}")
    else:
        # no verdict in the state file (an older raitarod may keep none):
        # judge the machine instead
        print(f"     (no verdict -- state file says {json.dumps(st)}; judging the machine)",
              flush=True)
        time.sleep(100)
        check(f"{v}: no fallback reboot", vm.ssh(BOOT_ID) == boot1, vm.ssh(BOOT_ID))
        check(f"{v}: healthy after the update grace", not failed(vm), failed(vm))
    vm.ssh(f"sudo rm -rf {d}", check=False)


def esp_full(vm, src_ver, dst):
    """Fill the ESP so the next update must die in the boot step and roll back."""
    v = dst["version"]
    print(f"--- ESP full: the update to {v} must abort and put the old image back", flush=True)
    check(f"ESP-full: a raitarod >= 0.2.7 runs it", vtuple(src_ver) >= FIXED, src_ver)
    h0, boot0 = roothash(vm), vm.ssh(BOOT_ID)
    # The keep dir is root 0700: the glob has to expand as root. The junk is
    # sized from the space that is actually free (minus a margin), so the new
    # boot image cannot fit after clearDir and the keep move -- whatever the
    # exact usage was before.
    vm.ssh("sudo sh -c 'rm -f /boot/EFI/Raitaro/*.efi' || true")
    free_s = vm.ssh("df -B1 --output=avail /boot | tail -1", check=False).strip()
    free = int(free_s) if free_s.isdigit() else 0
    miB = max(free // (1024 * 1024) - 30, 50)
    vm.ssh(f"sudo dd if=/dev/zero of=/boot/EFI/Linux/junk.bin bs=1M count={miB} conv=fsync")
    used = esp_used(vm)
    check(f"ESP-full: the ESP is filled to the brim (junk {miB} MiB, used {used // (1024 * 1024)} MiB)",
          used > 800 * 1024 * 1024, used)
    d = f"{ART}/upd-{v}"
    prepare(vm, d, dst)
    # No reboot here: the CLI waits and returns non-zero when the boot step
    # stops the update ("the update stopped at ...").
    out = vm.ssh(f"sudo raitaro update {d} 2>&1; echo UPDATE_RC=$?", check=False, timeout=600)
    st = state(vm)
    if st is None:
        time.sleep(10)
        st = state(vm)
    check(f"{v}: the ESP-full update aborts in the boot step",
          bool(st) and st.get("state") == "aborted", (out.strip(), st))
    check("ESP-full: the machine did not reboot", vm.ssh(BOOT_ID) == boot0, vm.ssh(BOOT_ID))
    check("ESP-full: it still runs the old system", roothash(vm) == h0, roothash(vm))
    check("ESP-full: the running boot image is back", uki_count(vm) == "1", uki_count(vm))
    check("ESP-full: the junk is untouched",
          vm.ssh("sudo ls /boot/EFI/Linux/junk.bin", check=False) != "")
    vm.ssh("sudo rm -f /boot/EFI/Linux/junk.bin")
    vm.ssh(f"sudo rm -rf {d}", check=False)


def main():
    all_sets = discover()
    if not all_sets:
        print(f"no complete -test artifact sets in {OUT}")
        return 1
    start = START or ("0.2.0" if any(d["version"] == "0.2.0" for d in all_sets) else "")
    if start:
        sel = [d for d in all_sets if vtuple(d["version"]) >= vtuple(start)]
        if len(sel) >= 2:
            all_sets = sel
    if len(all_sets) < 2:
        print(f"need at least two sets, {OUT} holds: {[d['version'] for d in all_sets]}")
        return 1
    base, chain = all_sets[0], all_sets[1:]
    print(f"base {base['version']}, chain {' -> '.join(d['version'] for d in chain)}", flush=True)

    vm = VM("abupdate", str(base["image"])).start()
    try:
        vm.wait_ssh(300)
        devs = vm.ssh("stat -c %d / ; stat -c %d /data", check=False).split()
        check("the data disk is its own filesystem", len(devs) == 2 and devs[0] != devs[1], devs)
        check("the base machine has no failed unit", not failed(vm), failed(vm))
        labels0 = vm.ssh("lsblk -rno PARTLABEL /dev/vda | sort | tr '\\n' ' '", check=False)
        running = base["version"]
        ver = vm.ssh("raitaro version 2>/dev/null || true", check=False)
        check(f"the base runs {running}", ver.startswith(running), ver)
        for i, dst in enumerate(chain):
            if i == len(chain) - 1 and vtuple(running) >= FIXED:
                esp_full(vm, running, dst)
            cycle(vm, running, dst)
            running = dst["version"]
        labels1 = vm.ssh("lsblk -rno PARTLABEL /dev/vda | sort | tr '\\n' ' '", check=False)
        check("GPT labels survive the updates unchanged", labels1 == labels0, labels1)
        check("no failed unit at the end", not failed(vm), failed(vm))
        print(f"\n{passed} checks passed, the machine ends on {running}")
        return 0
    finally:
        vm.stop()


if __name__ == "__main__":
    try:
        sys.exit(main())
    except AssertionError as e:
        print(f"\nFAIL: {e}", flush=True)
        sys.exit(1)
