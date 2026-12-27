package node

// TLS for added apps: a port with "https: true" is not Docker's but raitarod's.
// It answers there with the certificate of the app, or that of the node until
// there is one, and passes the requests on to the container.

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"raitaro/internal/pack"
)

func certDir(id string) string { return filepath.Join(appData(id), "tls") }

// checkCert reads a certificate and its key, both PEM. One that has run out or
// is not for the name of the app is a mistake.
func checkCert(cert, key, host string, now time.Time) error {
	c, err := tls.X509KeyPair([]byte(cert), []byte(key))
	if err != nil {
		return errors.New("this is not a certificate with its key: fullchain.pem and privkey.pem, both PEM")
	}
	leaf, err := x509.ParseCertificate(c.Certificate[0])
	if err != nil {
		return err
	}
	if now.After(leaf.NotAfter) {
		return errors.New("this certificate has run out")
	}
	if host == "" {
		return nil // the machine it came from has looked
	}
	if net.ParseIP(host) != nil {
		return errors.New("give the app its name first")
	}
	if err := leaf.VerifyHostname(host); err != nil {
		return fmt.Errorf("this certificate is not for %s", host)
	}
	return nil
}

// Cert is a certificate on its way to the machines of an app.
type Cert struct{ Cert, Key string }

func saveCert(id string, c Cert) error {
	if !isPackage(id) {
		return errors.New("no such added app")
	}
	dir := certDir(id)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	_, err := WriteFile(dir+"/privkey.pem", []byte(c.Key), 0o600, 0, 0)
	if err == nil {
		_, err = WriteFile(dir+"/fullchain.pem", []byte(c.Cert), 0o600, 0, 0)
	}
	return err
}

// setCert keeps the certificate on every machine that is there. A following app
// brings it along with its data, too.
func (n *Node) setCert(ctx context.Context, c *Cluster, id string, x Cert) error {
	if c == nil || c.Secrets == nil {
		return saveCert(id, x)
	}
	var errs []error
	for _, m := range c.Members {
		switch {
		case !m.data():
		case m.ID == c.Self:
			errs = append(errs, saveCert(id, x))
		default:
			if err := callPeer(ctx, c, m, "POST", "/apps/"+id+"/cert", x, nil); err != nil {
				errs = append(errs, fmt.Errorf("%s: %w", m.Name, err))
			}
		}
	}
	return errors.Join(errs...)
}

// certFile is a certificate that may be replaced while it is in use.
type certFile struct {
	mu   sync.Mutex
	at   time.Time
	cert *tls.Certificate
}

func (f *certFile) load(certPath, keyPath string) *tls.Certificate {
	f.mu.Lock()
	defer f.mu.Unlock()
	fi, err := os.Stat(certPath)
	if err != nil {
		f.cert = nil
		return nil
	}
	if f.cert == nil || !fi.ModTime().Equal(f.at) {
		if c, err := tls.LoadX509KeyPair(certPath, keyPath); err == nil {
			f.cert, f.at = &c, fi.ModTime()
		}
	}
	return f.cert
}

// serveAppTLS returns what lets go of the port.
func (n *Node) serveAppTLS(ctx context.Context, p *pack.Package, number int) (func(), error) {
	q := p.HTTPS()
	if q == nil {
		return func() {}, nil
	}
	l, err := net.Listen("tcp", ":"+strconv.Itoa(q.Port))
	if err != nil {
		return nil, err
	}
	dir := certDir(p.Manifest.ID)
	var own, node certFile
	conf := &tls.Config{MinVersion: tls.VersionTLS12, NextProtos: []string{"h2", "http/1.1"}, GetCertificate: func(hello *tls.ClientHelloInfo) (*tls.Certificate, error) {
		if c := TailnetCert(hello); c != nil {
			return c, nil
		}
		if c := own.load(dir+"/fullchain.pem", dir+"/privkey.pem"); c != nil {
			return c, nil
		}
		if c := node.load(webPem, webPem); c != nil {
			return c, nil
		}
		return nil, errors.New("no certificate")
	}}
	s := &http.Server{Handler: n.gated(p, appProxy(p.Address(number, q.To))), ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 2 * time.Minute,
		ErrorLog: log.New(io.Discard, "", 0)}
	stop := func() { s.Close(); l.Close() }
	context.AfterFunc(ctx, stop)
	go s.Serve(tls.NewListener(l, conf))
	return stop, nil
}

func appProxy(to string) http.Handler {
	return &httputil.ReverseProxy{
		FlushInterval: -1,
		ErrorLog:      log.New(io.Discard, "", 0),
		Transport:     &http.Transport{MaxIdleConnsPerHost: 16, IdleConnTimeout: 30 * time.Second, DisableCompression: true},
		Rewrite: func(r *httputil.ProxyRequest) {
			r.SetURL(&url.URL{Scheme: "http", Host: to})
			r.Out.Host = r.In.Host
			r.SetXForwarded()
			hideCookies(r.Out)
			r.Out.Header.Set("X-Real-IP", r.Out.Header.Get("X-Forwarded-For"))
		},
		// Nor may an app put a session of its own choice in the browser.
		ModifyResponse: func(res *http.Response) error {
			set := res.Header.Values("Set-Cookie")
			res.Header.Del("Set-Cookie")
			for _, c := range set {
				if name, _, _ := strings.Cut(c, "="); !ownCookie(strings.TrimSpace(name)) {
					res.Header.Add("Set-Cookie", c)
				}
			}
			return nil
		},
		ErrorHandler: func(w http.ResponseWriter, _ *http.Request, _ error) {
			http.Error(w, "The app does not answer yet. Try again in a moment.", http.StatusBadGateway)
		},
	}
}

// ownCookie: the sessions of the node. A browser sends them to every port of the
// host, but an app must not see them: it could act as its user.
func ownCookie(name string) bool {
	return name == SessionCookie || strings.HasPrefix(name, GateCookie)
}

func hideCookies(r *http.Request) {
	all := r.Cookies()
	r.Header.Del("Cookie")
	for _, c := range all {
		if !ownCookie(c.Name) {
			r.AddCookie(c)
		}
	}
}

// setupStale: what the app was set up with is not what was chosen since.
func setupStale(id string) bool {
	env := readEnv(filepath.Join(appConfigRoot, id, ".env"))
	return len(env) > 0 && isPackage(id) && (env["RAITARO_DEVICES"] != readDevices(appConfigRoot, id) || env["RAITARO_GATE"] != gateWord(appConfigRoot, id))
}

var deviceWords = []string{"any", "nvidia", "amd", "intel", "serial"}

// checkDevices reads what somebody chose for an app: at most one kind of card,
// and serial for the sticks on USB.
func checkDevices(text string, needs []string) (string, error) {
	list, card := []string{}, 0
	for _, f := range deviceWords {
		if !slices.Contains(fieldsOf(text), f) {
			continue
		}
		need := "gpu"
		if f == "serial" {
			need = "serial"
		} else {
			card++
		}
		if !slices.Contains(needs, need) {
			return "", fmt.Errorf("the app has no use for %s", f)
		}
		list = append(list, f)
	}
	if len(list) != len(fieldsOf(text)) || card > 1 {
		return "", errors.New("devices: one of any, nvidia, amd or intel, and serial")
	}
	return joinWords(list), nil
}
