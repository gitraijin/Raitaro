package node

// Metrics for a Prometheus: raitarod writes the state of bitcoind, lnd, the
// Electrum server and the apps as a textfile that the monitoring app's
// node-exporter serves next to its own (--collector.textfile.directory).
// The names are those of the earlier raitaro-metrics script, so dashboards
// and alerts built for it keep working.

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"raitaro/internal/api"
)

const metricsDir = "/run/raitaro-metrics"

// metrics collects samples in the text format, HELP and TYPE once per name.
type metrics struct {
	b    strings.Builder
	seen []string
}

func (m *metrics) gauge(name, help string, v float64, labels ...string) {
	m.sample(name, help, "gauge", v, labels...)
}

func (m *metrics) sample(name, help, typ string, v float64, labels ...string) {
	if !slices.Contains(m.seen, name) {
		m.seen = append(m.seen, name)
		fmt.Fprintf(&m.b, "# HELP %s %s\n# TYPE %s %s\n", name, help, name, typ)
	}
	l := ""
	if len(labels) > 0 {
		var kv []string
		for i := 0; i+1 < len(labels); i += 2 {
			kv = append(kv, fmt.Sprintf("%s=%q", labels[i], labels[i+1]))
		}
		l = "{" + strings.Join(kv, ",") + "}"
	}
	fmt.Fprintf(&m.b, "%s%s %s\n", name, l, strconv.FormatFloat(v, 'f', -1, 64))
}

func b2f(b bool) float64 {
	if b {
		return 1
	}
	return 0
}

// watchMetrics writes the textfile every 30 seconds.
func (n *Node) watchMetrics(ctx context.Context) {
	// raitarod's umask is 0077; node-exporter runs as its own user.
	os.MkdirAll(metricsDir, 0o755)
	os.Chmod(metricsDir, 0o755)
	for {
		if s := n.Setup(); s != nil && s.Chain != "witness" {
			c, cancel := context.WithTimeout(ctx, 25*time.Second)
			text := collectMetrics(c, s)
			cancel()
			if err := writeMetrics(filepath.Join(metricsDir, "raitaro.prom"), text); err != nil {
				log.Printf("metrics: %v", err)
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(30 * time.Second):
		}
	}
}

func writeMetrics(path, text string) error {
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, []byte(text), 0o644); err != nil {
		return err
	}
	os.Chmod(tmp, 0o644)
	return os.Rename(tmp, path)
}

func collectMetrics(ctx context.Context, s *api.Setup) string {
	m := &metrics{}
	bitcoinMetrics(ctx, m)
	if s.Lightning == "cln" {
		clnMetrics(ctx, m, s.Network)
	} else {
		lndMetrics(ctx, m, s.Network)
		wtclientMetrics(ctx, m)
	}
	electrumMetrics(ctx, m, s.Electrum)
	counterMetrics(m)
	containerMetrics(ctx, m)
	for _, id := range installedApps(appsDir, appConfigRoot) {
		appMetrics(ctx, m, id)
	}
	return m.b.String()
}

func bitcoinMetrics(ctx context.Context, m *metrics) {
	var bc struct {
		Blocks, Headers      int64
		BestBlockHash        string  `json:"bestblockhash"`
		VerificationProgress float64 `json:"verificationprogress"`
		InitialBlockDownload bool    `json:"initialblockdownload"`
		SizeOnDisk           int64   `json:"size_on_disk"`
	}
	var hdr struct{ Time int64 }
	var net struct {
		Connections   int `json:"connections"`
		ConnectionsIn int `json:"connections_in"`
	}
	var mp struct{ Size, Bytes int64 }
	err := bitcoinRPC(ctx, "getblockchaininfo", &bc)
	if err == nil {
		err = bitcoinRPC(ctx, "getblockheader", &hdr, bc.BestBlockHash)
	}
	if err == nil {
		err = bitcoinRPC(ctx, "getnetworkinfo", &net)
	}
	if err == nil {
		err = bitcoinRPC(ctx, "getmempoolinfo", &mp)
	}
	m.gauge("raitaro_bitcoind_up", "bitcoind answers RPC.", b2f(err == nil))
	if err != nil {
		return
	}
	m.gauge("raitaro_bitcoind_blocks", "Validated blocks.", float64(bc.Blocks))
	m.gauge("raitaro_bitcoind_headers", "Known headers.", float64(bc.Headers))
	m.gauge("raitaro_bitcoind_verification_progress", "Verification progress 0..1.", bc.VerificationProgress)
	m.gauge("raitaro_bitcoind_ibd", "1 during initial block download.", b2f(bc.InitialBlockDownload))
	m.gauge("raitaro_bitcoind_best_block_time_seconds", "Timestamp of the best block.", float64(hdr.Time))
	m.gauge("raitaro_bitcoind_size_on_disk_bytes", "Block data on disk.", float64(bc.SizeOnDisk))
	m.gauge("raitaro_bitcoind_peers", "Connected peers.", float64(net.Connections))
	m.gauge("raitaro_bitcoind_peers_in", "Inbound peers.", float64(net.ConnectionsIn))
	m.gauge("raitaro_bitcoind_mempool_tx", "Transactions in the mempool.", float64(mp.Size))
	m.gauge("raitaro_bitcoind_mempool_bytes", "Mempool size (vbytes).", float64(mp.Bytes))
}

