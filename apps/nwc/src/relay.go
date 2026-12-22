package main

import (
	"context"
	"encoding/json"
	"log"
	"net"
	"net/http"
	"os"
	"slices"
	"sync"
	"time"

	"fiatjaf.com/nostr"
	"fiatjaf.com/nostr/nip42"
	"github.com/coder/websocket"
)

// The built-in relay carries only NWC traffic between the apps and this
// service: requests (23194) signed by an active connection, answers (23195)
// to them, and the service's info event (13194), which anyone may read.
// Many NWC clients never do NIP-42, so a login is offered but not required:
// a request's signature already proves which connection sent it, and answers
// (encrypted anyway) only go to subscriptions that name an active
// connection's key in "#p". Answers are kept two minutes for apps that
// subscribe late; nothing else is stored.

const (
	kindInfo     nostr.Kind = 13194
	kindRequest  nostr.Kind = 23194
	kindResponse nostr.Kind = 23195
	bufferFor               = 2 * time.Minute
	maxMessage              = 64 << 10
)

type Relay struct {
	url    string
	store  *Store
	handle func(nostr.Event) // requests go here
	pubkey nostr.PubKey      // the service

	mu     sync.Mutex
	conns  map[*rconn]struct{}
	info   *nostr.Event
	buffer []nostr.Event
}

type rconn struct {
	ip        string
	challenge string
	out       chan []byte

	mu      sync.Mutex
	pubkeys []nostr.PubKey // NIP-42
	claimed []nostr.PubKey // active connections named in "#p" of a subscription
	subs    map[string]sub
}

type sub struct {
	filters []nostr.Filter
	// limited: the filters themselves restrict what is seen (see claims).
	limited bool
}

func newRelay(url string, store *Store, service nostr.PubKey, handle func(nostr.Event)) *Relay {
	return &Relay{url: url, store: store, pubkey: service, handle: handle, conns: map[*rconn]struct{}{}}
}

func (r *Relay) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	if req.Header.Get("Upgrade") == "" {
		// NIP-11 for relay browsers, a word for humans.
		if req.Header.Get("Accept") == "application/nostr+json" {
			w.Header().Set("Content-Type", "application/nostr+json")
			json.NewEncoder(w).Encode(map[string]any{
				"name": "Raitaro NWC", "description": "Nostr Wallet Connect for this node only",
				"pubkey": r.pubkey.Hex(), "supported_nips": []int{11, 42, 47},
				"limitation": map[string]any{"auth_required": false, "restricted_writes": true},
			})
			return
		}
		w.Write([]byte("Raitaro NWC relay: connect with a Nostr Wallet Connect link.\n"))
		return
	}
	ws, err := websocket.Accept(w, req, &websocket.AcceptOptions{InsecureSkipVerify: true})
	if err != nil {
		return
	}
	ws.SetReadLimit(maxMessage)
	ip, _, _ := net.SplitHostPort(req.RemoteAddr)
	c := &rconn{ip: ip, challenge: randomHex(16), out: make(chan []byte, 64), subs: map[string]sub{}}
	r.mu.Lock()
	r.conns[c] = struct{}{}
	r.mu.Unlock()
	defer func() {
		r.mu.Lock()
		delete(r.conns, c)
		r.mu.Unlock()
		ws.CloseNow()
	}()
	ctx, cancel := context.WithCancel(req.Context())
	defer cancel()
	go func() {
		ping := time.NewTicker(30 * time.Second)
		defer ping.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case msg := <-c.out:
				wctx, wcancel := context.WithTimeout(ctx, 10*time.Second)
				err := ws.Write(wctx, websocket.MessageText, msg)
				wcancel()
				if err != nil {
					cancel()
					return
				}
			case <-ping.C:
				pctx, pcancel := context.WithTimeout(ctx, 10*time.Second)
				err := ws.Ping(pctx)
				pcancel()
				if err != nil {
					cancel()
					return
				}
			}
		}
	}()
	c.send("AUTH", c.challenge)
	for {
		_, data, err := ws.Read(ctx)
		if err != nil {
			return
		}
		r.message(c, data)
	}
}

