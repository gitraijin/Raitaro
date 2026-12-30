package node

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"slices"
	"strconv"
	"sync"
	"time"
)

// The gate: lnd reaches the outside only through raitarod, and nothing it sends
// leaves before a majority has confirmed this machine as the active one, with
// the confirmation started *after* lnd wrote it.
//
// Why not a lease with a time limit: a virtual machine that was frozen does not
// know that time has passed. When it continues, a lease that looks fresh to it
// is long out of date, and lnd could reconnect to its peers with an old channel
// state; the test saw a peer close a channel because of that. Rounds do not
// depend on a clock: whatever was written before the freeze needs a round that
// starts after it, and that round asks the others.
//
//   - Peers: lnd uses a SOCKS proxy for every connection (lnd.conf tor.socks).
//   - Transactions: lnd talks to bitcoind through raitarod, which holds back
//     sendrawtransaction and submitpackage the same way.
//   - The firewall lets lnd reach nothing else outside loopback (nftables.conf).

const (
	gateSocks = "127.0.0.1:9049"
	gateRPC   = "127.0.0.1:8331"
	gateIn    = ":9735"          // peers dial in here
	lndIn     = "127.0.0.1:9736" // lnd's loopback listener; raitarod bridges to it
)

type gate struct {
	mu      sync.Mutex
	cond    *sync.Cond
	started uint64 // number of the last round begun
	passed  uint64 // last round that said yes
	failed  uint64 // last round that said no or could not decide
	wakeup  chan struct{}
	conns   map[net.Conn]struct{}
}

func newGate() *gate {
	g := &gate{wakeup: make(chan struct{}, 1), conns: map[net.Conn]struct{}{}}
	g.cond = sync.NewCond(&g.mu)
	return g
}

// begin starts a round and returns its number.
func (g *gate) begin() uint64 {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.started++
	return g.started
}

// end records a round's answer. A no closes every connection at once.
func (g *gate) end(round uint64, yes bool) {
	g.mu.Lock()
	if yes {
		g.passed = max(g.passed, round)
	} else {
		g.failed = max(g.failed, round)
	}
	var drop []net.Conn
	if !yes {
		for c := range g.conns {
			drop = append(drop, c)
		}
		clear(g.conns)
	}
	g.cond.Broadcast()
	g.mu.Unlock()
	for _, c := range drop {
		c.Close()
	}
}

// pass waits for a round that begins after this call, and reports its answer.
func (g *gate) pass(ctx context.Context) bool {
	g.mu.Lock()
	need := g.started + 1
	g.mu.Unlock()
	select {
	case g.wakeup <- struct{}{}:
	default:
	}
	stop := context.AfterFunc(ctx, func() { g.mu.Lock(); g.cond.Broadcast(); g.mu.Unlock() })
	defer stop()
	g.mu.Lock()
	defer g.mu.Unlock()
	for g.passed < need && g.failed < need && ctx.Err() == nil {
		g.cond.Wait()
	}
	return g.passed >= need && g.failed < need
}

func (g *gate) track(c net.Conn) {
	g.mu.Lock()
	g.conns[c] = struct{}{}
	g.mu.Unlock()
}

func (g *gate) untrack(c net.Conn) {
	g.mu.Lock()
	delete(g.conns, c)
	g.mu.Unlock()
}

// relayBuffer caps what waits per connection: when it is full, lnd is not
// read from any more until the batch has left.
const relayBuffer = 1 << 20 // 1 MB

// relayOut copies what lnd sends to the peer. What arrives while a round is
// in flight is collected and leaves together after the next round, so many
// small writes cost few rounds instead of one each. The rule does not
// change: no byte leaves before a round that began after it was read. That
// is what keeps a machine that was frozen quiet.
func (g *gate) relayOut(ctx context.Context, dst io.Writer, src io.Reader) error {
	q := newRelayQueue(relayBuffer)
	defer q.close(nil) // wakes a reader that waits for room
	go func() {
		chunk := make([]byte, 64<<10)
		for {
			n, err := src.Read(chunk)
			if n > 0 {
				q.put(ctx, chunk[:n])
			}
			if err != nil {
				q.close(err)
				return
			}
		}
	}()
	for {
		// Everything the queue holds was read before this call, so the round
		// that pass waits for begins after every one of those reads.
		blob, err := q.take(ctx)
		if err != nil {
			return err
		}
		if !g.pass(ctx) {
			return errors.New("not active")
		}
		if _, werr := dst.Write(blob); werr != nil {
			return werr
		}
	}
}

