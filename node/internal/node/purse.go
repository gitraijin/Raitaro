package node

// How much on-chain bitcoin its owner wants on the node at most. Off until somebody
// sets it, and only a hint: nothing is sent by itself. It belongs to the cluster.

import (
	"context"
	"encoding/json"
	"errors"
	"os"

	"raitaro/internal/api"
)

const (
	purseFile = StateDir + "/private/purse.json"
	// No amount in it: it goes to a phone, over other people's servers.
	purseFull = "there is more bitcoin on the node than you want there"
)

func readPurse() (c api.PurseLimit) {
	if data, err := os.ReadFile(purseFile); err == nil {
		json.Unmarshal(data, &c)
	}
	return c
}

func (n *Node) setPurse(ctx context.Context, in api.LightningRequest) error {
	c := api.PurseLimit{On: in.On, Sats: in.Amount}
	if !c.On && c.Sats == 0 { // turned off, it is still there for the next time
		c.Sats = readPurse().Sats
	}
	if c.On && c.Sats <= 0 || c.Sats < 0 || c.Sats > 21e14 {
		return errors.New("the amount is not right")
	}
	data, _ := json.Marshal(c)
	if _, err := WriteFile(purseFile, data, 0o600, 0, 0); err != nil {
		return err
	}
	n.SpreadFiles(ctx)
	return nil
}

// purseOver looks whether there is too much. Without an answer of lnd it stays as it was.
func (n *Node) purseOver(ctx context.Context, before bool) bool {
	c, s := readPurse(), n.Setup()
	if !c.On || s == nil || s.Chain == "witness" || n.Cluster() != nil && !n.leads() {
		return false
	}
	if s.Lightning == "cln" {
		var f clnFunds
		if clnCall(ctx, s.Network, "listfunds", nil, &f) != nil {
			return before
		}
		confirmed, _, _ := f.sum()
		return confirmed > c.Sats
	}
	var chain struct {
		Confirmed sats `json:"confirmed_balance"`
	}
	l := lnd{ctx: ctx, macaroon: macaroonDir(s.Network) + "/admin.macaroon"}
	if l.call("GET", "/v1/balance/blockchain", nil, &chain) != nil {
		return before
	}
	return int64(chain.Confirmed) > c.Sats
}
