// Package node runs the services of one Raitaro machine. It is the only place
// that starts or stops bitcoind, Postgres and lnd.
package node

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"raitaro/internal/api"
	"raitaro/internal/release"
)

const (
	StateDir   = "/var/lib/raitaro"
	dataDir    = "/data"
	secretsDir = dataDir + "/raitaro/secrets"
	lndDir     = dataDir + "/lnd"
	webPem     = StateDir + "/private/web.pem"

	// Who is signed in, and how one can: for the package server.
	SignInFile = StateDir + "/private/sessions.json"
	PeerSignIn = StateDir + "/private/sessions.peer.json"

	unitBitcoin  = "bitcoind.service"
	unitPostgres = "raitaro-postgres.service"
	unitLnd      = "lnd.service"

	lndUID = "871" // fixed in image/mkosi.postinst.chroot
)

// LogUnits are the services whose log a client may read.
var LogUnits = map[string]string{
	"bitcoind": unitBitcoin, "postgres": unitPostgres, "lnd": unitLnd, "cln": unitCln,
	"tor": "tor@default.service", "raitarod": "raitarod.service", "etcd": unitEtcd,
}

type Node struct {
	outside string // see OutsideAddress
	usage   usage  // resources.go
	Version string

	Gatekeeper Gatekeeper // set before it runs, see appgate.go

	mu           sync.Mutex // guards the fields below
	setup        *api.Setup
	diskProblems []string
	problems     []string
	seed         *pendingSeed

	fundMu  sync.Mutex // guards funding
	funding *funding   // a channel that waits for a payment from elsewhere

	cluster *Cluster

	fingerprint string       // of the certificate that is served; see SetFingerprint
	confirmed   atomic.Int64 // when this machine was last confirmed as active, on the clock of lease.go
	switching   atomic.Bool  // a planned switch is running: do not start lnd
	handedOver  atomic.Bool  // lnd is stopped, another machine is about to start it
	removed     atomic.Bool

	lastAccess   string // the access chain last applied, see firewall.go
	lastAccessAt time.Time
	dbReady      string      // the database that is there; only touched by Run
	clnWaits     atomic.Bool // a new Core Lightning wallet waits for the chain, see clnUsed
	clnDB        atomic.Bool // its database is there, a wallet can be made
	lastFiles    time.Time

	walletMu sync.Mutex // one wallet operation at a time
	opMu     sync.Mutex // Run against a change of the whole setup
	kick     chan struct{}
	gate     *gate

	updating      atomic.Bool // this process is writing an update right now
	healthPending atomic.Bool // the health check of the new system was started
	updateMu      sync.Mutex  // one update at a time

	appMu   sync.Mutex             // guards appJobs
	appJobs map[string]*api.AppJob // what is happening to an app right now, or why it failed; see apps.go

	bitcoin recentBitcoin // for Status, see backend.go

	appKick     chan struct{}     // makes runPlacements look again now, see place.go
	appTries    map[string]appTry // guarded by appMu
	dataMu      sync.Map          // app -> *sync.Mutex, see holdData
	synced      sync.Map          // app -> digest of the data last copied from the active machine
	pullMu      sync.Mutex        // one round of copies at a time, see pull.go
	filesMu     sync.Mutex        // one copy of the shared files at a time
	pullStop    atomic.Pointer[context.CancelFunc]
	copies      sync.Map   // set -> copyState
	blocks      blockCache // of large files of the copies
	storesMu    sync.Mutex // the settings of the stores, see stores.go
	refreshMu   sync.Mutex
	storeStates sync.Map   // store -> storeState
	storageMu   sync.Mutex // one change of the disks at a time

	backupMu       sync.Mutex // one change of its settings at a time, see backup.go
	backupLogMu    sync.Mutex
	backupJobMu    sync.Mutex // guards backupJob
	backupJob      *api.BackupJob
	backupProblems []string // guarded by mu

	netMu    sync.Mutex        // gives out network numbers, see packages.go
	offers   map[string]*offer // only touched by reconcile
	offersMu sync.Mutex

	releaseMu   sync.Mutex // the settings and the newest version, see release.go
	releaseKick chan struct{}
	loading     atomic.Bool
	rolling     atomic.Pointer[release.Release] // what the other machines may take from here
	loaded      atomic.Int64                    // bytes of the release that is being loaded
	loadError   atomic.Pointer[string]          // why this machine cannot install it
	chain       chainView
	loadNote    atomic.Pointer[string] // why loading does not go on right now
	rollMine    rollState              // guarded by mu
}

