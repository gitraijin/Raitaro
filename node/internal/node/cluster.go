package node

import (
	"context"
	"crypto/ecdh"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"maps"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"raitaro/internal/api"
)

// A cluster is two or more machines with one wallet. See docs/architecture.md.
//
//   - WireGuard connects the members; nothing of the cluster listens elsewhere.
//   - etcd holds the votes, Patroni uses it to pick the one Postgres primary.
//   - lnd runs only next to that primary, see lease.go.

const (
	clusterFile    = StateDir + "/private/cluster.json"
	wgIface        = "wg-raitaro"
	wgPort         = "51820"
	peerPort       = "7446"
	memberKey      = "/raitaro/members/"
	leaderKey      = "/service/raitaro/leader"
	syncKey        = "/service/raitaro/sync"
	patroniMembers = "/service/raitaro/members/"

	unitEtcd = "raitaro-etcd.service"
)

const (
	voteNone    = ""        // not part of the vote (yet)
	voteLearner = "learner" // copying the votes, does not count yet
	voteMember  = "voter"
)

// Member is the public record of one machine, kept in etcd.
type Member struct {
	ID       int    `json:"id"`
	Name     string `json:"name"`
	Role     string `json:"role"` // full, prune or witness
	Key      string `json:"key"`  // WireGuard public key
	Addr     string `json:"addr"` // inside WireGuard
	Endpoint string `json:"endpoint"`
	Vote     string `json:"vote"`
}

func (m Member) node() string { return fmt.Sprintf("m%d", m.ID) }
func (m Member) data() bool   { return m.Role != "witness" }

// ClusterSecrets are shared by the members that hold the wallet. A witness
// never gets them.
type ClusterSecrets struct {
	Replication    string            `json:"replication"`
	Rewind         string            `json:"rewind"`
	Patroni        string            `json:"patroni"`
	Peer           string            `json:"peer"`
	WalletPassword string            `json:"wallet_password"`
	SharedFiles    map[string][]byte `json:"shared_files,omitempty"`
}

type Cluster struct {
	Net     string          `json:"net"` // fdxx:xxxx:xxxx:xxxx::, /64
	Self    int             `json:"self"`
	Private string          `json:"private"` // WireGuard key
	Alias   string          `json:"alias"`
	Founder bool            `json:"founder"`
	Members []Member        `json:"members"`
	Secrets *ClusterSecrets `json:"secrets,omitempty"`
}

func (c *Cluster) self() *Member {
	for i := range c.Members {
		if c.Members[i].ID == c.Self {
			return &c.Members[i]
		}
	}
	return nil
}

func (c *Cluster) copy() *Cluster {
	d := *c
	d.Members = slices.Clone(c.Members)
	return &d
}

// JoinRequest and JoinReply pass between the new machine and a member.
type JoinRequest struct {
	Token    string `json:"token"`
	Name     string `json:"name"`
	Role     string `json:"role"`
	Key      string `json:"key"`
	Endpoint string `json:"endpoint"`
	// Knows: what this version can run besides lnd.
	Knows []string `json:"knows,omitempty"`
	// The new machine learns the network only from the answer. What a setup
	// checks against the network goes along, and the inviting member decides
	// before it hands out any key.
	AcceptTestBuild bool   `json:"accept_test_build,omitempty"`
	PruneGB         int    `json:"prune_gb,omitempty"`
	DiskGB          uint64 `json:"disk_gb,omitempty"`
}
type JoinReply struct {
	Network   string  `json:"network"`
	Lightning string  `json:"lightning,omitempty"`
	Cluster   Cluster `json:"cluster"`
}

func loadCluster() (*Cluster, error) {
	data, err := os.ReadFile(clusterFile)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	c := &Cluster{}
	if err := json.Unmarshal(data, c); err != nil {
		return nil, fmt.Errorf("cluster.json: %w", err)
	}
	if c.self() == nil {
		return nil, errors.New("cluster.json does not list this machine")
	}
	return c, nil
}

func (n *Node) saveCluster(c *Cluster) error {
	data, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	if _, err := WriteFile(clusterFile, data, 0o600, 0, 0); err != nil {
		return err
	}
	n.mu.Lock()
	n.cluster = c
	n.mu.Unlock()
	return nil
}

// Cluster returns a copy, nil for a single node.
func (n *Node) Cluster() *Cluster {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.cluster == nil {
		return nil
	}
	return n.cluster.copy()
}

