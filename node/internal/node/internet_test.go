package node

import (
	"bufio"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"testing"
)

func TestPublicAddr(t *testing.T) {
	own := []netip.Prefix{netip.MustParsePrefix("93.184.216.0/24")}
	for a, want := range map[string]bool{
		"1.1.1.1": true, "8.8.8.8": true, "93.184.216.5": false, "10.0.0.1": false, "192.168.1.1": false, "172.16.3.4": false,
		"127.0.0.1": false, "100.76.1.1": false, "169.254.169.254": false, "0.0.0.0": false, "224.0.0.1": false, "255.255.255.255": false,
		"::1": false, "fd00::1": false, "2606:4700:4700::1111": false, "::ffff:10.0.0.1": false, "::ffff:1.1.1.1": true,
	} {
		if got := publicAddr(netip.MustParseAddr(a), own); got != want {
			t.Errorf("%s: %v", a, got)
		}
	}
}

func TestCheckAllow(t *testing.T) {
	got, err := checkAllow("http://10.0.0.5:8000/v1, srv.lan:11434 https://llm.lan srv.lan:11434")
	if want := []string{"10.0.0.5:8000", "srv.lan:11434", "llm.lan:443"}; err != nil || !slices.Equal(got, want) {
		t.Errorf("%v %v", got, err)
	}
	if got, err := checkAllow("  "); err != nil || got == nil || len(got) != 0 {
		t.Errorf("empty: %v %v", got, err)
	}
	for _, bad := range []string{"10.0.0.5", "srv:0", "srv:99999", "localhost:80", "127.0.0.1:8332", "a\nb:80", "x_y:80", "[::1]:80"} {
		if got, err := checkAllow(bad); err == nil {
			t.Errorf("%q taken as %v", bad, got)
		}
	}
}

// Everything here is on loopback, which stays closed even when allowed.
func TestOfferInternet(t *testing.T) {
	inside := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, "secret") }))
	defer inside.Close()
	at := strings.TrimPrefix(inside.URL, "http://")
	proxy := httptest.NewServer(offerInternet(t.Context(), func() []string { return []string{at} }))
	defer proxy.Close()
	u, _ := url.Parse(proxy.URL)
	c := &http.Client{Transport: &http.Transport{Proxy: http.ProxyURL(u)}}
	// Go's client never sends loopback through a proxy by environment, but it does by ProxyURL.
	res, err := c.Get(inside.URL)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(res.Body)
	if res.StatusCode != http.StatusForbidden || strings.Contains(string(body), "secret") {
		t.Errorf("plain: %d %s", res.StatusCode, body)
	}
	conn, err := net.Dial("tcp", u.Host)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	fmt.Fprintf(conn, "CONNECT %s HTTP/1.1\r\nHost: %s\r\n\r\n", at, at)
	if res, err = http.ReadResponse(bufio.NewReader(conn), nil); err != nil || res.StatusCode != http.StatusForbidden {
		t.Errorf("connect: %v %v", res, err)
	}
	if res, err = http.Get(proxy.URL + "/"); err != nil || res.StatusCode != http.StatusBadRequest {
		t.Errorf("no proxy request: %v %v", res, err)
	}
}
