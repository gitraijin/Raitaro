// Package server offers the node's API on a Unix socket (CLI, console: full
// access) and over HTTPS (browsers: after pairing).
package server

import (
	"context"
	"crypto/tls"
	"embed"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"log"
	"net"
	"net/http"
	"os"
	"strconv"
	"sync"
	"time"

	"raitaro/internal/api"
	"raitaro/internal/node"
	"raitaro/internal/pack"
)

//go:embed web
var webFiles embed.FS

const cookie = node.SessionCookie

type Server struct {
	node   *node.Node
	auth   *auth
	inv    *invites
	waits  *waits
	cert   tls.Certificate
	certMu sync.Mutex
}

func New(n *node.Node) (*Server, error) {
	dir := node.StateDir + "/private"
	a, err := newAuth(node.SignInFile)
	if err != nil {
		return nil, err
	}
	s := &Server{node: n, auth: a, inv: &invites{now: time.Now}, waits: &waits{list: map[string]*waiting{}}}
	var fp string
	if s.cert, fp, err = certificate(dir); err != nil {
		return nil, err
	}
	n.SetFingerprint(fp)
	n.Gatekeeper = s.gatekeeper
	return s, nil
}

// routes builds the API. local = Unix socket.
func (s *Server) routes(local bool) http.Handler {
	mux := http.NewServeMux()
	paired := func(r *http.Request) bool {
		if local {
			return true
		}
		return s.auth.valid(tokenOf(r))
	}
	open := func(pattern string, h func(http.ResponseWriter, *http.Request) (any, error)) {
		mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) { answer(w, r, h) })
	}
	private := func(pattern string, h func(http.ResponseWriter, *http.Request) (any, error)) {
		mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
			if !paired(r) {
				reply(w, http.StatusUnauthorized, api.Error{Error: "not paired"})
				return
			}
			answer(w, r, h)
		})
	}

	open("GET /api/v1/hello", func(_ http.ResponseWriter, r *http.Request) (any, error) {
		return s.hello(paired(r)), nil
	})
	private("GET /api/v1/status", func(_ http.ResponseWriter, r *http.Request) (any, error) {
		return s.node.Status(r.Context()), nil
	})
	private("POST /api/v1/setup", func(_ http.ResponseWriter, r *http.Request) (any, error) {
		in, err := read[api.Setup](r)
		if err != nil {
			return nil, err
		}
		return s.node.Configure(in)
	})
	private("POST /api/v1/use", func(_ http.ResponseWriter, r *http.Request) (any, error) {
		in, err := read[api.Use](r)
		if err != nil {
			return nil, err
		}
		return s.node.Use(in.What, in.Value)
	})
	private("POST /api/v1/wallet/seed", func(_ http.ResponseWriter, r *http.Request) (any, error) {
		return s.node.NewSeed(r.Context())
	})
	private("POST /api/v1/wallet/confirm", func(_ http.ResponseWriter, r *http.Request) (any, error) {
		in, err := read[api.SeedConfirm](r)
		if err != nil {
			return nil, err
		}
		return struct{}{}, s.node.ConfirmSeed(r.Context(), in.Words)
	})
	private("POST /api/v1/wallet/restore", func(_ http.ResponseWriter, r *http.Request) (any, error) {
		in, err := read[api.WalletRestore](r)
		if err != nil {
			return nil, err
		}
		return struct{}{}, s.node.RestoreWallet(r.Context(), in.Words, in.Backup)
	})
	private("GET /api/v1/logs/{service}", func(_ http.ResponseWriter, r *http.Request) (any, error) {
		lines, _ := strconv.Atoi(r.URL.Query().Get("lines"))
		text, err := node.Logs(r.Context(), r.PathValue("service"), lines)
		return map[string]string{"text": text}, err
	})

	private("GET /api/v1/resources", func(_ http.ResponseWriter, r *http.Request) (any, error) {
		return s.node.Resources(r.Context())
	})
	private("GET /api/v1/apps", func(_ http.ResponseWriter, r *http.Request) (any, error) {
		list, err := s.node.Apps(r.Context())
		if at, ok := r.Context().Value(http.LocalAddrContextKey).(net.Addr); ok && !local {
			if host, _, err := net.SplitHostPort(at.String()); err == nil {
				node.SeenFrom(list, host)
			}
		}
		return list, err
	})
	private("GET /api/v1/desk", func(http.ResponseWriter, *http.Request) (any, error) { return s.node.Desk(), nil })
	private("POST /api/v1/desk", func(_ http.ResponseWriter, r *http.Request) (any, error) {
		in, err := read[json.RawMessage](r)
		if err != nil {
			return nil, err
		}
		return struct{}{}, s.node.SetDesk(r.Context(), in)
	})
	private("GET /api/v1/chain", func(_ http.ResponseWriter, r *http.Request) (any, error) { return s.node.Chain(r.Context()) })
	private("POST /api/v1/lightning/{action}", func(_ http.ResponseWriter, r *http.Request) (any, error) {
		in, err := readUpTo[api.LightningRequest](r, 2<<20) // a PSBT may bring whole transactions along
		if err != nil {
			return nil, err
		}
		if in.QR != "" { // only drawn, on this machine
			if len(in.QR) > 2000 {
				return nil, errors.New("bad request")
			}
			return map[string]string{"qr": qrImage(in.QR)}, nil
		}
		if !local && node.LightningMoves(r.PathValue("action")) {
			if err := s.auth.confirmed(tokenOf(r)); err != nil {
				return nil, err
			}
		}
		return s.node.Lightning(r.Context(), r.PathValue("action"), in)
	})
	private("GET /api/v1/updates", func(_ http.ResponseWriter, r *http.Request) (any, error) { return s.node.Updates(r.Context()) })
	private("POST /api/v1/updates/{action}", func(_ http.ResponseWriter, r *http.Request) (any, error) {
		in, err := read[api.UpdateAction](r)
		if err != nil {
			return nil, err
		}
		if a := r.PathValue("action"); !local && (a == "install" || in.Source != nil) {
			if err := s.auth.confirmed(tokenOf(r)); err != nil {
				return nil, err
			}
		}
		return struct{}{}, s.node.UpdateAction(r.Context(), r.PathValue("action"), in)
	})
	private("GET /api/v1/notices", func(_ http.ResponseWriter, r *http.Request) (any, error) {
		return s.node.Notices(r.Context()), nil
	})
	private("GET /api/v1/apps/{id}/logs", func(_ http.ResponseWriter, r *http.Request) (any, error) {
		text, err := s.node.AppLogs(r.Context(), r.PathValue("id"))
		return map[string]string{"text": text}, err
	})
	private("GET /api/v1/apps/{id}/password", func(w http.ResponseWriter, r *http.Request) (any, error) {
		w.Header().Set("Cache-Control", "no-store")
		text, err := s.node.AppPassword(r.Context(), r.PathValue("id"))
		return map[string]string{"text": text}, err
	})
	// The picture of an added app. It is a stranger's SVG: as an <img> it runs
	// no scripts, and opened by itself the policy leaves it none.
	mux.HandleFunc("GET /api/v1/apps/{id}/icon", func(w http.ResponseWriter, r *http.Request) {
		icon, err := node.PackageIcon(r.PathValue("id"))
		if err != nil || !paired(r) {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "image/svg+xml")
		w.Header().Set("Content-Security-Policy", "default-src 'none'; img-src data:; style-src 'unsafe-inline'; sandbox")
		w.Write(icon)
	})
	private("GET /api/v1/storage", func(_ http.ResponseWriter, r *http.Request) (any, error) {
		return s.node.Storage(r.Context()), nil
	})
	// It overwrites disks: like the terminal it wants to know that it is you.
	private("POST /api/v1/storage/{action}", func(_ http.ResponseWriter, r *http.Request) (any, error) {
		in, err := read[api.StorageRequest](r)
		if err == nil && !local {
			err = s.auth.confirmed(tokenOf(r))
		}
		if err != nil {
			return nil, err
		}
		return s.node.StorageAction(context.WithoutCancel(r.Context()), r.URL.Query().Get("machine"), r.PathValue("action"), in)
	})
	private("GET /api/v1/stores", func(http.ResponseWriter, *http.Request) (any, error) { return s.node.Stores(), nil })
	private("POST /api/v1/stores/{action}", func(_ http.ResponseWriter, r *http.Request) (any, error) {
		in, err := read[api.StoreRequest](r)
		action := r.PathValue("action")
		if err == nil && !local && action != "refresh" {
			err = s.auth.confirmed(tokenOf(r))
		}
		if err != nil {
			return nil, err
		}
		switch action {
		case "look":
			return s.node.LookStore(r.Context(), in.URL)
		case "add", "remove", "refresh":
			return struct{}{}, s.node.StoreAction(r.Context(), action, in)
		}
		return nil, errors.New("no such action")
	})
	private("GET /api/v1/notify", func(http.ResponseWriter, *http.Request) (any, error) { return s.node.NotifySettings(), nil })
	private("POST /api/v1/notify", func(_ http.ResponseWriter, r *http.Request) (any, error) {
		in, err := read[api.Notify](r)
		if err == nil && !local {
			err = s.auth.confirmed(tokenOf(r))
		}
		if err != nil {
			return nil, err
		}
		return struct{}{}, s.node.SetNotify(r.Context(), in)
	})
	private("POST /api/v1/notify/test", func(_ http.ResponseWriter, r *http.Request) (any, error) {
		return struct{}{}, s.node.TestNotify(r.Context())
	})
	private("GET /api/v1/backup", func(_ http.ResponseWriter, r *http.Request) (any, error) {
		return s.node.Backup(r.Context()), nil
	})
	// Whoever may set a target may carry everything away, and a restore puts old
	// data in place.
	private("POST /api/v1/backup/{action}", func(w http.ResponseWriter, r *http.Request) (any, error) {
		in, err := read[api.BackupRequest](r)
		action := r.PathValue("action")
		if err == nil && !local && action != "run" && action != "list" && action != "ssh" {
			err = s.auth.confirmed(tokenOf(r))
		}
		if err == nil && action == "format" {
			err = errors.New("no such action")
		}
		if err != nil {
			return nil, err
		}
		w.Header().Set("Cache-Control", "no-store")
		ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 85*time.Second)
		defer cancel()
		return s.node.BackupAction(ctx, action, in)
	})
	private("POST /api/v1/apps/{id}/{action}", func(_ http.ResponseWriter, r *http.Request) (any, error) {
		in, err := read[api.AppRequest](r)
		if err != nil {
			return nil, err
		}
		// Opening the door of an app needs more than a session.
		if r.PathValue("action") == "gate" && !local {
			if err := s.auth.confirmed(tokenOf(r)); err != nil {
				return nil, err
			}
			if in.Gate == node.GateAsk && !s.hello(true).Signer && !s.hello(true).Password {
				return nil, errors.New("pair a signer app or choose a password first")
			}
		}
		return struct{}{}, s.node.AppAction(r.Context(), r.PathValue("id"), r.PathValue("action"), in)
	})
	// A paired browser may move the active role and the virtual IP. What
	// hands out the cluster's secrets (init, invite, join) or takes a machine
	// away (remove) stays on the machine itself, below: a stolen session must
	// not be able to copy the wallet onto a machine of its own.
	private("POST /api/v1/cluster/switchover", func(_ http.ResponseWriter, r *http.Request) (any, error) {
		in, err := read[api.Target](r)
		if err != nil {
			return nil, err
		}
		// A closed tab must not break off a switch halfway.
		ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 3*time.Minute)
		defer cancel()
		return struct{}{}, s.node.Switchover(ctx, in.Name)
	})
	private("POST /api/v1/cluster/vip", func(_ http.ResponseWriter, r *http.Request) (any, error) {
		in, err := read[api.Vip](r)
		if err != nil {
			return nil, err
		}
		return struct{}{}, s.node.SetClusterVip(r.Context(), in.Address)
	})

	if local {
		// Only on the machine itself: it reads a folder there and moves a
		// whole lnd, see node/walletimport.go.
		open("POST /api/v1/wallet/import", func(_ http.ResponseWriter, r *http.Request) (any, error) {
			in, err := read[api.WalletImport](r)
			if err != nil {
				return nil, err
			}
			return s.node.WalletImport(r.Context(), in.Dir, in.OldIsOff)
		})
		open("POST /api/v1/wallet/import-onion", func(_ http.ResponseWriter, r *http.Request) (any, error) {
			in, err := read[api.WalletImport](r)
			if err != nil {
				return nil, err
			}
			onion, err := s.node.ImportOnion(r.Context(), in.Dir)
			return map[string]string{"onion": onion}, err
		})
		open("POST /api/v1/wallet/remove-import", func(_ http.ResponseWriter, r *http.Request) (any, error) {
			in, err := read[api.WalletImport](r)
			if err != nil {
				return nil, err
			}
			return struct{}{}, s.node.RemoveImport(r.Context(), in.Dir)
		})
		// Apps of other people: put here by whoever administers the machine,
		// not by a browser session (docs/apps.md).
		open("POST /api/v1/packages", func(_ http.ResponseWriter, r *http.Request) (any, error) {
			var in api.Package
			if err := json.NewDecoder(io.LimitReader(r.Body, 2*pack.MaxSize)).Decode(&in); err != nil {
				return nil, errors.New("the request is not valid")
			}
			return s.node.AddPackage(r.Context(), in.Data)
		})
		open("DELETE /api/v1/packages/{id}", func(_ http.ResponseWriter, r *http.Request) (any, error) {
			return struct{}{}, s.node.DropPackage(r.Context(), r.PathValue("id"))
		})
		open("POST /api/v1/update", func(_ http.ResponseWriter, r *http.Request) (any, error) {
			in, err := read[api.UpdateRequest](r)
			if err != nil {
				return nil, err
			}
			if err := s.node.Update(in.Path); err != nil {
				return nil, err
			}
			return s.node.UpdateStatus(), nil
		})
		open("GET /api/v1/update", func(_ http.ResponseWriter, r *http.Request) (any, error) {
			return s.node.UpdateStatus(), nil
		})
		open("POST /api/v1/cluster/init", func(_ http.ResponseWriter, r *http.Request) (any, error) {
			return struct{}{}, s.node.ClusterInit(r.Context())
		})
		open("POST /api/v1/cluster/invite", func(_ http.ResponseWriter, r *http.Request) (any, error) {
			c, a := s.node.Cluster(), node.Addresses()
			switch {
			case c == nil:
				return nil, errors.New("there is no cluster yet: raitaro cluster init")
			case c.Secrets == nil:
				return nil, errors.New("a witness cannot invite, use one of the other machines")
			case len(a) == 0:
				return nil, errors.New("this machine has no network address yet")
			}
			return s.inv.create(a[0], s.cert.Certificate[0]), nil
		})
		open("POST /api/v1/cluster/join", func(_ http.ResponseWriter, r *http.Request) (any, error) {
			in, err := read[api.Join](r)
			if err != nil {
				return nil, err
			}
			address, token, fp, err := parseInvite(in.Code)
			if err != nil {
				return nil, err
			}
			return s.node.Join(r.Context(), in.Setup, func(q node.JoinRequest) (*node.JoinReply, error) {
				q.Token = token
				return sendJoin(r.Context(), address, fp, q)
			})
		})
		open("POST /api/v1/cluster/remove", func(_ http.ResponseWriter, r *http.Request) (any, error) {
			in, err := read[api.Target](r)
			if err != nil {
				return nil, err
			}
			return struct{}{}, s.node.RemoveMember(r.Context(), in.Name)
		})
		open("POST /api/v1/pairing", func(_ http.ResponseWriter, r *http.Request) (any, error) {
			return s.auth.pairing(r.URL.Query().Get("fresh") == "1"), nil
		})
		open("DELETE /api/v1/sessions", func(http.ResponseWriter, *http.Request) (any, error) {
			return struct{}{}, s.auth.revokeAll()
		})
		open("GET /api/v1/signin", func(http.ResponseWriter, *http.Request) (any, error) { return s.auth.overview(""), nil })
		open("DELETE /api/v1/signin", func(http.ResponseWriter, *http.Request) (any, error) { return struct{}{}, s.auth.reset() })
		open("POST /api/v1/ssh-key", func(_ http.ResponseWriter, r *http.Request) (any, error) {
			in, err := read[api.SSHKey](r)
			if err != nil {
				return nil, err
			}
			return struct{}{}, s.node.AddSSHKey(in.Key)
		})
		open("POST /api/v1/power", func(_ http.ResponseWriter, r *http.Request) (any, error) {
			in, err := read[api.Power](r)
			if err != nil {
				return nil, err
			}
			return struct{}{}, node.PowerAction(r.Context(), in.Action)
		})
		return mux
	}

	s.signInRoutes(open, private)
	s.terminalRoutes(mux, private)
	private("POST /api/v1/power", func(_ http.ResponseWriter, r *http.Request) (any, error) {
		in, err := read[api.Power](r)
		if err != nil {
			return nil, err
		}
		if err := s.auth.confirmed(tokenOf(r)); err != nil {
			return nil, err
		}
		log.Printf("%s asked for from %s", in.Action, r.RemoteAddr)
		return struct{}{}, node.PowerAction(r.Context(), in.Action)
	})
	open("POST /api/v1/pair", func(w http.ResponseWriter, r *http.Request) (any, error) {
		in, err := read[api.Pairing](r)
		if err != nil {
			return nil, err
		}
		token, err := s.auth.pair(in.Code, r.RemoteAddr, device(r))
		if err != nil {
			return nil, err
		}
		log.Printf("paired a browser at %s", r.RemoteAddr)
		giveCookie(w, token)
		return struct{}{}, nil
	})
	open("POST /api/v1/cluster/join", func(_ http.ResponseWriter, r *http.Request) (any, error) {
		in, err := read[node.JoinRequest](r)
		if err != nil {
			return nil, err
		}
		if !s.inv.take(in.Token) {
			return nil, errors.New("the invitation is not valid (any more)")
		}
		return s.node.AddMember(r.Context(), in)
	})
	files, err := fs.Sub(webFiles, "web")
	if err != nil {
		panic(err)
	}
	mux.Handle("GET /", http.FileServerFS(files))
	// Only same-origin requests may change anything, also for old browsers
	// that do not know SameSite.
	guard := http.NewCrossOriginProtection()
	return headers(guard.Handler(mux))
}

