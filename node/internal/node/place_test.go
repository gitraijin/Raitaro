package node

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"raitaro/internal/api"
)

func TestPlacementRecord(t *testing.T) {
	p := placement{ID: "nwc", Mode: modeFollow, Rev: 5}
	p.MAC = p.mac("key")
	if !p.valid("key") || p.valid("other") || p.valid("") {
		t.Fatal("the MAC does not hold")
	}
	q := p
	q.Mode, q.On = modeOn, []int{3}
	if q.valid("key") {
		t.Fatal("a changed record passes")
	}
}

func TestHere(t *testing.T) {
	one, two, witness := Member{ID: 1, Role: "full"}, Member{ID: 2, Role: "prune"}, Member{ID: 3, Role: "witness"}
	for _, c := range []struct {
		p            placement
		m            Member
		active       bool
		install, run bool
	}{
		{placement{Mode: modeFollow}, one, true, true, true},
		{placement{Mode: modeFollow}, two, false, true, false},
		{placement{Mode: modeFollow}, witness, true, false, false},
		{placement{Mode: modeFollow, Stopped: true}, one, true, true, false},
		{placement{Mode: modeOn, On: []int{2}}, one, true, false, false},
		{placement{Mode: modeOn, On: []int{2}}, two, false, true, true},
		{placement{Mode: modeOn, On: []int{3}}, witness, true, false, false},
		{placement{Mode: modeGone}, one, true, false, false},
	} {
		if i, r := c.p.here(c.m, c.active); i != c.install || r != c.run {
			t.Errorf("%+v on %d: install %v run %v", c.p, c.m.ID, i, r)
		}
	}
}

func TestChoosePlace(t *testing.T) {
	members := []Member{{ID: 1, Name: "a", Role: "full"}, {ID: 2, Name: "b", Role: "prune"}, {ID: 3, Name: "w", Role: "witness"}}
	for _, c := range []struct {
		name, kind string
		needs      []string
		r          api.AppRequest
		mode       string
		on         []int
		ok         bool
	}{
		{"default follows", "follow", []string{"lnd"}, api.AppRequest{}, modeFollow, nil, true},
		{"default is here", "one", nil, api.AppRequest{}, modeOn, []int{2}, true},
		{"by name", "each", nil, api.AppRequest{Mode: "on", On: []string{"A", "m2"}}, modeOn, []int{1, 2}, true},
		{"one means one", "one", nil, api.AppRequest{Mode: "on", On: []string{"a", "b"}}, "", nil, false},
		{"cannot follow", "one", nil, api.AppRequest{Mode: "follow"}, "", nil, false},
		{"lightning stays with lightning", "follow", []string{"lnd:invoice"}, api.AppRequest{Mode: "on", On: []string{"a"}}, "", nil, false},
		{"pinned follower", "follow", nil, api.AppRequest{Mode: "on", On: []string{"a"}}, modeOn, []int{1}, true},
		{"witness", "each", nil, api.AppRequest{Mode: "on", On: []string{"w"}}, "", nil, false},
		{"prune", "each", []string{"full"}, api.AppRequest{Mode: "on", On: []string{"b"}}, "", nil, false},
		{"stranger", "each", nil, api.AppRequest{Mode: "on", On: []string{"x"}}, "", nil, false},
	} {
		mode, on, err := choosePlace(c.kind, c.needs, c.r, members, 2)
		if (err == nil) != c.ok || mode != c.mode || !slices.Equal(on, c.on) {
			t.Errorf("%s: %q %v %v", c.name, mode, on, err)
		}
	}
}

// What arrives is what was there; links and other people's files stay out.
func TestAppDataCopy(t *testing.T) {
	src, dst, stage := t.TempDir(), t.TempDir(), t.TempDir()
	write := func(path, text string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0o640); err != nil {
			t.Fatal(err)
		}
	}
	write(src+"/state/deep/a.json", "new")
	write(src+"/config.json", "{}")
	write(src+"/other/x", "not copied")
	write(dst+"/state/old.json", "old")
	write(dst+"/other/keep", "kept")
	os.Symlink("/etc/passwd", src+"/state/link")
	paths := []string{"state", "config.json", "missing"}
	root, err := os.OpenRoot(src)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	var b bytes.Buffer
	if err := writeData(&b, root, paths, nil); err != nil {
		t.Fatal(err)
	}
	if err := unpackData(bytes.NewReader(b.Bytes()[:b.Len()/2]), t.TempDir(), paths, nil); err == nil {
		t.Error("half a copy passes")
	}
	if err := unpackData(bytes.NewReader(b.Bytes()), t.TempDir(), []string{"state"}, nil); err == nil {
		t.Error("a file nobody asked for passes")
	}
	if err := unpackData(bytes.NewReader(b.Bytes()), stage, paths, nil); err != nil {
		t.Fatal(err)
	}
	if err := putData(stage, dst, paths); err != nil {
		t.Fatal(err)
	}
	for path, want := range map[string]string{"/state/deep/a.json": "new", "/config.json": "{}", "/other/keep": "kept", "/state/old.json": "", "/state/link": "", "/other/x": ""} {
		if got, _ := os.ReadFile(dst + path); string(got) != want {
			t.Errorf("%s: %q", path, got)
		}
	}
	copied, err := os.OpenRoot(dst)
	if err != nil {
		t.Fatal(err)
	}
	defer copied.Close()
	a, _ := dataDigest(root, paths)
	if c, _ := dataDigest(copied, paths); a != c {
		t.Error("the copy has another digest, so it would be fetched again and again")
	}
}

