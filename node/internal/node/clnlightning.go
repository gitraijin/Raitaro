package node

// The Lightning window with Core Lightning: the same actions as with lnd (lightning.go).

import (
	"cmp"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math"
	"net"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"raitaro/internal/api"
)

const (
	clnReserve   = 25_000 // its min-emergency-msat
	clnCloseRate = 25     // sat/vB a peer may always ask for: about 3500 sat
)

var errClnReserve = errors.New("the node first needs a small reserve of its own on-chain: 25000 sat")

type cln struct {
	ctx     context.Context
	network string
}

func (c cln) call(method string, params map[string]any, out any) error {
	return clnCall(c.ctx, c.network, method, params, out)
}

// spend is call for what moves money: only a no of Core Lightning itself is a no.
func (c cln) spend(method string, params map[string]any, out any) error {
	err := c.call(method, params, out)
	var no *clnError
	if err == nil || errors.Is(err, errNoLnd) || errors.As(err, &no) {
		return err
	}
	return errUnsure
}

func (n *Node) clnLightning(c cln, action string, in api.LightningRequest) (any, error) {
	switch action {
	case "view":
		v, err := c.view()
		if err == nil {
			v.Funding, v.Limit = n.waitingFunding(), readPurse()
		}
		return v, err
	case "address":
		return c.address()
	case "invoice":
		return c.invoice(in)
	case "paid":
		if !hashForm.MatchString(in.Hash) {
			return nil, errors.New("that is not an invoice")
		}
		var x struct{ Invoices []struct{ Status string } }
		err := c.call("listinvoices", map[string]any{"payment_hash": in.Hash}, &x)
		return map[string]bool{"paid": len(x.Invoices) > 0 && x.Invoices[0].Status == "paid"}, err
	case "decode":
		return c.decode(in.Text)
	case "pay":
		return c.pay(in)
	case "send":
		return c.send(in)
	case "open":
		return c.open(in)
	case "limit":
		return struct{}{}, n.setPurse(c.ctx, in)
	case "fund":
		return n.clnFund(c, in)
	case "funded":
		return n.clnFunded(c, in)
	case "unfund":
		return struct{}{}, n.clnUnfund(c, in.Hash)
	case "close":
		return struct{}{}, c.close(in)
	}
	return nil, errors.New("no such action")
}

// clnAddress was handed out last. It stays until something has arrived there.
var clnAddress struct {
	sync.Mutex
	text string
}

func (c cln) address() (any, error) {
	clnAddress.Lock()
	defer clnAddress.Unlock()
	if clnAddress.text != "" {
		var all clnFunds
		if err := c.call("listfunds", map[string]any{"spent": true}, &all); err != nil {
			return nil, err
		}
		for _, o := range all.Outputs {
			if o.Address == clnAddress.text {
				clnAddress.text = ""
				break
			}
		}
	}
	if clnAddress.text == "" {
		var out struct{ Bech32 string }
		if err := c.call("newaddr", map[string]any{"addresstype": "bech32"}, &out); err != nil {
			return nil, err
		}
		clnAddress.text = out.Bech32
	}
	return map[string]string{"Address": clnAddress.text}, nil
}

type clnFunds struct {
	Outputs []struct {
		TxID     string
		Output   int
		Address  string
		Amount   int64 `json:"amount_msat"`
		Status   string
		Reserved bool
	}
}

func (f clnFunds) sum() (confirmed, unconfirmed, reserved int64) {
	for _, o := range f.Outputs {
		switch {
		case o.Status == "spent":
		case o.Status == "unconfirmed":
			unconfirmed += o.Amount / 1000
		case o.Reserved || o.Status == "immature":
			reserved += o.Amount / 1000
		default:
			confirmed += o.Amount / 1000
		}
	}
	return
}

// spend marks what a transaction in no block yet uses up. Core Lightning does that only
// with the block, and until then the coin and what became of it would both count.
func (f clnFunds) spend(txs []clnTx) {
	for _, t := range txs {
		for _, in := range t.Inputs {
			for i, o := range f.Outputs {
				if t.Height == 0 && o.TxID == in.TxID && o.Output == in.Index {
					f.Outputs[i].Status = "spent"
				}
			}
		}
	}
}

