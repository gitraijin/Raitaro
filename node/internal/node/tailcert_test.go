package node

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"math/big"
	"testing"
	"time"
)

func TestTailnetCert(t *testing.T) {
	const status = `{"BackendState":"Running","CertDomains":["node.tail1.ts.net"],"Self":{"DNSName":"node.tail1.ts.net."}}`
	for in, want := range map[string]string{
		status: "node.tail1.ts.net",
		`{"BackendState":"Running","CertDomains":null,"Self":{"DNSName":"node.tail1.ts.net."}}`: "", // not switched on
		`{"BackendState":"NeedsLogin"}`: "",
		"nonsense":                      "",
	} {
		if got := certName([]byte(in)); got != want {
			t.Errorf("%s: %q", in, got)
		}
	}

	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), DNSNames: []string{"node.tail1.ts.net"}, NotAfter: time.Now().Add(time.Hour)}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := x509.MarshalPKCS8PrivateKey(key)
	both := append(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: raw})...)
	cli := func(_ context.Context, args ...string) ([]byte, error) {
		if args[0] == "status" {
			return []byte(status), nil
		}
		return both, nil
	}
	c, err := fetchTailnetCert(context.Background(), cli)
	if err != nil || c == nil {
		t.Fatal(c, err)
	}
	tailnetCert.Store(c)
	defer tailnetCert.Store(nil)
	for name, want := range map[string]bool{"node.tail1.ts.net": true, "NODE.tail1.ts.net": true, "other.tail1.ts.net": false, "10.0.0.5": false, "": false} {
		if got := TailnetCert(&tls.ClientHelloInfo{ServerName: name}) != nil; got != want {
			t.Errorf("%q: %v", name, got)
		}
	}
	none := func(context.Context, ...string) ([]byte, error) { return nil, errors.New("no container") }
	if c, err := fetchTailnetCert(context.Background(), none); c != nil || err != nil {
		t.Error("without Tailscale:", c, err)
	}
}
