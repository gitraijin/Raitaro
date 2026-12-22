package node

import (
	"bytes"
	"net"
	"testing"
	"time"
)

// query for example.com, type A.
var testQuery = []byte("\x12\x34\x01\x00\x00\x01\x00\x00\x00\x00\x00\x00\x07example\x03com\x00\x00\x01\x00\x01")

func TestResolver(t *testing.T) {
	long, dials := false, 0
	r := &resolver{dial: func() (net.Conn, error) {
		dials++
		near, far := net.Pipe()
		go func() {
			defer far.Close()
			for {
				q, err := readDNS(far)
				if err != nil {
					return
				}
				a := append([]byte{}, q...)
				a[2] |= 0x80
				if long {
					a = append(a, make([]byte, 600)...)
				}
				if writeDNS(far, a) != nil {
					return
				}
			}
		}()
		return near, nil
	}}
	r.init()
	udp, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer udp.Close()
	go r.serveUDP(udp)
	ask := func() []byte {
		c, err := net.Dial("udp4", udp.LocalAddr().String())
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		c.SetDeadline(time.Now().Add(5 * time.Second))
		c.Write([]byte("short"))
		c.Write(testQuery)
		buf := make([]byte, 4096)
		n, err := c.Read(buf)
		if err != nil {
			t.Fatal(err)
		}
		return buf[:n]
	}
	if a := ask(); len(a) != len(testQuery) || a[2]&0x80 == 0 || a[2]&2 != 0 {
		t.Errorf("%x", a)
	}
	long = true
	if a := ask(); len(a) != len(testQuery) || a[2]&0x82 != 0x82 || !bytes.Equal(a[12:], testQuery[12:]) {
		t.Errorf("not marked as cut off: %x", a)
	}
	if dials != 1 {
		t.Errorf("%d connections for two questions", dials)
	}
	tcp, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer tcp.Close()
	go r.serveTCP(tcp)
	c, err := net.Dial("tcp4", tcp.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	c.SetDeadline(time.Now().Add(5 * time.Second))
	writeDNS(c, testQuery)
	if a, err := readDNS(c); err != nil || len(a) != len(testQuery)+600 {
		t.Errorf("over TCP: %d %v", len(a), err)
	}
	for _, bad := range [][]byte{append(testQuery[:12:12], 0xc0, 0x0c), append(testQuery[:12:12], 63)} {
		if n := questionEnd(append([]byte{}, bad...)); n != 12 {
			t.Errorf("%x: %d", bad, n)
		}
	}
}