// relayQueue collects what lnd sends between two rounds.
type relayQueue struct {
	mu     sync.Mutex
	cond   *sync.Cond
	buf    []byte
	limit  int
	closed bool
	rerr   error
}

func newRelayQueue(limit int) *relayQueue {
	q := &relayQueue{limit: limit}
	q.cond = sync.NewCond(&q.mu)
	return q
}

// put appends what was read. When the queue is full it waits, so that lnd is
// not read from any more; an ending ctx or a close wakes it.
func (q *relayQueue) put(ctx context.Context, p []byte) {
	q.mu.Lock()
	defer q.mu.Unlock()
	stop := context.AfterFunc(ctx, func() { q.mu.Lock(); q.cond.Broadcast(); q.mu.Unlock() })
	defer stop()
	for !q.closed && ctx.Err() == nil && len(q.buf)+len(p) > q.limit {
		q.cond.Wait()
	}
	if q.closed || ctx.Err() != nil {
		return
	}
	q.buf = append(q.buf, p...)
	q.cond.Broadcast()
}

// take returns everything that waits. When nothing waits and the reader is
// done, it returns the reader's error.
func (q *relayQueue) take(ctx context.Context) ([]byte, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	stop := context.AfterFunc(ctx, func() { q.mu.Lock(); q.cond.Broadcast(); q.mu.Unlock() })
	defer stop()
	for len(q.buf) == 0 && !q.closed && ctx.Err() == nil {
		q.cond.Wait()
	}
	switch {
	case len(q.buf) > 0:
		out := q.buf
		q.buf = nil
		return out, nil
	case ctx.Err() != nil:
		return nil, ctx.Err()
	default:
		return nil, q.rerr
	}
}

func (q *relayQueue) close(err error) {
	q.mu.Lock()
	if !q.closed {
		q.closed, q.rerr = true, err
	}
	q.cond.Broadcast()
	q.mu.Unlock()
}

// serveIn takes peer connections on :9735. A peer that dials in is bridged to
// lnd's loopback listener, and the gate watches lnd's side of every such
// connection exactly like the SOCKS traffic: nothing leaves before a round
// that began after it was written, and a "no" closes it.
func (n *Node) serveIn(ctx context.Context) error {
	l, err := net.Listen("tcp", gateIn)
	if err != nil {
		return err
	}
	context.AfterFunc(ctx, func() { l.Close() })
	for {
		c, err := l.Accept()
		if err != nil {
			return err
		}
		go func() {
			if err := n.inConn(ctx, c); err != nil && !errors.Is(err, net.ErrClosed) {
				log.Printf("gate: incoming: %v", err)
			}
		}()
	}
}

func (n *Node) inConn(ctx context.Context, c net.Conn) error {
	defer c.Close()
	// A connection that opens is sending too.
	if !n.gate.pass(ctx) {
		return nil
	}
	lc, err := net.Dial("tcp", lndIn)
	if err != nil {
		return err // lnd does not run here; the peer tries elsewhere
	}
	defer lc.Close()
	n.gate.track(c)
	defer n.gate.untrack(c)
	done := make(chan struct{}, 2)
	go func() { io.Copy(lc, c); lc.Close(); done <- struct{}{} }()             // peer to lnd: free
	go func() { n.gate.relayOut(ctx, c, lc); c.Close(); done <- struct{}{} }() // lnd to peer: gated
	<-done
	return nil
}

// serveSocks is a SOCKS5 proxy for lnd. With upstream (Tor) it hands every
// connection on, with the same login lnd sent (Tor uses it to keep circuits
// apart); without upstream (regtest) it connects directly.
func (n *Node) serveSocks(ctx context.Context, upstream func() string) error {
	l, err := net.Listen("tcp", gateSocks)
	if err != nil {
		return err
	}
	context.AfterFunc(ctx, func() { l.Close() })
	for {
		c, err := l.Accept()
		if err != nil {
			return err
		}
		go func() {
			if err := n.socksConn(ctx, c, upstream()); err != nil && !errors.Is(err, net.ErrClosed) {
				log.Printf("gate: %v", err)
			}
		}()
	}
}

