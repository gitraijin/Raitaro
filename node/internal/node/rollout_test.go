package node

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"raitaro/internal/release"
)

// TestRolloutOrder plays an update through: each machine does what nextStep says.
func TestRolloutOrder(t *testing.T) {
	ms := []rollMember{{node: "m1", id: 1, data: true, active: true}, {node: "m2", id: 2, data: true, sync: true}, {node: "m3", id: 3}, {node: "m4", id: 4, data: true}}
	for i := range ms {
		ms[i].here, ms[i].state = true, rollReady
	}
	var did []string
	for range 10 {
		who, to := nextStep(ms)
		if who == "" {
			break
		}
		did = append(did, strings.TrimSuffix(who+">"+to, ">"))
		for i := range ms {
			switch {
			case to != "":
				was := ms[i].active
				ms[i].active, ms[i].sync = ms[i].node == to, was
			case ms[i].node == who:
				ms[i].state = rollInstall
				if w, _ := nextStep(ms); w != "" {
					t.Errorf("%s may begin while %s installs", w, who)
				}
				ms[i].state = rollDone
			}
		}
	}
	if got := strings.Join(did, " "); got != "m3 m2 m4 m1>m2 m1" {
		t.Error(got)
	}
	for name, spoil := range map[string]func([]rollMember){
		"missing": func(m []rollMember) { m[2].here = false }, "failed": func(m []rollMember) { m[2].state = rollFailed },
		"loading": func(m []rollMember) { m[2].state = rollLoad }, "checking": func(m []rollMember) { m[1].state = rollCheck },
		"no leader": func(m []rollMember) { m[0].active = false },
	} {
		x := []rollMember{{"m1", 1, true, true, false, true, rollReady}, {"m2", 2, true, false, true, true, rollReady}, {"m3", 3, false, false, false, true, rollReady}}
		spoil(x)
		if who, _ := nextStep(x); who != "" {
			t.Errorf("%s: %s begins", name, who)
		}
	}
	behind := []rollMember{{"m1", 1, true, true, false, true, rollReady}, {"m2", 2, true, false, false, true, rollDone}}
	if who, _ := nextStep(behind); who != "" {
		t.Error("the active one goes though nobody has caught up")
	}
	if who, to := nextStep(behind[:1]); who != "m1" || to != "" {
		t.Error("a machine without another one must go by itself")
	}
}

func TestCountQuery(t *testing.T) {
	if q := countQuery("0.4.0", true); q != "c=1&v=0.4.0" {
		t.Error(q)
	}
}

// A broken connection goes on where it stopped, and a wrong file is not taken.
func TestLoadPart(t *testing.T) {
	body := strings.Repeat("raitaro ", 100000)
	sum, size, _ := release.Sum(strings.NewReader(body))
	asked := ""
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if asked = r.Header.Get("Range"); r.URL.Path != "/x/f.gz" || r.Header.Get("User-Agent") != "raitaro" {
			t.Error(r.URL, r.Header)
		}
		http.ServeContent(w, r, "", time.Unix(1, 0), strings.NewReader(body))
	}))
	defer s.Close()
	to := filepath.Join(t.TempDir(), "f.gz")
	os.WriteFile(to+".part", []byte(body[:5000]), 0o600)
	n := &Node{}
	if err := n.loadPart(context.Background(), s.URL+"/x/", release.Part{Name: "f.gz", Size: size, Sum: sum}, to, 0); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(to); string(got) != body || asked != "bytes=5000-" || n.loaded.Load() != size {
		t.Error(len(got), asked, n.loaded.Load())
	}
	os.Remove(to)
	if err := n.loadPart(context.Background(), s.URL+"/x/", release.Part{Name: "f.gz", Size: size, Sum: strings.Repeat("0", 64)}, to, 0); err == nil {
		t.Error("a wrong file was taken")
	}
	if _, err := os.Stat(to); err == nil {
		t.Error("the wrong file is there")
	}
}
