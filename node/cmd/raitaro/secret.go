package main

// raitaro secret: the few secrets an admin hands in or needs to read, without
// a root shell. The secrets folder is root-only; everything else in it is
// made by the node and stays out of reach here.

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

const secretsDir = "/data/raitaro/secrets"

var (
	settable = []string{"tailscale-auth-key", "loki-url"}
	showable = []string{"thunderhub-password", "rtl-password", "loki-url"}
)

func secretCmd(args []string) error {
	if len(args) != 2 || (args[0] != "set" && args[0] != "show") {
		return errors.New("usage: raitaro secret set NAME < value | raitaro secret show NAME")
	}
	if os.Geteuid() != 0 {
		return fmt.Errorf("run as root: sudo raitaro secret %s %s", args[0], args[1])
	}
	name, path := args[1], filepath.Join(secretsDir, args[1])
	if args[0] == "show" {
		if !slices.Contains(showable, name) {
			return fmt.Errorf("raitaro secret show takes %s", strings.Join(showable, ", "))
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return fmt.Errorf("no %s yet", name)
		}
		fmt.Println(strings.TrimSpace(string(data)))
		return nil
	}
	if !slices.Contains(settable, name) {
		return fmt.Errorf("raitaro secret set takes %s", strings.Join(settable, ", "))
	}
	data, err := io.ReadAll(io.LimitReader(os.Stdin, 4096))
	if err != nil {
		return err
	}
	v := strings.TrimSpace(string(data))
	if v == "" || strings.ContainsAny(v, "\n\r") {
		return errors.New("give the value as one line on stdin")
	}
	if err := os.MkdirAll(secretsDir, 0o700); err != nil {
		return err
	}
	tmp := path + ".new"
	if err := os.WriteFile(tmp, []byte(v+"\n"), 0o600); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		return err
	}
	fmt.Printf("  %s stored. Run the app's install again to use it.\n", name)
	return nil
}
