package node

// The wallet and the channels in the desktop. lnd runs on the active machine only, so
// any other one asks there. What goes wrong while money moves is told apart from what
// did not happen: whoever pays twice because a page said "failed" has paid twice.

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"raitaro/internal/api"
)

var (
	errUnsure    = errors.New("there is no answer; look at the list before you try again")
	errNoLnd     = errors.New("Lightning is still starting, try again in a moment")
	pubkeyForm   = regexp.MustCompile(`^0[23][0-9a-f]{64}$`)
	pointForm    = regexp.MustCompile(`^([0-9a-f]{64}):([0-9]{1,5})$`)
	hashForm     = regexp.MustCompile(`^[0-9a-f]{64}$`)
	addressForm  = regexp.MustCompile(`^[a-zA-Z0-9]{14,100}$`)
	invoiceForm  = regexp.MustCompile(`^ln[a-z0-9]{50,1000}[a-z0-9]*$`)
	peerHostForm = regexp.MustCompile(`^[a-zA-Z0-9.:\[\]-]{4,120}$`)
)

// LightningMoves: the actions that spend something.
func LightningMoves(action string) bool {
	return slices.Contains([]string{"pay", "send", "open", "close", "fund", "funded"}, action)
}

func (n *Node) Lightning(ctx context.Context, action string, in api.LightningRequest) (any, error) {
	s, c := n.Setup(), n.Cluster()
	if s == nil || s.Chain == "witness" {
		return nil, errors.New("this machine cannot do that")
	}
	// Closing the page does not stop what has begun.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 110*time.Second)
	defer cancel()
	if c == nil || n.leads() {
		return n.localLightning(ctx, action, in)
	}
	leader, err := leaderName(ctx, c)
	if err != nil {
		return nil, err
	}
	for _, m := range c.Members {
		if m.node() == leader && m.ID != c.Self {
			var out json.RawMessage
			err := callPeer(ctx, c, m, "POST", "/lightning/"+action, in, &out)
			if err != nil && LightningMoves(action) && strings.HasSuffix(err.Error(), "is not answering") {
				err = errUnsure
			}
			return out, err
		}
	}
	return nil, errors.New("no machine is active right now")
}

func (n *Node) localLightning(ctx context.Context, action string, in api.LightningRequest) (any, error) {
	if n.Cluster() != nil && !n.leads() {
		return nil, errors.New("no machine is active right now")
	}
	if LightningMoves(action) {
		log.Printf("lightning: %s, from the desktop", action) // what and to whom is nobody's business
	}
	s := n.Setup()
	if s.Lightning == "cln" {
		return n.clnLightning(cln{ctx, s.Network}, action, in)
	}
	l := lnd{ctx: ctx, macaroon: macaroonDir(s.Network) + "/admin.macaroon"}
	switch action {
	case "view":
		v, err := l.view()
		if err == nil {
			v.Funding, v.Limit = n.waitingFunding(), readPurse()
		}
		return v, err
	case "address":
		var out struct{ Address string }
		return &out, l.call("GET", "/v1/newaddress?type=UNUSED_WITNESS_PUBKEY_HASH", nil, &out)
	case "invoice":
		return l.invoice(in)
	case "paid":
		if !hashForm.MatchString(in.Hash) {
			return nil, errors.New("that is not an invoice")
		}
		var x struct{ State string }
		err := l.call("GET", "/v1/invoice/"+in.Hash, nil, &x)
		return map[string]bool{"paid": x.State == "SETTLED"}, err
	case "decode":
		return l.decode(in.Text)
	case "pay":
		return l.pay(in)
	case "send":
		return l.send(in)
	case "open":
		return l.open(in)
	case "limit":
		return struct{}{}, n.setPurse(ctx, in)
	case "fund":
		return n.fund(l, in)
	case "funded":
		return n.funded(l, in)
	case "unfund":
		return struct{}{}, n.dropFunding(l, in.Hash)
	case "close":
		return struct{}{}, l.close(in)
	}
	return nil, errors.New("no such action")
}

type lnd struct {
	ctx      context.Context
	macaroon string
}

func (l lnd) call(method, path string, in, out any) error {
	return lndREST(l.ctx, method, path, l.macaroon, in, out)
}

// amount: lnd writes numbers as text.
type sats int64

