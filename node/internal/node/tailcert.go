package node

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os/exec"
	"strings"
	"sync/atomic"
	"time"
)

// The name Tailscale gives this machine (NAME.TAILNET.ts.net) can have a real
// certificate: tailscaled orders it at Let's Encrypt, if the tailnet has HTTPS
// certificates switched on. raitarod shows it to whoever asks for that name, on
// the desktop and in front of the apps with https; every other name and address
// keeps the certificate of the node. tailscaled keeps it and renews it in time.
var tailnetCert atomic.Pointer[tls.Certificate]

// TailnetCert is the certificate for this name, nil if it is not the one of Tailscale.
func TailnetCert(hello *tls.ClientHelloInfo) *tls.Certificate {
	c := tailnetCert.Load()
	if c == nil || !strings.HasSuffix(strings.ToLower(hello.ServerName), ".ts.net") || c.Leaf.VerifyHostname(hello.ServerName) != nil || time.Now().After(c.Leaf.NotAfter) {
		return nil
	}
	return c
}

func tailnetName() string {
	if c := tailnetCert.Load(); c != nil {
		return c.Leaf.DNSNames[0]
	}
	return ""
}

func tailscaleCLI(ctx context.Context, args ...string) ([]byte, error) {
	return exec.CommandContext(ctx, "docker", append([]string{"exec", "raitaro-tailscale-tailscale-1", "tailscale", "--socket=/tmp/tailscaled.sock"}, args...)...).Output()
}

// certName is the name to ask for: "" without Tailscale, or while its tailnet hands out no certificates.
func certName(status []byte) string {
	var s struct {
		BackendState string
		CertDomains  []string
		Self         struct{ DNSName string }
	}
	if json.Unmarshal(status, &s) != nil || s.BackendState != "Running" {
		return ""
	}
	name := strings.TrimSuffix(s.Self.DNSName, ".")
	for _, d := range s.CertDomains {
		if d == name && strings.HasSuffix(d, ".ts.net") {
			return d
		}
	}
	return ""
}

func fetchTailnetCert(ctx context.Context, cli func(context.Context, ...string) ([]byte, error)) (*tls.Certificate, error) {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Minute) // the first one has to be ordered
	defer cancel()
	status, err := cli(ctx, "status", "--json")
	if err != nil {
		return nil, nil // no Tailscale here
	}
	name := certName(status)
	if name == "" {
		return nil, nil
	}
	// Both to stdout: the key never lies in a file of ours.
	pem, err := cli(ctx, "cert", "--cert-file=-", "--key-file=-", name)
	if err != nil {
		var e *exec.ExitError
		if errors.As(err, &e) {
			err = errors.New(strings.TrimSpace(string(e.Stderr)))
		}
		return nil, fmt.Errorf("the certificate for %s: %w", name, err)
	}
	c, err := tls.X509KeyPair(pem, pem)
	if err != nil {
		return nil, fmt.Errorf("the certificate for %s: %w", name, err)
	}
	if len(c.Leaf.DNSNames) == 0 {
		return nil, fmt.Errorf("the certificate for %s names nobody", name)
	}
	return &c, c.Leaf.VerifyHostname(name)
}

func (n *Node) watchTailnetCert(ctx context.Context) {
	for last := ""; ; {
		c, err := fetchTailnetCert(ctx, tailscaleCLI)
		pause := 12 * time.Hour
		switch {
		case err != nil: // keep the old one; Let's Encrypt counts the tries
			pause = time.Hour
			if err.Error() != last {
				log.Print("tailscale: ", err)
			}
			last = err.Error()
		case c == nil:
			tailnetCert.Store(nil)
			pause = time.Minute
		default:
			tailnetCert.Store(c)
			last = ""
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(pause):
		}
	}
}
