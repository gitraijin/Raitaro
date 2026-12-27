// Package pack reads the apps of other people. A package is three files:
// app.yml, compose.yml and, if it has one, icon.svg.
//
// Nothing in it runs as root on the node: no setup script, and compose.yml
// never reaches Docker. It is read strictly -- a key that is not listed here is
// an error -- and raitarod writes a compose file of its own from what it
// understood: own network without a way out, no privileges, images pinned by
// digest, folders only below the app's own data.
package pack

import (
	"archive/tar"
	"bytes"
	"cmp"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"go.yaml.in/yaml/v3"
)

const (
	maxFile     = 256 << 10
	MaxSize     = 1 << 20 // of a whole package
	maxServices = 8
)

var files = []string{"app.yml", "compose.yml", "icon.svg"}

// Grants are what an app may ask for in "needs". Whoever installs it sees them.
var Grants = []string{"bitcoind", "full", "lnd:readonly", "lnd:invoice", "electrum", "tor", "internet", "dns", "files", "network", "media", "gpu", "serial"}

// The ways an app can live in a cluster, see docs/apps.md.
var ClusterKinds = []string{"each", "one", "follow"}

type Port struct {
	Port   int      `yaml:"port"`
	Name   string   `yaml:"name"`
	Access []string `yaml:"access"`
	To     string   `yaml:"to"`    // service:port
	SMB    bool     `yaml:"smb"`   // a file server: the node's port 445 leads here
	DNS    bool     `yaml:"dns"`   // a name server: also over UDP, and the node's port 53 leads here
	HTTPS  bool     `yaml:"https"` // the app speaks HTTP, raitarod puts TLS in front of it
}

type Manifest struct {
	ID          string   `yaml:"id"`
	Name        string   `yaml:"name"`
	Version     string   `yaml:"version"`
	Description string   `yaml:"description"`
	Author      string   `yaml:"author"`
	Needs       []string `yaml:"needs"`
	Open        string   `yaml:"open"`
	Login       string   `yaml:"login"` // the user name; the password is RAITARO_SECRET
	Ports       []Port   `yaml:"ports"`
	Cluster     string   `yaml:"cluster"`
	Knows       []string `yaml:"knows"`     // with "media": the apps it calls by their id
	GateFree    []string `yaml:"gate_free"` // paths that stay open with a gate in front: what programs with a login of their own ask for
	Skip        []string `yaml:"skip"`      // folders a backup leaves out: they can be made again
}

type Package struct {
	Manifest Manifest
	compose  composeFile
	raw      map[string][]byte
}

var (
	idRe      = regexp.MustCompile(`^[a-z][a-z0-9-]{1,30}$`)
	serviceRe = regexp.MustCompile(`^[a-z][a-z0-9-]{0,30}$`)
	imageRe   = regexp.MustCompile(`^[a-z0-9][A-Za-z0-9._/:-]*@sha256:[0-9a-f]{64}$`)
	filesRe   = regexp.MustCompile(`^files:(/[^:]*?)(:ro)?$`)
	loginRe   = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,30}$`)
	folderRe  = regexp.MustCompile(`^\./([A-Za-z0-9][A-Za-z0-9_-]*):(/[^:]*?)(:ro)?$`)
	userRe    = regexp.MustCompile(`^\d{1,9}(:\d{1,9})?$`)
	memRe     = regexp.MustCompile(`^[1-9]\d{0,5}[mg]$`)
	portName  = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,30}$`)
	freeRe    = regexp.MustCompile(`^(/[A-Za-z0-9._~-]+)+/$`)
	openRe    = regexp.MustCompile(`^https?://\{host\}:(\d+)(/[A-Za-z0-9._~/-]*)?$`)
	varRe     = regexp.MustCompile(`\$\$|\$\{([A-Z_][A-Z0-9_]*)\}|\$`)
)

// Vars are the names compose.yml may use as ${NAME}.
var Vars = []string{"RAITARO_NETWORK", "RAITARO_BITCOIN_URL", "RAITARO_LND_URL", "RAITARO_ELECTRUM", "RAITARO_DNS", "RAITARO_TOR", "RAITARO_SECRET", "RAITARO_URL"}

