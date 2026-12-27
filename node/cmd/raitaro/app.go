package main

// The apps (docs/apps.md): each app is a folder with app.yml and compose.yml
// under /opt/raitaro/apps, run by docker compose. This is the Go port of the
// old bin/raitaro cmd_app.

import (
	"context"
	"errors"
	"fmt"
	"io"
	neturl "net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"raitaro/internal/api"
	"raitaro/internal/client"
	"raitaro/internal/node"
	"raitaro/internal/pack"
)

const appsDir = "/opt/raitaro/apps"
const dataAppsDir = "/data/apps"
const appConfigRoot = "/data/raitaro/apps"

const appUsage = `usage: raitaro app list
       raitaro app install|start|stop|restart|remove|status|logs|update|dump ID
       raitaro app place ID follow|MACHINE... [--fresh]
                                                (cluster: where it runs; its data comes along,
                                                with --fresh it starts without)
       raitaro app reach ID lan|tailnet         (who may open its ports)
       raitaro app gate ID off|session|ask      (Kinko Gate in front of its page: nobody asks,
                                                signed in to the node, or approved in Kinko)
       raitaro app name ID HOST                 (the name it is reached by)
       raitaro app allow ID ADDRESS:PORT...     (what an app with internet may reach in the LAN;
                                                without an address nothing)
       raitaro app cert ID DIR                  (its certificate: fullchain.pem and privkey.pem,
                                                for added apps with https)
       raitaro app devices ID [any|nvidia|amd|intel] [serial]
                                                (pass on the graphics card, USB sticks;
                                                nothing: none)
       raitaro app password ID                  (what the node made up to sign in with)
       raitaro app migrate ID                   (its own database into the node's)
       raitaro app check DIR                    (is this a valid package?)
       raitaro app add DIR|FILE|-               (put somebody's app into the store)
       raitaro app drop ID                      (take it out again)`

func appCmd(args []string) error {
	action := "list"
	if len(args) > 0 {
		action = args[0]
	}
	id := ""
	if len(args) > 1 {
		id = args[1]
	}
	switch action {
	case "list":
		return appList()
	case "check":
		p, err := readPackage(id)
		if err == nil {
			fmt.Printf("  %s %s is a valid package.\n%s", p.Manifest.Name, p.Manifest.Version, grants(p.Manifest.Needs))
		}
		return err
	case "add":
		return appAdd(id)
	case "drop":
		if id == "" {
			return errors.New(appUsage)
		}
		return client.Call("DELETE", "/packages/"+neturl.PathEscape(id), nil, nil)
	case "place":
		return appPlace(args[1:])
	case "reach":
		if len(args) != 3 {
			return errors.New(appUsage)
		}
		return appCall(id, action, api.AppRequest{Reach: args[2]})
	case "gate":
		if len(args) != 3 {
			return errors.New(appUsage)
		}
		return appCall(id, action, api.AppRequest{Gate: args[2]})
	case "name":
		if len(args) != 3 {
			return errors.New(appUsage)
		}
		return appCall(id, action, api.AppRequest{Host: args[2]})
	case "allow":
		if id == "" {
			return errors.New(appUsage)
		}
		return appCall(id, action, api.AppRequest{Allow: strings.Join(args[2:], " ")})
	case "devices":
		if id == "" {
			return errors.New(appUsage)
		}
		return appCall(id, action, api.AppRequest{Devices: strings.Join(args[2:], " ")})
	case "cert":
		if len(args) != 3 {
			return errors.New(appUsage)
		}
		cert, err1 := os.ReadFile(filepath.Join(args[2], "fullchain.pem"))
		key, err2 := os.ReadFile(filepath.Join(args[2], "privkey.pem"))
		if err := errors.Join(err1, err2); err != nil {
			return err
		}
		return appCall(id, action, api.AppRequest{Cert: string(cert), Key: string(key)})
	case "password":
		var out struct{ Text string }
		err := client.Call("GET", "/apps/"+neturl.PathEscape(id)+"/password", nil, &out)
		if err == nil {
			fmt.Println(out.Text)
		}
		return err
	case "remove", "migrate":
		return appCall(id, action, api.AppRequest{})
	case "install", "start", "stop", "restart", "logs", "status", "update", "dump":
		// The node service does it for added apps, and in a cluster, where
		// every machine has a part in it.
		if id != "" && action == "update" {
			return appCall(id, action, api.AppRequest{})
		}
		if id != "" && appByService(id) {
			switch action {
			case "logs":
				var out struct{ Text string }
				err := client.Call("GET", "/apps/"+neturl.PathEscape(id)+"/logs", nil, &out)
				fmt.Print(out.Text)
				return err
			case "status":
				return appStatus(id)
			case "install", "start", "stop", "restart":
				return appCall(id, action, api.AppRequest{})
			}
			if isAdded(id) {
				return fmt.Errorf("%s is an added app, that works for apps of the image only", id)
			}
		}
		if action == "install" {
			return appInstall(id)
		}
		return appRun(action, id)
	default:
		return errors.New(appUsage)
	}
}

