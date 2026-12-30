package node

import (
	"bytes"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"raitaro/internal/api"
)

const (
	MinPruneGB = 5
	MaxPruneGB = 500
	// MinMainnetFullGB is the data disk a full mainnet node needs: the whole
	// chain, plus the database of the wallet on the same disk.
	MinMainnetFullGB = 1000
)

// CheckSetup validates the user's choice and fills in defaults.
func CheckSetup(s *api.Setup) error {
	s.Name = strings.TrimSpace(s.Name)
	if s.Name == "" {
		s.Name = "Raitaro"
	}
	// The name becomes lnd's alias (32 bytes at most) and a line in a config file.
	if len(s.Name) > 32 {
		return errors.New("the name may have at most 32 bytes")
	}
	if !safeText(s.Name) {
		return errors.New("the name contains a character that is not allowed")
	}
	s.Alias = strings.TrimSpace(s.Alias)
	if len(s.Alias) > 32 {
		return errors.New("the alias may have at most 32 bytes")
	}
	if !safeText(s.Alias) {
		return errors.New("the alias contains a character that is not allowed")
	}
	for _, a := range s.ExternalIPs {
		if err := checkExternalIP(a); err != nil {
			return err
		}
	}
	if s.MinChannel != 0 && (s.MinChannel < minChannelFloor || s.MinChannel > minChannelCeil) {
		return fmt.Errorf("min-channel takes %d to %d sats, or off", minChannelFloor, minChannelCeil)
	}
	if s.LndRest != "" {
		z, err := ParseAccess(s.LndRest)
		if err != nil {
			return fmt.Errorf("lnd-rest: %w", err)
		}
		s.LndRest = strings.Join(z, ",")
	}
	if s.Watchtower != "" {
		z, err := ParseAccess(s.Watchtower)
		if err != nil {
			return fmt.Errorf("watchtower: %w", err)
		}
		if slices.Contains(z, "tor") {
			return errors.New("watchtower: tailnet and lan only; the tower has no onion address")
		}
		s.Watchtower = strings.Join(z, ",")
	}
	switch s.Network {
	case "signet", "regtest":
	case "":
		s.Network = "signet"
	case "mainnet":
		if !s.AcceptTestBuild {
			return errors.New("this is a test build: mainnet takes real bitcoin -- confirm with --accept-test-build or the checkbox in the web setup, and keep amounts small")
		}
	default:
		return fmt.Errorf("unknown network %q", s.Network)
	}
	switch s.Chain {
	case "full":
		s.PruneGB = 0
	case "prune":
		if s.PruneGB == 0 {
			s.PruneGB = 50
		}
		if s.PruneGB < MinPruneGB || s.PruneGB > MaxPruneGB {
			return fmt.Errorf("a prune node keeps between %d and %d GB of blocks", MinPruneGB, MaxPruneGB)
		}
	default:
		return errors.New("chain must be full or prune")
	}
	// What runs the node. The defaults are the versions this release tested.
	// A prune node keeps only recent blocks and every Electrum server of its
	// own needs all of them, so its default is none.
	switch s.Bitcoin {
	case "core-32", "core-31", "own":
	case "":
		s.Bitcoin = "core-32"
	default:
		return fmt.Errorf("unknown bitcoin %q; the choices are core-32 (tested), core-31 and own", s.Bitcoin)
	}
	switch s.Lightning {
	case "lnd", "cln":
	case "":
		s.Lightning = "lnd"
	default:
		return fmt.Errorf("unknown lightning %q; the choices are lnd and cln", s.Lightning)
	}
	switch s.Electrum {
	case "fulcrum", "electrs", "electrumx", "none", "external":
	case "":
		if s.Chain == "prune" {
			s.Electrum = "none"
		} else {
			s.Electrum = "fulcrum"
		}
	default:
		return fmt.Errorf("unknown electrum server %q; the choices are fulcrum, electrs, electrumx, none and external", s.Electrum)
	}
	if s.Chain == "prune" && (s.Electrum == "fulcrum" || s.Electrum == "electrs" || s.Electrum == "electrumx") {
		return errors.New("a prune node has no Electrum server of its own; every one needs all blocks -- choose none or an external one")
	}
	switch s.Encrypt {
	case "", "off":
		s.Encrypt = "" // the plain machine stores nothing
	case "tpm", "tpm-pin":
		// the TPM unlocks by itself; a pin is asked for at the machine
	case "passphrase":
		if s.EncryptPass == "" {
			return errors.New("a passphrase-encrypted disk needs its passphrase at setup")
		}
	default:
		return fmt.Errorf("unknown disk encryption %q; the choices are off, tpm, tpm-pin and passphrase", s.Encrypt)
	}
	return nil
}