type words []string // a string or a list

func (w *words) UnmarshalYAML(n *yaml.Node) error {
	if n.Kind == yaml.ScalarNode {
		*w = words{n.Value}
		return nil
	}
	return n.Decode((*[]string)(w))
}

// command keeps the difference: a string is split by compose, a list is not.
type command struct {
	text string
	list []string
}

func (c *command) UnmarshalYAML(n *yaml.Node) error {
	if n.Kind == yaml.ScalarNode {
		c.text = n.Value
		return nil
	}
	return n.Decode(&c.list)
}

type environment map[string]string

func (e *environment) UnmarshalYAML(n *yaml.Node) error {
	*e = environment{}
	if n.Kind == yaml.SequenceNode {
		var list []string
		if err := n.Decode(&list); err != nil {
			return err
		}
		for _, l := range list {
			k, v, ok := strings.Cut(l, "=")
			if !ok {
				return fmt.Errorf("line %d: environment %q has no value", n.Line, l)
			}
			(*e)[k] = v
		}
		return nil
	}
	return n.Decode((*map[string]string)(e))
}

type depends map[string]string // service -> condition

func (d *depends) UnmarshalYAML(n *yaml.Node) error {
	*d = depends{}
	if n.Kind == yaml.SequenceNode {
		var list []string
		if err := n.Decode(&list); err != nil {
			return err
		}
		for _, s := range list {
			(*d)[s] = "service_started"
		}
		return nil
	}
	var m map[string]struct {
		Condition string `yaml:"condition"`
	}
	if err := n.Decode(&m); err != nil {
		return err
	}
	for s, c := range m {
		(*d)[s] = c.Condition
	}
	return nil
}

type health struct {
	Test        command `yaml:"test"`
	Interval    string  `yaml:"interval"`
	Timeout     string  `yaml:"timeout"`
	StartPeriod string  `yaml:"start_period"`
	Retries     int     `yaml:"retries"`
}

type service struct {
	Image       string      `yaml:"image"`
	ImageAMD    string      `yaml:"image_amd"` // instead of image, when it gets a card of AMD
	Command     command     `yaml:"command"`
	Entrypoint  command     `yaml:"entrypoint"`
	Environment environment `yaml:"environment"`
	Volumes     []string    `yaml:"volumes"`
	Tmpfs       words       `yaml:"tmpfs"`
	User        string      `yaml:"user"`
	WorkingDir  string      `yaml:"working_dir"`
	DependsOn   depends     `yaml:"depends_on"`
	Healthcheck *health     `yaml:"healthcheck"`
	MemLimit    string      `yaml:"mem_limit"`
	ShmSize     string      `yaml:"shm_size"`
	ReadOnly    bool        `yaml:"read_only"`
	StopGrace   string      `yaml:"stop_grace_period"`
	Restart     string      `yaml:"restart"` // read, but it is always unless-stopped
}

type composeFile struct {
	Name     string             `yaml:"name"` // read, but it is always raitaro-<id>
	Services map[string]service `yaml:"services"`
}

func strict(name string, data []byte, out any) error {
	d := yaml.NewDecoder(bytes.NewReader(data))
	d.KnownFields(true)
	if err := d.Decode(out); err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	if err := d.Decode(new(any)); err != io.EOF {
		return fmt.Errorf("%s: only one document, please", name)
	}
	return nil
}