// from: is something of this transaction in the wallet?
func (f clnFunds) from(tx string) bool {
	for _, o := range f.Outputs {
		if tx != "" && o.TxID == tx {
			return true
		}
	}
	return false
}

type clnChannel struct {
	Peer         string `json:"peer_id"`
	Connected    bool   `json:"peer_connected"`
	State        string
	ID           string `json:"channel_id"`
	TxID         string `json:"funding_txid"`
	Out          int    `json:"funding_outnum"`
	Last         string `json:"scratch_txid"` // the transaction that would close it, or does
	Private      bool
	Opener       string
	CloseTo      string `json:"close_to"`
	Ours         int64  `json:"to_us_msat"`
	Total        int64  `json:"total_msat"`
	Sent         int64  `json:"out_fulfilled_msat"`
	Received     int64  `json:"in_fulfilled_msat"`
	Reserve      int64  `json:"our_reserve_msat"` // stays on this side until it is closed
	TheirReserve int64  `json:"their_reserve_msat"`
	Status       []string
	Htlcs        []struct {
		Amount int64 `json:"amount_msat"`
	}
	Changes []struct {
		New string `json:"new_state"`
	} `json:"state_changes"`
}

func (c clnChannel) point() string { return fmt.Sprintf("%s:%d", c.TxID, c.Out) }

// state is what the window calls it: open, opening, closing or forced; "" when
// nothing is left to wait for (Core Lightning remembers it for another 100 blocks).
func (c clnChannel) state() string {
	switch c.State {
	case "CHANNELD_NORMAL", "CHANNELD_AWAITING_SPLICE":
		return "open"
	case "CHANNELD_AWAITING_LOCKIN", "DUALOPEND_OPEN_COMMITTED", "DUALOPEND_OPEN_COMMIT_READY", "DUALOPEND_AWAITING_LOCKIN":
		return "opening"
	case "CHANNELD_SHUTTING_DOWN", "CLOSINGD_SIGEXCHANGE", "CLOSINGD_COMPLETE":
		return "closing"
	case "AWAITING_UNILATERAL":
		return "forced"
	case "FUNDING_SPEND_SEEN", "ONCHAIN":
		if slices.ContainsFunc(c.Status, func(s string) bool { return strings.Contains(s, "All outputs resolved") }) {
			return ""
		}
		for _, x := range c.Changes {
			if x.New == "CLOSINGD_COMPLETE" { // both agreed: it is an ordinary payment
				if c.State == "ONCHAIN" {
					return ""
				}
				return "closing"
			}
		}
		return "forced"
	}
	return "" // it has not begun
}

func (c cln) channels() ([]clnChannel, error) {
	var x struct{ Channels []clnChannel }
	return x.Channels, c.call("listpeerchannels", nil, &x)
}

func (c cln) view() (*api.LightningView, error) {
	var info clnInfo
	if err := c.call("getinfo", nil, &info); err != nil {
		return nil, errNoLnd
	}
	out := &api.LightningView{Alias: info.Alias, Pubkey: info.ID, URIs: []string{}, Synced: info.synced(), Channels: []api.Channel{}}
	for _, a := range info.Address {
		out.URIs = append(out.URIs, info.ID+"@"+net.JoinHostPort(a.Address, fmt.Sprint(a.Port)))
	}
	var funds clnFunds
	if err := c.call("listfunds", nil, &funds); err != nil {
		return nil, err
	}
	var txs struct{ Transactions []clnTx }
	if err := c.call("listtransactions", nil, &txs); err != nil {
		return nil, err
	}
	funds.spend(txs.Transactions)
	out.Chain, out.Unconfirmed, out.Reserved = funds.sum()
	list, err := c.channels()
	if err != nil {
		return nil, err
	}
	for _, x := range list {
		state := x.state()
		if state == "" {
			continue
		}
		ch := api.Channel{State: state, Point: x.point(), Peer: x.Peer, Alias: aliasOf(c.alias(x.Peer), x.Peer), Capacity: x.Total / 1000,
			Local: x.Ours / 1000, Remote: (x.Total - x.Ours) / 1000, Sent: x.Sent / 1000, Received: x.Received / 1000,
			Active: state == "open" && x.Connected, Private: x.Private, Mine: x.Opener == "local"}
		if x.CloseTo != "" { // a script; bitcoind knows how it is written
			var to struct{ Address string }
			bitcoinRPC(c.ctx, "decodescript", &to, x.CloseTo)
			var own struct{ Addresses []json.RawMessage }
			if to.Address != "" && c.call("listaddresses", map[string]any{"address": to.Address}, &own) == nil && len(own.Addresses) == 0 {
				ch.PayTo = to.Address
			}
		}
		for _, h := range x.Htlcs {
			ch.Unsettled += h.Amount / 1000
		}
		switch {
		case ch.Active:
			out.Local += max(x.Ours-x.Reserve, 0) / 1000
			out.Remote += max(x.Total-x.Ours-x.TheirReserve, 0) / 1000
		case state == "open":
			out.Idle += ch.Local
		case !funds.from(x.Last): // else it is on its way into the wallet, and counted there
			out.Pending += ch.Local
		}
		out.Channels = append(out.Channels, ch)
	}
	order := map[string]int{"opening": 0, "closing": 1, "forced": 2, "open": 3}
	slices.SortStableFunc(out.Channels, func(a, b api.Channel) int {
		return cmp.Or(cmp.Compare(order[a.State], order[b.State]), cmp.Compare(b.Capacity, a.Capacity))
	})
	out.History = c.history()
	var pool struct {
		MinFee float64 `json:"mempoolminfee"`
	}
	bitcoinRPC(c.ctx, "getmempoolinfo", &pool)
	out.Fees = feeRates(c.ctx, pool.MinFee*1e5)
	return out, nil
}

