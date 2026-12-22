package main

// `raitaro nwc` is the nwc app's own command line, run inside its container:
// create and manage the Nostr Wallet Connect links. This is the Go port of
// the old bin/raitaro cmd_nwc.

import (
	"fmt"
	"os"
	"os/exec"
	"strings"
)

func nwcCmd(args []string) error {
	if os.Geteuid() != 0 {
		return fmt.Errorf("run as root: sudo raitaro nwc ...")
	}
	out, err := exec.Command("docker", "inspect", "-f", "{{.State.Running}}", "raitaro-nwc").Output()
	if err != nil || strings.TrimSpace(string(out)) != "true" {
		return fmt.Errorf("the nwc app is not running (install: sudo raitaro app install nwc · start: sudo raitaro app start nwc)")
	}
	if len(args) == 0 {
		args = []string{"help"}
	}
	cmd := exec.Command("docker", append([]string{"exec", "-i", "raitaro-nwc", "/raitaro-nwc"}, args...)...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	return cmd.Run()
}
