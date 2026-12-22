// raitaro-install writes Raitaro onto a disk. It runs from the USB installer
// (or anywhere a seed image is at hand): it copies the seed to the disk and
// checks the result. The first boot of that disk grows it and sets it up.
package main

import (
	"bufio"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"raitaro/internal/node"
)

func main() {
	disk := flag.String("disk", "", "the disk to write Raitaro to, for example /dev/sda")
	seed := flag.String("seed", "", "the seed image to write (default: the one built into this image)")
	yes := flag.Bool("yes", false, "do not ask before erasing the disk")
	reboot := flag.Bool("reboot", false, "reboot into the new system when the copy is done")
	flag.Parse()
	if err := run(*disk, *seed, *yes, *reboot); err != nil {
		fmt.Fprintln(os.Stderr, "raitaro-install:", err)
		os.Exit(1)
	}
}

func run(disk, seed string, yes, reboot bool) error {
	in := bufio.NewReader(os.Stdin)
	if disk == "" {
		choices := listDisks()
		if len(choices) == 0 {
			return fmt.Errorf("no disk to install to; name one with --disk")
		}
		fmt.Println("Disks this machine sees:")
		for i, c := range choices {
			fmt.Printf("  %d) %s  %s\n", i+1, c.path, c.describe())
		}
		fmt.Print("Which disk? [number] ")
		answer, _ := in.ReadString('\n')
		n := 0
		if _, err := fmt.Sscanf(strings.TrimSpace(answer), "%d", &n); err != nil || n < 1 || n > len(choices) {
			return fmt.Errorf("not a disk number")
		}
		disk = choices[n-1].path
	}
	opts := node.InstallOpts{Seed: seed, Reboot: reboot}
	if !yes {
		fmt.Printf("\nThis erases %s and writes Raitaro to it.\n", disk)
		fmt.Print("Continue? [y/N] ")
		answer, _ := in.ReadString('\n')
		if a := strings.ToLower(strings.TrimSpace(answer)); a != "y" && a != "yes" {
			return fmt.Errorf("left %s alone", disk)
		}
	}
	return node.Install(disk, opts)
}

// candidate is a whole disk one might install to.
type candidate struct {
	path, model string
	size        int64
}

func (c candidate) describe() string {
	gib := float64(c.size) / (1 << 30)
	if c.model != "" {
		return fmt.Sprintf("%.0f GiB  %s", gib, c.model)
	}
	return fmt.Sprintf("%.0f GiB", gib)
}

// listDisks names the whole disks of this machine, the ones worth installing
// to: real block devices, not partitions, loops, or memory disks.
func listDisks() []candidate {
	ents, err := os.ReadDir("/sys/class/block")
	if err != nil {
		return nil
	}
	var out []candidate
	for _, e := range ents {
		name := e.Name()
		if _, err := os.Stat("/sys/class/block/" + name + "/partition"); err == nil {
			continue // a partition, not a disk
		}
		if strings.HasPrefix(name, "loop") || strings.HasPrefix(name, "ram") ||
			strings.HasPrefix(name, "zram") || strings.HasPrefix(name, "dm-") ||
			strings.HasPrefix(name, "sr") {
			continue
		}
		size, err := diskSize(name)
		if err != nil || size == 0 {
			continue
		}
		out = append(out, candidate{
			path:  "/dev/" + name,
			model: diskModel(name),
			size:  size,
		})
	}
	return out
}

func diskSize(name string) (int64, error) {
	data, err := os.ReadFile("/sys/class/block/" + name + "/size")
	if err != nil {
		return 0, err
	}
	var sectors int64
	if _, err := fmt.Sscanf(strings.TrimSpace(string(data)), "%d", &sectors); err != nil {
		return 0, err
	}
	return sectors * 512, nil
}

func diskModel(name string) string {
	data, err := os.ReadFile(filepath.Join("/sys/class/block", name, "device/model"))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(data))
}
