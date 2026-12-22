package server

// Ways into the node besides the code on its console: a password with a code
// from an authenticator app, and a Nostr signer app. The console code stays the
// way that always works, for whoever stands in front of the machine; that is
// also how a lost phone or password is replaced ("raitaro signin reset").
//
// A browser stays signed in for a month. What gives more than the apps do --
// the terminal, new ways to sign in, switching off -- asks once more (confirm), as
// a stolen session must not be enough for that. The console code counts there, too.

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha1"
	"crypto/subtle"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"golang.org/x/crypto/scrypt"
	"rsc.io/qr"

	"raitaro/internal/api"
)

const (
	confirmLife   = 10 * time.Minute
	minPassword   = 10
	recoveryCodes = 8
	maxDelay      = 5 * time.Minute
)

var (
	errSignIn  = errors.New("the password or the code is not right")
	errConfirm = errors.New("confirm that it is you") // known to the web, which then asks
)

// ways is what the user has set up. In a cluster the standbys take it over from
// the active machine, the newer one counts.
type ways struct {
	Changed  int64              `json:"changed,omitempty"` // unix milliseconds
	Password string             `json:"password,omitempty"`
	TOTP     string             `json:"totp,omitempty"`
	Recovery []string           `json:"recovery,omitempty"` // hashes
	Signers  []link             `json:"signers,omitempty"`
	Relays   []string           `json:"relays,omitempty"`
	Terminal bool               `json:"terminal,omitempty"`
	Hosts    []api.TerminalHost `json:"hosts,omitempty"`
	Gate     api.GateClient     `json:"gate"`
}

// attempts slows down whoever guesses: each wrong one doubles the wait.
type attempts struct {
	until time.Time
	wrong int
}

func hashPassword(password string) string {
	salt := make([]byte, 16)
	rand.Read(salt)
	return base64.RawStdEncoding.EncodeToString(salt) + "$" + base64.RawStdEncoding.EncodeToString(scryptKey(password, salt))
}

func scryptKey(password string, salt []byte) []byte {
	key, err := scrypt.Key([]byte(password), salt, 1<<15, 8, 1, 32)
	if err != nil {
		panic(err) // only with other parameters
	}
	return key
}

func passwordFits(stored, password string) bool {
	a, b, _ := strings.Cut(stored, "$")
	salt, err1 := base64.RawStdEncoding.DecodeString(a)
	want, err2 := base64.RawStdEncoding.DecodeString(b)
	return err1 == nil && err2 == nil && len(want) == 32 && subtle.ConstantTimeCompare(scryptKey(password, salt), want) == 1
}

// totp is RFC 6238 as every authenticator app has it: SHA-1, 30 seconds, 6 digits.
func totp(secret string, step int64) string {
	key, err := b32.DecodeString(secret)
	if err != nil {
		return ""
	}
	h := hmac.New(sha1.New, key)
	binary.Write(h, binary.BigEndian, step)
	sum := h.Sum(nil)
	n := binary.BigEndian.Uint32(sum[sum[19]&15:]) & 0x7fffffff
	return fmt.Sprintf("%06d", n%1000000)
}

// totpStep finds the step a code belongs to; one before and after count, too,
// as clocks differ.
func totpStep(secret, code string, now time.Time) (int64, bool) {
	at := now.Unix() / 30
	for _, step := range []int64{at, at - 1, at + 1} {
		if len(code) == 6 && subtle.ConstantTimeCompare([]byte(totp(secret, step)), []byte(code)) == 1 {
			return step, true
		}
	}
	return 0, false
}

// slow answers whether somebody may try now, and counts what went wrong.
func (a *auth) slow(remote string) error {
	now := a.now()
	if t := a.tries[senderKey(remote)]; now.Before(t.until) {
		return fmt.Errorf("too many attempts, wait %d seconds", int(t.until.Sub(now).Seconds())+1)
	}
	if now.Before(a.nextTry) {
		return errTooMany
	}
	a.nextTry = now.Add(200 * time.Millisecond) // everybody together
	return nil
}