func lndMetrics(ctx context.Context, m *metrics, network string) {
	mac := macaroonDir(network) + "/readonly.macaroon"
	var gi struct {
		Synced   bool  `json:"synced_to_chain"`
		Graph    bool  `json:"synced_to_graph"`
		Height   int64 `json:"block_height"`
		Peers    int64 `json:"num_peers"`
		Active   int64 `json:"num_active_channels"`
		Inactive int64 `json:"num_inactive_channels"`
		Pending  int64 `json:"num_pending_channels"`
	}
	type amount struct {
		Sat int64 `json:"sat,string"`
	}
	var cb struct {
		Local  amount `json:"local_balance"`
		Remote amount `json:"remote_balance"`
	}
	var wb struct {
		Confirmed   int64 `json:"confirmed_balance,string"`
		Unconfirmed int64 `json:"unconfirmed_balance,string"`
	}
	err := lndREST(ctx, "GET", "/v1/getinfo", mac, nil, &gi)
	if err == nil {
		err = lndREST(ctx, "GET", "/v1/balance/channels", mac, nil, &cb)
	}
	if err == nil {
		err = lndREST(ctx, "GET", "/v1/balance/blockchain", mac, nil, &wb)
	}
	m.gauge("raitaro_lnd_up", "lnd answers (wallet unlocked).", b2f(err == nil))
	if err != nil {
		return
	}
	m.gauge("raitaro_lnd_synced_to_chain", "lnd synced to the chain.", b2f(gi.Synced))
	m.gauge("raitaro_lnd_synced_to_graph", "lnd synced to the channel graph.", b2f(gi.Graph))
	m.gauge("raitaro_lnd_block_height", "lnd block height.", float64(gi.Height))
	m.gauge("raitaro_lnd_peers", "Connected Lightning peers.", float64(gi.Peers))
	for _, c := range []struct {
		state string
		n     int64
	}{{"active", gi.Active}, {"inactive", gi.Inactive}, {"pending", gi.Pending}} {
		m.gauge("raitaro_lnd_channels", "Channels by state.", float64(c.n), "state", c.state)
	}
	m.gauge("raitaro_lnd_channel_balance_sats", "Channel balance.", float64(cb.Local.Sat), "side", "local")
	m.gauge("raitaro_lnd_channel_balance_sats", "Channel balance.", float64(cb.Remote.Sat), "side", "remote")
	m.gauge("raitaro_lnd_wallet_balance_sats", "On-chain wallet balance.", float64(wb.Confirmed), "state", "confirmed")
	m.gauge("raitaro_lnd_wallet_balance_sats", "On-chain wallet balance.", float64(wb.Unconfirmed), "state", "unconfirmed")
}

// wtclientMetrics reads the watchtower client's state through the raitaro
// command -- lnd's REST API has no wtclient endpoints. A session that dies
// silently (a tower gone) must not go unnoticed; the WatchtowerNoSessions
// alert in Prometheus covers that. When the client does not answer, only
// raitaro_wtclient_up is reported and the other series go stale, so the
// alert stays quiet while LndDown says the real problem.
func wtclientMetrics(ctx context.Context, m *metrics) {
	towers, err := exec.CommandContext(ctx, "raitaro", "ln", "wtclient", "towers").Output()
	if err != nil {
		m.gauge("raitaro_wtclient_up", "The watchtower client answers.", 0)
		return
	}
	stats, err := exec.CommandContext(ctx, "raitaro", "ln", "wtclient", "stats").Output()
	if err != nil {
		m.gauge("raitaro_wtclient_up", "The watchtower client answers.", 0)
		return
	}
	wtclientSamples(m, towers, stats)
}

