package node

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"raitaro/internal/api"
)

// The vectors of BIP 39.
func TestBip39(t *testing.T) {
	if len(bip39Words) != 2048 {
		t.Fatal(len(bip39Words))
	}
	for in, want := range map[string]string{
		"00000000000000000000000000000000": "abandon abandon abandon abandon abandon abandon abandon abandon abandon abandon abandon about",
		"7f7f7f7f7f7f7f7f7f7f7f7f7f7f7f7f": "legal winner thank year wave sausage worth useful legal winner thank yellow",
		"80808080808080808080808080808080": "letter advice cage absurd amount doctor acoustic avoid letter advice cage above",
		"ffffffffffffffffffffffffffffffff": "zoo zoo zoo zoo zoo zoo zoo zoo zoo zoo zoo wrong",
		"9e885d952ad362caeb4efe34a8e91bd2": "ozone drill grab fiber curtain grace pudding thank cruise elder eight picnic",
	} {
		raw, _ := hex.DecodeString(in)
		if got := strings.Join(bip39([16]byte(raw)), " "); got != want {
			t.Errorf("%s: %s", in, got)
		}
		words := strings.Fields(want)
		if !bip39Valid(words) {
			t.Errorf("%s is not valid", want)
		}
		words[0], words[11] = words[11], words[0]
		if bip39Valid(words) || bip39Valid(words[:11]) || bip39Valid(append(words[:11:11], "raitaro")) {
			t.Errorf("wrong words are valid: %v", words)
		}
	}
}

func TestClnConf(t *testing.T) {
	s := &api.Setup{Name: "x", Network: "mainnet", Chain: "full", Lightning: "cln", MinChannel: 500000, ExternalIPs: []string{"203.0.113.5:9735"}, AcceptTestBuild: true}
	conf := clnConf(s, "alias", "pw", "abc.onion", "")
	for _, want := range []string{"network=bitcoin", "bind-addr=127.0.0.1:9736", "proxy=127.0.0.1:9049", "always-use-proxy=true", "bitcoin-rpcport=8331", "announce-addr=203.0.113.5:9735",
		"announce-addr=abc.onion:9735", "wallet=postgres://cln@/cln?host=/run/raitaro-pg", "disable-plugin=cln-grpc", "disable-plugin=keysend", "xpay-slow-mode=true", "min-capacity-sat=500000"} {
		if !strings.Contains(conf, "\n"+want+"\n") {
			t.Errorf("%q is missing in\n%s", want, conf)
		}
	}
	s.Keysend = true
	if strings.Contains(clnConf(s, "a", "p"), "disable-plugin=keysend") {
		t.Error("keysend is on")
	}
}

func TestClnChannelState(t *testing.T) {
	for in, want := range map[string]string{
		`{"state":"CHANNELD_NORMAL"}`:                                                        "open",
		`{"state":"CHANNELD_AWAITING_LOCKIN"}`:                                               "opening",
		`{"state":"CLOSINGD_COMPLETE"}`:                                                      "closing",
		`{"state":"OPENINGD"}`:                                                               "",
		`{"state":"AWAITING_UNILATERAL"}`:                                                    "forced",
		`{"state":"ONCHAIN","state_changes":[{"new_state":"CLOSINGD_COMPLETE"}]}`:            "",
		`{"state":"FUNDING_SPEND_SEEN","state_changes":[{"new_state":"CLOSINGD_COMPLETE"}]}`: "closing",
		`{"state":"ONCHAIN","status":["ONCHAIN:Tracking our own unilateral close"]}`:         "forced",
		`{"state":"ONCHAIN","status":["ONCHAIN:All outputs resolved: waiting 90 more"]}`:     "",
	} {
		var c clnChannel
		if err := json.Unmarshal([]byte(in), &c); err != nil || c.state() != want {
			t.Errorf("%s: %q %v", in, c.state(), err)
		}
	}
}

// Money of a closed channel that is on its way into the wallet counts once.
func TestClnFundsFrom(t *testing.T) {
	var f clnFunds
	if err := json.Unmarshal([]byte(`{"outputs":[{"txid":"aa","output":1,"amount_msat":1497329000,"status":"unconfirmed"}]}`), &f); err != nil {
		t.Fatal(err)
	}
	if !f.from("aa") || f.from("bb") || f.from("") {
		t.Fatal("wrong transaction")
	}
}

