package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"fiatjaf.com/nostr"
	"fiatjaf.com/nostr/nip44"
	"github.com/coder/websocket"
)

// The codes of RFC 6238, appendix B, cut to six digits.
func TestTOTP(t *testing.T) {
	secret := b32.EncodeToString([]byte("12345678901234567890"))
	for at, want := range map[int64]string{59: "287082", 1111111109: "081804", 2000000000: "279037"} {
		if got := totp(secret, at/30); got != want {
			t.Errorf("%d: %s, want %s", at, got, want)
		}
	}
}

func signedIn(t *testing.T, a *auth) string {
	t.Helper()
	a.mu.Lock()
	defer a.mu.Unlock()
	token, err := a.open("test")
	if err != nil {
		t.Fatal(err)
	}
	return token
}

func TestSignInWithPasswordAndCode(t *testing.T) {
	a, now := testAuth(t)
	*now = time.Unix(1800000000, 0)
	const from = "192.0.2.10:1"
	wait := func(d time.Duration) { *now = now.Add(d) }
	token := signedIn(t, a)
	if err := a.setPassword(token, "correct horse battery"); err != errConfirm {
		t.Fatal("a session alone could set a password", err)
	}
	if err := a.confirm(token, "", "", from); err == nil {
		t.Fatal("nothing was asked for")
	}
	wait(time.Second)
	if err := a.confirm(token, "", a.pairing(false).Code, from); err != nil {
		t.Fatal(err)
	}
	if err := a.setPassword(token, "short"); err == nil {
		t.Fatal("took a short password")
	}
	if err := a.setPassword(token, "correct horse battery"); err != nil {
		t.Fatal(err)
	}
	wait(confirmLife)
	if err := a.setPassword(token, "something else entirely"); err != errConfirm {
		t.Fatal(err)
	}
	if _, err := a.signIn("wrong", "", from, ""); err != errSignIn {
		t.Fatal(err)
	}
	if _, err := a.signIn("correct horse battery", "", from, ""); err == nil {
		t.Fatal("no wait after a wrong password")
	}
	wait(time.Second)
	if err := a.confirm(token, "correct horse battery", "", from); err != nil {
		t.Fatal(err)
	}
	p, err := a.newTOTP(token, "node")
	if err != nil || !strings.HasPrefix(p.QR, "data:image/svg+xml;base64,") {
		t.Fatal(err)
	}
	if _, err := a.setTOTP(token, "000000"); err == nil {
		t.Fatal("took a wrong code")
	}
	codes, err := a.setTOTP(token, totp(p.Secret, now.Unix()/30))
	if err != nil || len(codes) != recoveryCodes {
		t.Fatal(err)
	}
	wait(time.Minute)
	if _, err := a.signIn("correct horse battery", "", from, ""); err == nil {
		t.Fatal("signed in without the code")
	}
	wait(time.Minute)
	code := totp(p.Secret, now.Unix()/30)
	in, err := a.signIn("correct horse battery", code, from, "phone")
	if err != nil || !a.valid(in) {
		t.Fatal(err)
	}
	wait(time.Second)
	if _, err := a.signIn("correct horse battery", code, from, ""); err == nil {
		t.Fatal("a code worked twice")
	}
	wait(time.Minute)
	if _, err := a.signIn("correct horse battery", strings.ToLower(codes[3]), from, ""); err != nil {
		t.Fatal(err)
	}
	wait(time.Minute)
	if _, err := a.signIn("correct horse battery", codes[3], from, ""); err == nil {
		t.Fatal("a recovery code worked twice")
	}
	// Guessing gets slower and slower, and does not stop others.
	for range 12 {
		wait(maxDelay)
		a.signIn("guess", "", from, "")
	}
	wait(maxDelay - time.Second)
	if _, err := a.signIn("guess", "", from, ""); err == nil || !strings.Contains(err.Error(), "wait") {
		t.Fatal(err)
	}
	if _, err := a.signIn("correct horse battery", totp(p.Secret, now.Unix()/30), "198.51.100.7:1", ""); err != nil {
		t.Fatal(err)
	}
	if err := a.reset(); err != nil || a.state.Ways.Password+a.state.Ways.TOTP != "" {
		t.Fatal("reset left something", err)
	}
}

