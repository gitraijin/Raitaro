package node

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"raitaro/internal/api"
)

var rpcClient = &http.Client{Timeout: 10 * time.Second}

func bitcoinRPC(ctx context.Context, method string, out any, params ...any) error {
	password, err := secret("bitcoin-rpc")
	if err != nil {
		return err
	}
	if params == nil {
		params = []any{}
	}
	body, err := json.Marshal(map[string]any{"jsonrpc": "1.0", "id": "raitarod", "method": method, "params": params})
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, "POST", "http://127.0.0.1:8332/", bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.SetBasicAuth("raitaro", password)
	res, err := rpcClient.Do(req)
	if err != nil {
		return errors.New("starting")
	}
	defer res.Body.Close()
	var r struct {
		Result json.RawMessage
		Error  *struct{ Message string }
	}
	if err := json.NewDecoder(res.Body).Decode(&r); err != nil {
		return fmt.Errorf("bitcoind answered %s", res.Status)
	}
	if r.Error != nil {
		return errors.New(r.Error.Message)
	}
	return json.Unmarshal(r.Result, out)
}

func bitcoinStatus(ctx context.Context) (b api.Bitcoin) {
	var info struct {
		Blocks, Headers      int64
		VerificationProgress float64
		InitialBlockDownload bool
		Pruned               bool
		SizeOnDisk           int64 `json:"size_on_disk"`
	}
	if err := bitcoinRPC(ctx, "getblockchaininfo", &info); err != nil {
		b.Detail = err.Error()
		return b
	}
	b = api.Bitcoin{Ready: true, Blocks: info.Blocks, Headers: info.Headers, Progress: info.VerificationProgress,
		Syncing: info.InitialBlockDownload || behind(info.Blocks, info.Headers), Pruned: info.Pruned, Size: info.SizeOnDisk}
	bitcoinRPC(ctx, "getconnectioncount", &b.Peers)
	return b
}

// behind: Core calls the first sync done as soon as its tip is less than a day
// old, which can still be 150 blocks short. A few blocks are everyday life.
func behind(blocks, headers int64) bool { return headers-blocks > 6 }

// recentBitcoin is bitcoinStatus for people who look: while bitcoind catches up
// it lets a question wait for seconds, and a page must not stand still that
// long. After a moment the last answer counts, for up to two minutes.
type recentBitcoin struct {
	mu   sync.Mutex
	ask  func(context.Context) api.Bitcoin
	busy chan struct{} // closed when the question under way is answered
	last api.Bitcoin
	at   time.Time
}

func (r *recentBitcoin) get(patience time.Duration) api.Bitcoin {
	r.mu.Lock()
	if r.busy == nil {
		done := make(chan struct{})
		r.busy = done
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			b := r.ask(ctx)
			r.mu.Lock()
			r.last, r.at, r.busy = b, time.Now(), nil
			r.mu.Unlock()
			close(done)
		}()
	}
	busy := r.busy
	r.mu.Unlock()
	select {
	case <-busy:
	case <-time.After(patience):
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if time.Since(r.at) > 2*time.Minute {
		return api.Bitcoin{Detail: "bitcoind is busy"}
	}
	return r.last
}

// lndREST calls lnd's local REST API. macaroon is a file name or "".
func lndREST(ctx context.Context, method, path, macaroon string, in, out any) error {
	res, err := lndDo(ctx, method, path, macaroon, in, 60*time.Second)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	data, err := io.ReadAll(io.LimitReader(res.Body, 16<<20))
	if err != nil {
		return err
	}
	if res.StatusCode != http.StatusOK {
		var e struct{ Message string }
		json.Unmarshal(data, &e)
		return fmt.Errorf("lnd: %s", cmpOr(e.Message, res.Status))
	}
	if out == nil {
		return nil
	}
	return json.Unmarshal(data, out)
}

