package main

// raitaro connect: lndconnect links for wallets such as Raijin Wallet, over
// the tailnet and over Tor, as the old host install printed them. One link
// per line, "tailnet: ..." and "tor:     ...", so a script can pick one:
//   ssh raitaro 'sudo raitaro connect' | grep '^tailnet:' | cut -d' ' -f2- | qrencode -t ansiutf8

import (
	"encoding/base64"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

const (
	lndDir          = "/data/lnd"
	lndRestOnionDir = "/var/lib/tor/lnd-rest"
)

var macaroonNameRe = regexp.MustCompile(`^[a-z][a-z0-9_-]*$`)

func connect(args []string) error {
	name, host, err := connectArgs(args)
	if err != nil {
		return err
	}
	if !macaroonNameRe.MatchString(name) {
		return fmt.Errorf("no such macaroon: %s (admin, invoice, readonly)", name)
	}
	if os.Geteuid() != 0 {
		return errors.New("run as root: sudo raitaro connect")
	}
	macs, _ := filepath.Glob(filepath.Join(lndDir, "data/chain/bitcoin/*", name+".macaroon"))
	if len(macs) != 1 {
		return fmt.Errorf("no %s macaroon: is the wallet there? (admin, invoice, readonly)", name)
	}
	mac, err := os.ReadFile(macs[0])
	if err != nil {
		return err
	}
	certPEM, err := os.ReadFile(filepath.Join(lndDir, "tls.cert"))
	if err != nil {
		return err
	}
	tailnet := interfaceIPv4("tailscale0")
	if host != "" {
		tailnet = host
	}
	onion, _ := os.ReadFile(filepath.Join(lndRestOnionDir, "hostname"))
	for _, l := range connectLines(mac, certPEM, tailnet, strings.TrimSpace(string(onion))) {
		fmt.Println(l)
	}
	fmt.Fprintf(os.Stderr, "LND REST for wallets, %s macaroon", name)
	if name == "admin" {
		fmt.Fprint(os.Stderr, " -- full access, keep it secret; 'raitaro connect invoice' only receives")
	}
	fmt.Fprintln(os.Stderr)
	if tailnet != "" {
		fmt.Fprintln(os.Stderr, "The tailnet link needs lnd REST open to the tailnet: sudo raitaro use lnd-rest tailnet")
	}
	return nil
}

// connectArgs reads "[--host ADDR] [MACAROON]". --host puts another address
// in the tailnet link: the node's address in another tailnet it is shared
// into (Tailscale gives a shared machine a new address where its own is
// taken there).
func connectArgs(args []string) (name, host string, err error) {
	name = "admin"
	seen := false
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "--host" || a == "-host":
			if i+1 >= len(args) {
				return "", "", errors.New("--host needs an address")
			}
			i++
			host = args[i]
		case strings.HasPrefix(a, "--host="):
			host = strings.TrimPrefix(a, "--host=")
		case strings.HasPrefix(a, "-"):
			return "", "", fmt.Errorf("unknown option %s (raitaro connect [--host ADDR] [admin|invoice|readonly])", a)
		case seen:
			return "", "", errors.New("one macaroon only (admin, invoice, readonly)")
		default:
			name, seen = a, true
		}
	}
	if host != "" && !validHost(host) {
		return "", "", fmt.Errorf("--host %q is no IP address or host name", host)
	}
	return name, host, nil
}

var hostNameRe = regexp.MustCompile(`^([a-zA-Z0-9]([a-zA-Z0-9-]{0,61}[a-zA-Z0-9])?\.)*[a-zA-Z0-9]([a-zA-Z0-9-]{0,61}[a-zA-Z0-9])?$`)

// validHost: an IPv4 address or a DNS name (IPv6 would need brackets in the
// URI, and no wallet here needs it).
func validHost(h string) bool {
	if ip := net.ParseIP(h); ip != nil {
		return ip.To4() != nil
	}
	return len(h) <= 253 && hostNameRe.MatchString(h)
}

// connectLines builds the lndconnect URIs: base64url without padding for the
// macaroon and for the certificate's DER (the PEM body). Tor has no use for
// the certificate pin of a self-signed certificate behind an onion address.
func connectLines(mac, certPEM []byte, tailnet, onion string) []string {
	b64 := base64.RawURLEncoding
	m := b64.EncodeToString(mac)
	var body strings.Builder
	for _, l := range strings.Split(string(certPEM), "\n") {
		if !strings.HasPrefix(l, "-----") {
			body.WriteString(strings.TrimSpace(l))
		}
	}
	der, _ := base64.StdEncoding.DecodeString(body.String())
	var lines []string
	if tailnet != "" {
		lines = append(lines, fmt.Sprintf("tailnet: lndconnect://%s:8080?cert=%s&macaroon=%s", tailnet, b64.EncodeToString(der), m))
	}
	if onion != "" {
		lines = append(lines, fmt.Sprintf("tor:     lndconnect://%s:8080?macaroon=%s", onion, m))
	}
	return lines
}

func interfaceIPv4(name string) string {
	ifc, err := net.InterfaceByName(name)
	if err != nil {
		return ""
	}
	addrs, _ := ifc.Addrs()
	for _, a := range addrs {
		if n, ok := a.(*net.IPNet); ok && n.IP.To4() != nil {
			return n.IP.String()
		}
	}
	return ""
}
