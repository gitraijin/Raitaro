package node

import (
	"os"
	"path/filepath"
	"testing"
)

func TestImageSum(t *testing.T) {
	dir, pins := t.TempDir(), filepath.Join(t.TempDir(), "versions.env")
	put := func(name, text string) {
		p := filepath.Join(dir, name)
		if name == "pins" {
			p = pins
		}
		os.MkdirAll(filepath.Dir(p), 0o755)
		os.WriteFile(p, []byte(text), 0o644)
	}
	put("app.yml", "name: X\nversion: 1.0\nports: [1]\n")
	put("setup.sh", "echo $X_IMAGE\n")
	put("pins", "# x\nX_IMAGE=x:1\nY_IMAGE=y:1\n")
	was := imageSum(dir, pins)
	for _, c := range []struct {
		name, text string
		newer      bool
	}{
		{"pins", "X_IMAGE=x:1\nY_IMAGE=y:2\n", false}, // of another app
		{"README.md", "text", false},
		{"test/a.sh", "text", false},
		{"app.yml", "name: Y\nversion: 1.0\nports: [2]\n", false},
		{"pins", "X_IMAGE=x:2\nY_IMAGE=y:2\n", true},
		{"compose.yml", "services:\n", true},
		{"app.yml", "name: Y\nversion: 1.1\n", true},
	} {
		put(c.name, c.text)
		now := imageSum(dir, pins)
		if now == "" || (now != was) != c.newer {
			t.Errorf("%s: %v", c.name, now != was)
		}
		was = now
	}
}
