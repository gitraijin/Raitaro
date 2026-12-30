package node

// Added apps: packages of other people (internal/pack, docs/apps.md), put on
// the machine with raitaro app add. Each runs in a network of its own that
// leads nowhere. What it was granted, raitarod offers on that network's
// gateway: bitcoind with a list of harmless calls, lnd with a macaroon the app
// never sees, Tor.

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httputil"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"raitaro/internal/api"
	"raitaro/internal/pack"
)

const packagesDir = dataDir + "/raitaro/packages"

// shippedDir holds packages that came with the image. Until somebody installs
// one it is only offered; then it is added like any other package.
const shippedDir = "/opt/raitaro/store"

func shipped(id string) (*pack.Package, error) {
	if !appIDRe.MatchString(id) {
		return nil, os.ErrNotExist
	}
	return pack.ReadDir(filepath.Join(shippedDir, id))
}

// newerVersion compares the numbers in two versions: 3.10.0 is newer than 3.9.1.
func newerVersion(a, b string) bool {
	parts := func(s string) (out []int) {
		for _, f := range strings.FieldsFunc(s, func(r rune) bool { return r < '0' || r > '9' }) {
			n, _ := strconv.Atoi(f)
			out = append(out, n)
		}
		return out
	}
	return slices.Compare(parts(a), parts(b)) > 0
}

// withShipped puts the packages of the image into the list of the added ones.
// An installed one keeps its version until the user takes the new one.
func withShipped(added, offered []api.App) []api.App {
	for _, s := range offered {
		s.Shipped = true
		i := slices.IndexFunc(added, func(a api.App) bool { return a.ID == s.ID })
		switch {
		case i < 0:
			added = append(added, s)
		case !added[i].Installed:
			added[i] = s
		default:
			added[i].Shipped = true
			if newerVersion(s.Version, added[i].Version) {
				added[i].Update = s.Version
			}
		}
	}
	return added
}

// addShipped puts the version of the image into the store of the node, in a
// cluster into that of every machine.
func (n *Node) addShipped(ctx context.Context, id, store string) error {
	p, err := storePackageOf(id, store)
	if err != nil {
		return err
	}
	if err := n.StoreAction(ctx, "origin", api.StoreRequest{App: id, ID: store}); err != nil {
		return err
	}
	_, err = n.addPackage(ctx, p.Tar())
	return err
}

// isPackage: an added app; one of the image wins over it.
func isPackage(id string) bool {
	if _, err := os.Stat(filepath.Join(appsDir, id, "app.yml")); err == nil {
		return false
	}
	_, err := os.Stat(filepath.Join(packagesDir, id, "app.yml"))
	return err == nil
}

func loadPackage(id string) (*pack.Package, error) {
	data, err := os.ReadFile(filepath.Join(packagesDir, id, "package.tar"))
	if err != nil {
		return nil, err
	}
	p, err := pack.Read(data)
	if err == nil && readGate(appConfigRoot, id) != "" {
		p.Front()
	}
	return p, err
}

// allInstalled are the installed apps, those of the image and the added ones.
func allInstalled() []string {
	return append(installedApps(appsDir, appConfigRoot), slices.DeleteFunc(installedApps(packagesDir, appConfigRoot),
		func(id string) bool { return !isPackage(id) })...)
}

// takenPorts: who uses which port, installed or not, so that two apps can
// always live side by side.
func takenPorts(dirs ...string) map[int]string {
	taken := map[int]string{3000: "ThunderHub", 32838: "NBXplorer", 5433: "Postgres", 9050: "Tor", 9736: "lnd", 3010: "Core Lightning", 28332: "bitcoind", 28333: "bitcoind", 41641: "Tailscale"}
	for p, what := range reserved {
		taken[p] = what
	}
	for _, dir := range dirs {
		entries, _ := os.ReadDir(dir)
		for _, e := range entries {
			if data, err := os.ReadFile(filepath.Join(dir, e.Name(), "app.yml")); err == nil {
				ports, _ := AppPorts(e.Name(), data)
				for _, p := range ports {
					taken[p.Port] = e.Name()
					if p.DNS {
						taken[53] = e.Name()
					}
					if p.SMB {
						taken[445] = e.Name()
					}
				}
			}
		}
	}
	return taken
}