func (s *sats) UnmarshalJSON(b []byte) error {
	v, err := strconv.ParseInt(strings.Trim(string(b), `"`), 10, 64)
	*s = sats(v)
	return err
}

type satsOf struct{ Sat sats }

func (l lnd) view() (*api.LightningView, error) {
	var info struct {
		Alias, Version string
		Pubkey         string `json:"identity_pubkey"`
		URIs           []string
		Synced         bool `json:"synced_to_chain"`
	}
	if err := l.call("GET", "/v1/getinfo", nil, &info); err != nil {
		return nil, errNoLnd
	}
	out := &api.LightningView{Alias: info.Alias, Pubkey: info.Pubkey, URIs: info.URIs, Synced: info.Synced, Channels: []api.Channel{}, History: []api.LightningEntry{}}

	var chain struct {
		Confirmed   sats `json:"confirmed_balance"`
		Unconfirmed sats `json:"unconfirmed_balance"`
		Reserved    sats `json:"reserved_balance_anchor_chan"`
		Locked      sats `json:"locked_balance"`
	}
	if err := l.call("GET", "/v1/balance/blockchain", nil, &chain); err != nil {
		return nil, err
	}
	out.Chain, out.Unconfirmed, out.Reserved = int64(chain.Confirmed), int64(chain.Unconfirmed), int64(chain.Reserved+chain.Locked)

	var open struct {
		Channels []struct {
			Active, Private, Initiator bool
			Remote                     string `json:"remote_pubkey"`
			Alias                      string `json:"peer_alias"`
			Point                      string `json:"channel_point"`
			Capacity                   sats
			Local                      sats   `json:"local_balance"`
			RemoteBalance              sats   `json:"remote_balance"`
			Unsettled                  sats   `json:"unsettled_balance"`
			Sent                       sats   `json:"total_satoshis_sent"`
			Received                   sats   `json:"total_satoshis_received"`
			PayTo                      string `json:"close_address"`
		}
	}
	if err := l.call("GET", "/v1/channels?peer_alias_lookup=true", nil, &open); err != nil {
		return nil, err
	}
	for _, c := range open.Channels {
		if c.Active { // what can move right now
			out.Local += int64(c.Local)
			out.Remote += int64(c.RemoteBalance)
		} else {
			out.Idle += int64(c.Local)
		}
		out.Channels = append(out.Channels, api.Channel{State: "open", Point: c.Point, Peer: c.Remote, Alias: aliasOf(c.Alias, c.Remote), Capacity: int64(c.Capacity), Local: int64(c.Local),
			Remote: int64(c.RemoteBalance), Unsettled: int64(c.Unsettled), Sent: int64(c.Sent), Received: int64(c.Received), Active: c.Active, Private: c.Private, Mine: c.Initiator, PayTo: c.PayTo})
	}
	slices.SortStableFunc(out.Channels, func(a, b api.Channel) int { return cmp.Compare(b.Capacity, a.Capacity) })

	type half struct {
		Channel struct {
			Remote        string `json:"remote_node_pub"`
			Point         string `json:"channel_point"`
			Capacity      sats
			Local         sats `json:"local_balance"`
			RemoteBalance sats `json:"remote_balance"`
		}
		Closing  string `json:"closing_txid"`
		Maturity int64  `json:"blocks_til_maturity"`
		Limbo    sats   `json:"limbo_balance"`
	}
	var pending struct {
		Opening []half `json:"pending_open_channels"`
		Forced  []half `json:"pending_force_closing_channels"`
		Waiting []half `json:"waiting_close_channels"`
	}
	if err := l.call("GET", "/v1/channels/pending", nil, &pending); err != nil {
		return nil, err
	}
	var first []api.Channel
	for _, x := range []struct {
		state string
		list  []half
	}{{"opening", pending.Opening}, {"closing", pending.Waiting}, {"forced", pending.Forced}} {
		for _, p := range x.list {
			c := p.Channel
			first = append(first, api.Channel{State: x.state, Point: c.Point, Peer: c.Remote, Alias: aliasOf(l.alias(c.Remote), c.Remote), Capacity: int64(c.Capacity), Local: int64(c.Local),
				Remote: int64(c.RemoteBalance), Closing: p.Closing, Blocks: max(p.Maturity, 0)})
			if x.state == "opening" {
				out.Pending += int64(c.Local)
			} else {
				out.Pending += int64(max(p.Limbo, 0))
			}
		}
	}
	out.Channels = append(append([]api.Channel{}, first...), out.Channels...)
	out.History = l.history()
	var pool struct {
		MinFee float64 `json:"mempoolminfee"`
	}
	bitcoinRPC(l.ctx, "getmempoolinfo", &pool)
	out.Fees = feeRates(l.ctx, pool.MinFee*1e5)
	return out, nil
}

