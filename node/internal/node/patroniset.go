package node

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"time"
)

// A Postgres that has to stop but cannot, on a full or broken disk for example,
// would keep its machine the active one for good. After this many seconds
// Patroni kills it and another machine takes over. That loses nothing: what was
// committed is on the standby.
const (
	stopTimeoutKey = "primary_stop_timeout"
	stopTimeout    = 30
)

// watchPatroni brings a cluster that an older version has made up to date: what
// Patroni keeps in etcd is only written when a cluster is founded.
func (n *Node) watchPatroni(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(20 * time.Second):
		}
		c := n.Cluster()
		if c == nil || c.Secrets == nil || !n.Active() {
			continue
		}
		done, err := patroniSettings(ctx, "http://["+c.self().Addr+"]:8008", c.Secrets.Patroni)
		if err != nil {
			log.Printf("settings of Patroni: %v", err)
			continue
		}
		if done {
			return
		}
	}
}

// patroniSettings is done when nothing had to be changed any more.
func patroniSettings(ctx context.Context, base, password string) (done bool, err error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	call := func(method string, body []byte) ([]byte, error) {
		req, err := http.NewRequestWithContext(ctx, method, base+"/config", bytes.NewReader(body))
		if err != nil {
			return nil, err
		}
		req.SetBasicAuth("raitaro", password)
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			return nil, err
		}
		defer res.Body.Close()
		if res.StatusCode != http.StatusOK {
			return nil, fmt.Errorf("%s: %s", method, res.Status)
		}
		return io.ReadAll(io.LimitReader(res.Body, 1<<20))
	}
	data, err := call("GET", nil)
	if err != nil {
		return false, err
	}
	var now map[string]any
	if err := json.Unmarshal(data, &now); err != nil {
		return false, err
	}
	if v, ok := now[stopTimeoutKey].(float64); ok && v == stopTimeout {
		return true, nil
	}
	body, _ := json.Marshal(map[string]any{stopTimeoutKey: stopTimeout})
	_, err = call("PATCH", body)
	return false, err
}
