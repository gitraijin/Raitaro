package node

// New versions of Raitaro. Once a day the active machine asks through Tor what the
// newest one is and says which one it has and whether it is a cluster, nothing else:
// that is how RaijinHub knows how many nodes there are. Both can be turned off.
//
// An update goes from machine to machine (rollout.go).

import (
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"math/rand/v2"
	"net"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"raitaro/internal/api"
	"raitaro/internal/release"
)

const (
	releaseCert   = "/usr/lib/raitaro/release.crt" // of the key that signed this image
	releaseConf   = StateDir + "/private/release.json"
	releaseDir    = dataDir + "/raitaro/release"
	releasePort   = "7448"
	releaseSource = "https://raijinhub.com/raitaro/release/"
	checkEvery    = 24 * time.Hour
)

// releaseState belongs to the cluster, like the other settings.
type releaseState struct {
	NoCheck bool   `json:"no_check,omitempty"`
	NoCount bool   `json:"no_count,omitempty"`
	Source  string `json:"source,omitempty"` // instead of releaseSource; the signature must fit all the same
	Day     int64  `json:"day,omitempty"`    // of the last daily question
	Checked int64  `json:"checked,omitempty"`
	List    []byte `json:"list,omitempty"`
	Sig     []byte `json:"sig,omitempty"`
}

func readReleaseState() (s releaseState) {
	if data, err := os.ReadFile(releaseConf); err == nil {
		json.Unmarshal(data, &s)
	}
	return s
}

func (n *Node) changeRelease(f func(*releaseState) error) error {
	n.releaseMu.Lock()
	defer n.releaseMu.Unlock()
	s := readReleaseState()
	if err := f(&s); err != nil {
		return err
	}
	data, err := json.Marshal(s)
	if err != nil {
		return err
	}
	_, err = WriteFile(releaseConf, data, 0o600, 0, 0)
	return err
}

func readRelease(list, sig []byte) (*release.Release, error) {
	if len(list) == 0 {
		return nil, nil
	}
	key, err := release.Key(releaseCert)
	if err != nil {
		return nil, err
	}
	return release.Read(list, sig, key)
}

func (s releaseState) source() string { return cmpOr(s.Source, releaseSource) }

func checkSource(s string) error {
	u, err := url.Parse(s)
	if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.Scheme != "https" && u.Scheme != "http" || len(s) > 300 {
		return errors.New("the address must look like https://name")
	}
	return nil
}

// releaseClient goes through Tor, always: who runs a node is nobody's business. If
// Tor is down there is no answer. Only an address at home is asked directly.
func releaseClient(host string) *http.Client {
	t := &http.Transport{DisableKeepAlives: true, ResponseHeaderTimeout: 90 * time.Second}
	if ip := net.ParseIP(host); ip == nil || !ip.IsPrivate() && !ip.IsLoopback() {
		// Another user name is another way through the network.
		way := &url.URL{Scheme: "socks5", User: url.UserPassword("raitaro", randomHex(8)), Host: "127.0.0.1:9050"}
		t.Proxy = http.ProxyURL(way)
	}
	return &http.Client{Transport: t}
}

func releaseGet(ctx context.Context, source, name, query string, from int64) (*http.Response, error) {
	u, err := url.Parse(source)
	if err != nil {
		return nil, err
	}
	u.Path, u.RawQuery = path.Join("/", u.Path, name), query
	req, err := http.NewRequestWithContext(ctx, "GET", u.String(), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "raitaro")
	if from > 0 {
		req.Header.Set("Range", fmt.Sprintf("bytes=%d-", from))
	}
	res, err := releaseClient(u.Hostname()).Do(req)
	if err != nil {
		return nil, errors.New("the server for updates cannot be reached through Tor")
	}
	if res.StatusCode != http.StatusOK && !(from > 0 && res.StatusCode == http.StatusPartialContent) {
		res.Body.Close()
		return nil, errors.New("the server for updates has no answer")
	}
	return res, nil
}

// countQuery is all a node says about itself.
func countQuery(version string, cluster bool) string {
	c := "0"
	if cluster {
		c = "1"
	}
	return url.Values{"v": {version}, "c": {c}}.Encode()
}

