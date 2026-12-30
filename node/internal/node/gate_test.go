package node

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"strings"
	"testing"
	"time"
)

// A round that began before pass was called must not count: that is what keeps
// a machine that was frozen quiet.
func TestGateNeedsANewRound(t *testing.T) {
	g := newGate()
	old := g.begin()
	got := make(chan bool)
	go func() { got <- g.pass(context.Background()) }()
	<-g.wakeup
	time.Sleep(20 * time.Millisecond)
	g.end(old, true)
	select {
	case <-got:
		t.Fatal("an old round let data through")
	case <-time.After(50 * time.Millisecond):
	}
	g.end(g.begin(), true)
	if !<-got {
		t.Fatal("a new round did not let data through")
	}
	go func() { got <- g.pass(context.Background()) }()
	<-g.wakeup
	g.end(g.begin(), false)
	if <-got {
		t.Fatal("a no let data through")
	}
}

func TestGateNoClosesConnections(t *testing.T) {
	g := newGate()
	a, b := net.Pipe()
	defer b.Close()
	g.track(a)
	g.end(g.begin(), false)
	if _, err := a.Write([]byte("x")); err == nil {
		t.Fatal("connection still open after a no")
	}
}

func TestRelayWaitsForEveryPiece(t *testing.T) {
	g := newGate()
	var out bytes.Buffer
	pr, pw := io.Pipe()
	done := make(chan error)
	go func() { done <- g.relayOut(context.Background(), &out, pr) }()
	go func() {
		for range 3 {
			<-g.wakeup
			g.end(g.begin(), true)
		}
	}()
	for _, s := range []string{"a", "b", "c"} {
		pw.Write([]byte(s))
		time.Sleep(10 * time.Millisecond)
	}
	go func() { <-g.wakeup; g.end(g.begin(), false) }()
	pw.Write([]byte("d"))
	if err := <-done; err == nil || out.String() != "abc" {
		t.Fatalf("%q %v", out.String(), err)
	}
}

// Many small writes leave together after few rounds. None of them leaves
// before a round that began after it was read, also when it is batched.
func TestRelayBatchesSmallWrites(t *testing.T) {
	g := newGate()
	var out bytes.Buffer
	pr, pw := io.Pipe()
	done := make(chan error, 1)
	inRound := make(chan uint64, 64)
	go func() { done <- g.relayOut(context.Background(), &out, pr) }()
	go func() {
		for {
			select {
			case <-g.wakeup:
				r := g.begin()
				select {
				case inRound <- r:
				default:
				}
				time.Sleep(40 * time.Millisecond) // a round needs time
				g.end(r, true)
			case <-time.After(2 * time.Second):
				return
			}
		}
	}()
	pw.Write([]byte("x"))
	<-inRound // the sender waits for a round that began after the write
	if out.Len() > 0 {
		t.Fatal("data left before a round began after it was read")
	}
	for range 29 {
		pw.Write([]byte("x"))
	}
	pw.Close()
	if err := <-done; err != nil && !errors.Is(err, io.EOF) {
		t.Fatal(err)
	}
	if out.String() != strings.Repeat("x", 30) {
		t.Fatalf("the relay lost or reordered data: %q", out.String())
	}
	if n := len(inRound); n > 5 {
		t.Fatalf("30 small writes needed %d rounds", n)
	}
}

// BenchmarkRelayOut measures what many small writes cost through the gate:
// the throughput and the number of rounds, at the latency a single node
// confirms with (a few milliseconds) and at the latency of a cluster round
// (tens of milliseconds, etcd and Patroni over WireGuard).
func BenchmarkRelayOut(b *testing.B) {
	const pieces, size = 1000, 100
	payload := bytes.Repeat([]byte("x"), size)
	for _, lat := range []struct {
		name string
		d    time.Duration
	}{{"single-node-2ms", 2 * time.Millisecond}, {"cluster-20ms", 20 * time.Millisecond}} {
		b.Run(lat.name, func(b *testing.B) {
			b.SetBytes(pieces * size)
			for b.Loop() {
				g := newGate()
				var out bytes.Buffer
				pr, pw := io.Pipe()
				done := make(chan error, 1)
				rounds := make(chan struct{}, pieces)
				go func() { done <- g.relayOut(context.Background(), &out, pr) }()
				go func() {
					for {
						select {
						case <-g.wakeup:
							r := g.begin()
							select {
							case rounds <- struct{}{}:
							default:
							}
							time.Sleep(lat.d)
							g.end(r, true)
						case <-time.After(2 * time.Second):
							return
						}
					}
				}()
				go func() {
					for range pieces {
						pw.Write(payload)
					}
					pw.Close()
				}()
				start := time.Now()
				if err := <-done; err != nil && !errors.Is(err, io.EOF) {
					b.Fatal(err)
				}
				elapsed := time.Since(start)
				b.ReportMetric(float64(len(rounds)), "rounds")
				b.Logf("%d pieces of %d B in %v: %.0f B/s, %d rounds", pieces, size,
					elapsed.Round(time.Millisecond), float64(pieces*size)/elapsed.Seconds(), len(rounds))
			}
		})
	}
}

