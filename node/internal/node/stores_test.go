package node

import (
	"context"
	"crypto/ed25519"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"raitaro/internal/api"
	"raitaro/internal/pack"
)

func TestStoreAddress(t *testing.T) {
	for in, want := range map[string]string{
		"https://a.b/x": "https://a.b/x/", "https://a.b/x/store.json#k": "https://a.b/x/ k", "https://a.b": "https://a.b/",
		"http://10.0.0.1:80/#k": "http://10.0.0.1:80/ k", "http://a.b": "", "ftp://a": "", "https://u:p@a.b": "", "a.b": "",
	} {
		got := ""
		if u, key, err := storeAddress(in); err == nil {
			got = strings.TrimSpace(u.String() + " " + key)
		}
		if got != want {
			t.Errorf("%s: %q, want %q", in, got, want)
		}
	}
}

func TestRefreshStore(t *testing.T) {
	web, root := t.TempDir(), t.TempDir()
	srv := httptest.NewServer(http.FileServer(http.Dir(web)))
	defer srv.Close()
	_, key, _ := ed25519.GenerateKey(nil)
	p, err := pack.ReadDir("../../../store/files")
	if err != nil {
		t.Fatal(err)
	}
	app := pack.StoreApp{ID: "files", Name: "Files", Version: p.Manifest.Version, Sum: p.Sum()}
	publish := func(key ed25519.PrivateKey, at int64, apps ...pack.StoreApp) string {
		list, sig, err := pack.SignStore(pack.Store{Name: "Test", Time: at, Apps: apps}, key)
		if err != nil {
			t.Fatal(err)
		}
		os.WriteFile(filepath.Join(web, "store.json"), list, 0o644)
		os.WriteFile(filepath.Join(web, "store.json.sig"), sig, 0o644)
		s, _ := pack.ReadStore(list, sig, "")
		return s.Key
	}
	os.WriteFile(filepath.Join(web, app.File()), p.Tar(), 0o644)
	e := storeEntry{Name: "Test", URL: srv.URL + "/", Key: publish(key, 100, app)}
	e.ID = pack.StoreID(e.Key)
	at := filepath.Join(root, e.ID, "files", "app.yml")
	if err := refreshStore(context.Background(), e, root); err != nil || !exists(at) {
		t.Fatal(err)
	}
	// Somebody else on that server, an old list, a changed package.
	_, other, _ := ed25519.GenerateKey(nil)
	publish(other, 200, app)
	if refreshStore(context.Background(), e, root) == nil {
		t.Error("another key was taken")
	}
	publish(key, 50, app)
	if refreshStore(context.Background(), e, root) == nil {
		t.Error("an older list was taken")
	}
	q, _ := pack.ReadDir("../../../store/shares")
	bad := app
	bad.ID, bad.Sum = "shares", q.Sum()
	os.WriteFile(filepath.Join(web, bad.File()), p.Tar(), 0o644)
	publish(key, 300, app, bad)
	if refreshStore(context.Background(), e, root) == nil || exists(filepath.Join(root, e.ID, "shares")) || !exists(at) {
		t.Error("a package that is not the one of the list")
	}
	publish(key, 400)
	if err := refreshStore(context.Background(), e, root); err != nil || exists(at) {
		t.Error("what the store gave up is still offered", err)
	}
}

func TestWithStores(t *testing.T) {
	c := storeConf{Stores: []storeEntry{{ID: "a", Name: "A"}, {ID: "b", Name: "B"}}, Origins: map[string]string{"mine": "a", "two": "b"}}
	list := []api.App{
		{ID: "mempool", Version: "3", Shipped: true}, {ID: "mine", Version: "1.0", Installed: true},
		{ID: "hand", Version: "1.0", Installed: true}, {ID: "two", Version: "1.0", Installed: true},
	}
	got := map[string]api.App{}
	for _, a := range withStores(list, c, func(storeEntry) []api.App {
		return []api.App{{ID: "mempool", Version: "9"}, {ID: "mine", Version: "1.1"}, {ID: "hand", Version: "2.0"}, {ID: "two", Version: "2.0"}, {ID: "new", Version: "1"}}
	}) {
		got[a.ID] = a
	}
	if a := got["mempool"]; a.Version != "3" || a.Store != "" {
		t.Errorf("a store took over an app of the image: %+v", a)
	}
	if a := got["mine"]; a.Version != "1.0" || a.Update != "1.1" || a.Store != "a" {
		t.Errorf("%+v", a)
	}
	if a := got["hand"]; a.Update != "" || a.Store != "" {
		t.Errorf("a store changes what was added by hand: %+v", a)
	}
	if a := got["two"]; a.Store != "b" {
		t.Errorf("%+v", a)
	}
	if a := got["new"]; a.Store != "a" || !a.Shipped || len(got) != 5 {
		t.Errorf("%+v", a)
	}
}