func isAdded(id string) bool {
	_, err := os.Stat(filepath.Join(appsDir, id, "compose.yml"))
	return err != nil
}

func appByService(id string) bool {
	if isAdded(id) || manifestLine(id, "database") != "" {
		return true
	}
	s, err := client.Status()
	return err == nil && s.Cluster != nil
}

func readPackage(from string) (*pack.Package, error) {
	if from == "" {
		return nil, errors.New(appUsage)
	}
	if fi, err := os.Stat(from); err == nil && fi.IsDir() {
		return pack.ReadDir(from)
	}
	in := io.Reader(os.Stdin)
	if from != "-" {
		f, err := os.Open(from)
		if err != nil {
			return nil, err
		}
		defer f.Close()
		in = f
	}
	data, err := io.ReadAll(io.LimitReader(in, pack.MaxSize+1))
	if err != nil {
		return nil, err
	}
	return pack.Read(data)
}

func grants(needs []string) string {
	text := map[string]string{
		"bitcoind": "read the chain and send transactions", "full": "it needs a full node",
		"lnd:readonly": "read everything in Lightning: balances, channels, payments",
		"lnd:invoice":  "make invoices and see whether they are paid", "tor": "reach the internet through Tor",
		"internet": "reach the internet, but not your own network", "electrum": "look up addresses in Fulcrum",
		"files":   "read and change the shared files of the node",
		"media":   "talk to the other media apps on this machine, like Transmission and Jellyfin",
		"network": "reach the devices in your own network and the internet, directly", "dns": "ask for names in the internet",
		"gpu": "use a graphics card, if you say so", "serial": "use USB sticks, if you say so",
	}
	out := "  It may:\n"
	for _, n := range needs {
		out += "    " + n + ": " + text[n] + "\n"
	}
	if len(needs) == 0 {
		return "  It asks for nothing on this node.\n"
	}
	return out
}

func appAdd(from string) error {
	p, err := readPackage(from)
	if err != nil {
		return err
	}
	var info api.PackageInfo
	if err := client.CallSlow("POST", "/packages", api.Package{Data: p.Tar()}, &info); err != nil {
		return err
	}
	fmt.Printf("  %s %s is in the store of this node now.\n%s  sha256 %s\n  Next: raitaro app install %s, or in the browser.\n",
		info.Name, info.Version, grants(info.Needs), info.Sum, info.ID)
	return nil
}

func appPlace(args []string) error {
	if len(args) < 2 {
		return errors.New(appUsage)
	}
	fresh := args[len(args)-1] == "--fresh"
	if fresh {
		args = args[:len(args)-1]
	}
	if len(args) < 2 {
		return errors.New(appUsage)
	}
	r := api.AppRequest{Mode: "on", On: args[1:], Fresh: fresh}
	if args[1] == "follow" && len(args) == 2 {
		r = api.AppRequest{Mode: "follow", Fresh: fresh}
	}
	return appCall(args[0], "place", r)
}

func getApp(id string) (*api.App, error) {
	var list []api.App
	if err := client.Call("GET", "/apps", nil, &list); err != nil {
		return nil, err
	}
	for _, a := range list {
		if a.ID == id {
			return &a, nil
		}
	}
	return nil, fmt.Errorf("no such app: %s", id)
}

