package server

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"maps"
	"net"
	"os"
	"strings"
	"sync"
	"time"

	"raitaro/internal/api"
	"raitaro/internal/node"
)

const (
	codeLife    = 10 * time.Minute
	sessionLife = 30 * 24 * time.Hour
	// No 0/O, 1/I/L, U: easy to read from a screen. 30 letters, 8 of them = 39 bits.
	codeLetters = "23456789ABCDEFGHJKMNPQRSTVWXYZ"

	// Pairing rate: one attempt per second per sender, and at most ten per
	// second for everybody together. The calculation: a code has 30^8, about
	// 2^39, possibilities and lives ten minutes. Ten attempts per second are
	// at most 6000 attempts per code, so the chance of hitting it by luck
	// stays below one in a hundred million; per sender it is 600 attempts,
	// ten times smaller still. One device in the LAN with wrong codes can
	// neither guess the code nor block the pairing for the others.
	maxTogether = 10
	maxSenders  = 4096
)

var errCode = errors.New("this code is not valid (any more), look at the console for a new one")
var errTooMany = errors.New("too many attempts, wait a second")

// auth: whoever can read the node's console may pair a browser. A pairing code
// works once and briefly; the browser then holds a session token, of which only
// the hash is stored.
type auth struct {
	mu      sync.Mutex
	path    string
	code    string
	expires time.Time
	window  time.Time            // end of the current second for everybody together
	used    int                  // attempts inside the current second
	senders map[string]time.Time // sender -> earliest time of its next attempt
	state   authState
	now     func() time.Time

	// see signin.go
	tries     map[string]attempts
	nextTry   time.Time
	nextAsk   time.Time
	strong    map[string]time.Time // sha256(token) -> until when it counts as confirmed
	lastStep  int64                // of the authenticator code used last
	newSecret string               // of an authenticator app that is being set up
}

// authState is what is stored. In a cluster the standbys take it over from the
// active machine (merge), so that a browser stays signed in after a switch.
type authState struct {
	Sessions map[string]session   `json:"sessions"` // sha256(token) ->
	Gone     map[string]time.Time `json:"gone"`     // signed out, until they would have ended
	Since    time.Time            `json:"since"`    // sessions from before that do not count
	Ways     ways                 `json:"ways"`
}

type session struct {
	Expires time.Time `json:"expires"`
	Created time.Time `json:"created"`
	Device  string    `json:"device,omitempty"`
	App     string    `json:"app,omitempty"` // good for this app only, see appgate.go
}

func newAuth(path string) (*auth, error) {
	a := &auth{path: path, senders: map[string]time.Time{}, tries: map[string]attempts{}, strong: map[string]time.Time{}, now: time.Now,
		state: authState{Sessions: map[string]session{}, Gone: map[string]time.Time{}}}
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return a, nil
	}
	if err != nil {
		return nil, err
	}
	a.state, err = readAuthState(data)
	return a, err
}

func readAuthState(data []byte) (authState, error) {
	s := authState{}
	var old map[string]time.Time // until 0.3: only when each session ends
	if json.Unmarshal(data, &old) == nil {
		s.Sessions = map[string]session{}
		for k, end := range old {
			s.Sessions[k] = session{Expires: end, Created: end.Add(-sessionLife)}
		}
	} else if err := json.Unmarshal(data, &s); err != nil {
		return s, err
	}
	if s.Sessions == nil {
		s.Sessions = map[string]session{}
	}
	if s.Gone == nil {
		s.Gone = map[string]time.Time{}
	}
	return s, nil
}

