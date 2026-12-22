package server

// Port 443 is shared: a TLS connection whose ClientHello names a host an app
// asked for (node.SNIRoutes, the app.yml "sni:" line) goes unopened to that
// app's port on loopback; everything else is the node's web app. The app
// keeps its own certificate (Let's Encrypt for thunderhub.raijinhub.com), so
// https://thunderhub.raijinhub.com works without ":8443" again.

import (
	"bytes"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"raitaro/internal/node"
)

// sniListener hands the connections that stay to the web app to Accept and
// forwards the others itself.
type sniListener struct {
	net.Listener
	routes func() []node.SNIRoute
	zone   func(c net.Conn) string
	conns  chan net.Conn
	done   chan struct{}
	once   sync.Once
}

func newSNIListener(l net.Listener, routes func() []node.SNIRoute) *sniListener {
	s := &sniListener{Listener: l, routes: routes, zone: connZone,
		conns: make(chan net.Conn), done: make(chan struct{})}
	go s.loop()
	return s
}

func (s *sniListener) loop() {
	for {
		c, err := s.Listener.Accept()
		if err != nil {
			var ne net.Error
			if errors.As(err, &ne) && ne.Timeout() {
				time.Sleep(50 * time.Millisecond)
				continue
			}
			s.Close()
			return
		}
		go s.sort(c)
	}
}

// sort reads the ClientHello and decides where the connection goes.
func (s *sniListener) sort(c net.Conn) {
	c.SetReadDeadline(time.Now().Add(10 * time.Second))
	host, hello := peekSNI(c)
	c.SetReadDeadline(time.Time{})
	if r, ok := s.route(host); ok && slices.Contains(r.Access, s.zone(c)) {
		forward(c, hello, r.Port)
		return
	}
	select {
	case s.conns <- &prefixConn{Conn: c, r: io.MultiReader(bytes.NewReader(hello), c)}:
	case <-s.done:
		c.Close()
	}
}

func (s *sniListener) route(host string) (node.SNIRoute, bool) {
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	if host == "" {
		return node.SNIRoute{}, false
	}
	for _, r := range s.routes() {
		if r.Host == host {
			return r, true
		}
	}
	return node.SNIRoute{}, false
}

func (s *sniListener) Accept() (net.Conn, error) {
	select {
	case c := <-s.conns:
		return c, nil
	case <-s.done:
		return nil, net.ErrClosed
	}
}

func (s *sniListener) Close() error {
	s.once.Do(func() { close(s.done) })
	return s.Listener.Close()
}

// cachedSNIRoutes reads the apps' routes at most every 30 seconds: an app
// installed or removed is picked up without a restart.
func cachedSNIRoutes() func() []node.SNIRoute {
	var mu sync.Mutex
	var routes []node.SNIRoute
	var at time.Time
	return func() []node.SNIRoute {
		mu.Lock()
		defer mu.Unlock()
		if time.Since(at) > 30*time.Second {
			routes, at = node.SNIRoutes(), time.Now()
		}
		return routes
	}
}

// prefixConn replays the bytes read for the ClientHello.
type prefixConn struct {
	net.Conn
	r io.Reader
}

func (p *prefixConn) Read(b []byte) (int, error) { return p.r.Read(b) }

var errHelloRead = errors.New("hello read")

// peekSNI reads a ClientHello through a handshake that stops right after it,
// and returns the server name and every byte it read.
func peekSNI(c net.Conn) (string, []byte) {
	var buf bytes.Buffer
	var name string
	tls.Server(readOnlyConn{Conn: c, r: io.TeeReader(c, &buf)}, &tls.Config{
		GetConfigForClient: func(h *tls.ClientHelloInfo) (*tls.Config, error) {
			name = h.ServerName
			return nil, errHelloRead
		},
	}).Handshake()
	return name, buf.Bytes()
}

// readOnlyConn lets the stopped handshake write nothing (no alert).
type readOnlyConn struct {
	net.Conn
	r io.Reader
}

func (c readOnlyConn) Read(b []byte) (int, error)  { return c.r.Read(b) }
func (c readOnlyConn) Write(b []byte) (int, error) { return 0, io.ErrClosedPipe }

// forward copies the connection both ways to 127.0.0.1:port.
func forward(c net.Conn, hello []byte, port int) {
	defer c.Close()
	up, err := net.DialTimeout("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)), 5*time.Second)
	if err != nil {
		return
	}
	defer up.Close()
	if _, err := up.Write(hello); err != nil {
		return
	}
	done := make(chan struct{}, 2)
	pipe := func(dst, src net.Conn) {
		io.Copy(dst, src)
		if t, ok := dst.(*net.TCPConn); ok {
			t.CloseWrite()
		}
		done <- struct{}{}
	}
	go pipe(up, c)
	go pipe(c, up)
	<-done
	<-done
}

var (
	tailnet4 = netip.MustParsePrefix("100.64.0.0/10")
	tailnet6 = netip.MustParsePrefix("fd7a:115c:a1e0::/48")
	private  = []netip.Prefix{
		netip.MustParsePrefix("10.0.0.0/8"), netip.MustParsePrefix("172.16.0.0/12"),
		netip.MustParsePrefix("192.168.0.0/16"), netip.MustParsePrefix("169.254.0.0/16"),
		netip.MustParsePrefix("fe80::/10"), netip.MustParsePrefix("fc00::/7"),
	}
)

// connZone is the firewall's zone of a connection (node/firewall.go), as far
// as its addresses tell it. tailnet: to an address of a tailnet interface
// from a tailnet address -- a LAN machine faking a tailnet source gets its
// answers sent into the tailnet, so its handshake never completes. lan: from
// a private address to an address of no tailnet or cluster interface. Tor
// arrives over loopback: no zone.
func connZone(c net.Conn) string {
	local, ok1 := addrOf(c.LocalAddr())
	remote, ok2 := addrOf(c.RemoteAddr())
	if !ok1 || !ok2 || remote.IsLoopback() {
		return ""
	}
	onTailnet := ifaceHas(local, "tailscale0")
	if onTailnet {
		if tailnet4.Contains(remote) || tailnet6.Contains(remote) {
			return "tailnet"
		}
		return ""
	}
	if ifaceHas(local, "wg-raitaro") {
		return ""
	}
	for _, p := range private {
		if p.Contains(remote) {
			return "lan"
		}
	}
	if tailnet4.Contains(remote) {
		return "lan" // 100.64/10 is in the firewall's private4 set too
	}
	return ""
}

func addrOf(a net.Addr) (netip.Addr, bool) {
	t, ok := a.(*net.TCPAddr)
	if !ok {
		return netip.Addr{}, false
	}
	ip, ok := netip.AddrFromSlice(t.IP)
	return ip.Unmap(), ok
}

func ifaceHas(ip netip.Addr, name string) bool {
	ifc, err := net.InterfaceByName(name)
	if err != nil {
		return false
	}
	addrs, _ := ifc.Addrs()
	for _, a := range addrs {
		if n, ok := a.(*net.IPNet); ok {
			if x, ok := netip.AddrFromSlice(n.IP); ok && x.Unmap() == ip {
				return true
			}
		}
	}
	return false
}
