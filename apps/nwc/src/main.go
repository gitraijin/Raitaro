// raitaro-nwc: Nostr Wallet Connect (NIP-47) for a Raitaro node's own
// Lightning, lnd or Core Lightning.
// Apps (Kinko, Fujin Air, ...) get a link with a budget; payments run through
// a private relay built into this program and a macaroon or rune that can pay
// and make invoices, nothing else.
package main

import (
	"crypto/tls"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"rsc.io/qr"
)

func usage() {
	fmt.Fprint(os.Stderr, `raitaro-nwc: Nostr Wallet Connect for this node

  raitaro-nwc serve                         run the service
  raitaro-nwc new <name> --budget <sats> [--period daily|weekly|monthly|yearly|never]
                         [--max-payment <sats>] [--expires <days>]
  raitaro-nwc new <name> --receive-only     may only make and look up invoices
  raitaro-nwc list [--all]                  connections (--all: also revoked ones)
  raitaro-nwc show <id|name>                one connection and its last payments
  raitaro-nwc budget <id|name> [--budget <sats>] [--max-payment <sats>] [--period ...]
  raitaro-nwc resume <id|name>              let a link work again that came back from a backup
  raitaro-nwc revoke <id|name>              the link stops working at once
  raitaro-nwc log [<id|name>]               payments and invoices, newest first

  --config <file>   default /etc/raitaro-nwc/config.json
`)
}

func main() {
	log.SetFlags(0)
	if len(os.Args) < 2 {
		usage()
		os.Exit(2)
	}
	cmd := os.Args[1]
	if cmd == "help" || cmd == "-h" || cmd == "--help" {
		usage()
		return
	}
	fs := flag.NewFlagSet(cmd, flag.ExitOnError)
	cfgPath := fs.String("config", "/etc/raitaro-nwc/config.json", "config file")
	budget := fs.String("budget", "", "budget in sats per period")
	period := fs.String("period", "", "daily, weekly, monthly, yearly or never")
	maxPay := fs.String("max-payment", "", "largest single payment in sats")
	expires := fs.Int("expires", 0, "days until the link stops working (0 = never)")
	receive := fs.Bool("receive-only", false, "only make and look up invoices")
	all := fs.Bool("all", false, "also revoked connections")
	// Flags may come after the positional name: split them off first.
	var pos []string
	rest := os.Args[2:]
	for len(rest) > 0 {
		fs.Parse(rest)
		rest = fs.Args()
		if len(rest) > 0 {
			pos = append(pos, rest[0])
			rest = rest[1:]
		}
	}
	cfg, err := loadConfig(*cfgPath)
	if err != nil {
		log.Fatal(err)
	}
	arg := func(i int) string {
		if i < len(pos) {
			return pos[i]
		}
		return ""
	}
	switch cmd {
	case "serve":
		serve(cfg)
	case "new":
		args := map[string]string{"name": strings.Join(pos, " "), "budget": *budget, "period": *period, "max_payment": *maxPay}
		if *expires > 0 {
			args["expires"] = strconv.FormatInt(time.Now().AddDate(0, 0, *expires).Unix(), 10)
		}
		if *receive {
			args["receive_only"] = "1"
		}
		var v ConnView
		if err := call(cfg.StateDir, "new", args, &v); err != nil {
			log.Fatal(err)
		}
		printConn(v)
		fmt.Println()
		printQR(v.URI)
		fmt.Printf("\n%s\n\nThe link holds the secret: it is shown only now. Open it with Kinko\n(or scan the code); anyone with it can spend the budget.\n", v.URI)
	case "list":
		var list []ConnView
		args := map[string]string{}
		if *all {
			args["all"] = "1"
		}
		if err := call(cfg.StateDir, "list", args, &list); err != nil {
			log.Fatal(err)
		}
		if len(list) == 0 {
			fmt.Println("no connections yet: raitaro-nwc new <name> --budget <sats>")
		}
		for _, v := range list {
			printConn(v)
		}
	case "show":
		var out struct {
			Connection ConnView `json:"connection"`
			Entries    []Entry  `json:"entries"`
		}
		if err := call(cfg.StateDir, "show", map[string]string{"id": arg(0)}, &out); err != nil {
			log.Fatal(err)
		}
		printConn(out.Connection)
		printEntries(out.Entries)
	case "budget":
		args := map[string]string{"id": arg(0)}
		if *budget != "" {
			args["budget"] = *budget
		}
		if *maxPay != "" {
			args["max_payment"] = *maxPay
		}
		if *period != "" {
			args["period"] = *period
		}
		var v ConnView
		if err := call(cfg.StateDir, "budget", args, &v); err != nil {
			log.Fatal(err)
		}
		printConn(v)
	case "resume":
		var v ConnView
		if err := call(cfg.StateDir, "resume", map[string]string{"id": arg(0)}, &v); err != nil {
			log.Fatal(err)
		}
		printConn(v)
	case "revoke":
		var v ConnView
		if err := call(cfg.StateDir, "revoke", map[string]string{"id": arg(0)}, &v); err != nil {
			log.Fatal(err)
		}
		fmt.Printf("revoked %s (%s): the link no longer works\n", v.ID, v.Name)
	case "log":
		var e []Entry
		if err := call(cfg.StateDir, "log", map[string]string{"id": arg(0)}, &e); err != nil {
			log.Fatal(err)
		}
		printEntries(e)
	default:
		usage()
		os.Exit(2)
	}
}