// checkRelease asks for the newest version. daily: the question that is counted.
func (n *Node) checkRelease(ctx context.Context, daily bool) error {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Minute)
	defer cancel()
	s := readReleaseState()
	query := ""
	if daily && !s.NoCount {
		query = countQuery(n.Version, n.Cluster() != nil)
	}
	small := func(name, query string) ([]byte, error) {
		res, err := releaseGet(ctx, s.source(), name, query, 0)
		if err != nil {
			return nil, err
		}
		defer res.Body.Close()
		return io.ReadAll(io.LimitReader(res.Body, 1<<16))
	}
	list, err := small(release.File, query)
	if err != nil {
		return err
	}
	if daily { // it was counted, whatever comes now
		if err := n.changeRelease(func(s *releaseState) error { s.Day = time.Now().Unix(); return nil }); err != nil {
			return err
		}
	}
	sig, err := small(release.SigFile, "")
	if err != nil {
		return err
	}
	r, err := readRelease(list, sig)
	if err != nil {
		return err
	}
	if r == nil {
		return errors.New("the server for updates has no answer")
	}
	err = n.changeRelease(func(s *releaseState) error {
		if old, _ := readRelease(s.List, s.Sig); old != nil && r.Time < old.Time {
			return errors.New("the server for updates hands out an older version than before")
		}
		s.List, s.Sig, s.Checked = list, sig, time.Now().Unix()
		return nil
	})
	if err == nil {
		go n.SpreadFiles(context.WithoutCancel(ctx))
	}
	return err
}

// checkDaily runs in the active machine.
func (n *Node) checkDaily(ctx context.Context) {
	// Not at the moment of the start: a restart is nothing to tell.
	wait := time.Duration(2+rand.IntN(25)) * time.Minute
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
		wait = 5 * time.Minute
		s := readReleaseState()
		setup := n.Setup()
		if setup == nil || setup.Chain == "witness" || !n.leads() || s.NoCheck || setup.Network == "regtest" && s.Source == "" || time.Since(time.Unix(s.Day, 0)) < checkEvery {
			continue
		}
		if err := n.checkRelease(ctx, true); err != nil {
			log.Printf("looking for a new version: %v", err)
			wait = time.Hour
		}
	}
}

// --- the files --------------------------------------------------------------------

func releasePath(r *release.Release, p release.Part) string {
	return filepath.Join(releaseDir, r.Version, p.Name)
}

// haveRelease: a file gets its name only once its sum was right.
func haveRelease(r *release.Release) bool {
	return !slices.ContainsFunc(r.Files, func(p release.Part) bool {
		fi, err := os.Stat(releasePath(r, p))
		return err != nil || fi.Size() != p.Size
	})
}

// loadRelease gets the files from the first of the sources that has them. What is
// there already is kept: a broken connection goes on where it stopped.
func (n *Node) loadRelease(ctx context.Context, r *release.Release, sources []string) error {
	dir := filepath.Join(releaseDir, r.Version)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	n.loaded.Store(0)
	before := int64(0)
	for _, p := range r.Files {
		to := releasePath(r, p)
		if fi, err := os.Stat(to); err != nil || fi.Size() != p.Size {
			err := errors.New("nobody has the update")
			for _, s := range sources {
				if err = n.loadPart(ctx, s, p, to, before); err == nil {
					break
				}
			}
			if err != nil {
				return err
			}
		}
		before += p.Size
		n.loaded.Store(before)
	}
	return nil
}

