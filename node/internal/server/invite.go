package server

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/tls"
	"encoding/base32"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"raitaro/internal/api"
	"raitaro/internal/node"
)

// An invitation lets one new machine into the cluster. The code says where to
// go, proves that the new machine was invited, and pins the certificate of the
// inviting machine, so nobody in between can read the secrets.
//
//	10.0.0.5/TOKEN/FINGERPRINT   (both 128 bits, base32)

const inviteLife = 15 * time.Minute

var joinPort = "443" // tests use another one

var b32 = base32.StdEncoding.WithPadding(base32.NoPadding)

type invites struct {
	mu      sync.Mutex
	token   string
	expires time.Time
	now     func() time.Time
}

func (i *invites) create(address string, cert []byte) api.Invite {
	raw := make([]byte, 16)
	rand.Read(raw)
	i.mu.Lock()
	defer i.mu.Unlock()
	i.token, i.expires = b32.EncodeToString(raw), i.now().Add(inviteLife)
	fp := sha256.Sum256(cert)
	return api.Invite{Code: address + "/" + i.token + "/" + b32.EncodeToString(fp[:16]), Expires: i.expires.Unix()}
}

// take uses the token up, whatever happens afterwards.
func (i *invites) take(token string) bool {
	i.mu.Lock()
	defer i.mu.Unlock()
	if i.token == "" || i.now().After(i.expires) || subtle.ConstantTimeCompare([]byte(token), []byte(i.token)) != 1 {
		return false
	}
	i.token = ""
	return true
}

func parseInvite(code string) (address, token string, fp []byte, err error) {
	parts := strings.Split(strings.TrimSpace(code), "/")
	if len(parts) == 3 && net.ParseIP(parts[0]) != nil {
		if fp, err = b32.DecodeString(strings.ToUpper(parts[2])); err == nil && len(fp) == 16 && len(parts[1]) == 26 {
			return parts[0], strings.ToUpper(parts[1]), fp, nil
		}
	}
	return "", "", nil, errors.New("this is not an invitation, get one with: raitaro cluster invite")
}

// sendJoin talks to the inviting machine and to nobody else.
func sendJoin(ctx context.Context, address string, fp []byte, r node.JoinRequest) (*node.JoinReply, error) {
	client := &http.Client{Timeout: 30 * time.Second, Transport: &http.Transport{DisableKeepAlives: true, TLSClientConfig: &tls.Config{
		MinVersion:         tls.VersionTLS13,
		InsecureSkipVerify: true, // replaced by the stricter check below
		VerifyConnection: func(s tls.ConnectionState) error {
			got := sha256.Sum256(s.PeerCertificates[0].Raw)
			if subtle.ConstantTimeCompare(got[:16], fp) != 1 {
				return errors.New("wrong certificate")
			}
			return nil
		},
	}}}
	body, err := json.Marshal(r)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, "POST", "https://"+net.JoinHostPort(address, joinPort)+"/api/v1/cluster/join", bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	res, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("cannot reach the inviting machine safely: %w", err)
	}
	defer res.Body.Close()
	data, err := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	if err != nil {
		return nil, err
	}
	if res.StatusCode != http.StatusOK {
		var e api.Error
		json.Unmarshal(data, &e)
		return nil, fmt.Errorf("the inviting machine refused: %s", e.Error)
	}
	out := &node.JoinReply{}
	return out, json.Unmarshal(data, out)
}
