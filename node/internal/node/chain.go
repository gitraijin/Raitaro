package node

// What the Bitcoin window shows: the newest blocks, the difficulty, what waits, and
// where the peers are. Everything comes from the node's own bitcoind.

import (
	"context"
	"encoding/hex"
	"errors"
	"math"
	"net/netip"
	"strings"
	"sync"
	"time"

	"raitaro/internal/api"
)

const newestBlocks = 6

type chainView struct {
	mu     sync.Mutex
	at     time.Time
	last   *api.Chain
	blocks map[string]api.Block // by hash
}

func (n *Node) Chain(ctx context.Context) (*api.Chain, error) {
	s := n.Setup()
	if s == nil || s.Chain == "witness" {
		return nil, errors.New("this machine cannot do that")
	}
	v := &n.chain
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.last != nil && time.Since(v.at) < 4*time.Second {
		return v.last, nil
	}
	out, err := v.look(ctx, s.Network)
	if err != nil {
		return nil, err
	}
	v.last, v.at = out, time.Now()
	return out, nil
}

func (v *chainView) look(ctx context.Context, network string) (*api.Chain, error) {
	var info struct {
		Blocks     int64
		Best       string `json:"bestblockhash"`
		Difficulty float64
	}
	if err := bitcoinRPC(ctx, "getblockchaininfo", &info); err != nil {
		return nil, err
	}
	out := &api.Chain{Height: info.Blocks, Difficulty: info.Difficulty, Blocks: []api.Block{}, Networks: map[string]int{}, Countries: map[string]int{}}
	fresh := map[string]api.Block{}
	for hash := info.Best; len(out.Blocks) < newestBlocks && hash != ""; {
		b, ok := v.blocks[hash]
		if !ok {
			var err error
			if b, err = readBlock(ctx, hash); err != nil {
				break // a prune node or one that is far behind has fewer of them
			}
		}
		fresh[hash] = b
		out.Blocks = append(out.Blocks, b)
		hash = b.Previous
	}
	v.blocks = fresh
	bitcoinRPC(ctx, "getnetworkhashps", &out.Hashrate)

	halving, period := int64(210000), int64(2016)
	if network == "regtest" {
		halving, period = 150, 0
	}
	out.Halving = halving - info.Blocks%halving
	if period > 0 && len(out.Blocks) > 0 {
		var hash string
		var first struct{ Time int64 }
		start := info.Blocks - info.Blocks%period
		if bitcoinRPC(ctx, "getblockhash", &hash, start) == nil && bitcoinRPC(ctx, "getblockheader", &first, hash) == nil {
			out.Retarget = retarget(info.Blocks, period, first.Time, out.Blocks[0].Time)
		}
	}

	var pool struct {
		Size, Bytes int64
		MinFee      float64 `json:"mempoolminfee"`
	}
	if bitcoinRPC(ctx, "getmempoolinfo", &pool) == nil {
		out.Mempool = api.Mempool{Txs: pool.Size, Size: pool.Bytes}
	}
	out.Fees = feeRates(ctx, pool.MinFee*1e5)

	var peers []struct {
		Addr, Network string
		Inbound       bool
	}
	bitcoinRPC(ctx, "getpeerinfo", &peers)
	for _, p := range peers {
		if p.Inbound {
			out.In++
		} else {
			out.Out++
		}
		out.Networks[p.Network]++
		if p.Network == "ipv4" || p.Network == "ipv6" {
			if a, err := netip.ParseAddrPort(p.Addr); err == nil {
				if cc := country(a.Addr()); cc != "" {
					out.Countries[cc]++
				}
			}
		}
	}
	return out, nil
}

// retarget: the difficulty changes every 2016 blocks, by how much faster or slower
// than ten minutes they came. After few blocks that says nothing yet.
func retarget(height, period, start, now int64) *api.Retarget {
	done := height % period
	r := &api.Retarget{Left: period - done, Done: float64(done) / float64(period)}
	if done < 72 || now <= start {
		return r
	}
	pace := float64(now-start) / float64(done)
	change := math.Min(math.Max(600/pace, .25), 4) - 1
	r.Change = &change
	r.At = now + int64(pace*float64(r.Left))
	return r
}

// feeRates in sat/vB, for the next block, about an hour, about a day.
func feeRates(ctx context.Context, least float64) (f api.Fees) {
	least = math.Max(least, 1)
	for i, to := range []*float64{&f.Fast, &f.Hour, &f.Day} {
		var e struct{ FeeRate float64 }
		bitcoinRPC(ctx, "estimatesmartfee", &e, []int{2, 6, 144}[i])
		*to = math.Max(math.Ceil(e.FeeRate*1e6)/10, least)
	}
	return f
}

func readBlock(ctx context.Context, hash string) (b api.Block, err error) {
	var x struct {
		Height, Time, Size, Weight int64
		NTx                        int64  `json:"nTx"`
		Previous                   string `json:"previousblockhash"`
		Tx                         []string
	}
	if err := bitcoinRPC(ctx, "getblock", &x, hash, 1); err != nil {
		return b, err
	}
	b = api.Block{Hash: hash, Height: x.Height, Time: x.Time, Size: x.Size, Weight: x.Weight, Txs: x.NTx, Previous: x.Previous}
	var stats struct {
		TotalFee    int64     `json:"totalfee"`
		Subsidy     int64     `json:"subsidy"`
		Percentiles []float64 `json:"feerate_percentiles"`
	}
	if bitcoinRPC(ctx, "getblockstats", &stats, hash, []string{"totalfee", "subsidy", "feerate_percentiles"}) == nil {
		b.Fees, b.Reward = stats.TotalFee, stats.TotalFee+stats.Subsidy
		if len(stats.Percentiles) == 5 {
			b.FeeRate = stats.Percentiles[2]
		}
	}
	if len(x.Tx) > 0 {
		var tx struct{ Vin []struct{ Coinbase string } }
		if bitcoinRPC(ctx, "getrawtransaction", &tx, x.Tx[0], true, hash) == nil && len(tx.Vin) > 0 {
			b.Miner = miner(tx.Vin[0].Coinbase)
		}
	}
	return b, nil
}

// Miners write their name into the first transaction. Only names we know: anybody can
// write anything there.
var miners = [][2]string{{"foundry", "Foundry USA"}, {"antpool", "AntPool"}, {"viabtc", "ViaBTC"}, {"f2pool", "F2Pool"}, {"spiderpool", "SpiderPool"},
	{"mara ", "MARA"}, {"marapool", "MARA"}, {"luxor", "Luxor"}, {"secpool", "SECPOOL"}, {"binance", "Binance"}, {"sbicrypto", "SBI Crypto"}, {"ocean.xyz", "OCEAN"},
	{"braiins", "Braiins"}, {"slush", "Braiins"}, {"btc.com", "BTC.com"}, {"btccom", "BTC.com"}, {"poolin", "Poolin"}, {"whitepool", "WhitePool"},
	{"mining-squared", "Mining Squared"}, {"ultimus", "ULTIMUSPOOL"}, {"public-pool", "Public Pool"}, {"nicehash", "NiceHash"}, {"ckpool", "Solo CKPool"}}

func miner(coinbase string) string {
	raw, _ := hex.DecodeString(coinbase)
	text := strings.ToLower(string(raw))
	for _, m := range miners {
		if strings.Contains(text, m[0]) {
			return m[1]
		}
	}
	return ""
}