// New checks the files of a package.
func New(raw map[string][]byte) (*Package, error) {
	p := &Package{raw: raw}
	for _, name := range files[:2] {
		if len(raw[name]) == 0 {
			return nil, fmt.Errorf("%s is missing", name)
		}
	}
	if err := strict("app.yml", raw["app.yml"], &p.Manifest); err != nil {
		return nil, err
	}
	if err := strict("compose.yml", raw["compose.yml"], &p.compose); err != nil {
		return nil, err
	}
	if icon := raw["icon.svg"]; icon != nil && !bytes.Contains(icon, []byte("<svg")) {
		return nil, errors.New("icon.svg is not an SVG picture")
	}
	if err := p.checkCompose(); err != nil {
		return nil, fmt.Errorf("compose.yml: %w", err)
	}
	if err := p.checkManifest(); err != nil {
		return nil, fmt.Errorf("app.yml: %w", err)
	}
	// Every ${NAME} has to be one the node fills in.
	if _, err := p.Compose(0, "/data", p.Values(0, "x", "x", "x"), Devices{}); err != nil {
		return nil, fmt.Errorf("compose.yml: %w", err)
	}
	return p, nil
}

func (p *Package) checkManifest() error {
	m := &p.Manifest
	if !idRe.MatchString(m.ID) {
		return errors.New("id: 2 to 31 of a-z, 0-9 and -, a letter first")
	}
	for _, f := range [][2]string{{"name", m.Name}, {"version", m.Version}, {"description", m.Description}, {"author", m.Author}} {
		if f[1] == "" && f[0] != "author" {
			return fmt.Errorf("%s is missing", f[0])
		}
		// The rest of raitarod reads app.yml line by line, up to a " #".
		if len(f[1]) > 400 || strings.Contains(f[1], " #") || strings.ContainsFunc(f[1], func(r rune) bool { return r < ' ' || r == 0x7f }) {
			return fmt.Errorf("%s: one line of at most 400 characters, without \" #\"", f[0])
		}
	}
	for _, n := range m.Needs {
		if !slices.Contains(Grants, n) {
			return fmt.Errorf("needs %q: an app can ask for %s", n, strings.Join(Grants, ", "))
		}
	}
	if len(m.Knows) > 0 && !p.Has("media") {
		return errors.New("knows: \"needs\" has to ask for media")
	}
	for _, k := range m.Knows {
		if !idRe.MatchString(k) || k == m.ID || p.compose.Services[k].Image != "" {
			return fmt.Errorf("knows %q: the id of another app, and no service of this one", k)
		}
	}
	if p.Has("internet") && p.Has("network") {
		return errors.New("needs: network has the internet in it")
	}
	if slices.Contains(m.Needs, "lnd:readonly") && slices.Contains(m.Needs, "lnd:invoice") {
		return errors.New("needs: either lnd:readonly or lnd:invoice")
	}
	if m.Login != "" && !loginRe.MatchString(m.Login) {
		return errors.New("login: the name to sign in with, of a-z, 0-9, _ and -")
	}
	if m.Cluster == "" {
		m.Cluster = "one"
	}
	if !slices.Contains(ClusterKinds, m.Cluster) {
		return fmt.Errorf("cluster %q: one of %s", m.Cluster, strings.Join(ClusterKinds, ", "))
	}
	for _, f := range m.Skip {
		if _, ok := p.Folders()[f]; !ok {
			return fmt.Errorf("skip: %q is no folder of compose.yml", f)
		}
	}
	for _, f := range m.GateFree {
		if !freeRe.MatchString(f) || strings.Contains(f, "..") {
			return fmt.Errorf("gate_free %q: a path like /api/", f)
		}
	}
	seen := map[int]bool{}
	for _, q := range m.Ports {
		service, inner, _ := strings.Cut(q.To, ":")
		n, err := strconv.Atoi(inner)
		if _, ok := p.compose.Services[service]; !ok || err != nil || n < 1 || n > 65535 {
			return fmt.Errorf("port %d: \"to\" names a service of compose.yml and its port, like web:3000", q.Port)
		}
		if q.Port < 1024 || q.Port > 65535 || seen[q.Port] {
			return fmt.Errorf("port %d: 1024 to 65535, each once", q.Port)
		}
		if seen[q.Port] = true; q.DNS {
			if seen[53] {
				return errors.New("ports: only one can be the name server")
			}
			seen[53] = true
		}
		if q.SMB {
			if seen[445] || q.DNS || q.HTTPS {
				return errors.New("ports: only one can be the file server, and nothing else")
			}
			seen[445] = true
		}
		if _, ok := p.Folders()["tls"]; ok && q.HTTPS {
			return errors.New("the folder ./tls is for the certificate of the https port")
		}
		if q.HTTPS && (q.DNS || p.HTTPS() != nil && p.HTTPS().Port != q.Port) {
			return errors.New("ports: one can be https")
		}
		if !portName.MatchString(q.Name) {
			return fmt.Errorf("port %d: it needs a name of a-z, 0-9 and -", q.Port)
		}
		if len(q.Access) == 0 {
			return fmt.Errorf("port %d: access is lan, tailnet or both", q.Port)
		}
		for _, z := range q.Access {
			if z != "lan" && z != "tailnet" {
				return fmt.Errorf("port %d: access is lan, tailnet or both", q.Port)
			}
		}
	}
	if m.Open != "" {
		o := openRe.FindStringSubmatch(m.Open)
		if o == nil {
			return errors.New("open: like http://{host}:3000/")
		}
		if n, _ := strconv.Atoi(o[1]); !seen[n] {
			return fmt.Errorf("open: port %s is not one of the ports", o[1])
		} else if h := p.HTTPS(); (h != nil && h.Port == n) != strings.HasPrefix(m.Open, "https:") {
			return errors.New("open: https:// for the port with https: true, else http://")
		}
	}
	return nil
}