// SetFingerprint records the fingerprint of the certificate being served, for
// the console and the status. Members share one certificate; a pulled one is
// picked up by the server and reported here.
func (n *Node) SetFingerprint(fp string) {
	n.mu.Lock()
	n.fingerprint = fp
	n.mu.Unlock()
}

func New(version string) (*Node, error) {
	n := &Node{Version: version, kick: make(chan struct{}, 1), appKick: make(chan struct{}, 1), releaseKick: make(chan struct{}, 1), gate: newGate(), bitcoin: recentBitcoin{ask: bitcoinStatus}}
	var err error
	if n.cluster, err = loadCluster(); err != nil {
		return nil, err
	}
	data, err := os.ReadFile(StateDir + "/node.json")
	if errors.Is(err, os.ErrNotExist) {
		return n, nil
	}
	if err != nil {
		return nil, err
	}
	s := &api.Setup{}
	if err := json.Unmarshal(data, s); err != nil {
		return nil, fmt.Errorf("node.json: %w", err)
	}
	if s.Chain != "witness" {
		if err := CheckSetup(s); err != nil {
			return nil, fmt.Errorf("node.json: %w", err)
		}
	}
	n.setup = s
	return n, nil
}

func (n *Node) Setup() *api.Setup {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.setup == nil {
		return nil
	}
	s := *n.setup
	return &s
}

// checkDisk refuses a data disk that is too small for what it has to hold.
func checkDisk(chain, network string, pruneGB int, total uint64) error {
	switch {
	// Chainstate, indexes, database and logs need room next to the blocks.
	case chain == "prune" && network != "regtest" && total < uint64(pruneGB+20)*1e9:
		return fmt.Errorf("the data disk has %d GB; keeping %d GB of blocks needs at least %d GB", total/1e9, pruneGB, pruneGB+20)
	// The whole chain, and the database of the wallet on the same disk.
	case chain == "full" && network == "mainnet" && total < uint64(MinMainnetFullGB)*1e9:
		return fmt.Errorf("the data disk has %d GB; a full mainnet node needs at least %d GB", total/1e9, MinMainnetFullGB)
	}
	return nil
}

// Configure stores the choices of the first setup. It works once.
func (n *Node) Configure(s api.Setup) (api.SetupReply, error) {
	if err := CheckSetup(&s); err != nil {
		return api.SetupReply{}, err
	}
	if !dataReady() {
		return api.SetupReply{}, errors.New("the data disk is not ready")
	}
	total, _ := disk()
	if err := checkDisk(s.Chain, s.Network, s.PruneGB, total); err != nil {
		return api.SetupReply{}, err
	}
	reply := api.SetupReply{Encrypt: s.Encrypt}
	if s.Encrypt != "" && s.Encrypt != "off" {
		// The plan goes before the setup is stored: if it fails, the
		// machine is still plain and the setup can be run again. The
		// encryption itself happens early on the next boot.
		key, err := stageEncryption(&s)
		if err != nil {
			return api.SetupReply{}, err
		}
		reply.RecoveryKey = key
		rebootSoon()
	}
	s.EncryptPass, s.EncryptPin = "", ""
	noCount := s.NoCount
	s.NoCount = false // it has a place of its own
	if err := n.saveSetup(s); err != nil {
		return api.SetupReply{}, err
	}
	if noCount {
		if err := n.changeRelease(func(s *releaseState) error { s.NoCount = true; return nil }); err != nil {
			return api.SetupReply{}, err
		}
	}
	return reply, nil
}

func (n *Node) saveSetup(s api.Setup) error {
	s.Wallet = false // a machine that is set up now has no wallet yet
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.setup != nil {
		return errors.New("this node is already set up")
	}
	if err := writeSetup(&s); err != nil {
		return err
	}
	n.setup = &s
	n.wake()
	return nil
}

// writeSetup stores the choices of this machine.
func writeSetup(s *api.Setup) error {
	data, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	_, err = WriteFile(StateDir+"/node.json", append(data, '\n'), 0o600, 0, 0)
	return err
}

// wake makes Run look again now.
func (n *Node) wake() {
	select {
	case n.kick <- struct{}{}:
	default:
	}
}

