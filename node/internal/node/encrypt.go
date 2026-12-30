package node

// The disk encryption the setup can choose. Its plan lands on the EFI system
// partition, where the boot generator reads it on every boot; the work itself
// happens on the boot after the setup, before the holders of /var are up.
//
// Why the work waits for the next boot: at setup time, /var is held by
// journald (socket-activated, so it comes back at once), by the network, by
// tor, and by every login whose home sits on /var -- none of them lets go, so
// the partition cannot be reformatted under a running machine. Early on the
// next boot (raitaro-encrypt.service, before sysinit) those services are not
// up yet, and the partitions are free.
//
// The secrets (the recovery key and, for the modes that need them, the
// passphrase or PIN) travel in a file on the plain /var for that one boot and
// are deleted before the work begins; they never sit on the ESP, where
// anyone could read them.
//
// The encryption formats /data, so it gets exactly one try: on the boot right
// after the setup, when the node is still empty. If it does not happen then,
// the plan is dropped and the desktop says that the disks are not encrypted.
// Up to 0.5.7 a failed plan stayed and ran on the next boot, over the wallet
// and the channels that had come to /data by then.

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"raitaro/internal/api"
)

const (
	encryptConf     = "/boot/raitaro-encrypt.conf"
	encryptDone     = "/boot/raitaro-encrypt-done"
	encryptSecret   = "/var/lib/raitaro/encrypt-secret"
	encryptFailed   = "/var/lib/raitaro/encrypt-failed" // why the disks are plain although the setup was to encrypt them
	encryptStageDir = "/run/raitaro-var-stage"
)

var encryptParts = [][2]string{
	{"/dev/disk/by-partlabel/raitaro-var", "/var"},
	{"/dev/disk/by-partlabel/raitaro-data", "/data"},
}

// stageEncryption prepares the encryption the setup chose: it reads the
// partition ids while the partitions are still plain, writes the plan to the
// ESP for the boot generator, and keeps the secrets for the next boot. The
// machine reboots; the encryption itself happens early on that boot.
func stageEncryption(s *api.Setup) (string, error) {
	recovery, err := recoveryKey()
	if err != nil {
		return "", err
	}
	ids := make([]string, len(encryptParts))
	for i, p := range encryptParts {
		ids[i], err = partUUID(p[0])
		if err != nil {
			return "", err
		}
	}
	conf := fmt.Sprintf("# Raitaro disk encryption -- written by the setup, read by\n"+
		"# systemd-raitaro-encrypt-generator on every boot.\n"+
		"mode=%s\nvar-partuuid=%s\ndata-partuuid=%s\n", s.Encrypt, ids[0], ids[1])
	if err := os.WriteFile(encryptConf, []byte(conf), 0o644); err != nil {
		return "", fmt.Errorf("writing the plan to the ESP: %w", err)
	}
	secret := "mode=" + s.Encrypt + "\nrecovery=" + recovery + "\nboot=" + bootID() + "\n"
	if s.EncryptPass != "" {
		secret += "passphrase=" + s.EncryptPass + "\n"
	}
	if s.EncryptPin != "" {
		secret += "pin=" + s.EncryptPin + "\n"
	}
	if err := os.MkdirAll(filepath.Dir(encryptSecret), 0o700); err != nil {
		return "", err
	}
	if err := os.WriteFile(encryptSecret, []byte(secret), 0o600); err != nil {
		return "", fmt.Errorf("keeping the secrets for the next boot: %w", err)
	}
	return recovery, nil
}

// EncryptEarly runs the encryption the setup prepared, on the boot after the
// setup: raitarod --encrypt-early, called by raitaro-encrypt.service before
// the holders of /var are up. It turns the plain partitions into LUKS volumes
// and leaves the machine to finish booting on them; the done marker tells the
// next boot that the volumes are encrypted now.
func EncryptEarly() error { return encryptEarly() }

