package server

import (
	"context"
	"errors"
	"log"
	"net"
	"net/http"
	"os"
	"slices"
	"time"

	"raitaro/internal/api"
	"raitaro/internal/node"
)

type handler = func(http.ResponseWriter, *http.Request) (any, error)

func tokenOf(r *http.Request) string {
	if c, err := r.Cookie(cookie); err == nil {
		return c.Value
	}
	return ""
}

func giveCookie(w http.ResponseWriter, token string) {
	http.SetCookie(w, &http.Cookie{Name: cookie, Value: token, Path: "/", MaxAge: int(sessionLife.Seconds()),
		Secure: true, HttpOnly: true, SameSite: http.SameSiteStrictMode})
}

func (s *Server) hello(paired bool) api.Hello {
	h := api.Hello{Product: "raitaro", Configured: s.node.Setup() != nil, Paired: paired}
	s.auth.mu.Lock()
	w := s.auth.state.Ways
	s.auth.mu.Unlock()
	h.Password, h.TOTP, h.Signer = w.Password != "", w.TOTP != "", len(w.Signers) > 0
	return h
}

func (s *Server) nodeName() string {
	if x := s.node.Setup(); x != nil && x.Name != "" {
		return x.Name
	}
	return "Raitaro"
}

// hostOf is what the phone shows as the address.
func hostOf(r *http.Request) string {
	if host, _, err := net.SplitHostPort(r.Host); err == nil {
		return host
	}
	return r.Host
}

