package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"fiatjaf.com/nostr"
)

// The command line talks to the running service over a unix socket in the
// state folder (root only), so the service stays the only writer of state.

type ctlRequest struct {
	Cmd  string            `json:"cmd"`
	Args map[string]string `json:"args"`
}

type ctlResponse struct {
	Error string `json:"error,omitempty"`
	Data  any    `json:"data,omitempty"`
}

func socketPath(stateDir string) string { return filepath.Join(stateDir, "control.sock") }

func (s *Service) serveControl() error {
	path := socketPath(s.cfg.StateDir)
	os.Remove(path)
	l, err := net.Listen("unix", path)
	if err != nil {
		return err
	}
	os.Chmod(path, 0o600)
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				log.Printf("control: %v", err)
				return
			}
			go s.control(c)
		}
	}()
	return nil
}

func (s *Service) control(c net.Conn) {
	defer c.Close()
	c.SetDeadline(time.Now().Add(30 * time.Second))
	var req ctlRequest
	if err := json.NewDecoder(bufio.NewReader(c)).Decode(&req); err != nil {
		return
	}
	data, err := s.command(req)
	res := ctlResponse{Data: data}
	if err != nil {
		res.Error = err.Error()
	}
	json.NewEncoder(c).Encode(res)
}

// ConnView is a connection as the command line shows it.
type ConnView struct {
	Connection
	Active   bool   `json:"active"`
	LeftSat  int64  `json:"left_sat"`
	Renews   int64  `json:"renews_at"`
	URI      string `json:"uri,omitempty"` // only right after "new"
	Payments int    `json:"payments"`
}

func (s *Service) view(c Connection) ConnView {
	now := time.Now()
	c.rollover(now)
	v := ConnView{Connection: c, Active: c.active(now), LeftSat: c.leftMsat() / 1000}
	if c.Period != "never" {
		v.Renews = renewsAt(c.Period, periodStart(c.Period, now))
	}
	for _, e := range s.store.entries(c.ID) {
		if e.Type == "outgoing" && e.State == "settled" {
			v.Payments++
		}
	}
	return v
}

func (s *Service) command(req ctlRequest) (any, error) {
	a := req.Args
	switch req.Cmd {
	case "new":
		name := strings.TrimSpace(a["name"])
		if name == "" {
			return nil, errors.New("a name is needed (which app is this for?)")
		}
		period := a["period"]
		if period == "" {
			period = "daily"
		}
		if !slices.Contains(periods, period) {
			return nil, fmt.Errorf("period must be one of %s", strings.Join(periods, ", "))
		}
		var budget, maxPay, expires int64
		fmt.Sscan(a["budget"], &budget)
		fmt.Sscan(a["max_payment"], &maxPay)
		fmt.Sscan(a["expires"], &expires)
		methods := allMethods
		if a["receive_only"] == "1" {
			methods, budget, maxPay = receiveMethods, 0, 0
		} else if budget <= 0 {
			return nil, errors.New("a budget in sats is needed (or --receive-only)")
		}
		secret := nostr.Generate()
		c := &Connection{
			ID: randomHex(3), Name: name, Pubkey: secret.Public(), Methods: slices.Clone(methods),
			BudgetSat: budget, Period: period, MaxPaymentSat: maxPay,
			CreatedAt: time.Now().Unix(), ExpiresAt: expires,
		}
		c.rollover(time.Now())
		if err := s.store.add(c); err != nil {
			return nil, err
		}
		log.Printf("control: connection %s (%s) created", c.ID, c.Name)
		v := s.view(*c)
		v.URI = s.uri(secret)
		return v, nil

	case "list":
		var out []ConnView
		for _, c := range s.store.connections() {
			if c.Revoked && a["all"] != "1" {
				continue
			}
			out = append(out, s.view(c))
		}
		return out, nil

	case "show":
		c, ok := s.store.byID(a["id"])
		if !ok {
			return nil, fmt.Errorf("no connection %q", a["id"])
		}
		return map[string]any{"connection": s.view(c), "entries": firstN(s.store.entries(c.ID), 20)}, nil

	case "revoke":
		c, ok := s.store.byID(a["id"])
		if !ok {
			return nil, fmt.Errorf("no connection %q", a["id"])
		}
		s.store.update(c.Pubkey, func(c *Connection) error { c.Revoked = true; return nil })
		s.relay.drop(c.Pubkey)
		log.Printf("control: connection %s (%s) revoked", c.ID, c.Name)
		return s.view(c), nil

	case "resume":
		c, ok := s.store.byID(a["id"])
		if !ok {
			return nil, fmt.Errorf("no connection %q", a["id"])
		}
		if err := s.store.update(c.Pubkey, func(c *Connection) error { c.Paused = false; return nil }); err != nil {
			return nil, err
		}
		log.Printf("control: connection %s (%s) goes on", c.ID, c.Name)
		c, _ = s.store.byID(c.ID)
		return s.view(c), nil

	case "budget":
		c, ok := s.store.byID(a["id"])
		if !ok {
			return nil, fmt.Errorf("no connection %q", a["id"])
		}
		err := s.store.update(c.Pubkey, func(c *Connection) error {
			if v, ok := a["budget"]; ok {
				fmt.Sscan(v, &c.BudgetSat)
			}
			if v, ok := a["max_payment"]; ok {
				fmt.Sscan(v, &c.MaxPaymentSat)
			}
			if v, ok := a["period"]; ok {
				if !slices.Contains(periods, v) {
					return fmt.Errorf("period must be one of %s", strings.Join(periods, ", "))
				}
				c.Period = v
				c.PeriodStart = 0
				c.rollover(time.Now())
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
		c, _ = s.store.byID(c.ID)
		return s.view(c), nil

	case "log":
		id := ""
		if a["id"] != "" {
			c, ok := s.store.byID(a["id"])
			if !ok {
				return nil, fmt.Errorf("no connection %q", a["id"])
			}
			id = c.ID
		}
		return firstN(s.store.entries(id), 50), nil
	}
	return nil, fmt.Errorf("unknown command %q", req.Cmd)
}

func firstN(e []Entry, n int) []Entry {
	if len(e) > n {
		return e[:n]
	}
	return e
}

// call sends a command to the running service.
func call(stateDir, cmd string, args map[string]string, out any) error {
	c, err := net.DialTimeout("unix", socketPath(stateDir), 3*time.Second)
	if err != nil {
		return fmt.Errorf("the service is not running (%v)", err)
	}
	defer c.Close()
	c.SetDeadline(time.Now().Add(30 * time.Second))
	if err := json.NewEncoder(c).Encode(ctlRequest{Cmd: cmd, Args: args}); err != nil {
		return err
	}
	var res struct {
		Error string          `json:"error"`
		Data  json.RawMessage `json:"data"`
	}
	if err := json.NewDecoder(c).Decode(&res); err != nil {
		return err
	}
	if res.Error != "" {
		return errors.New(res.Error)
	}
	if out != nil {
		return json.Unmarshal(res.Data, out)
	}
	return nil
}