func encryptEarly() error {
	secrets, err := readSecrets()
	if err != nil {
		return err
	}
	if secrets["boot"] == "" {
		// Left behind by a version that tried again on every boot. The node
		// may have been in use since.
		return dropPlan(errors.New("an old plan, the node may be in use"))
	}
	mode := secrets["mode"]
	switch mode {
	case "tpm", "tpm-pin", "passphrase":
	default:
		return fmt.Errorf("unknown encryption mode %q", mode)
	}
	// Already encrypted? Then there is nothing to do; leave the marker
	// behind so the boot generator stops offering the encryption unit.
	if ok, err := isLUKS(encryptParts[0][0]); err != nil {
		return err
	} else if ok {
		return writeDone()
	}
	// One try, whatever happens from here on, a power cut included.
	if err := os.Remove(encryptSecret); err != nil {
		return err
	}
	syscall.Sync()
	if err := os.MkdirAll(encryptStageDir, 0o700); err != nil {
		return errors.Join(err, dropPlan(err))
	}
	if err := run("", "cp", "-a", "/var/.", encryptStageDir+"/"); err != nil {
		return errors.Join(fmt.Errorf("staging /var: %w", err), dropPlan(err))
	}
	if err := encryptPartsWork(secrets, mode); err != nil {
		// Best effort: put the machine back on something usable, so the
		// journal can tell what happened.
		recoverMounts()
		err = errors.Join(err, dropPlan(err))
		startHolders()
		return err
	}
	// The system comes up on the new devices; put /var back.
	if err := copyBack(encryptStageDir, "/var"); err != nil {
		startHolders()
		return err
	}
	startHolders()
	return writeDone()
}

// dropPlan gives the encryption up for good, as long as nothing was formatted:
// the machine stays plain, and the reason is kept for the desktop.
func dropPlan(why error) error {
	for _, p := range encryptParts {
		if ok, err := isLUKS(p[0]); err != nil || ok {
			return err // the generator needs the plan to open it
		}
	}
	_, err := WriteFile(encryptFailed, []byte(why.Error()+"\n"), 0o600, 0, 0)
	for _, f := range []string{encryptSecret, encryptConf} {
		if e := os.Remove(f); e != nil && !errors.Is(e, os.ErrNotExist) {
			err = errors.Join(err, e)
		}
	}
	return err
}

// dropStalePlan runs when raitarod starts. A plan of an earlier boot is one that
// was not carried out: the unit takes the secrets away before it begins.
func dropStalePlan() error {
	secrets, err := readSecrets()
	if errors.Is(err, os.ErrNotExist) || err == nil && secrets["boot"] == bootID() {
		return nil // none, or the machine is about to reboot for it
	}
	return dropPlan(errors.New("the machine started without encrypting its disks"))
}

func bootID() string {
	b, _ := os.ReadFile("/proc/sys/kernel/random/boot_id")
	return strings.TrimSpace(string(b))
}

// encryptHolders are the units that keep /var busy this early: journald
// (socket-activated, and it comes straight back when only the service is
// stopped), the network (its state directory sits on /var), and
// timesyncd -- which runs in a private mount namespace that copied /var
// while it was mounted, and keeps a file of its own open there, so not even
// an umount inside that namespace can free the partition. Logs meanwhile go
// to the kernel ring buffer, which journald reads again once it is back.
var encryptHolders = []string{
	"systemd-journald.socket",
	"systemd-journald-dev-log.socket",
	"systemd-journald.service",
	"systemd-networkd.service",
	"systemd-networkd.socket",
	"systemd-timesyncd.service",
}

func stopHolders() {
	for _, u := range encryptHolders {
		run("", "systemctl", "stop", u)
	}
}

func startHolders() {
	for _, u := range encryptHolders {
		run("", "systemctl", "start", u)
	}
}

