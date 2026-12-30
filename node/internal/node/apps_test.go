package node

import (
	"context"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"raitaro/internal/api"
)

// The real manifests: what the web shows of them.
func TestListApps(t *testing.T) {
	conf, secrets := t.TempDir(), t.TempDir()
	write := func(path, text string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(conf+"/btcpay/.env", "X=1\n")
	write(conf+"/thunderhub/.env", "THUNDERHUB_HOST=hub.example.com\nTHUNDERHUB_OPEN=https://hub.example.com\n")
	write(secrets+"/loki-url", "http://loki.example\n")
	list := listApps("../../../apps", conf, secrets, &api.Setup{Chain: "prune"}, true)
	by := map[string]api.App{}
	for _, a := range list {
		by[a.ID] = a
	}
	if len(by) != 9 {
		t.Fatalf("got %d apps", len(by))
	}
	if a := by["btcpay"]; !a.Installed || a.Open != "http://{host}:23000" || a.Blocked != "" || a.Name != "BTCPay Server" || len(a.Ports) != 1 {
		t.Errorf("btcpay: %+v", a)
	}
	if a := by["thunderhub"]; a.Open != "https://hub.example.com" {
		t.Errorf("thunderhub: %+v", a)
	}
	for _, id := range []string{"fulcrum", "blindbit"} {
		if by[id].Blocked != "full" {
			t.Errorf("%s fits a prune node", id)
		}
	}
	if a := by["tailscale"].Asks; len(a) != 1 || a[0].Name != "tailscale-auth-key" || !a[0].Optional || a[0].Set {
		t.Errorf("tailscale asks: %+v", a)
	}
	if a := by["monitoring"].Asks; len(a) != 1 || a[0].Name != "loki-url" || !a[0].Optional || !a[0].Set {
		t.Errorf("monitoring asks: %+v", a)
	}
	for _, a := range listApps("../../../apps", conf, secrets, &api.Setup{Chain: "full"}, false) {
		if want := map[string]string{"btcpay": "wallet", "lndg": "wallet", "nwc": "wallet", "thunderhub": "wallet", "rtl": "wallet"}[a.ID]; a.Blocked != want {
			t.Errorf("%s without a wallet: blocked %q, want %q", a.ID, a.Blocked, want)
		}
	}
}

// What fits which Lightning, and what needs its wallet.
func TestAppBlockedLightning(t *testing.T) {
	for _, c := range []struct {
		needs, lightning string
		wallet           bool
		want             string
	}{
		{"lnd", "cln", true, "cln"}, {"lnd:invoice", "cln", true, "cln"}, {"cln", "lnd", true, "lnd"},
		{"lightning", "cln", true, ""}, {"lightning", "lnd", true, ""}, {"cln", "cln", true, ""}, {"lnd", "lnd", true, ""},
		{"lightning", "cln", false, "wallet"}, {"cln", "cln", false, "wallet"}, {"bitcoind", "cln", false, ""},
	} {
		if got := appBlocked([]string{c.needs}, &api.Setup{Chain: "full", Lightning: c.lightning}, c.wallet); got != c.want {
			t.Errorf("%+v: %q", c, got)
		}
	}
}

func TestCheckSecrets(t *testing.T) {
	asks := []api.AppSecret{{Name: "key"}, {Name: "url", Optional: true}}
	for _, c := range []struct {
		in map[string]string
		ok bool
	}{
		{map[string]string{"key": "abc"}, true},
		{nil, false},
		{map[string]string{"key": " "}, false},
		{map[string]string{"key": "a\nb"}, false},
		{map[string]string{"key": "a", "../lnd": "x"}, false},
	} {
		if err := checkSecrets(asks, c.in); (err == nil) != c.ok {
			t.Errorf("%v: %v", c.in, err)
		}
	}
}

func TestSplitImage(t *testing.T) {
	for in, want := range map[string][2]string{
		"caddy:2":                    {"caddy", "2"},
		"caddy":                      {"caddy", "latest"},
		"caddy:2@sha256:ab":          {"caddy", "sha256:ab"},
		"host:5000/a/b":              {"host:5000/a/b", "latest"},
		"host:5000/a/b:1.2@sha256:c": {"host:5000/a/b", "sha256:c"},
	} {
		if n, tag := splitImage(in); n != want[0] || tag != want[1] {
			t.Errorf("%s: %s %s", in, n, tag)
		}
	}
}

func TestPullProgress(t *testing.T) {
	var got []float64
	report := func(f float64) { got = append(got, f) }
	err := pullProgress(strings.NewReader(`{"status":"Pulling from library/x","id":"1.0"}
{"status":"Pulling fs layer","progressDetail":{},"id":"a"}
{"status":"Pulling fs layer","progressDetail":{},"id":"b"}
{"status":"Downloading","progressDetail":{"current":50,"total":100},"id":"a"}
{"status":"Downloading","progressDetail":{"current":1,"total":900},"id":"b"}
{"status":"Download complete","progressDetail":{},"id":"a"}
{"status":"Pull complete","progressDetail":{},"id":"a"}
{"status":"Downloading","progressDetail":{"current":900,"total":900},"id":"b"}
{"status":"Pull complete","progressDetail":{},"id":"b"}
{"status":"Digest: sha256:00"}
`), report)
	if err != nil || len(got) < 3 || got[len(got)-1] != 1 {
		t.Fatalf("%v %v", got, err)
	}
	for i := 1; i < len(got); i++ {
		if got[i] <= got[i-1] {
			t.Errorf("progress went back: %v", got)
		}
	}
	if err := pullProgress(strings.NewReader(`{"error":"no space left"}`), report); err == nil {
		t.Error("an error in the stream was not reported")
	}
}

func TestPullImage(t *testing.T) {
	sock := filepath.Join(t.TempDir(), "d.sock")
	l, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	asked := ""
	var slow atomic.Int32
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/images/raitaro/nwc:abc/json":
		case r.URL.Path == "/images/create" && r.FormValue("fromImage") == "gone":
			w.WriteHeader(404)
			w.Write([]byte(`{"message":"not there"}`))
		case r.URL.Path == "/images/create" && r.FormValue("fromImage") == "slow":
			switch slow.Add(1) {
			case 1: // not even an answer
				<-r.Context().Done()
			case 2: // begins and stops
				w.Write([]byte(`{"status":"Waiting","id":"a"}`))
				w.(http.Flusher).Flush()
				<-r.Context().Done()
			default:
				w.Write([]byte(`{"status":"Already exists","id":"a"}`))
			}
		case r.URL.Path == "/images/create":
			asked = r.FormValue("fromImage") + " " + r.FormValue("tag")
			w.Write([]byte(`{"status":"Already exists","id":"a"}`))
		default:
			w.WriteHeader(404)
		}
	})}
	go srv.Serve(l)
	defer srv.Close()
	last := 0.0
	report := func(f float64) { last = f }
	c := dockerClient(sock)
	if err := pullImage(context.Background(), c, "raitaro/nwc:abc", report); err != nil || asked != "" || last != 1 {
		t.Errorf("a local image was pulled: %v %q", err, asked)
	}
	if err := pullImage(context.Background(), c, "a/b:1@sha256:ff", report); err != nil || asked != "a/b sha256:ff" {
		t.Errorf("%v %q", err, asked)
	}
	// A download that hangs is begun again, and then it comes.
	defer func(a, b time.Duration) { pullQuiet, pullWait = a, b }(pullQuiet, pullWait)
	pullQuiet, pullWait = 50*time.Millisecond, time.Millisecond
	if err := pullImage(context.Background(), c, "slow:1", report); err != nil || slow.Load() != 3 {
		t.Errorf("%v after %d tries", err, slow.Load())
	}
	if err := pullImage(context.Background(), c, "gone:1", report); err == nil || !strings.Contains(err.Error(), "not there") {
		t.Errorf("%v", err)
	}
}
