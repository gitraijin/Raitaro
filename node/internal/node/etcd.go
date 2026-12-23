package node

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"time"
)

// Small client for etcd's JSON gateway. []byte fields are base64 in JSON, which
// is what the gateway expects. Reads are linearizable: they need a majority, so
// a cut-off member cannot answer from old data.

var etcdClient = &http.Client{Transport: &http.Transport{
	DialContext:         (&net.Dialer{Timeout: 700 * time.Millisecond}).DialContext,
	MaxIdleConnsPerHost: 2, IdleConnTimeout: 30 * time.Second,
}}

type etcdError struct{ msg string }

func (e etcdError) Error() string { return e.msg }

func etcdCall(ctx context.Context, c *Cluster, path string, in, out any) error {
	body, err := json.Marshal(in)
	if err != nil {
		return err
	}
	// Own machine first: it knows the leader and is the fastest way.
	var hosts []string
	for _, m := range c.Members {
		if m.Vote == voteMember {
			if m.ID == c.Self {
				hosts = append([]string{m.Addr}, hosts...)
			} else {
				hosts = append(hosts, m.Addr)
			}
		}
	}
	// While the voters elect a new leader (a second or two after one is lost)
	// nobody can answer: try again until the caller's time is up.
	if _, ok := ctx.Deadline(); !ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
	}
	last := errors.New("no voter is reachable")
	for {
		for _, h := range hosts {
			try, cancel := context.WithTimeout(ctx, 1500*time.Millisecond)
			err := etcdPost(try, "http://["+h+"]:2379"+path, body, out)
			cancel()
			if err == nil {
				return nil
			}
			if e, ok := errors.AsType[etcdError](err); ok && !retryable(e.msg) {
				return err // an answer, only not the one we wanted
			}
			last = err
			if ctx.Err() != nil {
				return last
			}
		}
		select {
		case <-ctx.Done():
			return last
		case <-time.After(300 * time.Millisecond):
		}
	}
}

func retryable(msg string) bool {
	for _, s := range []string{"request timed out", "no leader", "leader changed", "not enough started members", "unhealthy cluster", "too many requests"} {
		if strings.Contains(msg, s) {
			return true
		}
	}
	return false
}

func etcdPost(ctx context.Context, url string, body []byte, out any) error {
	req, err := http.NewRequestWithContext(ctx, "POST", url, bytes.NewReader(body))
	if err != nil {
		return err
	}
	res, err := etcdClient.Do(req)
	if err != nil {
		return errors.New("a voter is not answering")
	}
	defer res.Body.Close()
	data, err := io.ReadAll(io.LimitReader(res.Body, 4<<20))
	if err != nil {
		return err
	}
	if res.StatusCode != http.StatusOK {
		var e struct{ Error, Message string }
		json.Unmarshal(data, &e)
		return etcdError{cmpOr(cmpOr(e.Message, e.Error), res.Status)}
	}
	if out == nil {
		return nil
	}
	return json.Unmarshal(data, out)
}

type etcdKV struct {
	Key   []byte `json:"key"`
	Value []byte `json:"value"`
}

func etcdGet(ctx context.Context, c *Cluster, key string, prefix bool) ([]etcdKV, error) {
	in := map[string]any{"key": []byte(key)}
	if prefix {
		in["range_end"] = []byte(key[:len(key)-1] + string(key[len(key)-1]+1))
	}
	var out struct{ KVs []etcdKV }
	err := etcdCall(ctx, c, "/v3/kv/range", in, &out)
	return out.KVs, err
}

func etcdPut(ctx context.Context, c *Cluster, key string, v any) error {
	data, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return etcdCall(ctx, c, "/v3/kv/put", map[string]any{"key": []byte(key), "value": data}, nil)
}

func etcdDelete(ctx context.Context, c *Cluster, key string) error {
	return etcdCall(ctx, c, "/v3/kv/deleterange", map[string]any{"key": []byte(key)}, nil)
}

const lastIDKey = "/raitaro/last-id"

// createMember adds a record only if its number is free, and remembers the
// highest number ever used: a removed member's identity is never given out again.
func createMember(ctx context.Context, c *Cluster, m Member) error {
	data, err := json.Marshal(m)
	if err != nil {
		return err
	}
	key := []byte(memberKey + m.node())
	var out struct{ Succeeded bool }
	err = etcdCall(ctx, c, "/v3/kv/txn", map[string]any{
		"compare": []any{map[string]any{"key": key, "target": "CREATE", "result": "EQUAL", "create_revision": "0"}},
		"success": []any{
			map[string]any{"request_put": etcdKV{Key: key, Value: data}},
			map[string]any{"request_put": etcdKV{Key: []byte(lastIDKey), Value: fmt.Append(nil, m.ID)}},
		},
	}, &out)
	if err == nil && !out.Succeeded {
		return errors.New("another machine joined at the same moment, try again")
	}
	return err
}