func wgKey() (private, public string, err error) {
	k, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		return "", "", err
	}
	e := base64.StdEncoding.EncodeToString
	return e(k.Bytes()), e(k.PublicKey().Bytes()), nil
}

func validWGKey(s string) bool {
	b, err := base64.StdEncoding.DecodeString(s)
	return err == nil && len(b) == 32
}

func memberAddr(prefix string, id int) string { return fmt.Sprintf("%s%x", prefix, id) }

func endpoint() (string, error) {
	a := Addresses()
	if len(a) == 0 {
		return "", errors.New("this machine has no network address yet")
	}
	return net.JoinHostPort(a[0], wgPort), nil
}

// ClusterInit turns a single node into a cluster of one. Postgres keeps its
// data and is handed over to Patroni; lnd is down for a moment.
func (n *Node) ClusterInit(ctx context.Context) error {
	s := n.Setup()
	if s == nil {
		return errors.New("set up the node first")
	}
	if n.Cluster() != nil {
		return errors.New("this machine is already in a cluster")
	}
	if !n.Active() {
		return errors.New("the database is still starting, try again in a moment")
	}
	ep, err := endpoint()
	if err != nil {
		return err
	}
	private, public, err := wgKey()
	if err != nil {
		return err
	}
	walletPw, err := secret("lnd-wallet-password")
	if err != nil {
		return err
	}
	h := randomHex(7)
	prefix := fmt.Sprintf("fd%s:%s:%s:%s::", h[:2], h[2:6], h[6:10], h[10:14])
	c := &Cluster{Net: prefix, Self: 1, Private: private, Alias: s.Name, Founder: true,
		Members: []Member{{ID: 1, Name: s.Name, Role: s.Chain, Key: public, Addr: memberAddr(prefix, 1), Endpoint: ep, Vote: voteMember}},
		Secrets: &ClusterSecrets{Replication: randomHex(24), Rewind: randomHex(24), Patroni: randomHex(24), Peer: randomHex(24), WalletPassword: walletPw}}
	// Run must not start the plain database again while it changes hands.
	n.opMu.Lock()
	defer n.opMu.Unlock()
	if err := clusterRoles(ctx, c.Secrets); err != nil {
		return err
	}
	if err := systemctl(ctx, "stop", unitLnd, unitCln, unitPostgres); err != nil {
		return err
	}
	if err := n.saveCluster(c); err != nil {
		return err
	}
	n.wake()
	return nil
}

func clusterRoles(ctx context.Context, s *ClusterSecrets) error {
	// Hex passwords, so quoting is safe. Through stdin: arguments show up in ps.
	sql := "SET log_min_error_statement = panic;\n"
	for _, r := range [][3]string{{"replicator", "REPLICATION", s.Replication}, {"rewind", "", s.Rewind}} {
		sql += fmt.Sprintf("DO $$ BEGIN IF NOT EXISTS (SELECT FROM pg_roles WHERE rolname='%[1]s') THEN CREATE ROLE %[1]s; END IF; END $$;\n"+
			"ALTER ROLE %[1]s LOGIN %[2]s PASSWORD '%[3]s';\n", r[0], r[1], r[2])
	}
	sql += `GRANT EXECUTE ON FUNCTION pg_catalog.pg_ls_dir(text, boolean, boolean), pg_catalog.pg_stat_file(text, boolean),
  pg_catalog.pg_read_binary_file(text), pg_catalog.pg_read_binary_file(text, bigint, bigint, boolean) TO rewind;`
	_, err := psql(ctx, sql)
	return err
}

// checkJoinNetwork: a machine that joins takes over the cluster's network. It
// must not land on mainnet without having confirmed it, like in a setup of its
// own.
func checkJoinNetwork(network string, accepted bool) error {
	if network == "mainnet" && !accepted {
		return errors.New("this cluster runs on mainnet with real bitcoin, and this is a test build: get a new invitation and join with --accept-test-build")
	}
	return nil
}