func (a *auth) result(remote string, right bool) {
	key := senderKey(remote)
	if right {
		delete(a.tries, key)
		return
	}
	if len(a.tries) > maxSenders {
		clear(a.tries)
	}
	t := a.tries[key]
	t.wrong++
	t.until = a.now().Add(min(time.Second<<min(t.wrong-1, 20), maxDelay))
	a.tries[key] = t
}

// check looks at password and code. What is not set up is not asked for.
func (a *auth) check(password, code string) error {
	w := a.state.Ways
	ok := w.Password == "" || passwordFits(w.Password, password)
	if w.TOTP == "" || !ok {
		if !ok {
			return errSignIn
		}
		return nil
	}
	code = strings.ToUpper(strings.NewReplacer("-", "", " ", "").Replace(code))
	if code == "" {
		return errors.New("the code of the authenticator app is missing")
	}
	if step, ok := totpStep(w.TOTP, code, a.now()); ok && step > a.lastStep {
		a.lastStep = step // each code works once
		return nil
	}
	if i := slices.Index(w.Recovery, hash(code)); i >= 0 {
		a.state.Ways.Recovery = slices.Delete(slices.Clone(w.Recovery), i, i+1)
		return a.changed()
	}
	return errSignIn
}

// signIn opens a session with password and code.
func (a *auth) signIn(password, code, remote, device string) (string, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.state.Ways.Password == "" {
		return "", errors.New("there is no password; use the code on the node's screen")
	}
	if err := a.slow(remote); err != nil {
		return "", err
	}
	err := a.check(password, code)
	a.result(remote, err == nil)
	if err != nil {
		return "", err
	}
	return a.open(device)
}

// confirm: the one at the keys is still the one who signed in.
func (a *auth) confirm(token, password, code, remote string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if err := a.slow(remote); err != nil {
		return err
	}
	err := errSignIn
	if a.takeCode(code) {
		err = nil
	} else if w := a.state.Ways; w.Password != "" || w.TOTP != "" {
		err = a.check(password, code)
	}
	a.result(remote, err == nil)
	if err == nil {
		a.strong[hash(token)] = a.now().Add(confirmLife)
	}
	return err
}

func (a *auth) confirmed(token string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.now().Before(a.strong[hash(token)]) {
		return nil
	}
	return errConfirm
}