// encryptPartsWork turns each plain partition into a LUKS volume: format it
// with the recovery key as its first key, open it, make a file system on it,
// and enroll the TPM or add the passphrase on top.
func encryptPartsWork(secrets map[string]string, mode string) error {
	stopHolders()
	umountState := map[string]string{}
	// /boot: not encrypted itself, but it sits on the same disk; nothing
	// takes an exclusive open of the ESP, so a plain umount is enough.
	if err := umountWait("/boot"); err != nil && !strings.Contains(err.Error(), "not mounted") {
		return fmt.Errorf("unmounting /boot: %w", err)
	}
	// Everything on this disk has to come off before an exclusive open can
	// take one of the partitions: opening a partition also opens the whole
	// disk, and the kernel refuses the exclusive open while any sibling
	// still counts as a writer. A mount in someone else's mount namespace
	// counts too, and only an umount inside that namespace releases it.
	for _, p := range encryptParts {
		err := umountEverywhere(p[1], p[0])
		switch {
		case err == nil:
			umountState[p[1]] = "unmounted"
		case strings.Contains(err.Error(), "not mounted"):
			// A mount that never came up (data is nofail) is not a problem.
			umountState[p[1]] = "was not mounted"
		default:
			return fmt.Errorf("unmounting %s: %w (holders: %s)", p[1], err, holdersOf(p[1]))
		}
	}
	// Let udev finish whatever the unmounts set in motion: a worker still
	// probing the partition would keep its exclusive open busy.
	run("", "udevadm", "settle", "--timeout=30")
	for _, p := range encryptParts {
		name := mapperName(p[0])
		if err := luksFormatRetry(p[0], secrets["recovery"], umountState); err != nil {
			return fmt.Errorf("encrypting %s: %w", p[1], err)
		}
		if err := cryptsetupOpen(p[0], name, secrets["recovery"]); err != nil {
			return fmt.Errorf("opening %s: %w", p[1], err)
		}
		if err := run("", "mkfs.ext4", "-q", "/dev/mapper/"+name); err != nil {
			return fmt.Errorf("making a file system on %s: %w", p[1], err)
		}
		switch mode {
		case "tpm", "tpm-pin":
			// cryptenroll asks for the current passphrase through the
			// password agent -- in a headless boot that waits at the
			// console forever, because the agent, not stdin, answers.
			// The recovery key goes into a file instead; cryptenroll
			// unlocks the volume with it and enrolls the TPM on top.
			keyFile := "/run/raitaro-unlock-key"
			if err := os.WriteFile(keyFile, []byte(secrets["recovery"]), 0o600); err != nil {
				return fmt.Errorf("keeping the unlock key: %w", err)
			}
			args := []string{p[0], "--tpm2-device=auto", "--tpm2-pcrs=0+7",
				"--unlock-key-file=" + keyFile}
			env := []string(nil)
			if mode == "tpm-pin" {
				args = append(args, "--tpm2-with-pin=yes")
				// cryptenroll takes the new PIN from the NEWPIN
				// environment variable; with no terminal it would
				// otherwise wait at the password agent forever.
				env = append(env, "NEWPIN="+secrets["pin"])
			}
			err := runEnv(env, "", "systemd-cryptenroll", args...)
			os.Remove(keyFile)
			if err != nil {
				return fmt.Errorf("enrolling the TPM on %s: %w", p[1], err)
			}
		case "passphrase":
			// cryptsetup, unlike cryptenroll, falls back to stdin when
			// there is no terminal: the recovery key unlocks the header,
			// the chosen passphrase joins it as the second key.
			if err := run(lines(secrets["recovery"], secrets["passphrase"]),
				"cryptsetup", "luksAddKey", "--batch-mode", p[0]); err != nil {
				return fmt.Errorf("adding the passphrase to %s: %w", p[1], err)
			}
		}
	}
	for _, p := range encryptParts {
		if err := run("", "mount", "/dev/mapper/"+mapperName(p[0]), p[1]); err != nil {
			return fmt.Errorf("mounting %s: %w", p[1], err)
		}
	}
	return nil
}

// recoverMounts puts the mount points back after a half-done encryption:
// the opened LUKS volumes where there are any, the plain ones where there
// are not. Every step is best effort.
func recoverMounts() {
	for _, p := range encryptParts {
		if mounted(p[1]) {
			continue
		}
		name := mapperName(p[0])
		if _, err := os.Stat("/dev/mapper/" + name); err == nil {
			run("", "mount", "/dev/mapper/"+name, p[1])
		} else {
			run("", "mount", p[0], p[1])
		}
	}
}

// umountWait unmounts, and gives a mount that is busy up to ten seconds: /boot
// is an automount, and this early something may be mounting it right now.
func umountWait(where string) error {
	return retryBusy(20, 500*time.Millisecond, func() error { return run("", "umount", where) })
}

