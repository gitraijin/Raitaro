package node

// The access chain: which ports beyond ssh, web and Lightning answer, and to
// whom. nftables.conf drops everything it does not name and jumps here; this
// file fills the chain from the ports of the installed apps (their app.yml)
// and from lnd's REST port when raitaro use lnd-rest opened it.
//
// Access is given in zones, not in addresses or VPN products:
//
//   - tailnet: what arrives on a tailnet interface (tailscale0 today; a
//     Headscale tailnet uses the same interface, another VPN adds its name).
//   - lan: private source addresses on any other interface, except the
//     cluster's own WireGuard link.
//   - tor: nothing to open; Tor reaches a service over loopback. Its new
//     connections are only counted, in the output chain access_out.

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"raitaro/internal/api"
)

const (
	appsDir       = "/opt/raitaro/apps"
	appConfigRoot = dataDir + "/raitaro/apps"
)

// tailnetIfaces are the interfaces of the tailnet zone.
var tailnetIfaces = []string{"tailscale0"}

// Port is one port of an app or of the node, and who may reach it.
type Port struct {
	Owner  string   // the app's id, or "lnd"
	Name   string   // what the port is, for the rule's comment
	Proto  string   // tcp or udp
	Port   int      //
	DNS    bool     // the node's port 53 leads here, see dnsRules
	SMB    bool     // the same with port 445
	Access []string // zones, see ParseAccess
}

// ParseAccess reads zones like "tailnet" or "lan, tailnet" or "[lan,tailnet]"
// and returns them sorted, without repeats.
func ParseAccess(v string) ([]string, error) {
	v = strings.Trim(strings.TrimSpace(v), "[]")
	var zones []string
	for _, z := range strings.FieldsFunc(v, func(r rune) bool { return r == ',' || r == ' ' }) {
		switch z {
		case "lan", "tailnet", "tor":
			if !slices.Contains(zones, z) {
				zones = append(zones, z)
			}
		default:
			return nil, fmt.Errorf("unknown access %q; the zones are lan, tailnet and tor", z)
		}
	}
	if len(zones) == 0 {
		return nil, errors.New("no access zone given")
	}
	slices.Sort(zones)
	return zones, nil
}

var (
	portRe   = regexp.MustCompile(`\bport:\s*(\d+)`)
	nameRe   = regexp.MustCompile(`\bname:\s*([A-Za-z0-9_.-]+)`)
	protoRe  = regexp.MustCompile(`\bproto:\s*(tcp|udp)\b`)
	accessRe = regexp.MustCompile(`\baccess:\s*\[([^\]]*)\]`)
)

// AppPorts reads the ports list of an app.yml: one flow mapping per line,
// "- { port: 50001, name: electrum-tcp, access: [lan, tailnet] }", the format
// all apps use. A port without access stays closed.
func AppPorts(id string, manifest []byte) ([]Port, error) {
	var ports []Port
	in := false
	for n, line := range strings.Split(string(manifest), "\n") {
		if i := strings.Index(line, "#"); i >= 0 {
			line = line[:i]
		}
		t := strings.TrimSpace(line)
		switch {
		case t == "":
			continue
		case strings.HasPrefix(line, "ports:"):
			in = true
			continue
		case !strings.HasPrefix(line, " ") && !strings.HasPrefix(line, "-"):
			in = false
			continue
		case !in || !strings.HasPrefix(t, "-"):
			continue
		}
		m := portRe.FindStringSubmatch(t)
		if m == nil {
			return nil, fmt.Errorf("%s app.yml line %d: a port entry without port", id, n+1)
		}
		p := Port{Owner: id, Proto: "tcp"}
		p.Port, _ = strconv.Atoi(m[1])
		if p.Port < 1 || p.Port > 65535 {
			return nil, fmt.Errorf("%s app.yml line %d: port %d out of range", id, n+1, p.Port)
		}
		if m := nameRe.FindStringSubmatch(t); m != nil {
			p.Name = m[1]
		}
		if m := protoRe.FindStringSubmatch(t); m != nil {
			p.Proto = m[1]
		}
		p.DNS, p.SMB = strings.Contains(t, "dns: true"), strings.Contains(t, "smb: true")
		if m := accessRe.FindStringSubmatch(t); m != nil && strings.TrimSpace(m[1]) != "" {
			z, err := ParseAccess(m[1])
			if err != nil {
				return nil, fmt.Errorf("%s app.yml line %d: %w", id, n+1, err)
			}
			p.Access = z
		}
		ports = append(ports, p)
	}
	return ports, nil
}