func wtclientSamples(m *metrics, towers, stats []byte) {
	var tw struct {
		Towers []struct {
			PubKey      string `json:"pubkey"`
			NumSessions int    `json:"num_sessions"`
		} `json:"towers"`
	}
	var st struct {
		Backups int `json:"num_backups"`
		Pending int `json:"num_pending_backups"`
		Failed  int `json:"num_failed_backups"`
	}
	if json.Unmarshal(towers, &tw) != nil || json.Unmarshal(stats, &st) != nil {
		m.gauge("raitaro_wtclient_up", "The watchtower client answers.", 0)
		return
	}
	m.gauge("raitaro_wtclient_up", "The watchtower client answers.", 1)
	m.gauge("raitaro_wtclient_towers_registered", "Registered watchtowers.", float64(len(tw.Towers)))
	total := 0
	for _, t := range tw.Towers {
		total += t.NumSessions
		m.gauge("raitaro_wtclient_tower_sessions", "Active sessions with a watchtower.", float64(t.NumSessions), "pubkey", t.PubKey)
	}
	m.gauge("raitaro_wtclient_sessions_active", "Active watchtower client sessions.", float64(total))
	m.sample("raitaro_wtclient_backups_total", "Channel states backed up successfully.", "counter", float64(st.Backups))
	m.sample("raitaro_wtclient_backups_failed_total", "Failed watchtower client backups.", "counter", float64(st.Failed))
	m.gauge("raitaro_wtclient_backups_pending", "Backups waiting for a session.", float64(st.Pending))
}

// electrumMetrics asks the node's own Electrum server for its height over
// the Electrum protocol on 50001, and counts the clients connected now.
func electrumMetrics(ctx context.Context, m *metrics, server string) {
	switch server {
	case "fulcrum", "electrs", "electrumx":
	default:
		return
	}
	pre := "raitaro_" + server
	height, err := electrumHeight(ctx, "127.0.0.1:50001")
	m.gauge(pre+"_up", "The Electrum server answers.", b2f(err == nil))
	if err == nil {
		m.gauge(pre+"_height", "The Electrum server's chain height.", float64(height))
	}
	m.gauge(pre+"_clients", "Open Electrum connections right now.", float64(establishedOn(50001, 50002)))
}

func electrumHeight(ctx context.Context, addr string) (int64, error) {
	var d net.Dialer
	c, err := d.DialContext(ctx, "tcp", addr)
	if err != nil {
		return 0, err
	}
	defer c.Close()
	c.SetDeadline(time.Now().Add(10 * time.Second))
	r := bufio.NewReader(c)
	var res struct {
		Result struct{ Height int64 }
		Error  any
	}
	for i, q := range []string{
		`{"jsonrpc":"2.0","id":0,"method":"server.version","params":["raitarod","1.4"]}`,
		`{"jsonrpc":"2.0","id":1,"method":"blockchain.headers.subscribe","params":[]}`,
	} {
		if _, err := c.Write([]byte(q + "\n")); err != nil {
			return 0, err
		}
		line, err := r.ReadBytes('\n')
		if err != nil {
			return 0, err
		}
		if i == 1 {
			if err := json.Unmarshal(line, &res); err != nil || res.Error != nil {
				return 0, fmt.Errorf("electrum: %s", strings.TrimSpace(string(line)))
			}
		}
	}
	return res.Result.Height, nil
}

// establishedOn counts established TCP connections whose local port is one
// of ports, from /proc/net/tcp and tcp6.
func establishedOn(ports ...int) int {
	n := 0
	for _, f := range []string{"/proc/net/tcp", "/proc/net/tcp6"} {
		data, err := os.ReadFile(f)
		if err == nil {
			n += countEstablished(string(data), ports)
		}
	}
	return n
}

func countEstablished(table string, ports []int) int {
	n := 0
	for _, line := range strings.Split(table, "\n")[1:] {
		f := strings.Fields(line)
		if len(f) < 4 || f[3] != "01" { // 01 = ESTABLISHED
			continue
		}
		i := strings.LastIndex(f[1], ":")
		p, err := strconv.ParseInt(f[1][i+1:], 16, 32)
		if err == nil && slices.Contains(ports, int(p)) {
			n++
		}
	}
	return n
}

// counterMetrics turns the firewall's connection counters (firewall.go)
// into raitaro_<app>_connections_total{via="tailnet|lan|onion"}.
func counterMetrics(m *metrics) {
	out, err := exec.Command("nft", "-j", "list", "counters", "table", "inet", "raitaro").Output()
	if err != nil {
		return
	}
	for _, c := range parseConnCounters(out) {
		m.sample("raitaro_"+c.app+"_connections_total", "New connections since the counter was made, by zone.",
			"counter", float64(c.packets), "via", c.via)
	}
}

type connCount struct {
	app, via string
	packets  int64
}