// change edits the ways to sign in.
func (a *auth) change(token string, f func(*ways) error) error {
	if err := a.confirmed(token); err != nil {
		return err
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	w := a.state.Ways
	if err := f(&w); err != nil {
		return err
	}
	a.state.Ways = w
	return a.changed()
}

func (a *auth) changed() error {
	a.state.Ways.Changed = max(a.now().UnixMilli(), a.state.Ways.Changed+1)
	return a.save()
}

func (a *auth) setPassword(token, password string) error {
	if password != "" && len([]rune(password)) < minPassword {
		return fmt.Errorf("a password needs at least %d characters", minPassword)
	}
	if len(password) > 1024 {
		return errors.New("this password is too long")
	}
	return a.change(token, func(w *ways) error {
		if w.Password = ""; password != "" {
			w.Password = hashPassword(password)
		}
		return nil
	})
}

// newTOTP makes a secret; it counts once a code of it was typed in.
func (a *auth) newTOTP(token, node string) (api.TOTP, error) {
	if err := a.confirmed(token); err != nil {
		return api.TOTP{}, err
	}
	raw := make([]byte, 20)
	rand.Read(raw)
	secret := b32.EncodeToString(raw)
	a.mu.Lock()
	a.newSecret = secret
	a.mu.Unlock()
	uri := "otpauth://totp/" + url.PathEscape("Raitaro:"+node) + "?secret=" + secret + "&issuer=Raitaro"
	return api.TOTP{Secret: secret, URI: uri, QR: qrImage(uri)}, nil
}

func (a *auth) setTOTP(token, code string) ([]string, error) {
	a.mu.Lock()
	secret := a.newSecret
	a.mu.Unlock()
	if secret == "" {
		return nil, errors.New("begin again: the QR code is not valid any more")
	}
	if _, ok := totpStep(secret, strings.ReplaceAll(code, " ", ""), a.now()); !ok {
		return nil, errors.New("this code does not fit. Does the clock of the phone run right?")
	}
	var codes, hashes []string
	for range recoveryCodes {
		c := newCode()
		codes = append(codes, c[:4]+"-"+c[4:])
		hashes = append(hashes, hash(c))
	}
	return codes, a.change(token, func(w *ways) error {
		a.newSecret = ""
		w.TOTP, w.Recovery = secret, hashes
		return nil
	})
}

func (a *auth) dropTOTP(token string) error {
	return a.change(token, func(w *ways) error { w.TOTP, w.Recovery = "", nil; return nil })
}

// reset is for the console: only the code there is left as a way in.
func (a *auth) reset() error {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.state.Ways = ways{Changed: a.state.Ways.Changed}
	clear(a.strong)
	return a.changed()
}

func (a *auth) overview(token string) api.SignIn {
	a.mu.Lock()
	defer a.mu.Unlock()
	w := a.state.Ways
	out := api.SignIn{Password: w.Password != "", TOTP: w.TOTP != "", Recovery: len(w.Recovery), Terminal: w.Terminal, Relays: w.relays(),
		Signers: []api.Signer{}, Sessions: []api.Session{}, Confirmed: a.now().Before(a.strong[hash(token)])}
	for _, l := range w.Signers {
		out.Signers = append(out.Signers, api.Signer{Name: l.Name, Npub: l.npub()})
	}
	for k, s := range a.state.Sessions {
		if a.live(k, s) {
			out.Sessions = append(out.Sessions, api.Session{ID: k[:16], Device: s.Device, App: s.App, Created: s.Created.Unix(), Current: k == hash(token)})
		}
	}
	slices.SortFunc(out.Sessions, func(x, y api.Session) int { return int(y.Created - x.Created) })
	return out
}

func (a *auth) signOut(id string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	for k, s := range a.state.Sessions {
		if len(id) == 16 && strings.HasPrefix(k, id) {
			a.state.Gone[k] = s.Expires
			delete(a.state.Sessions, k)
			delete(a.strong, k)
		}
	}
	return a.save()
}

// qrImage is a QR code as a data URL, black on white: some cameras want it so.
func qrImage(text string) string {
	c, err := qr.Encode(text, qr.M)
	if err != nil {
		return ""
	}
	var b strings.Builder
	fmt.Fprintf(&b, `<svg xmlns="http://www.w3.org/2000/svg" viewBox="-4 -4 %d %[1]d" shape-rendering="crispEdges"><path fill="#fff" d="M-4-4h%[1]dv%[1]dh-%[1]dz"/><path d="`, c.Size+8)
	for y := range c.Size {
		for x := range c.Size {
			if c.Black(x, y) {
				fmt.Fprintf(&b, "M%d %dh1v1h-1z", x, y)
			}
		}
	}
	b.WriteString(`"/></svg>`)
	return "data:image/svg+xml;base64," + base64.StdEncoding.EncodeToString([]byte(b.String()))
}

// device is how a session is called in the list: browser and system.
func device(r *http.Request) string {
	ua := r.UserAgent()
	find := func(names ...string) string {
		for _, n := range names {
			if key, name, _ := strings.Cut(n, "="); strings.Contains(ua, key) {
				return name
			}
		}
		return ""
	}
	browser := find("Firefox=Firefox", "Edg=Edge", "OPR=Opera", "Chrome=Chrome", "Safari=Safari")
	system := find("iPhone=iPhone", "iPad=iPad", "Android=Android", "Windows=Windows", "Mac OS=Mac", "Linux=Linux")
	return strings.Trim(browser+", "+system, ", ")
}

func randomHex(n int) string {
	b := make([]byte, n)
	rand.Read(b)
	return hex.EncodeToString(b)
}