// safeText is true for text that may become a value line in a config file.
func safeText(v string) bool {
	for _, r := range v {
		if !unicode.IsPrint(r) || strings.ContainsRune(`;#%"'\`, r) {
			return false
		}
	}
	return true
}

// checkExternalIP accepts an address lnd may announce: an IP literal with a
// port, IPv6 in brackets. Host names are not announced by externalip.
func checkExternalIP(a string) error {
	host, port, err := net.SplitHostPort(a)
	if err != nil {
		return fmt.Errorf("external-ip %q: give ip:port, IPv6 as [addr]:port", a)
	}
	ip := net.ParseIP(host)
	if ip == nil || ip.IsLoopback() || ip.IsUnspecified() {
		return fmt.Errorf("external-ip %q: %q is not a usable IP address", a, host)
	}
	if p, err := strconv.Atoi(port); err != nil || p < 1 || p > 65535 {
		return fmt.Errorf("external-ip %q: bad port", a)
	}
	return nil
}

// The bounds of min-channel: lnd's own floor for any channel, and 10 BTC.
const (
	minChannelFloor = 20_000
	minChannelCeil  = 1_000_000_000
)

// parseSats reads an amount like 500000, 500k or 1.5m; -1 when it is not one,
// which CheckSetup then refuses.
func parseSats(v string) int64 {
	v = strings.ToLower(strings.ReplaceAll(strings.TrimSpace(v), "_", ""))
	mult := 1.0
	switch {
	case strings.HasSuffix(v, "k"):
		mult, v = 1e3, strings.TrimSuffix(v, "k")
	case strings.HasSuffix(v, "m"):
		mult, v = 1e6, strings.TrimSuffix(v, "m")
	}
	f, err := strconv.ParseFloat(v, 64)
	if err != nil || f <= 0 || f*mult > 1e15 {
		return -1
	}
	return int64(f*mult + 0.5)
}

// lndAlias is the alias lnd announces: the cluster's, else the one set with
// raitaro use alias, else the node's name.
func lndAlias(s *api.Setup, c *Cluster) string {
	switch {
	case c != nil:
		return c.Alias // the same on every member
	case s.Alias != "":
		return s.Alias
	}
	return s.Name
}

func rpcAuth(user, password, salt string) string {
	m := hmac.New(sha256.New, []byte(salt))
	m.Write([]byte(password))
	return fmt.Sprintf("%s:%s$%s", user, salt, hex.EncodeToString(m.Sum(nil)))
}

// coreChain returns the name Bitcoin Core uses for a network. Core calls the
// mainnet chain "main" and names its config section after the chain; signet
// and regtest keep their names. The rest of Raitaro (lnd, the status display)
// keeps calling the network mainnet.
func coreChain(network string) string {
	if network == "mainnet" {
		return "main"
	}
	return network
}

func bitcoinConf(s *api.Setup, rpcauth string, ramMB int) string {
	var b strings.Builder
	p := func(f string, a ...any) { fmt.Fprintf(&b, f+"\n", a...) }
	p("# Written by raitarod. Changes are overwritten.")
	p("chain=%s", coreChain(s.Network))
	p("server=1")
	// REST on the RPC address (127.0.0.1): BlindBit reads blocks and spent
	// outputs through it.
	p("rest=1")
	p("disablewallet=1")
	// A quarter of the memory, within reason: a bigger cache makes the first sync faster.
	p("dbcache=%d", min(max(ramMB/4, 300), 4000))
	if s.Chain == "prune" {
		p("prune=%d", s.PruneGB*1000*1000*1000/(1024*1024))
	} else {
		p("txindex=1")
	}
	p("rpcauth=%s", rpcauth)
	p("zmqpubrawblock=tcp://127.0.0.1:28332")
	p("zmqpubrawtx=tcp://127.0.0.1:28333")
	p("zmqpubhashblock=tcp://127.0.0.1:28334")
	p("onion=127.0.0.1:9050")
	p("torcontrol=127.0.0.1:9051")
	if s.Network == "regtest" {
		p("listenonion=0")
		p("fallbackfee=0.00001")
	} else {
		p("listenonion=1")
	}
	// Outside mainnet, Core reads these only from the network's own section.
	p("\n[%s]", coreChain(s.Network))
	p("rpcbind=127.0.0.1")
	p("rpcallowip=127.0.0.1")
	p("rpcport=8332")
	p("bind=127.0.0.1:8333")
	p("bind=127.0.0.1:8334=onion")
	return b.String()
}

func bitcoinCliConf(s *api.Setup, password string) string {
	chain := coreChain(s.Network)
	return fmt.Sprintf("chain=%s\nrpcuser=raitaro\nrpcpassword=%s\n[%s]\nrpcport=8332\n", chain, password, chain)
}

// lndConf writes lnd's configuration. onion is the node's onion address for
// lnd (lndOnion), announced next to the external IPs.
func lndConf(s *api.Setup, alias, rpcPassword string, onion ...string) string {
	var b strings.Builder
	p := func(f string, a ...any) { fmt.Fprintf(&b, f+"\n", a...) }
	p("# Written by raitarod. Changes are overwritten. No comments after values: lnd rejects them.")
	p("[Application Options]")
	p("alias=%s", alias)
	p("color=#fdd04c")
	p("lnddir=/data/lnd")
	// Peers only through the gate (gate.go): outgoing via SOCKS, incoming
	// bridged from raitarod's :9735 to this loopback listener.
	p("listen=127.0.0.1:9736")
	// What peers are told to dial; raitarod's :9735 behind it, see listen.
	for _, a := range s.ExternalIPs {
		p("externalip=%s", a)
	}
	for _, o := range onion {
		if o != "" {
			p("externalip=%s:9735", o)
		}
	}
	p("rpclisten=127.0.0.1:10009")
	if s.LndRest != "" {
		// Reachable beyond loopback; the firewall's access chain decides
		// from where (firewall.go), the macaroon what a caller may do.
		p("restlisten=0.0.0.0:8080")
	} else {
		p("restlisten=127.0.0.1:8080")
	}
	if s.MinChannel > 0 {
		p("minchansize=%d", s.MinChannel)
	}
	if s.Keysend {
		p("accept-keysend=true")
		p("accept-amp=true")
	}
	// Two years instead of 14 months: a new certificate breaks every
	// wallet link that pins the old one. tlsautorefresh stays off for the
	// same reason (it regenerates when the interface addresses change).
	p("tlscertduration=17520h")
	// Spend coins in random order, not largest first: on-chain spending
	// links fewer of the node's own outputs over time.
	p("coin-selection-strategy=random")
	// A few channel opens at the same time (an LSP or a bought channel next
	// to a peer's own open); minchansize keeps out small spam.
	p("maxpendingchannels=3")
	// Canceled invoices are only weight: BTCPay makes one per checkout and
	// most expire unpaid.
	p("gc-canceled-invoices-on-startup=true")
	p("gc-canceled-invoices-on-the-fly=true")
	// Looking through blocks for the wallet's money, btcwallet warns about
	// every taproot input: thousands of lines a second, and it takes more than twice as long.
	p("debuglevel=info,BTWL=error")
	p("wallet-unlock-password-file=/data/lnd/.wallet-password")
	p("wallet-unlock-allow-create=true")
	p("\n[Bitcoin]")
	p("bitcoin.%s=true", s.Network)
	p("bitcoin.node=bitcoind")
	p("\n[Bitcoind]")
	p("bitcoind.rpchost=%s", gateRPC)
	p("bitcoind.rpcuser=raitaro")
	p("bitcoind.rpcpass=%s", rpcPassword)
	p("bitcoind.zmqpubrawblock=tcp://127.0.0.1:28332")
	p("bitcoind.zmqpubrawtx=tcp://127.0.0.1:28333")
	p("\n[db]")
	// Everything lnd must not lose lives in Postgres: that is what a second
	// machine will replicate. Local socket only, see docs/architecture.md.
	p("db.backend=postgres")
	p("db.postgres.dsn=postgres://lnd@/lnd?host=/run/raitaro-pg")
	p("db.postgres.timeout=0")
	p("db.use-native-sql=true")
	p("\n[tor]")
	p("tor.active=true")
	p("tor.socks=%s", gateSocks)
	if s.Network != "regtest" {
		p("tor.streamisolation=true")
	}
	p("\n[protocol]")
	// Channels above 0.167 BTC, and private taproot channels when a peer
	// asks for one; both were on before the image (rootfs/etc/lnd/lnd.conf).
	p("protocol.wumbo-channels=true")
	p("protocol.simple-taproot-chans=true")
	if s.Chain == "prune" {
		// To check other people's channels lnd needs the old block of each.
		// A prune node has to get them from other nodes, gigabytes of them:
		// it stopped at 3,200 of 25,000 channels and could not find the way to
		// many receivers. Unchecked it has them all in half an hour, some of
		// them closed ones, which costs a payment another try. lnd advises
		// against this with bitcoind; the node's own channels are watched
		// on the chain either way.
		p("\n[routing]")
		p("routing.assumechanvalid=true")
	}
	p("\n[wtclient]")
	// Back up channel states to watchtowers, once one is added:
	// raitaro ln wtclient add PUBKEY@HOST. Without a tower this does nothing.
	p("wtclient.active=true")
	if s.Watchtower != "" {
		p("\n[watchtower]")
		// Clients reach it where the firewall lets them (firewall.go).
		p("watchtower.active=true")
		p("watchtower.listen=0.0.0.0:9911")
	}
	p("\n[gossip]")
	// lnd bans a peer without a channel after 100 points for bad gossip,
	// mostly harmless outdated announcements; on 2026-12-01 that banned
	// Amboss while it was to open a bought channel. 0 would turn bans off.
	p("gossip.ban-threshold=10000")
	return b.String()
}

var sshKeyRe = regexp.MustCompile(`^(ssh-ed25519|ssh-rsa|ecdsa-sha2-nistp(256|384|521)|sk-ssh-ed25519@openssh\.com|sk-ecdsa-sha2-nistp256@openssh\.com) [A-Za-z0-9+/]+=*( [^\r\n]*)?$`)

// CheckSSHKey accepts one public key without options.
func CheckSSHKey(line string) (string, error) {
	line = strings.TrimSpace(line)
	if !sshKeyRe.MatchString(line) {
		return "", errors.New("not a public ssh key (one line, starting with e.g. ssh-ed25519)")
	}
	return line, nil
}

func randomHex(n int) string {
	b := make([]byte, n)
	rand.Read(b)
	return hex.EncodeToString(b)
}

// WriteFile replaces path in one step and reports whether the content changed.
func WriteFile(path string, data []byte, mode os.FileMode, uid, gid int) (bool, error) {
	if old, err := os.ReadFile(path); err == nil && bytes.Equal(old, data) {
		return false, errors.Join(os.Chown(path, uid, gid), os.Chmod(path, mode))
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".new-*")
	if err != nil {
		return false, err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(data)
	err = errors.Join(err, f.Chown(uid, gid), f.Chmod(mode), f.Sync(), f.Close())
	if err != nil {
		return false, err
	}
	if err := os.Rename(f.Name(), path); err != nil {
		return false, err
	}
	d, err := os.Open(filepath.Dir(path))
	if err != nil {
		return true, err
	}
	defer d.Close()
	return true, d.Sync()
}
