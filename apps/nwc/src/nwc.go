package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"strings"
	"sync"
	"time"

	"fiatjaf.com/nostr"
	"fiatjaf.com/nostr/nip04"
	"fiatjaf.com/nostr/nip44"
)

// Service answers NIP-47 requests for the node.
type Service struct {
	cfg   *Config
	store *Store
	node  Node
	relay *Relay
	sk    nostr.SecretKey
	pk    nostr.PubKey

	seenMu sync.Mutex
	seen   map[nostr.ID]time.Time // request ids already handled (apps resend after AUTH)
	payMu  sync.Mutex             // one payment decision at a time
}

// nwcError is a NIP-47 error: code + message.
type nwcError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

func (e *nwcError) Error() string { return e.Code + ": " + e.Message }

func nerr(code, format string, a ...any) *nwcError {
	return &nwcError{Code: code, Message: fmt.Sprintf(format, a...)}
}

func newService(cfg *Config, store *Store, node Node) *Service {
	s := &Service{cfg: cfg, store: store, node: node, sk: store.serviceKey(), seen: map[nostr.ID]time.Time{}}
	s.pk = s.sk.Public()
	s.relay = newRelay(cfg.RelayURL, store, s.pk, s.handle)
	return s
}

// publishInfo announces methods and encryption (kind 13194).
func (s *Service) publishInfo() {
	ev := nostr.Event{
		Kind:      kindInfo,
		CreatedAt: nostr.Now(),
		Content:   strings.Join(allMethods, " "),
		Tags:      nostr.Tags{{"encryption", "nip44_v2 nip04"}},
	}
	if err := ev.Sign(s.sk); err == nil {
		s.relay.publish(ev)
	}
}

// uri is the NWC link for a connection secret.
func (s *Service) uri(secret nostr.SecretKey) string {
	return fmt.Sprintf("nostr+walletconnect://%s?relay=%s&secret=%s", s.pk.Hex(), queryEscape(s.cfg.RelayURL), secret.Hex())
}

func queryEscape(v string) string {
	r := strings.NewReplacer("%", "%25", ":", "%3A", "/", "%2F", "?", "%3F", "&", "%26", "=", "%3D", "+", "%2B", " ", "%20")
	return r.Replace(v)
}

// firstTime: true once per request id (an app may send the same event twice).
func (s *Service) firstTime(id nostr.ID) bool {
	s.seenMu.Lock()
	defer s.seenMu.Unlock()
	now := time.Now()
	for k, t := range s.seen {
		if now.Sub(t) > 10*time.Minute {
			delete(s.seen, k)
		}
	}
	if _, ok := s.seen[id]; ok {
		return false
	}
	s.seen[id] = now
	return true
}

type request struct {
	Method string          `json:"method"`
	Params json.RawMessage `json:"params"`
}

func (s *Service) handle(ev nostr.Event) {
	if !s.firstTime(ev.ID) {
		return
	}
	if exp := ev.Tags.Find("expiration"); exp != nil {
		var t int64
		fmt.Sscan(exp[1], &t)
		if t > 0 && t < time.Now().Unix() {
			return
		}
	}
	legacy := strings.Contains(ev.Content, "?iv=")
	plain, err := s.decrypt(ev, legacy)
	if err != nil {
		log.Printf("nwc: request %s from %s: cannot decrypt: %v", ev.ID.Hex()[:8], ev.PubKey.Hex()[:12], err)
		return
	}
	var req request
	if json.Unmarshal([]byte(plain), &req) != nil || req.Method == "" {
		s.reply(ev, legacy, "", nil, nerr("OTHER", "invalid request"))
		return
	}
	conn, ok := s.store.connection(ev.PubKey)
	if !ok || !conn.active(time.Now()) {
		s.reply(ev, legacy, req.Method, nil, nerr("UNAUTHORIZED", "this connection does not exist or was revoked"))
		return
	}
	if !conn.allows(req.Method) {
		code := "RESTRICTED"
		if !contains(allMethods, req.Method) {
			code = "NOT_IMPLEMENTED"
		}
		s.reply(ev, legacy, req.Method, nil, nerr(code, "%s is not allowed for this connection", req.Method))
		return
	}
	s.store.update(conn.Pubkey, func(c *Connection) error { c.LastUsed = time.Now().Unix(); return nil })
	result, nerror := s.dispatch(conn, req)
	if nerror != nil {
		log.Printf("nwc: %s %s: %s", conn.Name, req.Method, nerror)
	} else if req.Method == "pay_invoice" {
		log.Printf("nwc: %s paid", conn.Name)
	}
	s.reply(ev, legacy, req.Method, result, nerror)
}

