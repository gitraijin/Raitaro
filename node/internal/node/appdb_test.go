package node

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestReach(t *testing.T) {
	for _, c := range []struct {
		access []string
		reach  string
		want   string
	}{
		{[]string{"tailnet"}, "", "tailnet"},
		{[]string{"tailnet"}, "lan", "lan tailnet"},
		{[]string{"lan", "tailnet", "tor"}, "tailnet", "tailnet tor"},
		{nil, "lan", ""}, // closed stays closed
	} {
		in := slices.Clone(c.access)
		if got := strings.Join(reachAccess(c.access, c.reach), " "); got != c.want {
			t.Errorf("%v %q: %q, want %q", c.access, c.reach, got, c.want)
		}
		if !slices.Equal(in, c.access) {
			t.Error("the ports of the app.yml were changed")
		}
	}
	conf, apps := t.TempDir(), t.TempDir()
	os.MkdirAll(apps+"/x", 0o700)
	os.WriteFile(apps+"/x/app.yml", []byte("ports:\n  - { port: 8443, name: web, access: [tailnet] }\n"), 0o600)
	os.MkdirAll(conf+"/x", 0o700)
	os.WriteFile(conf+"/x/.env", nil, 0o600)
	for reach, want := range map[string]string{"": "tailnet", "lan\n": "lan tailnet", "world\n": "tailnet"} {
		os.WriteFile(conf+"/x/reach", []byte(reach), 0o600)
		ports, err := wantedPorts(nil, apps, conf)
		if err != nil || len(ports) != 1 || strings.Join(ports[0].Access, " ") != want {
			t.Errorf("reach %q: %v %v", reach, ports, err)
		}
	}
}

func TestOwnDatabase(t *testing.T) {
	dir := t.TempDir()
	if ownDatabaseIn(dir) {
		t.Error("a new installation has none")
	}
	os.MkdirAll(filepath.Join(dir, ownDBDir), 0o700)
	if ownDatabaseIn(dir) {
		t.Error("an empty folder is none")
	}
	os.WriteFile(filepath.Join(dir, ownDBDir, "18"), nil, 0o600)
	if !ownDatabaseIn(dir) {
		t.Error("data was overlooked")
	}
	os.WriteFile(filepath.Join(dir, ownDBDone), nil, 0o600)
	if ownDatabaseIn(dir) {
		t.Error("it has been moved")
	}
}

// The rule is written down twice: for Patroni here, for a single node in the image.
func TestAppHBA(t *testing.T) {
	data, err := os.ReadFile("../../../image/mkosi.extra/usr/lib/raitaro/postgres")
	if err != nil || !strings.Contains(string(data), "\n"+appHBA+"\n") {
		t.Errorf("not in the start script of the image: %v", err)
	}
	conf, err := patroniConf(testCluster())
	if err != nil || !strings.Contains(string(conf), `nbxplorer)[a-z0-9]*$`) {
		t.Errorf("not in Patroni's configuration: %v", err)
	}
}

func TestTakeAlong(t *testing.T) {
	c := testCluster()
	self, other := c.Self, 0
	for _, m := range c.Members {
		if m.ID != self && m.data() {
			other = m.ID
		}
	}
	n := &Node{}
	for name, x := range map[string]struct {
		p     placement
		kind  string
		mode  string
		on    []int
		fresh bool
		want  int
	}{
		"to another machine":     {placement{Mode: modeOn, On: []int{self}}, "one", modeOn, []int{other}, false, self},
		"to the active one":      {placement{Mode: modeOn, On: []int{self}}, modeFollow, modeFollow, nil, false, self},
		"nothing changes":        {placement{Mode: modeOn, On: []int{other}, From: self}, "one", modeOn, []int{other}, false, self},
		"back before it arrived": {placement{Mode: modeOn, On: []int{other}, From: self}, "one", modeOn, []int{self}, false, 0},
		"own data on each":       {placement{Mode: modeOn, On: []int{self}}, "each", modeOn, []int{self, other}, false, 0},
		"without the data":       {placement{Mode: modeOn, On: []int{other}, From: self}, "one", modeOn, []int{other}, true, 0},
	} {
		if err := n.takeAlong(t.Context(), c, &x.p, x.kind, x.mode, x.on, x.fresh); err != nil || x.p.From != x.want {
			t.Errorf("%s: from %d, want %d (%v)", name, x.p.From, x.want, err)
		}
	}
}

func TestKindNow(t *testing.T) {
	// clusterKind of an app this machine does not know is "one".
	if k := kindNow("x", []string{"lnd"}, placement{Mode: modeFollow}); k != modeFollow {
		t.Error(k)
	}
	if k := kindNow("x", nil, placement{Mode: modeOn}); k != "one" {
		t.Error(k)
	}
}
