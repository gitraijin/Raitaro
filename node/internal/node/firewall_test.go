package node

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"raitaro/internal/api"
)

// Every app in the repo parses, and no app asks for a reserved port.
func TestRepoAppPorts(t *testing.T) {
	dirs, _ := filepath.Glob("../../../apps/*/app.yml")
	if len(dirs) == 0 {
		t.Fatal("no apps found")
	}
	for _, f := range dirs {
		id := filepath.Base(filepath.Dir(f))
		data, _ := os.ReadFile(f)
		ports, err := AppPorts(id, data)
		if err != nil {
			t.Errorf("%s: %v", id, err)
		}
		for _, p := range ports {
			if what, ok := reserved[p.Port]; ok {
				t.Errorf("%s opens %d (%s)", id, p.Port, what)
			}
		}
	}
}

func TestAppPorts(t *testing.T) {
	yml := `id: x
needs: [bitcoind]
ports:
  - { port: 50001, name: electrum-tcp, access: [lan, tailnet, tor] }
  - { port: 7447, name: relay, access: [tailnet] }   # a comment: access: [lan]
  - { port: 9999, name: local }
  - { port: 5353, name: mdns, proto: udp, access: [lan] }
data: /data/apps/x
`
	ports, err := AppPorts("x", []byte(yml))
	if err != nil || len(ports) != 4 {
		t.Fatalf("%v %+v", err, ports)
	}
	if strings.Join(ports[0].Access, ",") != "lan,tailnet,tor" || ports[1].Name != "relay" ||
		strings.Join(ports[1].Access, ",") != "tailnet" || ports[2].Access != nil || ports[3].Proto != "udp" {
		t.Errorf("%+v", ports)
	}
	if _, err := AppPorts("x", []byte("ports:\n  - { port: 1, access: [internet] }\n")); err == nil {
		t.Error("unknown zone accepted")
	}
}

func TestAccessRules(t *testing.T) {
	apps, conf := t.TempDir(), t.TempDir()
	write := func(p, s string) {
		os.MkdirAll(filepath.Dir(p), 0o755)
		os.WriteFile(p, []byte(s), 0o644)
	}
	write(apps+"/fulcrum/app.yml", "ports:\n  - { port: 50001, name: electrum-tcp, access: [lan, tailnet] }\n")
	write(conf+"/fulcrum/.env", "x=1\n")
	write(apps+"/nwc/app.yml", "ports:\n  - { port: 7447, name: relay, access: [tailnet] }\n") // not installed
	write(apps+"/bad/app.yml", "ports:\n  - { port: 10009, name: grpc, access: [lan] }\n")
	write(conf+"/bad/.env", "x=1\n")

	ports, err := wantedPorts(&api.Setup{LndRest: "tailnet"}, apps, conf)
	if err == nil || !strings.Contains(err.Error(), "10009") {
		t.Errorf("reserved port not refused: %v", err)
	}
	r := accessRules(ports)
	for _, want := range []string{
		"flush chain inet raitaro access\n",
		"flush chain inet raitaro access_out\n",
		"add counter inet raitaro conn_fulcrum_lan\n",
		`iifname { "tailscale0" } tcp dport 50001 ct state new counter name "conn_fulcrum_tailnet"`,
		`ip6 saddr @private6 tcp dport 50001 ct state new counter name "conn_fulcrum_lan"`,
		`iifname { "tailscale0" } tcp dport 50001 accept comment "fulcrum electrum-tcp"`,
		`iifname != { "tailscale0", "wg-raitaro" } ip saddr @private4 tcp dport 50001 accept`,
		`iifname != { "tailscale0", "wg-raitaro" } ip6 saddr @private6 tcp dport 50001 accept`,
		`iifname { "tailscale0" } tcp dport 8080 accept comment "lnd rest"`,
	} {
		if !strings.Contains(r, want) {
			t.Errorf("missing %q in\n%s", want, r)
		}
	}
	for _, not := range []string{"7447", "10009", "8080 accept comment \"lnd rest\"\nadd rule inet raitaro access iifname !="} {
		if strings.Contains(r, not) {
			t.Errorf("unexpected %q in\n%s", not, r)
		}
	}
	if r := accessRules(nil); r != "flush chain inet raitaro access\nflush chain inet raitaro access_out\n" {
		t.Errorf("empty: %q", r)
	}
	tor := accessRules([]Port{{Owner: "fulcrum", Name: "electrum-tcp", Proto: "tcp", Port: 50001, Access: []string{"tor"}}})
	if !strings.Contains(tor, `add rule inet raitaro access_out oif lo meta skuid "debian-tor" tcp dport 50001 ct state new counter name "conn_fulcrum_tor"`) ||
		strings.Contains(tor, "accept") || strings.Index(tor, "add counter") > strings.Index(tor, "flush") {
		t.Errorf("tor:\n%s", tor)
	}
}

