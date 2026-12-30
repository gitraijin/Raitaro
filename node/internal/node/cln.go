package node

// Core Lightning in the place of lnd, chosen before there is a wallet. Its state is in
// the same Postgres; next to it, in clnDir, are only the key (hsm_secret, made from
// twelve words), the certificates of its REST API and a copy of the graph.
//
// It does not notice a second one on the same database: both would run. What keeps
// it to one machine is the lease and the gate, as with lnd (lease.go, gate.go).

import (
	"cmp"
	"context"
	"crypto/rand"
	"crypto/sha256"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"raitaro/internal/api"
)

const (
	clnDir  = dataDir + "/cln"
	unitCln = "cln.service"
	clnREST = "3010"
)

// clnNetwork is what Core Lightning calls a network; its folder has this name, too.
func clnNetwork(network string) string {
	if network == "mainnet" {
		return "bitcoin"
	}
	return network
}

func clnHome(network string) string { return filepath.Join(clnDir, clnNetwork(network)) }
func clnKey(network string) string  { return filepath.Join(clnHome(network), "hsm_secret") }

// lightningUnits: the one that was chosen, and the other one.
func lightningUnits(s *api.Setup) (mine, other string) {
	if s != nil && s.Lightning == "cln" {
		return unitCln, unitLnd
	}
	return unitLnd, unitCln
}

func clnConf(s *api.Setup, alias, rpcPassword string, onion ...string) string {
	var b strings.Builder
	p := func(f string, a ...any) { fmt.Fprintf(&b, f+"\n", a...) }
	p("# Written by raitarod. Changes are overwritten.")
	p("network=%s", clnNetwork(s.Network))
	p("alias=%s", alias)
	p("rgb=fdd04c")
	// Everything it must not lose, see docs/architecture.md.
	p("wallet=postgres://cln@/cln?host=/run/raitaro-pg")
	// Peers only through the gate (gate.go): outgoing via SOCKS, incoming
	// bridged from raitarod's :9735 to this listener.
	p("bind-addr=%s", lndIn)
	p("proxy=%s", gateSocks)
	p("always-use-proxy=true")
	p("announce-addr-discovered=false")
	for _, a := range s.ExternalIPs {
		p("announce-addr=%s", a)
	}
	for _, o := range onion {
		if o != "" {
			p("announce-addr=%s:9735", o)
		}
	}
	host, port, _ := net.SplitHostPort(gateRPC)
	p("bitcoin-cli=/usr/bin/bitcoin-cli")
	p("bitcoin-rpcconnect=%s", host)
	p("bitcoin-rpcport=%s", port)
	p("bitcoin-rpcuser=raitaro")
	p("bitcoin-rpcpassword=%s", rpcPassword)
	p("clnrest-host=127.0.0.1")
	p("clnrest-port=%s", clnREST)
	// A payment has failed only when nothing of it is on its way any more:
	// whoever reads "failed" pays again.
	p("xpay-slow-mode=true")
	if s.MinChannel > 0 {
		p("min-capacity-sat=%d", s.MinChannel)
	}
	if !s.Keysend {
		p("disable-plugin=keysend")
	}
	// gRPC would sit on the port of the gate; the others load programs or ask
	// servers on the internet.
	for _, name := range []string{"cln-grpc", "recklessrpc", "cln-currencyrate", "wss-proxy"} {
		p("disable-plugin=%s", name)
	}
	if s.Network != "" && exists(clnRescan(s.Network)) {
		p("rescan=-%d", clnFirstBlock[s.Network])
	}
	// BTCPay makes an invoice for each checkout, and most expire unpaid.
	p("autoclean-expiredinvoices-age=%d", 7*24*3600)
	return b.String()
}

// clnError is a no from Core Lightning itself; anything else is no answer.
type clnError struct {
	Code    int
	Message string
}

func (e *clnError) Error() string { return "Core Lightning: " + e.Message }