// A standby knows the sessions of the active machine, and what ended there.
func TestMerge(t *testing.T) {
	a, now := testAuth(t)
	b, _ := testAuth(t)
	b.now = a.now
	send := func() {
		t.Helper()
		data, _ := json.Marshal(a.state)
		if err := b.merge(data); err != nil {
			t.Fatal(err)
		}
	}
	one, two, own := signedIn(t, a), signedIn(t, a), signedIn(t, b)
	a.strong[hash(one)] = now.Add(time.Hour)
	if err := a.setPassword(one, "correct horse battery"); err != nil {
		t.Fatal(err)
	}
	send()
	if !b.valid(one) || !b.valid(two) || !b.valid(own) || b.state.Ways.Password == "" {
		t.Fatal("not taken over")
	}
	a.signOut(hash(two)[:16])
	send()
	if b.valid(two) || !b.valid(one) {
		t.Fatal("the one that was signed out is still in, or another one is not")
	}
	*now = now.Add(time.Second)
	a.revokeAll()
	send()
	if b.valid(one) || b.valid(own) {
		t.Fatal("everybody signed out, but not here")
	}
	// What was stored until 0.3.
	old, err := readAuthState([]byte(`{"abc":"2027-01-01T00:00:00Z"}`))
	if err != nil || old.Sessions["abc"].Expires.Year() != 2027 {
		t.Fatal(old, err)
	}
}

// testRelay hands every event to everybody, which is all these tests need.
func testRelay(t *testing.T) string {
	var mu sync.Mutex
	subs := map[*websocket.Conn]string{}
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer c.CloseNow()
		ctx := context.Background()
		for {
			_, data, err := c.Read(ctx)
			if err != nil {
				mu.Lock()
				delete(subs, c)
				mu.Unlock()
				return
			}
			var m []json.RawMessage
			var kind, id string
			json.Unmarshal(data, &m)
			json.Unmarshal(m[0], &kind)
			mu.Lock()
			switch kind {
			case "REQ":
				json.Unmarshal(m[1], &id)
				subs[c] = id
				c.Write(ctx, websocket.MessageText, []byte(`["EOSE","`+id+`"]`))
			case "EVENT":
				var e struct{ ID string }
				json.Unmarshal(m[1], &e)
				c.Write(ctx, websocket.MessageText, []byte(`["OK","`+e.ID+`",true,""]`))
				for to, sub := range subs {
					to.Write(ctx, websocket.MessageText, []byte(`["EVENT","`+sub+`",`+string(m[1])+`]`))
				}
			}
			mu.Unlock()
		}
	}))
	t.Cleanup(s.Close)
	return "ws" + strings.TrimPrefix(s.URL, "http")
}