// membersForJoin waits until this machine itself is on record. Right after "cluster
// init" it is not, and a machine that joined then got its number and pushed it out.
// The new machine waits 30 seconds for the answer, so this must take less.
func membersForJoin(self int, wait time.Duration, read func() ([]Member, int, error)) ([]Member, int, error) {
	for end := time.Now().Add(wait); ; time.Sleep(min(time.Second, wait/10)) {
		members, last, err := read()
		if err == nil && slices.ContainsFunc(members, func(m Member) bool { return m.ID == self }) {
			return members, last, nil
		}
		if time.Now().After(end) {
			if err != nil {
				return nil, 0, fmt.Errorf("the cluster cannot decide right now: %w", err)
			}
			return nil, 0, errors.New("the cluster is still starting, try again in a moment")
		}
	}
}

// AddMember is called on an existing member when a new machine presents a valid
// invitation.
func (n *Node) AddMember(ctx context.Context, r JoinRequest) (*JoinReply, error) {
	c, s := n.Cluster(), n.Setup()
	if c == nil || s == nil || c.Secrets == nil {
		return nil, errors.New("this machine cannot invite others")
	}
	if err := checkJoinNetwork(s.Network, r.AcceptTestBuild); err != nil {
		return nil, err
	}
	if r.DiskGB != 0 { // older versions do not say
		if err := checkDisk(r.Role, s.Network, r.PruneGB, r.DiskGB*1e9); err != nil {
			return nil, err
		}
	}
	probe := api.Setup{Name: r.Name, Chain: "full"}
	if err := CheckSetup(&probe); err != nil {
		return nil, err
	}
	if s.Lightning == "cln" && r.Role != "witness" && !slices.Contains(r.Knows, "cln") {
		return nil, errors.New("this cluster runs Core Lightning, and the new machine does not know it yet: update it first")
	}
	host, port, err := net.SplitHostPort(r.Endpoint)
	if err != nil || net.ParseIP(host) == nil || port != wgPort {
		return nil, errors.New("the new machine sent no usable address")
	}
	if !validWGKey(r.Key) || !slices.Contains([]string{"full", "prune", "witness"}, r.Role) {
		return nil, errors.New("the join request is not valid")
	}
	members, last, err := membersForJoin(c.Self, 20*time.Second, func() ([]Member, int, error) { return readMembers(ctx, c) })
	if err != nil {
		return nil, err
	}
	for _, m := range members {
		if strings.EqualFold(m.Name, probe.Name) {
			return nil, fmt.Errorf("the cluster already has a machine named %s, choose another name", m.Name)
		}
		last = max(last, m.ID)
	}
	m := Member{ID: last + 1, Name: probe.Name, Role: r.Role, Key: r.Key, Endpoint: r.Endpoint, Addr: memberAddr(c.Net, last+1)}
	if err := createMember(ctx, c, m); err != nil {
		return nil, err
	}
	c.Members = append(members, m)
	if err := n.applyMembers(c); err != nil {
		return nil, err
	}
	out := Cluster{Net: c.Net, Self: m.ID, Alias: c.Alias, Members: c.Members}
	if m.data() {
		sec := *c.Secrets
		sec.SharedFiles = sharedFileData()
		out.Secrets = &sec
	}
	log.Printf("cluster: %s (%s) joined as %s", m.Name, m.Role, m.node())
	return &JoinReply{Network: s.Network, Lightning: s.Lightning, Cluster: out}, nil
}

// Join makes this new machine a member. send delivers the request to the
// inviting member over a connection that is already verified.
func (n *Node) Join(ctx context.Context, setup api.Setup, send func(JoinRequest) (*JoinReply, error)) (api.SetupReply, error) {
	if n.Setup() != nil {
		return api.SetupReply{}, errors.New("only a new machine can join; this one is already set up")
	}
	if !dataReady() {
		return api.SetupReply{}, errors.New("the data disk is not ready")
	}
	role := setup.Chain
	if role != "witness" {
		if err := CheckSetup(&setup); err != nil {
			return api.SetupReply{}, err
		}
	}
	ep, err := endpoint()
	if err != nil {
		return api.SetupReply{}, err
	}
	private, public, err := wgKey()
	if err != nil {
		return api.SetupReply{}, err
	}
	if err := makeDirs(); err != nil {
		return api.SetupReply{}, err
	}
	total, _ := disk()
	r, err := send(JoinRequest{Name: setup.Name, Role: role, Key: public, Endpoint: ep, Knows: []string{"cln"},
		AcceptTestBuild: setup.AcceptTestBuild, PruneGB: setup.PruneGB, DiskGB: total / 1e9})
	if err != nil {
		return api.SetupReply{}, err
	}
	// The member has checked this; the own confirmation counts all the same.
	if err := checkJoinNetwork(r.Network, setup.AcceptTestBuild); err != nil {
		return api.SetupReply{}, err
	}
	c := &r.Cluster
	c.Private = private
	if c.self() == nil {
		return api.SetupReply{}, errors.New("the cluster sent an incomplete answer")
	}
	if c.Secrets != nil {
		if err := writeSecret("lnd-wallet-password", c.Secrets.WalletPassword); err != nil {
			return api.SetupReply{}, err
		}
		if err := writeSharedFiles(c.Secrets.SharedFiles); err != nil {
			return api.SetupReply{}, err
		}
		c.Secrets.SharedFiles = nil
	}
	setup.Network, setup.Lightning = r.Network, cmpOr(r.Lightning, "lnd")
	if err := n.saveCluster(c); err != nil {
		return api.SetupReply{}, err
	}
	reply := api.SetupReply{Encrypt: setup.Encrypt}
	if setup.Encrypt != "" && setup.Encrypt != "off" {
		key, err := stageEncryption(&setup)
		if err != nil {
			return api.SetupReply{}, err
		}
		reply.RecoveryKey = key
		rebootSoon()
	}
	setup.EncryptPass, setup.EncryptPin = "", ""
	if err := n.saveSetup(setup); err != nil {
		return api.SetupReply{}, err
	}
	return reply, nil
}