func (n *Node) socksConn(ctx context.Context, c net.Conn, upstream string) error {
	defer c.Close()
	c.SetDeadline(time.Now().Add(30 * time.Second))
	r := bufio.NewReader(c)
	user, pass, target, err := socksHandshake(r, c)
	if err != nil {
		return err
	}
	// Opening a connection is sending too.
	if !n.gate.pass(ctx) {
		c.Write([]byte{5, 2, 0, 1, 0, 0, 0, 0, 0, 0}) // not allowed
		return nil
	}
	var out net.Conn
	d := net.Dialer{Timeout: 60 * time.Second}
	if upstream == "" {
		out, err = d.DialContext(ctx, "tcp", target)
	} else {
		out, err = socksDial(ctx, upstream, user, pass, target)
	}
	if err != nil {
		c.Write([]byte{5, 5, 0, 1, 0, 0, 0, 0, 0, 0})
		return nil
	}
	defer out.Close()
	if _, err := c.Write([]byte{5, 0, 0, 1, 0, 0, 0, 0, 0, 0}); err != nil {
		return err
	}
	c.SetDeadline(time.Time{})
	n.gate.track(out)
	defer n.gate.untrack(out)
	done := make(chan struct{}, 2)
	go func() { io.Copy(c, out); c.Close(); done <- struct{}{} }()                // peer to lnd: free
	go func() { n.gate.relayOut(ctx, out, r); out.Close(); done <- struct{}{} }() // lnd to peer: gated
	<-done
	return nil
}

func socksHandshake(r *bufio.Reader, w io.Writer) (user, pass, target string, err error) {
	var hdr [2]byte
	if _, err = io.ReadFull(r, hdr[:]); err != nil || hdr[0] != 5 {
		return "", "", "", errors.New("not SOCKS5")
	}
	methods := make([]byte, hdr[1])
	if _, err = io.ReadFull(r, methods); err != nil {
		return
	}
	switch {
	case slices.Contains(methods, 2):
		w.Write([]byte{5, 2})
		var v [2]byte
		if _, err = io.ReadFull(r, v[:]); err != nil {
			return
		}
		u := make([]byte, v[1])
		io.ReadFull(r, u)
		var pl [1]byte
		io.ReadFull(r, pl[:])
		p := make([]byte, pl[0])
		if _, err = io.ReadFull(r, p); err != nil {
			return
		}
		user, pass = string(u), string(p)
		w.Write([]byte{1, 0})
	case slices.Contains(methods, 0):
		w.Write([]byte{5, 0})
	default:
		w.Write([]byte{5, 0xff})
		return "", "", "", errors.New("no usable SOCKS method")
	}
	var req [4]byte
	if _, err = io.ReadFull(r, req[:]); err != nil || req[1] != 1 {
		return "", "", "", errors.New("only CONNECT is supported")
	}
	var host string
	switch req[3] {
	case 1:
		b := make([]byte, 4)
		io.ReadFull(r, b)
		host = net.IP(b).String()
	case 4:
		b := make([]byte, 16)
		io.ReadFull(r, b)
		host = net.IP(b).String()
	case 3:
		var l [1]byte
		io.ReadFull(r, l[:])
		b := make([]byte, l[0])
		io.ReadFull(r, b)
		host = string(b)
	default:
		return "", "", "", errors.New("unknown address type")
	}
	var port [2]byte
	if _, err = io.ReadFull(r, port[:]); err != nil {
		return
	}
	return user, pass, net.JoinHostPort(host, strconv.Itoa(int(binary.BigEndian.Uint16(port[:])))), nil
}

