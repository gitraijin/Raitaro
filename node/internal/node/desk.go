package node

// What the desktop remembers for its user, and what the bell shows.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"raitaro/internal/api"
)

const (
	deskFile    = StateDir + "/private/desk.json" // of the cluster, like the messages
	noticesFile = StateDir + "/notices.json"      // of this machine
	maxDesk     = 32 << 10
	maxNotices  = 100

	overWord  = "over: "
	activeNow = "this machine is the active one now"
)

// Desk is where the icons, the widgets and the dock are. Only the browser knows
// what is in it; it must be an object, and small.
func (n *Node) Desk() json.RawMessage {
	data, err := os.ReadFile(deskFile)
	if err != nil || !json.Valid(data) {
		return json.RawMessage("{}")
	}
	return data
}

func (n *Node) SetDesk(ctx context.Context, in json.RawMessage) error {
	if err := checkDesk(in); err != nil {
		return err
	}
	return n.onLeader(ctx, "/desk", in, func() error {
		err := saveDesk(in)
		go n.SpreadFiles(context.WithoutCancel(ctx))
		return err
	})
}

func checkDesk(in json.RawMessage) error {
	var object map[string]json.RawMessage
	if len(in) > maxDesk || json.Unmarshal(in, &object) != nil || object == nil {
		return errors.New("the request is not valid")
	}
	return nil
}

func saveDesk(in json.RawMessage) error {
	if err := checkDesk(in); err != nil {
		return err
	}
	var b bytes.Buffer
	if err := json.Compact(&b, in); err != nil {
		return err
	}
	_, err := WriteFile(deskFile, b.Bytes(), 0o600, 0, 0)
	return err
}

var noticesMu sync.Mutex

func readNotices() []api.Notice {
	list := []api.Notice{}
	if data, err := os.ReadFile(noticesFile); err == nil {
		json.Unmarshal(data, &list)
	}
	return list
}

func note(x api.Notice) {
	noticesMu.Lock()
	defer noticesMu.Unlock()
	x.At = time.Now().Unix()
	if len(x.Text) > 500 {
		x.Text = strings.ToValidUTF8(x.Text[:500], "")
	}
	list := append(readNotices(), x)
	data, _ := json.Marshal(list[max(0, len(list)-maxNotices):])
	WriteFile(noticesFile, data, 0o600, 0, 0)
}

func noticeOf(text string) api.Notice {
	if text == activeNow {
		return api.Notice{Kind: "active"}
	}
	if text, ok := strings.CutPrefix(text, overWord); ok {
		return api.Notice{Kind: "over", Text: text}
	}
	return api.Notice{Kind: "trouble", Text: text}
}

// Notices of all machines, the newest first.
func (n *Node) Notices(ctx context.Context) []api.Notice {
	noticesMu.Lock()
	all := readNotices()
	noticesMu.Unlock()
	c := n.Cluster()
	if c != nil && c.Secrets != nil {
		for i := range all {
			all[i].Machine = c.self().Name
		}
		ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		var wg sync.WaitGroup
		var mu sync.Mutex
		for _, m := range c.Members {
			if !m.data() || m.ID == c.Self {
				continue
			}
			wg.Go(func() {
				var list []api.Notice
				if callPeer(ctx, c, m, "GET", "/notices", nil, &list) != nil {
					return
				}
				mu.Lock()
				defer mu.Unlock()
				for _, x := range list {
					x.Machine = m.Name
					all = append(all, x)
				}
			})
		}
		wg.Wait()
	}
	slices.SortStableFunc(all, func(a, b api.Notice) int { return int(b.At - a.At) })
	return all[:min(len(all), maxNotices)]
}