func aliasOf(alias, pubkey string) string {
	if alias = strings.TrimSpace(alias); alias != "" && !strings.HasPrefix(alias, "unable to lookup") {
		return alias
	}
	return pubkey[:min(len(pubkey), 12)]
}

func (l lnd) alias(pubkey string) string {
	var x struct{ Node struct{ Alias string } }
	if !pubkeyForm.MatchString(pubkey) || l.call("GET", "/v1/graph/node/"+pubkey, nil, &x) != nil {
		return ""
	}
	return x.Node.Alias
}

// history: the newest of what came and went, on both ways.
func (l lnd) history() []api.LightningEntry {
	const each = 25
	out := []api.LightningEntry{}
	var paid struct {
		Payments []struct {
			Hash    string `json:"payment_hash"`
			Value   sats   `json:"value_sat"`
			Fee     sats   `json:"fee_sat"`
			Created sats   `json:"creation_time_ns"`
			Status  string
		}
	}
	l.call("GET", fmt.Sprintf("/v1/payments?reversed=true&include_incomplete=true&omit_hops=true&max_payments=%d", each), nil, &paid)
	slices.Reverse(paid.Payments) // lnd counts upwards; within one second the order stays
	for _, p := range paid.Payments {
		if p.Status == "FAILED" {
			continue
		}
		out = append(out, api.LightningEntry{Kind: "pay", ID: p.Hash, At: int64(p.Created) / 1e9, Amount: -int64(p.Value), Fee: int64(p.Fee), Waiting: p.Status != "SUCCEEDED"})
	}
	var got struct {
		Invoices []struct {
			Memo, State string
			Hash        []byte `json:"r_hash"`
			Paid        sats   `json:"amt_paid_sat"`
			Settled     sats   `json:"settle_date"`
		}
	}
	l.call("GET", fmt.Sprintf("/v1/invoices?reversed=true&num_max_invoices=%d", 4*each), nil, &got)
	slices.Reverse(got.Invoices)
	for _, i := range got.Invoices {
		if i.State == "SETTLED" {
			out = append(out, api.LightningEntry{Kind: "invoice", ID: hex.EncodeToString(i.Hash), At: int64(i.Settled), Amount: int64(i.Paid), Text: i.Memo})
		}
	}
	var txs struct {
		Transactions []struct {
			Hash          string `json:"tx_hash"`
			Amount        sats
			Fee           sats  `json:"total_fees"`
			At            sats  `json:"time_stamp"`
			Confirmations int64 `json:"num_confirmations"`
			Label         string
		}
	}
	l.call("GET", fmt.Sprintf("/v1/transactions?max_transactions=%d", each), nil, &txs)
	for _, t := range txs.Transactions {
		text := ""
		switch {
		case strings.Contains(t.Label, "openchannel"):
			text = "open"
		case strings.Contains(t.Label, "closechannel"), strings.Contains(t.Label, "sweep"):
			text = "close"
		}
		out = append(out, api.LightningEntry{Kind: "chain", ID: t.Hash, At: int64(t.At), Amount: int64(t.Amount), Fee: int64(t.Fee), Text: text, Waiting: t.Confirmations <= 0})
	}
	slices.SortStableFunc(out, func(a, b api.LightningEntry) int { return cmp.Compare(b.At, a.At) })
	return out[:min(len(out), each)]
}

func (l lnd) invoice(in api.LightningRequest) (any, error) {
	if in.Amount < 0 || len(in.Text) > 600 {
		return nil, errors.New("the amount is not right")
	}
	var open struct{ Channels []struct{ Private bool } }
	if err := l.call("GET", "/v1/channels", nil, &open); err != nil {
		return nil, err
	}
	// Nobody finds a node that has only private channels, unless the invoice says how.
	hints := len(open.Channels) > 0
	for _, c := range open.Channels {
		hints = hints && c.Private
	}
	var out struct {
		Request string `json:"payment_request"`
		Hash    []byte `json:"r_hash"`
	}
	err := l.call("POST", "/v1/invoices", map[string]any{"value": strconv.FormatInt(in.Amount, 10), "memo": in.Text, "expiry": "86400", "private": hints}, &out)
	return map[string]string{"request": out.Request, "hash": hex.EncodeToString(out.Hash)}, err
}