// AddPackage puts an app of somebody else into the store of this node, or a
// new version of it. In a cluster every machine gets it.
func (n *Node) AddPackage(ctx context.Context, data []byte) (*api.PackageInfo, error) {
	p, err := pack.Read(data)
	if err != nil {
		return nil, err
	}
	if q, err := shipped(p.Manifest.ID); err == nil && q.Sum() != p.Sum() {
		return nil, fmt.Errorf("%s is an app of the image; choose another id", p.Manifest.ID)
	}
	// By hand: from now on no store changes it.
	if err := n.StoreAction(ctx, "origin", api.StoreRequest{App: p.Manifest.ID}); err != nil {
		return nil, err
	}
	return n.addPackage(ctx, data)
}

func (n *Node) addPackage(ctx context.Context, data []byte) (*api.PackageInfo, error) {
	if s := n.Setup(); s == nil || !dataReady() {
		return nil, errors.New("set up the node first")
	} else if s.Chain == "witness" {
		return nil, errors.New("a witness runs no apps; use one of the other machines")
	}
	p, err := storePackage(data)
	if err != nil {
		return nil, err
	}
	m := p.Manifest
	log.Printf("app %s: package %s added (%s)", m.ID, m.Version, p.Sum())
	if c := n.Cluster(); c != nil && c.Secrets != nil {
		if err := n.sharePackage(ctx, c, p); err != nil {
			return nil, err
		}
	} else if slices.Contains(allInstalled(), m.ID) {
		_, running := runningProjects(ctx)["raitaro-"+m.ID]
		if err := n.startApp(m.ID, "update", running); err != nil {
			return nil, err
		}
	}
	return &api.PackageInfo{ID: m.ID, Name: m.Name, Version: m.Version, Sum: p.Sum(), Needs: append([]string{}, m.Needs...)}, nil
}

func storePackage(data []byte) (*pack.Package, error) {
	p, err := pack.Read(data)
	if err != nil {
		return nil, err
	}
	id := p.Manifest.ID
	if _, err := os.Stat(filepath.Join(appsDir, id)); err == nil {
		return nil, fmt.Errorf("%s is an app of the image; choose another id", id)
	}
	taken := takenPorts(appsDir, packagesDir, shippedDir)
	for _, q := range p.Manifest.Ports {
		if who := taken[q.Port]; who != "" && who != id {
			return nil, fmt.Errorf("port %d belongs to %s", q.Port, who)
		}
		if who := taken[445]; q.SMB && who != "" && who != id {
			return nil, fmt.Errorf("port 445 leads to %s already", who)
		}
		if who := taken[53]; q.DNS && who != "" && who != id {
			return nil, fmt.Errorf("%s is the name server already", who)
		}
	}
	return p, writePackage(filepath.Join(packagesDir, id), p)
}

func writePackage(dir string, p *pack.Package) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	icon := p.Icon()
	if icon == nil {
		os.Remove(filepath.Join(dir, "icon.svg"))
	} else if _, err := WriteFile(filepath.Join(dir, "icon.svg"), icon, 0o600, os.Getuid(), os.Getgid()); err != nil {
		return err
	}
	if _, err := WriteFile(filepath.Join(dir, "package.tar"), p.Tar(), 0o600, os.Getuid(), os.Getgid()); err != nil {
		return err
	}
	_, err := WriteFile(filepath.Join(dir, "app.yml"), p.AppYML(), 0o600, os.Getuid(), os.Getgid())
	return err
}

// DropPackage takes an added app out of the store. Its data stays.
func (n *Node) DropPackage(ctx context.Context, id string) error {
	if !appIDRe.MatchString(id) || !isPackage(id) {
		return errors.New("no such added app")
	}
	list, err := n.Apps(ctx)
	if err != nil {
		return err
	}
	if i := slices.IndexFunc(list, func(a api.App) bool { return a.ID == id }); i >= 0 && (list[i].Installed || list[i].Job != nil && list[i].Job.Error == "") {
		return errors.New("the app is installed; remove it first")
	}
	if c := n.Cluster(); c != nil && c.Secrets != nil {
		for _, m := range c.Members {
			if m.data() && m.ID != c.Self {
				if err := callPeer(ctx, c, m, "DELETE", "/packages/"+id, nil, nil); err != nil {
					return err
				}
			}
		}
	}
	return os.RemoveAll(filepath.Join(packagesDir, id))
}

