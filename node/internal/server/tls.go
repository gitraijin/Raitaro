package server

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"fmt"
	"math/big"
	"os"
	"strings"
	"time"

	"raitaro/internal/node"
)

// certificate loads the node's own certificate, or makes it. Browsers warn about
// it once; the console shows the fingerprint to compare.
func certificate(dir string) (tls.Certificate, string, error) {
	path := dir + "/web.pem"
	data, err := os.ReadFile(path)
	if err == nil {
		if c, err := tls.X509KeyPair(data, data); err == nil && time.Until(c.Leaf.NotAfter) > 30*24*time.Hour {
			return c, fingerprint(c.Leaf.Raw), nil
		}
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return tls.Certificate{}, "", err
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 127))
	if err != nil {
		return tls.Certificate{}, "", err
	}
	t := &x509.Certificate{
		SerialNumber: serial,
		Subject:      pkix.Name{CommonName: "Raitaro node"},
		DNSNames:     []string{"raitaro.local", "raitaro"},
		// A day back: a new machine's clock may be wrong. 825 days is Apple's limit.
		NotBefore:   time.Now().Add(-24 * time.Hour),
		NotAfter:    time.Now().Add(820 * 24 * time.Hour),
		KeyUsage:    x509.KeyUsageDigitalSignature,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, t, t, &key.PublicKey, key)
	if err != nil {
		return tls.Certificate{}, "", err
	}
	kb, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return tls.Certificate{}, "", err
	}
	data = append(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}),
		pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: kb})...)
	if _, err := node.WriteFile(path, data, 0o600, os.Getuid(), os.Getgid()); err != nil {
		return tls.Certificate{}, "", err
	}
	c, err := tls.X509KeyPair(data, data)
	return c, fingerprint(der), err
}

func fingerprint(der []byte) string {
	h := sha256.Sum256(der)
	return strings.ReplaceAll(fmt.Sprintf("% X", h[:]), " ", ":")
}
