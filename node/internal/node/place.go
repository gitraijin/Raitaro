package node

// Where an app lives in a cluster. One record per app in etcd says it, and
// every machine that holds the wallet brings itself in line with the records:
//
//   - follow: installed on all of them, running on the active one. The app
//     moves with Lightning; the others keep a copy of its data (appdata.go).
//   - on: installed and running on the chosen machines, whoever is active.
//
// A witness may write to etcd but does not hold the cluster's secrets, so each
// record carries a MAC with the peer password. Each machine also keeps the
// newest record it has seen: an older one in etcd is put right, and without a
// majority the machine still knows what belongs on it.

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"maps"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"raitaro/internal/api"
	"raitaro/internal/pack"
)

const (
	placeKey  = "/raitaro/apps/"
	placesDir = dataDir + "/raitaro/placements"

	modeFollow = "follow"
	modeOn     = "on"
	modeGone   = "" // removed; the record stays so that an old one cannot come back
)

type placement struct {
	ID       string `json:"id"`
	Mode     string `json:"mode"`
	On       []int  `json:"on,omitempty"` // member numbers, with modeOn
	Stopped  bool   `json:"stopped,omitempty"`
	Restarts int64  `json:"restarts,omitempty"`
	Pkg      string `json:"pkg,omitempty"`     // an added app: the version, by its sum
	Image    string `json:"image,omitempty"`   // an app of the image: what somebody took as an update, see imageapps.go
	From     int    `json:"from,omitempty"`    // the member that still has the data; fetched before the app starts
	Fresh    bool   `json:"fresh,omitempty"`   // start without what a member that is gone still has
	Reach    string `json:"reach,omitempty"`   // lan or tailnet, see reachAccess
	Host     string `json:"host,omitempty"`    // its name, see appname.go
	Allow    string `json:"allow,omitempty"`   // addresses in the LAN, see internet.go
	Devices  string `json:"devices,omitempty"` // graphics card, USB sticks, see devices.go
	Gate     string `json:"gate,omitempty"`    // who is let in by raitarod first, see appgate.go
	Rev      int64  `json:"rev"`               // grows with every change
	MAC      string `json:"mac,omitempty"`
}

func (p placement) mac(key string) string {
	p.MAC = ""
	data, _ := json.Marshal(p)
	h := hmac.New(sha256.New, []byte(key))
	h.Write([]byte("raitaro app placement\n"))
	h.Write(data)
	return hex.EncodeToString(h.Sum(nil))
}

func (p placement) valid(key string) bool {
	return key != "" && hmac.Equal([]byte(p.MAC), []byte(p.mac(key))) && appIDRe.MatchString(p.ID) &&
		slices.Contains([]string{modeFollow, modeOn, modeGone}, p.Mode)
}

// here: does the app belong on this member, and does it run there?
func (p placement) here(m Member, active bool) (install, run bool) {
	if !m.data() {
		return false, false
	}
	switch p.Mode {
	case modeFollow:
		return true, active && !p.Stopped
	case modeOn:
		on := slices.Contains(p.On, m.ID)
		return on, on && !p.Stopped
	}
	return false, false
}

// seen is what this machine keeps: the newest record, and the last restart
// it carried out.
type seen struct {
	Placement placement `json:"placement"`
	Restarted int64     `json:"restarted,omitempty"`
}

func seenPath(id string) string { return filepath.Join(placesDir, id+".json") }

func readSeen() map[string]seen {
	out := map[string]seen{}
	names, _ := filepath.Glob(placesDir + "/*.json")
	for _, name := range names {
		var s seen
		if data, err := os.ReadFile(name); err == nil && json.Unmarshal(data, &s) == nil && seenPath(s.Placement.ID) == name {
			out[s.Placement.ID] = s
		}
	}
	return out
}

func (s seen) save() error {
	if err := os.MkdirAll(placesDir, 0o700); err != nil {
		return err
	}
	data, _ := json.Marshal(s)
	_, err := WriteFile(seenPath(s.Placement.ID), data, 0o600, 0, 0)
	return err
}

