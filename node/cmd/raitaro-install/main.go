// raitaro-install writes Raitaro onto a disk. It runs from the installer (or
// anywhere a seed image is at hand): it copies the seed to the disk and checks
// the result. The first boot of that disk grows it and sets it up. With
// --screen it is what the installer shows on the screen of the machine.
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
	screen := flag.Bool("screen", false, "ask on the screen, and again after an error")
	flag.Parse()
	if *screen {
		onScreen()
		return
	}
	if err := run(*disk, *seed, *yes, *reboot); err != nil {
		fmt.Fprintln(os.Stderr, "raitaro-install:", err)
		os.Exit(1)
	}
}

func onScreen() {
	in := bufio.NewReader(os.Stdin)
	for {
		fmt.Print("\033[H\033[2J\n  RAITARO\n\n  This puts Raitaro on a disk of this machine.\n\n")
		err := run("", "", false, false)
		if err == nil {
			fmt.Print("\nDone. Take the installer out of the machine, then press Enter to restart. ")
			if _, err := in.ReadString('\n'); err != nil {
				os.Exit(1) // the screen went away; systemd starts this again
			}
			if err = node.Reboot(); err == nil {
				select {}
			}
		}
		fmt.Printf("\n%v\n\nPress Enter to begin again. ", err)
		if _, err := in.ReadString('\n'); err != nil {
			os.Exit(1)
		}
	}
}

func run(disk, seed string, yes, reboot bool) error {
	in := bufio.NewReader(os.Stdin)
	if seed == "" {
		node.WaitMedium()
	}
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
		fmt.Printf("\nThis erases EVERYTHING on %s and writes Raitaro to it.\n", disk)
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
	parts       int
}

func (c candidate) describe() string {
	text := fmt.Sprintf("%.0f GiB", float64(c.size)/(1<<30))
	if c.model != "" {
		text += "  " + c.model
	}
	if c.parts > 0 {
		text += fmt.Sprintf("  (in use: %d partitions)", c.parts)
	}
	return text
}

// listDisks names the whole disks of this machine, the ones worth installing
// to: real block devices, not partitions, loops, or memory disks.
func listDisks() []candidate {
	ents, err := os.ReadDir("/sys/class/block")
	if err != nil {
		return nil
	}
	medium := node.MediumDisk()
	var out []candidate
	for _, e := range ents {
		name := e.Name()
		if _, err := os.Stat("/sys/class/block/" + name + "/partition"); err == nil {
			continue // a partition, not a disk
		}
		if strings.HasPrefix(name, "loop") || strings.HasPrefix(name, "ram") ||
			strings.HasPrefix(name, "zram") || strings.HasPrefix(name, "dm-") ||
			strings.HasPrefix(name, "sr") || strings.HasPrefix(name, "fd") || name == medium {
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
			parts: partitions(name),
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

func partitions(name string) int {
	found, _ := filepath.Glob(filepath.Join("/sys/class/block", name, name+"*", "partition"))
	return len(found)
}