// RemoveMember takes a machine out for good, usually a broken one.
func (n *Node) RemoveMember(ctx context.Context, name string) error {
	c := n.Cluster()
	if c == nil {
		return errors.New("this machine is not in a cluster")
	}
	for _, m := range c.Members {
		if !strings.EqualFold(m.Name, name) && m.node() != name {
			continue
		}
		leader, err := leaderName(ctx, c)
		if err != nil {
			return err
		}
		if leader == m.node() {
			return errors.New("this is the active machine; switch over to another one first")
		}
		if m.ID == c.Self {
			return errors.New("remove this machine from another member")
		}
		if err := etcdRemove(ctx, c, m); err != nil {
			return err
		}
		if err := etcdDelete(ctx, c, memberKey+m.node()); err != nil {
			return err
		}
		n.wake()
		return nil
	}
	return fmt.Errorf("no machine named %s", name)
}

// applyMembers stores a new member list and brings network and firewall in line.
func (n *Node) applyMembers(c *Cluster) error {
	if err := n.saveCluster(c); err != nil {
		return err
	}
	return applyNetwork(c)
}

func wgConfig(c *Cluster) string {
	var b strings.Builder
	fmt.Fprintf(&b, "[Interface]\nPrivateKey = %s\nListenPort = %s\n", c.Private, wgPort)
	for _, m := range c.Members {
		if m.ID != c.Self {
			fmt.Fprintf(&b, "\n[Peer]\nPublicKey = %s\nAllowedIPs = %s/128\nEndpoint = %s\nPersistentKeepalive = 10\n", m.Key, m.Addr, m.Endpoint)
		}
	}
	return b.String()
}

// firewallConfig fills the sets of /etc/nftables.conf: who may reach the votes,
// and who may reach database, Patroni and the peer API.
func firewallConfig(c *Cluster) string {
	var all, data []string
	for _, m := range c.Members {
		all = append(all, m.Addr)
		if m.data() {
			data = append(data, m.Addr)
		}
	}
	t := "flush set inet raitaro cluster_all\nflush set inet raitaro cluster_data\n"
	t += "add element inet raitaro cluster_all { " + strings.Join(all, ", ") + " }\n"
	if len(data) > 0 {
		t += "add element inet raitaro cluster_data { " + strings.Join(data, ", ") + " }\n"
	}
	return t
}

func run(stdin string, name string, args ...string) error {
	cmd := exec.Command(name, args...)
	cmd.Stdin = strings.NewReader(stdin)
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("%s %s: %s", name, args[0], strings.TrimSpace(string(out)))
	}
	return nil
}

func applyNetwork(c *Cluster) error {
	path := "/run/raitaro/wg.conf"
	_, linkErr := net.InterfaceByName(wgIface)
	changed, err := WriteFile(path, []byte(wgConfig(c)), 0o600, 0, 0)
	if err != nil {
		return err
	}
	if linkErr != nil {
		if err := run("", "ip", "link", "add", wgIface, "type", "wireguard"); err != nil {
			return err
		}
	}
	if changed || linkErr != nil {
		if err := run("", "wg", "syncconf", wgIface, path); err != nil {
			return err
		}
		if err := run("", "ip", "-6", "addr", "replace", c.self().Addr+"/64", "dev", wgIface, "nodad"); err != nil {
			return err
		}
		if err := run("", "ip", "link", "set", wgIface, "mtu", "1420", "up"); err != nil {
			return err
		}
	}
	return run(firewallConfig(c), "nft", "-f", "-")
}