// readPlacements merges etcd with what this machine has seen; the newer record
// counts. err means etcd could not be asked, the map is then what was seen.
func readPlacements(ctx context.Context, c *Cluster) (map[string]placement, error) {
	out := map[string]placement{}
	for id, s := range readSeen() {
		if s.Placement.valid(c.Secrets.Peer) {
			out[id] = s.Placement
		}
	}
	kvs, err := etcdGet(ctx, c, placeKey, true)
	if err != nil {
		return out, err
	}
	stored := map[string]int64{}
	for _, kv := range kvs {
		var p placement
		if json.Unmarshal(kv.Value, &p) != nil || string(kv.Key) != placeKey+p.ID || !p.valid(c.Secrets.Peer) {
			continue
		}
		stored[p.ID] = p.Rev
		if p.Rev > out[p.ID].Rev {
			out[p.ID] = p
		}
	}
	for id, p := range out {
		if stored[id] < p.Rev {
			if err := etcdPut(ctx, c, placeKey+id, p); err != nil {
				return out, err
			}
		}
	}
	return out, nil
}

// publish makes a changed record the newest one.
func (n *Node) publish(ctx context.Context, c *Cluster, p placement) error {
	p.Rev = max(time.Now().UnixMilli(), p.Rev+1)
	slices.Sort(p.On)
	p.On = slices.Compact(p.On)
	p.MAC = p.mac(c.Secrets.Peer)
	if err := etcdPut(ctx, c, placeKey+p.ID, p); err != nil {
		return fmt.Errorf("the cluster cannot decide right now: %w", err)
	}
	s := readSeen()[p.ID]
	s.Placement = p
	if err := s.save(); err != nil {
		return err
	}
	n.wakeApps()
	return nil
}

func (n *Node) wakeApps() {
	select {
	case n.appKick <- struct{}{}:
	default:
	}
}

// leads: this machine is the active one and not about to hand over.
func (n *Node) leads() bool { return n.Active() && !n.switching.Load() }

type appTry struct {
	rev int64
	at  time.Time
}

func (n *Node) runPlacements(ctx context.Context) {
	// Copying goes on by itself: the machine it comes from may die meanwhile, and
	// then the apps have to start here at once.
	go n.runPulls(ctx)
	last := ""
	for {
		select {
		case <-ctx.Done():
			return
		case <-n.appKick:
		case <-time.After(3 * time.Second):
		}
		c, s := n.Cluster(), n.Setup()
		if c == nil || s == nil || c.Secrets == nil || !c.self().data() || n.removed.Load() || !dataReady() {
			continue
		}
		err := n.reconcilePlacements(ctx, c)
		if err != nil && err.Error() != last {
			log.Printf("apps: %v", err)
		}
		last = ""
		if err != nil {
			last = err.Error()
		}
	}
}

func (n *Node) reconcilePlacements(ctx context.Context, c *Cluster) error {
	ask, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	places, askErr := readPlacements(ask, c)
	list, err := n.localApps(ctx)
	if err != nil {
		return err
	}
	apps := map[string]api.App{}
	for _, a := range list {
		apps[a.ID] = a
	}
	was := readSeen()
	var errs []error
	for _, id := range sortedKeys(places) {
		s := was[id]
		if s.Placement.Rev != places[id].Rev {
			s.Placement = places[id]
			if err := s.save(); err != nil {
				errs = append(errs, err)
				continue
			}
		}
		if err := errors.Join(n.setReach(id, places[id].Reach), setName(id, places[id].Host), setAllow(id, strings.Fields(places[id].Allow)), setDevices(id, places[id].Devices), setGate(id, places[id].Gate)); err != nil {
			errs = append(errs, err)
		}
		if err := n.reconcilePlacement(ctx, c, s, apps[id]); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", id, err))
		}
	}
	// Installed before there was a cluster: from now on it has a record.
	for _, id := range allInstalled() {
		if _, ok := places[id]; ok || askErr != nil || apps[id].Job != nil {
			continue
		}
		p := placement{ID: id, Mode: modeOn, On: []int{c.Self}, Stopped: !apps[id].Running, Pkg: installedSum(id), Reach: readReach(appConfigRoot, id), Allow: strings.Join(readAllow(appConfigRoot, id), " "), Devices: readDevices(appConfigRoot, id), Gate: readGate(appConfigRoot, id)}
		if clusterKind(id) == modeFollow {
			p.Mode, p.On = modeFollow, nil
		}
		errs = append(errs, n.publish(ctx, c, p))
	}
	return errors.Join(append(errs, askErr)...)
}

