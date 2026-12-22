package node

import (
	"bufio"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"raitaro/internal/pack"
)

func TestGateFree(t *testing.T) {
	free := gateFree([]string{"/api/", "/identity/"})
	for path, want := range map[string]bool{"/api/sync": true, "/identity/connect/token": true, "/": false, "/admin": false, "/apix": false,
		"/api/../admin": false, "/api//admin": false, "/api/%2e%2e/admin": false, "/api/..%2fadmin": false, "/api/x/": true, "//api/": false} {
		r := httptest.NewRequest("GET", "http://x/", nil)
		u, err := r.URL.Parse("http://x" + path)
		if err != nil {
			t.Fatal(err)
		}
		// as it comes over the wire, not cleaned by Parse
		raw, _ := http.ReadRequest(bufRead("GET " + path + " HTTP/1.1\r\nHost: x\r\n\r\n"))
		if raw == nil {
			t.Fatal(u)
		}
		if got := free(raw); got != want {
			t.Errorf("%s: %v", path, got)
		}
	}
}

// An app must not see the session of the node, nor set it.
func TestAppProxyCookies(t *testing.T) {
	seen := ""
	app := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = r.Header.Get("Cookie")
		w.Header().Add("Set-Cookie", "mine=1; Path=/")
		w.Header().Add("Set-Cookie", SessionCookie+"=evil; Path=/; Secure")
	}))
	defer app.Close()
	r := httptest.NewRequest("GET", "https://node/", nil)
	r.Header.Set("Cookie", SessionCookie+"=secret; a=b; "+GateCookie+"vault=secret; c=d")
	w := httptest.NewRecorder()
	appProxy(strings.TrimPrefix(app.URL, "http://")).ServeHTTP(w, r)
	if seen != "a=b; c=d" {
		t.Errorf("the app saw %q", seen)
	}
	if got := w.Header().Values("Set-Cookie"); len(got) != 1 || !strings.HasPrefix(got[0], "mine=") {
		t.Errorf("the app set %q", got)
	}
}

func TestFront(t *testing.T) {
	for _, id := range []string{"uptime-kuma", "vaultwarden", "mempool", "files", "ollama", "nextcloud"} {
		p, err := pack.ReadDir("../../../store/" + id)
		if err != nil {
			t.Fatal(err)
		}
		if !p.Front() || p.HTTPS() == nil {
			t.Errorf("%s cannot have a gate", id)
		}
	}
}

func bufRead(s string) *bufio.Reader { return bufio.NewReader(strings.NewReader(s)) }