func etcdEnv(c *Cluster) string {
	me := c.self()
	var initial []string
	for _, m := range c.Members {
		if m.Vote != voteNone {
			initial = append(initial, fmt.Sprintf("%s=http://[%s]:2380", m.node(), m.Addr))
		}
	}
	state := "existing"
	if c.Founder {
		state, initial = "new", []string{fmt.Sprintf("%s=http://[%s]:2380", me.node(), me.Addr)}
	}
	peer, client := fmt.Sprintf("http://[%s]:2380", me.Addr), fmt.Sprintf("http://[%s]:2379", me.Addr)
	return strings.Join([]string{
		"ETCD_NAME=" + me.node(), "ETCD_DATA_DIR=/data/etcd/votes",
		"ETCD_LISTEN_PEER_URLS=" + peer, "ETCD_INITIAL_ADVERTISE_PEER_URLS=" + peer,
		"ETCD_LISTEN_CLIENT_URLS=" + client, "ETCD_ADVERTISE_CLIENT_URLS=" + client,
		"ETCD_INITIAL_CLUSTER=" + strings.Join(initial, ","), "ETCD_INITIAL_CLUSTER_STATE=" + state,
		"ETCD_INITIAL_CLUSTER_TOKEN=raitaro", "ETCD_AUTO_COMPACTION_RETENTION=1", "ETCD_LOG_LEVEL=warn", "",
	}, "\n")
}

func patroniConf(c *Cluster) ([]byte, error) {
	type m = map[string]any
	me := c.self()
	var hosts []string
	for _, v := range c.Members {
		if v.Vote == voteMember {
			hosts = append(hosts, fmt.Sprintf("[%s]:2379", v.Addr))
		}
	}
	sec := c.Secrets
	conf := m{
		"scope": "raitaro", "namespace": "/service/", "name": me.node(),
		"restapi": m{
			"listen": fmt.Sprintf("[%s]:8008", me.Addr), "connect_address": fmt.Sprintf("[%s]:8008", me.Addr),
			"authentication": m{"username": "raitaro", "password": sec.Patroni},
		},
		"etcd3": m{"hosts": hosts},
		"bootstrap": m{"dcs": m{
			"ttl": 20, "loop_wait": 5, "retry_timeout": 5,
			// A commit counts once the standby has it. Without a standby the
			// primary goes on alone; the other one can then not take over
			// before it has caught up.
			"synchronous_mode": true,
			stopTimeoutKey:     stopTimeout,
			"postgresql":       m{"use_pg_rewind": true, "use_slots": true, "parameters": m{"max_connections": 200}},
		}},
		"postgresql": m{
			"listen": fmt.Sprintf("[%s]:5432", me.Addr), "connect_address": fmt.Sprintf("[%s]:5432", me.Addr),
			"data_dir": "/data/postgres/17", "bin_dir": "/usr/lib/postgresql/17/bin", "pgpass": "/run/raitaro-pg/.pgpass",
			"use_unix_socket": true, "use_unix_socket_repl": false,
			"authentication": m{
				"superuser":   m{"username": "postgres"},
				"replication": m{"username": "replicator", "password": sec.Replication},
				"rewind":      m{"username": "rewind", "password": sec.Rewind},
			},
			"pg_hba": []string{
				"local all postgres peer", "local lnd lnd peer", "local cln cln peer", appHBA,
				"host replication replicator " + c.Net + "/64 scram-sha-256",
				"host postgres rewind " + c.Net + "/64 scram-sha-256",
			},
			"remove_data_directory_on_rewind_failure": true, "remove_data_directory_on_diverged_timelines": true,
			// Settings kept in etcd can be changed by whoever controls a voter.
			// What could run a command is therefore fixed here: local wins.
			"create_replica_methods": []string{"basebackup"}, "basebackup": []any{m{"checkpoint": "fast"}},
			"callbacks": m{}, "recovery_conf": m{}, "pre_promote": "", "before_stop": "", "pg_ctl_timeout": 60,
			"parameters": m{
				"unix_socket_directories": "/run/raitaro-pg", "password_encryption": "scram-sha-256",
				"synchronous_commit": "on", "fsync": "on", "full_page_writes": "on",
				"archive_mode": "off", "archive_command": "", "archive_library": "", "restore_command": "",
				"archive_cleanup_command": "", "recovery_end_command": "", "ssl_passphrase_command": "",
				"shared_preload_libraries": "", "session_preload_libraries": "", "local_preload_libraries": "",
				"dynamic_library_path": "$libdir", "jit": "off", "logging_collector": "off",
			},
		},
		"watchdog": m{"mode": "automatic", "device": "/dev/watchdog", "safety_margin": 5},
		"tags":     m{"nofailover": false, "noloadbalance": false, "clonefrom": false},
	}
	return json.MarshalIndent(conf, "", "  ") // JSON is YAML
}