// Run keeps the services in the wanted state until ctx ends.
func (n *Node) Run(ctx context.Context) {
	if err := dropStalePlan(); err != nil {
		log.Printf("the plan to encrypt the disks: %v", err)
	}
	go n.runLease(ctx)
	go n.watchUpdate(ctx)
	go n.watchLnd(ctx)
	go n.watchMetrics(ctx)
	go n.watchUsage(ctx)
	go func() {
		upstream := func() string {
			if s := n.Setup(); s != nil && s.Network != "regtest" {
				return "127.0.0.1:9050" // Tor
			}
			return ""
		}
		if err := n.serveSocks(ctx, upstream); err != nil && ctx.Err() == nil {
			log.Fatalf("gate: %v", err)
		}
	}()
	go func() {
		if err := n.serveRPC(ctx); err != nil && ctx.Err() == nil {
			log.Fatalf("gate: %v", err)
		}
	}()
	go func() {
		if err := n.serveIn(ctx); err != nil && ctx.Err() == nil {
			log.Fatalf("gate: %v", err)
		}
	}()
	go n.runPeer(ctx)
	go n.runPlacements(ctx)
	go n.watchStorage(ctx)
	go n.watchFullDisk(ctx)
	go n.watchPatroni(ctx)
	go n.watchBackups(ctx)
	go n.watchTroubles(ctx)
	go n.watchStores(ctx)
	go n.watchRelease(ctx)
	go n.watchTailnetCert(ctx)
	go n.serveReleases(ctx)
	go runAppDB(ctx)
	for {
		n.opMu.Lock()
		err := n.reconcile(ctx)
		n.opMu.Unlock()
		n.mu.Lock()
		old := n.problems
		n.problems = nil
		if err != nil {
			n.problems = []string{err.Error()}
		}
		if err != nil && !slices.Equal(old, n.problems) {
			log.Printf("reconcile: %v", err)
		}
		n.mu.Unlock()
		select {
		case <-ctx.Done():
			return
		case <-n.kick:
		case <-time.After(5 * time.Second):
		}
	}
}

func (n *Node) reconcile(ctx context.Context) error {
	s := n.Setup()
	if s == nil {
		return nil
	}
	if !dataReady() {
		return errors.New("the data disk is not mounted")
	}
	if err := makeDirs(); err != nil {
		return err
	}
	fwErr := errors.Join(n.reconcileFirewall(s), n.reconcileOffers(ctx))
	return errors.Join(n.reconcileNode(ctx, s), fwErr)
}

func (n *Node) reconcileNode(ctx context.Context, s *api.Setup) error {
	// A cluster without a majority still keeps its chain and database running,
	// so its error is reported last.
	clusterErr := n.reconcileCluster(ctx)
	c := n.Cluster()
	if c != nil && !c.self().data() {
		return clusterErr
	}
	if n.removed.Load() {
		return errors.Join(clusterErr, systemctl(ctx, "stop", unitPostgres))
	}
	if err := n.reconcileServices(ctx, s, c); err != nil {
		return err
	}
	return clusterErr
}

func (n *Node) reconcileServices(ctx context.Context, s *api.Setup, c *Cluster) error {
	changed, err := writeConfigs(s, c)
	if err != nil {
		return err
	}
	for _, unit := range changed {
		if unitState(unit) != "active" {
			continue
		}
		verb := "restart"
		if unit == unitPostgres {
			verb = "reload" // Patroni reads its file again
		}
		if err := systemctl(ctx, verb, "--no-block", unit); err != nil {
			return err
		}
	}
	if err := ensureStarted(ctx, unitPostgres); err != nil {
		return err
	}
	if err := ensureStarted(ctx, unitBitcoin); err != nil {
		return err
	}
	if !n.Active() {
		if c != nil && time.Since(n.lastFiles) > 30*time.Second {
			ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
			defer cancel()
			if pullSharedFiles(ctx, c) == nil {
				n.lastFiles = time.Now()
			}
		}
		return nil
	}
	unit, other := lightningUnits(s)
	if unitState(other) == "active" { // chosen anew, before there was a wallet
		if err := systemctl(ctx, "stop", other); err != nil {
			return err
		}
	}
	if db := cmpOr(s.Lightning, "lnd"); n.dbReady != db {
		if err := ensureDatabase(ctx, db); err != nil {
			return err
		}
		n.dbReady = db
		n.clnDB.Store(db == "cln")
	}
	if unit == unitCln && !exists(clnKey(s.Network)) {
		return nil // it would make a key of its own
	}
	if unit == unitCln {
		if err := clnGoOn(ctx, s.Network); err != nil {
			return err
		}
	}
	b := bitcoinStatus(ctx)
	if !b.Ready || n.switching.Load() || !n.Active() {
		return nil
	}
	if unit == unitCln && b.Syncing {
		used, err := clnUsed(ctx)
		if err != nil {
			return err
		}
		if !used {
			n.clnWaits.Store(true)
			return nil
		}
	}
	n.clnWaits.Store(false)
	if state := unitState(unit); unit == unitCln && (state == "inactive" || state == "failed") {
		putClnMap(s.Network, s.Chain)
	}
	return ensureStarted(ctx, unit)
}

