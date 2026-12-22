package main

import (
	"encoding/base64"
	"strings"
	"testing"
)

func TestConnectLines(t *testing.T) {
	der := []byte{0x30, 0x82, 0xff, 0xfe, 0x01}
	pem := "-----BEGIN CERTIFICATE-----\n" + base64.StdEncoding.EncodeToString(der) + "\n-----END CERTIFICATE-----\n"
	mac := []byte{0x02, 0x01, 0xfb, 0xff}
	l := connectLines(mac, []byte(pem), "100.64.0.12", "abc.onion")
	if len(l) != 2 {
		t.Fatal(l)
	}
	want := "tailnet: lndconnect://100.64.0.12:8080?cert=" + base64.RawURLEncoding.EncodeToString(der) + "&macaroon=AgH7_w"
	if l[0] != want || !strings.HasPrefix(l[1], "tor:     lndconnect://abc.onion:8080?macaroon=AgH7_w") {
		t.Errorf("%q", l)
	}
	q := l[0][strings.Index(l[0], "?"):]
	if strings.ContainsAny(strings.NewReplacer("?cert=", "", "&macaroon=", "").Replace(q), "+/=") {
		t.Error("not base64url without padding")
	}
	if len(connectLines(mac, []byte(pem), "", "")) != 0 {
		t.Error("no links without addresses")
	}
}

func TestConnectArgs(t *testing.T) {
	cases := []struct {
		args       []string
		name, host string
		bad        bool
	}{
		{nil, "admin", "", false},
		{[]string{"invoice"}, "invoice", "", false},
		{[]string{"--host", "100.64.0.88"}, "admin", "100.64.0.88", false},
		{[]string{"readonly", "--host=node.example.ts.net"}, "readonly", "node.example.ts.net", false},
		{[]string{"--host"}, "", "", true},
		{[]string{"--host", "a b"}, "", "", true},
		{[]string{"--host", "fd7a::1"}, "", "", true},
		{[]string{"--host", "x/../y"}, "", "", true},
		{[]string{"--port", "1"}, "", "", true},
		{[]string{"admin", "invoice"}, "", "", true},
	}
	for _, c := range cases {
		name, host, err := connectArgs(c.args)
		if c.bad {
			if err == nil {
				t.Errorf("%q: want an error", c.args)
			}
			continue
		}
		if err != nil || name != c.name || host != c.host {
			t.Errorf("%q: got %q %q %v", c.args, name, host, err)
		}
	}
}
