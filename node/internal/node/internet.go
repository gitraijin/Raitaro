package node

// The way to the internet for added apps that need "internet": an HTTP proxy
// on the gateway of the app's network (packages.go). It leads to public
// addresses only. The LAN, the tailnet and this machine stay closed, apart from
// the addresses the user has allowed the app, like a language model of their own.

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httputil"
	"net/netip"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

var notPublic = func() []netip.Prefix {
	var out []netip.Prefix
	for _, s := range []string{"0.0.0.0/8", "100.64.0.0/10", "192.0.0.0/24", "192.0.2.0/24", "192.88.99.0/24", "198.18.0.0/15", "198.51.100.0/24", "203.0.113.0/24", "240.0.0.0/4"} {
		out = append(out, netip.MustParsePrefix(s))
	}
	return out
}()

// publicAddr: only IPv4. The machines of a home network have public IPv6
// addresses, which nothing tells apart from the internet.
func publicAddr(a netip.Addr, own []netip.Prefix) bool {
	a = a.Unmap()
	in := func(p netip.Prefix) bool { return p.Contains(a) }
	return a.Is4() && !a.IsPrivate() && !a.IsLoopback() && !a.IsLinkLocalUnicast() && !a.IsMulticast() &&
		!slices.ContainsFunc(notPublic, in) && !slices.ContainsFunc(own, in)
}

// ownNetworks are the networks this machine is in: on a rented server these
// are public addresses, too.
func ownNetworks() []netip.Prefix {
	var out []netip.Prefix
	addrs, _ := net.InterfaceAddrs()
	for _, a := range addrs {
		if p, err := netip.ParsePrefix(a.String()); err == nil {
			out = append(out, p.Masked())
		}
	}
	return out
}

var allowHostRe = regexp.MustCompile(`^[a-z0-9]([a-z0-9.-]{0,251}[a-z0-9])?$`)

// checkAllow reads what the user typed: host:port, more of them with spaces or
// commas in between, or the URL of a server.
func checkAllow(text string) ([]string, error) {
	list := []string{}
	for _, f := range strings.FieldsFunc(strings.ToLower(text), func(r rune) bool { return r == ' ' || r == ',' }) {
		in, port := f, ""
		if rest, ok := strings.CutPrefix(f, "http://"); ok {
			f, port = rest, "80"
		} else if rest, ok := strings.CutPrefix(f, "https://"); ok {
			f, port = rest, "443"
		}
		f, _, _ = strings.Cut(f, "/")
		host := f
		if h, p, err := net.SplitHostPort(f); err == nil {
			host, port = h, p
		}
		n, err := strconv.Atoi(port)
		if !allowHostRe.MatchString(host) || err != nil || n < 1 || n > 65535 {
			return nil, fmt.Errorf("%q is no address with a port, like 192.168.1.20:8080", in)
		}
		if ip, err := netip.ParseAddr(host); host == "localhost" || err == nil && (ip.IsLoopback() || ip.IsUnspecified()) {
			return nil, errors.New("localhost would be this node; use the address of the other machine")
		}
		if a := net.JoinHostPort(host, strconv.Itoa(n)); !slices.Contains(list, a) {
			list = append(list, a)
		}
	}
	if len(list) > 8 {
		return nil, errors.New("at most 8 addresses")
	}
	return list, nil
}

func readAllow(conf, id string) []string {
	data, _ := os.ReadFile(filepath.Join(conf, id, "allow"))
	return append([]string{}, strings.Fields(string(data))...)
}

func setAllow(id string, list []string) error {
	if slices.Equal(readAllow(appConfigRoot, id), list) {
		return nil
	}
	path := filepath.Join(appConfigRoot, id, "allow")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	_, err := WriteFile(path, []byte(strings.Join(list, "\n")+"\n"), 0o600, 0, 0)
	return err
}

// proxyDial connects to host:port if the app may go there. It dials the address
// it has checked, not the name again.
func proxyDial(ctx context.Context, address string, allowed []string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	ips, err := net.DefaultResolver.LookupNetIP(ctx, "ip4", host)
	if err != nil {
		return nil, err
	}
	mine := slices.Contains(allowed, net.JoinHostPort(strings.ToLower(host), port))
	own := ownNetworks()
	err = errClosed
	for _, ip := range ips {
		ip = ip.Unmap()
		if !publicAddr(ip, own) && !(mine && !ip.IsLoopback() && !ip.IsUnspecified()) {
			continue
		}
		var c net.Conn
		if c, err = (&net.Dialer{Timeout: 10 * time.Second}).DialContext(ctx, "tcp4", net.JoinHostPort(ip.String(), port)); err == nil {
			return c, nil
		}
	}
	return nil, err
}

var errClosed = errors.New("Raitaro: this app may reach the internet, but not your own network. Allow the address in the settings of the app.")

func offerInternet(ctx context.Context, allowed func() []string) http.Handler {
	fail := func(w http.ResponseWriter, err error) {
		status := http.StatusBadGateway
		if errors.Is(err, errClosed) {
			status = http.StatusForbidden
		}
		http.Error(w, err.Error(), status)
	}
	plain := &httputil.ReverseProxy{
		Rewrite: func(*httputil.ProxyRequest) {}, // the request names its target
		Transport: &http.Transport{
			DialContext:         func(ctx context.Context, _, to string) (net.Conn, error) { return proxyDial(ctx, to, allowed()) },
			MaxIdleConnsPerHost: -1, // what is allowed can change: check every time
			DisableKeepAlives:   true,
		},
		FlushInterval: -1, // answers of a language model come word by word
		ErrorHandler:  func(w http.ResponseWriter, _ *http.Request, err error) { fail(w, err) },
		ErrorLog:      log.New(io.Discard, "", 0),
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodConnect {
			if r.URL.Scheme != "http" || r.URL.Host == "" {
				http.Error(w, "this is a proxy", http.StatusBadRequest)
				return
			}
			plain.ServeHTTP(w, r)
			return
		}
		out, err := proxyDial(r.Context(), r.Host, allowed())
		if err != nil {
			fail(w, err)
			return
		}
		defer out.Close()
		in, buffered, err := w.(http.Hijacker).Hijack()
		if err != nil {
			return
		}
		defer in.Close()
		// A hijacked connection outlives its server: end it with the app.
		defer context.AfterFunc(ctx, func() { in.Close(); out.Close() })()
		if _, err := io.WriteString(in, "HTTP/1.1 200 Connection established\r\n\r\n"); err != nil {
			return
		}
		go func() { io.Copy(out, buffered); out.(*net.TCPConn).CloseWrite() }()
		io.Copy(in, out)
	})
}
