package main

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
)

// Config is /etc/raitaro-nwc/config.json (in the container). Everything has a
// default except the relay address apps are told to use.
type Config struct {
	// Name shown to apps (get_info alias falls back to the node's alias).
	Name string `json:"name"`
	// Listen is where the built-in relay listens, e.g. ":7447".
	Listen string `json:"listen"`
	// RelayURL is what goes into connection links, e.g. wss://nwc.example.com:7447.
	RelayURL string `json:"relay_url"`
	// TLSCert and TLSKey: PEM files for the relay (re-read when they change).
	// Without them the relay speaks plain ws:// (only behind a TLS proxy).
	TLSCert string `json:"tls_cert"`
	TLSKey  string `json:"tls_key"`

	// LND REST and a macaroon that may pay and make invoices, nothing else.
	LNDREST     string `json:"lnd_rest"`
	LNDCert     string `json:"lnd_cert"`
	LNDMacaroon string `json:"lnd_macaroon"`

	// Core Lightning's REST instead, when it is set: its ca.pem and a rune for the
	// methods in cln.go.
	CLNREST string `json:"cln_rest"`
	CLNCert string `json:"cln_cert"`
	CLNRune string `json:"cln_rune"`

	// StateDir keeps the service key, connections and the payment log.
	StateDir string `json:"state_dir"`

	// Routing fee limit for each payment: FeePPM of the amount, at least FeeMinSat.
	FeePPM    int64 `json:"fee_limit_ppm"`
	FeeMinSat int64 `json:"fee_limit_min_sat"`
	// PayTimeout in seconds that the node may spend on one payment.
	PayTimeout int `json:"pay_timeout_seconds"`
}

func loadConfig(path string) (*Config, error) {
	c := &Config{
		Listen:      ":7447",
		LNDREST:     "https://127.0.0.1:8080",
		LNDCert:     "/lnd/tls.cert",
		LNDMacaroon: "/lnd/nwc.macaroon",
		StateDir:    "/data",
		FeePPM:      10_000, // 1 %
		FeeMinSat:   10,
		PayTimeout:  60,
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(b, c); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if c.RelayURL == "" {
		return nil, fmt.Errorf("%s: relay_url is required (the address apps connect to)", path)
	}
	if !strings.HasPrefix(c.RelayURL, "wss://") && !strings.HasPrefix(c.RelayURL, "ws://") {
		return nil, fmt.Errorf("%s: relay_url must start with wss:// or ws://", path)
	}
	if (c.TLSCert == "") != (c.TLSKey == "") {
		return nil, fmt.Errorf("%s: tls_cert and tls_key go together", path)
	}
	if c.PayTimeout < 10 {
		c.PayTimeout = 10
	}
	return c, nil
}

// feeLimitMsat is the most a payment of amountMsat may cost in routing fees.
func (c *Config) feeLimitMsat(amountMsat int64) int64 {
	fee := amountMsat * c.FeePPM / 1_000_000
	if min := c.FeeMinSat * 1000; fee < min {
		fee = min
	}
	return fee
}