func contains(list []string, v string) bool {
	for _, x := range list {
		if x == v {
			return true
		}
	}
	return false
}

func (s *Service) decrypt(ev nostr.Event, legacy bool) (string, error) {
	if legacy {
		key, err := nip04.ComputeSharedSecret(ev.PubKey, s.sk)
		if err != nil {
			return "", err
		}
		return nip04.Decrypt(ev.Content, key)
	}
	key, err := nip44.GenerateConversationKey(ev.PubKey, s.sk)
	if err != nil {
		return "", err
	}
	return nip44.Decrypt(ev.Content, key)
}

func (s *Service) reply(req nostr.Event, legacy bool, method string, result any, e *nwcError) {
	body := map[string]any{"result_type": method, "result": result, "error": nil}
	if e != nil {
		body["result"] = nil
		body["error"] = e
	}
	plain, _ := json.Marshal(body)
	var content string
	var err error
	if legacy {
		var key []byte
		if key, err = nip04.ComputeSharedSecret(req.PubKey, s.sk); err == nil {
			content, err = nip04.Encrypt(string(plain), key)
		}
	} else {
		var key [32]byte
		if key, err = nip44.GenerateConversationKey(req.PubKey, s.sk); err == nil {
			content, err = nip44.Encrypt(string(plain), key)
		}
	}
	if err != nil {
		log.Printf("nwc: cannot encrypt answer: %v", err)
		return
	}
	ev := nostr.Event{
		Kind:      kindResponse,
		CreatedAt: nostr.Now(),
		Tags:      nostr.Tags{{"p", req.PubKey.Hex()}, {"e", req.ID.Hex()}},
		Content:   content,
	}
	if !legacy {
		ev.Tags = append(ev.Tags, nostr.Tag{"encryption", "nip44_v2"})
	}
	if err := ev.Sign(s.sk); err != nil {
		return
	}
	s.relay.publish(ev)
}

func (s *Service) dispatch(conn Connection, req request) (any, *nwcError) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(s.cfg.PayTimeout+30)*time.Second)
	defer cancel()
	params := map[string]json.RawMessage{}
	if len(req.Params) > 0 && string(req.Params) != "null" {
		if json.Unmarshal(req.Params, &params) != nil {
			return nil, nerr("OTHER", "params must be an object")
		}
	}
	switch req.Method {
	case "pay_invoice":
		return s.payInvoice(ctx, conn, params)
	case "get_balance":
		return s.getBalance(ctx, conn)
	case "get_budget":
		return s.getBudget(conn), nil
	case "get_info":
		return s.getInfo(ctx, conn)
	case "make_invoice":
		return s.makeInvoice(ctx, conn, params)
	case "lookup_invoice":
		return s.lookupInvoice(ctx, conn, params)
	case "list_transactions":
		return s.listTransactions(ctx, conn, params)
	}
	return nil, nerr("NOT_IMPLEMENTED", "%s is not supported", req.Method)
}

func str(p map[string]json.RawMessage, key string) string {
	var v string
	json.Unmarshal(p[key], &v)
	return v
}

func num(p map[string]json.RawMessage, key string) int64 {
	var v json.Number
	if json.Unmarshal(p[key], &v) != nil {
		return 0
	}
	n, err := v.Int64()
	if err != nil {
		f, _ := v.Float64()
		n = int64(f)
	}
	return n
}

// ---------------------------------------------------------------- payments

