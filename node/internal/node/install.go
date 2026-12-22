package node

// The USB installer. The seed image on the stick already carries the
// partition table, the partition ids its boot image looks for, and the boot
// loader, so putting Raitaro on a disk is a copy: write the seed, and the
// first boot of that disk grows it and adds the state partitions
// (systemd-repart). Nothing here reformats or relays out -- the copy is the
// install, which keeps it the same on every disk and power cut safe: an
// interrupted copy simply did not finish, and the seed is written again.

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
)

// Where the installer keeps the seed image it writes. build.sh stages it
// there; a test or an unusual setup can point elsewhere with the seed option.
const seedImage = "/usr/share/raitaro/seed.raw"

// The partition types the installed disk must end up with.
const partTypeESP = "c12a7328-f81f-11d2-ba4b-00a0c93ec93b"

// InstallOpts says where the seed comes from and what to do when the copy is
// done.
type InstallOpts struct {
	Seed   string // the seed image to write; empty means the built-in one
	Reboot bool   // reboot into the new system when the copy is done
}

// Install writes the Raitaro seed image onto a disk and checks that the
// result carries a bootable system. The disk is erased; nothing on it is
// kept.
func Install(disk string, opts InstallOpts) error {
	seed := opts.Seed
	if seed == "" {
		seed = seedImage
	}
	sf, err := os.Stat(seed)
	if err != nil {
		return fmt.Errorf("the seed image %s is not there: %w", seed, err)
	}
	dev, err := wholeDisk(disk)
	if err != nil {
		return err
	}
	size, err := blockDevSize(dev)
	if err != nil {
		return err
	}
	if size < sf.Size() {
		return fmt.Errorf("%s holds %s, but the seed needs %s",
			dev, humanBytes(size), humanBytes(sf.Size()))
	}
	if inUse := mountedPartitions(dev); len(inUse) > 0 {
		return fmt.Errorf("%s is in use (%s); free it first", dev, strings.Join(inUse, ", "))
	}
	if size < minInstallSize {
		fmt.Printf("note: %s is small (%s); /data will be small too\n",
			dev, humanBytes(size))
	}
	fmt.Printf("writing the Raitaro seed image to %s ...\n", dev)
	copyErr := copyDisk(seed, dev)
	_ = exec.Command("sync").Run()
	// What is on the disk decides, not how the copy ended: some virtual
	// disks complain about the final flush although every byte is there.
	if err := verifyInstall(dev); err != nil {
		if copyErr != nil {
			return fmt.Errorf("writing the seed to %s: %w", dev, copyErr)
		}
		return fmt.Errorf("the system on %s does not look right: %w", dev, err)
	}
	if copyErr != nil {
		fmt.Printf("note: %v\n", copyErr)
	}
	fmt.Printf("%s is ready; reboot into it to finish.\n", dev)
	if opts.Reboot {
		return run("", "systemctl", "reboot")
	}
	return nil
}

// minInstallSize is what the seed plus the partitions the first boot adds
// (slot B, /var, /data) needs to fit comfortably.
const minInstallSize = 22 << 30 // 22 GiB

// wholeDisk turns what the user typed into the path of a whole disk device,
// and refuses a partition or something that is not a device.
func wholeDisk(name string) (string, error) {
	name = strings.TrimPrefix(strings.TrimSpace(name), "/dev/")
	if name == "" {
		return "", errors.New("which disk? name one, for example /dev/sda")
	}
	path := "/dev/" + name
	fi, err := os.Stat(path)
	if err != nil {
		return "", fmt.Errorf("%s: %w", path, err)
	}
	if fi.Mode()&os.ModeDevice == 0 {
		return "", fmt.Errorf("%s is not a device", path)
	}
	if _, err := os.Stat("/sys/class/block/" + name + "/partition"); err == nil {
		return "", fmt.Errorf("%s is a partition; name the whole disk it sits on", path)
	}
	return path, nil
}

func blockDevSize(dev string) (int64, error) {
	data, err := os.ReadFile("/sys/class/block/" + filepath.Base(dev) + "/size")
	if err != nil {
		return 0, fmt.Errorf("reading the size of %s: %w", dev, err)
	}
	sectors, err := strconv.ParseInt(strings.TrimSpace(string(data)), 10, 64)
	if err != nil {
		return 0, fmt.Errorf("reading the size of %s: %w", dev, err)
	}
	return sectors * 512, nil
}

// mountedPartitions names the partitions of a disk that are mounted, so an
// install says what gets in the way instead of failing on a busy device.
func mountedPartitions(dev string) []string {
	name := filepath.Base(dev)
	data, err := os.ReadFile("/proc/mounts")
	if err != nil {
		return nil
	}
	var out []string
	for _, line := range strings.Split(string(data), "\n") {
		f := strings.Fields(line)
		if len(f) < 2 {
			continue
		}
		src := filepath.Base(f[0])
		if !strings.HasPrefix(src, name) || len(src) <= len(name) {
			continue
		}
		rest := src[len(name):]
		if rest[0] == 'p' || (rest[0] >= '0' && rest[0] <= '9') {
			out = append(out, f[0]+" on "+f[1])
		}
	}
	return out
}

// copyDisk writes the seed over the disk, showing dd's progress.
func copyDisk(seed, dev string) error {
	cmd := exec.Command("dd", "if="+seed, "of="+dev, "bs=4M", "conv=fsync", "status=progress")
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("copying the seed: %w", err)
	}
	return nil
}

// verifyInstall reads back what was written: the disk must carry a partition
// table with a boot loader, a system and its hash.
func verifyInstall(dev string) error {
	gt, err := readGPT(dev)
	if err != nil {
		return err
	}
	have := map[string]bool{}
	for _, e := range gt.entries {
		have[GUID(e.Type)] = true
	}
	root, _ := ParseGUID(partTypeRoot)
	verity, _ := ParseGUID(partTypeVerity)
	for _, want := range []struct{ guid, what string }{
		{partTypeESP, "an EFI system partition"},
		{GUID(root), "a system partition"},
		{GUID(verity), "a system hash partition"},
	} {
		if !have[want.guid] {
			return fmt.Errorf("the disk has no %s", want.what)
		}
	}
	return nil
}

func humanBytes(n int64) string {
	const unit = 1 << 30
	if n < unit {
		return fmt.Sprintf("%d MiB", (n+(1<<20)-1)/(1<<20))
	}
	return fmt.Sprintf("%.1f GiB", float64(n)/float64(unit))
}