func (p *Package) checkCompose() error {
	if n := len(p.compose.Services); n == 0 || n > maxServices {
		return fmt.Errorf("1 to %d services", maxServices)
	}
	for name, s := range p.compose.Services {
		fail := func(format string, a ...any) error { return fmt.Errorf("service "+name+": "+format, a...) }
		switch {
		case !serviceRe.MatchString(name):
			return fail("a name of a-z, 0-9 and -, a letter first")
		case !imageRe.MatchString(s.Image), s.ImageAMD != "" && !imageRe.MatchString(s.ImageAMD):
			return fail("image: pinned by its digest, like name:1.2@sha256:...")
		case s.User != "" && !userRe.MatchString(s.User):
			return fail("user: numbers, like 1000:1000")
		case s.MemLimit != "" && !memRe.MatchString(s.MemLimit), s.ShmSize != "" && !memRe.MatchString(s.ShmSize):
			return fail("mem_limit, shm_size: like 512m or 2g")
		}
		for _, v := range s.Volumes {
			if f := filesRe.FindStringSubmatch(v); f != nil && path.Clean(f[1]) == f[1] && f[1] != "/" {
				if !p.Has("files") {
					return fail("volume %q: \"needs\" has to ask for files", v)
				}
				continue
			}
			m := folderRe.FindStringSubmatch(v)
			if m == nil || path.Clean(m[2]) != m[2] || m[2] == "/" {
				return fail("volume %q: only folders of the app itself, like ./data:/var/lib/app", v)
			}
		}
		for _, t := range s.Tmpfs {
			if !path.IsAbs(t) || path.Clean(t) != t || t == "/" || strings.Contains(t, ":") {
				return fail("tmpfs %q: a path in the container", t)
			}
		}
		for k := range s.Environment {
			if k == "" || strings.ContainsAny(k, "=$ \n") {
				return fail("environment: %q is not a name", k)
			}
		}
		for d, c := range s.DependsOn {
			if _, ok := p.compose.Services[d]; !ok || d == name {
				return fail("depends_on: there is no other service %q", d)
			}
			if !slices.Contains([]string{"service_started", "service_healthy", "service_completed_successfully"}, c) {
				return fail("depends_on: condition %q", c)
			}
		}
	}
	return nil
}

// Folders are the app's data folders and the user that owns each.
func (p *Package) Folders() map[string][2]int {
	out := map[string][2]int{}
	for _, name := range p.services() {
		s := p.compose.Services[name]
		u, g, _ := strings.Cut(s.User, ":")
		uid, _ := strconv.Atoi(u)
		gid, err := strconv.Atoi(g)
		if err != nil {
			gid = uid
		}
		for _, v := range s.Volumes {
			m := folderRe.FindStringSubmatch(v)
			if m == nil {
				continue // the shared files
			}
			f := m[1]
			if _, ok := out[f]; !ok || uid != 0 {
				out[f] = [2]int{uid, gid}
			}
		}
	}
	return out
}

