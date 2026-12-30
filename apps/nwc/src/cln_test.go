package main

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// What a payment comes to decides over a budget: only a sure no gives it back.
func TestCLNPay(t *testing.T) {
	var xpay, pays string
	var status int
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Rune") != "r" {
			w.WriteHeader(401)
			return
		}
		switch r.URL.Path {
		case "/v1/decode":
			w.Write([]byte(`{"type":"bolt11 invoice","valid":true,"payment_hash":"aa","amount_msat":1000,"created_at":1,"expiry":2}`))
		case "/v1/xpay":
			if status == 0 { // hangs up
				panic(http.ErrAbortHandler)
			}
			w.WriteHeader(status)
			w.Write([]byte(xpay))
		case "/v1/listpays":
			w.Write([]byte(`{"pays":[` + pays + `]}`))
		}
	}))
	defer s.Close()
	l := &CLN{base: s.URL, rune: "r", http: s.Client(), settle: 50 * time.Millisecond, poll: 10 * time.Millisecond}
	ctx := context.Background()
	const no = `{"code":205,"message":"no route"}`
	for _, c := range []struct {
		name   string
		status int
		xpay   string
		pays   string
		want   string // SUCCEEDED, no, or open
	}{
		{"paid", 201, `{"payment_preimage":"bb","amount_msat":1000,"amount_sent_msat":1003}`, ``, "SUCCEEDED"},
		{"no route", 500, no, ``, "no"},
		{"wrapped error", 500, `{"error":` + no + `}`, `{"status":"failed"}`, "no"},
		{"a no, but a part is on its way", 500, no, `{"status":"failed"},{"status":"pending"}`, "open"},
		{"a no, but it was paid before", 500, no, `{"status":"complete","preimage":"bb","amount_msat":1000,"amount_sent_msat":1003}`, "SUCCEEDED"},
		{"connection lost", 0, ``, ``, "open"},
	} {
		status, xpay, pays = c.status, c.xpay, c.pays
		p, err := l.pay(ctx, "lnbc", 0, 10, 1)
		var ne *nodeError
		got := "open"
		if err == nil {
			got = p.Status
		} else if errors.As(err, &ne) {
			got = "no"
		}
		if got != c.want || got == "no" && ne.Message != "no route" || got == "SUCCEEDED" && (p.FeeMsat != 3 || p.ValueMsat != 1000) {
			t.Errorf("%s: %s %+v %v", c.name, got, p, err)
		}
	}
	// Followed later: it must stay failed, or away, for a while.
	for _, c := range []struct{ pays, want string }{{``, "404"}, {`{"status":"failed"}`, "FAILED"}, {`{"status":"complete"}`, "SUCCEEDED"}} {
		pays = c.pays
		began := time.Now()
		p, err := l.track(ctx, "aa")
		got := p.Status
		var ne *nodeError
		if errors.As(err, &ne) && ne.Status == 404 {
			got = "404"
		}
		if got != c.want || got != "SUCCEEDED" && time.Since(began) < l.settle {
			t.Errorf("track %s: %s %v after %v", c.pays, got, err, time.Since(began))
		}
	}
	short, cancel := context.WithTimeout(ctx, 200*time.Millisecond)
	defer cancel()
	pays = `{"status":"pending"}`
	if p, err := l.track(short, "aa"); !errors.Is(err, errInFlight) {
		t.Errorf("pending: %+v %v", p, err)
	}
	if _, _, err := l.addInvoice(ctx, 1, "text", "00", 0); err == nil {
		t.Error("a hash that does not belong to the text")
	}
}
