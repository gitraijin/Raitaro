package server

import (
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"raitaro/internal/node"
)

// What a browser may reach. The mux answers a POST it does not know with 405,
// because GET / serves the files.
func TestWebRoutes(t *testing.T) {
	a, err := newAuth(t.TempDir() + "/sessions.json")
	if err != nil {
		t.Fatal(err)
	}
	s := &Server{node: &node.Node{}, auth: a, inv: &invites{now: time.Now}}
	web, local := s.routes(false), s.routes(true)
	for path, want := range map[string]int{
		// only after pairing
		"/api/v1/apps/btcpay/install": 401, "/api/v1/cluster/switchover": 401, "/api/v1/cluster/vip": 401, "/api/v1/power": 401,
		// only on the machine itself: these hand out or take away the wallet
		"/api/v1/cluster/init": 405, "/api/v1/cluster/invite": 405, "/api/v1/cluster/remove": 405,
		"/api/v1/ssh-key": 405, "/api/v1/update": 405, "/api/v1/pairing": 405,
	} {
		w := httptest.NewRecorder()
		web.ServeHTTP(w, httptest.NewRequest("POST", path, strings.NewReader("{}")))
		if w.Code != want {
			t.Errorf("POST %s from a stranger: %d, want %d", path, w.Code, want)
		}
	}
	w := httptest.NewRecorder()
	web.ServeHTTP(w, httptest.NewRequest("GET", "/api/v1/apps", nil))
	if w.Code != 401 {
		t.Errorf("GET /apps from a stranger: %d", w.Code)
	}
	// The command line still has the two that moved.
	for _, path := range []string{"/api/v1/cluster/switchover", "/api/v1/cluster/vip"} {
		w := httptest.NewRecorder()
		local.ServeHTTP(w, httptest.NewRequest("POST", path, strings.NewReader("{}")))
		if w.Code != 400 || !strings.Contains(w.Body.String(), "not in a cluster") {
			t.Errorf("POST %s on the socket: %d %s", path, w.Code, w.Body)
		}
	}
}