// reconcilePlacement starts the one step that brings this machine closer to
// the record; the next round sees what is left.
func (n *Node) reconcilePlacement(ctx context.Context, c *Cluster, s seen, a api.App) error {
	p := s.Placement
	install, run := p.here(*c.self(), n.leads())
	if a.Job != nil && a.Job.Error == "" {
		return nil
	}
	if install && p.Pkg != "" && storedSum(p.ID) != p.Pkg {
		if err := fetchPackage(ctx, c, p); err != nil {
			return err
		}
		return nil // the list of apps is old now
	}
	action := ""
	switch {
	case !install && a.Installed:
		action = "remove"
	case !install:
		return nil
	case !a.Installed:
		if a.ID == "" || a.Blocked != "" {
			return nil // not on this machine, or not yet
		}
		action = "install"
	case run && p.Fresh:
		p.Fresh = false
		return errors.Join(forgetCopying(p.ID), n.publish(ctx, c, p))
	case run && !a.Running && p.From == 0 && p.Mode == modeFollow && c.other(incompleteFrom(p.ID)):
		// The machine it ran on failed before all of its data was here.
		p.From = incompleteFrom(p.ID)
		log.Printf("app %s: waiting for the rest of its data", p.ID)
		return n.publish(ctx, c, p)
	case p.Pkg != "" && installedSum(p.ID) != p.Pkg || exists(installMark(p.ID)) || setupStale(p.ID),
		p.Image != "" && !isPackage(p.ID) && appSum(p.ID) != p.Image && ownImageSum(p.ID) == p.Image:
		action = "update"
	case run && p.From == c.Self:
		p.From = 0 // it is back where its data is
		return n.publish(ctx, c, p)
	case run && p.From != 0:
		action = "move"
	case run && (!a.Running || a.Half):
		action = "start"
	case !run && a.Running:
		action = "stop"
	case run && renamed(p.ID):
		action = "rename"
	case run && s.Restarted < p.Restarts:
		action = "restart"
	}
	if s.Restarted < p.Restarts {
		// A fresh start is a restart, too.
		s.Restarted = p.Restarts
		if err := s.save(); err != nil {
			return err
		}
	}
	if action == "" {
		return nil
	}
	// Stopping is always tried again. What failed otherwise waits for a new
	// record (somebody pressed the button) or a few minutes.
	n.appMu.Lock()
	if n.appTries == nil {
		n.appTries = map[string]appTry{}
	}
	t := n.appTries[p.ID]
	pause := 5 * time.Minute
	if action == "move" {
		pause = 30 * time.Second // the other machine may just be starting
	}
	failed := a.Job != nil && t.rev == p.Rev && time.Since(t.at) < pause
	if failed && action != "stop" {
		n.appMu.Unlock()
		return nil
	}
	n.appTries[p.ID] = appTry{p.Rev, time.Now()}
	n.appMu.Unlock()
	log.Printf("app %s: %s, as the cluster has it", p.ID, action)
	return n.startApp(p.ID, action, run && p.From == 0)
}

func storedSum(id string) string {
	p, err := loadPackage(id)
	if err != nil {
		return ""
	}
	return p.Sum()
}

// fetchPackage gets an added app from another member; the record says which.
func fetchPackage(ctx context.Context, c *Cluster, p placement) error {
	err := errors.New("no other machine has the package")
	for _, m := range c.Members {
		if !m.data() || m.ID == c.Self {
			continue
		}
		var in api.Package
		if e := callPeer(ctx, c, m, "GET", "/packages/"+p.ID, nil, &in); e != nil {
			err = e
			continue
		}
		q, e := pack.Read(in.Data)
		if e == nil && (q.Sum() != p.Pkg || q.Manifest.ID != p.ID) {
			e = fmt.Errorf("%s has another version", m.Name)
		}
		if e == nil {
			_, e = storePackage(in.Data)
		}
		if e == nil {
			return nil
		}
		err = e
	}
	return err
}