func writeConfigs(s *api.Setup, c *Cluster) (changed []string, err error) {
	password, err := secret("bitcoin-rpc")
	if err != nil {
		return nil, err
	}
	salt, err := secret("bitcoin-rpc-salt")
	if err != nil {
		return nil, err
	}
	write := func(unit, path, content, owner string) {
		if err != nil {
			return
		}
		uid, gid, e := ids(owner)
		if e != nil {
			err = e
			return
		}
		c, e := WriteFile(path, []byte(content), 0o640, uid, gid)
		err = e
		if c && unit != "" {
			changed = append(changed, unit)
		}
	}
	write(unitBitcoin, dataDir+"/bitcoin/bitcoin.conf", bitcoinConf(s, rpcAuth("raitaro", password, salt), ramMB()), "bitcoin")
	write("", secretsDir+"/bitcoin-cli.conf", bitcoinCliConf(s, password), "root")
	alias := lndAlias(s, c)
	if c != nil {
		conf, e := patroniConf(c)
		if e != nil {
			return nil, e
		}
		write(unitPostgres, dataDir+"/postgres/patroni.yml", string(conf), "postgres")
	}
	onion := ""
	if c == nil { // see onion.go: no onion for a cluster yet
		onion = lndOnion()
	}
	if s.Lightning == "cln" {
		write(unitCln, clnDir+"/config", clnConf(s, alias, password, onion), "cln")
		return changed, err
	}
	write(unitLnd, lndDir+"/lnd.conf", lndConf(s, alias, password, onion), "lnd")
	if err != nil {
		return nil, err
	}
	walletPw, err := secret("lnd-wallet-password")
	if err != nil {
		return nil, err
	}
	// No newline: lnd trims it when unlocking but not when creating the wallet.
	write("", lndDir+"/.wallet-password", walletPw, "lnd")
	return changed, err
}

func makeDirs() error {
	for _, d := range []struct {
		path, owner string
		mode        os.FileMode
	}{
		{dataDir + "/raitaro", "root", 0o700},
		{secretsDir, "root", 0o700},
		{dataDir + "/bitcoin", "bitcoin", 0o750},
		{dataDir + "/postgres", "postgres", 0o700},
		{lndDir, "lnd", 0o750},
		{clnDir, "cln", 0o750},
		{dataDir + "/etcd", "etcd", 0o700},
	} {
		uid, gid, err := ids(d.owner)
		if err != nil {
			return err
		}
		if err := os.MkdirAll(d.path, d.mode); err != nil {
			return err
		}
		if err := errors.Join(os.Chown(d.path, uid, gid), os.Chmod(d.path, d.mode)); err != nil {
			return err
		}
	}
	return nil
}

// secret returns a random value that is made once and then kept.
func secret(name string) (string, error) {
	path := filepath.Join(secretsDir, name)
	data, err := os.ReadFile(path)
	if err == nil && len(data) > 0 {
		return strings.TrimSpace(string(data)), nil
	}
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	v := randomHex(32)
	_, err = WriteFile(path, []byte(v+"\n"), 0o600, 0, 0)
	return v, err
}

func ids(name string) (uid, gid int, err error) {
	u, err := user.Lookup(name)
	if err != nil {
		return 0, 0, err
	}
	uid, _ = strconv.Atoi(u.Uid)
	gid, _ = strconv.Atoi(u.Gid)
	return uid, gid, nil
}

