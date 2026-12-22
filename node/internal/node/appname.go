package node

// The name an app is reached by ("named: NWC_HOST" in the app.yml: the variable
// of its .env that holds it). NWC writes it into its links, ThunderHub's TLS
// front answers to it. Whoever wants a real certificate needs one; until then
// the setup of the app takes the address of the node.

import (
	"bytes"
	"context"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"

	"raitaro/internal/api"
)

func checkName(host string) (string, error) {
	host = strings.ToLower(strings.TrimSpace(host))
	if len(host) > 64 || !sniHostRe.MatchString(host) {
		return "", errors.New("that is no host name, like nwc.example.com")
	}
	return host, nil
}

func namePath(id string) string { return filepath.Join(appConfigRoot, id, "host") }

func setName(id, host string) error {
	if host == "" {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(namePath(id)), 0o700); err != nil {
		return err
	}
	_, err := WriteFile(namePath(id), []byte(host+"\n"), 0o600, 0, 0)
	return err
}

// renamed: the setup of the app has not seen its name yet. Without a chosen one
// it goes by the address, which changes when the node gets a cluster around it.
func renamed(id string) bool {
	dir := appsDir
	if isPackage(id) {
		dir = packagesDir
	}
	manifest, err := os.ReadFile(filepath.Join(dir, id, "app.yml"))
	if err != nil {
		return false
	}
	v := manifestValue(manifest, "named")
	if v == "" {
		return false
	}
	chosen, _ := os.ReadFile(namePath(id))
	address, _ := setupAddress.Load().(string)
	return newName(readEnv(filepath.Join(appConfigRoot, id, ".env"))[v], strings.TrimSpace(string(chosen)), address)
}

func newName(has, chosen, address string) bool {
	if chosen != "" {
		return has != chosen
	}
	return net.ParseIP(has) != nil && address != "" && has != address
}

// applyName runs the setup again if there is a new name.
func (n *Node) applyName(ctx context.Context, id string) error {
	if isPackage(id) {
		return n.setupPackage(id) // also: its devices may be others today
	}
	if !renamed(id) {
		return nil
	}
	return setupApp(ctx, id, false)
}

// appTLS says what certificate the app shows: nil if it has none.
func appTLS(file, host string) *api.AppTLS {
	data, err := os.ReadFile(file)
	if err != nil {
		return nil
	}
	block, _ := pem.Decode(data)
	if block == nil {
		return nil
	}
	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		return nil
	}
	return &api.AppTLS{Own: bytes.Equal(cert.RawIssuer, cert.RawSubject), Fits: cert.VerifyHostname(host) == nil, Until: cert.NotAfter.Unix()}
}

// setupAddress is the last nodeAddress, for the setup scripts.
var setupAddress atomic.Value

// nodeAddress is where the apps are found without a name.
func (n *Node) nodeAddress(ctx context.Context) string {
	if c := n.Cluster(); c != nil {
		ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		if vip, err := clusterVip(ctx, c); err != nil || vip != "" {
			return vip // "" if nobody can say right now
		}
	}
	if n.outside != "" {
		return n.outside
	}
	for _, a := range Addresses() {
		if ip := net.ParseIP(a); ip != nil && ip.To4() != nil {
			return a
		}
	}
	return ""
}

// loginLink is where the user lets this machine into the tailnet, "" once it is in.
func loginLink(ctx context.Context) string {
	if i, err := net.InterfaceByName(tailnetIfaces[0]); err == nil {
		addrs, _ := i.Addrs()
		for _, a := range addrs {
			if ip, _, err := net.ParseCIDR(a.String()); err == nil && ip.To4() != nil {
				return ""
			}
		}
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	out, _ := exec.CommandContext(ctx, "docker", "exec", "raitaro-tailscale-tailscale-1", "tailscale", "--socket=/tmp/tailscaled.sock", "status", "--json").Output()
	var s struct{ BackendState, AuthURL string }
	if json.Unmarshal(out, &s) != nil || s.BackendState != "NeedsLogin" || !strings.HasPrefix(s.AuthURL, "https://") {
		return ""
	}
	return s.AuthURL
}