func lndDo(ctx context.Context, method, path, macaroon string, in any, patience time.Duration) (*http.Response, error) {
	pem, err := os.ReadFile(lndDir + "/tls.cert")
	if err != nil {
		return nil, errors.New("lnd is starting")
	}
	pool := x509.NewCertPool()
	pool.AppendCertsFromPEM(pem)
	// A client per call: lnd may have made a new certificate.
	tr := &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool, ServerName: "localhost"}, DisableKeepAlives: true}
	client := &http.Client{Transport: tr, Timeout: patience}
	var body io.Reader
	if in != nil {
		data, err := json.Marshal(in)
		if err != nil {
			return nil, err
		}
		body = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method, "https://127.0.0.1:8080"+path, body)
	if err != nil {
		return nil, err
	}
	if macaroon != "" {
		m, err := os.ReadFile(macaroon)
		if err != nil {
			return nil, err
		}
		req.Header.Set("Grpc-Metadata-macaroon", hex.EncodeToString(m))
	}
	res, err := client.Do(req)
	if err != nil {
		return nil, errors.New("lnd is not reachable yet")
	}
	return res, nil
}

func cmpOr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

func lndState(ctx context.Context) string {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	var r struct{ State string }
	if lndREST(ctx, "GET", "/v1/state", "", nil, &r) != nil {
		return ""
	}
	return r.State
}