// sharePackage hands a new package to the other machines. One that is off
// gets it later, when its record names the version.
func (n *Node) sharePackage(ctx context.Context, c *Cluster, p *pack.Package) error {
	for _, m := range c.Members {
		if m.data() && m.ID != c.Self {
			if err := callPeer(ctx, c, m, "POST", "/packages", api.Package{Data: p.Tar()}, nil); err != nil {
				log.Printf("app %s: %s did not take the package: %v", p.Manifest.ID, m.Name, err)
			}
		}
	}
	places, err := readPlacements(ctx, c)
	if err != nil {
		return err
	}
	if r, ok := places[p.Manifest.ID]; ok && r.Mode != modeGone {
		r.Pkg = p.Sum()
		return n.publish(ctx, c, r)
	}
	return nil
}

// manifestIn is the app.yml of the first folder that has the app: one of the
// image that nobody installed yet is only in the last.
func manifestIn(id string, dirs ...string) []byte {
	for _, dir := range dirs {
		if data, err := os.ReadFile(filepath.Join(dir, id, "app.yml")); err == nil {
			return data
		}
	}
	return nil
}

// clusterKind reads how an app can live in a cluster: each (any number of
// machines, every one with its own data), one, or follow.
func clusterKind(id string) string {
	data := manifestIn(id, appsDir, packagesDir, shippedDir)
	if data == nil {
		data = storeFile(id, "app.yml")
	}
	if ownDatabase(id) {
		return "one" // see appdb.go
	}
	return cmpOr(manifestValue(data, "cluster"), "one")
}

// kindNow is clusterKind of an app in a cluster. Whether it has a database of
// its own only its machine knows, but the record tells: an app with Lightning
// that could follow would not be placed on a machine otherwise.
func kindNow(id string, needs []string, p placement) string {
	kind := clusterKind(id)
	switch {
	case p.Mode == modeFollow:
		return modeFollow
	case p.Mode == modeOn && kind == modeFollow && needsLightning(needs):
		return "one"
	}
	return kind
}

func needsLnd(needs []string) bool {
	return slices.ContainsFunc(needs, func(n string) bool { return n == "lnd" || strings.HasPrefix(n, "lnd:") })
}

// needsLightning: lnd, Core Lightning ("cln"), or whichever is there ("lightning").
func needsLightning(needs []string) bool {
	return needsLnd(needs) || slices.Contains(needs, "lightning") || slices.Contains(needs, "cln")
}

// choosePlace checks what the user picked against what the app can do.
func choosePlace(kind string, needs []string, r api.AppRequest, members []Member, self int) (mode string, on []int, err error) {
	mode = r.Mode
	if mode == "" {
		if mode = modeOn; kind == modeFollow {
			mode = modeFollow
		}
	}
	lnd := needsLightning(needs)
	switch mode {
	case modeFollow:
		if kind != modeFollow {
			return "", nil, errors.New("this app cannot move with the active machine; choose where it runs")
		}
		return modeFollow, nil, nil
	case modeOn:
		if kind == modeFollow && lnd {
			return "", nil, errors.New("this app needs Lightning, so it runs on the active machine")
		}
	default:
		return "", nil, errors.New("mode must be follow or on")
	}
	picked := r.On
	if len(picked) == 0 {
		for _, m := range members {
			if m.ID == self {
				picked = []string{m.node()}
			}
		}
	}
	for _, want := range picked {
		i := slices.IndexFunc(members, func(m Member) bool { return m.node() == want || strings.EqualFold(m.Name, want) })
		if i < 0 {
			return "", nil, fmt.Errorf("no machine named %s", want)
		}
		if b := appBlocked(needs, &api.Setup{Chain: members[i].Role}, true); b != "" {
			return "", nil, fmt.Errorf("the app does not fit %s (%s)", members[i].Name, b)
		}
		if !slices.Contains(on, members[i].ID) {
			on = append(on, members[i].ID)
		}
	}
	if len(on) > 1 && kind != "each" {
		return "", nil, errors.New("this app runs on one machine only")
	}
	return modeOn, on, nil
}