func plainInvoice(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	return strings.TrimPrefix(strings.TrimPrefix(s, "lightning:"), "//")
}

func (l lnd) decode(text string) (*api.Invoice, error) {
	text = plainInvoice(text)
	if len(text) > 4000 || !invoiceForm.MatchString(text) {
		return nil, errors.New("that is not an invoice")
	}
	var x struct {
		Destination, Description string
		Hash                     string `json:"payment_hash"`
		Amount                   sats   `json:"num_satoshis"`
		Msat                     sats   `json:"num_msat"`
		At                       sats   `json:"timestamp"`
		Expiry                   sats
	}
	if err := l.call("GET", "/v1/payreq/"+text, nil, &x); err != nil {
		return nil, errors.New("that is not an invoice of this network")
	}
	amount := (int64(x.Msat) + 999) / 1000
	return &api.Invoice{Request: text, Hash: x.Hash, To: aliasOf(l.alias(x.Destination), x.Destination), Text: x.Description, Amount: amount, MaxFee: maxFee(amount), Expired: int64(x.At)+int64(x.Expiry) < time.Now().Unix()}, nil
}

// maxFee: what the way through the network may cost at most.
func maxFee(amount int64) int64 { return max(amount/100, 10) }

func (l lnd) pay(in api.LightningRequest) (any, error) {
	inv, err := l.decode(in.Text)
	if err != nil {
		return nil, err
	}
	if inv.Expired {
		return nil, errors.New("this invoice has expired")
	}
	req := map[string]any{"payment_request": inv.Request, "timeout_seconds": 60, "no_inflight_updates": true}
	amount := inv.Amount
	if amount == 0 {
		if amount = in.Amount; amount <= 0 {
			return nil, errors.New("the amount is not right")
		}
		req["amt"] = strconv.FormatInt(amount, 10)
	} else if in.Amount != amount { // what was shown is what is paid
		return nil, errors.New("the amount is not right")
	}
	req["fee_limit_sat"] = strconv.FormatInt(maxFee(amount), 10)
	var x struct {
		Status string
		Reason string `json:"failure_reason"`
		Fee    sats   `json:"fee_sat"`
	}
	if err := l.first("POST", "/v2/router/send", req, &x); err != nil {
		if strings.HasPrefix(err.Error(), "lnd: ") {
			return nil, lndPayError(err) // it did not begin
		}
		return nil, errUnsure
	}
	switch {
	case x.Status == "SUCCEEDED":
		return map[string]int64{"fee": int64(x.Fee)}, nil
	case x.Status != "FAILED":
		return nil, errUnsure
	case strings.Contains(x.Reason, "NO_ROUTE"):
		return nil, errors.New("no way to the receiver was found")
	case strings.Contains(x.Reason, "INSUFFICIENT_BALANCE"):
		return nil, errors.New("there is not enough in the channels")
	case strings.Contains(x.Reason, "INCORRECT_PAYMENT_DETAILS"):
		return nil, errors.New("the receiver does not take this payment")
	case strings.Contains(x.Reason, "TIMEOUT"):
		return nil, errors.New("the payment took too long and was given up")
	}
	return nil, errors.New("the payment failed")
}

var errOnItsWay = errors.New("this payment is still on its way")

// lndPayError: why lnd does not begin with a payment it knows already.
func lndPayError(err error) error {
	switch {
	case strings.Contains(err.Error(), "payment is in transition"):
		return errOnItsWay
	case strings.Contains(err.Error(), "invoice is already paid"):
		return errors.New("this invoice is already paid")
	}
	return err
}

// first calls something that answers bit by bit, and takes the first bit.
func (l lnd) first(method, path string, in, out any) error {
	res, err := lndDo(l.ctx, method, path, l.macaroon, in, 100*time.Second)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	line, err := bufio.NewReaderSize(res.Body, 1<<16).ReadBytes('\n')
	if len(bytes.TrimSpace(line)) == 0 {
		return cmp.Or(err, errUnsure)
	}
	return streamed(line, res.Status, out)
}