func retryBusy(times int, pause time.Duration, try func() error) error {
	var err error
	for i := range times {
		if i > 0 {
			time.Sleep(pause)
		}
		if err = try(); err == nil || !strings.Contains(err.Error(), "busy") {
			break
		}
	}
	return err
}

// umountEverywhere unmounts a mount point in the running system and in every
// mount namespace that still holds a copy of the partition: systemd units
// with a private mount namespace copied the tree while the partitions were
// mounted, and those copies pin the partition against an exclusive open --
// wherever in the namespace they sit.
func umountEverywhere(where, dev string) error {
	err := umountWait(where)
	if err != nil && !strings.Contains(err.Error(), "not mounted") {
		return err
	}
	for _, m := range foreignMountsOf(dev) {
		// Best effort: the namespace may be gone by the time we get there.
		run("", "nsenter", "-t", m[0], "-m", "--", "umount", m[1])
	}
	return nil
}

// foreignMountsOf lists every mount of a partition in every mount
// namespace, with the process and the mount point, so each can be unmounted
// from inside its namespace. Namespaces stack: a unit's private namespace
// can hold the same mount point more than once (an rw copy plus a read-only
// one on top), and every layer pins the partition -- so the entries are
// distinct per mount, not per path.
func foreignMountsOf(dev string) [][2]string {
	real, err := filepath.EvalSymlinks(dev)
	if err != nil {
		real = dev
	}
	id, err := os.ReadFile("/sys/class/block/" + filepath.Base(real) + "/dev")
	if err != nil {
		return nil
	}
	want := strings.TrimSpace(string(id)) // e.g. "253:6"
	var out [][2]string
	seen := map[string]bool{} // per mount id: the same mount shows up in
	// every process of its namespace
	ents, err := os.ReadDir("/proc")
	if err != nil {
		return nil
	}
	for _, e := range ents {
		pid := e.Name()
		if pid == "" || pid[0] < '0' || pid[0] > '9' {
			continue
		}
		data, err := os.ReadFile("/proc/" + pid + "/mountinfo")
		if err != nil {
			continue
		}
		for _, line := range strings.Split(string(data), "\n") {
			f := strings.Fields(line)
			if len(f) > 4 && f[2] == want && !seen[f[0]] {
				seen[f[0]] = true
				out = append(out, [2]string{pid, f[4]})
			}
		}
	}
	return out
}

// holdersOf names the processes that keep a mount point busy, so a failed
// unmount says who got in the way.
func holdersOf(where string) string {
	seen := map[string]bool{}
	var out []string
	ents, err := os.ReadDir("/proc")
	if err != nil {
		return "?"
	}
	for _, e := range ents {
		pid := e.Name()
		if pid[0] < '0' || pid[0] > '9' {
			continue
		}
		base := "/proc/" + pid
		comm, _ := os.ReadFile(base + "/comm")
		name := strings.TrimSpace(string(comm))
		if seen[name] {
			continue
		}
		busy := false
		if wd, err := os.Readlink(base + "/cwd"); err == nil &&
			strings.HasPrefix(wd, where) {
			busy = true
		}
		if fds, err := os.ReadDir(base + "/fd"); err == nil {
			for _, fd := range fds {
				if t, err := os.Readlink(base + "/fd/" + fd.Name()); err == nil &&
					strings.HasPrefix(t, where) {
					busy = true
					break
				}
			}
		}
		if !busy {
			if maps, err := os.ReadFile(base + "/maps"); err == nil &&
				strings.Contains(string(maps), " "+where+"/") {
				busy = true
			}
		}
		if busy {
			seen[name] = true
			out = append(out, pid+":"+name)
		}
	}
	if len(out) == 0 {
		return "none visible"
	}
	return strings.Join(out, " ")
}

