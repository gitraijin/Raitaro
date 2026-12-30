package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"
)

// LND talks to lnd's REST API with a macaroon baked for this service only:
// offchain:read offchain:write invoices:read invoices:write info:read.
type LND struct {
	base     string
	macaroon string
	http     *http.Client
}

func newLND(c *Config) (*LND, error) {
	mac, err := os.ReadFile(c.LNDMacaroon)
	if err != nil {
		return nil, fmt.Errorf("lnd macaroon: %w", err)
	}
	pool := x509.NewCertPool()
	if c.LNDCert != "" {
		pem, err := os.ReadFile(c.LNDCert)
		if err != nil {
			return nil, fmt.Errorf("lnd tls.cert: %w", err)
		}
		if !pool.AppendCertsFromPEM(pem) {
			return nil, errors.New("lnd tls.cert: no certificate in file")
		}
	}
	tr := &http.Transport{
		TLSClientConfig: &tls.Config{
			RootCAs: pool,
			// lnd's self-signed certificate names "localhost" and the host name, not
			// 127.0.0.1: check the chain against this one certificate, not the name.
			InsecureSkipVerify: true,
			VerifyConnection: func(cs tls.ConnectionState) error {
				if len(cs.PeerCertificates) == 0 {
					return errors.New("lnd sent no certificate")
				}
				_, err := cs.PeerCertificates[0].Verify(x509.VerifyOptions{Roots: pool})
				return err
			},
		},
	}
	return &LND{base: strings.TrimRight(c.LNDREST, "/"), macaroon: hex.EncodeToString(mac), http: &http.Client{Transport: tr}}, nil
}

// nodeError is a no from the node with its message ("invoice expired", "insufficient balance", ...).
type nodeError struct {
	Status  int
	Message string
}

func (e *nodeError) Error() string {
	return fmt.Sprintf("the node says: %s (http %d)", e.Message, e.Status)
}

func (l *LND) do(ctx context.Context, method, path string, body any, out any) error {
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, l.base+path, rd)
	if err != nil {
		return err
	}
	req.Header.Set("Grpc-Metadata-macaroon", l.macaroon)
	res, err := l.http.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(res.Body, 8<<20))
	if res.StatusCode != 200 {
		var e struct {
			Message string `json:"message"`
		}
		json.Unmarshal(b, &e)
		if e.Message == "" {
			e.Message = strings.TrimSpace(string(b))
		}
		return &nodeError{res.StatusCode, e.Message}
	}
	if out != nil {
		return json.Unmarshal(b, out)
	}
	return nil
}

// int64s in lnd's JSON are strings.
type i64 int64

func (n *i64) UnmarshalJSON(b []byte) error {
	s := strings.Trim(string(b), `"`)
	if s == "" || s == "null" {
		*n = 0
		return nil
	}
	v, err := strconv.ParseInt(s, 10, 64)
	*n = i64(v)
	return err
}

type PayReq struct {
	Destination string `json:"destination"`
	PaymentHash string `json:"payment_hash"`
	NumMsat     i64    `json:"num_msat"`
	Timestamp   i64    `json:"timestamp"`
	Expiry      i64    `json:"expiry"`
	Description string `json:"description"`
	DescHash    string `json:"description_hash"`
}

func (l *LND) decode(ctx context.Context, invoice string) (PayReq, error) {
	var p PayReq
	err := l.do(ctx, "GET", "/v1/payreq/"+url.PathEscape(invoice), nil, &p)
	return p, err
}

type Info struct {
	Alias       string `json:"alias"`
	Color       string `json:"color"`
	Pubkey      string `json:"identity_pubkey"`
	BlockHeight i64    `json:"block_height"`
	BlockHash   string `json:"block_hash"`
	Chains      []struct {
		Network string `json:"network"`
	} `json:"chains"`
}

func (l *LND) info(ctx context.Context) (Info, error) {
	var i Info
	err := l.do(ctx, "GET", "/v1/getinfo", nil, &i)
	return i, err
}

// balanceMsat: what the node's channels could send right now.
func (l *LND) balanceMsat(ctx context.Context) (int64, error) {
	var b struct {
		Local struct {
			Msat i64 `json:"msat"`
		} `json:"local_balance"`
	}
	err := l.do(ctx, "GET", "/v1/balance/channels", nil, &b)
	return int64(b.Local.Msat), err
}

type Payment struct {
	Hash      string `json:"payment_hash"`
	Preimage  string `json:"payment_preimage"`
	Status    string `json:"status"` // IN_FLIGHT | SUCCEEDED | FAILED | INITIATED
	ValueMsat i64    `json:"value_msat"`
	FeeMsat   i64    `json:"fee_msat"`
	Failure   string `json:"failure_reason"`
}