func yamlList(l []string) string {
	if len(l) == 0 {
		return ""
	}
	return "[" + strings.Join(l, ", ") + "]"
}

func (p *Package) services() []string {
	var names []string
	for n := range p.compose.Services {
		names = append(names, n)
	}
	slices.Sort(names)
	return names
}

// ProxyPort on the gateway is the way to the internet for an app that asked.
const ProxyPort = 3128

// FilesDir is the folder the apps that need "files" share, owned by FilesUser.
const (
	FilesDir  = "/data/files"
	FilesUser = 1000
)

// ResolvConf in the app's folder tells an app with "network" whom to ask for names.
const ResolvConf = ".resolv.conf"

// Gateway is where the node itself answers in the app's network number net.
func Gateway(net int) string { return fmt.Sprintf("10.213.%d.1", net) }

// Bridge is the interface of that network, as the firewall knows it.
func Bridge(net int) string { return fmt.Sprintf("rta-%d", net) }

// The apps with "media" share one more network, which leads nowhere else. Its
// interface is called like those of the apps, so the same rules of the firewall
// close it off from the node.
const (
	MediaNet    = "raitaro-media"
	MediaBridge = "rta-media"
	MediaSubnet = "10.214.0.0/16"
)

// MediaAddr is the address of an app in it. It follows from the id, so an app
// knows where another one will be before that is installed.
func MediaAddr(id string) string {
	h := sha256.Sum256([]byte(id))
	return fmt.Sprintf("10.214.%d.%d", 1+h[0]%250, 1+h[1]%250)
}

// face is the service behind the app's first port, the one others may call.
func (p *Package) face() string {
	if len(p.Manifest.Ports) == 0 {
		return ""
	}
	name, _, _ := strings.Cut(p.Manifest.Ports[0].To, ":")
	return name
}

// Has tells whether the app was granted this; "lnd" stands for either kind.
func (p *Package) Has(need string) bool {
	return slices.ContainsFunc(p.Manifest.Needs, func(n string) bool { return n == need || strings.HasPrefix(n, need+":") })
}

// HTTPS is the port raitarod puts TLS in front of, nil if there is none.
func (p *Package) HTTPS() *Port {
	for i := range p.Manifest.Ports {
		if p.Manifest.Ports[i].HTTPS {
			return &p.Manifest.Ports[i]
		}
	}
	return nil
}

// Front puts raitarod in front of the page of the app, for the gate. The app then
// answers with https, as raitarod's cookie wants it.
func (p *Package) Front() bool {
	m := openRe.FindStringSubmatch(p.Manifest.Open)
	if m == nil {
		return false
	}
	for i := range p.Manifest.Ports {
		if q := &p.Manifest.Ports[i]; strconv.Itoa(q.Port) == m[1] {
			if p.HTTPS() != nil {
				return q.HTTPS
			}
			if _, ok := p.Folders()["tls"]; ok || q.DNS || q.SMB {
				return false
			}
			q.HTTPS = true
			return true
		}
	}
	return false
}

// Address is where a "service:port" answers in the network number net.
func (p *Package) Address(net int, to string) string {
	name, port, _ := strings.Cut(to, ":")
	return fmt.Sprintf("10.213.%d.%d:%s", net, 10+slices.Index(p.services(), name), port)
}

// Devices are what a machine passes on to an app that asked for gpu or serial.
type Devices struct {
	Paths  []string          // of /dev, the same inside
	Groups []int             // they belong to; the user in the container joins them
	Files  map[string]string // the driver's libraries: path in the container -> here
	AMD    bool
}

