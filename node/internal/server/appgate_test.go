package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"raitaro/internal/node"
)

func gateFor(t *testing.T) (*Server, http.Handler, *string) {
	t.Helper()
	a, err := newAuth(filepath.Join(t.TempDir(), "signin.json"))
	if err != nil {
		t.Fatal(err)
	}
	s := &Server{node: &node.Node{}, auth: a, waits: &waits{list: map[string]*waiting{}}}
	level := ""
	app := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("the app")) })
	free := func(r *http.Request) bool { return strings.HasPrefix(r.URL.Path, "/api/") }
	return s, s.gatekeeper("vault", "Vault", func() string { return level }, free, app), &level
}

func TestAppGate(t *testing.T) {
	s, h, level := gateFor(t)
	get := func(path string, cookies ...*http.Cookie) *httptest.ResponseRecorder {
		r := httptest.NewRequest("GET", "https://node"+path, nil)
		r.Header.Set("Accept", "text/html")
		for _, c := range cookies {
			r.AddCookie(c)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	if w := get("/x"); w.Body.String() != "the app" {
		t.Fatal("without a gate everybody is let in")
	}
	*level = node.GateSession
	if w := get("/x?a=1"); w.Code != 302 || w.Header().Get("Location") != "/_gate/?to=%2Fx%3Fa%3D1" {
		t.Fatal(w.Code, w.Header())
	}
	if w := get("/api/x"); w.Code != 200 {
		t.Fatal("a free path is closed")
	}
	if w := get("/_gate/"); w.Code != 200 || !strings.Contains(w.Body.String(), "gate.js") {
		t.Fatal(w.Code, "no page at the gate")
	}
	for _, f := range []string{"lang.js", "lang/hr.js", "fonts/space-grotesk-vietnamese-400-normal.woff2"} {
		if w := get("/_gate/" + f); w.Code != 200 {
			t.Errorf("%s: %d", f, w.Code)
		}
	}
	if w := get("/_gate/desk.js"); w.Code != 404 {
		t.Fatal("the gate serves more than it needs")
	}
	token, _ := s.auth.open("test")
	mine := &http.Cookie{Name: cookie, Value: token}
	if w := get("/x", mine); w.Code != 200 {
		t.Fatal("signed in to the node, and not let in")
	}
	*level = node.GateAsk
	if w := get("/x", mine); w.Code != 302 {
		t.Fatal("an app that wants to ask was opened with the session of the node")
	}

	// Through the door, with the code of the console.
	r := httptest.NewRequest("POST", "https://node/_gate/api/v1/pair", strings.NewReader(`{"code":"`+s.auth.pairing(true).Code+`"}`))
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != 200 || len(w.Result().Cookies()) != 1 {
		t.Fatal(w.Code, w.Body)
	}
	key := w.Result().Cookies()[0]
	if key.Name != node.GateCookie+"vault" || !key.Secure || !key.HttpOnly {
		t.Fatal(key)
	}
	if w := get("/x", key); w.Code != 200 {
		t.Fatal("let in, and the door is closed")
	}
	if s.auth.valid(key.Value) || s.auth.confirmed(key.Value) == nil || s.auth.validFor("other", key.Value, time.Hour) {
		t.Fatal("the key of one app opens more")
	}
	now := time.Now().Add(askLife + time.Minute)
	s.auth.now = func() time.Time { return now }
	if w := get("/x", key); w.Code != 302 {
		t.Fatal("an approval lasts for ever")
	}

	// From another site nobody signs in.
	r = httptest.NewRequest("POST", "https://node/_gate/api/v1/pair", strings.NewReader(`{}`))
	r.Header.Set("Sec-Fetch-Site", "same-site")
	w = httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != 403 {
		t.Fatal(w.Code)
	}
	var out map[string]any
	r = httptest.NewRequest("POST", "https://node/save", nil)
	w = httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if json.Unmarshal(w.Body.Bytes(), &out); w.Code != 401 || out["error"] == nil {
		t.Fatal(w.Code, w.Body)
	}
}