// clnCall asks over the local socket.
func clnCall(ctx context.Context, network, method string, params map[string]any, out any) error {
	c, err := (&net.Dialer{Timeout: 5 * time.Second}).DialContext(ctx, "unix", filepath.Join(clnHome(network), "lightning-rpc"))
	if err != nil {
		return errNoLnd
	}
	defer c.Close()
	defer context.AfterFunc(ctx, func() { c.Close() })()
	if params == nil {
		params = map[string]any{}
	}
	if err := json.NewEncoder(c).Encode(map[string]any{"jsonrpc": "2.0", "id": "raitarod", "method": method, "params": params}); err != nil {
		return err
	}
	var r struct {
		Result json.RawMessage
		Error  *clnError
	}
	if err := json.NewDecoder(c).Decode(&r); err != nil {
		return cmp.Or(ctx.Err(), err)
	}
	if r.Error != nil {
		return r.Error
	}
	if out == nil {
		return nil
	}
	return json.Unmarshal(r.Result, out)
}

type clnInfo struct {
	ID, Alias, Version string
	Height             int64  `json:"blockheight"`
	Peers              int    `json:"num_peers"`
	Active             int    `json:"num_active_channels"`
	Inactive           int    `json:"num_inactive_channels"`
	Pending            int    `json:"num_pending_channels"`
	BitcoindBehind     string `json:"warning_bitcoind_sync"`
	Behind             string `json:"warning_lightningd_sync"`
	Address            []struct {
		Address string
		Port    int
	}
}

func (i clnInfo) synced() bool { return i.BitcoindBehind == "" && i.Behind == "" }