func lightningStatus(ctx context.Context, s *api.Setup) api.Lightning {
	network := s.Network
	if s.Lightning == "cln" {
		return clnStatus(ctx, network)
	}
	switch lndState(ctx) {
	case "":
		return api.Lightning{State: "waiting"}
	case "NON_EXISTING":
		return api.Lightning{State: "no-wallet"}
	case "LOCKED":
		return api.Lightning{State: "locked"}
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	var i struct {
		Alias          string
		Identity       string `json:"identity_pubkey"`
		Synced         bool   `json:"synced_to_chain"`
		ActiveChannels int    `json:"num_active_channels"`
		Peers          int    `json:"num_peers"`
	}
	if lndREST(ctx, "GET", "/v1/getinfo", macaroonDir(network)+"/readonly.macaroon", nil, &i) != nil {
		return api.Lightning{State: "starting"}
	}
	return api.Lightning{State: "ready", Alias: i.Alias, Pubkey: i.Identity, Synced: i.Synced,
		Channels: i.ActiveChannels, Peers: i.Peers}
}

func macaroonDir(network string) string { return lndDir + "/data/chain/bitcoin/" + network }

// pendingSeed is a seed the user has seen but not confirmed. It lives only in
// memory: the wallet is made once the user has shown that the words are noted.
type pendingSeed struct {
	words   []string
	ask     []int
	expires time.Time
}

func (n *Node) NewSeed(ctx context.Context) (*api.Seed, error) {
	n.walletMu.Lock()
	defer n.walletMu.Unlock()
	if n.Cluster() != nil && !n.Active() {
		return nil, errors.New("make the wallet on the active machine")
	}
	if s := n.Setup(); s != nil && s.Lightning == "cln" {
		seed, err := n.clnNewSeed(ctx, s.Network)
		if err != nil {
			return nil, err
		}
		return n.offerSeed(seed.words)
	}
	switch st := lndState(ctx); st {
	case "NON_EXISTING":
	case "":
		return nil, errors.New("Lightning is still starting, try again in a moment")
	default:
		return nil, errors.New("the wallet already exists")
	}
	var r struct {
		Words []string `json:"cipher_seed_mnemonic"`
	}
	if err := lndREST(ctx, "GET", "/v1/genseed", "", nil, &r); err != nil {
		return nil, err
	}
	if len(r.Words) != 24 {
		return nil, errors.New("lnd returned an unexpected seed")
	}
	return n.offerSeed(r.Words)
}

// offerSeed remembers the words until three of them have come back.
func (n *Node) offerSeed(words []string) (*api.Seed, error) {
	var ask []int
	for len(ask) < 3 {
		i, err := rand.Int(rand.Reader, big.NewInt(int64(len(words))))
		if err != nil {
			return nil, err
		}
		if w := int(i.Int64()) + 1; !slices.Contains(ask, w) {
			ask = append(ask, w)
		}
	}
	slices.Sort(ask)
	n.mu.Lock()
	n.seed = &pendingSeed{words: words, ask: ask, expires: time.Now().Add(time.Hour)}
	n.mu.Unlock()
	return &api.Seed{Words: words, Ask: ask}, nil
}

func (n *Node) ConfirmSeed(ctx context.Context, words []string) error {
	n.walletMu.Lock()
	defer n.walletMu.Unlock()
	n.mu.Lock()
	seed := n.seed
	n.mu.Unlock()
	if seed == nil || time.Now().After(seed.expires) {
		return errors.New("no seed is waiting for confirmation, start again")
	}
	if !seed.matches(words) {
		return errors.New("the words do not match, check your notes")
	}
	var err error
	if s := n.Setup(); s != nil && s.Lightning == "cln" {
		err = n.clnMakeWallet(ctx, s.Network, seed.words)
		defer n.wake()
	} else {
		err = initLnd(ctx, seed.words)
	}
	if err != nil {
		return err
	}
	// The wallet is made: the lightning choice is fixed with it.
	n.mu.Lock()
	n.seed = nil
	if n.setup != nil {
		n.setup.Wallet = true
		err = writeSetup(n.setup)
	}
	n.mu.Unlock()
	return err
}

func initLnd(ctx context.Context, words []string) error {
	password, err := secret("lnd-wallet-password")
	if err != nil {
		return err
	}
	return lndREST(ctx, "POST", "/v1/initwallet", "", map[string]any{
		"wallet_password":      base64.StdEncoding.EncodeToString([]byte(password)),
		"cipher_seed_mnemonic": words,
	}, nil)
}

// RestoreWallet brings back a lost node's wallet: lnd rescans the chain for
// its on-chain funds, and with the channel backup it asks every former
// channel partner to close; the channel funds then come back on-chain.
func (n *Node) RestoreWallet(ctx context.Context, words []string, backup []byte) error {
	n.walletMu.Lock()
	defer n.walletMu.Unlock()
	s := n.Setup()
	switch {
	case s == nil:
		return errors.New("set up the node first")
	case s.Wallet:
		return errors.New("the wallet already exists")
	case n.Cluster() != nil && !n.Active():
		return errors.New("restore on the active machine")
	}
	for i, w := range words {
		words[i] = strings.ToLower(strings.TrimSpace(w))
	}
	if s.Lightning == "cln" {
		if err := n.clnRestore(ctx, s.Network, words, backup); err != nil {
			return err
		}
		return n.hasWallet()
	}
	if len(words) != 24 {
		return errors.New("give all 24 words, in order")
	}
	switch st := lndState(ctx); st {
	case "NON_EXISTING":
	case "":
		return errors.New("Lightning is still starting, try again in a moment")
	default:
		return errors.New("the wallet already exists")
	}
	password, err := secret("lnd-wallet-password")
	if err != nil {
		return err
	}
	req := map[string]any{
		"wallet_password":      base64.StdEncoding.EncodeToString([]byte(password)),
		"cipher_seed_mnemonic": words,
		// How many addresses per account lnd looks at for funds: plenty for
		// a node that has been running for years.
		"recovery_window": 2500,
	}
	if len(backup) > 0 {
		req["channel_backups"] = map[string]any{
			"multi_chan_backup": map[string]any{"multi_chan_backup": base64.StdEncoding.EncodeToString(backup)},
		}
	}
	if err := lndREST(ctx, "POST", "/v1/initwallet", "", req, nil); err != nil {
		return err
	}
	return n.hasWallet()
}

// hasWallet fixes the choice of the Lightning software.
func (n *Node) hasWallet() error {
	defer n.wake()
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.setup != nil {
		n.setup.Wallet = true
		return writeSetup(n.setup)
	}
	return nil
}

func (p *pendingSeed) matches(words []string) bool {
	if len(words) != len(p.ask) {
		return false
	}
	for i, w := range words {
		if !strings.EqualFold(strings.TrimSpace(w), p.words[p.ask[i]-1]) {
			return false
		}
	}
	return true
}

// AskText: "3, 11 and 20".
func AskText(ask []int) string {
	var s []string
	for _, a := range ask {
		s = append(s, strconv.Itoa(a))
	}
	if len(s) < 2 {
		return strings.Join(s, "")
	}
	return strings.Join(s[:len(s)-1], ", ") + " and " + s[len(s)-1]
}