func (s *Service) payInvoice(ctx context.Context, conn Connection, p map[string]json.RawMessage) (any, *nwcError) {
	invoice := strings.TrimPrefix(strings.TrimSpace(str(p, "invoice")), "lightning:")
	if invoice == "" {
		return nil, nerr("OTHER", "invoice missing")
	}
	pr, err := s.node.decode(ctx, invoice)
	if err != nil {
		return nil, nerr("OTHER", "not a valid invoice: %v", err)
	}
	amount := int64(pr.NumMsat)
	if amount == 0 {
		amount = num(p, "amount")
		if amount <= 0 {
			return nil, nerr("OTHER", "the invoice has no amount: send params.amount (msat)")
		}
	}
	if int64(pr.Timestamp+pr.Expiry) < time.Now().Unix() {
		return nil, nerr("OTHER", "invoice expired")
	}
	fee := s.cfg.feeLimitMsat(amount)
	reserve := amount + fee

	// Decide and reserve atomically: two requests at once must not both fit.
	s.payMu.Lock()
	if e, ok := s.store.entry(pr.PaymentHash); ok && e.Type == "outgoing" {
		s.payMu.Unlock()
		switch e.State {
		case "settled":
			if e.Conn == conn.ID {
				return map[string]any{"preimage": e.Preimage, "fees_paid": e.FeesMsat}, nil
			}
			return nil, nerr("OTHER", "invoice already paid")
		case "pending":
			return nil, nerr("OTHER", "this invoice is being paid already")
		}
		// failed before: try again
		s.payMu.Lock()
	}
	err = s.store.update(conn.Pubkey, func(c *Connection) error {
		c.rollover(time.Now())
		if c.MaxPaymentSat > 0 && amount > c.MaxPaymentSat*1000 {
			return nerr("QUOTA_EXCEEDED", "payment of %d sats is over this connection's limit of %d sats per payment", amount/1000, c.MaxPaymentSat)
		}
		if c.leftMsat() < reserve {
			return nerr("QUOTA_EXCEEDED", "budget left %d sats, this payment needs up to %d sats with fees", c.leftMsat()/1000, (reserve+999)/1000)
		}
		c.ReservedMsat += reserve
		return nil
	})
	if err != nil {
		s.payMu.Unlock()
		var ne *nwcError
		if errors.As(err, &ne) {
			return nil, ne
		}
		return nil, nerr("INTERNAL", "%v", err)
	}
	entry := Entry{
		Conn: conn.ID, Type: "outgoing", State: "pending", Invoice: invoice, Description: pr.Description,
		DescHash: pr.DescHash, PaymentHash: pr.PaymentHash, AmountMsat: amount, ReservedMsat: reserve,
		CreatedAt: time.Now().Unix(), ExpiresAt: int64(pr.Timestamp + pr.Expiry),
	}
	s.store.record(entry)
	s.payMu.Unlock()

	payAmount := int64(0)
	if pr.NumMsat == 0 {
		payAmount = amount
	}
	pay, err := s.node.pay(ctx, invoice, payAmount, fee, s.cfg.PayTimeout)
	return s.finish(conn, entry, pay, err)
}

// finish books a payment's outcome: releases the reservation, counts what it cost.
func (s *Service) finish(conn Connection, entry Entry, pay Payment, err error) (any, *nwcError) {
	var le *nodeError
	switch {
	case err == nil && pay.Status == "SUCCEEDED":
		cost := int64(pay.ValueMsat) + int64(pay.FeeMsat)
		s.store.update(conn.Pubkey, func(c *Connection) error {
			c.ReservedMsat -= entry.ReservedMsat
			if c.ReservedMsat < 0 {
				c.ReservedMsat = 0
			}
			c.rollover(time.Now())
			c.UsedMsat += cost
			return nil
		})
		entry.State, entry.Preimage, entry.FeesMsat, entry.SettledAt, entry.ReservedMsat = "settled", pay.Preimage, int64(pay.FeeMsat), time.Now().Unix(), 0
		s.store.record(entry)
		return map[string]any{"preimage": pay.Preimage, "fees_paid": int64(pay.FeeMsat)}, nil

	case err == nil && pay.Status == "FAILED", errors.As(err, &le):
		s.release(conn, entry)
		reason := pay.Failure
		if le != nil {
			reason = le.Message
		}
		entry.State, entry.Error, entry.ReservedMsat = "failed", reason, 0
		s.store.record(entry)
		if strings.Contains(strings.ToLower(reason), "insufficient") {
			return nil, nerr("INSUFFICIENT_BALANCE", "%s", reason)
		}
		return nil, nerr("PAYMENT_FAILED", "%s", humanFailure(reason))

	default:
		// Unknown outcome (timeout, connection to the node lost): the payment may still
		// go through. Keep the reservation and follow it until it is final.
		go s.follow(conn, entry)
		return nil, nerr("OTHER", "payment still in flight; check later with lookup_invoice")
	}
}