// URL is the address of the app with https: the name somebody gave it, else the
// address of the node.
func (p *Package) URL(host string) string {
	if h := p.HTTPS(); h != nil && (host == "" || net.ParseIP(host) != nil) {
		return "https://" + net.JoinHostPort(cmp.Or(host, "localhost"), strconv.Itoa(h.Port))
	}
	return "https://" + host
}

// Values are what stands behind the variables of compose.yml. What the app
// did not ask for in "needs" is not there.
func (p *Package) Values(net int, network, secret, host string) map[string]string {
	v := map[string]string{"RAITARO_NETWORK": network, "RAITARO_SECRET": secret}
	if p.HTTPS() != nil {
		v["RAITARO_URL"] = p.URL(host)
	}
	if p.Has("bitcoind") {
		v["RAITARO_BITCOIN_URL"] = "http://" + Gateway(net) + ":8332/"
	}
	if p.Has("lnd") {
		v["RAITARO_LND_URL"] = "http://" + Gateway(net) + ":8080"
	}
	if p.Has("electrum") {
		v["RAITARO_ELECTRUM"] = Gateway(net) + ":50001"
	}
	if p.Has("dns") {
		v["RAITARO_DNS"] = Gateway(net)
	}
	if p.Has("tor") {
		v["RAITARO_TOR"] = Gateway(net) + ":9050"
	}
	return v
}

