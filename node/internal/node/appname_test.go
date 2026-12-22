package node

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestCheckName(t *testing.T) {
	if h, err := checkName(" NWC.Example.com "); err != nil || h != "nwc.example.com" {
		t.Errorf("%q %v", h, err)
	}
	for _, bad := range []string{"", "nwc", "10.0.0.1", "a.example.com:7447", "https://a.example.com", "a.example.com\nX=1", "$(id).example.com", strings.Repeat("a", 60) + ".example.com"} {
		if h, err := checkName(bad); err == nil {
			t.Errorf("%q taken as %q", bad, h)
		}
	}
}

func TestNewName(t *testing.T) {
	for _, c := range []struct {
		has, chosen, address string
		want                 bool
	}{
		{"10.0.0.5", "", "10.0.0.5", false}, {"10.0.0.5", "", "10.0.0.9", true}, {"10.0.0.5", "", "", false},
		{"nwc.a.org", "", "10.0.0.5", false}, {"nwc.a.org", "nwc.a.org", "10.0.0.5", false}, {"10.0.0.5", "nwc.a.org", "10.0.0.5", true},
		{"", "", "10.0.0.5", false}, {"", "nwc.a.org", "", true},
	} {
		if got := newName(c.has, c.chosen, c.address); got != c.want {
			t.Errorf("%+v: %v", c, got)
		}
	}
}

// TestAppName runs the shell helpers the setup scripts take the name and the
// certificate from.
func TestAppName(t *testing.T) {
	if _, err := exec.LookPath("openssl"); err != nil {
		t.Skip("no openssl")
	}
	dir := t.TempDir()
	tls := filepath.Join(dir, "tls")
	sh := func(script string) string {
		t.Helper()
		cmd := exec.Command("sh", "-c", `. "$COMMON"; APPCONF=$DIR; install() { mkdir -p "$DIR/tls"; }; chown() { :; }; `+script)
		cmd.Env = append(os.Environ(), "COMMON=../../../image/mkosi.extra/usr/lib/raitaro/app-common.sh", "DIR="+dir, "RAITARO_ADDRESS=10.0.0.5")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("%s: %v %s", script, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	name := func(old string) string { return sh(`app_name nwc "` + old + `" nwc.default.com "$DIR/tls"`) }
	for old, want := range map[string]string{"": "10.0.0.5", "null": "10.0.0.5", "10.0.0.9": "10.0.0.5", "nwc.default.com": "10.0.0.5", "nwc.mine.org": "nwc.mine.org"} {
		if got := name(old); got != want {
			t.Errorf("%q: %q, want %q", old, got, want)
		}
	}
	sh(`app_cert "$DIR/tls" 10.0.0.5 nwc`)
	cert := filepath.Join(tls, "fullchain.pem")
	if c := appTLS(cert, "10.0.0.5"); c == nil || !c.Own || !c.Fits {
		t.Errorf("own: %+v", c)
	}
	sh(`app_cert "$DIR/tls" nwc.mine.org nwc`)
	if c := appTLS(cert, "nwc.mine.org"); c == nil || !c.Own || !c.Fits {
		t.Errorf("made again: %+v", c)
	}
	// A real one stays, whatever the name, and the old default is meant.
	sh(`cd "$DIR/tls" && openssl req -x509 -newkey ec -pkeyopt ec_paramgen_curve:prime256v1 -nodes -days 9 -subj "/CN=Test CA" -keyout ca.key -out ca.pem 2>/dev/null &&
		openssl req -newkey ec -pkeyopt ec_paramgen_curve:prime256v1 -nodes -subj "/CN=nwc.default.com" -keyout privkey.pem -out r.csr 2>/dev/null &&
		echo subjectAltName=DNS:nwc.default.com > ext && openssl x509 -req -in r.csr -CA ca.pem -CAkey ca.key -CAcreateserial -extfile ext -days 9 -out fullchain.pem 2>/dev/null`)
	if got := name("nwc.default.com"); got != "nwc.default.com" {
		t.Errorf("real certificate: %q", got)
	}
	sh(`app_cert "$DIR/tls" other.org nwc || true`)
	if c := appTLS(cert, "other.org"); c == nil || c.Own || c.Fits {
		t.Errorf("real one: %+v", c)
	}
	sh(`mkdir -p "$DIR/nwc"; echo chosen.org > "$DIR/nwc/host"`)
	if got := name("nwc.default.com"); got != "chosen.org" {
		t.Errorf("chosen: %q", got)
	}
}