func (s *Service) release(conn Connection, entry Entry) {
	s.store.update(conn.Pubkey, func(c *Connection) error {
		c.ReservedMsat -= entry.ReservedMsat
		if c.ReservedMsat < 0 {
			c.ReservedMsat = 0
		}
		return nil
	})
}

func humanFailure(reason string) string {
	switch reason {
	case "FAILURE_REASON_NO_ROUTE":
		return "no route to the recipient"
	case "FAILURE_REASON_TIMEOUT":
		return "timed out"
	case "FAILURE_REASON_INCORRECT_PAYMENT_DETAILS":
		return "the recipient rejected the payment (wrong amount or unknown invoice)"
	case "FAILURE_REASON_INSUFFICIENT_BALANCE":
		return "not enough outgoing liquidity"
	case "FAILURE_REASON_ERROR":
		return "payment error"
	}
	return reason
}

// follow waits for a payment in flight (also after a restart) and books it.
func (s *Service) follow(conn Connection, entry Entry) {
	for attempt := 0; ; attempt++ {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
		pay, err := s.node.track(ctx, entry.PaymentHash)
		cancel()
		if err == nil && (pay.Status == "SUCCEEDED" || pay.Status == "FAILED") {
			s.finish(conn, entry, pay, nil)
			log.Printf("nwc: payment %s of %s is final: %s", entry.PaymentHash[:12], conn.Name, pay.Status)
			return
		}
		var le *nodeError
		if errors.As(err, &le) && le.Status == 404 {
			// The node never got it: nothing was paid.
			s.finish(conn, entry, Payment{Status: "FAILED", Failure: "not sent"}, nil)
			return
		}
		if !wait(context.Background(), time.Duration(min(attempt+1, 10))*time.Minute) {
			return
		}
	}
}

// resume follows the payments that were in flight when the service stopped.
func (s *Service) resume() {
	for _, e := range s.store.entries("") {
		if e.Type != "outgoing" || e.State != "pending" {
			continue
		}
		c, ok := s.store.byID(e.Conn)
		if !ok {
			continue
		}
		go s.follow(c, e)
	}
}

// ---------------------------------------------------------------- balance, budget, info

func (s *Service) getBalance(ctx context.Context, conn Connection) (any, *nwcError) {
	bal, err := s.node.balanceMsat(ctx)
	if err != nil {
		return nil, nerr("INTERNAL", "%v", err)
	}
	// An app sees at most what it may still spend, not the whole node.
	if conn.allows("pay_invoice") {
		c, _ := s.store.connection(conn.Pubkey)
		c.rollover(time.Now())
		if left := c.leftMsat(); left < bal {
			bal = left
		}
	}
	return map[string]any{"balance": bal}, nil
}

func (s *Service) getBudget(conn Connection) any {
	c, _ := s.store.connection(conn.Pubkey)
	now := time.Now()
	c.rollover(now)
	out := map[string]any{
		"used_budget":  c.UsedMsat + c.ReservedMsat,
		"total_budget": c.BudgetSat * 1000,
	}
	if c.Period != "never" {
		out["renewal_period"] = c.Period
		out["renews_at"] = renewsAt(c.Period, periodStart(c.Period, now))
	} else {
		out["renewal_period"] = "never"
	}
	return out
}

func (s *Service) getInfo(ctx context.Context, conn Connection) (any, *nwcError) {
	info, err := s.node.info(ctx)
	if err != nil {
		return nil, nerr("INTERNAL", "%v", err)
	}
	network := "mainnet"
	if len(info.Chains) > 0 && info.Chains[0].Network != "" {
		network = info.Chains[0].Network
	}
	alias := info.Alias
	if s.cfg.Name != "" {
		alias = s.cfg.Name
	}
	return map[string]any{
		"alias": alias, "color": info.Color, "pubkey": info.Pubkey, "network": network,
		"block_height": int64(info.BlockHeight), "block_hash": info.BlockHash,
		"methods": conn.Methods, "notifications": []string{},
	}, nil
}

// ---------------------------------------------------------------- invoices