// A peer that dials in is bridged through raitarod: the peer's bytes reach
// lnd without a round of their own, lnd's bytes leave only after a round
// that began after they were written, and a "no" closes the connection.
func TestInConnGoesThroughTheGate(t *testing.T) {
	g := newGate()
	n := &Node{gate: g}
	ll, err := net.Listen("tcp", lndIn)
	if err != nil {
		t.Fatal(err)
	}
	defer ll.Close()
	lndEnd := make(chan net.Conn, 1)
	go func() {
		if c, err := ll.Accept(); err == nil {
			lndEnd <- c
		}
	}()
	go func() {
		for {
			select {
			case <-g.wakeup:
				g.end(g.begin(), true)
			case <-time.After(2 * time.Second):
				return
			}
		}
	}()
	peer, bridge := net.Pipe()
	done := make(chan error, 1)
	go func() { done <- n.inConn(context.Background(), bridge) }()
	lnd := <-lndEnd // the bridge dialed lnd; this is the lnd end of it
	buf := make([]byte, 8)
	if _, err := peer.Write([]byte("ping")); err != nil {
		t.Fatal(err)
	}
	lnd.SetReadDeadline(time.Now().Add(2 * time.Second))
	if k, err := lnd.Read(buf); err != nil || string(buf[:k]) != "ping" {
		t.Fatalf("peer to lnd: %q %v", buf[:k], err)
	}
	go func() { lnd.Write([]byte("pong")) }()
	peer.SetReadDeadline(time.Now().Add(2 * time.Second))
	if k, err := peer.Read(buf); err != nil || string(buf[:k]) != "pong" {
		t.Fatalf("lnd to peer: %q %v", buf[:k], err)
	}
	g.end(g.begin(), false)
	<-done
	lnd.SetReadDeadline(time.Now().Add(2 * time.Second))
	if _, err := lnd.Read(buf); err == nil {
		t.Fatal("the lnd side is still open after a no")
	}
}

// lnd compares the whole message (btcwallet, chain/bitcoind_conn.go).
func TestMissingBlock(t *testing.T) {
	got := string(missingBlock([]byte(`{"result":null,"error":{"code":-1,"message":"Block not available (not fully downloaded)"},"id":1}`)))
	if got != `{"result":null,"error":{"code":-1,"message":"Block not available (pruned data)"},"id":1}` {
		t.Error(got)
	}
	other := `{"result":null,"error":{"code":-5,"message":"Block not found"},"id":1}`
	if got := string(missingBlock([]byte(other))); got != other {
		t.Error(got)
	}
}

func TestSendsTx(t *testing.T) {
	for body, want := range map[string]bool{
		`{"method":"getblockchaininfo"}`:                             false,
		`{"method":"sendrawtransaction","params":["00"]}`:            true,
		`[{"method":"getbestblockhash"},{"method":"submitpackage"}]`: true,
		`[{"method":"getbestblockhash"}]`:                            false,
		`not json`:                                                   true,
	} {
		if sendsTx([]byte(body)) != want {
			t.Errorf("%s: want %v", body, want)
		}
	}
}

func TestSocksHandshake(t *testing.T) {
	in := []byte{5, 2, 0, 2, 1, 1, 'u', 1, 'p', 5, 1, 0, 3, 4, 'h', 'o', 's', 't', 0x26, 0x07}
	var out bytes.Buffer
	user, pass, target, err := socksHandshake(bufio.NewReader(bytes.NewReader(in)), &out)
	if err != nil || user != "u" || pass != "p" || target != "host:9735" {
		t.Fatal(user, pass, target, err)
	}
}
