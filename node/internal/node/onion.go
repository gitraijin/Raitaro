package node

// lnd's onion address. Tor serves it from the image's torrc (HiddenServiceDir
// lndOnionDir, port 9735 to raitarod's gate), so incoming onion peers pass the
// gate like any other; raitarod tells lnd to announce the address. The key
// lives on the state partition (/var), which updates keep.
//
// A cluster leaves the onion out for now: each machine would have a key of its
// own, and peers would see the address change with every switchover.

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

const lndOnionDir = "/var/lib/tor/lnd-p2p"

var onionRe = regexp.MustCompile(`^[a-z2-7]{56}\.onion$`)

// lndOnion is the node's onion address for lnd, or "" while Tor has not made
// one yet.
func lndOnion() string {
	data, err := os.ReadFile(lndOnionDir + "/hostname")
	if err != nil {
		return ""
	}
	h := strings.TrimSpace(string(data))
	if !onionRe.MatchString(h) {
		return ""
	}
	return h
}

// torSecretKey turns lnd's onion key file ("ED25519-V3:" and the expanded
// key in base64, as Tor's ADD_ONION hands it out) into Tor's own
// hs_ed25519_secret_key file.
func torSecretKey(lndKey []byte) ([]byte, error) {
	v, ok := bytes.CutPrefix(bytes.TrimSpace(lndKey), []byte("ED25519-V3:"))
	if !ok {
		return nil, errors.New("not an lnd v3 onion key (encrypted keys are not supported)")
	}
	key, err := base64.StdEncoding.DecodeString(string(v))
	if err != nil || len(key) != 64 {
		return nil, errors.New("the onion key does not hold 64 bytes")
	}
	header := make([]byte, 32)
	copy(header, "== ed25519v1-secret: type0 ==")
	return append(header, key...), nil
}

// adoptOnionKey gives Tor the onion key of an imported lnd, so the node keeps
// its old onion address. No key file in dir: nothing to do.
func adoptOnionKey(ctx context.Context, dir string) (bool, error) {
	data, err := os.ReadFile(filepath.Join(dir, "v3_onion_private_key"))
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	secret, err := torSecretKey(data)
	if err != nil {
		return false, err
	}
	uid, gid, err := ids("debian-tor")
	if err != nil {
		return false, err
	}
	if err := os.MkdirAll(lndOnionDir, 0o700); err != nil {
		return false, err
	}
	if err := os.Chown(lndOnionDir, uid, gid); err != nil {
		return false, err
	}
	// Tor derives the public key and the hostname from the secret key.
	for _, f := range []string{"hostname", "hs_ed25519_public_key"} {
		os.Remove(filepath.Join(lndOnionDir, f))
	}
	if _, err := WriteFile(filepath.Join(lndOnionDir, "hs_ed25519_secret_key"), secret, 0o600, uid, gid); err != nil {
		return false, err
	}
	if err := systemctl(ctx, "restart", "tor@default.service"); err != nil {
		return false, fmt.Errorf("the onion key is in place, but Tor did not restart: %w", err)
	}
	return true, nil
}

// ImportOnion takes the onion key from the lnddir of an imported node -- for
// a node imported before the import did that itself.
func (n *Node) ImportOnion(ctx context.Context, dir string) (string, error) {
	s := n.Setup()
	if s == nil || !s.Wallet {
		return "", errors.New("import the wallet first")
	}
	if !filepath.IsAbs(dir) {
		return "", errors.New("give the folder as an absolute path")
	}
	ok, err := adoptOnionKey(ctx, dir)
	if err != nil {
		return "", err
	}
	if !ok {
		return "", fmt.Errorf("%s has no v3_onion_private_key", dir)
	}
	n.wake()
	return n.waitOnion(ctx), nil
}

func (n *Node) waitOnion(ctx context.Context) string {
	for range 30 {
		if h := lndOnion(); h != "" {
			return h
		}
		select {
		case <-ctx.Done():
			return ""
		case <-time.After(time.Second):
		}
	}
	return ""
}