func (s *Service) makeInvoice(ctx context.Context, conn Connection, p map[string]json.RawMessage) (any, *nwcError) {
	amount := num(p, "amount")
	if amount <= 0 {
		return nil, nerr("OTHER", "amount (msat) must be more than 0")
	}
	desc := str(p, "description")
	inv, hash, err := s.node.addInvoice(ctx, amount, desc, str(p, "description_hash"), num(p, "expiry"))
	if err != nil {
		return nil, nerr("OTHER", "%v", err)
	}
	e := Entry{
		Conn: conn.ID, Type: "incoming", State: "pending", Invoice: inv.PaymentRequest, Description: desc,
		DescHash: str(p, "description_hash"), PaymentHash: hash, AmountMsat: amount,
		CreatedAt: int64(inv.CreationDate), ExpiresAt: int64(inv.CreationDate + inv.Expiry),
	}
	s.store.record(e)
	return transaction(e), nil
}

// refresh asks the node about an incoming invoice that is not settled yet.
func (s *Service) refresh(ctx context.Context, e Entry) Entry {
	if e.Type != "incoming" || e.State != "pending" {
		return e
	}
	inv, err := s.node.lookupInvoice(ctx, e.PaymentHash)
	if err != nil {
		return e
	}
	switch inv.State {
	case "SETTLED":
		e.State, e.SettledAt, e.Preimage = "settled", int64(inv.SettleDate), b64hex(inv.RPreimage)
		if inv.AmtPaidMsat > 0 {
			e.AmountMsat = int64(inv.AmtPaidMsat)
		}
		s.store.record(e)
	case "CANCELED":
		e.State = "failed"
		s.store.record(e)
	}
	return e
}

func (s *Service) lookupInvoice(ctx context.Context, conn Connection, p map[string]json.RawMessage) (any, *nwcError) {
	hash := strings.ToLower(str(p, "payment_hash"))
	if hash == "" {
		inv := str(p, "invoice")
		if inv == "" {
			return nil, nerr("OTHER", "payment_hash or invoice needed")
		}
		pr, err := s.node.decode(ctx, inv)
		if err != nil {
			return nil, nerr("OTHER", "not a valid invoice")
		}
		hash = pr.PaymentHash
	}
	e, ok := s.store.entry(hash)
	// Only what this connection made or paid: no view into the rest of the node.
	if !ok || e.Conn != conn.ID {
		return nil, nerr("NOT_FOUND", "no such invoice for this connection")
	}
	return transaction(s.refresh(ctx, e)), nil
}

func (s *Service) listTransactions(ctx context.Context, conn Connection, p map[string]json.RawMessage) (any, *nwcError) {
	from, until := num(p, "from"), num(p, "until")
	limit, offset := num(p, "limit"), num(p, "offset")
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	var unpaid bool
	json.Unmarshal(p["unpaid"], &unpaid)
	typ := str(p, "type")
	var list []map[string]any
	var total int64
	for _, e := range s.store.entries(conn.ID) {
		if from > 0 && e.CreatedAt < from || until > 0 && e.CreatedAt > until {
			continue
		}
		if typ != "" && e.Type != typ {
			continue
		}
		e = s.refresh(ctx, e)
		if !unpaid && e.State != "settled" {
			continue
		}
		total++
		if total <= offset || int64(len(list)) >= limit {
			continue
		}
		list = append(list, transaction(e))
	}
	if list == nil {
		list = []map[string]any{}
	}
	return map[string]any{"transactions": list, "total_count": total}, nil
}

// transaction is the NIP-47 view of a ledger entry.
func transaction(e Entry) map[string]any {
	state := e.State
	if state == "pending" && e.Type == "incoming" && e.ExpiresAt > 0 && e.ExpiresAt < time.Now().Unix() {
		state = "expired"
	}
	t := map[string]any{
		"type": e.Type, "state": state, "invoice": e.Invoice, "description": e.Description,
		"description_hash": e.DescHash, "preimage": e.Preimage, "payment_hash": e.PaymentHash,
		"amount": e.AmountMsat, "fees_paid": e.FeesMsat, "created_at": e.CreatedAt,
	}
	if e.ExpiresAt > 0 {
		t["expires_at"] = e.ExpiresAt
	}
	if e.SettledAt > 0 {
		t["settled_at"] = e.SettledAt
	}
	return t
}

func randomHex(n int) string {
	b := make([]byte, n)
	rand.Read(b)
	return hex.EncodeToString(b)
}
