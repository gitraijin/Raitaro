package server

// Signing in with a Nostr signer app (Kinko, Amber, ...). The app is paired once
// with a QR code (NIP-46, nostrconnect). To sign in, the node sends it a request
// that says what for and from where; whoever holds the phone approves it. The
// requests are those of Kinko Gate (its PROTOCOL.md), so that Kinko shows them
// as a login. They travel encrypted over a relay; the relay sees that this node
// and that app talk, not what about.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"fiatjaf.com/nostr"
	"fiatjaf.com/nostr/nip19"
	"fiatjaf.com/nostr/nip44"

	"raitaro/internal/api"
)

const (
	approvalKind = 21027 // never signed by an app without asking
	remoteKind   = 24133 // NIP-46
	approveIn    = 2 * time.Minute
	pairIn       = 5 * time.Minute
	maxWaiting   = 8
)

var defaultRelays = []string{"wss://nos.lol", "wss://relay.primal.net"}

func init() { nostr.InfoLogger.SetOutput(io.Discard) } // it notes every message

var errDenied = errors.New("it was denied in the signer app")

// link is a paired signer app.
type link struct {
	Name   string   `json:"name"`
	User   string   `json:"user"`   // whose approval counts
	Signer string   `json:"signer"` // who answers
	Secret string   `json:"secret"` // the node's key for this pairing
	Relays []string `json:"relays"`
}

func (l link) npub() string {
	pk, err := nostr.PubKeyFromHex(l.User)
	if err != nil {
		return ""
	}
	return nip19.EncodeNpub(pk)
}

func (w ways) relays() []string {
	if len(w.Relays) > 0 {
		return w.Relays
	}
	return defaultRelays
}

func checkRelays(text string) ([]string, error) {
	list := strings.Fields(text)
	for _, r := range list {
		u, err := url.Parse(r)
		if err != nil || u.Scheme != "wss" && u.Scheme != "ws" || u.Host == "" || u.User != nil {
			return nil, fmt.Errorf("%q is no relay; it looks like wss://relay.example.com", r)
		}
	}
	if len(list) > 4 {
		return nil, errors.New("four relays are enough")
	}
	return list, nil
}

type rpcAnswer struct {
	ID     string `json:"id"`
	Result string `json:"result"`
	Error  string `json:"error"`
}

// channel listens for messages to one of the node's keys as long as it is open.
type channel struct {
	pool    *nostr.Pool
	relays  []string
	key     nostr.SecretKey
	answers chan answerFrom
	ready   chan struct{} // closed when the relays listen
}

type answerFrom struct {
	from nostr.PubKey
	rpcAnswer
}

func openChannel(ctx context.Context, key nostr.SecretKey, relays []string) *channel {
	// The library rewrites the list it is given.
	c := &channel{pool: nostr.NewPool(), relays: relays, key: key, answers: make(chan answerFrom, 16)}
	events, ready := c.pool.SubscribeManyNotifyEOSE(ctx, slices.Clone(relays), nostr.Filter{
		Kinds: []nostr.Kind{remoteKind}, Tags: nostr.TagMap{"p": {key.Public().Hex()}}, Since: nostr.Now() - 10,
	}, nostr.SubscriptionOptions{})
	c.ready = ready
	go func() {
		for e := range events {
			shared, err := nip44.GenerateConversationKey(e.PubKey, key)
			if err != nil {
				continue
			}
			text, err := nip44.Decrypt(e.Content, shared)
			if err != nil {
				continue
			}
			a := answerFrom{from: e.PubKey}
			if json.Unmarshal([]byte(text), &a.rpcAnswer) == nil {
				select {
				case c.answers <- a:
				default: // nobody listens to that many
				}
			}
		}
	}()
	return c
}

func (c *channel) close() { c.pool.Close("done") }