func (c *rconn) send(v ...any) {
	b, _ := json.Marshal(v)
	if debug {
		log.Printf("relay > %s", truncate(string(b), 300))
	}
	select {
	case c.out <- b:
	default: // slow reader: drop
	}
}

func (c *rconn) authed() []nostr.PubKey {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.pubkeys)
}

// onlyInfo: every filter asks for the info event and nothing else.
func onlyInfo(fs []nostr.Filter) bool {
	for _, f := range fs {
		if len(f.Kinds) == 0 {
			return false
		}
		for _, k := range f.Kinds {
			if k != kindInfo {
				return false
			}
		}
	}
	return len(fs) > 0
}

func pTagged(ev nostr.Event, pks []nostr.PubKey) bool {
	for _, t := range ev.Tags {
		if len(t) >= 2 && t[0] == "p" {
			for _, pk := range pks {
				if t[1] == pk.Hex() {
					return true
				}
			}
		}
	}
	return false
}

// visible: what this connection may see of an event.
func (c *rconn) visible(ev nostr.Event) bool {
	if ev.Kind == kindInfo {
		return true
	}
	c.mu.Lock()
	keys := append(slices.Clone(c.pubkeys), c.claimed...)
	c.mu.Unlock()
	return pTagged(ev, keys)
}

// claims: the active connections a set of filters asks answers for, and
// whether every filter is limited: to such keys ("#p"), to the ids of
// requests ("#e", which only their sender knows), or to the info event.
func (r *Relay) claims(fs []nostr.Filter) ([]nostr.PubKey, bool) {
	var keys []nostr.PubKey
	for _, f := range fs {
		if onlyInfo([]nostr.Filter{f}) || len(f.Tags["e"]) > 0 {
			continue
		}
		ps := f.Tags["p"]
		if len(ps) == 0 {
			return nil, false
		}
		for _, p := range ps {
			pk, err := nostr.PubKeyFromHex(p)
			if err != nil || !r.store.isClient(pk) {
				return nil, false
			}
			keys = append(keys, pk)
		}
	}
	return keys, true
}

var debug = os.Getenv("NWC_DEBUG") != ""

func (r *Relay) message(c *rconn, data []byte) {
	if debug {
		log.Printf("relay < %s", truncate(string(data), 300))
	}
	var msg []json.RawMessage
	if json.Unmarshal(data, &msg) != nil || len(msg) < 2 {
		c.send("NOTICE", "invalid message")
		return
	}
	var typ string
	json.Unmarshal(msg[0], &typ)
	switch typ {
	case "AUTH":
		var ev nostr.Event
		if json.Unmarshal(msg[1], &ev) != nil {
			c.send("NOTICE", "invalid auth event")
			return
		}
		id := ev.ID.Hex()
		if !ev.CheckID() || !ev.VerifySignature() {
			c.send("OK", id, false, "invalid: bad signature")
			return
		}
		pk, err := nip42.ValidateAuthEvent(ev, c.challenge, r.url)
		if err != nil {
			c.send("OK", id, false, "invalid: "+err.Error())
			return
		}
		if !r.store.isClient(pk) {
			log.Printf("relay: %s: auth by unknown key %s refused", c.ip, pk.Hex()[:12])
			c.send("OK", id, false, "restricted: not a connection of this wallet")
			return
		}
		c.mu.Lock()
		if !slices.Contains(c.pubkeys, pk) {
			c.pubkeys = append(c.pubkeys, pk)
		}
		c.mu.Unlock()
		c.send("OK", id, true, "")

	case "REQ":
		var subID string
		json.Unmarshal(msg[1], &subID)
		var filters []nostr.Filter
		for _, raw := range msg[2:] {
			var f nostr.Filter
			if json.Unmarshal(raw, &f) != nil {
				c.send("CLOSED", subID, "invalid: bad filter")
				return
			}
			filters = append(filters, f)
		}
		keys, limited := r.claims(filters)
		if len(c.authed()) == 0 && !limited {
			c.send("CLOSED", subID, "auth-required: name your connection key in #p or authenticate")
			return
		}
		c.mu.Lock()
		for _, k := range keys {
			if !slices.Contains(c.claimed, k) {
				c.claimed = append(c.claimed, k)
			}
		}
		if _, ok := c.subs[subID]; !ok && len(c.subs) >= 16 {
			c.mu.Unlock()
			c.send("CLOSED", subID, "error: too many subscriptions")
			return
		}
		c.subs[subID] = sub{filters, limited}
		c.mu.Unlock()
		r.mu.Lock()
		var replay []nostr.Event
		if r.info != nil {
			replay = append(replay, *r.info)
		}
		replay = append(replay, r.buffer...)
		r.mu.Unlock()
		for _, ev := range replay {
			if (limited || c.visible(ev)) && matchesAny(filters, ev) {
				c.send("EVENT", subID, ev)
			}
		}
		c.send("EOSE", subID)

	case "CLOSE":
		var sub string
		json.Unmarshal(msg[1], &sub)
		c.mu.Lock()
		delete(c.subs, sub)
		c.mu.Unlock()

	case "EVENT":
		var ev nostr.Event
		if json.Unmarshal(msg[1], &ev) != nil {
			c.send("NOTICE", "invalid event")
			return
		}
		// The signature (checked in event) proves the sender; it must be a connection.
		if !r.store.isClient(ev.PubKey) {
			c.send("OK", ev.ID.Hex(), false, "restricted: not a connection of this wallet")
			return
		}
		r.event(c, ev)

	default:
		c.send("NOTICE", "unsupported: "+typ)
	}
}