// merge takes over what the active machine has. Sessions of both count, except
// those that one of them has ended.
func (a *auth) merge(data []byte) error {
	in, err := readAuthState(data)
	if err != nil {
		return err
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	s := &a.state
	if in.Since.After(s.Since) {
		s.Since = in.Since
	}
	if in.Ways.Changed > s.Ways.Changed {
		s.Ways = in.Ways
	}
	maps.Copy(s.Gone, in.Gone)
	maps.Copy(s.Sessions, in.Sessions)
	maps.DeleteFunc(s.Sessions, func(k string, x session) bool { return !a.live(k, x) })
	return a.save()
}

func (a *auth) live(key string, s session) bool {
	_, gone := a.state.Gone[key]
	return !gone && a.now().Before(s.Expires) && !s.Created.Before(a.state.Since)
}

// pairing returns the current code, or makes one.
func (a *auth) pairing(fresh bool) api.Pairing {
	a.mu.Lock()
	defer a.mu.Unlock()
	if fresh || a.code == "" || a.now().After(a.expires.Add(-time.Minute)) {
		a.code = newCode()
		a.expires = a.now().Add(codeLife)
	}
	return api.Pairing{Code: a.code, Expires: a.expires.Unix()}
}

func newCode() string {
	var out []byte
	b := make([]byte, 1)
	for len(out) < 8 {
		rand.Read(b)
		if int(b[0]) < 256/len(codeLetters)*len(codeLetters) { // no modulo bias
			out = append(out, codeLetters[int(b[0])%len(codeLetters)])
		}
	}
	return string(out)
}

// pair trades a code for a session token. Every sender gets one attempt per
// second and everybody together at most ten per second, so a code cannot be
// guessed while it lives (see the calculation above) and one device with
// wrong codes cannot slow the pairing down for the others.
func (a *auth) pair(code, remote, device string) (string, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	now := a.now()
	sender := senderKey(remote)
	if next, ok := a.senders[sender]; ok && now.Before(next) {
		return "", errTooMany
	}
	if !now.Before(a.window) {
		a.window = now.Add(time.Second)
		a.used = 0
	}
	if a.used >= maxTogether {
		return "", errTooMany
	}
	a.used++
	a.senders[sender] = now.Add(time.Second)
	a.trim(now)
	if !a.takeCode(code) {
		return "", errCode
	}
	token, err := a.open(device)
	a.strong[hash(token)] = now.Add(confirmLife) // whoever has just read the console
	return token, err
}

// takeCode uses up the code of the console, if it is the right one.
func (a *auth) takeCode(code string) bool {
	code = strings.ToUpper(strings.NewReplacer("-", "", " ", "").Replace(code))
	if a.code == "" || a.now().After(a.expires) || subtle.ConstantTimeCompare([]byte(code), []byte(a.code)) != 1 {
		return false
	}
	a.code = ""
	return true
}

// open begins a session and returns its token.
func (a *auth) open(device string) (string, error) {
	token, now := randomHex(32), a.now()
	maps.DeleteFunc(a.state.Sessions, func(k string, s session) bool { return !a.live(k, s) })
	maps.DeleteFunc(a.state.Gone, func(_ string, end time.Time) bool { return now.After(end) })
	a.state.Sessions[hash(token)] = session{Expires: now.Add(sessionLife), Created: now, Device: device}
	return token, a.save()
}

// senderKey names one sender by its address: an IPv4 address as it is, an
// IPv6 address reduced to its /64, so a device cannot get a fresh limit by
// using another address of the same subnet.
func senderKey(remote string) string {
	host, _, err := net.SplitHostPort(remote)
	if err != nil {
		host = remote
	}
	if ip := net.ParseIP(host); ip != nil && ip.To4() == nil {
		return ip.Mask(net.CIDRMask(64, 128)).String()
	}
	return host
}

// trim keeps the sender table from eating memory: entries whose second has
// passed fall out, and a table that somehow grew is cut back to the oldest
// entries that still matter.
func (a *auth) trim(now time.Time) {
	for s, next := range a.senders {
		if !now.Before(next) {
			delete(a.senders, s)
		}
	}
	for len(a.senders) > maxSenders {
		oldest := ""
		var when time.Time
		for s, next := range a.senders {
			if oldest == "" || next.Before(when) {
				oldest, when = s, next
			}
		}
		delete(a.senders, oldest)
	}
}

func (a *auth) valid(token string) bool {
	if token == "" {
		return false
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	s, ok := a.state.Sessions[hash(token)]
	return ok && a.live(hash(token), s)
}

// revokeAll signs out every browser.
func (a *auth) revokeAll() error {
	a.mu.Lock()
	defer a.mu.Unlock()
	clear(a.state.Sessions)
	clear(a.strong)
	a.state.Since = a.now()
	return a.save()
}

func (a *auth) save() error {
	data, err := json.Marshal(a.state)
	if err != nil {
		return err
	}
	_, err = node.WriteFile(a.path, data, 0o600, os.Getuid(), os.Getgid())
	return err
}

func hash(token string) string {
	h := sha256.Sum256([]byte(token))
	return hex.EncodeToString(h[:])
}
