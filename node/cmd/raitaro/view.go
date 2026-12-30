package main

import (
	"fmt"
	"os"
	"strings"
	"time"

	"golang.org/x/term"
	"rsc.io/qr"

	"raitaro/internal/api"
)

type style bool // colours on or off

func styleFor(f *os.File) style {
	return style(term.IsTerminal(int(f.Fd())) && os.Getenv("NO_COLOR") == "")
}
func (s style) wrap(code, t string) string {
	if !s {
		return t
	}
	return "\x1b[" + code + "m" + t + "\x1b[0m"
}
func (s style) title(t string) string { return s.wrap("1;33", t) }
func (s style) bold(t string) string  { return s.wrap("1", t) }
func (s style) dim(t string) string   { return s.wrap("2", t) }
func (s style) good(t string) string  { return s.wrap("32", t) }
func (s style) warn(t string) string  { return s.wrap("33", t) }
func (s style) bad(t string) string   { return s.wrap("31", t) }

func statusLines(s api.Status, st style) []string {
	var out []string
	row := func(k, v string) { out = append(out, st.dim(fmt.Sprintf("%-10s", k))+v) }
	if s.Configured {
		kind := "full node"
		switch s.Setup.Chain {
		case "prune":
			kind = fmt.Sprintf("prune node, %d GB of blocks", s.Setup.PruneGB)
		case "witness":
			kind = "witness"
		}
		row("node", st.bold(s.Setup.Name)+" - "+kind+" - "+s.Setup.Network)
		if s.Setup.Bitcoin != "" {
			row("choices", fmt.Sprintf("%s, %s, %s", s.Setup.Bitcoin, s.Setup.Lightning, s.Setup.Electrum))
		}
		b := s.Bitcoin
		switch {
		case s.Setup.Chain == "witness":
		case !b.Ready:
			row("bitcoin", st.warn("starting")+" "+b.Detail)
		case b.Syncing:
			row("bitcoin", st.warn(fmt.Sprintf("syncing %.2f %%", b.Progress*100))+fmt.Sprintf(" - block %d of %d - %d peers", b.Blocks, b.Headers, b.Peers))
		default:
			row("bitcoin", st.good("synced")+fmt.Sprintf(" - block %d - %d peers", b.Blocks, b.Peers))
		}
		l := s.Lightning
		switch l.State {
		case "":
		case "standby":
			row("lightning", "standby, runs on the active machine")
		case "ready":
			sync := st.good("ready")
			if !l.Synced {
				sync = st.warn("waiting for the chain")
			}
			row("lightning", sync+fmt.Sprintf(" - %d channels - %d peers", l.Channels, l.Peers))
		case "chain":
			row("lightning", st.warn("waiting for the chain"))
		case "no-wallet":
			row("lightning", st.warn("no wallet yet"))
		default:
			row("lightning", st.warn(l.State))
		}
		if s.Cluster != nil {
			out = append(out, "")
			out = append(out, clusterLines(s.Cluster, st)...)
			out = append(out, "")
		}
	} else {
		row("node", st.warn("not set up yet"))
	}
	if s.DiskTotal > 0 {
		row("disk", fmt.Sprintf("%d GB free of %d GB", s.DiskFree/1e9, s.DiskTotal/1e9))
	}
	addr := "no network address yet"
	if len(s.Addresses) > 0 {
		addr = s.Addresses[0]
	}
	row("address", addr)
	row("uptime", (time.Duration(s.Uptime) * time.Second).Round(time.Minute).String())
	for _, p := range s.Problems {
		row("problem", st.bad(p))
	}
	return out
}

func clusterLines(c *api.Cluster, st style) (out []string) {
	for _, m := range c.Members {
		state := st.bad("offline ")
		switch {
		case m.Active:
			state = st.good("active  ")
		case m.InSync:
			state = st.good("standby ")
		case m.Online && m.Role == "witness":
			state = st.good("votes   ")
		case m.Online:
			state = st.warn("catching up")
		}
		name := m.Name
		if m.Self {
			name += " (here)"
		}
		out = append(out, fmt.Sprintf("%s  %-8s %s", state, m.Role, name))
	}
	if c.Vip != "" {
		out = append(out, fmt.Sprintf("%s  %-8s %s -- it follows the active machine", "        ", "vip", c.Vip))
	}
	for _, w := range c.Warnings {
		out = append(out, st.warn(w))
	}
	return out
}

func url(s api.Status) string {
	if len(s.Addresses) == 0 {
		return ""
	}
	a := s.Addresses[0]
	if strings.Contains(a, ":") {
		a = "[" + a + "]"
	}
	return "https://" + a + "/"
}

func pairingLines(s api.Status, p api.Pairing, st style) []string {
	u := url(s)
	if u == "" {
		return []string{"  " + st.warn("Waiting for a network address. Is the cable plugged in?")}
	}
	// The code sits behind #: browsers do not send that part over the network.
	code, err := qrLines(u + "#" + p.Code)
	if err != nil {
		return []string{err.Error()}
	}
	text := []string{
		st.bold("Scan this with your phone,"), st.bold("or open it in a browser:"), "",
		st.title(u), "",
		"Code  " + st.title(p.Code[:4]+"-"+p.Code[4:]), "",
		"The browser warns once, because", "the node made its own certificate.",
		"It is the right one if its SHA-256", "fingerprint starts with",
		fmtShort(s.Fingerprint),
	}
	var out []string
	for i := range max(len(code), len(text)+1) {
		l, r := strings.Repeat(" ", 33), ""
		if i < len(code) {
			l = code[i]
		}
		if i > 0 && i <= len(text) {
			r = text[i-1]
		}
		out = append(out, "  "+l+"   "+r)
	}
	return out
}

func fmtShort(fp string) string { return fp[:min(len(fp), 23)] }

// qrLines draws a QR code with two modules per character. Only the eight basic
// colours and the characters every console font has.
func qrLines(text string) ([]string, error) {
	c, err := qr.Encode(text, qr.L)
	if err != nil {
		return nil, err
	}
	const quiet = 2
	light := func(x, y int) bool { return !c.Black(x-quiet, y-quiet) } // outside is light
	size := c.Size + 2*quiet
	var out []string
	for y := 0; y < size; y += 2 {
		var b strings.Builder
		b.WriteString("\x1b[0;37;40m")
		for x := range size {
			top, bottom := light(x, y), y+1 < size && light(x, y+1)
			switch {
			case top && bottom:
				b.WriteString("█")
			case top:
				b.WriteString("▀")
			case bottom:
				b.WriteString("▄")
			default:
				b.WriteString(" ")
			}
		}
		b.WriteString("\x1b[0m")
		out = append(out, b.String())
	}
	return out, nil
}
