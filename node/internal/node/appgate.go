package node

// The gate in front of an app: raitarod answers on the port of its page and lets
// in only who has signed in to the node ("session"), or who has just agreed for
// this app, in the signer app or in another way ("ask"). The sign-in itself is
// server/appgate.go. Programs that bring a login of their own, like the
// Bitwarden apps, cannot show such a page: the package names their paths.

import (
	"bytes"
	"net"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"raitaro/internal/api"
	"raitaro/internal/pack"
)

const (
	SessionCookie = "__Host-raitaro"
	GateCookie    = "__Host-raigate-" // and the id of the app

	gateOff     = "off"
	GateSession = "session"
	GateAsk     = "ask"
)

var gates = []string{gateOff, GateSession, GateAsk}

// Gatekeeper is the part of the server that knows who has signed in.
type Gatekeeper func(id, name string, level func() string, free func(*http.Request) bool, app http.Handler) http.Handler

func gatePath(conf, id string) string { return filepath.Join(conf, id, "gate") }

func readGate(conf, id string) string {
	data, err := os.ReadFile(gatePath(conf, id))
	if err != nil {
		return ""
	}
	// Whatever is in there that is not known closes the door, not opens it.
	switch g := string(bytes.TrimSpace(data)); g {
	case "", GateSession:
		return g
	default:
		return GateAsk
	}
}

// gateWord: whether raitarod is in front of the app, as the setup of it knows it.
func gateWord(conf, id string) string {
	if readGate(conf, id) != "" {
		return "on"
	}
	return ""
}

func setGate(id, gate string) error {
	if readGate(appConfigRoot, id) == gate {
		return nil
	}
	if err := os.MkdirAll(filepath.Join(appConfigRoot, id), 0o700); err != nil {
		return err
	}
	_, err := WriteFile(gatePath(appConfigRoot, id), []byte(gate+"\n"), 0o600, 0, 0)
	return err
}

// gated wraps the page of an app. A package that always speaks https has its
// port here, too, with or without a gate.
func (n *Node) gated(p *pack.Package, app http.Handler) http.Handler {
	id := p.Manifest.ID
	level := func() string { return readGate(appConfigRoot, id) }
	if n.Gatekeeper == nil {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if level() != "" {
				http.Error(w, "not yet", http.StatusServiceUnavailable)
				return
			}
			app.ServeHTTP(w, r)
		})
	}
	return n.Gatekeeper(id, p.Manifest.Name, level, gateFree(p.Manifest.GateFree), app)
}

// gateFree: a path counts as it is written. One that the app could read in
// another way than we do is not free.
func gateFree(prefixes []string) func(*http.Request) bool {
	return func(r *http.Request) bool {
		at := r.URL.Path
		if r.URL.RawPath != "" || strings.ContainsAny(at, "\\%;") || path.Clean(at) != strings.TrimSuffix(at, "/") && at != "/" {
			return false
		}
		return slices.ContainsFunc(prefixes, func(p string) bool { return strings.HasPrefix(at, p) })
	}
}

// tailnetAddress is the address of this machine in the tailnet, "" without one.
func tailnetAddress() string {
	for _, name := range tailnetIfaces {
		ifc, err := net.InterfaceByName(name)
		if err != nil {
			continue
		}
		addrs, _ := ifc.Addrs()
		for _, a := range addrs {
			if x, ok := a.(*net.IPNet); ok && x.IP.To4() != nil {
				return x.IP.String()
			}
		}
	}
	return ""
}

// SeenFrom puts the addresses into the list that a browser can reach. The
// virtual IP and the addresses at home mean nothing to one in the tailnet.
// local is the address of this machine the browser came to.
func SeenFrom(list []api.App, local string) {
	if tail := tailnetAddress(); tail == "" || local != tail {
		return
	}
	for i := range list {
		switch a := &list[i]; {
		case a.Here:
			a.Host = "" // the name or address the browser is using right now
		case a.Tailnet != "":
			a.Host = a.Tailnet
		}
	}
}