func (n *Node) loadPart(ctx context.Context, source string, p release.Part, to string, before int64) error {
	part := to + ".part"
	f, err := os.OpenFile(part, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	at, err := f.Seek(0, io.SeekEnd)
	if err != nil {
		return err
	}
	if at > p.Size {
		at = 0
	}
	if free := freeSpace(); free > 0 && free < p.Size-at+(2<<30) {
		return errors.New("there is not enough space for the update")
	}
	if at < p.Size {
		ctx, cancel := context.WithCancel(ctx)
		defer cancel()
		res, err := releaseGet(ctx, source, p.Name, "", at)
		if err != nil {
			return err
		}
		defer res.Body.Close()
		if res.StatusCode == http.StatusOK {
			at = 0 // it cannot go on in the middle
		}
		if err := f.Truncate(at); err != nil {
			return err
		}
		if _, err := f.Seek(at, io.SeekStart); err != nil {
			return err
		}
		// A connection that has gone quiet does not come back.
		quiet := time.AfterFunc(2*time.Minute, cancel)
		defer quiet.Stop()
		in := io.LimitReader(res.Body, p.Size-at)
		buf := make([]byte, 256<<10)
		for {
			k, err := in.Read(buf)
			if k > 0 {
				quiet.Reset(2 * time.Minute)
				if _, err := f.Write(buf[:k]); err != nil {
					return err
				}
				at += int64(k)
				n.loaded.Store(before + at)
			}
			if err == io.EOF {
				break
			}
			if err != nil {
				return errors.New("the connection broke off")
			}
		}
		if at < p.Size {
			return errors.New("the connection broke off")
		}
		if err := f.Sync(); err != nil {
			return err
		}
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return err
	}
	sum, _, err := release.Sum(f)
	if err != nil {
		return err
	}
	if sum != p.Sum {
		os.Remove(part)
		return errors.New("a file of the update is damaged")
	}
	return os.Rename(part, to)
}

// installRelease starts the update of this machine, which ends in a reboot.
func (n *Node) installRelease(r *release.Release) error {
	boot := strings.TrimSuffix(releasePath(r, r.Boot()), ".gz")
	if err := unpack(releasePath(r, r.Boot()), boot, r.Boot().RawSum); err != nil {
		return err
	}
	info, err := parseUKI(boot)
	if err != nil {
		return err
	}
	if info.version != r.Version {
		return errors.New("the boot image is of another version")
	}
	return n.install(&updateArtifacts{dir: filepath.Dir(boot), root: releasePath(r, r.Root()), verity: releasePath(r, r.Verity()), uki: boot,
		version: r.Version, kernel: info.kernel, rootHash: info.rootHash,
		rootSize: r.Root().Raw, veritySize: r.Verity().Raw, rootSum: r.Root().RawSum, veritySum: r.Verity().RawSum})
}

func unpack(from, to, want string) error {
	f, err := os.Open(from)
	if err != nil {
		return err
	}
	defer f.Close()
	z, err := gzip.NewReader(f)
	if err != nil {
		return err
	}
	out, err := os.OpenFile(to, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	defer out.Close()
	sum, _, err := release.Sum(io.TeeReader(z, out))
	if err != nil {
		return err
	}
	if sum != want {
		return errors.New("a file of the update is damaged")
	}
	return out.Close()
}

// serveReleases hands the files to the other machines, also to a witness, which has
// no password for the peer API. There is nothing secret in them.
func (n *Node) serveReleases(ctx context.Context) {
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		name := path.Base(r.URL.Path)
		p := n.rolling.Load()
		if r.Method != "GET" || p == nil || !slices.ContainsFunc(p.Files, func(f release.Part) bool { return f.Name == name }) {
			http.NotFound(w, r)
			return
		}
		http.ServeFile(w, r, filepath.Join(releaseDir, p.Version, name))
	})
	for ctx.Err() == nil {
		if c := n.Cluster(); c != nil {
			if l, err := net.Listen("tcp", net.JoinHostPort(c.self().Addr, releasePort)); err == nil {
				s := &http.Server{Handler: h, ReadHeaderTimeout: 5 * time.Second}
				stop := context.AfterFunc(ctx, func() { s.Close() })
				s.Serve(l)
				stop()
			}
		}
		select {
		case <-ctx.Done():
		case <-time.After(5 * time.Second):
		}
	}
}

// --- for the desktop -----------------------------------------------------------------

func (n *Node) UpdateAction(ctx context.Context, action string, in api.UpdateAction) error {
	if s := n.Setup(); s == nil || s.Chain == "witness" {
		return errors.New("this machine cannot do that")
	}
	return n.onLeader(ctx, "/release/"+action, in, func() error { return n.localUpdateAction(ctx, action, in) })
}

func (n *Node) localUpdateAction(ctx context.Context, action string, in api.UpdateAction) error {
	switch action {
	case "check":
		return n.checkRelease(ctx, false)
	case "settings":
		if in.Source != nil && *in.Source != "" {
			if err := checkSource(*in.Source); err != nil {
				return err
			}
		}
		err := n.changeRelease(func(s *releaseState) error {
			if in.Check != nil {
				s.NoCheck = !*in.Check
			}
			if in.Count != nil {
				s.NoCount = !*in.Count
			}
			if in.Source != nil && s.Source != *in.Source {
				s.Source, s.List, s.Sig, s.Checked = *in.Source, nil, nil, 0
			}
			return nil
		})
		go n.SpreadFiles(context.WithoutCancel(ctx))
		return err
	case "install":
		return n.startRollout(ctx, in.Version)
	case "stop":
		return n.stopRollout(ctx)
	}
	return errors.New("no such action")
}
