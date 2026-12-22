package pack

// A store is a list of packages behind an address, signed with a key that the
// node remembers when the store is added. Its publisher makes it with
// `raitaro store make`; any web server can hand it out.

import (
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
)

const (
	StoreFile    = "store.json"
	storePrefix  = "raitaro-store-1\n" // a signature for this and nothing else
	MaxStoreApps = 300
)

type Store struct {
	Name string     `json:"name"`
	Key  string     `json:"key"`  // ed25519, base64 without padding, as in an address
	Time int64      `json:"time"` // a node takes no list that is older than the one it has
	Apps []StoreApp `json:"apps"`
}

type StoreApp struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Version string `json:"version"`
	Sum     string `json:"sum"` // see Package.Sum; the file is ID-SUM.tar next to the list
}

func (a StoreApp) File() string { return a.ID + "-" + a.Sum + ".tar" }

// ID names a store by its key: the address may change.
func (s *Store) ID() string { return StoreID(s.Key) }

func StoreID(key string) string {
	h := sha256.Sum256([]byte(key))
	return hex.EncodeToString(h[:5])
}

func SignStore(s Store, key ed25519.PrivateKey) (list, sig []byte, err error) {
	s.Key = base64.RawURLEncoding.EncodeToString(key.Public().(ed25519.PublicKey))
	if list, err = json.MarshalIndent(s, "", " "); err != nil {
		return nil, nil, err
	}
	if _, err := parseStore(list); err != nil {
		return nil, nil, err
	}
	return list, []byte(base64.StdEncoding.EncodeToString(ed25519.Sign(key, append([]byte(storePrefix), list...))) + "\n"), nil
}

// ReadStore checks a list against its signature. want is the key it must have,
// empty for a store that nobody knows yet.
func ReadStore(list, sig []byte, want string) (*Store, error) {
	s, err := parseStore(list)
	if err != nil {
		return nil, err
	}
	if want != "" && s.Key != want {
		return nil, errors.New("the store has another key than before")
	}
	key, _ := base64.RawURLEncoding.DecodeString(s.Key)
	raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(string(sig)))
	if err != nil || !ed25519.Verify(key, append([]byte(storePrefix), list...), raw) {
		return nil, errors.New("the signature of the store is wrong")
	}
	return s, nil
}

func parseStore(list []byte) (*Store, error) {
	s := &Store{}
	if json.Unmarshal(list, s) != nil {
		return nil, errors.New("this is not a store")
	}
	if key, err := base64.RawURLEncoding.DecodeString(s.Key); err != nil || len(key) != ed25519.PublicKeySize {
		return nil, errors.New("this is not a store")
	}
	if !plain(s.Name, 60) || len(s.Apps) > MaxStoreApps {
		return nil, errors.New("the store needs a name and has at most 300 apps")
	}
	seen := map[string]bool{}
	for _, a := range s.Apps {
		sum, err := hex.DecodeString(a.Sum)
		if !idRe.MatchString(a.ID) || seen[a.ID] || err != nil || len(sum) != sha256.Size || strings.ToLower(a.Sum) != a.Sum || !plain(a.Name, 60) || !plain(a.Version, 40) {
			return nil, fmt.Errorf("the store has a bad entry (%.40q)", a.ID)
		}
		seen[a.ID] = true
	}
	return s, nil
}

func plain(s string, most int) bool {
	return s != "" && len([]rune(s)) <= most && !slices.ContainsFunc([]rune(s), func(r rune) bool {
		return r < ' ' || r == 0x7f || r >= 0x202a && r <= 0x202e || r >= 0x2066 && r <= 0x2069
	})
}