// openersOf names the processes that keep a block device open, so a failed
// exclusive open says who got in the way.
func openersOf(dev string) string {
	real, err := filepath.EvalSymlinks(dev)
	if err != nil {
		real = dev
	}
	want := map[string]bool{real: true, dev: true, "/dev/" + filepath.Base(real): true}
	seen := map[string]bool{}
	var out []string
	ents, err := os.ReadDir("/proc")
	if err != nil {
		return "?"
	}
	for _, e := range ents {
		pid := e.Name()
		if pid == "" || pid[0] < '0' || pid[0] > '9' {
			continue
		}
		base := "/proc/" + pid
		fds, err := os.ReadDir(base + "/fd")
		if err != nil {
			continue
		}
		for _, fd := range fds {
			t, err := os.Readlink(base + "/fd/" + fd.Name())
			if err == nil && want[t] {
				comm, _ := os.ReadFile(base + "/comm")
				name := strings.TrimSpace(string(comm))
				if !seen[name] {
					seen[name] = true
					out = append(out, pid+":"+name)
				}
				break
			}
		}
	}
	if len(out) == 0 {
		return "none visible"
	}
	return strings.Join(out, " ")
}

// luksFormatRetry formats a partition with the recovery key. The kernel can
// take a moment to let go of everything the unmounts only just released, so
// a "device in use" gets a couple of retries; the failure that remains says
// who still gets in the way.
func luksFormatRetry(dev, recovery string, umountState map[string]string) error {
	var err error
	for attempt := range 3 {
		if attempt > 0 {
			time.Sleep(time.Duration(attempt*2) * time.Second)
			run("", "umount", "/boot") // the automount may have brought it back
		}
		if err = luksFormat(dev, recovery); err == nil {
			return nil
		}
		if !strings.Contains(err.Error(), "in use") {
			return err // not the busy case: report it as it is
		}
	}
	real, _ := filepath.EvalSymlinks(dev)
	return fmt.Errorf("cryptsetup luksFormat: %w (open: %s, holders: %s, mounts: %s, foreign: %s, unmount: %v)",
		err, openersOf(dev), sysHolders(real), procMounts(), foreignMounts(real), umountState)
}

// sysHolders reports the device-mapper holders of a partition, straight from
// sysfs: a dm device stacked on it keeps an exclusive open busy.
func sysHolders(dev string) string {
	real, err := filepath.EvalSymlinks(dev)
	if err != nil {
		real = dev
	}
	dir := "/sys/class/block/" + filepath.Base(real) + "/holders"
	ents, err := os.ReadDir(dir)
	if err != nil {
		return "n/a"
	}
	var out []string
	for _, e := range ents {
		out = append(out, e.Name())
	}
	if len(out) == 0 {
		return "none"
	}
	return strings.Join(out, " ")
}

// foreignMounts reports the partition mounted in some mount namespace other
// than ours: the kernel counts those for an exclusive open, and our own
// mount table would not show them.
func foreignMounts(dev string) string {
	real, err := filepath.EvalSymlinks(dev)
	if err != nil {
		return "?"
	}
	id, err := os.ReadFile("/sys/class/block/" + filepath.Base(real) + "/dev")
	if err != nil {
		return "n/a"
	}
	want := strings.TrimSpace(string(id)) // e.g. "254:3"
	var out []string
	ents, err := os.ReadDir("/proc")
	if err != nil {
		return "?"
	}
	for _, e := range ents {
		pid := e.Name()
		if pid == "" || pid[0] < '0' || pid[0] > '9' {
			continue
		}
		data, err := os.ReadFile("/proc/" + pid + "/mountinfo")
		if err != nil {
			continue
		}
		for _, line := range strings.Split(string(data), "\n") {
			f := strings.Fields(line)
			if len(f) > 4 && f[2] == want {
				comm, _ := os.ReadFile("/proc/" + pid + "/comm")
				out = append(out, pid+":"+strings.TrimSpace(string(comm))+":"+f[4]+":"+line)
				break
			}
		}
	}
	if len(out) == 0 {
		return "none"
	}
	return strings.Join(out, " ")
}

// procMounts is the whole mount table, for a failure to show what is still
// mounted where -- the short one a boot has.
func procMounts() string {
	data, err := os.ReadFile("/proc/mounts")
	if err != nil {
		return "?"
	}
	var out []string
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		if strings.Contains(line, "raitaro") || strings.Contains(line, " /var") ||
			strings.Contains(line, " /data") || strings.Contains(line, "vda") {
			out = append(out, line)
		}
	}
	if len(out) == 0 {
		return "none of the interesting ones"
	}
	return strings.Join(out, " | ")
}