func (c cln) alias(pubkey string) string {
	var x struct{ Nodes []struct{ Alias string } }
	if !pubkeyForm.MatchString(pubkey) || c.call("listnodes", map[string]any{"id": pubkey}, &x) != nil || len(x.Nodes) == 0 {
		return ""
	}
	return x.Nodes[0].Alias
}

// newest asks for the last ones that changed; Core Lightning only counts upwards.
func (c cln) newest(method, subsystem string, count int64, out any) {
	var last struct{ Updated int64 }
	c.call("wait", map[string]any{"subsystem": subsystem, "indexname": "updated", "nextvalue": 0}, &last)
	c.call(method, map[string]any{"index": "updated", "start": max(last.Updated-count, 0) + 1}, out)
}

func (c cln) history() []api.LightningEntry {
	const each = 25
	out := []api.LightningEntry{}
	var paid struct {
		Pays []struct {
			Hash      string `json:"payment_hash"`
			Status    string
			Created   int64 `json:"created_at"`
			Completed int64 `json:"completed_at"`
			Amount    int64 `json:"amount_msat"`
			Sent      int64 `json:"amount_sent_msat"`
		}
	}
	c.newest("listpays", "sendpays", 8*each, &paid) // one payment has many parts
	for _, p := range paid.Pays {
		if p.Status == "failed" {
			continue
		}
		amount := cmp.Or(p.Amount, p.Sent)
		out = append(out, api.LightningEntry{Kind: "pay", ID: p.Hash, At: cmp.Or(p.Completed, p.Created), Amount: -amount / 1000,
			Fee: max(p.Sent-amount, 0) / 1000, Waiting: p.Status != "complete"})
	}
	var got struct {
		Invoices []struct {
			Description, Status string
			Hash                string `json:"payment_hash"`
			Received            int64  `json:"amount_received_msat"`
			At                  int64  `json:"paid_at"`
		}
	}
	c.newest("listinvoices", "invoices", 8*each, &got)
	for _, i := range got.Invoices {
		if i.Status == "paid" {
			out = append(out, api.LightningEntry{Kind: "invoice", ID: i.Hash, At: i.At, Amount: i.Received / 1000, Text: i.Description})
		}
	}
	slices.Reverse(out) // oldest first so far: within one second the later one is on top
	out = append(out, c.chainHistory()...)
	slices.SortStableFunc(out, func(a, b api.LightningEntry) int { return cmp.Compare(b.At, a.At) })
	return out[:min(len(out), each)]
}

type clnTx struct {
	Hash   string
	Height int64 `json:"blockheight"`
	Inputs []struct {
		TxID  string
		Index int
	}
}

