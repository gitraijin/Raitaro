package node

import (
	"encoding/json"
	"strings"
	"testing"
)

func testCluster() *Cluster {
	c := &Cluster{Net: "fd00:1:2:3::", Self: 1, Private: "private", Secrets: &ClusterSecrets{Replication: "r", Patroni: "p"}}
	for i, role := range []string{"full", "prune", "witness"} {
		c.Members = append(c.Members, Member{ID: i + 1, Name: role, Role: role, Key: "key" + role, Addr: memberAddr(c.Net, i+1), Endpoint: "10.0.0.1:51820", Vote: voteMember})
	}
	return c
}

// A machine lands on mainnet only when it has confirmed that itself.
func TestJoinNetwork(t *testing.T) {
	for _, c := range []struct {
		network      string
		accepted, ok bool
	}{{"mainnet", false, false}, {"mainnet", true, true}, {"signet", false, true}, {"regtest", false, true}} {
		if err := checkJoinNetwork(c.network, c.accepted); (err == nil) != c.ok {
			t.Errorf("%+v: %v", c, err)
		}
	}
}

func TestCheckDisk(t *testing.T) {
	for _, c := range []struct {
		chain, network string
		prune, gb      int
		ok             bool
	}{
		{"prune", "mainnet", 50, 69, false}, {"prune", "mainnet", 50, 70, true}, {"prune", "regtest", 50, 5, true},
		{"full", "mainnet", 0, 999, false}, {"full", "mainnet", 0, 1000, true}, {"full", "signet", 0, 60, true},
		{"witness", "mainnet", 0, 8, true},
	} {
		if err := checkDisk(c.chain, c.network, c.prune, uint64(c.gb)*1e9); (err == nil) != c.ok {
			t.Errorf("%+v: %v", c, err)
		}
	}
}

func TestVotesWanted(t *testing.T) {
	for n, want := range map[int]int{1: 1, 2: 1, 3: 3, 4: 3, 5: 5, 6: 5} {
		if got := votesWanted(n); got != want {
			t.Errorf("%d machines: %d voters, want %d", n, got, want)
		}
	}
}

// A witness may reach the votes, never the database.
func TestFirewallKeepsWitnessOut(t *testing.T) {
	var all, data string
	for l := range strings.SplitSeq(firewallConfig(testCluster()), "\n") {
		if strings.HasPrefix(l, "add element inet raitaro cluster_all") {
			all = l
		}
		if strings.HasPrefix(l, "add element inet raitaro cluster_data") {
			data = l
		}
	}
	if !strings.Contains(all, "fd00:1:2:3::3") || strings.Contains(data, "fd00:1:2:3::3") || !strings.Contains(data, "fd00:1:2:3::2") {
		t.Errorf("all: %s\ndata: %s", all, data)
	}
}

func TestPatroniConf(t *testing.T) {
	b, err := patroniConf(testCluster())
	if err != nil {
		t.Fatal(err)
	}
	var c struct {
		Bootstrap struct {
			DCS struct {
				TTL, Loop_wait, Retry_timeout int
				Synchronous_mode              bool
			}
		}
		Postgresql struct {
			Parameters map[string]any
			Pg_hba     []string
		}
	}
	if err := json.Unmarshal(b, &c); err != nil {
		t.Fatal(err)
	}
	d := c.Bootstrap.DCS
	if d.Loop_wait+2*d.Retry_timeout > d.TTL || !d.Synchronous_mode {
		t.Errorf("%+v", d)
	}
	for _, k := range []string{"archive_command", "shared_preload_libraries"} {
		if v, ok := c.Postgresql.Parameters[k]; !ok || v != "" {
			t.Errorf("%s is not fixed locally", k)
		}
	}
	for _, l := range c.Postgresql.Pg_hba {
		if strings.Contains(l, "trust") || strings.Contains(l, "::/0") {
			t.Error("too open: " + l)
		}
	}
}

func TestActiveEnds(t *testing.T) {
	n := &Node{}
	if n.Active() {
		t.Error("active without confirmation")
	}
	n.confirmed.Store(int64(sinceStart()))
	if !n.Active() {
		t.Error("not active after confirmation")
	}
	n.confirmed.Store(int64(sinceStart() - leaseLife))
	if n.Active() {
		t.Error("lease does not end")
	}
}