func feeRate(in api.LightningRequest) (string, error) {
	if !(in.Rate >= 1 && in.Rate <= 2000) {
		return "", errors.New("the fee is not right")
	}
	return strconv.FormatInt(int64(math.Ceil(in.Rate)), 10), nil
}

func (l lnd) send(in api.LightningRequest) (any, error) {
	fee, err := feeRate(in)
	if err != nil {
		return nil, err
	}
	if !addressForm.MatchString(in.Address) {
		return nil, errors.New("that is not an address")
	}
	req := map[string]any{"addr": in.Address, "sat_per_vbyte": fee}
	if in.All {
		req["send_all"] = true
	} else if in.Amount <= 0 {
		return nil, errors.New("the amount is not right")
	} else {
		req["amount"] = strconv.FormatInt(in.Amount, 10)
	}
	var out struct{ TxID string }
	return &out, unsure(l.call("POST", "/v1/transactions", req, &out))
}

// unsure: lnd itself says no, or there was no answer at all.
func unsure(err error) error {
	if err == nil || strings.HasPrefix(err.Error(), "lnd: ") {
		return err
	}
	return errUnsure
}

func (l lnd) open(in api.LightningRequest) (any, error) {
	fee, err := feeRate(in)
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
	if err := l.connect(pubkey, host); err != nil {
		return nil, err
	}
	key, _ := hex.DecodeString(pubkey)
	req := map[string]any{"node_pubkey": base64.StdEncoding.EncodeToString(key), "sat_per_vbyte": fee, "private": in.Private}
	if in.All {
		req["fund_max"] = true
	} else {
		req["local_funding_amount"] = strconv.FormatInt(in.Amount, 10)
	}
	if in.Address != "" { // where the money goes when it is closed
		req["close_address"] = in.Address
	}
	return struct{}{}, noPayout(unsure(l.call("POST", "/v1/channels", req, nil)))
}

func peerOf(text string) (pubkey, host string, err error) {
	pubkey, host, _ = strings.Cut(strings.TrimSpace(text), "@")
	pubkey = strings.ToLower(pubkey)
	if !pubkeyForm.MatchString(pubkey) || host != "" && !peerHostForm.MatchString(host) {
		return "", "", errors.New("the peer must look like key@address:port")
	}
	return pubkey, host, nil
}

func (l lnd) connect(pubkey, host string) error {
	var peers struct {
		Peers []struct {
			Pubkey string `json:"pub_key"`
		}
	}
	if err := l.call("GET", "/v1/peers", nil, &peers); err != nil {
		return err
	}
	for _, p := range peers.Peers {
		if p.Pubkey == pubkey {
			return nil
		}
	}
	hosts := []string{host}
	if host == "" { // the network may know where it is
		var x struct {
			Node struct{ Addresses []struct{ Addr string } }
		}
		l.call("GET", "/v1/graph/node/"+pubkey, nil, &x)
		hosts = nil
		for _, a := range x.Node.Addresses {
			hosts = append(hosts, a.Addr)
		}
	}
	for _, h := range hosts[:min(len(hosts), 3)] {
		err := l.call("POST", "/v1/peers", map[string]any{"addr": map[string]string{"pubkey": pubkey, "host": h}, "timeout": "20"}, nil)
		if err == nil || strings.Contains(err.Error(), "already connected") {
			return nil
		}
	}
	return errors.New("the peer cannot be reached")
}

func (l lnd) close(in api.LightningRequest) error {
	m := pointForm.FindStringSubmatch(in.Point)
	if m == nil {
		return errors.New("there is no such channel")
	}
	q := url.Values{"no_wait": {"true"}}
	if in.Force {
		q.Set("force", "true")
	} else {
		fee, err := feeRate(in)
		if err != nil {
			return err
		}
		q.Set("sat_per_vbyte", fee)
		if in.Address != "" {
			if !addressForm.MatchString(in.Address) {
				return errors.New("that is not an address")
			}
			q.Set("delivery_address", in.Address)
		}
	}
	var x json.RawMessage
	return unsure(l.first("DELETE", "/v1/channels/"+m[1]+"/"+m[2]+"?"+q.Encode(), nil, &x))
}