// reserved are ports apps must not open: the node's own services, which the
// static rules or the gate guard.
var reserved = map[int]string{
	22: "ssh", 443: "the web app", 8080: "lnd REST", 9911: "lnd's watchtower", 8331: "the gate", 8332: "bitcoind RPC",
	9049: "the gate", 9735: "the gate", 9736: "lnd", 10009: "lnd gRPC", 3010: "Core Lightning REST",
	2379: "etcd", 2380: "etcd", 5432: "Postgres", 7446: "the peer API", 7448: "updates", 8008: "Patroni",
}

// wantedPorts are the ports to open: those of the installed apps -- an app
// counts as installed once raitaro app install wrote its .env -- and lnd's
// REST port when the setup opened it.
func wantedPorts(s *api.Setup, apps, conf string) ([]Port, error) {
	var ports []Port
	var errs []error
	entries, _ := os.ReadDir(apps)
	for _, e := range entries {
		id := e.Name()
		if !e.IsDir() {
			continue
		}
		if _, err := os.Stat(filepath.Join(conf, id, ".env")); err != nil {
			continue
		}
		data, err := os.ReadFile(filepath.Join(apps, id, "app.yml"))
		if err != nil {
			continue
		}
		pp, err := AppPorts(id, data)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		reach := readReach(conf, id)
		for _, p := range pp {
			p.Access = reachAccess(p.Access, reach)
			if what, ok := reserved[p.Port]; ok {
				errs = append(errs, fmt.Errorf("app %s may not open port %d (%s)", id, p.Port, what))
				continue
			}
			ports = append(ports, p)
		}
	}
	if s != nil && s.LndRest != "" {
		z, err := ParseAccess(s.LndRest)
		if err != nil {
			errs = append(errs, err)
		} else {
			ports = append(ports, Port{Owner: "lnd", Name: "rest", Proto: "tcp", Port: 8080, Access: z})
		}
	}
	if s != nil && s.Watchtower != "" {
		z, err := ParseAccess(s.Watchtower)
		if err != nil {
			errs = append(errs, err)
		} else {
			ports = append(ports, Port{Owner: "lnd", Name: "watchtower", Proto: "tcp", Port: 9911, Access: z})
		}
	}
	return ports, errors.Join(errs...)
}

// reaches are what the user can choose for an app: "lan" opens its ports to the
// home network, too, "tailnet" keeps them to the tailnet. Without a choice the
// app.yml counts. A port the app keeps closed stays closed.
var reaches = []string{"lan", "tailnet"}

func reachAccess(access []string, reach string) []string {
	if len(access) == 0 || reach == "" {
		return access
	}
	out := slices.DeleteFunc(slices.Clone(access), func(z string) bool { return z == "lan" || z == "tailnet" })
	if reach == "lan" {
		out = append(out, "lan")
	}
	out = append(out, "tailnet")
	slices.Sort(out)
	return out
}

func readReach(conf, id string) string {
	data, _ := os.ReadFile(filepath.Join(conf, id, "reach"))
	if r := strings.TrimSpace(string(data)); slices.Contains(reaches, r) {
		return r
	}
	return ""
}