func systemctl(ctx context.Context, args ...string) error {
	out, err := exec.CommandContext(ctx, "systemctl", args...).CombinedOutput()
	if err != nil {
		return fmt.Errorf("systemctl %s: %s", strings.Join(args, " "), strings.TrimSpace(string(out)))
	}
	return nil
}

func unitState(unit string) string {
	out, _ := exec.Command("systemctl", "show", "-P", "ActiveState", unit).Output()
	return strings.TrimSpace(string(out))
}

func ensureStarted(ctx context.Context, unit string) error {
	switch unitState(unit) {
	case "active", "activating", "reloading", "deactivating":
		return nil
	case "failed":
		if err := systemctl(ctx, "reset-failed", unit); err != nil {
			return err
		}
	}
	return systemctl(ctx, "start", "--no-block", unit)
}

func writeSecret(name, value string) error {
	_, err := WriteFile(filepath.Join(secretsDir, name), []byte(value+"\n"), 0o600, 0, 0)
	return err
}

// postgresReady reads the state Postgres writes into its lock file. Asking over
// the socket every second would fill the log.
func postgresReady() bool {
	data, err := os.ReadFile(dataDir + "/postgres/17/postmaster.pid")
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	return err == nil && len(lines) >= 8 && strings.TrimSpace(lines[7]) == "ready"
}

// psql runs SQL as superuser over the local socket and returns its output.
func psql(ctx context.Context, sql string) (string, error) {
	cmd := exec.CommandContext(ctx, "runuser", "-u", "postgres", "--",
		"psql", "-h", "/run/raitaro-pg", "-XAtq", "-v", "ON_ERROR_STOP=1", "-d", "postgres", "-f", "-")
	cmd.Dir = "/"
	cmd.Stdin = strings.NewReader(sql)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("database: %s", strings.TrimSpace(string(out)))
	}
	return strings.TrimSpace(string(out)), nil
}

// ensureDatabase makes a role and a database with the name of a Unix user.
func ensureDatabase(ctx context.Context, name string) error {
	// name is one of our constants, never user input.
	have, err := psql(ctx, "SELECT count(*) FROM pg_roles WHERE rolname='"+name+"'")
	if err != nil {
		return err
	}
	if have == "0" {
		if _, err := psql(ctx, "CREATE ROLE "+name+" LOGIN"); err != nil {
			return err
		}
	}
	have, err = psql(ctx, "SELECT count(*) FROM pg_database WHERE datname='"+name+"'")
	if err != nil {
		return err
	}
	if have == "0" {
		_, err = psql(ctx, "CREATE DATABASE "+name+" OWNER "+name)
	}
	return err
}

// dataReady: /data is a file system of its own, not an empty folder of the image.
func dataReady() bool {
	var root, data syscall.Stat_t
	if syscall.Stat("/", &root) != nil || syscall.Stat(dataDir, &data) != nil {
		return false
	}
	return root.Dev != data.Dev
}

func disk() (total, free uint64) {
	var s syscall.Statfs_t
	if !dataReady() || syscall.Statfs(dataDir, &s) != nil {
		return 0, 0
	}
	return s.Blocks * uint64(s.Bsize), s.Bavail * uint64(s.Bsize)
}

func sysinfo() (si syscall.Sysinfo_t) { syscall.Sysinfo(&si); return }

func ramMB() int {
	si := sysinfo()
	return int(si.Totalram * uint64(si.Unit) / (1 << 20))
}

// OutsideAddress is set where the machine cannot see how it is reached, because it
// stands behind another one: as a container (container/start.sh hands it over).
func (n *Node) OutsideAddress(a string) error {
	a = strings.TrimSpace(a)
	if net.ParseIP(a) == nil && !outsideRe.MatchString(a) {
		return fmt.Errorf("%q is no address", a)
	}
	n.outside = a
	return nil
}

var outsideRe = regexp.MustCompile(`^[a-z0-9]([a-z0-9.-]{0,250}[a-z0-9])?$`)