// placeAction is AppAction in a cluster: it changes the record, and every
// machine does its part.
func (n *Node) placeAction(ctx context.Context, c *Cluster, a api.App, action string, r api.AppRequest) error {
	if c.Secrets == nil {
		return errors.New("a witness cannot do this; use one of the other machines")
	}
	places, err := readPlacements(ctx, c)
	if err != nil {
		return fmt.Errorf("the cluster cannot decide right now: %w", err)
	}
	p := places[a.ID]
	p.ID = a.ID
	switch action {
	case "install", "place":
		together := filesApps(places, a)
		if action == "install" && len(together) > 0 {
			r.Mode, r.On = c.placeOf(places[together[0]])
		}
		mode, on, err := choosePlace(a.Cluster, a.Needs, r, c.Members, c.Self)
		if err != nil {
			return err
		}
		if action == "install" {
			if err := n.spreadSecrets(ctx, c, r.Secrets, mode, on); err != nil {
				return err
			}
			p.Stopped, p.Restarts, p.Pkg, p.From, p.Reach, p.Host, p.Allow, p.Devices, p.Gate = false, 0, "", 0, "", "", "", "", ""
			p.Fresh, p.Image = false, ""
			if a.Added {
				p.Pkg = storedSum(a.ID)
			}
		}
		if action == "place" {
			var others []placement
			for _, id := range together { // all of them, or none
				q := places[id]
				if _, _, err := choosePlace(kindNow(id, nil, q), nil, r, c.Members, c.Self); err != nil {
					return fmt.Errorf("%s uses the shared files, too, and has to come along: %w", id, err)
				}
				if err := n.takeAlong(ctx, c, &q, kindNow(id, nil, q), mode, on, r.Fresh); err != nil {
					return err
				}
				q.Mode, q.On = mode, on
				others = append(others, q)
			}
			if err := n.takeAlong(ctx, c, &p, a.Cluster, mode, on, r.Fresh); err != nil {
				return err
			}
			for _, q := range others {
				if err := n.publish(ctx, c, q); err != nil {
					return err
				}
			}
		}
		p.Mode, p.On = mode, on
	case "reach":
		p.Reach = r.Reach
	case "name":
		p.Host = r.Host
	case "allow":
		p.Allow = r.Allow
	case "devices":
		p.Devices = r.Devices
	case "gate":
		p.Gate = r.Gate
	case "start":
		p.Stopped = false
	case "stop":
		p.Stopped = true
	case "restart":
		p.Stopped = false
		p.Restarts = max(time.Now().UnixMilli(), p.Restarts+1)
	case "update": // of the image; each machine that has the app does it
		p.Image = ownImageSum(a.ID)
	case "remove":
		p.Mode, p.On, p.Stopped = modeGone, nil, false
	}
	return n.publish(ctx, c, p)
}

// takeAlong notes in the record where the data of an app is that changes its
// place. One that has its own data on each machine takes none along.
func (n *Node) takeAlong(ctx context.Context, c *Cluster, p *placement, kind, mode string, on []int, fresh bool) error {
	p.Fresh = fresh
	if fresh || kind == "each" {
		p.From = 0
		return nil
	}
	if mode == p.Mode && slices.Equal(on, p.On) {
		return nil
	}
	from := p.From // it has not arrived from the last change yet
	if from == 0 && p.Mode == modeOn && len(p.On) > 0 {
		from = p.On[0]
	} else if from == 0 && p.Mode == modeFollow {
		leader, err := leaderName(ctx, c)
		if err != nil {
			return fmt.Errorf("the cluster cannot decide right now: %w", err)
		}
		for _, m := range c.Members {
			if m.node() == leader {
				from = m.ID
			}
		}
	}
	p.From = 0
	if from == 0 || mode == modeOn && slices.Contains(on, from) {
		return nil
	}
	i := slices.IndexFunc(c.Members, func(m Member) bool { return m.ID == from })
	if i < 0 {
		return nil // that machine has left the cluster
	}
	if from != c.Self {
		var apps []api.App
		if err := callPeer(ctx, c, c.Members[i], "GET", "/apps", nil, &apps); err != nil {
			return fmt.Errorf("%s: %s", errDataAway, c.Members[i].Name)
		}
	}
	p.From = from
	return nil
}

// filesApps are the other apps that use the shared files or talk to each other
// (media). That is one folder and one network, so the apps live in one place.
func filesApps(places map[string]placement, a api.App) (out []string) {
	if !usesFilesNeeds(a.Needs) && !slices.Contains(a.Needs, "media") {
		return nil
	}
	for _, id := range sortedKeys(places) {
		if id != a.ID && places[id].Mode != modeGone && (usesFiles(id) || usesMedia(id)) {
			out = append(out, id)
		}
	}
	return out
}

