package server

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"raitaro/internal/node"
)

func testAuth(t *testing.T) (*auth, *time.Time) {
	a, err := newAuth(t.TempDir() + "/sessions.json")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	a.now = func() time.Time { return now }
	return a, &now
}

func TestPairing(t *testing.T) {
	a, now := testAuth(t)
	const sender = "192.0.2.10:5678"
	code := a.pairing(false).Code
	if _, err := a.pair("WRONG", sender, ""); err == nil {
		t.Fatal("wrong code accepted")
	}
	if _, err := a.pair(code, sender, ""); err == nil {
		t.Fatal("second attempt within a second accepted")
	}
	*now = now.Add(time.Second)
	token, err := a.pair(strings.ToLower(code[:4]+"-"+code[4:]), sender, "")
	if err != nil || !a.valid(token) {
		t.Fatal("right code refused", err)
	}
	*now = now.Add(time.Second)
	if _, err := a.pair(code, sender, ""); err == nil {
		t.Fatal("code worked twice")
	}
	if _, err := a.pair("", sender, ""); err == nil {
		t.Fatal("empty code accepted")
	}
	b, err := newAuth(a.path)
	if err != nil || !b.valid(token) {
		t.Fatal("session lost after a restart", err)
	}
	*now = now.Add(sessionLife)
	if a.valid(token) {
		t.Fatal("session never ends")
	}
}

func TestCodeExpires(t *testing.T) {
	a, now := testAuth(t)
	const sender = "192.0.2.10:5678"
	code := a.pairing(false).Code
	if a.pairing(false).Code != code || a.pairing(true).Code == code {
		t.Fatal("code reuse")
	}
	code = a.pairing(false).Code
	*now = now.Add(codeLife + time.Second)
	if _, err := a.pair(code, sender, ""); err == nil {
		t.Fatal("old code accepted")
	}
}

func TestWebNeedsPairing(t *testing.T) {
	a, _ := testAuth(t)
	s := &Server{node: &node.Node{}, auth: a, waits: &waits{list: map[string]*waiting{}}}
	s.routes(true) // every pattern registers once on the local socket too
	web := s.routes(false)
	get := func(method, path, cookieValue, origin string) int {
		r := httptest.NewRequest(method, "https://node"+path, strings.NewReader("{}"))
		if cookieValue != "" {
			r.AddCookie(&http.Cookie{Name: cookie, Value: cookieValue})
		}
		if origin != "" {
			r.Header.Set("Origin", origin)
		}
		w := httptest.NewRecorder()
		web.ServeHTTP(w, r)
		return w.Code
	}
	for _, c := range [][2]string{{"GET", "/api/v1/status"}, {"POST", "/api/v1/setup"}, {"POST", "/api/v1/wallet/seed"},
		{"POST", "/api/v1/wallet/confirm"}, {"GET", "/api/v1/logs/lnd"}, {"POST", "/api/v1/power"}, {"GET", "/api/v1/terminal/open"}, {"POST", "/api/v1/signin/password"}} {
		if code := get(c[0], c[1], "", ""); code != http.StatusUnauthorized {
			t.Errorf("%v without session: %d", c, code)
		}
	}
	// Console-only actions do not exist on the web side.
	for _, c := range [][2]string{{"POST", "/api/v1/pairing"}, {"POST", "/api/v1/ssh-key"}, {"DELETE", "/api/v1/sessions"}} {
		if code := get(c[0], c[1], "", ""); code != http.StatusNotFound && code != http.StatusMethodNotAllowed {
			t.Errorf("%v reachable from the web: %d", c, code)
		}
	}
	token, err := a.pair(a.pairing(false).Code, "192.0.2.10:5678", "")
	if err != nil {
		t.Fatal(err)
	}
	if code := get("GET", "/api/v1/status", token, ""); code != http.StatusOK {
		t.Errorf("status with session: %d", code)
	}
	// A session is not enough for these: they want a confirmation.
	clear(a.strong)
	for _, path := range []string{"/api/v1/power", "/api/v1/signin/totp/new", "/api/v1/signin/signers"} {
		r := httptest.NewRequest("POST", "https://node"+path, strings.NewReader(`{"action":"reboot","name":"x"}`))
		r.AddCookie(&http.Cookie{Name: cookie, Value: token})
		w := httptest.NewRecorder()
		web.ServeHTTP(w, r)
		if !strings.Contains(w.Body.String(), errConfirm.Error()) {
			t.Errorf("%s without a confirmation: %s", path, w.Body)
		}
	}
	if code := get("GET", "/api/v1/terminal/open", token, ""); code != http.StatusForbidden {
		t.Errorf("terminal without a confirmation: %d", code)
	}
	if code := get("POST", "/api/v1/setup", token, "https://evil.example"); code != http.StatusForbidden {
		t.Errorf("cross-origin request: %d", code)
	}
}