// signInRoutes: open is for everybody, private for a browser that is signed in.
func (s *Server) signInRoutes(open, private func(string, handler)) {
	type done struct {
		Done bool `json:"done"`
	}
	open("POST /api/v1/signin", func(w http.ResponseWriter, r *http.Request) (any, error) {
		in, err := read[api.Credentials](r)
		if err != nil {
			return nil, err
		}
		token, err := s.auth.signIn(in.Password, in.Code, r.RemoteAddr, device(r))
		if err != nil {
			return nil, err
		}
		log.Printf("signed in with a password from %s", r.RemoteAddr)
		giveCookie(w, token)
		return struct{}{}, nil
	})
	open("POST /api/v1/signin/signer", func(_ http.ResponseWriter, r *http.Request) (any, error) {
		f, err := s.auth.askSigners(s.nodeName(), hostOf(r), r.RemoteAddr, "sign in")
		if err != nil {
			return nil, err
		}
		id, err := s.waits.start("", approveIn, f)
		return api.SignerPairing{ID: id}, err
	})
	open("GET /api/v1/signin/signer/{id}", func(w http.ResponseWriter, r *http.Request) (any, error) {
		ok, err := s.waits.ask(r.Context(), r.PathValue("id"), "")
		if !ok || err != nil {
			return done{}, err
		}
		s.auth.mu.Lock()
		token, err := s.auth.open(device(r))
		s.auth.mu.Unlock()
		if err != nil {
			return nil, err
		}
		log.Printf("signed in with a signer app from %s", r.RemoteAddr)
		giveCookie(w, token)
		return done{true}, nil
	})

	private("POST /api/v1/confirm", func(_ http.ResponseWriter, r *http.Request) (any, error) {
		in, err := read[api.Credentials](r)
		if err != nil {
			return nil, err
		}
		return struct{}{}, s.auth.confirm(tokenOf(r), in.Password, in.Code, r.RemoteAddr)
	})
	private("POST /api/v1/confirm/signer", func(_ http.ResponseWriter, r *http.Request) (any, error) {
		ask, err := s.auth.askSigners(s.nodeName(), hostOf(r), r.RemoteAddr, "confirm a change")
		if err != nil {
			return nil, err
		}
		token := tokenOf(r)
		id, err := s.waits.start(hash(token), approveIn, func(ctx context.Context) error {
			if err := ask(ctx); err != nil {
				return err
			}
			s.auth.mu.Lock()
			defer s.auth.mu.Unlock()
			s.auth.strong[hash(token)] = s.auth.now().Add(confirmLife)
			return nil
		})
		return api.SignerPairing{ID: id}, err
	})
	// How a request to the phone went, also one to pair it.
	private("GET /api/v1/waiting/{id}", func(_ http.ResponseWriter, r *http.Request) (any, error) {
		ok, err := s.waits.ask(r.Context(), r.PathValue("id"), hash(tokenOf(r)))
		return done{ok}, err
	})

	private("GET /api/v1/signin", func(_ http.ResponseWriter, r *http.Request) (any, error) {
		return s.auth.overview(tokenOf(r)), nil
	})
	// In a cluster the settings live on the active machine and go from there to
	// the others.
	change := func(pattern string, h func(token string, in api.SignInChange) (any, error)) {
		private(pattern, func(_ http.ResponseWriter, r *http.Request) (any, error) {
			if s.node.Cluster() != nil && !s.node.Active() {
				return nil, errors.New("change the sign-in on the active machine; the others take it over")
			}
			in, err := read[api.SignInChange](r)
			if err != nil {
				return nil, err
			}
			out, err := h(tokenOf(r), in)
			if err == nil {
				go s.node.SpreadFiles(context.WithoutCancel(r.Context()))
			}
			return out, err
		})
	}
	change("POST /api/v1/signin/password", func(token string, in api.SignInChange) (any, error) {
		if in.Password == nil {
			return nil, errors.New("the request is not valid")
		}
		return struct{}{}, s.auth.setPassword(token, *in.Password)
	})
	change("POST /api/v1/signin/totp/new", func(token string, _ api.SignInChange) (any, error) { return s.auth.newTOTP(token, s.nodeName()) })
	change("POST /api/v1/signin/totp", func(token string, in api.SignInChange) (any, error) { return s.auth.setTOTP(token, in.Code) })
	change("POST /api/v1/signin/totp/off", func(token string, _ api.SignInChange) (any, error) { return struct{}{}, s.auth.dropTOTP(token) })
	change("POST /api/v1/signin/signers", func(token string, in api.SignInChange) (any, error) {
		p, f, err := s.auth.pairSigner(token, in.Name, s.nodeName())
		if err != nil {
			return nil, err
		}
		p.ID, err = s.waits.start(hash(token), pairIn, f)
		return p, err
	})
	change("POST /api/v1/signin/signers/remove", func(token string, in api.SignInChange) (any, error) {
		return struct{}{}, s.auth.change(token, func(w *ways) error {
			w.Signers = slices.DeleteFunc(slices.Clone(w.Signers), func(l link) bool { return l.npub() == in.Npub })
			return nil
		})
	})
	change("POST /api/v1/signin/relays", func(token string, in api.SignInChange) (any, error) {
		if in.Relays == nil {
			return nil, errors.New("the request is not valid")
		}
		list, err := checkRelays(*in.Relays)
		if err != nil {
			return nil, err
		}
		return struct{}{}, s.auth.change(token, func(w *ways) error { w.Relays = list; return nil })
	})
	change("POST /api/v1/signin/terminal", func(token string, in api.SignInChange) (any, error) {
		if in.Terminal == nil {
			return nil, errors.New("the request is not valid")
		}
		return struct{}{}, s.auth.change(token, func(w *ways) error { w.Terminal = *in.Terminal; return nil })
	})
	private("DELETE /api/v1/signin/sessions/{id}", func(_ http.ResponseWriter, r *http.Request) (any, error) {
		err := s.auth.signOut(r.PathValue("id"))
		if err == nil && s.node.Active() {
			go s.node.SpreadFiles(context.WithoutCancel(r.Context()))
		}
		return struct{}{}, err
	})
}

// watchSignIn takes over what the active machine sent (node/cluster.go).
func (s *Server) watchSignIn(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(2 * time.Second):
		}
		data, err := os.ReadFile(node.PeerSignIn)
		if err != nil {
			continue
		}
		if err := errors.Join(s.auth.merge(data), os.Remove(node.PeerSignIn)); err != nil {
			log.Printf("sign-in of the active machine: %v", err)
		}
	}
}
