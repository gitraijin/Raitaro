package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"
)

// CLN talks to Core Lightning's REST (clnrest) with a rune made for this service
// only: getinfo, decode, listpeerchannels, xpay, listpays, invoice, listinvoices.
type CLN struct {
	base, rune string
	http       *http.Client
	settle     time.Duration // how long a payment that is not on its way must stay so, see track
	poll       time.Duration
}

func newCLN(c *Config) (*CLN, error) {
	key, err := os.ReadFile(c.CLNRune)
	if err != nil {
		return nil, fmt.Errorf("Core Lightning's rune: %w", err)
	}
	pem, err := os.ReadFile(c.CLNCert)
	if err != nil {
		return nil, fmt.Errorf("Core Lightning's ca.pem: %w", err)
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(pem) {
		return nil, errors.New("Core Lightning's ca.pem: no certificate in file")
	}
	tr := &http.Transport{TLSClientConfig: &tls.Config{
		// Its certificate names "cln" and localhost, not 127.0.0.1: what counts is
		// that this node's own authority has signed it.
		InsecureSkipVerify: true,
		VerifyConnection: func(cs tls.ConnectionState) error {
			_, err := cs.PeerCertificates[0].Verify(x509.VerifyOptions{Roots: pool})
			return err
		},
	}}
	return &CLN{base: strings.TrimRight(c.CLNREST, "/"), rune: strings.TrimSpace(string(key)), http: &http.Client{Transport: tr},
		settle: time.Duration(c.PayTimeout+60) * time.Second, poll: 2 * time.Second}, nil
}

func (l *CLN) call(ctx context.Context, method string, params, out any) error {
	b, _ := json.Marshal(params)
	req, err := http.NewRequestWithContext(ctx, "POST", l.base+"/v1/"+method, bytes.NewReader(b))
	if err != nil {
		return err
	}
	req.Header.Set("Rune", l.rune)
	req.Header.Set("Content-Type", "application/json")
	res, err := l.http.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	data, err := io.ReadAll(io.LimitReader(res.Body, 32<<20))
	if err != nil {
		return err
	}
	if res.StatusCode/100 != 2 {
		// Either the error itself or wrapped in one.
		var e struct {
			Message string
			Error   json.RawMessage
		}
		json.Unmarshal(data, &e)
		if e.Message == "" && json.Unmarshal(e.Error, &e) != nil {
			json.Unmarshal(e.Error, &e.Message)
		}
		if e.Message == "" {
			e.Message = strings.TrimSpace(string(data))
		}
		return &nodeError{res.StatusCode, e.Message}
	}
	return json.Unmarshal(data, out)
}

func (l *CLN) info(ctx context.Context) (Info, error) {
	var r struct {
		ID, Alias, Color, Network string
		Blockheight               int64
	}
	err := l.call(ctx, "getinfo", map[string]any{}, &r)
	i := Info{Alias: r.Alias, Color: "#" + r.Color, Pubkey: r.ID, BlockHeight: i64(r.Blockheight)}
	if r.Network == "bitcoin" {
		r.Network = "mainnet"
	}
	i.Chains = append(i.Chains, struct {
		Network string `json:"network"`
	}{r.Network})
	return i, err
}

func (l *CLN) balanceMsat(ctx context.Context) (int64, error) {
	var r struct {
		Channels []struct {
			State         string `json:"state"`
			SpendableMsat int64  `json:"spendable_msat"`
		} `json:"channels"`
	}
	err := l.call(ctx, "listpeerchannels", map[string]any{}, &r)
	var sum int64
	for _, c := range r.Channels {
		if c.State == "CHANNELD_NORMAL" {
			sum += c.SpendableMsat
		}
	}
	return sum, err
}

func (l *CLN) decode(ctx context.Context, invoice string) (PayReq, error) {
	var r struct {
		Type, Payee, Description string
		Valid                    bool
		PaymentHash              string `json:"payment_hash"`
		DescHash                 string `json:"description_hash"`
		AmountMsat               int64  `json:"amount_msat"`
		CreatedAt                int64  `json:"created_at"`
		Expiry                   int64
	}
	if err := l.call(ctx, "decode", map[string]any{"string": invoice}, &r); err != nil {
		return PayReq{}, err
	}
	// It also decodes offers, runes and more.
	if !r.Valid || r.Type != "bolt11 invoice" || r.PaymentHash == "" {
		return PayReq{}, errors.New("not a bolt11 invoice")
	}
	return PayReq{Destination: r.Payee, PaymentHash: r.PaymentHash, NumMsat: i64(r.AmountMsat), Timestamp: i64(r.CreatedAt),
		Expiry: i64(r.Expiry), Description: r.Description, DescHash: r.DescHash}, nil
}

type clnPay struct {
	Status         string `json:"status"` // pending | complete | failed
	Preimage       string `json:"preimage"`
	AmountMsat     int64  `json:"amount_msat"`
	AmountSentMsat int64  `json:"amount_sent_msat"`
}

// look finds the payment, nil when there is none.
func (l *CLN) look(ctx context.Context, hash string) (*clnPay, error) {
	var r struct{ Pays []clnPay }
	if err := l.call(ctx, "listpays", map[string]any{"payment_hash": hash}, &r); err != nil {
		return nil, err
	}
	var last *clnPay
	for i, p := range r.Pays {
		if last == nil || last.Status == "failed" || p.Status == "complete" {
			last = &r.Pays[i]
		}
	}
	return last, nil
}

func (p clnPay) payment(hash string) Payment {
	value := p.AmountMsat
	if value == 0 { // an old one does not know what arrived
		value = p.AmountSentMsat
	}
	return Payment{Hash: hash, Preimage: p.Preimage, Status: "SUCCEEDED", ValueMsat: i64(value), FeeMsat: i64(p.AmountSentMsat - value)}
}

func (l *CLN) pay(ctx context.Context, invoice string, amountMsat, feeLimitMsat int64, timeout int) (Payment, error) {
	pr, err := l.decode(ctx, invoice)
	if err != nil {
		return Payment{}, &nodeError{400, err.Error()}
	}
	params := map[string]any{"invstring": invoice, "maxfee": feeLimitMsat, "retry_for": timeout}
	if amountMsat > 0 {
		params["amount_msat"] = amountMsat
	}
	var r struct {
		Preimage       string `json:"payment_preimage"`
		AmountMsat     int64  `json:"amount_msat"`
		AmountSentMsat int64  `json:"amount_sent_msat"`
	}
	err = l.call(ctx, "xpay", params, &r)
	if err == nil {
		return clnPay{Preimage: r.Preimage, AmountMsat: r.AmountMsat, AmountSentMsat: r.AmountSentMsat}.payment(pr.PaymentHash), nil
	}
	var no *nodeError
	if !errors.As(err, &no) {
		return Payment{}, err
	}
	// A no means that nothing is on its way (raitarod sets xpay-slow-mode). A budget
	// hangs on it, so look: what is not over stays open, and track follows it.
	p, lookErr := l.look(ctx, pr.PaymentHash)
	switch {
	case lookErr != nil:
		return Payment{}, errInFlight
	case p == nil, p.Status == "failed":
		return Payment{}, no
	case p.Status == "complete":
		return p.payment(pr.PaymentHash), nil
	}
	return Payment{}, errInFlight
}

// track looks until the payment is final. "failed" is so only for one attempt, and
// before the first there is nothing to see: xpay may still be at work although
// nobody listens to it any more. It counts once it has stayed like that for longer
// than xpay goes on trying.
func (l *CLN) track(ctx context.Context, hash string) (Payment, error) {
	var since time.Time
	for {
		p, err := l.look(ctx, hash)
		switch {
		case err != nil:
			return Payment{}, fmt.Errorf("%w: %v", errInFlight, err) // no answer says nothing
		case p != nil && p.Status == "complete":
			return p.payment(hash), nil
		case p != nil && p.Status == "pending":
			since = time.Time{}
		case since.IsZero():
			since = time.Now()
		case time.Since(since) > l.settle && p == nil:
			return Payment{}, &nodeError{404, "not sent"}
		case time.Since(since) > l.settle:
			return Payment{Hash: hash, Status: "FAILED", Failure: "the payment failed"}, nil
		}
		if !wait(ctx, l.poll) {
			return Payment{}, errInFlight
		}
	}
}

func (l *CLN) addInvoice(ctx context.Context, amountMsat int64, memo, descHashHex string, expiry int64) (Invoice, string, error) {
	params := map[string]any{"amount_msat": amountMsat, "label": "nwc-" + randomHex(16), "description": memo}
	if expiry > 0 {
		params["expiry"] = expiry
	}
	if descHashHex != "" {
		// Core Lightning hashes the text itself and wants to know it.
		if sum := sha256.Sum256([]byte(memo)); hex.EncodeToString(sum[:]) != strings.ToLower(descHashHex) {
			return Invoice{}, "", errors.New("Core Lightning makes an invoice with a description_hash only together with the description it belongs to")
		}
		params["deschashonly"] = true
	}
	var r struct {
		Hash string `json:"payment_hash"`
	}
	if err := l.call(ctx, "invoice", params, &r); err != nil {
		return Invoice{}, "", err
	}
	inv, err := l.lookupInvoice(ctx, r.Hash)
	return inv, r.Hash, err
}

func (l *CLN) lookupInvoice(ctx context.Context, hashHex string) (Invoice, error) {
	var r struct {
		Invoices []struct {
			Bolt11, Status, Description string
			AmountMsat                  int64  `json:"amount_msat"`
			ReceivedMsat                int64  `json:"amount_received_msat"`
			PaidAt                      int64  `json:"paid_at"`
			ExpiresAt                   int64  `json:"expires_at"`
			Preimage                    string `json:"payment_preimage"`
		}
	}
	if err := l.call(ctx, "listinvoices", map[string]any{"payment_hash": hashHex}, &r); err != nil {
		return Invoice{}, err
	}
	if len(r.Invoices) == 0 {
		return Invoice{}, &nodeError{404, "no such invoice"}
	}
	v := r.Invoices[0]
	inv := Invoice{Memo: v.Description, PaymentRequest: v.Bolt11, ValueMsat: i64(v.AmountMsat), AmtPaidMsat: i64(v.ReceivedMsat), SettleDate: i64(v.PaidAt), State: "OPEN"}
	switch v.Status {
	case "paid":
		inv.State = "SETTLED"
		if b, err := hex.DecodeString(v.Preimage); err == nil {
			inv.RPreimage = base64.StdEncoding.EncodeToString(b)
		}
		return inv, nil
	case "expired":
		inv.State = "CANCELED"
	}
	// When it was made is only in the invoice.
	pr, err := l.decode(ctx, v.Bolt11)
	inv.CreationDate, inv.Expiry = pr.Timestamp, pr.Expiry
	return inv, err
}