// PackageIcon is the picture of an added app.
func PackageIcon(id string) ([]byte, error) {
	if !appIDRe.MatchString(id) {
		return nil, os.ErrNotExist
	}
	if data, err := os.ReadFile(filepath.Join(shippedDir, id, "icon.svg")); err == nil {
		return data, nil
	}
	if data, err := os.ReadFile(filepath.Join(packagesDir, id, "icon.svg")); err == nil {
		return data, nil
	}
	if data := storeFile(id, "icon.svg"); data != nil {
		return data, nil
	}
	return nil, os.ErrNotExist
}

// packageNets: the installed added apps and the number of their network.
func packageNets() map[string]int {
	nets := map[string]int{}
	for _, id := range installedApps(packagesDir, appConfigRoot) {
		if net, err := strconv.Atoi(readEnv(filepath.Join(appConfigRoot, id, ".env"))["RAITARO_NET"]); err == nil && isPackage(id) {
			nets[id] = net
		}
	}
	return nets
}

// setupPackage is to an added app what setup.sh is to one of the image: its
// folders, its secret, its network number and the compose file.
func (n *Node) setupPackage(id string) error {
	p, err := loadPackage(id)
	if err != nil {
		return err
	}
	pw, err := secret("app-" + id)
	if err != nil {
		return err
	}
	n.netMu.Lock()
	defer n.netMu.Unlock()
	nets := packageNets()
	number, ok := nets[id]
	for !ok {
		ok = true
		for _, used := range nets {
			if used == number {
				number, ok = number+1, false
				break
			}
		}
	}
	if number > 250 {
		return errors.New("too many apps")
	}
	data := filepath.Join(dataDir, "apps", id)
	if err := os.MkdirAll(data, 0o700); err != nil {
		return err
	}
	for name, owner := range p.Folders() {
		dir := filepath.Join(data, name)
		if err := os.Mkdir(dir, 0o755); err == nil {
			err = errors.Join(os.Chmod(dir, 0o755), os.Chown(dir, owner[0], owner[1]))
			if err != nil {
				return err
			}
		} else if !errors.Is(err, os.ErrExist) {
			return err
		}
	}
	if p.Has("files") {
		if err := os.Mkdir(pack.FilesDir, 0o755); err == nil {
			if err := os.Chown(pack.FilesDir, pack.FilesUser, pack.FilesUser); err != nil {
				return err
			}
		} else if !errors.Is(err, os.ErrExist) {
			return err
		}
	}
	if p.Has("network") {
		if _, err := WriteFile(filepath.Join(data, pack.ResolvConf), []byte("nameserver "+pack.Gateway(number)+"\n"), 0o644, 0, 0); err != nil {
			return err
		}
	}
	name, _ := os.ReadFile(namePath(id))
	address, _ := setupAddress.Load().(string)
	host := cmpOr(strings.TrimSpace(string(name)), address)
	devices := readDevices(appConfigRoot, id)
	file, err := p.Compose(number, data, p.Values(number, n.Setup().Network, pw, host), passOn("", devices))
	if err != nil {
		return err
	}
	conf := filepath.Join(appConfigRoot, id)
	if err := os.MkdirAll(conf, 0o700); err != nil {
		return err
	}
	if _, err := WriteFile(conf+"/compose.json", file, 0o600, 0, 0); err != nil {
		return err
	}
	env := fmt.Sprintf("RAITARO_NET=%d\nRAITARO_SUM=%s\nRAITARO_DEVICES=%s\nRAITARO_GATE=%s\n", number, p.Sum(), devices, gateWord(appConfigRoot, id))
	if p.HTTPS() != nil {
		env += "RAITARO_HOST=" + host + "\n"
	}
	_, err = WriteFile(conf+"/.env", []byte(env), 0o600, 0, 0)
	return err
}