// reconcileCluster keeps WireGuard, etcd and the member list in order.
func (n *Node) reconcileCluster(ctx context.Context) error {
	c := n.Cluster()
	if c == nil {
		return nil
	}
	if err := applyNetwork(c); err != nil {
		return err
	}
	if c.self().Vote != voteNone {
		uid, gid, err := ids("etcd")
		if err != nil {
			return err
		}
		// Only read at the very first start; etcd then knows the cluster itself.
		if _, err := os.Stat("/data/etcd/votes/member"); err != nil {
			if _, err := WriteFile("/data/etcd/etcd.env", []byte(etcdEnv(c)), 0o600, uid, gid); err != nil {
				return err
			}
		}
		if err := ensureStarted(ctx, unitEtcd); err != nil {
			return err
		}
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	members, _, err := readMembers(ctx, c)
	if err != nil {
		return fmt.Errorf("no majority in the cluster: %w", err)
	}
	if len(members) == 0 && c.Founder {
		return createMember(ctx, c, *c.self())
	}
	next := c.copy()
	next.Members = members
	me := next.self()
	if me == nil {
		n.removed.Store(true)
		return errors.New("this machine was removed from the cluster; install it again to rejoin")
	}
	if ep, err := endpoint(); err == nil && me.Endpoint != ep {
		me.Endpoint = ep // a new address from the router
		if err := etcdPut(ctx, c, memberKey+me.node(), *me); err != nil {
			return err
		}
	}
	if !slices.Equal(next.Members, c.Members) {
		if err := n.applyMembers(next); err != nil {
			return err
		}
	}
	// The virtual IP belongs to the active machine, so a wallet that uses the
	// address always reaches the node that runs lnd.
	if vip, err := clusterVip(ctx, c); err == nil {
		if err := ensureVIP(vip, n.Active()); err != nil {
			return err
		}
	}
	if n.Active() {
		return manageVotes(ctx, next)
	}
	return nil
}

// votesWanted: one or an odd number from three up. Two voters would be worse
// than one, because losing either stops both.
func votesWanted(members int) int {
	switch {
	case members >= 5:
		return 5
	case members >= 3:
		return 3
	}
	return 1
}

// manageVotes lets new members vote, one at a time: first as a learner that
// copies the state, then, once it has caught up, as a voter.
func manageVotes(ctx context.Context, c *Cluster) error {
	for _, m := range c.Members {
		if m.Vote == voteLearner {
			ok, err := etcdPromote(ctx, c, m)
			if err != nil || !ok {
				return err
			}
			m.Vote = voteMember
			return etcdPut(ctx, c, memberKey+m.node(), m)
		}
	}
	voters := 0
	for _, m := range c.Members {
		if m.Vote == voteMember {
			voters++
		}
	}
	if voters >= votesWanted(len(c.Members)) {
		return nil
	}
	for _, m := range c.Members {
		if m.Vote == voteNone {
			if err := etcdAddLearner(ctx, c, m); err != nil {
				return err
			}
			m.Vote = voteLearner
			return etcdPut(ctx, c, memberKey+m.node(), m)
		}
	}
	return nil
}

// Files every member needs identical: lnd's outside the database, and the
// web certificate. Wallets and peers notice nothing after a switch, and a
// wallet sees the same fingerprint on any machine.
var sharedFiles = []string{"tls.cert", "tls.key", "v3_onion_private_key"}

var macaroonRe = regexp.MustCompile(`^data/chain/bitcoin/[a-z0-9]+/[a-z]+\.macaroon$`)

func sharedFileData() map[string][]byte {
	out := map[string][]byte{}
	for _, name := range sharedFiles {
		if data, err := os.ReadFile(filepath.Join(lndDir, name)); err == nil {
			out[name] = data
		}
	}
	if data, err := os.ReadFile(webPem); err == nil {
		out["web.pem"] = data
	}
	if data, err := os.ReadFile(SignInFile); err == nil {
		out["signin"] = data
	}
	if data, err := os.ReadFile(backupFile); err == nil {
		out["backup"] = data
	}
	if data, err := os.ReadFile(notifyFile); err == nil {
		out["notify"] = data
	}
	if data, err := os.ReadFile(purseFile); err == nil {
		out["purse"] = data
	}
	if data, err := os.ReadFile(storesConf); err == nil {
		out["stores"] = data
	}
	if data, err := os.ReadFile(deskFile); err == nil {
		out["desk"] = data
	}
	if data, err := os.ReadFile(releaseConf); err == nil {
		out["release"] = data
	}
	// lnd writes its macaroons once; without them the apps of a standby could
	// not be set up before it was active for the first time.
	names, _ := filepath.Glob(lndDir + "/data/chain/bitcoin/*/*.macaroon")
	for _, name := range names {
		if data, err := os.ReadFile(name); err == nil {
			rel, _ := filepath.Rel(lndDir, name)
			out[rel] = data
		}
	}
	for _, network := range []string{"mainnet", "signet", "regtest"} {
		maps.Copy(out, clnSharedData(network))
	}
	return out
}

func writeSharedFiles(files map[string][]byte) error {
	lndUid, lndGid, err := ids("lnd")
	if err != nil {
		return err
	}
	for name, data := range files {
		if len(data) == 0 {
			continue
		}
		if name == "web.pem" {
			if _, err := WriteFile(webPem, data, 0o600, 0, 0); err != nil {
				return err
			}
			continue
		}
		if name == "signin" { // the server merges it with its own (server/signinroutes.go)
			if _, err := WriteFile(PeerSignIn, data, 0o600, 0, 0); err != nil {
				return err
			}
			continue
		}
		if path, ok := map[string]string{"backup": backupFile, "notify": notifyFile, "purse": purseFile, "stores": storesConf, "desk": deskFile, "release": releaseConf}[name]; ok {
			if _, err := WriteFile(path, data, 0o600, 0, 0); err != nil {
				return err
			}
			continue
		}
		if ok, err := takeClnFile(name, data); err != nil {
			return err
		} else if ok {
			continue
		}
		if macaroonRe.MatchString(name) {
			for d := filepath.Dir(name); d != "."; d = filepath.Dir(d) {
				defer os.Chown(filepath.Join(lndDir, d), lndUid, lndGid)
			}
			if err := os.MkdirAll(filepath.Join(lndDir, filepath.Dir(name)), 0o700); err != nil {
				return err
			}
		} else if !slices.Contains(sharedFiles, name) {
			continue // from a newer version
		}
		if _, err := WriteFile(filepath.Join(lndDir, name), data, 0o600, lndUid, lndGid); err != nil {
			return err
		}
	}
	return nil
}

// pullSharedFiles: a standby copies them from the active member.
func pullSharedFiles(ctx context.Context, c *Cluster) error {
	leader, err := leaderName(ctx, c)
	if err != nil {
		return err
	}
	for _, m := range c.Members {
		if m.node() == leader && m.ID != c.Self {
			var files map[string][]byte
			if err := callPeer(ctx, c, m, "GET", "/files", nil, &files); err != nil {
				return err
			}
			return writeSharedFiles(files)
		}
	}
	return nil
}

// SpreadFiles makes the other machines take the shared files now, so that a
// changed setting is there before the next switch. Who misses it asks again soon.
func (n *Node) SpreadFiles(ctx context.Context) {
	c := n.Cluster()
	if c == nil || c.Secrets == nil {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 6*time.Second)
	defer cancel()
	var wg sync.WaitGroup
	for _, m := range c.Members {
		if m.data() && m.ID != c.Self {
			wg.Go(func() { callPeer(ctx, c, m, "POST", "/files/pull", struct{}{}, nil) })
		}
	}
	wg.Wait()
}

// Switchover hands the active role to another member, with lnd stopped cleanly.
func (n *Node) Switchover(ctx context.Context, target string) error {
	c := n.Cluster()
	if c == nil {
		return errors.New("this machine is not in a cluster")
	}
	if c.Secrets == nil {
		return errors.New("a witness cannot do this; use one of the other machines")
	}
	leader, err := leaderName(ctx, c)
	if err != nil {
		return err
	}
	var to *Member
	for _, m := range c.Members {
		if target == "" && m.data() && m.node() != leader || target != "" && (strings.EqualFold(m.Name, target) || m.node() == target) {
			to = &m
			break
		}
	}
	if to == nil || !to.data() {
		return errors.New("no such machine, or it cannot take over")
	}
	if to.node() == leader {
		return fmt.Errorf("%s is already active", to.Name)
	}
	if c.self().node() != leader {
		for _, m := range c.Members {
			if m.node() == leader {
				return callPeer(ctx, c, m, "POST", "/switchover", map[string]string{"to": to.node()}, nil)
			}
		}
		return errors.New("no machine is active right now")
	}
	if standby, err := syncStandby(ctx, c); err != nil || !slices.Contains(standby, to.node()) {
		return fmt.Errorf("%s has not caught up yet", to.Name)
	}
	n.switching.Store(true)
	defer func() { n.handedOver.Store(false); n.switching.Store(false); n.wake() }()
	n.handApps(ctx, c, *to)
	if err := systemctl(ctx, "stop", unitLnd, unitCln); err != nil {
		return err
	}
	n.handedOver.Store(true)
	n.gate.end(n.gate.begin(), false)
	body, _ := json.Marshal(map[string]string{"leader": leader, "candidate": to.node()})
	req, err := http.NewRequestWithContext(ctx, "POST", fmt.Sprintf("http://[%s]:8008/switchover", c.self().Addr), strings.NewReader(string(body)))
	if err != nil {
		return err
	}
	req.SetBasicAuth("raitaro", c.Secrets.Patroni)
	res, err := (&http.Client{Timeout: 90 * time.Second}).Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("the switch was refused (%s)", res.Status)
	}
	return nil
}

