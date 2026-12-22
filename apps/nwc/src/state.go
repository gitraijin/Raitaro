package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"fiatjaf.com/nostr"
)

// Methods a connection can be allowed. "pay" connections get all of them,
// "receive" connections only what is needed to get paid.
var (
	allMethods     = []string{"pay_invoice", "get_balance", "get_budget", "get_info", "make_invoice", "lookup_invoice", "list_transactions"}
	receiveMethods = []string{"make_invoice", "lookup_invoice", "get_info"}
)

// Budget periods.
var periods = []string{"daily", "weekly", "monthly", "yearly", "never"}

// Connection is one app (one NWC link). Its secret is shown once when it is
// made and never stored: the service only knows the app's public key.
type Connection struct {
	ID      string       `json:"id"`
	Name    string       `json:"name"`
	Pubkey  nostr.PubKey `json:"pubkey"`
	Methods []string     `json:"methods"`
	// BudgetSat per Period: payments plus routing fees. 0 = may not pay.
	BudgetSat int64  `json:"budget_sat"`
	Period    string `json:"period"`
	// MaxPaymentSat: largest single payment (0 = only the budget limits).
	MaxPaymentSat int64 `json:"max_payment_sat"`
	// UsedMsat: paid (amount + fees) in the current period.
	UsedMsat int64 `json:"used_msat"`
	// ReservedMsat: held for payments in flight (amount + fee limit).
	ReservedMsat int64 `json:"reserved_msat"`
	PeriodStart  int64 `json:"period_start"`
	CreatedAt    int64 `json:"created_at"`
	LastUsed     int64 `json:"last_used"`
	// ExpiresAt: unix seconds after which the link stops working (0 = never).
	ExpiresAt int64 `json:"expires_at"`
	Revoked   bool  `json:"revoked"`
	// Paused: it came back from a backup, which does not know what was spent.
	Paused bool `json:"paused,omitempty"`
}

func (c *Connection) allows(method string) bool { return slices.Contains(c.Methods, method) }

// leftMsat: what may still be spent in this period (after rollover).
func (c *Connection) leftMsat() int64 {
	left := c.BudgetSat*1000 - c.UsedMsat - c.ReservedMsat
	if left < 0 {
		return 0
	}
	return left
}

func (c *Connection) active(now time.Time) bool {
	return !c.Revoked && !c.Paused && (c.ExpiresAt == 0 || now.Unix() < c.ExpiresAt)
}

// periodStart is when the budget period containing t began (local time).
func periodStart(period string, t time.Time) time.Time {
	y, m, d := t.Date()
	day := time.Date(y, m, d, 0, 0, 0, 0, t.Location())
	switch period {
	case "daily":
		return day
	case "weekly": // weeks start on Monday
		wd := (int(t.Weekday()) + 6) % 7
		return day.AddDate(0, 0, -wd)
	case "monthly":
		return time.Date(y, m, 1, 0, 0, 0, 0, t.Location())
	case "yearly":
		return time.Date(y, 1, 1, 0, 0, 0, 0, t.Location())
	}
	return time.Unix(0, 0)
}

// renewsAt is when the budget fills up again (0 for "never").
func renewsAt(period string, start time.Time) int64 {
	switch period {
	case "daily":
		return start.AddDate(0, 0, 1).Unix()
	case "weekly":
		return start.AddDate(0, 0, 7).Unix()
	case "monthly":
		return start.AddDate(0, 1, 0).Unix()
	case "yearly":
		return start.AddDate(1, 0, 0).Unix()
	}
	return 0
}

// rollover starts a new period if the current one is over.
func (c *Connection) rollover(now time.Time) {
	start := periodStart(c.Period, now).Unix()
	if c.PeriodStart != start {
		c.PeriodStart = start
		// ReservedMsat stays: those payments are still in flight.
		c.UsedMsat = 0
	}
}

// Entry is one line of the payment log (ledger.jsonl): a payment or invoice
// of one connection. Updates are appended; the last line per hash wins.
type Entry struct {
	Conn        string `json:"conn"`
	Type        string `json:"type"`  // "outgoing" | "incoming"
	State       string `json:"state"` // "pending" | "settled" | "failed"
	Invoice     string `json:"invoice,omitempty"`
	Description string `json:"description,omitempty"`
	DescHash    string `json:"description_hash,omitempty"`
	Preimage    string `json:"preimage,omitempty"`
	PaymentHash string `json:"payment_hash"`
	AmountMsat  int64  `json:"amount"`
	FeesMsat    int64  `json:"fees_paid"`
	// Reserved: budget held while an outgoing payment is in flight.
	ReservedMsat int64  `json:"reserved,omitempty"`
	CreatedAt    int64  `json:"created_at"`
	ExpiresAt    int64  `json:"expires_at,omitempty"`
	SettledAt    int64  `json:"settled_at,omitempty"`
	Error        string `json:"error,omitempty"`
}

