package node

// Messages when something is wrong: an encrypted Nostr message (NIP-17) to the
// owner's npub, and/or a POST to an address (ntfy, or anything that takes text).
// The settings belong to the cluster, like the backups. Each machine tells of its
// own troubles, the active one also of those of the cluster. A trouble has to last
// a while before it is told, and so does its end: a restart is no news.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"time"

	"fiatjaf.com/nostr"
	"fiatjaf.com/nostr/keyer"
	"fiatjaf.com/nostr/nip17"
	"fiatjaf.com/nostr/nip19"

	"raitaro/internal/api"
)

const (
	notifyFile  = StateDir + "/private/notify.json"
	notifyLog   = StateDir + "/notify-state.json" // what was told, of this machine
	notifyAfter = 3 * time.Minute
)

// notifyRelays are asked for the inbox of the owner, and serve when there is none.
var notifyRelays = []string{"wss://nos.lol", "wss://relay.primal.net", "wss://purplepag.es"}

type notifyConf struct {
	Npub string `json:"npub,omitempty"`
	URL  string `json:"url,omitempty"`
	Key  string `json:"key,omitempty"` // the node's own, only for these messages
}

func readNotifyConf() notifyConf {
	c := notifyConf{}
	if data, err := os.ReadFile(notifyFile); err == nil {
		json.Unmarshal(data, &c)
	}
	return c
}

// NotifySettings are for the clients: without the key, but with the npub the
// messages come from.
func (n *Node) NotifySettings() api.Notify {
	c := readNotifyConf()
	out := api.Notify{Npub: c.Npub, URL: c.URL}
	if key, err := nostr.SecretKeyFromHex(c.Key); err == nil {
		out.From = nip19.EncodeNpub(key.Public())
	}
	return out
}

func (n *Node) SetNotify(ctx context.Context, in api.Notify) error {
	if n.Setup() == nil {
		return errors.New("this node is not set up yet")
	}
	return n.onLeader(ctx, "/notify", in, func() error {
		defer n.SpreadFiles(ctx)
		return setNotify(in)
	})
}

// onLeader changes a setting of the cluster where it is kept.
func (n *Node) onLeader(ctx context.Context, path string, in any, here func() error) error {
	c := n.Cluster()
	if c == nil || c.Secrets == nil || n.leads() {
		return here()
	}
	leader, err := leaderName(ctx, c)
	if err != nil {
		return err
	}
	for _, m := range c.Members {
		if m.node() == leader && m.ID != c.Self {
			if err := callPeer(ctx, c, m, "POST", path, in, nil); err != nil {
				return err
			}
			return pullSharedFiles(ctx, c)
		}
	}
	return errors.New("no machine is active right now")
}

func setNotify(in api.Notify) error {
	c := readNotifyConf()
	c.Npub, c.URL = strings.TrimSpace(in.Npub), strings.TrimSpace(in.URL)
	if c.Npub != "" {
		if _, err := npubKey(c.Npub); err != nil {
			return err
		}
	}
	if c.URL != "" {
		u, err := url.Parse(c.URL)
		if err != nil || u.Scheme != "https" && u.Scheme != "http" || u.Host == "" || len(c.URL) > 500 {
			return errors.New("the address must look like https://name")
		}
	}
	if c.Key == "" {
		c.Key = nostr.Generate().Hex()
	}
	data, _ := json.Marshal(c)
	_, err := WriteFile(notifyFile, data, 0o600, 0, 0)
	return err
}

func npubKey(npub string) (nostr.PubKey, error) {
	prefix, v, err := nip19.Decode(strings.TrimPrefix(npub, "nostr:"))
	key, ok := v.(nostr.PubKey)
	if err != nil || prefix != "npub" || !ok {
		return nostr.PubKey{}, errors.New("that is no npub")
	}
	return key, nil
}

// TestNotify sends a message at once and says whether it arrived anywhere.
func (n *Node) TestNotify(ctx context.Context) error {
	return n.tell(ctx, "This is a test. Messages like this one come when something needs you.")
}

func (n *Node) tell(ctx context.Context, text string) error {
	c := readNotifyConf()
	if c.Npub == "" && c.URL == "" {
		return errors.New("choose where the messages go first")
	}
	if s := n.Setup(); s != nil {
		text = s.Name + ": " + text
	}
	ctx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	var errs []error
	if c.URL != "" {
		if err := post(ctx, c.URL, text); err != nil {
			errs = append(errs, err)
		}
	}
	if c.Npub != "" {
		if err := nostrMessage(ctx, c, text); err != nil {
			errs = append(errs, fmt.Errorf("Nostr: %w", err))
		}
	}
	return errors.Join(errs...)
}

func post(ctx context.Context, to, text string) error {
	req, err := http.NewRequestWithContext(ctx, "POST", to, strings.NewReader(text))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "text/plain; charset=utf-8")
	req.Header.Set("Title", "Raitaro")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return errors.New("the address does not answer")
	}
	defer res.Body.Close()
	io.Copy(io.Discard, io.LimitReader(res.Body, 1<<16))
	if res.StatusCode >= 300 {
		return fmt.Errorf("the address answered %s", res.Status)
	}
	return nil
}

