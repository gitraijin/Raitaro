package node

// Apps that follow lnd: an app whose app.yml says "follows: lnd" (or "cln", for
// Core Lightning, or "lightning" for either) is restarted each time it becomes
// active again -- after a boot (the apps' containers
// start long before lnd has unlocked its wallet), an update or a restart of
// lnd. ThunderHub needs that: it subscribes to lnd's events once, when it
// starts, and stays without them when lnd was not there yet.

import (
	"context"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// appFollows reads "follows: <unit>" from an app.yml.
func appFollows(manifest []byte) string {
	for _, line := range strings.Split(string(manifest), "\n") {
		if i := strings.Index(line, "#"); i >= 0 {
			line = line[:i]
		}
		if v, ok := strings.CutPrefix(line, "follows:"); ok {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

// lightningFollowers are the installed apps that follow it: "lnd" or "cln".
func lightningFollowers(apps, conf, kind string) []string {
	var ids []string
	entries, _ := os.ReadDir(apps)
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		if _, err := os.Stat(filepath.Join(conf, e.Name(), ".env")); err != nil {
			continue
		}
		data, err := os.ReadFile(filepath.Join(apps, e.Name(), "app.yml"))
		if f := appFollows(data); err == nil && (f == kind || f == "lightning") {
			ids = append(ids, e.Name())
		}
	}
	return ids
}

// watchLnd restarts the apps that follow lnd once per start of lnd: when
// lnd's server is active and this run of lnd.service (its InvocationID) has
// not been handled yet. A quick restart of lnd between two looks is caught
// too, and a stopped app stays stopped.
func (n *Node) watchLnd(ctx context.Context) {
	handled := ""
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(5 * time.Second):
		}
		s := n.Setup()
		unit, _ := lightningUnits(s)
		run := unitInvocation(unit)
		if s == nil || run == "" || run == handled {
			continue
		}
		if unit == unitCln {
			if clnStatus(ctx, s.Network).State != "ready" {
				continue
			}
		} else if lndState(ctx) != "SERVER_ACTIVE" {
			continue
		}
		handled = run
		for _, id := range lightningFollowers(appsDir, appConfigRoot, strings.TrimSuffix(unit, ".service")) {
			if err := restartRunningApp(ctx, id); err != nil {
				log.Printf("Lightning is active: restarting %s: %v", id, err)
			} else {
				log.Printf("Lightning is active: restarted %s", id)
			}
		}
	}
}

// unitInvocation identifies the current run of a unit; it changes with
// every start.
func unitInvocation(unit string) string {
	out, _ := exec.Command("systemctl", "show", "-P", "InvocationID", unit).Output()
	return strings.TrimSpace(string(out))
}

func restartRunningApp(ctx context.Context, id string) error {
	compose := func(args ...string) ([]byte, error) {
		cmd := exec.CommandContext(ctx, "docker", append([]string{"compose", "--env-file",
			filepath.Join(appConfigRoot, id, ".env")}, args...)...)
		cmd.Dir = filepath.Join(appsDir, id)
		return cmd.Output()
	}
	running, err := compose("ps", "--status", "running", "-q")
	if err != nil || strings.TrimSpace(string(running)) == "" {
		return err // not running: nothing to do
	}
	_, err = compose("restart")
	return err
}