// socksDial opens a connection through another SOCKS5 proxy.
func socksDial(ctx context.Context, proxy, user, pass, target string) (net.Conn, error) {
	c, err := (&net.Dialer{Timeout: 10 * time.Second}).DialContext(ctx, "tcp", proxy)
	if err != nil {
		return nil, err
	}
	c.SetDeadline(time.Now().Add(2 * time.Minute))
	fail := func(e error) (net.Conn, error) { c.Close(); return nil, e }
	method := byte(0)
	if user != "" {
		method = 2
	}
	c.Write([]byte{5, 1, method})
	var resp [2]byte
	if _, err := io.ReadFull(c, resp[:]); err != nil || resp[1] != method {
		return fail(errors.New("proxy refused"))
	}
	if method == 2 {
		b := append([]byte{1, byte(len(user))}, user...)
		b = append(append(b, byte(len(pass))), pass...)
		c.Write(b)
		if _, err := io.ReadFull(c, resp[:]); err != nil || resp[1] != 0 {
			return fail(errors.New("proxy login refused"))
		}
	}
	host, port, err := net.SplitHostPort(target)
	if err != nil {
		return fail(err)
	}
	p, _ := strconv.Atoi(port)
	b := append([]byte{5, 1, 0, 3, byte(len(host))}, host...)
	c.Write(binary.BigEndian.AppendUint16(b, uint16(p)))
	var rep [4]byte
	if _, err := io.ReadFull(c, rep[:]); err != nil || rep[1] != 0 {
		return fail(fmt.Errorf("proxy could not connect to %s", target))
	}
	skip := map[byte]int{1: 4 + 2, 4: 16 + 2}[rep[3]]
	if rep[3] == 3 {
		var l [1]byte
		io.ReadFull(c, l[:])
		skip = int(l[0]) + 2
	}
	if _, err := io.ReadFull(c, make([]byte, skip)); err != nil {
		return fail(err)
	}
	c.SetDeadline(time.Time{})
	return c, nil
}

// Methods that put a transaction on the network.
var broadcasts = []string{"sendrawtransaction", "submitpackage"}

// serveRPC passes lnd's calls to bitcoind and holds back broadcasts until a pass.
func (n *Node) serveRPC(ctx context.Context) error {
	l, err := net.Listen("tcp", gateRPC)
	if err != nil {
		return err
	}
	tr := &http.Transport{MaxIdleConnsPerHost: 16}
	s := &http.Server{ReadHeaderTimeout: 10 * time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(io.LimitReader(r.Body, 64<<20))
		if err != nil {
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		if sendsTx(body) && !n.gate.pass(r.Context()) {
			http.Error(w, "this machine is not active", http.StatusServiceUnavailable)
			return
		}
		req, err := http.NewRequestWithContext(r.Context(), r.Method, "http://127.0.0.1:8332"+r.URL.Path, bytes.NewReader(body))
		if err != nil {
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		req.Header = r.Header.Clone()
		res, err := tr.RoundTrip(req)
		if err != nil {
			http.Error(w, "bitcoind is not answering", http.StatusBadGateway)
			return
		}
		defer res.Body.Close()
		for k, v := range res.Header {
			w.Header()[k] = v
		}
		if res.StatusCode != http.StatusOK { // errors are short
			b, _ := io.ReadAll(io.LimitReader(res.Body, 1<<20))
			b = missingBlock(b)
			w.Header().Set("Content-Length", strconv.Itoa(len(b)))
			w.WriteHeader(res.StatusCode)
			w.Write(b)
			return
		}
		w.WriteHeader(res.StatusCode)
		io.Copy(w, res.Body)
	})}
	context.AfterFunc(ctx, func() { s.Close() })
	return s.Serve(l)
}

// missingBlock: after a start from a UTXO snapshot bitcoind never had the
// blocks before it and says so in other words than for pruned ones. lnd
// (btcwallet's isBlockPrunedErr) gets a block from other nodes only if it
// reads exactly the second text; with the first it refuses the channel and
// ends up without a map of the network.
func missingBlock(answer []byte) []byte {
	return bytes.Replace(answer, []byte("Block not available (not fully downloaded)"), []byte("Block not available (pruned data)"), 1)
}

func sendsTx(body []byte) bool {
	var one struct{ Method string }
	var many []struct{ Method string }
	if json.Unmarshal(body, &many) == nil {
		for _, m := range many {
			if slices.Contains(broadcasts, m.Method) {
				return true
			}
		}
		return false
	}
	// Anything that cannot be read is treated as a broadcast.
	return json.Unmarshal(body, &one) != nil || slices.Contains(broadcasts, one.Method)
}
