package node

// An update of all machines, one after the other. The active one writes down what is
// wanted (plan); every machine loads the files, and does its own part when it is its
// turn: a witness first, then the standbys, and the active one last, after it has
// handed over. The next one begins only when the one before is back and healthy.
// If one does not make it, it goes back to its old system and all others stay as they
// are.
//
// Nobody directs this from one place, so it goes on when the active role moves in the
// middle. In a cluster the plan and the state of each machine are in etcd, on a single
// machine in a file.

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"raitaro/internal/api"
	"raitaro/internal/release"
)

const (
	planFile = StateDir + "/update-plan.json"
	planKey  = "/raitaro/update/plan"
	turnKey  = "/raitaro/update/turn"
	atKey    = "/raitaro/update/at/"

	rollLoad    = "load"
	rollReady   = "ready"
	rollInstall = "install"
	rollCheck   = "check"
	rollDone    = "done"
	rollFailed  = "failed"

	rollFresh = time.Minute // a machine that said nothing for longer is not there
)

type rollPlan struct {
	Version string `json:"version"`
	List    []byte `json:"list"`
	Sig     []byte `json:"sig"`
	At      int64  `json:"at"`
	Stop    bool   `json:"stop,omitempty"`
	Done    bool   `json:"done,omitempty"`
	MAC     string `json:"mac,omitempty"` // a witness cannot write a plan; it cannot check it either
}

func (p rollPlan) live() bool { return p.Version != "" && !p.Stop && !p.Done }

func (p rollPlan) mac(key string) string {
	p.MAC = ""
	data, _ := json.Marshal(p)
	h := hmac.New(sha256.New, []byte(key))
	h.Write([]byte("raitaro update plan\n"))
	h.Write(data)
	return hex.EncodeToString(h.Sum(nil))
}

// rollState is what a machine says about itself.
type rollState struct {
	Node     string  `json:"node"`
	Version  string  `json:"version"`
	State    string  `json:"state,omitempty"`
	Progress float64 `json:"progress"`
	Error    string  `json:"error,omitempty"`
	Plan     int64   `json:"plan,omitempty"` // At of the plan the state belongs to
	At       int64   `json:"at"`
}

func readRollPlan(ctx context.Context, c *Cluster) (p rollPlan, err error) {
	if c == nil {
		data, err := os.ReadFile(planFile)
		if errors.Is(err, os.ErrNotExist) {
			return p, nil
		}
		if err == nil {
			err = json.Unmarshal(data, &p)
		}
		return p, err
	}
	kvs, err := etcdGet(ctx, c, planKey, false)
	if err != nil || len(kvs) == 0 {
		return p, err
	}
	if err := json.Unmarshal(kvs[0].Value, &p); err != nil {
		return rollPlan{}, err
	}
	if c.Secrets != nil && !hmac.Equal([]byte(p.MAC), []byte(p.mac(c.Secrets.Peer))) {
		return rollPlan{}, errors.New("the plan for the update is not from this cluster")
	}
	return p, nil
}

func savePlan(ctx context.Context, c *Cluster, p rollPlan) error {
	if c == nil {
		data, err := json.Marshal(p)
		if err != nil {
			return err
		}
		_, err = WriteFile(planFile, data, 0o600, 0, 0)
		return err
	}
	if c.Secrets == nil {
		return errors.New("a witness cannot do this; use one of the other machines")
	}
	p.MAC = p.mac(c.Secrets.Peer)
	return etcdPut(ctx, c, planKey, p)
}

func readStates(ctx context.Context, c *Cluster) (map[string]rollState, error) {
	kvs, err := etcdGet(ctx, c, atKey, true)
	out := map[string]rollState{}
	for _, kv := range kvs {
		var s rollState
		if json.Unmarshal(kv.Value, &s) == nil && string(kv.Key) == atKey+s.Node {
			out[s.Node] = s
		}
	}
	return out, err
}

func (n *Node) startRollout(ctx context.Context, version string) error {
	c := n.Cluster()
	s := readReleaseState()
	r, err := readRelease(s.List, s.Sig)
	if err != nil {
		return err
	}
	if r == nil || r.Version != version {
		return errors.New("there is another version by now, look at it first")
	}
	old, err := readRollPlan(ctx, c)
	if err != nil {
		return err
	}
	if old.live() {
		return errors.New("an update is running already")
	}
	if c == nil {
		if !newerVersion(r.Version, n.Version) {
			return errors.New("this machine already runs that system")
		}
	} else {
		at, err := readStates(ctx, c)
		if err != nil {
			return err
		}
		if !slices.ContainsFunc(c.Members, func(m Member) bool { return newerVersion(r.Version, at[m.node()].Version) }) {
			return errors.New("this machine already runs that system")
		}
		for _, m := range n.ClusterStatus(ctx).Members {
			if !m.Online {
				return errors.New("all machines must be there for an update")
			}
		}
		if err := etcdDelete(ctx, c, turnKey); err != nil {
			return err
		}
	}
	log.Printf("update to %s, one machine after the other", r.Version)
	err = savePlan(ctx, c, rollPlan{Version: r.Version, List: s.List, Sig: s.Sig, At: time.Now().UnixMilli()})
	n.wakeRelease()
	return err
}