// leaving: what was sent and is in no block yet. The books learn of it only then.
func (c cln) leaving() []api.LightningEntry {
	var txs struct{ Transactions []clnTx }
	var all clnFunds
	if c.call("listtransactions", nil, &txs) != nil || c.call("listfunds", map[string]any{"spent": true}, &all) != nil {
		return nil
	}
	return clnLeaving(txs.Transactions, all, time.Now().Unix())
}

func clnLeaving(txs []clnTx, all clnFunds, now int64) (out []api.LightningEntry) {
	for _, t := range txs {
		if t.Height != 0 {
			continue
		}
		var amount int64
		for _, o := range all.Outputs {
			if o.TxID == t.Hash {
				amount += o.Amount
			}
			for _, i := range t.Inputs {
				if o.TxID == i.TxID && o.Output == i.Index {
					amount -= o.Amount
				}
			}
		}
		if amount != 0 {
			out = append(out, api.LightningEntry{Kind: "chain", ID: t.Hash, At: now, Amount: amount / 1000, Waiting: true})
		}
	}
	return out
}

type clnEvent struct {
	Type, Tag, TxID, Outpoint string
	Credit                    int64 `json:"credit_msat"`
	Debit                     int64 `json:"debit_msat"`
	At                        int64 `json:"timestamp"`
}

// chainHistory puts the coins that came and went together into transactions.
func (c cln) chainHistory() []api.LightningEntry {
	var x struct{ Events []clnEvent }
	c.call("bkpr-listaccountevents", map[string]any{"account": "wallet"}, &x)
	return append(c.leaving(), clnTransactions(x.Events)...)
}

func clnTransactions(events []clnEvent) (out []api.LightningEntry) {
	at := map[string]int{}
	for _, e := range events {
		id := e.TxID
		if id == "" { // it arrived with the transaction that made it
			id, _, _ = strings.Cut(e.Outpoint, ":")
		}
		if e.Type != "chain" || id == "" {
			continue
		}
		i, ok := at[id]
		if !ok {
			i = len(out)
			at[id] = i
			out = append(out, api.LightningEntry{Kind: "chain", ID: id, At: e.At})
		}
		out[i].Amount += e.Credit - e.Debit
	}
	for i := range out {
		out[i].Amount /= 1000
	}
	return out
}

func (c cln) invoice(in api.LightningRequest) (any, error) {
	if in.Amount < 0 || len(in.Text) > 600 {
		return nil, errors.New("the amount is not right")
	}
	var amount any = "any"
	if in.Amount > 0 {
		amount = in.Amount * 1000
	}
	var out struct {
		Request string `json:"bolt11"`
		Hash    string `json:"payment_hash"`
	}
	err := c.call("invoice", map[string]any{"amount_msat": amount, "label": "raitaro-" + randomHex(12), "description": in.Text, "expiry": 86400}, &out)
	return map[string]string{"request": out.Request, "hash": out.Hash}, err
}

// invoiceStart: what an invoice of this network begins with, before the amount.
func invoiceStart(network string) string {
	return map[string]string{"mainnet": "lnbc", "signet": "lntbs", "regtest": "lnbcrt"}[network]
}

func (c cln) decode(text string) (*api.Invoice, error) {
	text = plainInvoice(text)
	if len(text) > 4000 || !invoiceForm.MatchString(text) {
		return nil, errors.New("that is not an invoice")
	}
	// After the name comes an amount or the "1" that ends it.
	rest, ok := strings.CutPrefix(text, invoiceStart(c.network))
	if !ok || rest[0] < '0' || rest[0] > '9' {
		return nil, errors.New("that is not an invoice of this network")
	}
	var x struct {
		Type, Payee, Description string
		Valid                    bool
		Hash                     string `json:"payment_hash"`
		Amount                   int64  `json:"amount_msat"`
		At                       int64  `json:"created_at"`
		Expiry                   int64
	}
	if err := c.call("decode", map[string]any{"string": text}, &x); err != nil || !x.Valid || x.Type != "bolt11 invoice" {
		return nil, errors.New("that is not an invoice of this network")
	}
	amount := (x.Amount + 999) / 1000
	return &api.Invoice{Request: text, Hash: x.Hash, To: aliasOf(c.alias(x.Payee), x.Payee), Text: x.Description, Amount: amount, MaxFee: maxFee(amount), Expired: x.At+x.Expiry < time.Now().Unix()}, nil
}