// A coin that pays for a channel is gone at once, not only with the next block.
func TestClnFundsSpend(t *testing.T) {
	var f clnFunds
	var txs []clnTx
	if err := json.Unmarshal([]byte(`{"outputs":[{"txid":"aa","output":1,"amount_msat":1497329000,"status":"confirmed","reserved":true},
		{"txid":"aa","output":2,"amount_msat":5000,"status":"confirmed"},{"txid":"cc","output":1,"amount_msat":497021000,"status":"unconfirmed"}]}`), &f); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(`[{"hash":"cc","blockheight":0,"inputs":[{"txid":"aa","index":1}]},{"hash":"dd","blockheight":7,"inputs":[{"txid":"aa","index":2}]}]`), &txs); err != nil {
		t.Fatal(err)
	}
	f.spend(txs)
	if a, b, c := f.sum(); a != 5 || b != 497021 || c != 0 {
		t.Fatal(a, b, c)
	}
}

func TestClnTransactions(t *testing.T) {
	got := clnTransactions([]clnEvent{
		{Type: "chain", Outpoint: "aa:0", Credit: 100_000_000, At: 1},
		{Type: "chain", TxID: "bb", Outpoint: "aa:0", Debit: 100_000_000, At: 2},
		{Type: "chain", Outpoint: "bb:1", Credit: 39_000_000, At: 2},
		{Type: "onchain_fee", TxID: "bb", Debit: 1_000_000},
	})
	want := []api.LightningEntry{{Kind: "chain", ID: "aa", At: 1, Amount: 100_000}, {Kind: "chain", ID: "bb", At: 2, Amount: -61_000}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("%+v", got)
	}
}

func TestBtcToSats(t *testing.T) {
	for in, want := range map[string]int64{"0.03000000": 3_000_000, "1": 100_000_000, "20999999.99999999": 2099999999999999, "0.1": 10_000_000, "1e-8": -1} {
		if got := btcToSats(json.Number(in)); got != want {
			t.Errorf("%s: %d", in, got)
		}
	}
}

// Only the files that are meant to come from another machine are taken.
func TestTakeClnFileNames(t *testing.T) {
	for _, name := range []string{"tls.cert", "cln/signet/config", "cln/../hsm_secret", "cln/signet/../../x", "cln/other/hsm_secret", "cln/hsm_secret"} {
		if ok, err := takeClnFile(name, []byte("x")); ok || err != nil {
			t.Errorf("%s was taken: %v", name, err)
		}
	}
}

func TestClnUse(t *testing.T) {
	s := api.Setup{Name: "x", Chain: "full", Network: "signet", Lightning: "cln"}
	if _, err := checkUse(&s, "lnd-rest", "lan"); err == nil {
		t.Error("lnd-rest with Core Lightning")
	}
	if got := appBlocked([]string{"lnd:readonly"}, &s, true); got != "cln" {
		t.Error(got)
	}
	if got := appBlocked([]string{"bitcoind"}, &s, false); got != "" {
		t.Error(got)
	}
}

// With CLN_BIN=/path/to/lightningd the program itself reads what we write.
func TestClnConfIsRead(t *testing.T) {
	bin := os.Getenv("CLN_BIN")
	if bin == "" {
		t.Skip("CLN_BIN is not set")
	}
	for _, s := range []api.Setup{{Network: "regtest"}, {Network: "signet", Keysend: true}, {Network: "mainnet", MinChannel: 500000, ExternalIPs: []string{"203.0.113.5:9735", "[2001:db8::1]:9735"}}} {
		dir := t.TempDir()
		file := filepath.Join(dir, "config")
		os.WriteFile(file, []byte(clnConf(&s, "Name mit Leerzeichen", "pw", strings.Repeat("a", 55)+"d.onion")), 0o600)
		out, err := exec.Command(bin, "--lightning-dir="+dir, "--conf="+file, "--help").CombinedOutput()
		if err != nil || strings.Contains(string(out), "onfig file") {
			t.Errorf("%s: %v\n%.1500s", s.Network, err, out)
		}
	}
}

func TestPayErrors(t *testing.T) {
	odd := errors.New("lnd: something else")
	for _, x := range []struct {
		got  error
		want string
	}{
		{clnPayError(&clnError{Code: 200, Message: `Unexpected injectpaymentonion error 200: {"code":200,"message":"Payment with groupid=48 still in progress, cannot retry before that completes."}`}), "this payment is still on its way"},
		{clnPayError(&clnError{Code: 200, Message: "other"}), "Core Lightning: other"},
		{clnPayError(&clnError{Message: "Already paid 1msat"}), "this invoice is already paid"},
		{lndPayError(errors.New("lnd: payment is in transition")), "this payment is still on its way"},
		{lndPayError(errors.New("lnd: invoice is already paid")), "this invoice is already paid"},
		{lndPayError(odd), odd.Error()},
	} {
		if x.got.Error() != x.want {
			t.Errorf("%q, want %q", x.got, x.want)
		}
	}
}