// installedSum names the version of an added app that is set up here.
func installedSum(id string) string {
	return readEnv(filepath.Join(appConfigRoot, id, ".env"))["RAITARO_SUM"]
}

// packageRules fill the chain appnet: from its own network an app reaches what
// it was granted on the gateway, and nothing else on this machine. Forwarding
// is closed for everybody (nftables.conf), so there is no way to the internet
// or the LAN either, except through the proxy of internet.go.
func packageRules(nets map[string]int) string {
	var b strings.Builder
	b.WriteString("add chain inet raitaro appnet\nflush chain inet raitaro appnet\n")
	for _, id := range sortedKeys(nets) {
		p, err := loadPackage(id)
		if err != nil {
			continue
		}
		for _, o := range offered(p) {
			fmt.Fprintf(&b, "add rule inet raitaro appnet iifname %q ip daddr %s tcp dport %d accept comment \"%s\"\n",
				pack.Bridge(nets[id]), pack.Gateway(nets[id]), o, id)
		}
		if p.Has("dns") || p.Has("network") {
			fmt.Fprintf(&b, "add rule inet raitaro appnet iifname %q ip daddr %s udp dport 53 accept comment \"%s\"\n", pack.Bridge(nets[id]), pack.Gateway(nets[id]), id)
		}
	}
	b.WriteString("add rule inet raitaro appnet drop\n")
	// "network": out into the home network and the internet, but not to the
	// tailnet, the other machines of the cluster or other apps.
	b.WriteString("add chain inet raitaro appout\nflush chain inet raitaro appout\nadd chain inet raitaro appnat { type nat hook postrouting priority srcnat; }\nflush chain inet raitaro appnat\n")
	closed := `{ "` + strings.Join(append(slices.Clone(tailnetIfaces), wgIface), `", "`) + `", "rta-*" }`
	for _, id := range sortedKeys(nets) {
		if p, err := loadPackage(id); err == nil && p.Has("network") {
			b.WriteString(networkRules(nets[id], closed))
		}
	}
	return b.String()
}

func networkRules(net int, closed string) string {
	bridge := pack.Bridge(net)
	return fmt.Sprintf(`add rule inet raitaro appnet iifname %[1]q ip daddr 224.0.0.251 udp dport 5353 accept
add rule inet raitaro appout iifname %[1]q oifname != %[2]s accept
add rule inet raitaro appout oifname %[1]q ct state established,related accept
add rule inet raitaro appnat ip saddr 10.213.%[3]d.0/24 oifname != %[2]s masquerade
`, bridge, closed, net)
}

func sortedKeys[V any](m map[string]V) []string {
	var keys []string
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}

func offered(p *pack.Package) []int {
	var ports []int
	for _, o := range []struct {
		need string
		port int
	}{{"bitcoind", 8332}, {"lnd", 8080}, {"electrum", 50001}, {"tor", 9050}, {"internet", pack.ProxyPort}, {"dns", 53}} {
		if p.Has(o.need) || o.port == 53 && p.Has("network") {
			ports = append(ports, o.port)
		}
	}
	return ports
}

// offer is what raitarod serves on the gateway of one app's network.
type offer struct {
	key   string
	close func()
}

// releaseFront lets go of the port of an app that lost its gate, before Docker takes it.
func (n *Node) releaseFront(id string) {
	n.offersMu.Lock()
	defer n.offersMu.Unlock()
	if o := n.offers[id]; o != nil && gateWord(appConfigRoot, id) == "" && strings.HasSuffix(o.key, " on") {
		o.close()
		delete(n.offers, id) // the next round serves the rest again
	}
}

