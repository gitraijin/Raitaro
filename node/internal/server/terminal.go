package server

// The terminal in the browser. It gives what a login over ssh gives, so a
// session alone does not open it: it has to be switched on, and whoever opens
// one confirms with the password, the authenticator app or the signer app.

import (
	"context"
	"errors"
	"log"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/coder/websocket"

	"raitaro/internal/api"
	"raitaro/internal/node"
)

func (s *Server) terminalAllowed(token string) error {
	s.auth.mu.Lock()
	on := s.auth.state.Ways.Terminal
	s.auth.mu.Unlock()
	if !on {
		return errors.New("the terminal is off; switch it on under Settings, Sign-in")
	}
	return s.auth.confirmed(token)
}

func (s *Server) terminalRoutes(mux *http.ServeMux, private func(string, handler)) {
	private("GET /api/v1/terminal", func(_ http.ResponseWriter, r *http.Request) (any, error) {
		s.auth.mu.Lock()
		w := s.auth.state.Ways
		s.auth.mu.Unlock()
		out := api.Terminal{On: w.Terminal, Allowed: s.terminalAllowed(tokenOf(r)) == nil, Hosts: append([]api.TerminalHost{}, w.Hosts...), Gate: w.Gate, Machines: []api.TerminalMachine{}}
		if c := s.node.Status(r.Context()).Cluster; c != nil {
			for _, m := range c.Members {
				if m.Role != "witness" {
					out.Machines = append(out.Machines, api.TerminalMachine{ID: m.ID, Name: m.Name, Online: m.Online})
				}
			}
		}
		if w.Terminal {
			out.Key, _ = node.TerminalKey(r.Context())
		}
		return out, nil
	})
	private("POST /api/v1/terminal", func(_ http.ResponseWriter, r *http.Request) (any, error) {
		if s.node.Cluster() != nil && !s.node.Active() {
			return nil, errors.New("change this on the active machine; the others take it over")
		}
		in, err := read[api.Terminal](r)
		if err != nil {
			return nil, err
		}
		if len(in.Hosts) > 50 {
			return nil, errors.New("fifty machines are enough")
		}
		for i := range in.Hosts {
			h := &in.Hosts[i]
			if h.Name, h.Target = strings.TrimSpace(h.Name), strings.TrimSpace(h.Target); h.Name == "" {
				h.Name = h.Target
			}
			if err := node.CheckHost(h.Target); err != nil || len(h.Name) > 60 {
				return nil, errors.Join(err)
			}
		}
		if in.Gate.URL != "" && !strings.HasPrefix(in.Gate.URL, "https://") {
			return nil, errors.New("the address of the gate begins with https://")
		}
		in.Gate.URL = strings.TrimRight(in.Gate.URL, "/")
		token := tokenOf(r)
		if err := s.terminalAllowed(token); err != nil {
			return nil, err
		}
		return struct{}{}, s.auth.change(token, func(w *ways) error { w.Hosts, w.Gate = in.Hosts, in.Gate; return nil })
	})
	// No JSON here: a WebSocket. Accept refuses other origins.
	mux.HandleFunc("GET /api/v1/terminal/open", func(w http.ResponseWriter, r *http.Request) {
		token := tokenOf(r)
		if !s.auth.valid(token) {
			http.Error(w, "not paired", http.StatusUnauthorized)
			return
		}
		if err := s.terminalAllowed(token); err != nil {
			http.Error(w, err.Error(), http.StatusForbidden)
			return
		}
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer c.CloseNow()
		if err := s.terminal(r, c, token); err != nil {
			c.Close(websocket.StatusInternalError, err.Error()[:min(len(err.Error()), 120)])
			return
		}
		c.Close(websocket.StatusNormalClosure, "")
	})
}

func (s *Server) terminal(r *http.Request, c *websocket.Conn, token string) error {
	ctx, cancel := context.WithCancel(context.WithoutCancel(r.Context()))
	defer cancel()
	go func() { // signing out ends it, and so does switching the terminal off
		for ctx.Err() == nil {
			s.auth.mu.Lock()
			on := s.auth.state.Ways.Terminal
			s.auth.mu.Unlock()
			if !on || !s.auth.valid(token) {
				cancel()
			}
			select {
			case <-ctx.Done():
			case <-time.After(3 * time.Second):
			}
		}
	}()
	q := r.URL.Query()
	cols, _ := strconv.ParseUint(q.Get("cols"), 10, 16)
	rows, _ := strconv.ParseUint(q.Get("rows"), 10, 16)
	sh := node.Shell{Cols: uint16(cols), Rows: uint16(rows)}
	where := cmp(q.Get("host"), cmp(q.Get("machine"), "this machine"))
	log.Printf("terminal to %s opened from %s", where, r.RemoteAddr)
	defer log.Printf("terminal to %s closed", where)
	if m := q.Get("machine"); m != "" && !s.isSelf(r.Context(), m) {
		return s.node.RemoteShell(ctx, c, m, sh.Cols, sh.Rows)
	}
	if name := q.Get("host"); name != "" {
		s.auth.mu.Lock()
		w := s.auth.state.Ways
		s.auth.mu.Unlock()
		i := slices.IndexFunc(w.Hosts, func(h api.TerminalHost) bool { return h.Target == name })
		if i < 0 {
			return errors.New("there is no such machine in the list")
		}
		sh.Host, sh.Gate = w.Hosts[i], w.Gate
	}
	return node.RunShell(ctx, c, sh)
}

func (s *Server) isSelf(ctx context.Context, id string) bool {
	c := s.node.Status(ctx).Cluster
	return c == nil || slices.ContainsFunc(c.Members, func(m api.Member) bool { return m.Self && m.ID == id })
}

func cmp(a, b string) string {
	if a != "" {
		return a
	}
	return b
}