func TestAllowedCalls(t *testing.T) {
	for in, ok := range map[string]bool{
		`{"id":1,"method":"getblockcount"}`:                            true,
		`[{"method":"getblockhash","params":[1]},{"method":"uptime"}]`: true,
		`{"method":"stop"}`: false,
		`[{"method":"uptime"},{"method":"dumpprivkey"}]`: false,
		`{"method":"uptime"},{"method":"stop"}`:          false,
		`{"method":"getblockcount","METHOD":"stop"}`:     false,
		`[]`: false,
		`x`:  false,
	} {
		if _, err := allowedCalls([]byte(in)); (err == nil) != ok {
			t.Errorf("%s: %v", in, err)
		}
	}
	// Only what was checked goes on.
	out, err := allowedCalls([]byte(`{"method":"stop","method":"uptime","x":1}`))
	if err != nil || strings.Contains(string(out), "stop") || strings.Contains(string(out), "x") && strings.Contains(string(out), `"x"`) {
		t.Errorf("%s %v", out, err)
	}
}

func TestOfferLndReplacesMacaroon(t *testing.T) {
	var got http.Header
	s := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { got = r.Header }))
	defer s.Close()
	h := offerLnd(func() (string, error) { return "0a0b", nil }, s.URL)
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/v1/getinfo", nil))
	if got != nil {
		t.Fatal("a server that is not lnd was trusted")
	}
	setTransport(h, s.Client().Transport)
	r := httptest.NewRequest("GET", "/v1/getinfo", nil)
	r.Header.Set("Grpc-Metadata-Macaroon", "ffff")
	r.Header.Set("Grpc-Metadata-X", "1")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	io.Copy(io.Discard, w.Body)
	if m := got.Values("Grpc-Metadata-Macaroon"); len(m) != 1 || m[0] != "0a0b" || got.Get("Grpc-Metadata-X") != "" {
		t.Errorf("headers %v", got)
	}
}

func TestPackageRules(t *testing.T) {
	r := packageRules(nil)
	if !strings.Contains(r, "appnet drop\n") || strings.Contains(r, "accept") {
		t.Errorf("without apps the chain is closed: %s", r)
	}
	r = networkRules(3, `{ "tailscale0", "rta-*" }`)
	if !strings.Contains(r, `appout iifname "rta-3" oifname != { "tailscale0", "rta-*" } accept`) || !strings.Contains(r, `appnat ip saddr 10.213.3.0/24 oifname != {`) {
		t.Error(r)
	}
}

func setTransport(h http.Handler, t http.RoundTripper) { h.(*httputil.ReverseProxy).Transport = t }

func TestMoveIsNoRemoval(t *testing.T) {
	c := testCluster()
	c.Members = c.Members[:2]
	c.Members[0].Role, c.Members[1].Role = "full", "prune"
	removing := api.App{ID: "x", Installed: true, Job: &api.AppJob{Action: "remove", Phase: "remove"}}
	there := []map[string]api.App{{"x": removing}, {"x": {ID: "x"}}}
	p := placement{ID: "x", Mode: modeOn, On: []int{c.Members[1].ID}, From: c.Members[0].ID}
	a := api.App{ID: "x"}
	mergePlaces(&a, c, p, there, "", "")
	if a.Job == nil || a.Job.Phase != "move" || a.Places[1].Job != nil {
		t.Errorf("%+v", a)
	}
}

// A machine without the app tells of the one that is installed, not of its store.
func TestSeenFromTheOtherMachine(t *testing.T) {
	c := testCluster()
	c.Members = c.Members[:2]
	c.Members[0].Role, c.Members[1].Role = "full", "full"
	mine := api.App{ID: "x", Version: "2", Added: true, CanGate: true}
	there := []map[string]api.App{{"x": mine}, {"x": {ID: "x", Installed: true, Running: true, Version: "1", Update: "2", User: "admin", Password: true, Open: "http://{host}:1/"}}}
	mergePlaces(&mine, c, placement{ID: "x", Mode: modeOn, On: []int{c.Members[1].ID}}, there, "", "")
	if mine.Version != "1" || mine.Update != "2" || mine.User != "admin" || !mine.Password || !mine.CanGate || mine.Open == "" {
		t.Errorf("%+v", mine)
	}
}