func (n *Node) reconcileOffers(ctx context.Context) error {
	n.offersMu.Lock()
	defer n.offersMu.Unlock()
	if n.offers == nil {
		n.offers = map[string]*offer{}
	}
	nets := packageNets()
	for id, o := range n.offers {
		if _, ok := nets[id]; !ok {
			o.close()
			delete(n.offers, id)
		}
	}
	var errs []error
	for id, number := range nets {
		key := fmt.Sprintf("%d %s %s", number, installedSum(id), gateWord(appConfigRoot, id))
		if o := n.offers[id]; o != nil {
			if o.key == key {
				continue
			}
			o.close()
			delete(n.offers, id)
		}
		p, err := loadPackage(id)
		if err != nil {
			errs = append(errs, fmt.Errorf("app %s: %w", id, err))
			continue
		}
		stop, err := n.serveOffers(ctx, p, number)
		if err != nil {
			errs = append(errs, fmt.Errorf("app %s: %w", id, err))
			continue
		}
		n.offers[id] = &offer{key, stop}
	}
	return errors.Join(errs...)
}

func (n *Node) serveOffers(ctx context.Context, p *pack.Package, number int) (func(), error) {
	ctx, cancel := context.WithCancel(ctx)
	// The address exists once Docker made the network; listen before that.
	lc := net.ListenConfig{Control: func(_, _ string, c syscall.RawConn) error {
		var err error
		c.Control(func(fd uintptr) { err = unix.SetsockoptInt(int(fd), unix.SOL_IP, unix.IP_FREEBIND, 1) })
		return err
	}}
	front, err := n.serveAppTLS(ctx, p, number)
	if err != nil {
		cancel()
		return nil, err
	}
	if p.Has("network") {
		go carryMDNS(ctx, number)
	}
	for _, port := range offered(p) {
		l, err := lc.Listen(ctx, "tcp4", net.JoinHostPort(pack.Gateway(number), strconv.Itoa(port)))
		if err != nil {
			cancel()
			return nil, err
		}
		context.AfterFunc(ctx, func() { l.Close() })
		switch port {
		case 8332:
			go serveHTTP(ctx, l, http.HandlerFunc(offerBitcoin))
		case 8080:
			name := "readonly"
			if p.Has("lnd:invoice") {
				name = "invoice"
			}
			go serveHTTP(ctx, l, offerLnd(func() (string, error) {
				data, err := os.ReadFile(macaroonDir(n.Setup().Network) + "/" + name + ".macaroon")
				return hex.EncodeToString(data), err
			}, "https://127.0.0.1:8080"))
		case 9050:
			go forwardTCP(l, "tcp", "127.0.0.1:9050")
		case 50001:
			go forwardTCP(l, "tcp", "127.0.0.1:50001") // nobody there without Fulcrum
		case 53:
			u, err := lc.ListenPacket(ctx, "udp4", net.JoinHostPort(pack.Gateway(number), "53"))
			if err != nil {
				cancel()
				return nil, err
			}
			context.AfterFunc(ctx, func() { u.Close() })
			up := &resolver{}
			up.init()
			go up.serveTCP(l)
			go up.serveUDP(u)
		case pack.ProxyPort:
			go serveHTTP(ctx, l, offerInternet(ctx, func() []string { return readAllow(appConfigRoot, p.Manifest.ID) }))
		}
	}
	return func() { front(); cancel() }, nil
}

func serveHTTP(ctx context.Context, l net.Listener, h http.Handler) {
	s := &http.Server{Handler: h, ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 2 * time.Minute}
	defer context.AfterFunc(ctx, func() { s.Close() })()
	s.Serve(l)
}

func forwardTCP(l net.Listener, network, to string) {
	for {
		in, err := l.Accept()
		if err != nil {
			return
		}
		go func() {
			defer in.Close()
			out, err := net.DialTimeout(network, to, 10*time.Second)
			if err != nil {
				return
			}
			defer out.Close()
			go func() { io.Copy(out, in); out.(interface{ CloseWrite() error }).CloseWrite() }()
			io.Copy(in, out)
		}()
	}
}

// bitcoinCalls are what an added app may ask bitcoind: reading the chain and
// the mempool, sending a transaction, mining. No wallet, no peers, no settings.
var bitcoinCalls = strings.Fields(`decoderawtransaction decodescript estimatesmartfee getbestblockhash getblock
	getblockchaininfo getblockcount getblockfilter getblockhash getblockheader getblockstats getblocktemplate
	getchaintips getchaintxstats getconnectioncount getdifficulty getindexinfo getmempoolancestors
	getmempooldescendants getmempoolentry getmempoolinfo getmininginfo getnetworkhashps getnetworkinfo
	getrawmempool getrawtransaction gettxout gettxoutproof sendrawtransaction submitblock submitpackage
	testmempoolaccept uptime validateaddress verifytxoutproof`)

