package server

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"io"
	"math/big"
	"net"
	"net/http"
	"testing"
	"time"

	"raitaro/internal/node"
)

func testCert(t *testing.T, cn string) tls.Certificate {
	t.Helper()
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: cn},
		DNSNames: []string{cn}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour)}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}
}

// serve answers HTTPS with its name in the body.
func serve(t *testing.T, l net.Listener, name string) {
	cfg := &tls.Config{Certificates: []tls.Certificate{testCert(t, name)}}
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, name)
	}), TLSConfig: cfg}
	go srv.Serve(tls.NewListener(l, cfg))
	t.Cleanup(func() { srv.Close() })
}

func TestSNIListener(t *testing.T) {
	app, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	serve(t, app, "app.example.com")
	appPort := app.Addr().(*net.TCPAddr).Port

	front, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	zone := "tailnet"
	sl := newSNIListener(front, func() []node.SNIRoute {
		return []node.SNIRoute{{Host: "app.example.com", Port: appPort, Access: []string{"tailnet"}}}
	})
	sl.zone = func(net.Conn) string { return zone }
	serve(t, sl, "web")

	get := func(sni string) string {
		t.Helper()
		c := &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{
			TLSClientConfig: &tls.Config{InsecureSkipVerify: true, ServerName: sni},
			DialContext:     (&net.Dialer{}).DialContext, DisableKeepAlives: true}}
		resp, err := c.Get("https://" + front.Addr().String() + "/")
		if err != nil {
			t.Fatalf("%s: %v", sni, err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return string(b)
	}
	if got := get("app.example.com"); got != "app.example.com" {
		t.Errorf("routed name: got %q", got)
	}
	if got := get("APP.example.com"); got != "app.example.com" {
		t.Errorf("names are case-insensitive: got %q", got)
	}
	if got := get("other.example.com"); got != "web" {
		t.Errorf("other name: got %q", got)
	}
	zone = "lan"
	if got := get("app.example.com"); got != "web" {
		t.Errorf("from a zone the app is not open to: got %q", got)
	}
	// no SNI at all (an IP address): the web app
	zone = "tailnet"
	if got := get(""); got != "web" {
		t.Errorf("no name: got %q", got)
	}
	// not TLS: the web app's TLS layer sees the bytes and fails; no hang
	c, err := net.Dial("tcp", front.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	c.SetDeadline(time.Now().Add(5 * time.Second))
	io.WriteString(c, "GET / HTTP/1.0\r\n\r\n")
	b, _ := io.ReadAll(c)
	c.Close()
	if len(b) == 0 {
		t.Log("plain HTTP closed without answer (fine)")
	}
	sl.Close()
}

func TestConnZoneLoopback(t *testing.T) {
	l, _ := net.Listen("tcp", "127.0.0.1:0")
	defer l.Close()
	go func() { c, _ := net.Dial("tcp", l.Addr().String()); time.Sleep(100 * time.Millisecond); c.Close() }()
	c, err := l.Accept()
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if z := connZone(c); z != "" {
		t.Fatalf("loopback (Tor) must have no zone, got %q", z)
	}
}