// testPhone is a signer app: it scans the code and answers what f decides.
func testPhone(t *testing.T, uri string, user nostr.SecretKey, f func(*nostr.Event) string) {
	u, err := url.Parse(uri)
	if err != nil {
		t.Fatal(err)
	}
	node, err := nostr.PubKeyFromHex(u.Host)
	if err != nil {
		t.Fatal(err)
	}
	app := nostr.Generate()
	pool, relays := nostr.NewPool(), u.Query()["relay"]
	t.Cleanup(func() { pool.Close("") })
	shared, _ := nip44.GenerateConversationKey(node, app)
	send := func(id, result, failure string) {
		body, _ := json.Marshal(rpcAnswer{id, result, failure})
		text, _ := nip44.Encrypt(string(body), shared)
		e := nostr.Event{Kind: remoteKind, CreatedAt: nostr.Now(), Tags: nostr.Tags{{"p", node.Hex()}}, Content: text}
		e.Sign(app)
		go func() {
			for range pool.PublishMany(context.Background(), slices.Clone(relays), e) {
			}
		}()
	}
	events := pool.SubscribeMany(context.Background(), slices.Clone(relays), nostr.Filter{Kinds: []nostr.Kind{remoteKind}, Tags: nostr.TagMap{"p": {app.Public().Hex()}}}, nostr.SubscriptionOptions{})
	stop := make(chan struct{})
	go func() { // whoever scans the code has given the node time to listen
		for {
			select {
			case <-stop:
				return
			case <-time.After(200 * time.Millisecond):
				send("x", u.Query().Get("secret"), "")
			}
		}
	}()
	go func() {
		for e := range events {
			text, err := nip44.Decrypt(e.Content, shared)
			if err != nil {
				continue
			}
			var q struct {
				ID, Method string
				Params     []string
			}
			json.Unmarshal([]byte(text), &q)
			switch q.Method {
			case "get_public_key":
				close(stop)
				send(q.ID, user.Public().Hex(), "")
			case "sign_event":
				var ask nostr.Event
				json.Unmarshal([]byte(q.Params[0]), &ask)
				if no := f(&ask); no != "" {
					send(q.ID, "", no)
					continue
				}
				ask.Sign(user)
				out, _ := json.Marshal(ask)
				send(q.ID, string(out), "")
			}
		}
	}()
}

func TestSignerApp(t *testing.T) {
	a, now := testAuth(t)
	token := signedIn(t, a)
	a.state.Ways.Relays = strings.Fields(os.Getenv("TEST_RELAYS")) // real ones by hand
	if len(a.state.Ways.Relays) == 0 {
		a.state.Ways.Relays = []string{testRelay(t)}
	}
	a.strong[hash(token)] = now.Add(time.Hour)
	p, wait, err := a.pairSigner(token, "phone", "node")
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	what := "yes"
	set := func(s string) { mu.Lock(); what = s; mu.Unlock() }
	testPhone(t, p.URI, nostr.Generate(), func(e *nostr.Event) string {
		mu.Lock()
		defer mu.Unlock()
		switch what {
		case "no":
			return "user rejected"
		case "other": // a signer app that signs something else
			e.Tags[1][1] = "elsewhere"
		case "timed":
			e.Tags = append(e.Tags, nostr.Tag{"expires", "1900000000"})
		}
		return ""
	})
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	if err := wait(ctx); err != nil {
		t.Fatal(err)
	}
	if s := a.overview(token).Signers; len(s) != 1 || !strings.HasPrefix(s[0].Npub, "npub1") {
		t.Fatal(s)
	}
	for _, x := range []struct {
		answer string
		ok     bool
	}{{"yes", true}, {"timed", true}, {"no", false}, {"other", false}} {
		set(x.answer)
		*now = now.Add(time.Minute)
		ask, err := a.askSigners("node", "192.0.2.1", "192.0.2.10:1", "sign in")
		if err != nil {
			t.Fatal(err)
		}
		if err := ask(ctx); (err == nil) != x.ok {
			t.Errorf("%s: %v", x.answer, err)
		}
		if _, err := a.askSigners("node", "192.0.2.1", "192.0.2.10:1", "sign in"); err == nil {
			t.Error("the phone can be rung without a pause")
		}
	}
}

func TestWaits(t *testing.T) {
	w := &waits{list: map[string]*waiting{}}
	id, err := w.start("me", time.Second, func(context.Context) error { return errDenied })
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.ask(t.Context(), id, "you"); err == errDenied || err == nil {
		t.Error("somebody else got the answer")
	}
	if done, err := w.ask(t.Context(), id, "me"); !done || err != errDenied {
		t.Error(done, err)
	}
	if _, err := w.ask(t.Context(), id, "me"); err == errDenied {
		t.Error("answered twice")
	}
}