// appCall asks the node service and waits until it is done.
func appCall(id, action string, r api.AppRequest) error {
	if id == "" {
		return errors.New(appUsage)
	}
	if err := client.Call("POST", "/apps/"+neturl.PathEscape(id)+"/"+action, r, nil); err != nil {
		return err
	}
	said, quiet := "", 0
	for quiet < 3 { // in a cluster the machines begin one after the other
		time.Sleep(time.Second)
		a, err := getApp(id)
		if err != nil {
			return err
		}
		if a.Job == nil {
			quiet++
			continue
		}
		if a.Job.Error != "" {
			return errors.New(a.Job.Error)
		}
		quiet = 0
		if a.Job.Phase != said {
			said = a.Job.Phase
			fmt.Printf("  %s ...\n", said)
		}
	}
	return appStatus(id)
}

func appStatus(id string) error {
	a, err := getApp(id)
	if err != nil {
		return err
	}
	word := func(installed, running, failing bool) string {
		switch {
		case failing:
			return "keeps crashing"
		case running:
			return "running"
		case installed:
			return "installed"
		}
		return "-"
	}
	if len(a.Places) == 0 {
		fmt.Printf("  %s %s: %s\n", a.Name, a.Version, word(a.Installed, a.Running, a.Failing))
		if a.Login != "" {
			fmt.Printf("  Let this machine in: %s\n", a.Login)
		}
		return nil
	}
	defer func() {
		if a.Migrate {
			fmt.Printf("  It has a database of its own, on one machine. Into the node's: raitaro app migrate %s\n", a.ID)
		}
	}()
	fmt.Printf("  %s %s", a.Name, a.Version)
	if a.Mode == "follow" {
		fmt.Print(", runs on the active machine")
	}
	fmt.Println()
	for _, p := range a.Places {
		state := word(p.Installed, p.Running, p.Failing)
		if !p.Online {
			state = "offline"
		}
		if p.Job != nil && p.Job.Error != "" {
			state = "failed: " + p.Job.Error
		}
		if p.Login != "" {
			state = "waits for you: " + p.Login
		}
		fmt.Printf("    %-16s %s\n", p.Machine, state)
	}
	return nil
}

func appList() error {
	var list []api.App
	if err := client.Call("GET", "/apps", nil, &list); err == nil {
		for _, a := range list {
			from := ""
			if a.Added && !a.Shipped {
				from = " [added]"
			}
			fmt.Printf("  %-12s %s%s\n", a.ID, a.Description, from)
		}
		return nil
	}
	entries, err := os.ReadDir(appsDir)
	if err != nil {
		return fmt.Errorf("cannot read %s: %w", appsDir, err)
	}
	for _, e := range entries {
		if e.IsDir() {
			fmt.Printf("  %-12s %s\n", e.Name(), appDescription(e.Name()))
		}
	}
	return nil
}

func appDescription(id string) string { return manifestLine(id, "description") }

