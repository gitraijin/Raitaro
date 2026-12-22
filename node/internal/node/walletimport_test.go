package node

import (
	"bytes"
	"encoding/base64"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"raitaro/internal/api"
)

func TestImportSource(t *testing.T) {
	dir := t.TempDir()
	if _, err := importSource("relative/dir", "mainnet"); err == nil {
		t.Error("relative path accepted")
	}
	if _, err := importSource(dir, "mainnet"); err == nil || !strings.Contains(err.Error(), "wallet.db") {
		t.Errorf("empty folder: %v", err)
	}
	for _, f := range []string{"data/chain/bitcoin/mainnet/wallet.db", "data/graph/mainnet/channel.db", "tls.cert", "tls.key"} {
		os.MkdirAll(filepath.Join(dir, filepath.Dir(f)), 0o755)
		os.WriteFile(filepath.Join(dir, f), []byte("x"), 0o600)
	}
	if _, err := importSource(dir, "signet"); err == nil {
		t.Error("wrong network accepted")
	}
	if _, err := importSource(dir, "mainnet"); err == nil || !strings.Contains(err.Error(), ".wallet-password") {
		t.Errorf("no password: %v", err)
	}
	os.WriteFile(filepath.Join(dir, ".wallet-password"), []byte("  secret pw\n"), 0o600)
	if pw, err := importSource(dir, "mainnet"); err != nil || pw != "secret pw" {
		t.Errorf("%q %v", pw, err)
	}
}

func TestTorSecretKey(t *testing.T) {
	key := make([]byte, 64)
	for i := range key {
		key[i] = byte(i)
	}
	file := "ED25519-V3:" + base64.StdEncoding.EncodeToString(key) + "\n"
	out, err := torSecretKey([]byte(file))
	if err != nil || len(out) != 96 || string(out[:29]) != "== ed25519v1-secret: type0 ==" || out[29] != 0 || !bytes.Equal(out[32:], key) {
		t.Fatalf("%v %q", err, out[:32])
	}
	for _, bad := range []string{"RSA1024:abc", "ED25519-V3:" + base64.StdEncoding.EncodeToString(key[:32]), "encrypted-garbage"} {
		if _, err := torSecretKey([]byte(bad)); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
}

func TestRemovableImport(t *testing.T) {
	for _, bad := range []string{"relative", "/tmp/x", "/data/lnd", "/data/lnd/data", "/data", "/data/", "/data/../etc"} {
		if err := removableImport(bad, "mainnet"); err == nil {
			t.Errorf("%s accepted", bad)
		}
	}
	// A folder under /data that is not an lnddir is refused too (no channel.db).
	if err := removableImport("/data/apps", "mainnet"); err == nil || !strings.Contains(err.Error(), "channel.db") {
		t.Errorf("/data/apps: %v", err)
	}
}

func TestLndConfOnion(t *testing.T) {
	s := &api.Setup{Name: "n", Chain: "full"}
	CheckSetup(s)
	o := strings.Repeat("a", 56) + ".onion"
	if c := lndConf(s, "n", "pw", o); !strings.Contains(c, "externalip="+o+":9735\n") {
		t.Errorf("onion not announced:\n%s", c)
	}
	if c := lndConf(s, "n", "pw", ""); strings.Contains(c, "externalip") {
		t.Errorf("empty onion announced:\n%s", c)
	}
}