type rpcCall struct {
	Version json.RawMessage `json:"jsonrpc,omitempty"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

// allowedCalls reads a call or a batch and writes it anew, so bitcoind sees
// exactly what was checked.
func allowedCalls(body []byte) ([]byte, error) {
	body = bytes.TrimSpace(body)
	one := !bytes.HasPrefix(body, []byte("["))
	if one {
		body = append(append([]byte("["), body...), ']')
	}
	var calls []rpcCall
	if err := json.Unmarshal(body, &calls); err != nil || len(calls) == 0 || one && len(calls) != 1 {
		return nil, errors.New("this is not a JSON-RPC call")
	}
	for _, c := range calls {
		if !slices.Contains(bitcoinCalls, c.Method) {
			return nil, fmt.Errorf("apps may not call %q", c.Method)
		}
	}
	if one {
		return json.Marshal(calls[0])
	}
	return json.Marshal(calls)
}

func offerBitcoin(w http.ResponseWriter, r *http.Request) {
	fail := func(status int, text string) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		json.NewEncoder(w).Encode(map[string]any{"result": nil, "id": nil, "error": map[string]any{"code": -32601, "message": text}})
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 16<<20))
	if err != nil {
		fail(http.StatusRequestEntityTooLarge, "too large")
		return
	}
	if body, err = allowedCalls(body); err != nil {
		fail(http.StatusForbidden, err.Error())
		return
	}
	password, err := secret("bitcoin-rpc")
	if err != nil {
		fail(http.StatusInternalServerError, "no password")
		return
	}
	req, err := http.NewRequestWithContext(r.Context(), "POST", "http://127.0.0.1:8332/", bytes.NewReader(body))
	if err != nil {
		fail(http.StatusInternalServerError, err.Error())
		return
	}
	req.SetBasicAuth("raitaro", password)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		fail(http.StatusBadGateway, "bitcoind is starting")
		return
	}
	defer res.Body.Close()
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(res.StatusCode)
	io.Copy(w, res.Body)
}

// offerLnd passes an app's calls to lnd's REST and adds the macaroon; the app
// itself never has one.
func offerLnd(macaroon func() (string, error), to string) http.Handler {
	return &httputil.ReverseProxy{
		Transport: lndTransport(),
		Rewrite: func(r *httputil.ProxyRequest) {
			r.Out.URL.Scheme, r.Out.URL.Host = "https", strings.TrimPrefix(to, "https://")
			r.Out.Host = ""
			for k := range r.Out.Header {
				if strings.HasPrefix(k, "Grpc-Metadata-") {
					r.Out.Header.Del(k)
				}
			}
			r.Out.Header.Del("Origin")
			if m, err := macaroon(); err == nil {
				r.Out.Header.Set("Grpc-Metadata-Macaroon", m)
			}
		},
		ErrorHandler: func(w http.ResponseWriter, _ *http.Request, _ error) {
			http.Error(w, `{"message":"lnd is not running here right now"}`, http.StatusBadGateway)
		},
		ErrorLog: log.New(io.Discard, "", 0),
	}
}

// lndTransport trusts exactly the certificate in lnd's folder, read anew for
// each connection: lnd renews it, and a cluster replaces it.
func lndTransport() *http.Transport {
	return &http.Transport{TLSClientConfig: &tls.Config{
		InsecureSkipVerify: true, // checked below
		VerifyConnection: func(s tls.ConnectionState) error {
			data, err := os.ReadFile(lndDir + "/tls.cert")
			if err != nil {
				return err
			}
			if b, _ := pem.Decode(data); b == nil || len(s.PeerCertificates) == 0 || !bytes.Equal(b.Bytes, s.PeerCertificates[0].Raw) {
				return errors.New("this is not lnd's certificate")
			}
			return nil
		},
	}, MaxIdleConnsPerHost: 4, IdleConnTimeout: 30 * time.Second}
}