func (c cln) pay(in api.LightningRequest) (any, error) {
	inv, err := c.decode(in.Text)
	if err != nil {
		return nil, err
	}
	if inv.Expired {
		return nil, errors.New("this invoice has expired")
	}
	req := map[string]any{"invstring": inv.Request, "retry_for": 60}
	amount := inv.Amount
	if amount == 0 {
		if amount = in.Amount; amount <= 0 {
			return nil, errors.New("the amount is not right")
		}
		req["amount_msat"] = amount * 1000
	} else if in.Amount != amount { // what was shown is what is paid
		return nil, errors.New("the amount is not right")
	}
	req["maxfee"] = maxFee(amount) * 1000
	var x struct {
		Amount int64 `json:"amount_msat"`
		Sent   int64 `json:"amount_sent_msat"`
	}
	err = c.spend("xpay", req, &x)
	var no *clnError
	if errors.As(err, &no) {
		return nil, clnPayError(no)
	}
	if err != nil {
		return nil, err
	}
	return map[string]int64{"fee": (x.Sent - x.Amount) / 1000}, nil
}

// clnPayError: the numbers are in the documentation of xpay.
func clnPayError(e *clnError) error {
	if strings.HasPrefix(e.Message, "Already paid") {
		return errors.New("this invoice is already paid")
	}
	// Code 200 stands for other things as well.
	if strings.Contains(e.Message, "still in progress") {
		return errOnItsWay
	}
	switch e.Code {
	case 203:
		return errors.New("the receiver does not take this payment")
	case 205, 206, 220:
		return errors.New("no way to the receiver was found")
	case 207:
		return errors.New("this invoice has expired")
	case 209, 210:
		return errors.New("the payment took too long and was given up")
	case 215:
		return errors.New("there is not enough in the channels")
	}
	return e
}

// clnRate: sat/vB in the unit of Core Lightning.
func clnRate(in api.LightningRequest) (string, error) {
	if !(in.Rate >= 1 && in.Rate <= 2000) {
		return "", errors.New("the fee is not right")
	}
	return fmt.Sprintf("%dperkb", int64(math.Ceil(in.Rate*1000))), nil
}

func (c cln) send(in api.LightningRequest) (any, error) {
	fee, err := clnRate(in)
	if err != nil {
		return nil, err
	}
	if !addressForm.MatchString(in.Address) {
		return nil, errors.New("that is not an address")
	}
	var amount any = "all"
	if !in.All {
		if in.Amount <= 0 {
			return nil, errors.New("the amount is not right")
		}
		amount = in.Amount
	}
	var out struct{ TxID string }
	return &out, c.spend("withdraw", map[string]any{"destination": in.Address, "satoshi": amount, "feerate": fee}, &out)
}

func (c cln) open(in api.LightningRequest) (any, error) {
	fee, err := clnRate(in)
	if err != nil {
		return nil, err
	}
	pubkey, host, err := peerOf(in.Peer)
	if err != nil {
		return nil, err
	}
	if in.Address != "" && !addressForm.MatchString(in.Address) {
		return nil, errors.New("that is not an address")
	}
	if !in.All && in.Amount < 20000 {
		return nil, errors.New("a channel needs at least 20000 sat")
	}
	if err := c.connect(pubkey, host); err != nil {
		return nil, err
	}
	req := map[string]any{"id": pubkey, "amount": in.Amount, "feerate": fee, "announce": !in.Private}
	if in.All {
		req["amount"] = "all"
	}
	if in.Address != "" {
		req["close_to"] = in.Address
	}
	err = c.spend("fundchannel", req, nil)
	var no *clnError
	if errors.As(err, &no) && (strings.Contains(no.Message, "not connected") || strings.Contains(no.Message, "openingd died")) {
		return nil, errors.New("the peer cannot be reached") // it hung up before anything was signed
	}
	return struct{}{}, noPayout(err)
}

func (c cln) connect(pubkey, host string) error {
	req := map[string]any{"id": pubkey}
	if host != "" {
		name, port, err := net.SplitHostPort(host)
		if err != nil {
			name, port = strings.Trim(host, "[]"), "9735"
		}
		req["host"], req["port"] = name, json.Number(port)
	}
	ctx, cancel := context.WithTimeout(c.ctx, 45*time.Second)
	defer cancel()
	// It says yes if the peer is there already.
	if err := (cln{ctx, c.network}).call("connect", req, nil); err != nil {
		if errors.Is(err, errNoLnd) {
			return err
		}
		return errors.New("the peer cannot be reached")
	}
	return nil
}

