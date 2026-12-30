package node

import (
	"strings"
	"testing"

	"raitaro/internal/api"
)

func TestCheckSetup(t *testing.T) {
	for _, c := range []struct {
		in api.Setup
		ok bool
	}{
		{api.Setup{Chain: "full"}, true},
		{api.Setup{Chain: "prune"}, true},
		{api.Setup{Chain: "prune", PruneGB: 1}, false},
		{api.Setup{Chain: "full", Network: "mainnet"}, false},
		{api.Setup{Chain: "full", Network: "mainnet", AcceptTestBuild: true}, true},
		{api.Setup{Chain: "half"}, false},
		{api.Setup{Chain: "full", Name: "a\nrpcuser=x"}, false},
		{api.Setup{Chain: "full", Name: strings.Repeat("x", 33)}, false},
		{api.Setup{Chain: "full", Name: "雷太郎"}, true},
	} {
		if err := CheckSetup(&c.in); (err == nil) != c.ok {
			t.Errorf("%+v: %v", c.in, err)
		}
	}
	s := api.Setup{Chain: "full", PruneGB: 99}
	CheckSetup(&s)
	if s.PruneGB != 0 || s.Network != "signet" || s.Name != "Raitaro" {
		t.Errorf("defaults: %+v", s)
	}
}

// The choices: their defaults fit the chain, and what excludes what.
func TestChoices(t *testing.T) {
	s := api.Setup{Chain: "full"}
	if err := CheckSetup(&s); err != nil || s.Bitcoin != "core-32" || s.Lightning != "lnd" || s.Electrum != "fulcrum" {
		t.Errorf("full defaults: %+v %v", s, err)
	}
	s = api.Setup{Chain: "prune", PruneGB: 5}
	if err := CheckSetup(&s); err != nil || s.Electrum != "none" {
		t.Errorf("prune defaults: %+v %v", s, err)
	}
	for _, el := range []string{"fulcrum", "electrs", "electrumx"} {
		// A prune node has no Electrum server of its own; every one needs all blocks.
		if err := CheckSetup(&api.Setup{Chain: "prune", PruneGB: 5, Electrum: el}); err == nil {
			t.Errorf("prune with %s accepted", el)
		}
		if err := CheckSetup(&api.Setup{Chain: "full", Electrum: el}); err != nil {
			t.Errorf("full with %s refused: %v", el, err)
		}
	}
	for _, el := range []string{"none", "external"} {
		if err := CheckSetup(&api.Setup{Chain: "prune", PruneGB: 5, Electrum: el}); err != nil {
			t.Errorf("prune with %s refused: %v", el, err)
		}
	}
	for _, c := range []api.Setup{
		{Chain: "full", Bitcoin: "core-99"},
		{Chain: "full", Lightning: "thunderhub"},
		{Chain: "full", Electrum: "electrum-server"},
	} {
		if err := CheckSetup(&c); err == nil {
			t.Errorf("%+v accepted", c)
		}
	}
}

func TestUseChecks(t *testing.T) {
	prune := api.Setup{Name: "x", Chain: "prune", PruneGB: 5, Bitcoin: "core-32", Lightning: "lnd", Electrum: "none"}
	if _, err := checkUse(&prune, "electrum", "fulcrum"); err == nil {
		t.Error("a prune node got an Electrum server of its own")
	}
	prune.Wallet = true
	if _, err := checkUse(&prune, "lightning", "cln"); err == nil {
		t.Error("the lightning choice moved after the wallet")
	}
	if _, err := checkUse(&prune, "lightning", "lnd"); err != nil {
		t.Errorf("lightning to itself refused: %v", err)
	}
	full := api.Setup{Name: "x", Chain: "full", Bitcoin: "core-32", Lightning: "lnd", Electrum: "fulcrum"}
	warnings, err := checkUse(&full, "electrum", "electrumx")
	if err != nil || len(warnings) == 0 {
		t.Errorf("electrumx on a full node: %v %v", warnings, err)
	}
	if _, err := checkUse(&full, "bitcoin", "core-99"); err == nil {
		t.Error("an unknown bitcoin version was accepted")
	}
	if _, err := checkUse(&full, "chain", "prune"); err == nil {
		t.Error("use accepted what it cannot change")
	}
	if _, err := checkUse(&full, "electrum", "none"); err != nil {
		t.Errorf("electrum none refused: %v", err)
	}
}