// Addresses lists where a browser in the same network can reach the node,
// IPv4 first. The bridges of the apps and the tunnel between the machines of a
// cluster lead nowhere from there.
func Addresses() []string {
	var v4, v6 []string
	var addrs []net.Addr
	ifs, _ := net.Interfaces()
	for _, i := range ifs {
		if strings.HasPrefix(i.Name, "rta-") || strings.HasPrefix(i.Name, "docker") || i.Name == "wg-raitaro" {
			continue
		}
		a, _ := i.Addrs()
		addrs = append(addrs, a...)
	}
	for _, a := range addrs {
		ipn, ok := a.(*net.IPNet)
		if !ok || !ipn.IP.IsGlobalUnicast() {
			continue
		}
		if ipn.IP.To4() != nil {
			v4 = append(v4, ipn.IP.String())
		} else {
			v6 = append(v6, ipn.IP.String())
		}
	}
	return append(v4, v6...)
}

func (n *Node) Status(ctx context.Context) api.Status {
	s := api.Status{
		Version: n.Version, Setup: n.Setup(),
		Uptime: int64(sysinfo().Uptime), Addresses: Addresses(), TailnetName: tailnetName(), DataReady: dataReady(),
		Problems: []string{}, Services: []api.Service{},
	}
	if n.outside != "" {
		s.Addresses = []string{n.outside}
	}
	s.Configured = s.Setup != nil
	s.DiskTotal, s.DiskFree = disk()
	n.mu.Lock()
	s.Fingerprint = n.fingerprint
	s.Problems = append(s.Problems, n.diskProblems...)
	if _, err := os.Stat(encryptFailed); err == nil {
		s.Problems = append(s.Problems, "the disks are not encrypted, although the setup was to do it")
	}
	s.Problems = append(s.Problems, n.backupProblems...)
	s.Problems = append(s.Problems, n.problems...)
	n.mu.Unlock()
	if !s.DataReady {
		if !s.Configured {
			s.Problems = append(s.Problems, "the data disk is not mounted")
		}
		return s
	}
	if s.DiskTotal > 0 && s.DiskFree*100/s.DiskTotal < 10 {
		s.Problems = append(s.Problems, "the data disk is almost full")
	}
	if !s.Configured {
		return s
	}
	s.Cluster = n.ClusterStatus(ctx)
	if s.Setup.Chain == "witness" {
		return s
	}
	unit, _ := lightningUnits(s.Setup)
	for _, u := range []struct{ name, unit string }{
		{"bitcoind", unitBitcoin}, {"postgres", unitPostgres}, {strings.TrimSuffix(unit, ".service"), unit}, {"tor", LogUnits["tor"]},
	} {
		st := unitState(u.unit)
		s.Services = append(s.Services, api.Service{Name: u.name, State: st})
		if st == "failed" {
			s.Problems = append(s.Problems, u.name+" has failed")
		}
	}
	s.Bitcoin = n.bitcoin.get(700 * time.Millisecond)
	if s.Cluster != nil && !n.Active() {
		s.Lightning = api.Lightning{State: "standby"}
	} else {
		s.Lightning = lightningStatus(ctx, s.Setup)
		switch st := s.Lightning.State; {
		case st == "starting" && n.clnWaits.Load():
			s.Lightning.State = "chain"
		case st == "no-wallet" && s.Setup.Lightning == "cln" && !n.clnDB.Load():
			s.Lightning.State = "waiting"
		}
	}
	return s
}

// AddSSHKey lets a key log in as user raitaro.
func (n *Node) AddSSHKey(line string) error {
	key, err := CheckSSHKey(line)
	if err != nil {
		return err
	}
	path := StateDir + "/ssh/authorized_keys"
	n.mu.Lock()
	defer n.mu.Unlock()
	old, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	for l := range strings.SplitSeq(string(old), "\n") {
		if l == key {
			return nil
		}
	}
	// World-readable: sshd reads it as the user who logs in.
	_, err = WriteFile(path, append(old, key+"\n"...), 0o644, 0, 0)
	return err
}

func Logs(ctx context.Context, service string, lines int) (string, error) {
	unit, ok := LogUnits[service]
	if !ok {
		return "", fmt.Errorf("unknown service %q", service)
	}
	out, err := exec.CommandContext(ctx, "journalctl", "-u", unit, "-n", strconv.Itoa(min(max(lines, 1), 1000)), "--no-pager", "-o", "short-iso").Output()
	return string(out), err
}

func PowerAction(ctx context.Context, action string) error {
	if action != "reboot" && action != "poweroff" {
		return errors.New("action must be reboot or poweroff")
	}
	return systemctl(ctx, action)
}