func writeDone() error {
	if err := os.WriteFile(encryptDone, []byte("encrypted by the setup\n"), 0o644); err != nil {
		return fmt.Errorf("marking the encryption done: %w", err)
	}
	return nil
}

func readSecrets() (map[string]string, error) {
	data, err := os.ReadFile(encryptSecret)
	if err != nil {
		return nil, fmt.Errorf("the secrets for the encryption are gone: %w", err)
	}
	m := map[string]string{}
	for _, line := range strings.Split(string(data), "\n") {
		if k, v, ok := strings.Cut(line, "="); ok {
			m[k] = v
		}
	}
	if m["recovery"] == "" {
		return nil, errors.New("the secrets have no recovery key")
	}
	return m, nil
}

// lines feeds the same text to a command as its stdin, one item per line.
func lines(items ...string) string {
	return strings.Join(items, "\n") + "\n"
}

// runEnv is run with extra environment variables for the command.
func runEnv(env []string, stdin string, name string, args ...string) error {
	cmd := exec.Command(name, args...)
	cmd.Stdin = strings.NewReader(stdin)
	if len(env) > 0 {
		cmd.Env = append(os.Environ(), env...)
	}
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("%s %s: %s", name, args[0], strings.TrimSpace(string(out)))
	}
	return nil
}

// rebootSoon brings the machine back up on the encryption the setup just
// prepared; the encryption itself happens early on that boot.
func rebootSoon() {
	go func() {
		time.Sleep(30 * time.Second)
		run("", "systemctl", "reboot")
	}()
}

func recoveryKey() (string, error) {
	b := make([]byte, 16) // 128 bits, spelled out in groups to be readable
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	h := hex.EncodeToString(b)
	var groups []string
	for i := 0; i < len(h); i += 4 {
		groups = append(groups, h[i:i+4])
	}
	return strings.Join(groups, "-"), nil
}

func partUUID(dev string) (string, error) {
	out, err := exec.Command("blkid", "-o", "export", dev).Output()
	if err != nil {
		return "", fmt.Errorf("reading %s: %w", dev, err)
	}
	for _, line := range strings.Split(string(out), "\n") {
		if k, v, ok := strings.Cut(line, "="); ok && k == "PARTUUID" {
			return strings.Trim(v, "\""), nil
		}
	}
	return "", fmt.Errorf("%s has no partition id", dev)
}

func isLUKS(dev string) (bool, error) {
	err := exec.Command("cryptsetup", "isLuks", "--type", "luks", dev).Run()
	if err == nil {
		return true, nil
	}
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return false, nil // cryptsetup says: not LUKS
	}
	return false, err
}

// luksFormat makes the recovery key the first key of the volume; the other
// keys (the TPM, maybe a passphrase) are added on top of it.
func luksFormat(dev, recovery string) error {
	return run(lines(recovery, recovery),
		"cryptsetup", "luksFormat", "--batch-mode", "--type", "luks2", dev)
}

func cryptsetupOpen(dev, name, pass string) error {
	return run(lines(pass),
		"cryptsetup", "open", "--batch-mode", "--type", "luks", dev, name)
}

func mapperName(dev string) string {
	return filepath.Base(dev) // raitaro-var, raitaro-data
}

func mounted(where string) bool {
	data, err := os.ReadFile("/proc/mounts")
	if err != nil {
		return false
	}
	for _, line := range strings.Split(string(data), "\n") {
		f := strings.Fields(line)
		if len(f) > 1 && f[1] == where {
			return true
		}
	}
	return false
}

func copyBack(stage, dir string) error {
	ents, err := os.ReadDir(stage)
	if err != nil {
		return err
	}
	for _, e := range ents {
		if err := run("", "cp", "-a", filepath.Join(stage, e.Name()), dir+"/"); err != nil {
			return fmt.Errorf("restoring %s: %w", e.Name(), err)
		}
	}
	return nil
}
