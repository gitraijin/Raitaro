package node

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

const sniManifest = `id: thunderhub
ports:
  - { port: 8443, name: web-https, access: [tailnet] }
sni: 8443 ${THUNDERHUB_HOST} ${BTCPAY_ADMIN_HOST:-btcpay.example.com} # comment
`

func TestAppSNI(t *testing.T) {
	got := appSNI("thunderhub", []byte(sniManifest), map[string]string{"THUNDERHUB_HOST": "TH.Example.com"})
	want := []SNIRoute{
		{Host: "th.example.com", Port: 8443, Access: []string{"tailnet"}},
		{Host: "btcpay.example.com", Port: 8443, Access: []string{"tailnet"}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v", got)
	}
	// an unset variable without default gives no name; bad names are dropped
	got = appSNI("x", []byte("ports:\n  - { port: 8443, access: [lan] }\nsni: 8443 ${NOPE} bad_name.com a.b.com\n"), nil)
	if len(got) != 1 || got[0].Host != "a.b.com" || got[0].Access[0] != "lan" {
		t.Fatalf("got %+v", got)
	}
	// a port the app does not open is refused
	if got := appSNI("x", []byte("ports:\n  - { port: 9000, access: [tailnet] }\nsni: 8443 a.b.com\n"), nil); got != nil {
		t.Fatalf("got %+v", got)
	}
	// so is a port open to no zone
	if got := appSNI("x", []byte("ports:\n  - { port: 8443 }\nsni: 8443 a.b.com\n"), nil); got != nil {
		t.Fatalf("got %+v", got)
	}
}

func TestSNIRoutesConflict(t *testing.T) {
	apps, conf := t.TempDir(), t.TempDir()
	write := func(id, manifest, env string) {
		os.MkdirAll(filepath.Join(apps, id), 0o755)
		os.MkdirAll(filepath.Join(conf, id), 0o755)
		os.WriteFile(filepath.Join(apps, id, "app.yml"), []byte(manifest), 0o644)
		os.WriteFile(filepath.Join(conf, id, ".env"), []byte(env), 0o600)
	}
	write("a", "ports:\n  - { port: 8443, access: [tailnet] }\nsni: 8443 ${H} shared.example.com\n", "H=a.example.com\n")
	write("b", "ports:\n  - { port: 9443, access: [tailnet] }\nsni: 9443 shared.example.com\n", "")
	// not installed: no .env
	os.MkdirAll(filepath.Join(apps, "c"), 0o755)
	os.WriteFile(filepath.Join(apps, "c", "app.yml"), []byte("ports:\n  - { port: 7443, access: [tailnet] }\nsni: 7443 c.example.com\n"), 0o644)
	got := onlyOnce(sniRoutes(apps, conf))
	if len(got) != 1 || got[0].Host != "a.example.com" || got[0].Port != 8443 {
		t.Fatalf("got %+v", got)
	}
}
