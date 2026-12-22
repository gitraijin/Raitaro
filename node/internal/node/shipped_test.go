package node

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"raitaro/internal/api"
	"raitaro/internal/pack"
)

func TestNewerVersion(t *testing.T) {
	for _, c := range []struct {
		a, b string
		want bool
	}{{"3.10.0", "3.9.1", true}, {"3.9.1", "3.10.0", false}, {"1.0", "1.0", false}, {"1.0.1", "1.0", true}, {"v2.0", "1.9", true}, {"", "1", false}} {
		if got := newerVersion(c.a, c.b); got != c.want {
			t.Errorf("newerVersion(%q, %q) = %v", c.a, c.b, got)
		}
	}
}

func TestWithShipped(t *testing.T) {
	added := []api.App{{ID: "mine", Version: "1"}, {ID: "old", Version: "1.0", Installed: true}, {ID: "same", Version: "2.0", Installed: true}, {ID: "gone", Version: "1.0"}}
	offered := []api.App{{ID: "old", Version: "1.1"}, {ID: "same", Version: "2.0"}, {ID: "gone", Version: "1.1"}, {ID: "new", Version: "5"}}
	got := map[string]api.App{}
	for _, a := range withShipped(added, offered) {
		got[a.ID] = a
	}
	if len(got) != 5 || got["mine"].Shipped {
		t.Fatalf("%+v", got)
	}
	// Installed: it stays what it is, and the new version is only offered.
	if a := got["old"]; a.Version != "1.0" || a.Update != "1.1" || !a.Shipped {
		t.Errorf("old: %+v", a)
	}
	if a := got["same"]; a.Update != "" || !a.Shipped {
		t.Errorf("same: %+v", a)
	}
	// Not installed: the one of the image counts.
	if a := got["gone"]; a.Version != "1.1" || a.Update != "" {
		t.Errorf("gone: %+v", a)
	}
	if !got["new"].Shipped {
		t.Error("new is not marked")
	}
}

func TestDNSRules(t *testing.T) {
	if r := dnsRules([]Port{{Port: 80, Access: []string{"lan"}}}); strings.Contains(r, "redirect") || !strings.Contains(r, "flush chain") {
		t.Errorf("without a DNS port: %s", r)
	}
	r := dnsRules([]Port{{Port: 5335, DNS: true, Access: []string{"lan", "tailnet"}}})
	for _, want := range []string{"tcp dport 53 redirect to :5335", "udp dport 53 redirect to :5335", `iifname { "`, "@private4", "@private6"} {
		if !strings.Contains(r, want) {
			t.Errorf("%q is missing in\n%s", want, r)
		}
	}
	// What the shipped packages say arrives in the rules.
	for id, want := range map[string]string{"pihole": "udp dport 53 redirect to :5335", "shares": "tcp dport 445 redirect to :4450"} {
		dir := filepath.Join("../../../store", id)
		p, err := pack.ReadDir(dir)
		if err != nil {
			t.Fatal(err)
		}
		ports, err := AppPorts(id, p.AppYML())
		if err != nil || !strings.Contains(dnsRules(ports), want) || strings.Contains(dnsRules(ports), "udp dport 445") {
			t.Errorf("%s: %v\n%s", id, err, dnsRules(ports))
		}
	}
	// Containers must not come in this way, and only questions to this machine.
	for _, l := range strings.Split(strings.TrimSpace(r), "\n")[2:] {
		if !strings.Contains(l, "fib daddr type local") || strings.Contains(l, "private") && !strings.Contains(l, "rta-*") {
			t.Errorf("rule too wide: %s", l)
		}
	}
	if r := dnsRules([]Port{{Port: 5335, DNS: true, Access: []string{"tailnet"}}}); strings.Contains(r, "@private") {
		t.Errorf("tailnet only, but: %s", r)
	}
}

// The packages in store/ and examples/ are valid, have a picture, and their
// ports do not collide with each other or with the apps of the image.
func TestRepoPackages(t *testing.T) {
	ports := map[int]string{}
	for _, dir := range []string{"../../../apps", "../../../store", "../../../examples"} {
		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range entries {
			data, err := os.ReadFile(filepath.Join(dir, e.Name(), "app.yml"))
			if err != nil {
				continue
			}
			if !strings.HasSuffix(dir, "/apps") {
				if _, err := pack.ReadDir(filepath.Join(dir, e.Name())); err != nil {
					t.Errorf("%s: %v", e.Name(), err)
				}
				if _, err := os.Stat(filepath.Join(dir, e.Name(), "icon.svg")); err != nil {
					t.Error(err)
				}
			}
			list, err := AppPorts(e.Name(), data)
			if err != nil {
				t.Errorf("%s: %v", e.Name(), err)
			}
			for _, p := range list {
				if other := ports[p.Port]; other != "" && other != e.Name() {
					t.Errorf("port %d belongs to %s and %s", p.Port, other, e.Name())
				}
				ports[p.Port] = e.Name()
			}
		}
	}
}

// An app of the image can follow the active machine from its first installation on.
func TestManifestIn(t *testing.T) {
	added, image := t.TempDir(), t.TempDir()
	put := func(dir, text string) {
		os.MkdirAll(filepath.Join(dir, "x"), 0o755)
		os.WriteFile(filepath.Join(dir, "x", "app.yml"), []byte(text), 0o644)
	}
	put(image, "cluster: follow\n")
	if k := manifestValue(manifestIn("x", added, image), "cluster"); k != "follow" {
		t.Errorf("not taken in yet: %q", k)
	}
	put(added, "cluster: one\n")
	if k := manifestValue(manifestIn("x", added, image), "cluster"); k != "one" {
		t.Errorf("taken in: %q", k)
	}
	if manifestIn("y", added, image) != nil {
		t.Error("an unknown app has a manifest")
	}
}