// One sender that hammers with wrong codes must not block the others.
func TestPairingOneSenderCannotBlock(t *testing.T) {
	a, _ := testAuth(t)
	code := a.pairing(false).Code
	for range 50 {
		a.pair("WRONG", "192.0.2.10:1", "")
	}
	if _, err := a.pair(code, "192.0.2.11:1", ""); err != nil {
		t.Fatal("the quiet sender is blocked by the busy one:", err)
	}
}

// Everybody together: at most ten attempts per second.
func TestPairingTogetherLimit(t *testing.T) {
	a, now := testAuth(t)
	code := a.pairing(false).Code
	// Ten different senders reach the code check within one second (a wrong
	// code gives errCode, the rate limit gives errTooMany).
	for i := range 10 {
		if _, err := a.pair("WRONG", fmt.Sprintf("192.0.2.%d:1", i), ""); !errors.Is(err, errCode) {
			t.Fatalf("sender %d in the first second: %v", i, err)
		}
	}
	if _, err := a.pair(code, "192.0.2.99:1", ""); !errors.Is(err, errTooMany) {
		t.Fatal("the eleventh attempt of one second was not limited:", err)
	}
	*now = now.Add(time.Second)
	if _, err := a.pair(code, "192.0.2.99:1", ""); err != nil {
		t.Fatal("the next second did not help:", err)
	}
}

// IPv6: one /64 counts as one sender.
func TestPairingIPv6(t *testing.T) {
	a, _ := testAuth(t)
	code := a.pairing(false).Code
	if _, err := a.pair("WRONG", "[2001:db8:1:2::10]:443", ""); !errors.Is(err, errCode) {
		t.Fatal("first attempt from the /64:", err)
	}
	if _, err := a.pair(code, "[2001:db8:1:2::99]:443", ""); !errors.Is(err, errTooMany) {
		t.Fatal("another address of the same /64 got a fresh limit:", err)
	}
	if _, err := a.pair(code, "[2001:db8:1:3::10]:443", ""); err != nil {
		t.Fatal("a different /64 was blocked:", err)
	}
}

// The sender table stays small: old entries fall out, and a table that
// somehow grew is cut back.
func TestSenderTableStaysSmall(t *testing.T) {
	a, now := testAuth(t)
	a.pairing(false)
	for i := range 30 {
		a.pair("WRONG", fmt.Sprintf("10.0.0.%d:1", i+1), "")
		*now = now.Add(time.Second)
	}
	if len(a.senders) > maxTogether {
		t.Fatal("the sender table grew to", len(a.senders))
	}
	for i := range maxSenders + 100 {
		a.senders[fmt.Sprintf("10.%d.%d.1:1", i/256, i%256)] = a.now().Add(time.Hour)
	}
	a.trim(a.now())
	if len(a.senders) > maxSenders {
		t.Fatal("the table kept", len(a.senders), "entries")
	}
}
