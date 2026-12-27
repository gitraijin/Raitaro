package node

import (
	"encoding/hex"
	"math"
	"net/netip"
	"strings"
	"testing"

	"raitaro/internal/api"
)

func TestCountry(t *testing.T) {
	for a, want := range map[string]string{"8.8.8.8": "US", "1.0.4.1": "AU", "193.99.144.80": "DE", "2001:4860:4860::8888": "US", "::ffff:8.8.8.8": "US", "10.0.0.1": "", "127.0.0.1": "", "fe80::1": "", "fd00::1": ""} {
		if got := country(netip.MustParseAddr(a)); got != want {
			t.Errorf("%s: %q, want %q", a, got, want)
		}
	}
}

func TestRetarget(t *testing.T) {
	if r := retarget(2016*5+10, 2016, 0, 6000); r.Left != 2006 || r.Change != nil {
		t.Error(r)
	}
	r := retarget(2016*5+1000, 2016, 1000, 1000+1000*500) // blocks came every 500 s
	if r.Left != 1016 || r.Change == nil || math.Abs(*r.Change-.2) > 1e-9 || r.At != 1000+1000*500+1016*500 {
		t.Error(r, r.Change)
	}
	if r := retarget(2016+1000, 2016, 0, 1000); *r.Change != 3 {
		t.Error("more than four times is not possible", *r.Change)
	}
}

func TestMiner(t *testing.T) {
	for text, want := range map[string]string{"/Foundry USA Pool #dropgold/": "Foundry USA", "Mined by AntPool": "AntPool", "buy my coin": "", "\xff\x00/ViaBTC/": "ViaBTC"} {
		if got := miner(hex.EncodeToString([]byte(text))); got != want {
			t.Errorf("%q: %q", text, got)
		}
	}
}

// Nothing that is not what it should be may reach lnd; the answers come before a call.
func TestLightningInput(t *testing.T) {
	l, key := lnd{ctx: t.Context()}, "02"+strings.Repeat("a", 64)
	for name, f := range map[string]func() error{
		"address": func() error {
			_, err := l.send(api.LightningRequest{Address: "bc1q/../x", Amount: 5000, Rate: 2})
			return err
		},
		"amount": func() error {
			_, err := l.send(api.LightningRequest{Address: "tb1qexampleexampleexample", Rate: 2})
			return err
		},
		"no fee": func() error {
			_, err := l.send(api.LightningRequest{Address: "tb1qexampleexampleexample", Amount: 5})
			return err
		},
		"mad fee": func() error {
			_, err := l.send(api.LightningRequest{Address: "tb1qexampleexampleexample", Amount: 5, Rate: 1e6})
			return err
		},
		"peer": func() error {
			_, err := l.open(api.LightningRequest{Peer: "someone", Amount: 1e6, Rate: 2})
			return err
		},
		"host": func() error {
			_, err := l.open(api.LightningRequest{Peer: key + "@a b", Amount: 1e6, Rate: 2})
			return err
		},
		"small": func() error {
			_, err := l.open(api.LightningRequest{Peer: key + "@a.b:9735", Amount: 100, Rate: 2})
			return err
		},
		"point":    func() error { return l.close(api.LightningRequest{Point: "../x:1", Rate: 2}) },
		"invoice":  func() error { _, err := l.pay(api.LightningRequest{Text: "lntbs1/../../x"}); return err },
		"negative": func() error { _, err := l.invoice(api.LightningRequest{Amount: -1}); return err },
	} {
		if err := f(); err == nil || err == errUnsure || strings.HasPrefix(err.Error(), "lnd") {
			t.Errorf("%s: %v", name, err)
		}
	}
	if maxFee(100) != 10 || maxFee(1e6) != 1e4 {
		t.Error("the most a way may cost")
	}
	for _, a := range []string{"pay", "send", "open", "close", "fund", "funded"} {
		if !LightningMoves(a) {
			t.Error(a, "needs a confirmation")
		}
	}
}