func (c cln) close(in api.LightningRequest) error {
	if !pointForm.MatchString(in.Point) {
		return errors.New("there is no such channel")
	}
	list, err := c.channels()
	if err != nil {
		return err
	}
	i := slices.IndexFunc(list, func(x clnChannel) bool { return x.point() == in.Point })
	if i < 0 {
		return errors.New("there is no such channel")
	}
	req := map[string]any{"id": list[i].ID, "unilateraltimeout": 0} // 0: never without the peer
	if in.Force {
		req["unilateraltimeout"] = 1
	} else {
		if _, err := clnRate(in); err != nil {
			return err
		}
		if !list[i].Connected {
			return errors.New("the peer cannot be reached")
		}
		// The rate is a wish: the peer has a say in it. With a hard limit an lnd that
		// wants more offers the middle, Core Lightning hangs up, and so on for ever.
		// lnd itself goes up to three times what was asked for.
		most := math.Ceil(max(3*in.Rate, clnCloseRate) * 1000)
		req["feerange"] = []string{"253perkw", fmt.Sprintf("%dperkb", int64(most))}
		if in.Address != "" {
			if !addressForm.MatchString(in.Address) {
				return errors.New("that is not an address")
			}
			req["destination"] = in.Address
		}
	}
	// It answers when the closing transaction is there. The peer may take its time,
	// and it goes on without anybody waiting.
	ctx, cancel := context.WithTimeout(c.ctx, 25*time.Second)
	defer cancel()
	err = (cln{ctx, c.network}).spend("close", req, nil)
	if errors.Is(err, errUnsure) && ctx.Err() != nil {
		return nil
	}
	return err
}

// --- a channel that a wallet elsewhere pays for, see funding.go -------------------

func (n *Node) clnFund(c cln, in api.LightningRequest) (*api.Funding, error) {
	pubkey, host, err := peerOf(in.Peer)
	if err != nil {
		return nil, err
	}
	if in.Amount < 20000 {
		return nil, errors.New("a channel needs at least 20000 sat")
	}
	if in.Address != "" && !addressForm.MatchString(in.Address) {
		return nil, errors.New("that is not an address")
	}
	if err := n.clnUnfund(c, ""); err != nil {
		return nil, err
	}
	// What it keeps back itself when it pays for a channel. Without it nobody can
	// raise the fee of a forced closing.
	var funds clnFunds
	if err := c.call("listfunds", nil, &funds); err != nil {
		return nil, err
	}
	if confirmed, unconfirmed, _ := funds.sum(); confirmed+unconfirmed < clnReserve {
		return nil, errClnReserve
	}
	if err := c.connect(pubkey, host); err != nil {
		return nil, err
	}
	req := map[string]any{"id": pubkey, "amount": in.Amount, "announce": !in.Private}
	if in.Address != "" {
		req["close_to"] = in.Address
	}
	var out struct {
		Address string `json:"funding_address"`
	}
	if err := c.call("fundchannel_start", req, &out); err != nil {
		return nil, noPayout(err)
	}
	f := &funding{stop: func() {}, Funding: api.Funding{ID: randomHex(32), Peer: pubkey, Alias: aliasOf(c.alias(pubkey), pubkey), Address: out.Address,
		Amount: in.Amount, PayTo: in.Address, Until: time.Now().Add(fundingTime).Unix()}}
	n.fundMu.Lock()
	defer n.fundMu.Unlock()
	if n.funding != nil {
		c.call("fundchannel_cancel", map[string]any{"id": pubkey}, nil)
		return nil, errors.New("another channel is waiting for its payment")
	}
	n.funding = f
	time.AfterFunc(time.Until(time.Unix(f.Until, 0)), func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		n.clnUnfund(cln{ctx, c.network}, f.ID)
	})
	shown := f.Funding
	return &shown, nil
}

