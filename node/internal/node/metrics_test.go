package node

import (
	"strings"
	"testing"
)

func TestConnCounters(t *testing.T) {
	js := `{"nftables":[{"metainfo":{}},{"counter":{"family":"inet","name":"conn_fulcrum_tailnet","table":"raitaro","packets":7,"bytes":420}},
{"counter":{"name":"conn_fulcrum_tor","packets":3}},{"counter":{"name":"conn_my_app_lan","packets":1}},{"counter":{"name":"other","packets":9}}]}`
	got := parseConnCounters([]byte(js))
	want := []connCount{{"fulcrum", "tailnet", 7}, {"fulcrum", "onion", 3}, {"my_app", "lan", 1}}
	if len(got) != len(want) {
		t.Fatalf("%v", got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("%v != %v", got[i], want[i])
		}
	}
	if connCounter("my-app", "lan") != "conn_my_app_lan" {
		t.Error(connCounter("my-app", "lan"))
	}
}

func TestAppSamples(t *testing.T) {
	out := "raitaro_btcpay_invoices 12\nraitaro_btcpay_payjoin_payments 0\nraitaro_lnd_up 1\nnoise\n" +
		"raitaro_btcpay_x{store=\"a\"} 2.5\nraitaro_btcpay_y{a=\"\\\"\"} 1\n"
	ss := appSamples("btcpay", out)
	if len(ss) != 3 || ss[0].name != "raitaro_btcpay_invoices" || ss[0].value != 12 || ss[2].labels[1] != "a" {
		t.Errorf("%+v", ss)
	}
	if s, f := appMetric([]byte("id: btcpay\nmetrics: postgres metrics.sh\n")); s != "postgres" || f != "metrics.sh" {
		t.Error(s, f)
	}
}

func TestWtclientSamples(t *testing.T) {
	m := &metrics{}
	towers := `{"towers":[{"pubkey":"02aa","num_sessions":1},{"pubkey":"03bb","num_sessions":0}]}`
	stats := `{"num_backups":16,"num_pending_backups":0,"num_failed_backups":0,"num_sessions_acquired":3,"num_sessions_exhausted":0}`
	wtclientSamples(m, []byte(towers), []byte(stats))
	text := m.b.String()
	for _, want := range []string{
		"raitaro_wtclient_up 1\n",
		"raitaro_wtclient_towers_registered 2\n",
		"raitaro_wtclient_tower_sessions{pubkey=\"02aa\"} 1\n",
		"raitaro_wtclient_tower_sessions{pubkey=\"03bb\"} 0\n",
		"raitaro_wtclient_sessions_active 1\n",
		"raitaro_wtclient_backups_total 16\n",
		"raitaro_wtclient_backups_failed_total 0\n",
		"raitaro_wtclient_backups_pending 0\n",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("missing %q in:\n%s", want, text)
		}
	}
	// broken input: only "up 0", the other series stay out so they go stale
	m2 := &metrics{}
	wtclientSamples(m2, []byte("not json"), []byte(stats))
	if !strings.Contains(m2.b.String(), "raitaro_wtclient_up 0\n") ||
		strings.Contains(m2.b.String(), "sessions_active") {
		t.Errorf("broken input must report only up 0:\n%s", m2.b.String())
	}
}

func TestMetricsText(t *testing.T) {
	m := &metrics{}
	m.gauge("raitaro_lnd_channels", "Channels by state.", 4, "state", "active")
	m.gauge("raitaro_lnd_channels", "Channels by state.", 0, "state", "inactive")
	m.gauge("raitaro_bitcoind_verification_progress", "p", 0.9999)
	want := "# HELP raitaro_lnd_channels Channels by state.\n# TYPE raitaro_lnd_channels gauge\n" +
		"raitaro_lnd_channels{state=\"active\"} 4\nraitaro_lnd_channels{state=\"inactive\"} 0\n"
	if !strings.HasPrefix(m.b.String(), want) || !strings.Contains(m.b.String(), "progress 0.9999\n") {
		t.Errorf("%s", m.b.String())
	}
	table := "  sl  local_address rem_address   st\n   0: 0100007F:C351 0100007F:D2F0 01 0\n   1: 00000000:C351 00000000:0000 0A 0\n   2: 0100007F:1F90 0100007F:D2F1 01 0\n"
	if n := countEstablished(table, []int{50001, 50002}); n != 1 {
		t.Errorf("established: %d", n)
	}
}

func TestParseContainers(t *testing.T) {
	cs := parseContainers("/raitaro-btcpay-postgres-1 true 0\n/raitaro-fulcrum-fulcrum-1 false 3\nbad line\n")
	if len(cs) != 2 || cs[0].name != "raitaro-btcpay-postgres-1" || !cs[0].running || cs[1].running || cs[1].restarts != 3 {
		t.Errorf("%+v", cs)
	}
}