// Alias, announced addresses and REST access reach lnd.conf.
func TestLndNetworkConf(t *testing.T) {
	s := &api.Setup{Name: "raitaro2", Chain: "full", Network: "mainnet", AcceptTestBuild: true,
		Alias: "RaijinHub", ExternalIPs: []string{"203.0.113.56:9735", "[2001:db8::1]:9735"}, LndRest: "tailnet"}
	if err := CheckSetup(s); err != nil {
		t.Fatal(err)
	}
	conf := lndConf(s, lndAlias(s, nil), "pw")
	for _, want := range []string{"alias=RaijinHub\n", "externalip=203.0.113.56:9735\n",
		"externalip=[2001:db8::1]:9735\n", "restlisten=0.0.0.0:8080\n", "listen=127.0.0.1:9736\n"} {
		if !strings.Contains(conf, want) {
			t.Errorf("missing %q", want)
		}
	}
	plain := &api.Setup{Name: "raitaro2", Chain: "full"}
	CheckSetup(plain)
	conf = lndConf(plain, lndAlias(plain, nil), "pw")
	if !strings.Contains(conf, "alias=raitaro2\n") || !strings.Contains(conf, "restlisten=127.0.0.1:8080\n") || strings.Contains(conf, "externalip") {
		t.Errorf("defaults:\n%s", conf)
	}
	if lndAlias(s, &Cluster{Alias: "Cluster"}) != "Cluster" {
		t.Error("the cluster's alias wins")
	}
	for _, bad := range []api.Setup{
		{Chain: "full", Alias: strings.Repeat("x", 33)},
		{Chain: "full", Alias: "a\nexternalip=1.2.3.4"},
		{Chain: "full", ExternalIPs: []string{"203.0.113.56"}},
		{Chain: "full", ExternalIPs: []string{"example.com:9735"}},
		{Chain: "full", ExternalIPs: []string{"127.0.0.1:9735"}},
		{Chain: "full", ExternalIPs: []string{"1.2.3.4:70000"}},
		{Chain: "full", LndRest: "internet"},
	} {
		if err := CheckSetup(&bad); err == nil {
			t.Errorf("accepted %+v", bad)
		}
	}
}