func parseConnCounters(js []byte) []connCount {
	var r struct {
		Nftables []struct {
			Counter *struct {
				Name    string
				Packets int64
			}
		}
	}
	if json.Unmarshal(js, &r) != nil {
		return nil
	}
	var cs []connCount
	for _, e := range r.Nftables {
		if e.Counter == nil {
			continue
		}
		rest, ok := strings.CutPrefix(e.Counter.Name, "conn_")
		i := strings.LastIndex(rest, "_")
		if !ok || i <= 0 {
			continue
		}
		via := rest[i+1:]
		if via == "tor" {
			via = "onion"
		}
		cs = append(cs, connCount{rest[:i], via, e.Counter.Packets})
	}
	return cs
}

// installedApps are the apps with an .env, as lightningFollowers sees them.
func installedApps(apps, conf string) []string {
	var ids []string
	entries, _ := os.ReadDir(apps)
	for _, e := range entries {
		if _, err := os.Stat(filepath.Join(conf, e.Name(), ".env")); e.IsDir() && err == nil {
			ids = append(ids, e.Name())
		}
	}
	return ids
}

// appMetric reads "metrics: <service> <script>" from an app.yml: the script,
// a file next to it, runs with sh inside the service's container and prints
// samples in the text format.
func appMetric(manifest []byte) (service, script string) {
	for _, line := range strings.Split(string(manifest), "\n") {
		if v, ok := strings.CutPrefix(line, "metrics:"); ok {
			if f := strings.Fields(v); len(f) == 2 {
				return f[0], f[1]
			}
		}
	}
	return "", ""
}

// appMetrics runs an app's metrics script in its running container; only
// samples named raitaro_<app>_... pass, so an app cannot pose as another.
func appMetrics(ctx context.Context, m *metrics, id string) {
	dir := filepath.Join(appsDir, id)
	manifest, err := os.ReadFile(filepath.Join(dir, "app.yml"))
	if err != nil {
		return
	}
	service, script := appMetric(manifest)
	if service == "" || strings.Contains(script, "/") {
		return
	}
	f, err := os.Open(filepath.Join(dir, script))
	if err != nil {
		return
	}
	defer f.Close()
	cmd := exec.CommandContext(ctx, "docker", "compose", "--env-file", filepath.Join(appConfigRoot, id, ".env"),
		"exec", "-T", service, "sh")
	cmd.Dir, cmd.Stdin = dir, f
	out, err := cmd.Output()
	if err != nil {
		return // not running, or the app has nothing to say now
	}
	for _, s := range appSamples(id, string(out)) {
		m.gauge(s.name, "From the app "+id+".", s.value, s.labels...)
	}
}

type appSample struct {
	name   string
	value  float64
	labels []string
}

var sampleRe = regexp.MustCompile(`^([a-z_][a-z0-9_]*)(?:\{([a-z_]+)="([A-Za-z0-9_.:-]*)"\})? (-?[0-9.eE+-]+)$`)

func appSamples(id, out string) []appSample {
	pre := "raitaro_" + metricName(id) + "_"
	var ss []appSample
	for _, line := range strings.Split(out, "\n") {
		mm := sampleRe.FindStringSubmatch(strings.TrimSpace(line))
		if mm == nil || !strings.HasPrefix(mm[1], pre) {
			continue
		}
		v, err := strconv.ParseFloat(mm[4], 64)
		if err != nil {
			continue
		}
		s := appSample{name: mm[1], value: v}
		if mm[2] != "" {
			s.labels = []string{mm[2], mm[3]}
		}
		ss = append(ss, s)
	}
	return ss
}

// containerMetrics: whether each app container runs and how often Docker
// restarted it, as docker_container_running{name} and
// docker_container_restarts{name} (the names the RaijinHub alerts use). A
// stopped app has no containers (compose down), so it raises nothing.
func containerMetrics(ctx context.Context, m *metrics) {
	ids, err := exec.CommandContext(ctx, "docker", "ps", "-aq").Output()
	if err != nil || len(strings.Fields(string(ids))) == 0 {
		return
	}
	out, err := exec.CommandContext(ctx, "docker", append([]string{"inspect", "--format",
		"{{.Name}} {{.State.Running}} {{.RestartCount}}"}, strings.Fields(string(ids))...)...).Output()
	if err != nil {
		return
	}
	for _, c := range parseContainers(string(out)) {
		m.gauge("docker_container_running", "1 if the container is running.", b2f(c.running), "name", c.name)
		m.gauge("docker_container_restarts", "Restart count reported by Docker.", float64(c.restarts), "name", c.name)
	}
}

type container struct {
	name     string
	running  bool
	restarts int64
}

func parseContainers(out string) []container {
	var cs []container
	for _, line := range strings.Split(out, "\n") {
		f := strings.Fields(line)
		if len(f) != 3 {
			continue
		}
		n, err := strconv.ParseInt(f[2], 10, 64)
		if err != nil {
			continue
		}
		cs = append(cs, container{strings.TrimPrefix(f[0], "/"), f[1] == "true", n})
	}
	return cs
}