func sats(msat int64) string {
	s := strconv.FormatInt(msat/1000, 10)
	var b strings.Builder
	for i, ch := range s {
		if i > 0 && (len(s)-i)%3 == 0 {
			b.WriteByte('.')
		}
		b.WriteRune(ch)
	}
	return b.String()
}

func printConn(v ConnView) {
	state := "active"
	switch {
	case v.Revoked:
		state = "revoked"
	case v.Paused:
		state = "paused (it came from a backup): resume " + v.ID
	case !v.Active:
		state = "expired"
	}
	fmt.Printf("%s  %-20s %s\n", v.ID, v.Name, state)
	if v.BudgetSat > 0 {
		line := fmt.Sprintf("        budget %s sats %s · left %s", sats(v.BudgetSat*1000), v.Period, sats(v.LeftSat*1000))
		if v.MaxPaymentSat > 0 {
			line += fmt.Sprintf(" · max %s per payment", sats(v.MaxPaymentSat*1000))
		}
		if v.Renews > 0 {
			line += " · renews " + time.Unix(v.Renews, 0).Format("2006-01-02 15:04")
		}
		fmt.Println(line)
	} else {
		fmt.Println("        receive only")
	}
	last := "never"
	if v.LastUsed > 0 {
		last = time.Unix(v.LastUsed, 0).Format("2006-01-02 15:04")
	}
	fmt.Printf("        %d payments · last used %s", v.Payments, last)
	if v.ExpiresAt > 0 {
		fmt.Printf(" · link valid until %s", time.Unix(v.ExpiresAt, 0).Format("2006-01-02"))
	}
	fmt.Println()
}

func printEntries(list []Entry) {
	for _, e := range list {
		dir := "→"
		if e.Type == "incoming" {
			dir = "←"
		}
		fee := ""
		if e.FeesMsat > 0 {
			fee = fmt.Sprintf(" +%d msat fee", e.FeesMsat)
		}
		desc := e.Description
		if e.Error != "" {
			desc = e.Error
		}
		fmt.Printf("  %s %s %8s sats%s  %-8s %s %s\n", time.Unix(e.CreatedAt, 0).Format("01-02 15:04"), dir, sats(e.AmountMsat), fee, e.State, e.Conn, desc)
	}
}

// printQR draws the link as a QR code with half-block characters.
func printQR(text string) {
	code, err := qr.Encode(text, qr.L)
	if err != nil {
		return
	}
	n := code.Size
	at := func(x, y int) bool { return x >= 0 && y >= 0 && x < n && y < n && code.Black(x, y) }
	for y := -2; y < n+2; y += 2 {
		var b strings.Builder
		b.WriteString("  ")
		for x := -2; x < n+2; x++ {
			top, bottom := at(x, y), at(x, y+1)
			// Terminals are usually dark: the light modules are drawn as blocks.
			switch {
			case !top && !bottom:
				b.WriteRune('█')
			case !top && bottom:
				b.WriteRune('▀')
			case top && !bottom:
				b.WriteRune('▄')
			default:
				b.WriteRune(' ')
			}
		}
		fmt.Println(b.String())
	}
}

// ---------------------------------------------------------------- serve

func serve(cfg *Config) {
	log.SetFlags(log.LstdFlags)
	store, err := openStore(cfg.StateDir)
	if err != nil {
		log.Fatal(err)
	}
	node, err := newNode(cfg)
	if err != nil {
		log.Fatal(err)
	}
	s := newService(cfg, store, node)
	s.publishInfo()
	s.resume()
	if err := s.serveControl(); err != nil {
		log.Fatal(err)
	}
	srv := &http.Server{Addr: cfg.Listen, Handler: s.relay, ReadHeaderTimeout: 10 * time.Second}
	log.Printf("raitaro-nwc: wallet service %s, relay %s on %s, %d connections", s.pk.Hex()[:12], cfg.RelayURL, cfg.Listen, len(store.connections()))
	if cfg.TLSCert == "" {
		log.Fatal(srv.ListenAndServe())
	}
	certs := &certReloader{cert: cfg.TLSCert, key: cfg.TLSKey}
	if _, err := certs.get(nil); err != nil {
		log.Fatal(err)
	}
	srv.TLSConfig = &tls.Config{GetCertificate: certs.get, MinVersion: tls.VersionTLS12}
	log.Fatal(srv.ListenAndServeTLS("", ""))
}

// certReloader picks up a renewed certificate without a restart.
type certReloader struct {
	cert, key string
	mu        sync.Mutex
	loaded    *tls.Certificate
	mtime     time.Time
	checked   time.Time
}

func (c *certReloader) get(*tls.ClientHelloInfo) (*tls.Certificate, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.loaded != nil && time.Since(c.checked) < time.Minute {
		return c.loaded, nil
	}
	c.checked = time.Now()
	st, err := os.Stat(c.cert)
	if err != nil {
		if c.loaded != nil {
			return c.loaded, nil
		}
		return nil, err
	}
	if c.loaded != nil && st.ModTime().Equal(c.mtime) {
		return c.loaded, nil
	}
	pair, err := tls.LoadX509KeyPair(c.cert, c.key)
	if err != nil {
		if c.loaded != nil {
			return c.loaded, nil
		}
		return nil, err
	}
	c.loaded, c.mtime = &pair, st.ModTime()
	return c.loaded, nil
}