func (n *Node) clnUnfund(c cln, id string) error {
	n.fundMu.Lock()
	f := n.funding
	if f == nil || id != "" && f.ID != id {
		n.fundMu.Unlock()
		return nil
	}
	if f.busy {
		n.fundMu.Unlock()
		return errors.New("another channel is waiting for its payment")
	}
	n.funding = nil
	n.fundMu.Unlock()
	c.call("fundchannel_cancel", map[string]any{"id": f.Peer}, nil)
	return nil
}

// clnFunded: bitcoind looks whether the payment is good, the peer signs the way back,
// and only then it is sent.
func (n *Node) clnFunded(c cln, in api.LightningRequest) (any, error) {
	raw, txid, err := readPSBT(in.PSBT)
	if err != nil {
		return nil, err
	}
	n.fundMu.Lock()
	f := n.funding
	if f == nil || f.ID != in.Hash || time.Now().Unix() >= f.Until {
		n.fundMu.Unlock()
		return nil, errNoFunding
	}
	if f.busy {
		n.fundMu.Unlock()
		return nil, errors.New("another channel is waiting for its payment")
	}
	f.busy = true
	n.fundMu.Unlock()
	over := false
	defer func() {
		n.fundMu.Lock()
		defer n.fundMu.Unlock()
		f.busy = false
		if over && n.funding == f {
			n.funding = nil
		}
	}()
	psbt := base64.StdEncoding.EncodeToString(raw)
	tx, err := checkPayment(c.ctx, psbt, txid, f.Address, f.Amount)
	if err != nil {
		return nil, err
	}
	// From here on the payment is this one; a second try would be another channel.
	over = true
	if err := c.spend("fundchannel_complete", map[string]any{"id": f.Peer, "psbt": psbt}, nil); err != nil {
		c.call("fundchannel_cancel", map[string]any{"id": f.Peer}, nil)
		return nil, err
	}
	if !n.gate.pass(c.ctx) {
		return nil, errors.New("no machine is active right now")
	}
	var sent string
	if err := bitcoinRPC(c.ctx, "sendrawtransaction", &sent, tx); err != nil {
		return nil, errUnsure
	}
	return map[string]string{"txid": sent}, nil
}

// btcToSats reads an amount as bitcoind writes it, without a detour over floats.
func btcToSats(v json.Number) int64 {
	whole, part, _ := strings.Cut(v.String(), ".")
	n, err := strconv.ParseInt(whole+(part + "00000000")[:8], 10, 64)
	if err != nil || len(part) > 8 {
		return -1
	}
	return n
}

// checkPayment finishes a signed payment and makes sure that the network would take
// it, that it pays exactly this, and that nobody can change its number later.
func checkPayment(ctx context.Context, psbt, txid, address string, amount int64) (string, error) {
	var final struct {
		Hex      string
		Complete bool
	}
	if err := bitcoinRPC(ctx, "finalizepsbt", &final, psbt); err != nil || !final.Complete {
		return "", errUnsigned
	}
	var tx struct {
		TxID string
		Vin  []struct {
			Witness []string `json:"txinwitness"`
		}
		Vout []struct {
			Value  json.Number
			Script struct{ Address string } `json:"scriptPubKey"`
		}
	}
	if err := bitcoinRPC(ctx, "decoderawtransaction", &tx, final.Hex); err != nil {
		return "", errNoPSBT
	}
	hits := 0
	for _, o := range tx.Vout {
		if o.Script.Address == address {
			if btcToSats(o.Value) != amount {
				hits = 2
			}
			hits++
		}
	}
	if hits != 1 {
		return "", errors.New("this payment does not send the exact amount to the address of the channel")
	}
	for _, i := range tx.Vin {
		if len(i.Witness) == 0 {
			return "", errors.New("the payment must come from SegWit addresses only (bc1…)")
		}
	}
	// A script in the input is part of the number: Core Lightning has read another one.
	if tx.TxID != txid {
		return "", errors.New("the payment must come from SegWit addresses only (bc1…)")
	}
	var ok []struct {
		Allowed bool
		Reason  string `json:"reject-reason"`
	}
	if err := bitcoinRPC(ctx, "testmempoolaccept", &ok, []string{final.Hex}); err != nil {
		return "", err
	}
	if len(ok) != 1 || !ok[0].Allowed {
		if len(ok) == 1 {
			log.Printf("lightning: the payment for the channel would be refused: %s", ok[0].Reason)
		}
		return "", errors.New("the network would not take this payment")
	}
	return final.Hex, nil
}