func manifestLine(id, key string) string {
	data, err := os.ReadFile(filepath.Join(appsDir, id, "app.yml"))
	if err != nil {
		return ""
	}
	for _, line := range strings.Split(string(data), "\n") {
		if v, ok := strings.CutPrefix(line, key+":"); ok {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

// appDataDir is where an app keeps its runtime state: the data path from its
// app.yml, or /data/apps/<id> when the manifest does not say. This directory
// is mounted writable into the container -- it holds the app's data, not its
// configuration (see appConfigDir).
func appDataDir(id string) string {
	data, err := os.ReadFile(filepath.Join(appsDir, id, "app.yml"))
	if err == nil {
		for _, line := range strings.Split(string(data), "\n") {
			if v, ok := strings.CutPrefix(line, "data:"); ok {
				if v = strings.TrimSpace(v); v != "" {
					return v
				}
			}
		}
	}
	return filepath.Join(dataAppsDir, id)
}

// appConfigDir is where an app's .env and configuration files live. The
// directory is root-owned and sits outside the container's writable mounts,
// so the app cannot replace its own .env -- and thus cannot change what the
// next "raitaro app start" runs as root. The configuration files are
// bind-mounted read-only into the container from here.
func appConfigDir(id string) string {
	return filepath.Join(appConfigRoot, id)
}

// appInstall runs the app's setup.sh: the user, the data dir, the config with
// the secrets and the .env for docker compose. The image root is read-only,
// so setup.sh writes all of that under /data.
func appInstall(id string) error {
	if id == "" {
		return fmt.Errorf("usage: raitaro app install <id>")
	}
	dir := filepath.Join(appsDir, id)
	if _, err := os.Stat(filepath.Join(dir, "compose.yml")); err != nil {
		return fmt.Errorf("no such app: %s", id)
	}
	if os.Geteuid() != 0 {
		return fmt.Errorf("run as root: sudo raitaro app install %s", id)
	}
	script := filepath.Join(dir, "setup.sh")
	if _, err := os.Stat(script); err != nil {
		return fmt.Errorf("app %s has no setup script (%s)", id, script)
	}
	last := -1
	if err := node.PullBases(context.Background(), id, func(f float64) {
		if p := int(f * 10); p != last {
			last = p
			fmt.Printf("  download %d %%\n", p*10)
		}
	}); err != nil {
		return err
	}
	cmd := exec.Command("/bin/sh", script)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	if err := cmd.Run(); err != nil {
		return err
	}
	return node.MarkImageApp(id)
}

func appRun(action, id string) error {
	if id == "" {
		return fmt.Errorf("usage: raitaro app %s <id>", action)
	}
	dir := filepath.Join(appsDir, id)
	if _, err := os.Stat(filepath.Join(dir, "compose.yml")); err != nil {
		return fmt.Errorf("no such app: %s", id)
	}
	if os.Geteuid() != 0 {
		return fmt.Errorf("run as root: sudo raitaro app %s %s", action, id)
	}
	// The .env with the image and the uid/gid lives in the app's config dir
	// (root-owned, outside the container's mounts), not in its data dir: the
	// project dir under /opt is read-only, and the data dir is writable by the
	// app, which must not be able to replace the .env the next start reads.
	envFile := filepath.Join(appConfigDir(id), ".env")
	base := []string{"compose"}
	if _, err := os.Stat(envFile); err == nil {
		base = append(base, "--env-file", envFile)
	} else if action == "start" || action == "restart" {
		return fmt.Errorf("%s is not installed yet: run raitaro app install %s", id, id)
	}
	compose := func(args ...string) error {
		cmd := exec.Command("docker", append(base, args...)...)
		cmd.Dir = dir
		cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
		return cmd.Run()
	}
	switch action {
	case "start":
		return compose("up", "-d")
	case "stop":
		return compose("down")
	case "restart":
		return compose("restart")
	case "status":
		return compose("ps")
	case "logs":
		return compose("logs", "--tail=100", "-f")
	case "dump":
		// The app's own backup to stdout, as its app.yml names it
		// ("dump: <service> <command>"), e.g. BTCPay's database.
		args := appDump(id)
		if args == nil {
			return fmt.Errorf("app %s has no dump", id)
		}
		if len(args) == 2 && strings.HasSuffix(args[1], ".sh") {
			// A script next to the app.yml, run by sh inside the container.
			f, err := os.Open(filepath.Join(dir, filepath.Base(args[1])))
			if err != nil {
				return err
			}
			defer f.Close()
			cmd := exec.Command("docker", append(base, "exec", "-T", args[0], "sh")...)
			cmd.Dir, cmd.Stdin, cmd.Stdout, cmd.Stderr = dir, f, os.Stdout, os.Stderr
			return cmd.Run()
		}
		return compose(append([]string{"exec", "-T"}, args...)...)
	}
	return nil
}

// appDump reads "dump: <service> <command ...>" from the app's app.yml.
func appDump(id string) []string {
	data, err := os.ReadFile(filepath.Join(appsDir, id, "app.yml"))
	if err != nil {
		return nil
	}
	for _, line := range strings.Split(string(data), "\n") {
		if v, ok := strings.CutPrefix(line, "dump:"); ok {
			if f := strings.Fields(v); len(f) >= 2 {
				return f
			}
		}
	}
	return nil
}