// Compose writes the file Docker gets (JSON is YAML). data is the app's
// folder, vars the values behind ${...}.
func (p *Package) Compose(net int, data string, vars map[string]string, dev Devices) ([]byte, error) {
	type m = map[string]any
	var bad error
	// text fills in the variables and makes the rest literal: compose must
	// not find a variable in it again.
	text := func(s string) string {
		s = varRe.ReplaceAllStringFunc(s, func(v string) string {
			if v == "$$" {
				return "$"
			}
			val, ok := vars[strings.Trim(v, "${}")]
			if !ok || v == "$" {
				bad = fmt.Errorf("%q: ${...} is one of %s, if \"needs\" asks for it, and a plain $ is written $$", s, strings.Join(Vars, ", "))
			}
			return val
		})
		return strings.ReplaceAll(s, "$", "$$")
	}
	list := func(in []string) []string {
		var out []string
		for _, s := range in {
			out = append(out, text(s))
		}
		return out
	}
	cmd := func(o m, key string, c command) {
		switch {
		case c.list != nil:
			o[key] = list(c.list)
		case c.text != "":
			o[key] = text(c.text)
		}
	}
	str := func(o m, key, v string) {
		if v != "" {
			o[key] = text(v)
		}
	}
	names, services := p.services(), m{}
	addr := func(i int) string { return fmt.Sprintf("10.213.%d.%d", net, 10+i) }
	for i, name := range names {
		s := p.compose.Services[name]
		hosts := []string{} // Docker's name service needs iptables, which the node does without
		for j, other := range names {
			hosts = append(hosts, other+":"+addr(j))
		}
		networks, peers := m{"default": m{"ipv4_address": addr(i)}}, names
		if p.Has("media") && name == p.face() {
			networks["media"] = m{"ipv4_address": MediaAddr(p.Manifest.ID)}
			peers = slices.Concat(names, p.Manifest.Knows)
			for _, k := range p.Manifest.Knows {
				hosts = append(hosts, k+":"+MediaAddr(k))
			}
		}
		env := m{}
		if p.Has("internet") {
			// The only way out is raitarod's proxy, which knows no way into the
			// LAN. Programs look for either spelling.
			proxy, direct := fmt.Sprintf("http://%s:%d", Gateway(net), ProxyPort), "localhost,127.0.0.1,0.0.0.0,"+strings.Join(peers, ",")
			for _, k := range []string{"HTTP_PROXY", "HTTPS_PROXY", "http_proxy", "https_proxy"} {
				env[k] = proxy
			}
			env["NO_PROXY"], env["no_proxy"] = direct, direct
			env["NODE_USE_ENV_PROXY"] = "1"
		}
		for k, v := range s.Environment {
			env[k] = text(v)
		}
		o := m{
			"image": s.Image, "restart": "unless-stopped", "environment": env, "extra_hosts": hosts,
			"networks":     networks,
			"cap_drop":     []string{"ALL"},
			"cap_add":      []string{"CHOWN", "DAC_OVERRIDE", "FOWNER", "SETGID", "SETUID", "KILL", "NET_BIND_SERVICE"},
			"security_opt": []string{"no-new-privileges:true"},
			"pids_limit":   1024, "mem_limit": "1g", "read_only": s.ReadOnly,
		}
		if dev.AMD && s.ImageAMD != "" {
			o["image"] = s.ImageAMD
		}
		if len(dev.Paths) > 0 {
			var list, groups []string
			for _, d := range dev.Paths {
				list = append(list, d+":"+d)
			}
			for _, g := range dev.Groups {
				groups = append(groups, strconv.Itoa(g))
			}
			o["devices"], o["group_add"] = list, groups
		}
		cmd(o, "command", s.Command)
		cmd(o, "entrypoint", s.Entrypoint)
		str(o, "user", s.User)
		str(o, "working_dir", s.WorkingDir)
		str(o, "mem_limit", s.MemLimit)
		str(o, "shm_size", s.ShmSize)
		str(o, "stop_grace_period", s.StopGrace)
		if len(s.Tmpfs) > 0 {
			o["tmpfs"] = list(s.Tmpfs)
		}
		var volumes, ports []m
		for _, v := range s.Volumes {
			f := folderRe.FindStringSubmatch(v)
			if g := filesRe.FindStringSubmatch(v); g != nil {
				volumes = append(volumes, m{"type": "bind", "source": FilesDir, "target": text(g[1]), "read_only": g[2] != "",
					"bind": m{"create_host_path": false}})
				continue
			}
			volumes = append(volumes, m{"type": "bind", "source": filepath.Join(data, f[1]), "target": text(f[2]), "read_only": f[3] != "",
				"bind": m{"create_host_path": false}})
		}
		for _, to := range slices.Sorted(maps.Keys(dev.Files)) {
			volumes = append(volumes, m{"type": "bind", "source": dev.Files[to], "target": to, "read_only": true, "bind": m{"create_host_path": false}})
		}
		if p.Has("network") {
			// Docker's own name service needs iptables, see above.
			volumes = append(volumes, m{"type": "bind", "source": filepath.Join(data, ResolvConf), "target": "/etc/resolv.conf", "read_only": true, "bind": m{"create_host_path": false}})
		}
		if volumes != nil {
			o["volumes"] = volumes
		}
		for _, q := range p.Manifest.Ports {
			if to, inner, _ := strings.Cut(q.To, ":"); to == name && !q.HTTPS {
				n, _ := strconv.Atoi(inner)
				ports = append(ports, m{"target": n, "published": strconv.Itoa(q.Port), "host_ip": "0.0.0.0", "protocol": "tcp"})
				if q.DNS {
					ports = append(ports, m{"target": n, "published": strconv.Itoa(q.Port), "host_ip": "0.0.0.0", "protocol": "udp"})
				}
			}
		}
		if ports != nil {
			o["ports"] = ports
		}
		if len(s.DependsOn) > 0 {
			d := m{}
			for k, c := range s.DependsOn {
				d[k] = m{"condition": c}
			}
			o["depends_on"] = d
		}
		if h := s.Healthcheck; h != nil {
			c := m{}
			cmd(c, "test", h.Test)
			str(c, "interval", h.Interval)
			str(c, "timeout", h.Timeout)
			str(c, "start_period", h.StartPeriod)
			if h.Retries > 0 {
				c["retries"] = h.Retries
			}
			o["healthcheck"] = c
		}
		services[name] = o
	}
	if bad != nil {
		return nil, bad
	}
	networks := m{"default": m{
		"driver": "bridge", "driver_opts": m{"com.docker.network.bridge.name": Bridge(net)},
		"ipam": m{"config": []m{{"subnet": fmt.Sprintf("10.213.%d.0/24", net), "gateway": Gateway(net)}}},
	}}
	if p.Has("media") {
		networks["media"] = m{"external": true, "name": MediaNet}
	}
	return json.MarshalIndent(m{"name": "raitaro-" + p.Manifest.ID, "services": services, "networks": networks}, "", " ")
}