func matchesAny(fs []nostr.Filter, ev nostr.Event) bool {
	for _, f := range fs {
		if f.Matches(ev) {
			return true
		}
	}
	return false
}

func (r *Relay) event(c *rconn, ev nostr.Event) {
	id := ev.ID.Hex()
	switch {
	case ev.Kind != kindRequest:
		c.send("OK", id, false, "blocked: only wallet requests (kind 23194)")
	case !ev.CheckID() || !ev.VerifySignature():
		c.send("OK", id, false, "invalid: bad signature")
	case !pTagged(ev, []nostr.PubKey{r.pubkey}):
		c.send("OK", id, false, "blocked: not addressed to this wallet")
	default:
		c.send("OK", id, true, "")
		go r.handle(ev)
	}
}

// publish sends an event of the service to every connection that may see it.
func (r *Relay) publish(ev nostr.Event) {
	r.mu.Lock()
	if ev.Kind == kindInfo {
		e := ev
		r.info = &e
	} else {
		cutoff := nostr.Timestamp(time.Now().Add(-bufferFor).Unix())
		kept := r.buffer[:0]
		for _, e := range r.buffer {
			if e.CreatedAt >= cutoff {
				kept = append(kept, e)
			}
		}
		r.buffer = append(kept, ev)
	}
	conns := make([]*rconn, 0, len(r.conns))
	for c := range r.conns {
		conns = append(conns, c)
	}
	r.mu.Unlock()
	for _, c := range conns {
		visible := c.visible(ev)
		c.mu.Lock()
		var subs []string
		for id, sb := range c.subs {
			if matchesAny(sb.filters, ev) && (sb.limited || visible) {
				subs = append(subs, id)
			}
		}
		c.mu.Unlock()
		for _, s := range subs {
			c.send("EVENT", s, ev)
		}
	}
}

// drop disconnects the sessions of a revoked connection.
func (r *Relay) drop(pk nostr.PubKey) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for c := range r.conns {
		c.mu.Lock()
		gone := func(p nostr.PubKey) bool { return p == pk }
		c.pubkeys = slices.DeleteFunc(c.pubkeys, gone)
		c.claimed = slices.DeleteFunc(c.claimed, gone)
		c.mu.Unlock()
	}
}

func truncate(s string, n int) string {
	if len(s) > n {
		return s[:n] + "…"
	}
	return s
}