func readMembers(ctx context.Context, c *Cluster) (members []Member, lastID int, err error) {
	kvs, err := etcdGet(ctx, c, memberKey, true)
	if err != nil {
		return nil, 0, err
	}
	for _, kv := range kvs {
		var m Member
		if err := json.Unmarshal(kv.Value, &m); err != nil {
			return nil, 0, fmt.Errorf("member record: %w", err)
		}
		// The record ends up in config files; a broken one must not.
		host, port, err := net.SplitHostPort(m.Endpoint)
		if err != nil || net.ParseIP(host) == nil || port != wgPort || !validWGKey(m.Key) || m.Addr != memberAddr(c.Net, m.ID) {
			return nil, 0, fmt.Errorf("member record %s is not valid", kv.Key)
		}
		members = append(members, m)
	}
	kvs, err = etcdGet(ctx, c, lastIDKey, false)
	if err == nil && len(kvs) == 1 {
		fmt.Sscan(string(kvs[0].Value), &lastID)
	}
	return members, lastID, err
}

// leaderName: the member that holds Patroni's lock, "" if nobody does.
func leaderName(ctx context.Context, c *Cluster) (string, error) {
	kvs, err := etcdGet(ctx, c, leaderKey, false)
	if err != nil || len(kvs) == 0 {
		return "", err
	}
	return string(kvs[0].Value), nil
}

// liveData: the machines whose database reported within the last TTL. The keys go away
// by themselves.
func liveData(ctx context.Context, c *Cluster) (map[string]bool, error) {
	kvs, err := etcdGet(ctx, c, patroniMembers, true)
	live := map[string]bool{}
	for _, kv := range kvs {
		live[strings.TrimPrefix(string(kv.Key), patroniMembers)] = true
	}
	return live, err
}

func syncStandby(ctx context.Context, c *Cluster) ([]string, error) {
	kvs, err := etcdGet(ctx, c, syncKey, false)
	if err != nil || len(kvs) == 0 {
		return nil, err
	}
	var s struct {
		Standby string `json:"sync_standby"`
	}
	if err := json.Unmarshal(kvs[0].Value, &s); err != nil || s.Standby == "" {
		return nil, err
	}
	return strings.Split(s.Standby, ","), nil
}

type etcdMember struct {
	ID       string   `json:"ID"`
	PeerURLs []string `json:"peerURLs"`
	Learner  bool     `json:"isLearner"`
}

func peerURL(m Member) string { return "http://[" + m.Addr + "]:2380" }

func findEtcdMember(ctx context.Context, c *Cluster, m Member) (*etcdMember, error) {
	var out struct{ Members []etcdMember }
	if err := etcdCall(ctx, c, "/v3/cluster/member/list", map[string]any{"linearizable": true}, &out); err != nil {
		return nil, err
	}
	for _, e := range out.Members {
		if len(e.PeerURLs) > 0 && e.PeerURLs[0] == peerURL(m) {
			return &e, nil
		}
	}
	return nil, nil
}

func etcdAddLearner(ctx context.Context, c *Cluster, m Member) error {
	if e, err := findEtcdMember(ctx, c, m); err != nil || e != nil {
		return err
	}
	return etcdCall(ctx, c, "/v3/cluster/member/add", map[string]any{"peerURLs": []string{peerURL(m)}, "isLearner": true}, nil)
}

// etcdPromote reports false while the learner is still catching up.
func etcdPromote(ctx context.Context, c *Cluster, m Member) (bool, error) {
	e, err := findEtcdMember(ctx, c, m)
	if err != nil {
		return false, err
	}
	if e == nil {
		return false, etcdAddLearner(ctx, c, m)
	}
	if !e.Learner {
		return true, nil
	}
	err = etcdCall(ctx, c, "/v3/cluster/member/promote", map[string]any{"ID": e.ID}, nil)
	if _, ok := errors.AsType[etcdError](err); ok {
		return false, nil
	}
	return err == nil, err
}

func etcdRemove(ctx context.Context, c *Cluster, m Member) error {
	e, err := findEtcdMember(ctx, c, m)
	if err != nil || e == nil {
		return err
	}
	return etcdCall(ctx, c, "/v3/cluster/member/remove", map[string]any{"ID": e.ID}, nil)
}