func headers(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		style := "'self'"
		if r.URL.Path == "/terminal/" { // xterm.js writes its colours into the page
			style += " 'unsafe-inline'"
		}
		w.Header().Set("Content-Security-Policy", "default-src 'none'; script-src 'self'; style-src "+style+"; img-src 'self' data:; font-src 'self'; connect-src 'self'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("Cache-Control", "no-store")
		h.ServeHTTP(w, r)
	})
}

func read[T any](r *http.Request) (v T, err error) { return readUpTo[T](r, 64<<10) }

func readUpTo[T any](r *http.Request, most int64) (v T, err error) {
	if err := json.NewDecoder(http.MaxBytesReader(nil, r.Body, most)).Decode(&v); err != nil {
		return v, errors.New("the request is not valid")
	}
	return v, nil
}

func answer(w http.ResponseWriter, r *http.Request, h func(http.ResponseWriter, *http.Request) (any, error)) {
	out, err := h(w, r)
	if err != nil {
		reply(w, http.StatusBadRequest, api.Error{Error: err.Error()})
		return
	}
	reply(w, http.StatusOK, out)
}

func reply(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(v)
}

// Run serves both listeners until ctx ends. ready is called once they listen.
func (s *Server) Run(ctx context.Context, gid int, ready func()) error {
	os.Remove(api.Socket)
	unix, err := net.Listen("unix", api.Socket)
	if err != nil {
		return err
	}
	if err := errors.Join(os.Chown(api.Socket, 0, gid), os.Chmod(api.Socket, 0o660)); err != nil {
		return err
	}
	tcp, err := net.Listen("tcp", ":443")
	if err != nil {
		return err
	}
	tlsCfg := &tls.Config{
		// The members share one certificate: a pulled one is picked up here.
		GetCertificate: func(hello *tls.ClientHelloInfo) (*tls.Certificate, error) {
			if c := node.TailnetCert(hello); c != nil {
				return c, nil
			}
			s.certMu.Lock()
			defer s.certMu.Unlock()
			return &s.cert, nil
		},
		MinVersion: tls.VersionTLS12, NextProtos: []string{"h2", "http/1.1"}}
	go s.watchCert(ctx, node.StateDir+"/private")
	go s.watchSignIn(ctx)
	local := &http.Server{Handler: s.routes(true), ReadHeaderTimeout: 10 * time.Second}
	web := &http.Server{Handler: s.routes(false), TLSConfig: tlsCfg,
		ReadHeaderTimeout: 10 * time.Second, ReadTimeout: 30 * time.Second, IdleTimeout: 2 * time.Minute,
		// Bare TLS errors (browsers rejecting the certificate) are only noise.
		ErrorLog: log.New(discard{}, "", 0)}
	errs := make(chan error, 2)
	go func() { errs <- local.Serve(unix) }()
	// Host names the apps asked for go unopened to them (sni.go).
	go func() { errs <- web.Serve(tls.NewListener(newSNIListener(tcp, cachedSNIRoutes()), tlsCfg)) }()
	ready()
	select {
	case err = <-errs:
	case <-ctx.Done():
	}
	stop, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	local.Shutdown(stop)
	web.Shutdown(stop)
	return err
}

// watchCert reloads the certificate when a pull writes a new one: every
// member serves the same, and wallets and browsers see the same fingerprint
// on every machine.
func (s *Server) watchCert(ctx context.Context, dir string) {
	path := dir + "/web.pem"
	var last time.Time
	if fi, err := os.Stat(path); err == nil {
		last = fi.ModTime()
	}
	for ctx.Err() == nil {
		select {
		case <-ctx.Done():
			return
		case <-time.After(10 * time.Second):
		}
		fi, err := os.Stat(path)
		if err != nil || !fi.ModTime().After(last) {
			continue
		}
		c, fp, err := certificate(dir)
		if err != nil {
			continue
		}
		s.certMu.Lock()
		s.cert = c
		s.certMu.Unlock()
		s.node.SetFingerprint(fp)
		last = fi.ModTime()
	}
}

type discard struct{}

func (discard) Write(p []byte) (int, error) { return len(p), nil }
