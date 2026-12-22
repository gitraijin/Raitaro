package main

// raitaro update installs a new system version from the artifacts of one
// release. The machine reboots into it; the old system stays on its slot and
// comes back by itself when the new one is not healthy.

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"raitaro/internal/api"
	"raitaro/internal/client"
)

const updateUsage = `usage: raitaro update                  what there is, and how far it is
       raitaro update check            ask now (through Tor)
       raitaro update install|stop     all machines, one after the other
       raitaro update daily on|off     ask once a day
       raitaro update count on|off     say which version asks, so that RaijinHub knows how many there are
       raitaro update source URL|default
       raitaro update DIRECTORY        this machine, from the files of a build
       raitaro update --status
       raitaro update make IMAGES OUT --key FILE [--notes DIR]   (for whoever publishes)`

func showUpdates() error {
	var u api.Updates
	if err := client.Call("GET", "/updates", nil, &u); err != nil {
		return err
	}
	switch {
	case u.Rolling != "":
		fmt.Printf("  updating to %s\n", u.Rolling)
	case u.Newer:
		fmt.Printf("  %s is there: raitaro update install\n", u.Latest)
	case u.Latest != "":
		fmt.Println("  This is the newest version.")
	default:
		fmt.Println("  Not looked for new versions yet: raitaro update check")
	}
	if u.Error != "" {
		fmt.Println("  " + u.Error)
	}
	for _, m := range u.Machines {
		state := m.State
		if m.State == "load" && m.Progress >= 0 {
			state = fmt.Sprintf("load %.0f %%", m.Progress*100)
		}
		if !m.Online {
			state = "not reachable"
		}
		fmt.Printf("    %-16s %-12s %s %s\n", m.Name, m.Version, state, m.Error)
	}
	fmt.Printf("  daily question: %s, with version: %s\n", onOff(u.Check), onOff(u.Count))
	return nil
}

func onOff(b bool) string {
	if b {
		return "on"
	}
	return "off"
}

func updateCmd(args []string) error {
	if len(args) == 0 {
		return showUpdates()
	}
	yes, no := true, false
	switch args[0] {
	case "check":
		if err := client.CallSlow("POST", "/updates/check", api.UpdateAction{}, nil); err != nil {
			return err
		}
		return showUpdates()
	case "install":
		var u api.Updates
		if err := client.Call("GET", "/updates", nil, &u); err != nil {
			return err
		}
		if !u.Newer {
			return errors.New("there is no newer version")
		}
		if err := client.CallSlow("POST", "/updates/install", api.UpdateAction{Version: u.Latest}, nil); err != nil {
			return err
		}
		fmt.Printf("  updating to %s, one machine after the other; see raitaro update\n", u.Latest)
		return nil
	case "stop":
		return client.CallSlow("POST", "/updates/stop", api.UpdateAction{}, nil)
	case "daily", "count":
		if len(args) != 2 || args[1] != "on" && args[1] != "off" {
			return errors.New(updateUsage)
		}
		v := &no
		if args[1] == "on" {
			v = &yes
		}
		in := api.UpdateAction{Check: v}
		if args[0] == "count" {
			in = api.UpdateAction{Count: v}
		}
		return client.CallSlow("POST", "/updates/settings", in, nil)
	case "source":
		if len(args) != 2 {
			return errors.New(updateUsage)
		}
		if args[1] == "default" {
			args[1] = ""
		}
		return client.CallSlow("POST", "/updates/settings", api.UpdateAction{Source: &args[1]}, nil)
	case "make":
		return releaseMake(args[1:])
	}
	if args[0] == "--status" {
		var out map[string]any
		if err := client.Call("GET", "/update", nil, &out); err != nil {
			return err
		}
		printUpdate(out)
		return nil
	}
	dir, err := filepath.Abs(args[0])
	if err != nil {
		return err
	}
	if fi, err := os.Stat(dir); err != nil || !fi.IsDir() {
		return fmt.Errorf("%s is not a directory with the release artifacts", dir)
	}
	var out map[string]any
	if err := client.Call("POST", "/update", api.UpdateRequest{Path: dir}, &out); err != nil {
		return err
	}
	st, _ := out["state"].(string)
	if st != "trying" {
		printUpdate(out)
		return errors.New("the update did not start")
	}
	fmt.Printf("  updating to %v -- the machine will reboot into it,\n", out["to"])
	fmt.Println("  the old system stays ready and comes back when this one is not healthy.")
	last := ""
	deadline := time.Now().Add(20 * time.Minute)
	for time.Now().Before(deadline) {
		time.Sleep(2 * time.Second)
		var s map[string]any
		if err := client.Call("GET", "/update", nil, &s); err != nil {
			fmt.Println("  the machine is rebooting.")
			return nil
		}
		if step, _ := s["step"].(string); step != "" && step != last {
			last = step
			fmt.Println("  " + step)
		}
		if state, _ := s["state"].(string); state == "aborted" {
			return fmt.Errorf("the update stopped at %q", last)
		}
	}
	return errors.New("the update is still running; raitaro update --status")
}

func printUpdate(m map[string]any) {
	st, _ := m["state"].(string)
	fmt.Printf("  state: %v\n", st)
	if step, ok := m["step"].(string); ok && step != "" {
		fmt.Printf("  step:  %v\n", step)
	}
	if from, ok := m["from"].(string); ok && from != "" {
		fmt.Printf("  from:  %v  to: %v\n", from, m["to"])
	}
	if a, ok := m["attempts"].(float64); ok && a > 0 {
		fmt.Printf("  tries: %v\n", int(a))
	}
}
