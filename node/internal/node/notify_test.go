package node

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"fiatjaf.com/nostr"
	"fiatjaf.com/nostr/nip19"
	"fiatjaf.com/nostr/nip44"
	"github.com/coder/websocket"

	"raitaro/internal/api"
)

func TestFollow(t *testing.T) {
	known, start := map[string]trouble{}, time.Unix(1e9, 0)
	step := func(minute float64, now ...string) []string {
		return follow(known, now, start.Add(time.Duration(minute*60)*time.Second))
	}
	for _, c := range []struct {
		at   float64
		now  []string
		want []string
	}{
		{0, []string{"lnd has failed"}, nil},
		{1, nil, nil}, // a restart
		{2, []string{"lnd has failed"}, nil},
		{4, []string{"lnd has failed"}, nil}, // it began anew at 2
		{5, []string{"lnd has failed", "no backup to nas: a"}, []string{"lnd has failed"}},
		{7, []string{"lnd has failed", "no backup to nas: b"}, nil},
		{8, []string{"lnd has failed", "no backup to nas: c"}, []string{"no backup to nas: c"}},
		{9, []string{"no backup to nas: d"}, nil},
		{10, []string{"lnd has failed", "no backup to nas: d"}, nil}, // back within the time: not told again
		{11, nil, nil},
		{14, nil, []string{"over: lnd has failed", "over: no backup to nas"}},
		{20, nil, nil},
	} {
		if got := step(c.at, c.now...); !slices.Equal(got, c.want) {
			t.Errorf("minute %v: %q, want %q", c.at, got, c.want)
		}
	}
	if len(known) != 0 {
		t.Errorf("%v", known)
	}
}

func TestPost(t *testing.T) {
	got := ""
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		got = string(b)
		if r.URL.Path == "/no" {
			w.WriteHeader(403)
		}
	}))
	defer s.Close()
	if err := post(context.Background(), s.URL, "hello"); err != nil || got != "hello" {
		t.Error(err, got)
	}
	if post(context.Background(), s.URL+"/no", "x") == nil {
		t.Error("a refusal was taken for a success")
	}
}

func TestSetNotifyRefuses(t *testing.T) {
	for _, in := range []api.Notify{{Npub: "nsec1vl029mgpspedva04g90vltkh6fvh240zqtv9k0t9af8935ke9laqsnlfe5"}, {Npub: "npub1xyz"}, {URL: "file:///etc/passwd"}, {URL: "ntfy.sh/x"}} {
		if setNotify(in) == nil {
			t.Errorf("%+v was taken", in)
		}
	}
}

// A relay that knows nothing and takes everything: the message has to come out
// readable for the owner, and only for the owner.
func TestNostrMessage(t *testing.T) {
	got := make(chan nostr.Event, 4)
	relay := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer c.CloseNow()
		for {
			_, data, err := c.Read(r.Context())
			if err != nil {
				return
			}
			var parts []json.RawMessage
			json.Unmarshal(data, &parts)
			switch string(parts[0]) {
			case `"REQ"`:
				c.Write(r.Context(), websocket.MessageText, []byte(`["EOSE",`+string(parts[1])+`]`))
			case `"EVENT"`:
				var ev nostr.Event
				json.Unmarshal(parts[1], &ev)
				got <- ev
				c.Write(r.Context(), websocket.MessageText, []byte(`["OK","`+ev.ID.Hex()+`",true,""]`))
			}
		}
	}))
	defer relay.Close()
	old := notifyRelays
	defer func() { notifyRelays = old }()
	notifyRelays = []string{"ws" + strings.TrimPrefix(relay.URL, "http")}

	owner, node := nostr.Generate(), nostr.Generate()
	c := notifyConf{Npub: nip19.EncodeNpub(owner.Public()), Key: node.Hex()}
	if err := nostrMessage(context.Background(), c, "node: lnd has failed"); err != nil {
		t.Fatal(err)
	}
	wrap := <-got
	if wrap.Kind != 1059 || strings.Contains(wrap.Content, "lnd") || wrap.PubKey == node.Public() {
		t.Errorf("the relay sees too much: %v", wrap)
	}
	open := func(from nostr.PubKey, text string) (ev nostr.Event) {
		key, err := nip44.GenerateConversationKey(from, owner)
		if err != nil {
			t.Fatal(err)
		}
		plain, err := nip44.Decrypt(text, key)
		if err != nil {
			t.Fatal(err)
		}
		json.Unmarshal([]byte(plain), &ev)
		return ev
	}
	seal := open(wrap.PubKey, wrap.Content)
	msg := open(seal.PubKey, seal.Content)
	if seal.PubKey != node.Public() || msg.Kind != 14 || msg.Content != "node: lnd has failed" {
		t.Errorf("%v", msg)
	}
}