// call sends a request to a signer app and waits for its answer.
func (c *channel) call(ctx context.Context, to nostr.PubKey, method string, params ...string) (string, error) {
	// Relays do not keep these messages: listen first, then ask. A relay that
	// is down must not hold up the others.
	select {
	case <-c.ready:
	case <-time.After(2 * time.Second):
	case <-ctx.Done():
	}
	id := randomHex(8)
	if params == nil {
		params = []string{}
	}
	body, _ := json.Marshal(map[string]any{"id": id, "method": method, "params": params})
	shared, err := nip44.GenerateConversationKey(to, c.key)
	if err != nil {
		return "", err
	}
	text, err := nip44.Encrypt(string(body), shared)
	if err != nil {
		return "", err
	}
	e := nostr.Event{Kind: remoteKind, CreatedAt: nostr.Now(), Tags: nostr.Tags{{"p", to.Hex()}}, Content: text}
	if err := e.Sign(c.key); err != nil {
		return "", err
	}
	// One relay is enough, and one that hangs must not hold up the others.
	failed := make(chan error, 1)
	go func() {
		sent, failure := 0, errors.New("no answer")
		for r := range c.pool.PublishMany(ctx, slices.Clone(c.relays), e) {
			if r.Error == nil {
				sent++
			} else {
				failure = r.Error
			}
		}
		if sent == 0 {
			failed <- failure
		}
	}()
	for {
		select {
		case <-ctx.Done():
			return "", errors.New("the signer app did not answer in time")
		case err := <-failed:
			return "", fmt.Errorf("no relay took the request: %w", err)
		case a := <-c.answers:
			if a.ID != id || a.from != to || a.Result == "auth_url" {
				continue
			}
			if text := strings.ToLower(a.Error); text != "" {
				if text == "unauthorized" || strings.Contains(text, "reject") || strings.Contains(text, "denied") {
					return "", errDenied
				}
				return "", fmt.Errorf("the signer app says: %s", a.Error)
			}
			return a.Result, nil
		}
	}
}

// approve asks the owner of a paired app, and checks what comes back.
func (l link) approve(ctx context.Context, node, target, from, content string) error {
	key, err1 := nostr.SecretKeyFromHex(l.Secret)
	app, err2 := nostr.PubKeyFromHex(l.Signer)
	user, err3 := nostr.PubKeyFromHex(l.User)
	if err := errors.Join(err1, err2, err3); err != nil {
		return err
	}
	want := nostr.Event{Kind: approvalKind, CreatedAt: nostr.Now(), Content: content, Tags: nostr.Tags{
		{"action", "login"}, {"target", target}, {"from", from}, {"gate", "Raitaro"}, {"challenge", randomHex(16)},
		{"service", "Raitaro"}, {"machine", node}}}
	ask, _ := json.Marshal(map[string]any{"kind": want.Kind, "created_at": want.CreatedAt, "tags": want.Tags, "content": want.Content, "pubkey": l.User})
	c := openChannel(ctx, key, l.Relays)
	defer c.close()
	res, err := c.call(ctx, app, "sign_event", string(ask))
	if err != nil {
		return err
	}
	var got nostr.Event
	if err := json.Unmarshal([]byte(res), &got); err != nil {
		return errors.New("the signer app sent something else than a signature")
	}
	return checkApproval(got, want, user)
}

func checkApproval(got, want nostr.Event, user nostr.PubKey) error {
	tags := got.Tags
	if n := len(tags); n == len(want.Tags)+1 && len(tags[n-1]) == 2 && tags[n-1][0] == "expires" {
		tags = tags[:n-1] // the one thing a signer may add
	}
	late := int64(got.CreatedAt) - int64(want.CreatedAt)
	switch {
	case got.PubKey != user:
		return errors.New("another key has signed")
	case got.Kind != want.Kind || got.Content != want.Content || !slices.EqualFunc(tags, want.Tags, func(a, b nostr.Tag) bool { return slices.Equal(a, b) }):
		return errors.New("the signer app has changed the request")
	case late < -300 || late > 300:
		return errors.New("the clock of the phone is wrong")
	case !got.CheckID() || !got.VerifySignature():
		return errors.New("the signature is not valid")
	}
	return nil
}

// waiting is something a phone has to answer; the browser asks how it went.
type waiting struct {
	done  chan struct{}
	err   error
	owner string // the session that began it, "" before there is one
}

type waits struct {
	mu   sync.Mutex
	list map[string]*waiting
}