// setReach keeps the choice next to the app's .env; "" forgets it.
func (n *Node) setReach(id, reach string) error {
	if readReach(appConfigRoot, id) == reach {
		return nil
	}
	path := filepath.Join(appConfigRoot, id, "reach")
	if reach == "" {
		return os.Remove(path)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	_, err := WriteFile(path, []byte(reach+"\n"), 0o600, 0, 0)
	return err
}

// accessRules is the nft script that replaces the access chain in one step.
func accessRules(ports []Port) string {
	tn := `{ "` + strings.Join(tailnetIfaces, `", "`) + `" }`
	notLan := `{ "` + strings.Join(append(slices.Clone(tailnetIfaces), wgIface), `", "`) + `" }`
	var counters []string
	var b strings.Builder
	// count adds a rule without a verdict that counts the new connections of
	// an app per zone in a named counter (metrics.go reads them). Named
	// counters are table objects: the flush below, once a minute, keeps them.
	count := func(chain, match string, p Port, zone string) {
		c := connCounter(p.Owner, zone)
		if !slices.Contains(counters, c) {
			counters = append(counters, c)
		}
		fmt.Fprintf(&b, "add rule inet raitaro %s %s %s dport %d ct state new counter name %q\n", chain, match, p.Proto, p.Port, c)
	}
	for _, p := range ports {
		comment := fmt.Sprintf(`comment "%s %s"`, p.Owner, p.Name)
		for _, z := range p.Access {
			switch z {
			case "tailnet":
				count("access", "iifname "+tn, p, z)
				fmt.Fprintf(&b, "add rule inet raitaro access iifname %s %s dport %d accept %s\n", tn, p.Proto, p.Port, comment)
			case "lan":
				for _, m := range []string{"ip saddr @private4", "ip6 saddr @private6"} {
					count("access", "iifname != "+notLan+" "+m, p, z)
					fmt.Fprintf(&b, "add rule inet raitaro access iifname != %s %s %s dport %d accept %s\n", notLan, m, p.Proto, p.Port, comment)
				}
			case "tor":
				// Tor reaches the service over loopback; nothing to open,
				// only to count, on the way out of the Tor daemon.
				count("access_out", `oif lo meta skuid "debian-tor"`, p, z)
			}
		}
	}
	var head strings.Builder
	for _, c := range counters {
		fmt.Fprintf(&head, "add counter inet raitaro %s\n", c)
	}
	head.WriteString("flush chain inet raitaro access\nflush chain inet raitaro access_out\n")
	return head.String() + b.String()
}

// dnsRules lead port 53 to the added app that is a name server: names are asked
// for on port 53 only, and that one is taken on this machine (systemd-resolved).
// Windows knows shares on port 445 only, which an app cannot have itself.
func dnsRules(ports []Port) string {
	var b strings.Builder
	b.WriteString("add chain inet raitaro dns { type nat hook prerouting priority dstnat; }\nflush chain inet raitaro dns\n")
	for _, p := range ports {
		lead, protos := 53, []string{"tcp", "udp"}
		if p.SMB {
			lead, protos = 445, protos[:1]
		}
		if !p.DNS && !p.SMB {
			continue
		}
		for _, z := range p.Access {
			for _, proto := range protos {
				to := fmt.Sprintf("fib daddr type local %s dport %d redirect to :%d\n", proto, lead, p.Port)
				switch z {
				case "tailnet":
					fmt.Fprintf(&b, "add rule inet raitaro dns iifname { \"%s\" } %s", strings.Join(tailnetIfaces, `", "`), to)
				case "lan":
					fmt.Fprintf(&b, "add rule inet raitaro dns iifname != { \"%s\", \"rta-*\" } ip saddr @private4 %s", strings.Join(append(slices.Clone(tailnetIfaces), wgIface), `", "`), to)
					fmt.Fprintf(&b, "add rule inet raitaro dns iifname != { \"%s\", \"rta-*\" } ip6 saddr @private6 %s", strings.Join(append(slices.Clone(tailnetIfaces), wgIface), `", "`), to)
				}
			}
		}
	}
	return b.String()
}

// connCounter names the counter of an app's new connections from one zone.
func connCounter(owner, zone string) string {
	return "conn_" + metricName(owner) + "_" + zone
}

// metricName makes an app id usable in nftables object and metric names.
func metricName(s string) string {
	return strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '_' {
			return r
		}
		return '_'
	}, strings.ToLower(s))
}

// reconcileFirewall applies the access chain when it changed, and once a
// minute anyway: a restart of nftables.service empties the chain.
func (n *Node) reconcileFirewall(s *api.Setup) error {
	ports, perr := wantedPorts(s, appsDir, appConfigRoot)
	added, aerr := wantedPorts(nil, packagesDir, appConfigRoot)
	perr = errors.Join(perr, aerr)
	rules := accessRules(append(ports, added...)) + dnsRules(added) + packageRules(packageNets())
	if rules == n.lastAccess && time.Since(n.lastAccessAt) < time.Minute {
		return perr
	}
	if err := run(rules, "nft", "-f", "-"); err != nil {
		return errors.Join(perr, err)
	}
	n.lastAccess, n.lastAccessAt = rules, time.Now()
	return perr
}
