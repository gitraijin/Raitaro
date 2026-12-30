package node

// The apps for the web: which ones the image carries, what they are doing, and
// install, start, stop, restart and remove. An app is what docs/apps.md says: a
// read-only folder under /opt/raitaro/apps. A browser picks one of those by its
// id and can hand over the secrets its app.yml asks for, nothing else -- no
// image names, no commands, no files.
//
// An action runs in the background; the browser reads its progress from the
// app list. The download is measured: raitarod pulls the images itself through
// Docker's API, which reports the bytes of every layer.

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"maps"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"raitaro/internal/api"
	"raitaro/internal/pack"
)

const dockerSocket = "/run/docker.sock"

// appTimeout ends an action that hangs. BlindBit is built from source and
// BTCPay is a big download, both on slow machines and lines.
const appTimeout = 2 * time.Hour

var appIDRe = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*$`)
var storeIDRe = regexp.MustCompile(`^[0-9a-f]{10}$`)

// manifestValue reads "key: value" from an app.yml.
func manifestValue(manifest []byte, key string) string {
	for _, line := range strings.Split(string(manifest), "\n") {
		if v, ok := strings.CutPrefix(line, key+":"); ok {
			if i := strings.Index(v, " #"); i >= 0 {
				v = v[:i]
			}
			return strings.TrimSpace(v)
		}
	}
	return ""
}

// manifestList reads "key: [a, b]" or "key: a b".
func manifestList(manifest []byte, key string) []string {
	return append([]string{}, strings.FieldsFunc(manifestValue(manifest, key),
		func(r rune) bool { return strings.ContainsRune("[], ", r) })...)
}

// appOpen is the address of the app's web page. {host} stays: only the browser
// knows by which name it reaches this node. "" when a variable has no value.
func appOpen(manifest []byte, env map[string]string) string {
	missing := false
	v := sniVarRe.ReplaceAllStringFunc(manifestValue(manifest, "open"), func(m string) string {
		s := sniVarRe.FindStringSubmatch(m)
		val := cmpOr(env[s[1]], s[3])
		missing = missing || val == ""
		return val
	})
	if missing || !strings.HasPrefix(v, "http://") && !strings.HasPrefix(v, "https://") {
		return ""
	}
	return v
}

// appBlocked says why an app cannot be installed on this node: "witness",
// "full" (it needs every block), "cln" (it knows only lnd, and here is Core
// Lightning), "lnd" (the other way round) or "wallet" (it needs the wallet).
func appBlocked(needs []string, s *api.Setup, wallet bool) string {
	switch {
	case s.Chain == "witness":
		return "witness"
	case s.Chain == "prune" && slices.Contains(needs, "full"):
		return "full"
	case s.Lightning == "cln" && needsLnd(needs):
		return "cln"
	case s.Lightning == "lnd" && slices.Contains(needs, "cln"):
		return "lnd"
	case !wallet && needsLightning(needs):
		return "wallet"
	}
	return ""
}

func listApps(apps, conf, secrets string, s *api.Setup, wallet bool) []api.App {
	list := []api.App{}
	entries, _ := os.ReadDir(apps)
	for _, e := range entries {
		id := e.Name()
		manifest, err := os.ReadFile(filepath.Join(apps, id, "app.yml"))
		if err != nil || !appIDRe.MatchString(id) {
			continue
		}
		_, err = os.Stat(filepath.Join(conf, id, ".env"))
		a := api.App{
			ID: id, Name: cmpOr(manifestValue(manifest, "name"), id), Version: manifestValue(manifest, "version"),
			Description: manifestValue(manifest, "description"), Needs: manifestList(manifest, "needs"),
			Installed: err == nil, Ports: []api.AppPort{}, Asks: []api.AppSecret{}, Author: manifestValue(manifest, "author"),
		}
		a.Blocked = appBlocked(a.Needs, s, wallet)
		a.CanGate = manifestValue(manifest, "open") != ""
		ports, _ := AppPorts(id, manifest)
		for _, p := range ports {
			access := reachAccess(p.Access, readReach(conf, id))
			a.Ports = append(a.Ports, api.AppPort{Port: p.Port, Name: p.Name, Access: append([]string{}, access...)})
		}
		for _, name := range manifestList(manifest, "asks") {
			name, optional := strings.CutSuffix(name, "?")
			fi, err := os.Stat(filepath.Join(secrets, name))
			a.Asks = append(a.Asks, api.AppSecret{Name: name, Optional: optional, Set: err == nil && fi.Size() > 0})
		}
		if a.Installed {
			env := readEnv(filepath.Join(conf, id, ".env"))
			a.Open = appOpen(manifest, env)
			if a.Gate = readGate(conf, id); a.Gate != "" {
				a.Open = strings.Replace(a.Open, "http://", "https://", 1)
			}
			a.User = manifestValue(manifest, "login")
			a.Devices = readDevices(conf, id)
			a.Password = a.User != "" || manifestValue(manifest, "password") != ""
			if slices.Contains(a.Needs, "internet") {
				a.Allow = append(a.Allow, readAllow(conf, id)...)
			}
			if v := manifestValue(manifest, "named"); v != "" {
				a.Named, a.HostName = true, env[v]
				a.TLS = appTLS(filepath.Join(appData(id), "tls", "fullchain.pem"), a.HostName)
				if apps == packagesDir && a.TLS == nil {
					a.TLS = appTLS(webPem, a.HostName)
				}
				if apps == packagesDir && a.Open != "" && net.ParseIP(a.HostName) == nil {
					a.Open = "https://" + a.HostName + "/" // port 443 leads there, see sni.go
				}
			}
		}
		list = append(list, a)
	}
	return list
}

// localApps are the apps of the image and the added ones, and what they are
// doing on this machine.
func (n *Node) localApps(ctx context.Context) ([]api.App, error) {
	s := n.Setup()
	if s == nil {
		return nil, errors.New("set up the node first")
	}
	// Asked before looking: what ends meanwhile may have changed what we saw.
	n.appMu.Lock()
	busy := maps.Clone(n.appJobs)
	n.appMu.Unlock()
	s.Lightning = cmpOr(s.Lightning, "lnd")
	wallet := exists(macaroonDir(s.Network) + "/admin.macaroon")
	if s.Lightning == "cln" {
		wallet = exists(clnKey(s.Network))
	}
	list := listApps(appsDir, appConfigRoot, secretsDir, s, wallet)
	offerImageApps(list)
	added := listApps(packagesDir, appConfigRoot, secretsDir, s, wallet)
	added = withShipped(added, listApps(shippedDir, appConfigRoot, secretsDir, s, wallet))
	added = withStores(added, readStoreConf(), func(e storeEntry) []api.App {
		return listApps(filepath.Join(storesDir, e.ID), appConfigRoot, secretsDir, s, wallet)
	})
	for _, a := range added {
		if !slices.ContainsFunc(list, func(b api.App) bool { return b.ID == a.ID }) {
			a.Added = true
			list = append(list, a)
		}
	}
	running, half := runningProjects(ctx), halfStarted(ctx)
	login := ""
	if _, ok := running["raitaro-tailscale"]; ok {
		login = loginLink(ctx)
	}
	if address := n.nodeAddress(ctx); address != "" {
		setupAddress.Store(address)
	}
	tail := tailnetAddress()
	n.appMu.Lock()
	defer n.appMu.Unlock()
	for i := range list {
		list[i].Failing, list[i].Running = running["raitaro-"+list[i].ID]
		if list[i].ID == "tailscale" && list[i].Running {
			list[i].Login = login
		}
		if slices.Contains(list[i].Needs, "gpu") || slices.Contains(list[i].Needs, "serial") {
			list[i].Found = deviceList("")
		}
		list[i].Migrate = list[i].Installed && ownDatabase(list[i].ID)
		j := n.appJobs[list[i].ID]
		if was := busy[list[i].ID]; j == nil && was != nil && was.Error == "" {
			j = was
		}
		if j != nil {
			c := *j
			list[i].Job = &c
			if c.Action == "move" {
				list[i].Job.Progress = n.moveProgress(list[i].ID)
			}
		}
		if half["raitaro-"+list[i].ID] && (j == nil || j.Error != "") {
			list[i].Half, list[i].Failing = true, list[i].Running
		}
		n.copyInfo(&list[i])
		list[i].CanGate = list[i].CanGate && list[i].Added
		list[i].Tailnet, list[i].Here = tail, true
	}
	return list, nil
}

// Apps are the apps for the web, in a cluster those of all its machines.
func (n *Node) Apps(ctx context.Context) ([]api.App, error) {
	list, err := n.localApps(ctx)
	if c := n.Cluster(); err == nil && c != nil && c.Secrets != nil {
		n.placeApps(ctx, c, list)
	}
	return list, err
}

// runningProjects are the compose projects with a container that runs; true
// for one that crashes again and again.
// halfStarted are the apps with a container that was made but never started: the
// start was given up in between. (One that ends by itself has "exited".)
func halfStarted(ctx context.Context) map[string]bool {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	out, _ := exec.CommandContext(ctx, "docker", "ps", "--all", "--filter", "status=created", "--format", `{{.Label "com.docker.compose.project"}}`).Output()
	set := map[string]bool{}
	for _, l := range strings.Fields(string(out)) {
		set[l] = true
	}
	return set
}

func runningProjects(ctx context.Context) map[string]bool {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	out, _ := exec.CommandContext(ctx, "docker", "ps", "--format", `{{.Label "com.docker.compose.project"}} {{.State}}`).Output()
	set := map[string]bool{}
	for _, l := range strings.Split(string(out), "\n") {
		if f := strings.Fields(l); len(f) == 2 {
			set[f[0]] = set[f[0]] || f[1] == "restarting"
		}
	}
	return set
}

var appPhases = map[string]string{"install": "prepare", "update": "prepare", "start": "start", "stop": "stop", "restart": "restart", "remove": "remove", "migrate": "move", "move": "move", "rename": "restart"}

// AppAction starts one action on one app and returns; see Apps for the rest.
// In a cluster it also takes "place": where the app lives.
func (n *Node) AppAction(ctx context.Context, id, action string, r api.AppRequest) error {
	c := n.Cluster()
	switch action {
	case "install", "start", "stop", "restart", "remove", "migrate", "reach", "name", "allow", "update", "devices", "gate", "cert":
	case "place":
		if c == nil {
			return errors.New("this node has no cluster")
		}
	default:
		return errors.New("action must be install, start, stop, restart, remove, migrate, reach, name, allow, update, devices, gate, cert or, in a cluster, place")
	}
	if !dataReady() {
		return errors.New("the data disk is not mounted")
	}
	list, err := n.Apps(ctx)
	if err != nil {
		return err
	}
	i := slices.IndexFunc(list, func(a api.App) bool { return a.ID == id })
	if i < 0 {
		return errors.New("no such app")
	}
	a := list[i]
	switch {
	case action != "install" && !a.Installed:
		return fmt.Errorf("%s is not installed", a.Name)
	case action == "install" && a.Installed:
		return fmt.Errorf("%s is installed already", a.Name)
	case action == "install" && a.Blocked != "":
		return fmt.Errorf("%s does not fit this node (%s)", a.Name, a.Blocked)
	}
	if action == "install" {
		if err := checkSecrets(a.Asks, r.Secrets); err != nil {
			return err
		}
	}
	if action == "reach" && !slices.Contains(reaches, r.Reach) {
		return errors.New("reach must be lan or tailnet")
	}
	if action == "name" {
		if !a.Named {
			return fmt.Errorf("%s has no name of its own", a.Name)
		}
		if r.Host, err = checkName(r.Host); err != nil {
			return err
		}
	}
	if action == "allow" {
		if !slices.Contains(a.Needs, "internet") {
			return fmt.Errorf("%s has no way out at all", a.Name)
		}
		list, err := checkAllow(r.Allow)
		if err != nil {
			return err
		}
		if c == nil {
			return setAllow(id, list)
		}
		r.Allow = strings.Join(list, " ")
	}
	if action == "devices" {
		if r.Devices, err = checkDevices(r.Devices, a.Needs); err != nil {
			return err
		}
		if c == nil {
			if err := setDevices(id, r.Devices); err != nil {
				return err
			}
			return n.startApp(id, "update", a.Running)
		}
	}
	if action == "gate" {
		if !slices.Contains(gates, r.Gate) {
			return errors.New("gate must be off, session or ask")
		}
		if !a.CanGate {
			return fmt.Errorf("%s cannot have a gate in front", a.Name)
		}
		if r.Gate == gateOff {
			r.Gate = ""
		}
		if c == nil {
			was := gateWord(appConfigRoot, id)
			if err := setGate(id, r.Gate); err != nil || gateWord(appConfigRoot, id) == was {
				return err
			}
			return n.startApp(id, "update", a.Running)
		}
	}
	if action == "cert" {
		if !a.Added || !a.Named {
			return errors.New("this app takes its certificate from sudo install-cert, or has none")
		}
		if err := checkCert(r.Cert, r.Key, a.HostName, time.Now()); err != nil {
			return err
		}
		return n.setCert(ctx, c, id, Cert{r.Cert, r.Key})
	}
	if action == "update" {
		if a.Update == "" {
			return fmt.Errorf("there is no newer version of %s", a.Name)
		}
		if a.Added {
			return n.addShipped(ctx, id, a.Store)
		}
		if c == nil {
			return n.startApp(id, action, a.Running)
		}
	}
	if action == "install" && a.Shipped {
		if err := n.addShipped(ctx, id, a.Store); err != nil {
			return err
		}
	}
	if action == "migrate" {
		if err := n.canMigrate(c, a); err != nil {
			return err
		}
		return n.startApp(id, action, true)
	}
	if c != nil {
		return n.placeAction(ctx, c, a, action, r)
	}
	if action == "reach" {
		return n.setReach(id, r.Reach)
	}
	if action == "name" {
		if err := setName(id, r.Host); err != nil || !a.Running {
			return err
		}
		return n.startApp(id, "rename", true)
	}
	if err := saveAppSecrets(r.Secrets); err != nil {
		return err
	}
	return n.startApp(id, action, true)
}

func (n *Node) appBusy(id string) bool {
	n.appMu.Lock()
	defer n.appMu.Unlock()
	j := n.appJobs[id]
	return j != nil && j.Error == ""
}

func saveAppSecrets(secrets map[string]string) error {
	if err := os.MkdirAll(secretsDir, 0o700); err != nil {
		return err
	}
	for name, v := range secrets {
		if v = strings.TrimSpace(v); v != "" {
			if err := writeSecret(name, v); err != nil {
				return err
			}
		}
	}
	return nil
}

// startApp runs an action in the background, one at a time for each app. With
// run false an install does not start the app: another machine has that part.
func (n *Node) startApp(id, action string, run bool) error {
	n.appMu.Lock()
	defer n.appMu.Unlock()
	if j := n.appJobs[id]; j != nil && j.Error == "" {
		return errors.New("the app is busy, try again in a moment")
	}
	if n.appJobs == nil {
		n.appJobs = map[string]*api.AppJob{}
	}
	n.appJobs[id] = &api.AppJob{Action: action, Phase: appPhases[action], Progress: -1}
	go func() {
		limit := appTimeout
		if action == "move" {
			limit = moveTimeout
		}
		ctx, cancel := context.WithTimeout(context.Background(), limit)
		defer cancel()
		before := appSum(id)
		err := n.runApp(ctx, id, action, run)
		n.appMu.Lock()
		defer n.appMu.Unlock()
		if err != nil {
			log.Printf("app %s: %s: %v", id, action, err)
			note(api.Notice{Kind: "app-failed", App: id, Action: action, Text: err.Error()})
			n.appJobs[id].Error = err.Error()
		} else {
			log.Printf("app %s: %s done", id, action)
			// An "update" is also how a changed setting gets into place: no news.
			if run && (action == "install" || action == "move" || action == "update" && appSum(id) != before) {
				note(api.Notice{Kind: "app-done", App: id, Action: action})
			}
			delete(n.appJobs, id)
		}
		n.wakeApps()
	}()
	return nil
}

// claimApp keeps every other action away from an app, also the start that the
// watch over the cluster would give it while it is stopped.
func (n *Node) claimApp(id, action string) (free func(), err error) {
	n.appMu.Lock()
	defer n.appMu.Unlock()
	if j := n.appJobs[id]; j != nil && j.Error == "" {
		return nil, errors.New("the app is busy, try again in a moment")
	}
	if n.appJobs == nil {
		n.appJobs = map[string]*api.AppJob{}
	}
	n.appJobs[id] = &api.AppJob{Action: action, Phase: "prepare", Progress: -1}
	return func() {
		n.appMu.Lock()
		defer n.appMu.Unlock()
		delete(n.appJobs, id)
	}, nil
}

func checkSecrets(asks []api.AppSecret, secrets map[string]string) error {
	for name, v := range secrets {
		if !slices.ContainsFunc(asks, func(a api.AppSecret) bool { return a.Name == name }) {
			return fmt.Errorf("the app does not ask for %q", name)
		}
		if len(v) > 4096 || strings.ContainsFunc(v, func(r rune) bool { return r < ' ' || r == 0x7f }) {
			return fmt.Errorf("%s should be a single line", name)
		}
	}
	for _, a := range asks {
		if !a.Optional && !a.Set && strings.TrimSpace(secrets[a.Name]) == "" {
			return fmt.Errorf("the app needs %s", a.Name)
		}
	}
	return nil
}

func (n *Node) appPhase(id, phase string, progress float64) {
	n.appMu.Lock()
	defer n.appMu.Unlock()
	if j := n.appJobs[id]; j != nil {
		j.Phase, j.Progress = phase, progress
	}
}

func (n *Node) runApp(ctx context.Context, id, action string, run bool) error {
	switch action {
	case "start":
		// Not while a copy of its data is being put in place (appdata.go).
		defer n.holdData(id)()
		if err := errors.Join(n.finishStandby(ctx, id), n.applyName(ctx, id), readyAppDB(ctx, id)); err != nil {
			return err
		}
		return second(appCompose(ctx, id, "up", "-d"))
	case "stop":
		return second(appCompose(ctx, id, "down"))
	case "restart":
		defer n.holdData(id)()
		return second(appCompose(ctx, id, "restart"))
	case "update":
		return n.installApp(ctx, id, run)
	case "migrate":
		defer n.holdData(id)()
		return n.migrateApp(ctx, id)
	case "rename":
		defer n.holdData(id)()
		if err := n.applyName(ctx, id); err != nil {
			return err
		}
		if isPackage(id) {
			return second(appCompose(ctx, id, "up", "-d"))
		}
		return second(appCompose(ctx, id, "up", "-d", "--force-recreate"))
	case "move":
		return n.moveHere(ctx, id)
	case "remove":
		// The data stays under /data/apps: a wallet index or a shop's
		// invoices do not go with a tap. Without the .env the app counts
		// as not installed, and its ports close.
		if _, err := appCompose(ctx, id, "down"); err != nil {
			return err
		}
		if n.Cluster() == nil {
			n.setReach(id, "")
			setGate(id, "")
		}
		return os.Remove(filepath.Join(appConfigRoot, id, ".env"))
	}
	err := n.installApp(ctx, id, run)
	if err != nil {
		// Half installed is not installed: the next try starts over.
		stop, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		if _, serr := os.Stat(filepath.Join(appConfigRoot, id, ".env")); serr == nil {
			appCompose(stop, id, "down")
			os.Remove(filepath.Join(appConfigRoot, id, ".env"))
		}
	}
	return err
}

// setupApp runs the setup.sh of an app of the image. A unit of its own: it may
// add a user or load a module, which raitarod's own sandbox does not allow.
func setupApp(ctx context.Context, id string, standby bool) error {
	address, _ := setupAddress.Load().(string)
	out, err := exec.CommandContext(ctx, "systemd-run", "--quiet", "--wait", "--collect", "--pipe",
		"--setenv=RAITARO_STANDBY="+map[bool]string{true: "1"}[standby],
		"--setenv=RAITARO_ADDRESS="+address,
		"--setenv=RAITARO_PLACE="+readSeen()[id].Placement.Mode,
		"--unit=raitaro-app-setup-"+id, "/bin/sh", filepath.Join(appsDir, id, "setup.sh")).CombinedOutput()
	if err != nil {
		return errors.New(cmpOr(lastLines(string(out), 3), "the setup of the app failed"))
	}
	return nil
}

// pullBases fetches what the image of an app is built from on the node. docker
// build would do it as well, but without telling how far it is, and without end.
func (n *Node) pullBases(ctx context.Context, id string) error {
	err := PullBases(ctx, id, func(f float64) { n.appPhase(id, "download", f) })
	n.appPhase(id, "prepare", -1)
	return err
}

func PullBases(ctx context.Context, id string, report func(float64)) error {
	env := readEnv(versionsFile)
	docker := dockerClient(dockerSocket)
	for _, name := range []string{"_GO_IMAGE", "_RUN_IMAGE"} {
		if ref := env[strings.ToUpper(id)+name]; ref != "" {
			if err := pullImage(ctx, docker, ref, report); err != nil {
				return err
			}
		}
	}
	return nil
}

const versionsFile = "/usr/lib/raitaro/versions.env"

// installMark is there while an app is being installed or updated. If raitarod ends
// meanwhile it stays, and in a cluster the installation is done again: a standby
// without the images could not take over.
func installMark(id string) string { return filepath.Join(appConfigRoot, id, ".installing") }

func (n *Node) installApp(ctx context.Context, id string, run bool) error {
	_, err := os.Stat(filepath.Join(appConfigRoot, id, ".env"))
	update := err == nil
	begun := installMark(id)
	if err := errors.Join(os.MkdirAll(filepath.Dir(begun), 0o700), os.WriteFile(begun, nil, 0o600)); err != nil {
		return err
	}
	if isPackage(id) {
		err = n.setupPackage(id)
	} else {
		if err = n.pullBases(ctx, id); err == nil {
			err = setupApp(ctx, id, !run)
		}
	}
	if err == nil {
		err = markInstalled(id, run, update)
	}
	if err != nil {
		return err
	}
	images, err := appCompose(ctx, id, "config", "--images")
	if err != nil {
		return err
	}
	list := strings.Fields(images)
	slices.Sort(list)
	list = slices.Compact(list)
	n.appPhase(id, "download", 0)
	docker := dockerClient(dockerSocket)
	for i, image := range list {
		err := pullImage(ctx, docker, image, func(f float64) {
			n.appPhase(id, "download", (float64(i)+f)/float64(len(list)))
		})
		if err != nil {
			return err
		}
	}
	if !isPackage(id) {
		if err := MarkImageApp(id); err != nil {
			return err
		}
	}
	if err := os.Remove(begun); err != nil || !run {
		return err
	}
	n.appPhase(id, "start", -1)
	defer n.holdData(id)()
	if err := readyAppDB(ctx, id); err != nil {
		return err
	}
	n.releaseFront(id)
	return second(appCompose(ctx, id, "up", "-d", "--remove-orphans"))
}

// appCompose runs docker compose for an app and returns its output; an error
// carries the last lines of what compose said.
func appCompose(ctx context.Context, id string, args ...string) (string, error) {
	if len(args) > 0 && args[0] == "up" && isPackage(id) {
		if p, err := loadPackage(id); err == nil && p.Has("media") {
			if err := mediaNet(ctx); err != nil {
				return "", err
			}
		}
	}
	conf := filepath.Join(appConfigRoot, id)
	base := []string{"compose", "--progress", "quiet", "--env-file", filepath.Join(conf, ".env")}
	cmd := exec.CommandContext(ctx, "docker")
	cmd.Dir = filepath.Join(appsDir, id)
	if isPackage(id) {
		cmd.Dir = conf
		base = append(base, "-f", filepath.Join(conf, "compose.json"))
	}
	cmd.Args = append(append(cmd.Args, base...), args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		return "", errors.New(cmpOr(lastLines(stderr.String(), 3), "docker compose: "+err.Error()))
	}
	return stdout.String(), nil
}

// mediaNet makes the network the media apps share, if it is not there. It has no
// way out: "internal", and the firewall knows its interface as one of an app.
func mediaNet(ctx context.Context) error {
	if exec.CommandContext(ctx, "docker", "network", "inspect", pack.MediaNet).Run() == nil {
		return nil
	}
	out, err := exec.CommandContext(ctx, "docker", "network", "create", "--internal", "--subnet", pack.MediaSubnet,
		"-o", "com.docker.network.bridge.name="+pack.MediaBridge, pack.MediaNet).CombinedOutput()
	if err != nil && !strings.Contains(string(out), "already exists") {
		return fmt.Errorf("the network of the media apps: %s", lastLines(string(out), 2))
	}
	return nil
}

// AppPassword is what the node made up for an app to sign in with, in a cluster
// on the machine the app runs on.
func (n *Node) AppPassword(ctx context.Context, id string) (string, error) {
	if !appIDRe.MatchString(id) {
		return "", errors.New("no such app")
	}
	if c := n.Cluster(); c != nil && c.Secrets != nil {
		if m := n.runsElsewhere(ctx, c, id); m != nil {
			var pw string
			err := callPeer(ctx, c, *m, "GET", "/apps/"+id+"/password", nil, &pw)
			return pw, err
		}
	}
	return localPassword(id)
}

func localPassword(id string) (string, error) {
	if !slices.Contains(allInstalled(), id) {
		return "", errors.New("no such app, or it is not installed")
	}
	if name := manifestValue(imageManifest(id), "password"); name != "" && !isPackage(id) {
		return secret(name)
	}
	if p, err := loadPackage(id); err != nil || p.Manifest.Login == "" {
		return "", errors.New("this app has no password of the node")
	}
	return secret("app-" + id)
}

// AppLogs are the last lines the app's containers wrote, in a cluster on the
// machine where it runs.
func (n *Node) AppLogs(ctx context.Context, id string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	if c := n.Cluster(); c != nil && c.Secrets != nil && appIDRe.MatchString(id) {
		if m := n.runsElsewhere(ctx, c, id); m != nil {
			var text string
			err := callPeer(ctx, c, *m, "GET", "/apps/"+id+"/logs", nil, &text)
			return text, err
		}
	}
	return localLogs(ctx, id)
}

func localLogs(ctx context.Context, id string) (string, error) {
	if !slices.Contains(allInstalled(), id) {
		return "", errors.New("no such app, or it is not installed")
	}
	return appCompose(ctx, id, "logs", "--no-color", "--tail=200")
}

func second(_ string, err error) error { return err }

func lastLines(s string, n int) string {
	lines := strings.Split(strings.TrimSpace(s), "\n")
	return strings.TrimSpace(strings.Join(lines[max(0, len(lines)-n):], "\n"))
}

func dockerClient(socket string) *http.Client {
	return &http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", socket)
	}}}
}

// splitImage parts a reference as Docker's API wants it: the digest wins over
// the tag, and without either it is "latest" -- an empty tag would pull all.
func splitImage(ref string) (name, tag string) {
	name, digest, pinned := strings.Cut(ref, "@")
	if i := strings.LastIndex(name, ":"); i > strings.LastIndex(name, "/") {
		name, tag = name[:i], name[i+1:]
	}
	if pinned {
		return name, digest
	}
	return name, cmpOr(tag, "latest")
}

// pullImage downloads an image unless it is here already (apps built on the
// node are), and reports how far it is, 0 to 1.
func pullImage(ctx context.Context, docker *http.Client, ref string, report func(float64)) error {
	for try := 1; ; try++ {
		err := pullOnce(ctx, docker, ref, report)
		if err == nil || try == 4 || ctx.Err() != nil || !passing(err) {
			return err
		}
		log.Printf("%v; once more", err)
		select {
		case <-ctx.Done():
			return err
		case <-time.After(pullWait):
		}
	}
}

// Docker waits for ever on a connection that died without a word, so a download
// without any news is given up. Unpacking a large layer can be quiet for a while.
var pullQuiet, pullWait = 5 * time.Minute, 10 * time.Second

var errPullQuiet = errors.New("nothing comes any more")

// passing: the line or the registry had a bad moment.
func passing(err error) bool {
	s := err.Error()
	return errors.Is(err, errPullQuiet) || slices.ContainsFunc([]string{"imeout", "connection reset", "unexpected EOF", "TLS handshake", "temporary failure", "502 Bad", "503 Service"},
		func(w string) bool { return strings.Contains(s, w) })
}

// newsReader calls news whenever something is read.
type newsReader struct {
	io.Reader
	news func()
}

func (r newsReader) Read(b []byte) (int, error) {
	n, err := r.Reader.Read(b)
	r.news()
	return n, err
}

func pullOnce(ctx context.Context, docker *http.Client, ref string, report func(float64)) (err error) {
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	quiet := time.AfterFunc(pullQuiet, func() { cancel(errPullQuiet) })
	defer quiet.Stop()
	defer func() {
		if err != nil && errors.Is(context.Cause(ctx), errPullQuiet) {
			err = fmt.Errorf("download of %s: %w", ref, errPullQuiet)
		}
	}()
	req, err := http.NewRequestWithContext(ctx, "GET", "http://docker/images/"+ref+"/json", nil)
	if err != nil {
		return err
	}
	res, err := docker.Do(req)
	if err != nil {
		return errors.New("Docker is not answering")
	}
	res.Body.Close()
	if res.StatusCode == http.StatusOK {
		report(1)
		return nil
	}
	name, tag := splitImage(ref)
	req, err = http.NewRequestWithContext(ctx, "POST",
		"http://docker/images/create?"+url.Values{"fromImage": {name}, "tag": {tag}}.Encode(), nil)
	if err != nil {
		return err
	}
	if res, err = docker.Do(req); err != nil {
		return errors.New("Docker is not answering")
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		var e struct{ Message string }
		json.NewDecoder(io.LimitReader(res.Body, 64<<10)).Decode(&e)
		return fmt.Errorf("download of %s: %s", name, cmpOr(e.Message, res.Status))
	}
	if err := pullProgress(newsReader{res.Body, func() { quiet.Reset(pullQuiet) }}, report); err != nil {
		return fmt.Errorf("download of %s: %w", name, err)
	}
	report(1)
	return nil
}

// pullProgress follows Docker's messages about the layers of one image. Sizes
// become known one by one; a layer without one yet counts as an average layer.
// What is reported never goes back.
func pullProgress(r io.Reader, report func(float64)) error {
	type layer struct{ done, size float64 } // done is 0..1
	layers := map[string]*layer{}
	best := 0.0
	in := bufio.NewScanner(r)
	in.Buffer(nil, 1<<20)
	for in.Scan() {
		var m struct {
			Status, ID, Error string
			ProgressDetail    struct{ Current, Total float64 }
		}
		if json.Unmarshal(in.Bytes(), &m) != nil {
			continue
		}
		if m.Error != "" {
			return errors.New(m.Error)
		}
		done := 0.0
		switch m.Status {
		case "Pulling fs layer", "Waiting":
		case "Downloading":
			if m.ProgressDetail.Total > 0 {
				done = 0.9 * m.ProgressDetail.Current / m.ProgressDetail.Total
			}
		case "Verifying Checksum", "Download complete", "Extracting":
			done = 0.9 // unpacking is the rest
		case "Pull complete", "Already exists":
			done = 1
		default:
			continue // about the image, not a layer
		}
		l := layers[m.ID]
		if l == nil {
			l = &layer{}
			layers[m.ID] = l
		}
		l.done = max(l.done, min(done, 1))
		if m.Status == "Downloading" {
			l.size = max(l.size, m.ProgressDetail.Total)
		}
		known, sum := 0.0, 0.0
		for _, l := range layers {
			if l.size > 0 {
				known++
				sum += l.size
			}
		}
		avg := 1.0
		if known > 0 {
			avg = sum / known
		}
		have, all := 0.0, 0.0
		for _, l := range layers {
			size := cmpFloat(l.size, avg)
			have += l.done * size
			all += size
		}
		if f := have / all; f > best {
			best = f
			report(best)
		}
	}
	return in.Err()
}

func cmpFloat(a, b float64) float64 {
	if a > 0 {
		return a
	}
	return b
}
