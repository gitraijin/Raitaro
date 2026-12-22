package node

// Wallet import: an lnd that ran with bbolt -- the RaijinHub node of the old
// Raitaro line, or any other -- moves onto this machine with its identity,
// its channels and its on-chain funds. lndinit copies the bbolt databases into
// this node's Postgres; lnd then moves what it keeps in native SQL tables
// itself on its first start (db.use-native-sql).
//
// The one rule that keeps the channels' money safe: the old lnd never runs
// again once this one has started. Two lnd with one channel state let a peer
// take the whole channel. So the import wants the operator's word that the
// old lnd is off for good, it works on a copy whose bbolt files lndinit
// marks with a tombstone (lnd refuses to open them afterwards), and it
// refuses to run where a wallet exists.

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"raitaro/internal/api"
)

const lndDSN = "postgres://lnd@/lnd?host=/run/raitaro-pg"

// importSource checks the folder an import starts from and returns the old
// wallet password. Pure apart from reading files, so it is tested without a
// machine.
func importSource(dir, network string) (password string, err error) {
	if !filepath.IsAbs(dir) {
		return "", errors.New("give the folder as an absolute path")
	}
	for _, f := range []string{
		"data/chain/bitcoin/" + network + "/wallet.db",
		"data/graph/" + network + "/channel.db",
		"tls.cert", "tls.key",
	} {
		if _, err := os.Stat(filepath.Join(dir, f)); err != nil {
			return "", fmt.Errorf("%s is missing in %s: copy the whole lnddir of the old node (network %s)", f, dir, network)
		}
	}
	pw, err := os.ReadFile(filepath.Join(dir, ".wallet-password"))
	if err != nil || strings.TrimSpace(string(pw)) == "" {
		return "", fmt.Errorf("%s/.wallet-password is missing: write the old wallet password there (one line)", dir)
	}
	// lnd trims the password file when it unlocks; so does secret().
	return strings.TrimSpace(string(pw)), nil
}

// WalletImport moves the bbolt lnd in dir into this node.
func (n *Node) WalletImport(ctx context.Context, dir string, oldIsOff bool) (*api.WalletImported, error) {
	if !oldIsOff {
		return nil, errors.New("stop the old lnd for good first (disable it, keep it from starting again) and confirm with --old-node-is-off: two lnd with the same channels can lose them")
	}
	n.walletMu.Lock()
	defer n.walletMu.Unlock()
	s := n.Setup()
	switch {
	case s == nil:
		return nil, errors.New("set up the node first")
	case s.Lightning != "lnd":
		return nil, errors.New("an import needs lnd as the lightning choice")
	case s.Wallet:
		return nil, errors.New("the wallet already exists; an import only goes into a node without one")
	case n.Cluster() != nil:
		return nil, errors.New("import on a single node, then make it a cluster (raitaro cluster init)")
	}
	password, err := importSource(dir, s.Network)
	if err != nil {
		return nil, err
	}
	// lnd must be up and say that there is no wallet: then the database
	// dropped below holds nothing.
	if st := lndState(ctx); st != "NON_EXISTING" {
		if st == "" {
			return nil, errors.New("lnd is not running yet; wait until it asks for a wallet, then import")
		}
		return nil, errors.New("lnd has a wallet already; an import only goes into a node without one")
	}

	// From here on the work must not stop halfway because the caller went
	// away.
	ctx = context.WithoutCancel(ctx)
	if err := n.importLocked(ctx, s, dir, password); err != nil {
		return nil, err
	}
	n.wake()
	// Run starts the imported lnd; its first start moves data into native
	// SQL tables, which takes a while on a large node.
	for deadline := time.Now().Add(30 * time.Minute); time.Now().Before(deadline); time.Sleep(5 * time.Second) {
		if st := lightningStatus(ctx, s.Network); st.State == "ready" {
			return &api.WalletImported{Pubkey: st.Pubkey}, nil
		}
	}
	return nil, errors.New("the imported lnd did not come up within 30 minutes; see raitaro logs lnd")
}