func clnStatus(ctx context.Context, network string) api.Lightning {
	if !exists(clnKey(network)) {
		if !postgresReady() {
			return api.Lightning{State: "waiting"}
		}
		return api.Lightning{State: "no-wallet"}
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	var i clnInfo
	if clnCall(ctx, network, "getinfo", nil, &i) != nil {
		return api.Lightning{State: "starting"}
	}
	return api.Lightning{State: "ready", Alias: i.Alias, Pubkey: i.ID, Synced: i.synced(), Channels: i.Active, Peers: i.Peers}
}

// --- the wallet -------------------------------------------------------------------

//go:embed bip39.txt
var bip39Text string

var bip39Words = strings.Fields(bip39Text)

// bip39 makes words from 16 random bytes: each stands for 11 bits, and the last
// four bits are a check of the others.
func bip39(entropy [16]byte) []string {
	sum := sha256.Sum256(entropy[:])
	n := new(big.Int).SetBytes(append(entropy[:], sum[0]))
	n.Rsh(n, 4)
	words, mask := make([]string, 12), big.NewInt(2047)
	for i := 11; i >= 0; i-- {
		words[i] = bip39Words[new(big.Int).And(n, mask).Int64()]
		n.Rsh(n, 11)
	}
	return words
}

// clnNoWallet: a new key is made only where there is neither a key nor a database
// that belongs to one. In a cluster the key may just not have arrived yet.
func (n *Node) clnNoWallet(ctx context.Context, network string) error {
	if exists(clnKey(network)) {
		return errors.New("the wallet already exists")
	}
	if !n.Active() || !postgresReady() {
		return errNoLnd
	}
	have, err := psql(ctx, "SELECT count(*) FROM pg_database WHERE datname='cln'")
	if err != nil || have == "0" {
		return cmp.Or(err, errNoLnd)
	}
	used, err := clnUsed(ctx)
	if err != nil {
		return err
	}
	if used {
		return errors.New("there is a wallet in the database, but its key is not on this machine")
	}
	return nil
}

// clnUsed: Core Lightning has run on this database before. The first time it starts,
// it remembers the newest block bitcoind has, and later reads every block from there on.
// So the first start waits until bitcoind has caught up: begun in the middle of the
// download it would go through years of blocks one by one, for days.
func clnUsed(ctx context.Context) (bool, error) {
	out, err := psql(ctx, "\\connect cln\nSELECT to_regclass('public.vars') IS NOT NULL")
	return out != "f", err
}

func (n *Node) clnNewSeed(ctx context.Context, network string) (*pendingSeed, error) {
	if err := n.clnNoWallet(ctx, network); err != nil {
		return nil, err
	}
	var entropy [16]byte
	if _, err := rand.Read(entropy[:]); err != nil {
		return nil, err
	}
	return &pendingSeed{words: bip39(entropy)}, nil
}

// clnMakeWallet writes the key as Core Lightning does: 32 zeros (there is no
// passphrase), then the words. The other machines get it before anything is
// received with it.
func (n *Node) clnMakeWallet(ctx context.Context, network string, words []string) error {
	if err := n.clnNoWallet(ctx, network); err != nil {
		return err
	}
	if err := writeClnFile(network, "hsm_secret", append(make([]byte, 32), strings.Join(words, " ")...)); err != nil {
		return err
	}
	n.SpreadFiles(ctx)
	return nil
}

// bip39Valid checks twelve words against the four bits in the last one.
func bip39Valid(words []string) bool {
	if len(words) != 12 {
		return false
	}
	n := new(big.Int)
	for _, w := range words {
		i := slices.Index(bip39Words, w)
		if i < 0 {
			return false
		}
		n.Or(n.Lsh(n, 11), big.NewInt(int64(i)))
	}
	var entropy [16]byte
	new(big.Int).Rsh(n, 4).FillBytes(entropy[:])
	return slices.Equal(bip39(entropy), words)
}

// Twelve words are what Core Lightning uses since December 2025 (v25.12), so no wallet
// of these words is older than these blocks.
var clnFirstBlock = map[string]int{"mainnet": 925_000, "signet": 280_000, "regtest": 1}

// A restore goes on in the background, over restarts: these files say what is left.
func clnRescan(network string) string { return filepath.Join(clnHome(network), "raitaro-rescan") }
func clnBackup(network string) string { return filepath.Join(clnHome(network), "raitaro-channels") }

// clnRestore brings a wallet back: Core Lightning looks through the blocks for its
// coins, and then asks the former channel partners to close (clnGoOn).
func (n *Node) clnRestore(ctx context.Context, network string, words []string, backup []byte) error {
	if n.Cluster() != nil {
		return errors.New("restore on a single machine first, and make the cluster afterwards")
	}
	if !bip39Valid(words) {
		return errors.New("these are not the 12 words of a wallet; check the spelling and the order")
	}
	if err := n.clnNoWallet(ctx, network); err != nil {
		return err
	}
	if len(backup) > 0 {
		if err := writeClnFile(network, filepath.Base(clnBackup(network)), backup); err != nil {
			return err
		}
	}
	if err := writeClnFile(network, filepath.Base(clnRescan(network)), []byte("\n")); err != nil {
		return err
	}
	return n.clnMakeWallet(ctx, network, words)
}

// clnGoOn finishes a restore once all blocks have been seen.
func clnGoOn(ctx context.Context, network string) error {
	scanning, channels := exists(clnRescan(network)), exists(clnBackup(network))
	if !scanning && !channels {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	var i clnInfo
	if clnCall(ctx, network, "getinfo", nil, &i) != nil || !i.synced() {
		return nil
	}
	if channels {
		data, err := os.ReadFile(clnBackup(network))
		if err != nil {
			return err
		}
		if err := writeClnFile(network, "emergency.recover", data); err != nil {
			return err
		}
		var out struct{ Stubs []string }
		if err := clnCall(ctx, network, "emergencyrecover", nil, &out); err != nil {
			return fmt.Errorf("the channels of the backup: %w", err)
		}
		log.Printf("restore: %d channels of the backup, their partners are asked to close", len(out.Stubs))
		if err := os.Remove(clnBackup(network)); err != nil {
			return err
		}
	}
	if scanning {
		return os.Remove(clnRescan(network)) // it starts once more, without
	}
	return nil
}

// clnShared are the files every member of a cluster needs, see sharedFiles.
var clnShared = []string{"hsm_secret", "emergency.recover", "ca.pem", "ca-key.pem", "server.pem", "server-key.pem", "client.pem", "client-key.pem"}

func clnSharedData(network string) map[string][]byte {
	out := map[string][]byte{}
	for _, name := range clnShared {
		if data, err := os.ReadFile(filepath.Join(clnHome(network), name)); err == nil {
			out["cln/"+clnNetwork(network)+"/"+name] = data
		}
	}
	return out
}

// takeClnFile writes a file that came from the active machine; name is what
// clnSharedData called it. ok is false when it is none of these.
func takeClnFile(name string, data []byte) (ok bool, err error) {
	part := strings.Split(name, "/")
	if len(part) != 3 || part[0] != "cln" || !slices.Contains([]string{"bitcoin", "signet", "regtest"}, part[1]) || !slices.Contains(clnShared, part[2]) {
		return false, nil
	}
	return true, writeClnFile(part[1], part[2], data)
}

func writeClnFile(network, name string, data []byte) error {
	uid, gid, err := ids("cln")
	if err != nil {
		return err
	}
	home := clnHome(network)
	if err := errors.Join(os.MkdirAll(home, 0o700), os.Chown(home, uid, gid)); err != nil {
		return err
	}
	path, mode := filepath.Join(home, name), os.FileMode(0o600)
	if name == "hsm_secret" || name == "emergency.recover" {
		mode = 0o400
	}
	// A key is never replaced by another one: with it would go the money.
	if old, err := os.ReadFile(path); name == "hsm_secret" && err == nil && string(old) != string(data) {
		return errors.New("this machine has the key of another Core Lightning wallet")
	}
	_, err = WriteFile(path, data, mode, uid, gid)
	return err
}

func clnMetrics(ctx context.Context, m *metrics, network string) {
	c := cln{ctx, network}
	var i clnInfo
	err := c.call("getinfo", nil, &i)
	var f clnFunds
	if err == nil {
		err = c.call("listfunds", nil, &f)
	}
	var ch struct{ Channels []clnChannel }
	if err == nil {
		err = c.call("listpeerchannels", nil, &ch)
	}
	m.gauge("raitaro_cln_up", "Core Lightning answers.", b2f(err == nil))
	if err != nil {
		return
	}
	m.gauge("raitaro_cln_synced_to_chain", "Core Lightning synced to the chain.", b2f(i.synced()))
	m.gauge("raitaro_cln_block_height", "Core Lightning block height.", float64(i.Height))
	m.gauge("raitaro_cln_peers", "Connected Lightning peers.", float64(i.Peers))
	for _, c := range []struct {
		state string
		n     int
	}{{"active", i.Active}, {"inactive", i.Inactive}, {"pending", i.Pending}} {
		m.gauge("raitaro_cln_channels", "Channels by state.", float64(c.n), "state", c.state)
	}
	var local, remote int64
	for _, c := range ch.Channels {
		if c.state() == "open" {
			local, remote = local+c.Ours/1000, remote+(c.Total-c.Ours)/1000
		}
	}
	m.gauge("raitaro_cln_channel_balance_sats", "Channel balance.", float64(local), "side", "local")
	m.gauge("raitaro_cln_channel_balance_sats", "Channel balance.", float64(remote), "side", "remote")
	confirmed, unconfirmed, reserved := f.sum()
	m.gauge("raitaro_cln_wallet_balance_sats", "On-chain wallet balance.", float64(confirmed+reserved), "state", "confirmed")
	m.gauge("raitaro_cln_wallet_balance_sats", "On-chain wallet balance.", float64(unconfirmed), "state", "unconfirmed")
}