// placeOf is a place as a request names it.
func (c *Cluster) placeOf(p placement) (mode string, on []string) {
	for _, m := range c.Members {
		if p.Mode == modeOn && slices.Contains(p.On, m.ID) {
			on = append(on, m.node())
		}
	}
	return p.Mode, on
}

// other: the number of a member that is not this machine.
func (c *Cluster) other(id int) bool {
	return id != c.Self && slices.ContainsFunc(c.Members, func(m Member) bool { return m.ID == id })
}

// errDataAway is known to the web, which then offers to go without the data.
const errDataAway = "the app's data is on a machine that is not answering"

// spreadSecrets brings what the user typed to the machines the app goes to.
func (n *Node) spreadSecrets(ctx context.Context, c *Cluster, secrets map[string]string, mode string, on []int) error {
	if len(secrets) == 0 {
		return nil
	}
	for _, m := range c.Members {
		if !m.data() || mode == modeOn && !slices.Contains(on, m.ID) {
			continue
		}
		var err error
		if m.ID == c.Self {
			err = saveAppSecrets(secrets)
		} else {
			err = callPeer(ctx, c, m, "POST", "/apps/secrets", secrets, nil)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// placeApps turns the apps of this machine into those of the cluster.
func (n *Node) placeApps(ctx context.Context, c *Cluster, list []api.App) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	places, _ := readPlacements(ctx, c)
	vip, _ := clusterVip(ctx, c)
	leader, _ := leaderName(ctx, c)
	there := make([]map[string]api.App, len(c.Members)) // nil: no answer
	var wg sync.WaitGroup
	for i, m := range c.Members {
		if !m.data() {
			continue
		}
		wg.Go(func() {
			var apps []api.App // not a copy of list: what the answer leaves out would stay
			if m.ID == c.Self {
				apps = slices.Clone(list)
			} else if callPeer(ctx, c, m, "GET", "/apps", nil, &apps) != nil {
				return
			}
			there[i] = map[string]api.App{}
			for _, a := range apps {
				there[i][a.ID] = a
			}
		})
	}
	wg.Wait()
	for i := range list {
		mergePlaces(&list[i], c, places[list[i].ID], there, leader, vip)
	}
}

func mergePlaces(a *api.App, c *Cluster, p placement, there []map[string]api.App, leader, vip string) {
	kind := kindNow(a.ID, a.Needs, p)
	if !a.Installed {
		// This machine knows only what its store offers. What counts is what is installed.
		for i := range c.Members {
			if x := there[i][a.ID]; x.Installed {
				a.Version, a.Update, a.Ports, a.Open = x.Version, x.Update, x.Ports, x.Open
				a.User, a.Password, a.Named, a.HostName, a.TLS = x.User, x.Password, x.Named, x.HostName, x.TLS
				break
			}
		}
	}
	*a = api.App{ID: a.ID, Name: a.Name, Version: a.Version, Description: a.Description, Needs: a.Needs, Ports: a.Ports, Asks: a.Asks,
		Added: a.Added, Shipped: a.Shipped, Store: a.Store, StoreName: a.StoreName, Update: a.Update, User: a.User, Password: a.Password, Allow: append([]string{}, strings.Fields(p.Allow)...), Author: a.Author, Blocked: a.Blocked, Open: a.Open, Cluster: kind, Safe: hasDatabase(a.ID), Named: a.Named, HostName: cmpOr(p.Host, a.HostName), TLS: a.TLS, Devices: p.Devices, Gate: p.Gate, CanGate: a.CanGate, Mode: p.Mode, Installed: p.Mode != modeGone}
	blocked, runs := "", -1
	for i, m := range c.Members {
		if !m.data() {
			continue
		}
		q := api.AppPlace{ID: m.node(), Machine: m.Name, Online: there[i] != nil, Blocked: appBlocked(a.Needs, &api.Setup{Chain: m.Role}, true)}
		q.Chosen, _ = p.here(m, false)
		x := there[i][a.ID]
		a.Migrate = a.Migrate || x.Migrate && q.Chosen
		q.Login, q.Found = x.Login, x.Found
		if x.Running && x.TLS != nil { // what the running one shows counts
			a.TLS = x.TLS
		}
		q.Installed, q.Running, q.Failing, q.Job = x.Installed, x.Running, x.Failing, x.Job
		if p.Mode == modeFollow {
			q.Copy = x.Copy
		}
		if p.From != 0 && q.Job != nil && q.Job.Error == "" {
			// One machine removes it, the other installs it: together a move.
			progress := -1.0
			if q.Job.Action == "move" {
				progress = q.Job.Progress
			}
			q.Job = &api.AppJob{Action: "move", Phase: "move", Progress: progress}
		}
		if q.Running && (runs < 0 || m.ID == c.Self) {
			runs = i
		}
		if q.Blocked == "" && q.Online && x.ID != "" {
			q.Blocked = x.Blocked
		}
		if q.Blocked == "" {
			blocked = "no"
		} else if blocked == "" {
			blocked = q.Blocked
		}
		// Where it was not asked for, a failure is no news.
		if q.Job != nil && (q.Chosen || q.Job.Error == "") && (a.Job == nil || a.Job.Error == "" && q.Job.Error != "" || m.ID == c.Self && q.Job.Error == "" && a.Job.Error == "") {
			a.Job = q.Job
		}
		a.Running = a.Running || q.Running
		a.Failing = a.Failing || q.Failing
		a.Places = append(a.Places, q)
	}
	a.Blocked = blocked
	if blocked == "no" {
		a.Blocked = ""
	}
	if a.Installed && a.Job == nil && !p.Stopped && !a.Running && slices.ContainsFunc(a.Places, func(q api.AppPlace) bool { return q.Chosen && !q.Installed && q.Online }) {
		// Wanted, and nobody has begun: that is a matter of seconds.
		a.Job = &api.AppJob{Action: "install", Phase: "prepare", Progress: -1}
		if p.From != 0 {
			a.Job.Phase = "move"
		}
	}
	if runs < 0 {
		return
	}
	m := c.Members[runs]
	a.Open = cmpOr(there[runs][a.ID].Open, a.Open)
	a.Tailnet, a.Here = there[runs][a.ID].Tailnet, m.ID == c.Self
	switch {
	case p.Mode == modeFollow && vip != "" && m.node() == leader:
		a.Host = vip
	case m.ID != c.Self:
		a.Host, _, _ = net.SplitHostPort(m.Endpoint)
	}
}

// runsElsewhere finds the machine to ask about an app: nil means this one.
func (n *Node) runsElsewhere(ctx context.Context, c *Cluster, id string) *Member {
	list, err := n.Apps(ctx)
	if err != nil {
		return nil
	}
	i := slices.IndexFunc(list, func(a api.App) bool { return a.ID == id })
	if i < 0 {
		return nil
	}
	var other *Member
	for _, installed := range []bool{false, true} { // where it runs, else where it is
		for _, q := range list[i].Places {
			if !q.Running && !(installed && q.Installed) {
				continue
			}
			if q.ID == c.self().node() {
				return nil
			}
			for _, m := range c.Members {
				if m.node() == q.ID && other == nil {
					other = &m
				}
			}
		}
		if other != nil {
			return other
		}
	}
	return nil
}

// followers are the apps that move with the active machine.
func followers(places map[string]placement) []string {
	places = maps.Clone(places)
	maps.DeleteFunc(places, func(_ string, p placement) bool { return p.Mode != modeFollow })
	return sortedKeys(places)
}

// handApps ends the following apps here and lets the next machine fetch their
// last data, before lnd stops. Whatever goes wrong with an app must not hold
// up Lightning; the reconciler does the rest.
func (n *Node) handApps(ctx context.Context, c *Cluster, to Member) {
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	places, _ := readPlacements(ctx, c)
	ids := followers(places)
	installed := allInstalled()
	var wg sync.WaitGroup
	for _, id := range ids {
		if slices.Contains(installed, id) && places[id].From == 0 {
			wg.Go(func() {
				if _, err := appCompose(ctx, id, "down"); err != nil {
					log.Printf("app %s: stopping for the switch: %v", id, err)
				}
			})
		}
	}
	wg.Wait()
	if len(ids) > 0 {
		if err := callPeer(ctx, c, to, "POST", "/apps/pull", nil, nil); err != nil {
			log.Printf("apps: %s could not fetch the last data: %v", to.Name, err)
		}
	}
}