type stateFile struct {
	ServiceKey  nostr.SecretKey `json:"service_key"`
	Connections []*Connection   `json:"connections"`
}

// Store keeps state.json (key + connections) and ledger.jsonl (payments).
type Store struct {
	dir string

	mu      sync.Mutex
	state   stateFile
	ledger  map[string]*Entry // payment hash -> latest entry
	order   []string          // hashes, oldest first
	ledgerF *os.File
}

func openStore(dir string) (*Store, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	s := &Store{dir: dir, ledger: map[string]*Entry{}}
	b, err := os.ReadFile(filepath.Join(dir, "state.json"))
	switch {
	case errors.Is(err, os.ErrNotExist):
		s.state.ServiceKey = nostr.Generate()
		if err := s.saveLocked(); err != nil {
			return nil, err
		}
	case err != nil:
		return nil, err
	default:
		if err := json.Unmarshal(b, &s.state); err != nil {
			return nil, fmt.Errorf("state.json: %w", err)
		}
	}
	lf := filepath.Join(dir, "ledger.jsonl")
	if f, err := os.Open(lf); err == nil {
		sc := bufio.NewScanner(f)
		sc.Buffer(make([]byte, 64<<10), 1<<20)
		for sc.Scan() {
			var e Entry
			if json.Unmarshal(sc.Bytes(), &e) == nil && e.PaymentHash != "" {
				s.index(&e)
			}
		}
		f.Close()
	}
	s.ledgerF, err = os.OpenFile(lf, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return nil, err
	}
	return s, nil
}

func (s *Store) index(e *Entry) {
	if _, ok := s.ledger[e.PaymentHash]; !ok {
		s.order = append(s.order, e.PaymentHash)
	}
	s.ledger[e.PaymentHash] = e
}

func (s *Store) serviceKey() nostr.SecretKey {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.state.ServiceKey
}

func (s *Store) saveLocked() error {
	b, err := json.MarshalIndent(s.state, "", "  ")
	if err != nil {
		return err
	}
	tmp := filepath.Join(s.dir, "state.json.tmp")
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, filepath.Join(s.dir, "state.json"))
}

// update runs fn on the connection with this pubkey under the lock and saves.
func (s *Store) update(pk nostr.PubKey, fn func(c *Connection) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, c := range s.state.Connections {
		if c.Pubkey == pk {
			if err := fn(c); err != nil {
				return err
			}
			return s.saveLocked()
		}
	}
	return errUnknownConnection
}

var errUnknownConnection = errors.New("unknown connection")

// connection returns a copy of the connection with this pubkey.
func (s *Store) connection(pk nostr.PubKey) (Connection, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, c := range s.state.Connections {
		if c.Pubkey == pk {
			return *c, true
		}
	}
	return Connection{}, false
}

func (s *Store) connections() []Connection {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Connection, 0, len(s.state.Connections))
	for _, c := range s.state.Connections {
		out = append(out, *c)
	}
	return out
}

// isClient: an active connection has this pubkey (the relay admits only these).
func (s *Store) isClient(pk nostr.PubKey) bool {
	c, ok := s.connection(pk)
	return ok && c.active(time.Now())
}

func (s *Store) add(c *Connection) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, o := range s.state.Connections {
		if o.ID == c.ID {
			return fmt.Errorf("id %s exists", c.ID)
		}
	}
	s.state.Connections = append(s.state.Connections, c)
	return s.saveLocked()
}

// byID finds a connection by id or unique name.
func (s *Store) byID(id string) (Connection, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var found []*Connection
	for _, c := range s.state.Connections {
		if c.ID == id {
			return *c, true
		}
		if c.Name == id {
			found = append(found, c)
		}
	}
	if len(found) == 1 {
		return *found[0], true
	}
	return Connection{}, false
}

// record appends a ledger entry (new or changed).
func (s *Store) record(e Entry) {
	s.mu.Lock()
	defer s.mu.Unlock()
	cp := e
	s.index(&cp)
	b, _ := json.Marshal(cp)
	s.ledgerF.Write(append(b, '\n'))
}

func (s *Store) entry(hash string) (Entry, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	e, ok := s.ledger[hash]
	if !ok {
		return Entry{}, false
	}
	return *e, true
}

// entries of one connection ("" = all), newest first.
func (s *Store) entries(conn string) []Entry {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []Entry
	for i := len(s.order) - 1; i >= 0; i-- {
		e := s.ledger[s.order[i]]
		if conn == "" || e.Conn == conn {
			out = append(out, *e)
		}
	}
	return out
}