func nostrMessage(ctx context.Context, c notifyConf, text string) error {
	to, err := npubKey(c.Npub)
	if err != nil {
		return err
	}
	key, err := nostr.SecretKeyFromHex(c.Key)
	if err != nil {
		return err
	}
	pool := nostr.NewPool()
	defer pool.Close("done")
	ask, cancel := context.WithTimeout(ctx, 10*time.Second)
	relays := nip17.GetDMRelays(ask, to, pool, notifyRelays)
	cancel()
	if len(relays) == 0 {
		relays = notifyRelays
	}
	_, wrapped, err := nip17.PrepareMessage(ctx, text, nil, keyer.NewPlainKeySigner(key), to, nil)
	if err != nil {
		return err
	}
	send, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	err = errors.New("no relay took the message")
	for r := range pool.PublishMany(send, slices.Clone(relays[:min(len(relays), 6)]), wrapped) {
		if r.Error == nil {
			err = nil
		}
	}
	return err
}

// --- what is worth a message ----------------------------------------------------

// trouble is one that is being watched: since when it is there or gone, and
// whether it was told.
type trouble struct {
	Text string `json:"text"`
	Told bool   `json:"told"`
	Turn int64  `json:"turn"` // when it came, or when it went
	Gone bool   `json:"gone"`
}

// troubleKey: the reason behind the colon may change, it stays the same trouble.
func troubleKey(text string) string {
	key, _, _ := strings.Cut(text, ": ")
	return key
}

// follow takes what is wrong now and returns what is to be said.
func follow(known map[string]trouble, now []string, at time.Time) (say []string) {
	here := map[string]bool{}
	for _, text := range now {
		k := troubleKey(text)
		here[k] = true
		t, ok := known[k]
		if !ok || t.Gone {
			t.Turn, t.Gone = at.Unix(), false
		}
		t.Text = text
		if !t.Told && at.Unix()-t.Turn >= int64(notifyAfter.Seconds()) {
			t.Told = true
			say = append(say, text)
		}
		known[k] = t
	}
	for _, k := range sortedKeys(known) {
		t := known[k]
		if here[k] {
			continue
		}
		if !t.Gone {
			t.Gone, t.Turn = true, at.Unix()
		}
		if at.Unix()-t.Turn >= int64(notifyAfter.Seconds()) {
			if t.Told {
				say = append(say, overWord+k)
			}
			delete(known, k)
			continue
		}
		known[k] = t
	}
	return say
}

func (n *Node) troubles(ctx context.Context) []string {
	s := n.Status(ctx)
	out := slices.Clone(s.Problems)
	apps, err := n.localApps(ctx)
	if err == nil {
		for _, a := range apps {
			if a.Failing {
				out = append(out, "the app "+a.Name+" does not stay up")
			}
		}
	}
	if c := s.Cluster; c != nil {
		switch {
		case !c.Majority:
			out = append(out, "the cluster has no majority, Lightning stands still")
		case n.leads():
			for _, m := range c.Members {
				if !m.Online {
					out = append(out, "the machine "+m.Name+" is not reachable")
				}
			}
		}
	}
	return out
}

func (n *Node) watchTroubles(ctx context.Context) {
	known := map[string]trouble{}
	if data, err := os.ReadFile(notifyLog); err == nil {
		json.Unmarshal(data, &known)
	}
	led, first, reach, full := false, true, true, false
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(20 * time.Second):
		}
		c := readNotifyConf()
		s := n.Setup()
		if s == nil || s.Chain == "witness" || sysinfo().Uptime < 240 {
			first = true
			continue
		}
		look, cancel := context.WithTimeout(ctx, 20*time.Second)
		before, _ := json.Marshal(known)
		now := n.troubles(look)
		if full = n.purseOver(look, full); full {
			now = append(now, purseFull)
		}
		say := follow(known, now, time.Now())
		cancel()
		if n.Cluster() != nil {
			if now := n.leads(); now != led {
				if led = now; now && !first {
					say = append(say, activeNow)
				}
			}
		}
		first = false
		if after, _ := json.Marshal(known); string(after) != string(before) {
			WriteFile(notifyLog, after, 0o600, 0, 0)
		}
		for _, text := range say {
			note(noticeOf(text))
		}
		// Somebody has just chosen where messages go: what is wrong already is news there.
		could := reach
		if reach = c.Npub != "" || c.URL != ""; reach && !could {
			for _, k := range sortedKeys(known) {
				if t := known[k]; t.Told && !t.Gone && !slices.Contains(say, t.Text) {
					say = append(say, t.Text)
				}
			}
		}
		if len(say) > 0 && reach {
			if err := n.tell(ctx, strings.Join(say, "\n")); err != nil {
				log.Printf("message to the owner: %v", err)
			}
		}
	}
}