// AppYML is the manifest in the form the rest of raitarod reads, one value
// per line.
func (p *Package) AppYML() []byte {
	m := p.Manifest
	var b strings.Builder
	for _, f := range [][2]string{{"id", m.ID}, {"name", m.Name}, {"version", m.Version}, {"description", m.Description}, {"author", m.Author},
		{"needs", "[" + strings.Join(m.Needs, ", ") + "]"}, {"cluster", m.Cluster}, {"open", m.Open}, {"login", m.Login}, {"skip", yamlList(m.Skip)}} {
		if f[1] != "" {
			fmt.Fprintf(&b, "%s: %s\n", f[0], f[1])
		}
	}
	if h := p.HTTPS(); h != nil {
		fmt.Fprintf(&b, "named: RAITARO_HOST\nsni: %d ${RAITARO_HOST}\n", h.Port)
	}
	b.WriteString("ports:\n")
	for _, q := range m.Ports {
		lead := ""
		if q.SMB {
			lead = ", smb: true"
		}
		fmt.Fprintf(&b, "  - { port: %d, name: %s, access: [%s], to: %q%s }\n", q.Port, q.Name, strings.Join(q.Access, ", "), q.To, lead)
		if q.DNS {
			fmt.Fprintf(&b, "  - { port: %d, name: %s, access: [%s], proto: udp, dns: true }\n", q.Port, q.Name, strings.Join(q.Access, ", "))
		}
	}
	return []byte(b.String())
}

// Tar is the package as one file, the same bytes for the same content.
func (p *Package) Tar() []byte {
	var b bytes.Buffer
	w := tar.NewWriter(&b)
	for _, name := range files {
		if data := p.raw[name]; data != nil {
			w.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: int64(len(data)), Format: tar.FormatUSTAR})
			w.Write(data)
		}
	}
	w.Close()
	return b.Bytes()
}

// Sum names exactly this content.
func (p *Package) Sum() string {
	s := sha256.Sum256(p.Tar())
	return hex.EncodeToString(s[:])
}

func (p *Package) Icon() []byte { return p.raw["icon.svg"] }

// Read takes a package as a tar file, plain or gzipped, with the files at the
// top or in one folder.
func Read(data []byte) (*Package, error) {
	if len(data) > MaxSize {
		return nil, errors.New("a package has at most 1 MB")
	}
	var in io.Reader = bytes.NewReader(data)
	if bytes.HasPrefix(data, []byte{0x1f, 0x8b}) {
		z, err := gzip.NewReader(in)
		if err != nil {
			return nil, err
		}
		in = z
	}
	raw, dirs, t := map[string][]byte{}, map[string]bool{}, tar.NewReader(io.LimitReader(in, 4*MaxSize))
	for {
		h, err := t.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, errors.New("this is not a package (a tar file)")
		}
		if h.Typeflag != tar.TypeReg {
			continue
		}
		dir, name := path.Split(path.Clean(h.Name))
		if !slices.Contains(files, name) {
			continue
		}
		if dirs[dir] = true; len(dirs) > 1 || strings.Count(dir, "/") > 1 {
			return nil, errors.New("the files belong at the top of the package or in one folder")
		}
		if raw[name], err = readFile(name, t); err != nil {
			return nil, err
		}
	}
	return New(raw)
}

func ReadDir(dir string) (*Package, error) {
	raw := map[string][]byte{}
	for _, name := range files {
		f, err := os.Open(filepath.Join(dir, name))
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		raw[name], err = readFile(name, f)
		f.Close()
		if err != nil {
			return nil, err
		}
	}
	return New(raw)
}

func readFile(name string, r io.Reader) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(r, maxFile+1))
	if err == nil && len(data) > maxFile {
		err = fmt.Errorf("%s is larger than %d KB", name, maxFile>>10)
	}
	return data, err
}
