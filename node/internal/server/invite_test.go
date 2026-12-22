package server

import (
	"context"
	"crypto/sha256"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"raitaro/internal/node"
)

func TestInvite(t *testing.T) {
	now := time.Now()
	i := &invites{now: func() time.Time { return now }}
	cert := []byte("certificate")
	code := i.create("10.0.0.5", cert).Code
	addr, token, fp, err := parseInvite(" " + code + "\n")
	want := sha256.Sum256(cert)
	if err != nil || addr != "10.0.0.5" || string(fp) != string(want[:16]) {
		t.Fatal(addr, fp, err)
	}
	if i.take("") || i.take("wrong") || !i.take(token) || i.take(token) {
		t.Error("a token must work exactly once")
	}
	_, token, _, _ = parseInvite(i.create("10.0.0.5", cert).Code)
	now = now.Add(inviteLife + time.Second)
	if i.take(token) {
		t.Error("old invitation accepted")
	}
	for _, bad := range []string{"", "10.0.0.5", "example.com/" + strings.SplitN(code, "/", 2)[1], code + "/x"} {
		if _, _, _, err := parseInvite(bad); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
}

func TestJoinChecksCertificateFirst(t *testing.T) {
	asked := false
	s := httptest.NewUnstartedServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { asked = true }))
	s.StartTLS()
	defer s.Close()
	// Same dial, wrong fingerprint: the request with the token must never be sent.
	old := joinPort
	joinPort = s.URL[strings.LastIndex(s.URL, ":")+1:]
	defer func() { joinPort = old }()
	if _, err := sendJoin(context.Background(), "127.0.0.1", make([]byte, 16), node.JoinRequest{Token: "secret"}); err == nil || asked {
		t.Error("talked to a machine with the wrong certificate", err)
	}
}