func TestUseNetwork(t *testing.T) {
	s := &api.Setup{Chain: "full"}
	CheckSetup(s)
	if _, err := checkUse(s, "external-ip", "203.0.113.56:9735, [2001:db8::2]:9735"); err != nil {
		t.Error(err)
	}
	applyUse(s, "external-ip", "203.0.113.56:9735, [2001:db8::2]:9735")
	if len(s.ExternalIPs) != 2 {
		t.Errorf("%v", s.ExternalIPs)
	}
	applyUse(s, "external-ip", "none")
	applyUse(s, "lnd-rest", "[tailnet, lan]")
	if err := CheckSetup(s); err != nil || s.ExternalIPs != nil || s.LndRest != "lan,tailnet" {
		t.Errorf("%+v %v", s, err)
	}
	applyUse(s, "lnd-rest", "off")
	if s.LndRest != "" {
		t.Error("lnd-rest off")
	}
	for in, want := range map[string]int64{"500k": 500_000, "500000": 500_000, "1.5m": 1_500_000, "500_000": 500_000} {
		if _, err := checkUse(s, "min-channel", in); err != nil {
			t.Error(in, err)
		}
		applyUse(s, "min-channel", in)
		if s.MinChannel != want {
			t.Errorf("%s: %d", in, s.MinChannel)
		}
	}
	if conf := lndConf(s, "a", "pw"); !strings.Contains(conf, "minchansize=500000\n") && !strings.Contains(conf, "minchansize=1500000\n") {
		t.Errorf("no minchansize:\n%s", conf)
	}
	for _, bad := range []string{"10k", "abc", "-5", "20000m", "0"} {
		if _, err := checkUse(s, "min-channel", bad); err == nil {
			t.Error("accepted", bad)
		}
	}
	if strings.Contains(lndConf(s, "a", "pw"), "accept-keysend") {
		t.Error("keysend is off by default")
	}
	if !strings.Contains(lndConf(s, "a", "pw"), "[gossip]\ngossip.ban-threshold=10000\n") {
		t.Error("gossip.ban-threshold missing")
	}
	if _, err := checkUse(s, "keysend", "yes"); err == nil {
		t.Error("keysend accepted yes")
	}
	if w, err := checkUse(s, "keysend", "on"); err != nil || len(w) == 0 {
		t.Error("keysend on", w, err)
	}
	applyUse(s, "keysend", "on")
	if c := lndConf(s, "a", "pw"); !s.Keysend || !strings.Contains(c, "accept-keysend=true\n") || !strings.Contains(c, "accept-amp=true\n") {
		t.Errorf("keysend on:\n%s", c)
	}
	applyUse(s, "keysend", "off")
	if s.Keysend {
		t.Error("keysend off")
	}
	applyUse(s, "min-channel", "off")
	if s.MinChannel != 0 || strings.Contains(lndConf(s, "a", "pw"), "minchansize") {
		t.Error("min-channel off")
	}
	for _, want := range []string{"tlscertduration=17520h\n", "coin-selection-strategy=random\n", "maxpendingchannels=3\n",
		"gc-canceled-invoices-on-startup=true\n", "gc-canceled-invoices-on-the-fly=true\n",
		"[protocol]\nprotocol.wumbo-channels=true\nprotocol.simple-taproot-chans=true\n", "[wtclient]\nwtclient.active=true\n"} {
		if !strings.Contains(lndConf(s, "a", "pw"), want) {
			t.Errorf("lnd.conf lacks %q", want)
		}
	}
	if strings.Contains(lndConf(s, "a", "pw"), "watchtower.active") {
		t.Error("the watchtower is off by default")
	}
	if _, err := checkUse(s, "watchtower", "tor"); err == nil {
		t.Error("watchtower accepted tor")
	}
	if w, err := checkUse(s, "watchtower", "tailnet"); err != nil || len(w) == 0 {
		t.Error("watchtower tailnet", w, err)
	}
	applyUse(s, "watchtower", "tailnet")
	if c := lndConf(s, "a", "pw"); !strings.Contains(c, "[watchtower]\nwatchtower.active=true\nwatchtower.listen=0.0.0.0:9911\n") {
		t.Errorf("watchtower on:\n%s", c)
	}
	ports, err := wantedPorts(s, t.TempDir(), t.TempDir())
	if err != nil || len(ports) == 0 || ports[len(ports)-1].Port != 9911 || ports[len(ports)-1].Access[0] != "tailnet" {
		t.Errorf("watchtower port: %+v %v", ports, err)
	}
	applyUse(s, "watchtower", "off")
	if s.Watchtower != "" || strings.Contains(lndConf(s, "a", "pw"), "watchtower.active") {
		t.Error("watchtower off")
	}
	if _, err := checkUse(s, "lnd-rest", "everyone"); err == nil {
		t.Error("bad zone accepted")
	}
	if _, err := checkUse(s, "alias", strings.Repeat("y", 40)); err == nil {
		t.Error("long alias accepted")
	}
}

func TestAppFollows(t *testing.T) {
	apps, conf := t.TempDir(), t.TempDir()
	for id, yml := range map[string]string{
		"thub":  "id: thub\nneeds: [lnd]\nfollows: lnd   # comment\n",
		"other": "id: other\nneeds: [lnd]\n",
		"off":   "follows: lnd\n", // not installed
	} {
		os.MkdirAll(apps+"/"+id, 0o755)
		os.WriteFile(apps+"/"+id+"/app.yml", []byte(yml), 0o644)
	}
	for _, id := range []string{"thub", "other"} {
		os.MkdirAll(conf+"/"+id, 0o755)
		os.WriteFile(conf+"/"+id+"/.env", []byte("x=1\n"), 0o600)
	}
	if got := lightningFollowers(apps, conf, "lnd"); len(got) != 1 || got[0] != "thub" {
		t.Errorf("%v", got)
	}
	data, _ := os.ReadFile("../../../apps/thunderhub/app.yml")
	if appFollows(data) != "lnd" {
		t.Error("thunderhub must follow lnd")
	}
}