// start runs f and gives it a number that only the caller learns.
func (w *waits) start(owner string, limit time.Duration, f func(context.Context) error) (string, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if len(w.list) >= maxWaiting {
		return "", errTooMany
	}
	id, x := randomHex(16), &waiting{done: make(chan struct{}), owner: owner}
	w.list[id] = x
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), limit)
		defer cancel()
		x.err = f(ctx)
		close(x.done)
		time.AfterFunc(time.Minute, func() { w.take(id) })
	}()
	return id, nil
}

func (w *waits) take(id string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	delete(w.list, id)
}

// ask waits a while for the answer; done is false when there is none yet.
func (w *waits) ask(ctx context.Context, id, owner string) (done bool, err error) {
	w.mu.Lock()
	x := w.list[id]
	w.mu.Unlock()
	if x == nil || x.owner != owner {
		return true, errors.New("this request is over, begin again")
	}
	select {
	case <-x.done:
		w.take(id)
		return true, x.err
	case <-ctx.Done():
	case <-time.After(20 * time.Second):
	}
	return false, nil
}

// askSigners asks all paired apps; the first answer counts.
func (a *auth) askSigners(node, target, remote, what string) (func(context.Context) error, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	links := slices.Clone(a.state.Ways.Signers)
	if len(links) == 0 {
		return nil, errors.New("no signer app is paired")
	}
	if now := a.now(); now.Before(a.nextAsk) {
		return nil, errors.New("the phone was asked a moment ago, wait a few seconds")
	} else {
		a.nextAsk = now.Add(5 * time.Second) // nobody shall make the phone ring all night
	}
	from := senderKey(remote)
	return func(ctx context.Context) error {
		ctx, cancel := context.WithCancel(ctx)
		defer cancel()
		answers := make(chan error, len(links))
		for _, l := range links {
			go func() {
				answers <- l.approve(ctx, node, target, from, fmt.Sprintf("Raitaro – %s – %s from %s", node, what, from))
			}()
		}
		var err error
		for range links {
			if err = <-answers; err == nil || err == errDenied {
				return err
			}
		}
		return err
	}, nil
}

// pairSigner makes the QR code for an app; f stores the link once it is scanned.
func (a *auth) pairSigner(token, name, node string) (api.SignerPairing, func(context.Context) error, error) {
	if err := a.confirmed(token); err != nil {
		return api.SignerPairing{}, nil, err
	}
	if name = strings.TrimSpace(name); name == "" || len(name) > 40 {
		return api.SignerPairing{}, nil, errors.New("give the app a name of up to 40 characters")
	}
	a.mu.Lock()
	relays := a.state.Ways.relays()
	a.mu.Unlock()
	key, secret := nostr.Generate(), randomHex(16)
	q := url.Values{"relay": relays, "secret": {secret}, "name": {"Raitaro " + node}, "perms": {fmt.Sprintf("sign_event:%d", approvalKind)}}
	uri := "nostrconnect://" + key.Public().Hex() + "?" + strings.ReplaceAll(q.Encode(), "+", "%20")
	return api.SignerPairing{URI: uri, QR: qrImage(uri)}, func(ctx context.Context) error {
		c := openChannel(ctx, key, relays)
		defer c.close()
		var app nostr.PubKey
		for app == nostr.ZeroPK {
			select {
			case <-ctx.Done():
				return errors.New("the code was not scanned in time")
			case x := <-c.answers:
				if x.Error == "" && x.Result == secret {
					app = x.from
				}
			}
		}
		res, err := c.call(ctx, app, "get_public_key")
		if err != nil {
			return err
		}
		user, err := nostr.PubKeyFromHex(res)
		if err != nil {
			return errors.New("the signer app did not say whose it is")
		}
		return a.change(token, func(w *ways) error {
			w.Signers = slices.DeleteFunc(slices.Clone(w.Signers), func(l link) bool { return l.User == user.Hex() })
			if len(w.Signers) >= 5 {
				return errors.New("five signer apps are enough")
			}
			w.Signers = append(w.Signers, link{Name: name, User: user.Hex(), Signer: app.Hex(), Secret: key.Hex(), Relays: relays})
			return nil
		})
	}, nil
}