// stopRollout: a machine that is writing already finishes its part.
func (n *Node) stopRollout(ctx context.Context) error {
	c := n.Cluster()
	p, err := readRollPlan(ctx, c)
	if err != nil || !p.live() {
		return err
	}
	p.Stop = true
	err = savePlan(ctx, c, p)
	n.wakeRelease()
	return err
}

func (n *Node) wakeRelease() {
	select {
	case n.releaseKick <- struct{}{}:
	default:
	}
}

func (n *Node) watchRelease(ctx context.Context) {
	go n.checkDaily(ctx)
	var said rollState
	for {
		wait := 5 * time.Second
		if n.Setup() != nil && dataReady() {
			live, err := n.rollout(ctx, &said)
			if err != nil {
				log.Printf("update: %v", err)
			}
			if !live {
				wait = 15 * time.Second
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-n.releaseKick:
		case <-time.After(wait):
		}
	}
}

// rollout is one look at the plan, and one step if there is one to take.
func (n *Node) rollout(ctx context.Context, said *rollState) (live bool, err error) {
	ctx, cancel := context.WithTimeout(ctx, 4*time.Minute) // a switch takes a while
	defer cancel()
	c := n.Cluster()
	short, stop := context.WithTimeout(ctx, 8*time.Second)
	defer stop()
	p, err := readRollPlan(short, c)
	if err != nil {
		if strings.Contains(err.Error(), "voter") {
			err = nil // no majority: the desktop tells that already
		}
		return false, err
	}
	var r *release.Release
	if p.Version != "" {
		if r, err = readRelease(p.List, p.Sig); err != nil {
			return false, err
		}
	}
	if !p.live() {
		r = nil
	}
	n.rolling.Store(r)
	tidyReleases(p)

	me := rollState{Node: "", Version: n.Version, Progress: -1}
	if c != nil {
		me.Node = c.self().node()
	}
	if p.Version != "" {
		me.Plan = p.At
		me.State, me.Error = n.ownState(p, r)
	}
	if me.State == rollLoad {
		if size := r.Size(); size > 0 {
			me.Progress = float64(n.loaded.Load()) / float64(size)
		}
		n.startLoading(c, r)
	}
	if c == nil {
		n.mu.Lock()
		n.rollMine = me
		n.mu.Unlock()
		switch {
		case !p.live():
		case me.State == rollReady && !n.busyNow():
			return true, n.takeTurn(ctx, nil, p, r)
		case me.State == rollDone || me.State == rollFailed:
			return false, n.endRollout(ctx, nil, p, me.State == rollFailed)
		}
		return p.live(), nil
	}

	every := 10 * time.Minute
	if p.live() {
		every = 15 * time.Second
	}
	me.At = said.At
	if me != *said || time.Since(time.UnixMilli(said.At)) > every {
		me.At = time.Now().UnixMilli()
		if err := etcdPut(short, c, atKey+me.Node, me); err != nil {
			return p.live(), nil
		}
		*said = me
	}
	if !p.live() {
		return false, nil
	}
	states, err := readStates(short, c)
	if err != nil {
		return true, nil
	}
	leader, err := leaderName(short, c)
	if err != nil {
		return true, nil
	}
	sync, _ := syncStandby(short, c)
	var ms []rollMember
	for _, m := range c.Members {
		s := states[m.node()]
		fresh := time.Since(time.UnixMilli(s.At)) < rollFresh
		if s.Plan != p.At {
			s.State = "" // it has not seen the plan yet
		}
		ms = append(ms, rollMember{node: m.node(), id: m.ID, data: m.data(), active: m.node() == leader, sync: slices.Contains(sync, m.node()), here: fresh, state: s.State})
	}
	if me.Node == leader {
		done := !slices.ContainsFunc(ms, func(m rollMember) bool { return m.state != rollDone })
		failed := slices.ContainsFunc(ms, func(m rollMember) bool { return m.state == rollFailed })
		if done || failed {
			return false, n.endRollout(ctx, c, p, failed)
		}
	}
	who, to := nextStep(ms)
	if who != me.Node || n.busyNow() {
		return true, nil
	}
	if to != "" {
		log.Printf("update: handing over to %s", to)
		return true, n.Switchover(ctx, to)
	}
	return true, n.takeTurn(ctx, c, p, r)
}

type rollMember struct {
	node               string
	id                 int
	data, active, sync bool
	here               bool
	state              string
}

// nextStep says which machine is to do something now, and to whom it must hand over
// the active role first. Nobody, if one is missing, busy or has failed.
func nextStep(ms []rollMember) (who, to string) {
	var open []rollMember
	leader := false
	for _, m := range ms {
		if !m.here || m.state == rollFailed || m.state == rollInstall || m.state == rollCheck {
			return "", ""
		}
		leader = leader || m.active
		if m.state != rollDone {
			open = append(open, m)
		}
	}
	if len(open) == 0 || !leader {
		return "", ""
	}
	order := func(m rollMember) int {
		switch {
		case !m.data:
			return 0
		case !m.active:
			return 1
		}
		return 2
	}
	slices.SortFunc(open, func(a, b rollMember) int {
		if d := order(a) - order(b); d != 0 {
			return d
		}
		return a.id - b.id
	})
	first := open[0]
	if first.state != rollReady {
		return "", ""
	}
	if !first.active {
		return first.node, ""
	}
	others := false
	for _, m := range ms {
		if m.data && !m.active {
			if others = true; m.sync {
				return first.node, m.node
			}
		}
	}
	if others {
		return "", "" // one must catch up first
	}
	return first.node, ""
}

// ownState is what this machine has made of the plan so far.
func (n *Node) ownState(p rollPlan, r *release.Release) (state, problem string) {
	st, _ := loadUpdate()
	mine := st != nil && st.ToVersion == p.Version && st.StartedAt.UnixMilli() >= p.At
	switch {
	case !newerVersion(p.Version, n.Version):
		if st != nil && st.State == "trying" {
			return rollCheck, ""
		}
		return rollDone, ""
	case n.updating.Load():
		return rollInstall, ""
	case mine && st.State == "trying":
		return rollInstall, ""
	case mine && st.State == "aborted":
		return rollFailed, st.Step
	case mine && st.State == "rolled-back":
		return rollFailed, "the new system was not healthy, the old one is back"
	}
	if e := n.loadError.Load(); e != nil && strings.HasPrefix(*e, fmtPlan(p)) {
		return rollFailed, strings.TrimPrefix(*e, fmtPlan(p))
	}
	switch {
	case r == nil: // stopped
		return "", ""
	case haveRelease(r) && !n.loading.Load():
		return rollReady, ""
	}
	if e := n.loadNote.Load(); e != nil {
		return rollLoad, *e
	}
	return rollLoad, ""
}

func fmtPlan(p rollPlan) string { return time.UnixMilli(p.At).UTC().Format(time.RFC3339Nano) + " " }

// startLoading: from another machine if one has the files, otherwise the active one
// gets them from outside, so that they travel through Tor only once.
func (n *Node) startLoading(c *Cluster, r *release.Release) {
	if !n.loading.CompareAndSwap(false, true) {
		return
	}
	go func() {
		defer n.loading.Store(false)
		ctx, cancel := context.WithTimeout(context.Background(), 12*time.Hour)
		defer cancel()
		// Ends with the plan.
		go func() {
			for ctx.Err() == nil {
				if now := n.rolling.Load(); now == nil || now.Version != r.Version {
					cancel()
				}
				select {
				case <-ctx.Done():
				case <-time.After(2 * time.Second):
				}
			}
		}()
		var from []string
		if c != nil {
			for _, m := range c.Members {
				if m.ID != c.Self {
					from = append(from, "http://"+net.JoinHostPort(m.Addr, releasePort)+"/")
				}
			}
		}
		if c == nil || n.leads() {
			from = append(from, readReleaseState().source())
		}
		err := n.loadRelease(ctx, r, from)
		n.loadNote.Store(nil)
		if err != nil && ctx.Err() == nil {
			text := err.Error()
			n.loadNote.Store(&text)
			log.Printf("update: loading %s: %v", r.Version, err)
			select { // it goes on where it stopped
			case <-ctx.Done():
			case <-time.After(20 * time.Second):
			}
		}
		n.wakeRelease()
	}()
}

// busyNow: something that must not be cut off by a restart.
func (n *Node) busyNow() bool {
	n.backupJobMu.Lock()
	busy := n.backupJob != nil
	n.backupJobMu.Unlock()
	n.appMu.Lock()
	defer n.appMu.Unlock()
	for _, j := range n.appJobs {
		busy = busy || j.Error == ""
	}
	return busy
}

// takeTurn writes the new system. In a cluster the turn is a key that only one
// machine can hold, whatever the others believe.
func (n *Node) takeTurn(ctx context.Context, c *Cluster, p rollPlan, r *release.Release) error {
	if c != nil {
		if ok, err := grabTurn(ctx, c, c.self().node()); err != nil || !ok {
			return err
		}
	}
	err := n.installRelease(r)
	if err != nil {
		text := fmtPlan(p) + err.Error()
		n.loadError.Store(&text)
	}
	n.wakeRelease()
	return err
}

func grabTurn(ctx context.Context, c *Cluster, me string) (bool, error) {
	kvs, err := etcdGet(ctx, c, turnKey, false)
	if err != nil {
		return false, err
	}
	if len(kvs) > 0 {
		holder := string(kvs[0].Value)
		if holder == me {
			return true, nil
		}
		// Whoever had it is done: nextStep would not have named us otherwise.
		var out struct{ Succeeded bool }
		err := etcdCall(ctx, c, "/v3/kv/txn", map[string]any{
			"compare": []any{map[string]any{"key": []byte(turnKey), "target": "VALUE", "result": "EQUAL", "value": []byte(holder)}},
			"success": []any{map[string]any{"request_put": etcdKV{Key: []byte(turnKey), Value: []byte(me)}}},
		}, &out)
		return out.Succeeded, err
	}
	var out struct{ Succeeded bool }
	err = etcdCall(ctx, c, "/v3/kv/txn", map[string]any{
		"compare": []any{map[string]any{"key": []byte(turnKey), "target": "CREATE", "result": "EQUAL", "create_revision": "0"}},
		"success": []any{map[string]any{"request_put": etcdKV{Key: []byte(turnKey), Value: []byte(me)}}},
	}, &out)
	return out.Succeeded, err
}

func (n *Node) endRollout(ctx context.Context, c *Cluster, p rollPlan, failed bool) error {
	if failed {
		p.Stop = true
		note(api.Notice{Kind: "node-failed", Text: p.Version})
	} else {
		p.Done = true
		note(api.Notice{Kind: "node-done", Text: p.Version})
	}
	log.Printf("update to %s: failed=%v", p.Version, failed)
	return savePlan(ctx, c, p)
}

// tidyReleases removes the files that no plan needs any more.
func tidyReleases(p rollPlan) {
	entries, _ := os.ReadDir(releaseDir)
	for _, e := range entries {
		if e.Name() != p.Version || p.Done {
			os.RemoveAll(filepath.Join(releaseDir, e.Name()))
		}
	}
}

// Updates is what the desktop shows.
func (n *Node) Updates(ctx context.Context) (*api.Updates, error) {
	s, c := readReleaseState(), n.Cluster()
	out := &api.Updates{Version: n.Version, Check: !s.NoCheck, Count: !s.NoCount, Checked: s.Checked, Source: s.source(), Machines: []api.UpdateMachine{}}
	if r, err := readRelease(s.List, s.Sig); err != nil {
		out.Error = err.Error()
	} else if r != nil {
		out.Latest, out.Time, out.Size, out.Notes = r.Version, r.Time, r.Size(), r.Notes
	}
	ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	p, err := readRollPlan(ctx, c)
	if err != nil {
		p = rollPlan{}
	}
	if p.live() {
		out.Rolling = p.Version
	}
	out.Stopped = p.Stop
	add := func(m api.UpdateMachine, x rollState) {
		m.Version = x.Version
		if x.Plan == p.At && p.Version != "" {
			m.State, m.Progress, m.Error = x.State, x.Progress, x.Error
		}
		if out.Latest != "" && m.Version != "" && newerVersion(out.Latest, m.Version) {
			out.Newer = true
		}
		out.Machines = append(out.Machines, m)
	}
	if c == nil {
		n.mu.Lock()
		mine := n.rollMine
		n.mu.Unlock()
		mine.Version = n.Version
		name := ""
		if s := n.Setup(); s != nil {
			name = s.Name
		}
		add(api.UpdateMachine{Name: name, Self: true, Active: true, Online: true, Progress: -1}, mine)
		return out, nil
	}
	states, _ := readStates(ctx, c)
	for _, m := range n.ClusterStatus(ctx).Members {
		x := states[m.ID]
		if m.Self {
			x.Version = n.Version
		}
		add(api.UpdateMachine{Name: m.Name, Role: m.Role, Self: m.Self, Active: m.Active, Online: m.Online, Progress: -1}, x)
	}
	return out, nil
}