// importLocked does the import while Run waits, so it cannot start lnd in
// the middle of it.
func (n *Node) importLocked(ctx context.Context, s *api.Setup, dir, password string) error {
	n.opMu.Lock()
	defer n.opMu.Unlock()
	if err := systemctl(ctx, "stop", unitLnd); err != nil {
		return err
	}
	if _, err := psql(ctx, "DROP DATABASE IF EXISTS lnd WITH (FORCE)"); err != nil {
		return err
	}
	if err := ensureDatabase(ctx, "lnd"); err != nil {
		return err
	}

	// A copy for lndinit: it writes the tombstone into its source, and the
	// folder handed over stays as it was.
	stage := lndDir + "/import"
	os.RemoveAll(stage)
	if err := run("", "install", "-d", "-m", "0700", "-o", "lnd", "-g", "lnd", stage); err != nil {
		return err
	}
	if err := run("", "cp", "-a", filepath.Join(dir, "data"), stage+"/"); err != nil {
		return err
	}
	if err := run("", "chown", "-R", "lnd:lnd", stage); err != nil {
		return err
	}
	logPath := lndDir + "/import.log"
	logf, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o640)
	if err != nil {
		return err
	}
	cmd := exec.CommandContext(ctx, "runuser", "-u", "lnd", "--", "lndinit", "migrate-db",
		"--network="+s.Network,
		"--source.bolt.data-dir="+stage+"/data",
		"--dest.backend=postgres",
		"--dest.postgres.dsn="+lndDSN)
	cmd.Stdout, cmd.Stderr = logf, logf
	err = cmd.Run()
	logf.Close()
	if err != nil {
		return fmt.Errorf("lndinit migrate-db failed (%v); the old node is untouched, see %s: %s", err, logPath, tail(logPath, 5))
	}

	// What lnd keeps beside its database: the TLS pair (clients pin the
	// certificate), the macaroons (their root key moved with the database),
	// and the last channel backup.
	uid, gid, err := ids("lnd")
	if err != nil {
		return err
	}
	macs := macaroonDir(s.Network)
	if err := os.MkdirAll(macs, 0o750); err != nil {
		return err
	}
	run("", "chown", "-R", "lnd:lnd", lndDir+"/data")
	files := map[string]string{
		filepath.Join(dir, "tls.cert"): lndDir + "/tls.cert",
		filepath.Join(dir, "tls.key"):  lndDir + "/tls.key",
	}
	old, _ := filepath.Glob(filepath.Join(dir, "data/chain/bitcoin", s.Network, "*.macaroon"))
	old = append(old, filepath.Join(dir, "data/chain/bitcoin", s.Network, "channel.backup"))
	for _, f := range old {
		files[f] = filepath.Join(macs, filepath.Base(f))
	}
	for from, to := range files {
		data, err := os.ReadFile(from)
		if errors.Is(err, os.ErrNotExist) && strings.HasSuffix(from, "channel.backup") {
			continue // lnd writes a new one on its first start
		}
		if err != nil {
			return err
		}
		if _, err := WriteFile(to, data, 0o600, uid, gid); err != nil {
			return err
		}
	}
	if err := writeSecret("lnd-wallet-password", password); err != nil {
		return err
	}
	// The old onion address goes along when the old lnd had one.
	if _, err := adoptOnionKey(ctx, dir); err != nil {
		log.Printf("wallet import: the old onion key was not taken over: %v", err)
	}
	// The wallet password file is written by writeConfigs, which only does so
	// when its content changes: remove it so the next round writes the new one.
	os.Remove(lndDir + "/.wallet-password")
	os.RemoveAll(stage) // holds the old wallet's keys, tombstoned; not needed any more

	n.mu.Lock()
	defer n.mu.Unlock()
	n.setup.Wallet = true
	return writeSetup(n.setup)
}

func tail(path string, lines int) string {
	data, _ := os.ReadFile(path)
	l := strings.Split(strings.TrimSpace(string(data)), "\n")
	if len(l) > lines {
		l = l[len(l)-lines:]
	}
	return strings.Join(l, " | ")
}

// RemoveImport deletes the folder an import started from: it still holds the
// old databases with the wallet's keys, and an lnd started on it would be a
// second lnd with the same channels. Only once the wallet runs here, and only
// a folder under /data that looks like an lnddir -- never lnd's own.
func (n *Node) RemoveImport(ctx context.Context, dir string) error {
	s := n.Setup()
	if s == nil || !s.Wallet {
		return errors.New("the wallet does not run here yet; remove the folder after the import")
	}
	if err := removableImport(dir, s.Network); err != nil {
		return err
	}
	if st := lightningStatus(ctx, s.Network); st.State != "ready" {
		return errors.New("lnd is not ready; remove the old folder once it runs here")
	}
	return os.RemoveAll(dir)
}

// removableImport is the pure part of RemoveImport's checks.
func removableImport(dir, network string) error {
	clean := filepath.Clean(dir)
	switch {
	case !filepath.IsAbs(dir):
		return errors.New("give the folder as an absolute path")
	case !strings.HasPrefix(clean, dataDir+"/"):
		return errors.New("only a folder under /data can be removed this way")
	case clean == lndDir || strings.HasPrefix(lndDir+"/", clean+"/") || strings.HasPrefix(clean+"/", lndDir+"/"):
		return errors.New("that is lnd's own folder")
	}
	if _, err := os.Stat(filepath.Join(clean, "data/graph", network, "channel.db")); err != nil {
		return fmt.Errorf("%s does not look like an imported lnddir (no data/graph/%s/channel.db)", clean, network)
	}
	return nil
}