// ClusterStatus describes all members as seen from here.
func (n *Node) ClusterStatus(ctx context.Context) *api.Cluster {
	c := n.Cluster()
	if c == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	out := &api.Cluster{Members: []api.Member{}}
	leader, err := leaderName(ctx, c)
	out.Majority = err == nil
	standby, _ := syncStandby(ctx, c)
	vip, _ := clusterVip(ctx, c)
	out.Vip = vip
	online := make([]bool, len(c.Members))
	done := make(chan struct{})
	for i, m := range c.Members {
		go func() {
			defer func() { done <- struct{}{} }()
			port := peerPort
			if !m.data() {
				port = "2379"
			}
			d := net.Dialer{Timeout: 1500 * time.Millisecond}
			if conn, err := d.DialContext(ctx, "tcp", net.JoinHostPort(m.Addr, port)); err == nil {
				conn.Close()
				online[i] = true
			}
		}()
	}
	for range c.Members {
		<-done
	}
	var live map[string]bool
	if c.Secrets == nil {
		live, _ = liveData(ctx, c)
	}
	data, standbys, voters := 0, 0, 0
	for i, m := range c.Members {
		s := api.Member{Name: m.Name, ID: m.node(), Role: m.Role, Self: m.ID == c.Self, Online: online[i] || m.ID == c.Self,
			Active: leader == m.node(), InSync: slices.Contains(standby, m.node()), Voter: m.Vote == voteMember}
		if c.Secrets == nil && m.data() && m.ID != c.Self {
			s.Online = s.Active || s.InSync || live[m.node()] // a witness may not ask the others
		}
		if s.Active {
			out.Active = m.Name
		}
		if s.Voter {
			voters++
		}
		if m.data() {
			data++
		}
		if s.InSync {
			standbys++
		}
		out.Members = append(out.Members, s)
	}
	switch {
	case !out.Majority:
		out.Warnings = append(out.Warnings, "no majority: Lightning stays off until more machines are back")
	case leader == "":
		out.Warnings = append(out.Warnings, "no machine is active right now")
	}
	if out.Majority && standbys == 0 {
		out.Warnings = append(out.Warnings, "no machine could take over right now")
	}
	if voters < 3 {
		out.Warnings = append(out.Warnings, "failover needs at least three machines, one of them may be a witness")
	}
	return out
}