// readFinal reads lnd's stream of payment updates until a final one.
func readFinal(r io.Reader) (Payment, error) {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64<<10), 4<<20)
	var last Payment
	for sc.Scan() {
		var msg struct {
			Result *Payment `json:"result"`
			Error  *struct {
				Message string `json:"message"`
			} `json:"error"`
		}
		if json.Unmarshal(sc.Bytes(), &msg) != nil {
			continue
		}
		if msg.Error != nil {
			return last, &nodeError{200, msg.Error.Message}
		}
		if msg.Result == nil {
			continue
		}
		last = *msg.Result
		if last.Status == "SUCCEEDED" || last.Status == "FAILED" {
			return last, nil
		}
	}
	if err := sc.Err(); err != nil {
		return last, err
	}
	return last, errInFlight
}

// errInFlight: the stream ended before the payment was final.
var errInFlight = errors.New("payment still in flight")

// pay sends a payment and waits for the result (SendPaymentV2).
func (l *LND) pay(ctx context.Context, invoice string, amountMsat, feeLimitMsat int64, timeout int) (Payment, error) {
	body := map[string]any{
		"payment_request":     invoice,
		"timeout_seconds":     timeout,
		"fee_limit_msat":      strconv.FormatInt(feeLimitMsat, 10),
		"no_inflight_updates": true,
		// Paying an invoice this node made itself (the hub's own Lightning
		// address, zapped by the hub's own wallets) would otherwise be
		// refused ("self-payments not allowed"): LND routes the payment
		// out over a channel and back in.
		"allow_self_payment": true,
	}
	if amountMsat > 0 {
		body["amt_msat"] = strconv.FormatInt(amountMsat, 10)
	}
	return l.stream(ctx, "POST", "/v2/router/send", body)
}

// track waits for the final state of a payment that was already sent.
func (l *LND) track(ctx context.Context, hash string) (Payment, error) {
	raw, err := hex.DecodeString(hash)
	if err != nil {
		return Payment{}, err
	}
	return l.stream(ctx, "GET", "/v2/router/track/"+base64.URLEncoding.EncodeToString(raw)+"?no_inflight_updates=true", nil)
}

func (l *LND) stream(ctx context.Context, method, path string, body any) (Payment, error) {
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, l.base+path, rd)
	if err != nil {
		return Payment{}, err
	}
	req.Header.Set("Grpc-Metadata-macaroon", l.macaroon)
	res, err := l.http.Do(req)
	if err != nil {
		return Payment{}, err
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		b, _ := io.ReadAll(io.LimitReader(res.Body, 1<<20))
		var e struct {
			Message string `json:"message"`
		}
		json.Unmarshal(b, &e)
		return Payment{}, &nodeError{res.StatusCode, e.Message}
	}
	return readFinal(res.Body)
}

type Invoice struct {
	Memo           string `json:"memo"`
	RHash          string `json:"r_hash"` // base64
	RPreimage      string `json:"r_preimage"`
	PaymentRequest string `json:"payment_request"`
	ValueMsat      i64    `json:"value_msat"`
	AmtPaidMsat    i64    `json:"amt_paid_msat"`
	State          string `json:"state"` // OPEN | SETTLED | CANCELED | ACCEPTED
	CreationDate   i64    `json:"creation_date"`
	SettleDate     i64    `json:"settle_date"`
	Expiry         i64    `json:"expiry"`
	DescHash       string `json:"description_hash"`
}

func b64hex(s string) string {
	b, err := base64.StdEncoding.DecodeString(s)
	if err != nil {
		return ""
	}
	return hex.EncodeToString(b)
}

func (l *LND) addInvoice(ctx context.Context, amountMsat int64, memo, descHashHex string, expiry int64) (Invoice, string, error) {
	body := map[string]any{"value_msat": strconv.FormatInt(amountMsat, 10), "memo": memo, "private": true}
	if expiry > 0 {
		body["expiry"] = strconv.FormatInt(expiry, 10)
	}
	if descHashHex != "" {
		h, err := hex.DecodeString(descHashHex)
		if err != nil || len(h) != 32 {
			return Invoice{}, "", errors.New("description_hash must be 32 bytes hex")
		}
		body["description_hash"] = base64.StdEncoding.EncodeToString(h)
	}
	var res struct {
		RHash          string `json:"r_hash"`
		PaymentRequest string `json:"payment_request"`
	}
	if err := l.do(ctx, "POST", "/v1/invoices", body, &res); err != nil {
		return Invoice{}, "", err
	}
	hash := b64hex(res.RHash)
	inv, err := l.lookupInvoice(ctx, hash)
	return inv, hash, err
}

func (l *LND) lookupInvoice(ctx context.Context, hashHex string) (Invoice, error) {
	var inv Invoice
	err := l.do(ctx, "GET", "/v1/invoice/"+hashHex, nil, &inv)
	return inv, err
}

// wait is a small helper for retries.
func wait(ctx context.Context, d time.Duration) bool {
	select {
	case <-ctx.Done():
		return false
	case <-time.After(d):
		return true
	}
}
