package server

// The door of an app that has a gate (node/appgate.go): under /_gate/ on the port
// of the app itself, so that it works for every name and address. What it hands
// out opens this one app and nothing else, neither another app nor the node.

import (
	"encoding/json"
	"io/fs"
	"log"
	"net/http"
	"net/url"
	"strings"
	"time"

	"raitaro/internal/api"
	"raitaro/internal/node"
)

const askLife = 12 * time.Hour // of an approval for an app that wants one

// appKey is where the session of an app is kept. It is not hash(token), so that no
// code, also not that of an older raitarod in the cluster, takes it for one of the node.
func appKey(app, token string) string { return hash("app " + app + " " + token) }

// openApp trades a session that was just opened for one of an app.
func (a *auth) openApp(app, token string, life time.Duration) (string, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	s := a.state.Sessions[hash(token)]
	delete(a.state.Sessions, hash(token))
	delete(a.strong, hash(token))
	s.App, s.Created, s.Expires = app, a.now(), a.now().Add(life)
	next := randomHex(32)
	a.state.Sessions[appKey(app, next)] = s
	return next, a.save()
}

func (a *auth) validFor(app, token string, atMost time.Duration) bool {
	if token == "" {
		return false
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	k := appKey(app, token)
	s, ok := a.state.Sessions[k]
	return ok && a.live(k, s) && a.now().Before(s.Created.Add(atMost))
}

type gateHello struct {
	App      string `json:"app"`
	Node     string `json:"node"`
	In       bool   `json:"in"`
	Password bool   `json:"password"`
	TOTP     bool   `json:"totp"`
	Signer   bool   `json:"signer"`
}

func (s *Server) gatekeeper(id, name string, level func() string, free func(*http.Request) bool, app http.Handler) http.Handler {
	life := func() time.Duration {
		if level() == node.GateAsk {
			return askLife
		}
		return sessionLife
	}
	in := func(r *http.Request) bool {
		if level() == node.GateSession && s.auth.valid(tokenOf(r)) {
			return true
		}
		c, err := r.Cookie(node.GateCookie + id)
		return err == nil && s.auth.validFor(id, c.Value, life())
	}
	let := func(w http.ResponseWriter, r *http.Request, token string) error {
		token, err := s.auth.openApp(id, token, life())
		if err != nil {
			return err
		}
		log.Printf("%s let in to %s", r.RemoteAddr, id)
		http.SetCookie(w, &http.Cookie{Name: node.GateCookie + id, Value: token, Path: "/", MaxAge: int(life().Seconds()),
			Secure: true, HttpOnly: true, SameSite: http.SameSiteLaxMode})
		return nil
	}

	mux := http.NewServeMux()
	open := func(pattern string, h handler) {
		mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) { answer(w, r, h) })
	}
	open("GET /api/v1/hello", func(_ http.ResponseWriter, r *http.Request) (any, error) {
		h := s.hello(false)
		return gateHello{App: name, Node: s.nodeName(), In: in(r), Password: h.Password, TOTP: h.TOTP, Signer: h.Signer}, nil
	})
	open("POST /api/v1/signin", func(w http.ResponseWriter, r *http.Request) (any, error) {
		c, err := read[api.Credentials](r)
		if err != nil {
			return nil, err
		}
		token, err := s.auth.signIn(c.Password, c.Code, r.RemoteAddr, device(r))
		if err != nil {
			return nil, err
		}
		return struct{}{}, let(w, r, token)
	})
	open("POST /api/v1/pair", func(w http.ResponseWriter, r *http.Request) (any, error) {
		c, err := read[api.Pairing](r)
		if err != nil {
			return nil, err
		}
		token, err := s.auth.pair(c.Code, r.RemoteAddr, device(r))
		if err != nil {
			return nil, err
		}
		return struct{}{}, let(w, r, token)
	})
	open("POST /api/v1/signin/signer", func(_ http.ResponseWriter, r *http.Request) (any, error) {
		f, err := s.auth.askSigners(s.nodeName(), hostOf(r), r.RemoteAddr, "open "+name)
		if err != nil {
			return nil, err
		}
		wait, err := s.waits.start("app "+id, approveIn, f)
		return api.SignerPairing{ID: wait}, err
	})
	open("GET /api/v1/signin/signer/{id}", func(w http.ResponseWriter, r *http.Request) (any, error) {
		out := struct {
			Done bool `json:"done"`
		}{}
		ok, err := s.waits.ask(r.Context(), r.PathValue("id"), "app "+id)
		if !ok || err != nil {
			return out, err
		}
		s.auth.mu.Lock()
		token, err := s.auth.open(device(r))
		s.auth.mu.Unlock()
		if err != nil {
			return nil, err
		}
		out.Done = true
		return out, let(w, r, token)
	})
	files, err := fs.Sub(webFiles, "web")
	if err != nil {
		panic(err)
	}
	served := http.FileServerFS(files)
	for _, f := range []string{"style.css", "favicon.svg", "i18n.js", "i18n-desk.js", "lang.js", "lang/", "fonts/", "wall/", "gate/"} {
		mux.Handle("GET /"+f, served)
	}
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) { http.ServeFileFS(w, r, files, "gate/page.html") })
	door := http.StripPrefix("/_gate", headers(http.NewCrossOriginProtection().Handler(mux)))

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case level() == "":
			app.ServeHTTP(w, r)
		case strings.HasPrefix(r.URL.Path, "/_gate/"):
			door.ServeHTTP(w, r)
		case in(r) || free(r):
			app.ServeHTTP(w, r)
		case r.Method == "GET" && strings.Contains(r.Header.Get("Accept"), "text/html"):
			w.Header().Set("Cache-Control", "no-store")
			http.Redirect(w, r, "/_gate/?to="+url.QueryEscape(r.URL.RequestURI()), http.StatusFound)
		default:
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusUnauthorized)
			json.NewEncoder(w).Encode(api.Error{Error: "sign in to the node first"})
		}
	})
}
