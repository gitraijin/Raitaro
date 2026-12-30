package node

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"raitaro/internal/api"
)

// Use changes one choice after the setup. The rules of CheckSetup apply, and
// the limits that belong to the change come back with it, so the CLI and the
// web can show them at the moment of the change. The lightning choice is the
// exception: once the wallet exists, channels cannot move.
func (n *Node) Use(what, value string) (api.Used, error) {
	s := n.Setup()
	if s == nil {
		return api.Used{}, errors.New("set up the node first")
	}
	if s.Chain == "witness" {
		return api.Used{}, errors.New("a witness runs only the votes; it has no choices to make")
	}
	if err := CheckSetup(s); err != nil { // fills the defaults of a node from before the choices
		return api.Used{}, err
	}
	if what == "lightning" && value != s.Lightning && n.Cluster() != nil {
		return api.Used{}, errors.New("in a cluster every machine runs the same Lightning software; it is chosen before the cluster is made")
	}
	if what == "lightning" && value != s.Lightning && exists(clnKey(s.Network)) {
		return api.Used{}, errors.New("the wallet exists; channels cannot move from lnd to Core Lightning or back without closing them all")
	}
	warnings, err := checkUse(s, what, value)
	if err != nil {
		return api.Used{}, err
	}
	applyUse(s, what, value)
	if err := CheckSetup(s); err != nil { // normalizes the new value
		return api.Used{}, err
	}
	n.mu.Lock()
	err = writeSetup(s)
	n.setup = s
	n.mu.Unlock()
	if err != nil {
		return api.Used{}, err
	}
	n.wake()
	return api.Used{Setup: *s, Warnings: warnings}, nil
}

// checkUse validates a later change and returns the hard limits that belong
// to it. It is pure, so the rules are tested without a machine.
func checkUse(s *api.Setup, what, value string) ([]string, error) {
	switch what {
	case "bitcoin", "lightning", "electrum", "alias", "external-ip", "lnd-rest", "min-channel", "keysend", "watchtower":
	default:
		return nil, fmt.Errorf("raitaro use bitcoin, lightning, electrum, alias, external-ip, lnd-rest, min-channel, keysend or watchtower, not %q", what)
	}
	if v := strings.TrimSpace(value); what == "keysend" && v != "on" && v != "off" {
		return nil, fmt.Errorf("raitaro use keysend on or off, not %q", v)
	}
	if s.Lightning == "cln" && (what == "lnd-rest" || what == "watchtower") {
		return nil, errors.New("this is a setting of lnd, and this node runs Core Lightning")
	}
	probe := *s
	probe.ExternalIPs = slices.Clone(s.ExternalIPs)
	applyUse(&probe, what, value)
	if err := CheckSetup(&probe); err != nil {
		return nil, err
	}
	if what == "lightning" && s.Wallet && value != s.Lightning {
		return nil, errors.New("the wallet exists; channels cannot move from lnd to Core Lightning or back without closing them all")
	}
	var warnings []string
	switch {
	case what == "lightning" && value == "cln" && s.Lightning != value:
		warnings = append(warnings,
			"Core Lightning is new in Raitaro: lnd is the tested one. Apps that need lnd do not run with it.",
			"Channels cannot move from lnd to Core Lightning later without closing them all.")
	case what == "bitcoin" && value == "own" && s.Bitcoin != value:
		warnings = append(warnings,
			"An own version still needs valid signatures against the project's signers; it is your risk.")
	case what == "bitcoin" && value == "core-31" && s.Bitcoin != value:
		warnings = append(warnings,
			"Going back to an older version is refused once a newer one has changed the data format.")
	case what == "electrum" && (value == "fulcrum" || value == "electrumx") && s.Electrum != value:
		warnings = append(warnings,
			value+" needs txindex: the node keeps every block, it cannot be a prune node.")
	case what == "lnd-rest" && probe.LndRest != "":
		warnings = append(warnings,
			"lnd restarts to listen beyond loopback. Hand out narrow macaroons (invoice, readonly), never admin.")
	case what == "external-ip" && len(probe.ExternalIPs) > 0:
		warnings = append(warnings,
			"lnd restarts and announces these addresses; port 9735 must be forwarded to this machine.")
	case what == "alias":
		warnings = append(warnings, "lnd restarts to announce the new alias.")
	case what == "keysend" && probe.Keysend && !s.Keysend:
		warnings = append(warnings,
			"lnd restarts. Anyone can now send to the node without an invoice (keysend and AMP); such payments carry no invoice, so apps only see them as settled payments.")
	case what == "keysend" && probe.Keysend != s.Keysend:
		warnings = append(warnings, "lnd restarts and takes only payments to an invoice again.")
	case what == "watchtower" && probe.Watchtower != "" && probe.Watchtower != s.Watchtower:
		warnings = append(warnings,
			"lnd restarts and runs a watchtower on port 9911 ("+probe.Watchtower+"). Clients add it with its URI from: raitaro ln tower info. It watches other nodes; this node's own channels need a tower on another machine (raitaro ln wtclient add).")
	case what == "watchtower" && probe.Watchtower != s.Watchtower:
		warnings = append(warnings, "lnd restarts without its watchtower; the nodes that used it are no longer watched by it.")
	case what == "min-channel" && probe.MinChannel != s.MinChannel:
		warnings = append(warnings,
			"lnd restarts. Peers can no longer open smaller channels to this node; channels it opens itself are not limited.")
	}
	if s.Lightning == "cln" {
		for i, w := range warnings {
			warnings[i] = strings.Replace(w, "lnd restarts", "Core Lightning restarts", 1)
		}
	}
	return warnings, nil
}

// applyUse sets one choice. "off" or "none" clears alias, external-ip,
// lnd-rest and min-channel; external-ip takes several addresses, separated by commas or spaces.
func applyUse(s *api.Setup, what, value string) {
	value = strings.TrimSpace(value)
	clear := value == "off" || value == "none"
	switch what {
	case "bitcoin":
		s.Bitcoin = value
	case "lightning":
		s.Lightning = value
	case "electrum":
		s.Electrum = value
	case "alias":
		s.Alias = value
		if clear {
			s.Alias = ""
		}
	case "external-ip":
		s.ExternalIPs = nil
		if !clear {
			s.ExternalIPs = strings.FieldsFunc(value, func(r rune) bool { return r == ',' || r == ' ' })
		}
	case "lnd-rest":
		s.LndRest = value
		if clear {
			s.LndRest = ""
		}
	case "keysend":
		s.Keysend = value == "on"
	case "watchtower":
		s.Watchtower = value
		if clear {
			s.Watchtower = ""
		}
	case "min-channel":
		s.MinChannel = 0
		if !clear {
			s.MinChannel = parseSats(value)
		}
	}
}