// Expected value from install/rpcauth.py's formula.
func TestRPCAuth(t *testing.T) {
	if got := rpcAuth("u", "p", "s"); got != "u:s$9d97373bced51883ef60d48f996df9497e2f90a9e680d273e90ce8ff5a88daf2" {
		t.Errorf("rpcauth %q", got)
	}
}

func TestChainConfig(t *testing.T) {
	full := bitcoinConf(&api.Setup{Network: "signet", Chain: "full"}, "x", 8000)
	prune := bitcoinConf(&api.Setup{Network: "signet", Chain: "prune", PruneGB: 50}, "x", 8000)
	if !strings.Contains(full, "txindex=1") || strings.Contains(full, "prune=") {
		t.Error("full:\n" + full)
	}
	if strings.Contains(prune, "txindex") || !strings.Contains(prune, "prune=47683\n") {
		t.Error("prune:\n" + prune)
	}
	mainnet := bitcoinConf(&api.Setup{Network: "mainnet", Chain: "full"}, "x", 8000)
	if !strings.Contains(mainnet, "chain=main\n") || !strings.Contains(mainnet, "\n[main]\n") ||
		strings.Contains(mainnet, "mainnet") {
		t.Error("mainnet:\n" + mainnet)
	}
	lndMain := lndConf(&api.Setup{Network: "mainnet"}, "a", "p")
	if !strings.Contains(lndMain, "bitcoin.mainnet=true") || strings.Contains(lndMain, "bitcoin.signet") {
		t.Error("lnd on mainnet:\n" + lndMain)
	}
	if pruned := lndConf(&api.Setup{Network: "mainnet", Chain: "prune"}, "a", "p"); !strings.Contains(pruned, "\n[routing]\nrouting.assumechanvalid=true\n") {
		t.Error("lnd on a prune node gets no map of the network:\n" + pruned)
	}
	if full := lndConf(&api.Setup{Network: "mainnet", Chain: "full"}, "a", "p"); strings.Contains(full, "assumechanvalid") {
		t.Error("lnd on a full node checks every channel:\n" + full)
	}
	if !strings.Contains(lndMain, "\ndebuglevel=info,BTWL=error\n") {
		t.Error("lnd floods the journal:\n" + lndMain)
	}
}

// Bitcoin Core calls the mainnet chain "main"; the configs it reads must say
// main, and the section is named after the chain. lnd keeps "mainnet".
func TestBitcoinCliConf(t *testing.T) {
	mainnet := bitcoinCliConf(&api.Setup{Network: "mainnet"}, "pw")
	if !strings.Contains(mainnet, "chain=main\n") || !strings.Contains(mainnet, "[main]\n") ||
		strings.Contains(mainnet, "mainnet") || !strings.Contains(mainnet, "rpcpassword=pw\n") {
		t.Error("mainnet:\n" + mainnet)
	}
	signet := bitcoinCliConf(&api.Setup{Network: "signet"}, "pw")
	if !strings.Contains(signet, "chain=signet\n") || !strings.Contains(signet, "[signet]\n") ||
		!strings.Contains(signet, "rpcport=8332\n") {
		t.Error("signet:\n" + signet)
	}
}

func TestSSHKey(t *testing.T) {
	good := "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIJ me@host"
	if _, err := CheckSSHKey(good + "\n"); err != nil {
		t.Error(err)
	}
	for _, bad := range []string{"", `command="sh" ` + good, good + "\n" + good, "-----BEGIN OPENSSH PRIVATE KEY-----"} {
		if _, err := CheckSSHKey(bad); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
}

func TestSeedConfirmation(t *testing.T) {
	p := &pendingSeed{words: strings.Fields(strings.Repeat("a b c ", 8)), ask: []int{1, 2, 24}}
	if !p.matches([]string{"a", " B ", "c"}) || p.matches([]string{"a", "b"}) || p.matches([]string{"a", "b", "x"}) {
		t.Error("seed confirmation")
	}
}
