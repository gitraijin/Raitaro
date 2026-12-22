package node

// Names for an added app that needs "dns" (Pi-hole): raitarod answers on the
// gateway of the app's network and asks a public resolver over TLS, so nobody
// on the way reads along. Not the resolver of this machine: that may be the
// router, which may be asking the app.

import (
	"crypto/tls"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"time"
)

var dnsUpstreams = []struct{ address, name string }{{"9.9.9.9:853", "dns.quad9.net"}, {"1.1.1.1:853", "cloudflare-dns.com"}, {"149.112.112.112:853", "dns.quad9.net"}}

// resolver keeps a few connections open: a TLS handshake for each question
// would be slow.
type resolver struct {
	idle chan net.Conn
	dial func() (net.Conn, error) // for the test
	busy chan struct{}
}

func (r *resolver) init() {
	r.idle, r.busy = make(chan net.Conn, 4), make(chan struct{}, 64)
	if r.dial == nil {
		r.dial = func() (net.Conn, error) {
			var errs []error
			for _, u := range dnsUpstreams {
				c, err := tls.DialWithDialer(&net.Dialer{Timeout: 3 * time.Second}, "tcp4", u.address, &tls.Config{ServerName: u.name, MinVersion: tls.VersionTLS12})
				if err == nil {
					return c, nil
				}
				errs = append(errs, err)
			}
			return nil, errors.Join(errs...)
		}
	}
}

func (r *resolver) ask(q []byte) ([]byte, error) {
	select {
	case c := <-r.idle: // the other side may have closed it meanwhile
		if a, err := exchange(c, q); err == nil {
			r.keep(c)
			return a, nil
		}
		c.Close()
	default:
	}
	c, err := r.dial()
	if err != nil {
		return nil, err
	}
	a, err := exchange(c, q)
	if err != nil {
		c.Close()
		return nil, err
	}
	r.keep(c)
	return a, nil
}

func (r *resolver) keep(c net.Conn) {
	select {
	case r.idle <- c:
	default:
		c.Close()
	}
}

func exchange(c net.Conn, q []byte) ([]byte, error) {
	c.SetDeadline(time.Now().Add(4 * time.Second))
	if err := writeDNS(c, q); err != nil {
		return nil, err
	}
	a, err := readDNS(c)
	if err == nil && (a[0] != q[0] || a[1] != q[1]) {
		err = errors.New("the answer to another question")
	}
	return a, err
}

// Over a stream each message has its length in front.
func writeDNS(w io.Writer, m []byte) error {
	_, err := w.Write(append(binary.BigEndian.AppendUint16(nil, uint16(len(m))), m...))
	return err
}

func readDNS(r io.Reader) ([]byte, error) {
	var n [2]byte
	if _, err := io.ReadFull(r, n[:]); err != nil {
		return nil, err
	}
	m := make([]byte, binary.BigEndian.Uint16(n[:]))
	if len(m) < 12 {
		return nil, errors.New("too short")
	}
	_, err := io.ReadFull(r, m)
	return m, err
}

func (r *resolver) serveUDP(l net.PacketConn) {
	buf := make([]byte, 4096)
	for {
		n, from, err := l.ReadFrom(buf)
		if err != nil {
			return
		}
		if n < 12 {
			continue
		}
		q := append([]byte{}, buf[:n]...)
		select {
		case r.busy <- struct{}{}:
		default:
			continue // too much at once; it will ask again
		}
		go func() {
			defer func() { <-r.busy }()
			a, err := r.ask(q)
			if err != nil {
				return
			}
			if len(a) > udpSize(q) {
				// Only the question, marked as cut off: it asks again over TCP.
				a = append([]byte{}, q...)
				a[2] = a[2]&0x79 | 0x82 // an answer, truncated
				a[3] = 0x80
				binary.BigEndian.PutUint16(a[10:], 0) // no EDNS record
				a = a[:questionEnd(a)]
			}
			l.WriteTo(a, from)
		}()
	}
}

// questionEnd is where the first question ends, or the header if it is broken.
func questionEnd(m []byte) int {
	i := 12
	for i < len(m) && m[i] != 0 {
		if m[i] > 63 {
			i = len(m)
			break
		}
		i += int(m[i]) + 1
	}
	if i+5 > len(m) {
		binary.BigEndian.PutUint16(m[4:], 0)
		return 12
	}
	return i + 5
}

// udpSize is how long an answer may be: 512 bytes, or 1232 with EDNS.
func udpSize(q []byte) int {
	if binary.BigEndian.Uint16(q[10:]) > 0 {
		return 1232
	}
	return 512
}

func (r *resolver) serveTCP(l net.Listener) {
	for {
		c, err := l.Accept()
		if err != nil {
			return
		}
		go func() {
			defer c.Close()
			for {
				c.SetDeadline(time.Now().Add(30 * time.Second))
				q, err := readDNS(c)
				if err != nil {
					return
				}
				a, err := r.ask(q)
				if err != nil || writeDNS(c, a) != nil {
					return
				}
			}
		}()
	}
}
