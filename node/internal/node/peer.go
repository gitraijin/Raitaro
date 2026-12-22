package node

import (
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"time"

	"raitaro/internal/api"
)

// The peer API: what members ask each other, inside WireGuard only, with a
// shared password that a witness does not have.

func callPeer(ctx context.Context, c *Cluster, m Member, method, path string, in, out any) error {
	var body io.Reader
	if in != nil {
		data, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method, "http://"+net.JoinHostPort(m.Addr, peerPort)+path, body)
	if err != nil {
		return err
	}
	req.SetBasicAuth("raitaro", c.Secrets.Peer)
	res, err := (&http.Client{Timeout: 2 * time.Minute}).Do(req)
	if err != nil {
		return fmt.Errorf("%s is not answering", m.Name)
	}
	defer res.Body.Close()
	data, err := io.ReadAll(io.LimitReader(res.Body, 4<<20))
	if err != nil {
		return err
	}
	if res.StatusCode != http.StatusOK {
		return errors.New(string(bytes.TrimSpace(data)))
	}
	if out == nil {
		return nil
	}
	return json.Unmarshal(data, out)
}

func (n *Node) peerHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /files", func(w http.ResponseWriter, r *http.Request) {
		if !n.Active() {
			http.Error(w, "not active", http.StatusConflict)
			return
		}
		json.NewEncoder(w).Encode(sharedFileData())
	})
	mux.HandleFunc("POST /switchover", func(w http.ResponseWriter, r *http.Request) {
		var in struct{ To string }
		if err := json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&in); err != nil {
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		if err := n.Switchover(r.Context(), in.To); err != nil {
			http.Error(w, err.Error(), http.StatusConflict)
		}
	})
	n.peerApps(mux)
	n.peerCopies(mux)
	mux.HandleFunc("GET /terminal", n.peerTerminal)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c := n.Cluster()
		_, password, _ := r.BasicAuth()
		if c == nil || c.Secrets == nil || subtle.ConstantTimeCompare([]byte(password), []byte(c.Secrets.Peer)) != 1 {
			http.Error(w, "no", http.StatusUnauthorized)
			return
		}
		mux.ServeHTTP(w, r)
	})
}

// runPeer listens once there is a cluster, and again if listening ends.
func (n *Node) runPeer(ctx context.Context) {
	for ctx.Err() == nil {
		if c := n.Cluster(); c != nil && c.Secrets != nil {
			if l, err := net.Listen("tcp", net.JoinHostPort(c.self().Addr, peerPort)); err == nil {
				s := &http.Server{Handler: n.peerHandler(), ReadHeaderTimeout: 5 * time.Second}
				stop := context.AfterFunc(ctx, func() { s.Close() })
				s.Serve(l)
				stop()
			}
		}
		select {
		case <-ctx.Done():
		case <-time.After(2 * time.Second):
		}
	}
}

// peerApps: what members ask each other about apps (place.go, appdata.go).
func (n *Node) peerApps(mux *http.ServeMux) {
	handle := func(pattern string, h func(r *http.Request) (any, error)) {
		mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
			out, err := h(r)
			if err != nil {
				http.Error(w, err.Error(), http.StatusConflict)
				return
			}
			json.NewEncoder(w).Encode(out)
		})
	}
	body := func(r *http.Request, v any) error {
		return json.NewDecoder(io.LimitReader(r.Body, 4<<20)).Decode(v)
	}
	handle("GET /resources", func(*http.Request) (any, error) { return n.localResources(), nil })
	handle("POST /lightning/{action}", func(r *http.Request) (any, error) {
		var in api.LightningRequest
		if err := body(r, &in); err != nil {
			return nil, err
		}
		ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 105*time.Second)
		defer cancel()
		return n.localLightning(ctx, r.PathValue("action"), in)
	})
	handle("GET /storage", func(*http.Request) (any, error) { return n.localStorage(), nil })
	handle("POST /storage/{action}", func(r *http.Request) (any, error) {
		var in api.StorageRequest
		if err := body(r, &in); err != nil {
			return nil, err
		}
		return n.localStorageAction(r.Context(), r.PathValue("action"), in)
	})
	handle("POST /notify", func(r *http.Request) (any, error) {
		var in api.Notify
		if err := body(r, &in); err != nil {
			return nil, err
		}
		err := setNotify(in)
		n.SpreadFiles(r.Context())
		return struct{}{}, err
	})
	handle("POST /desk", func(r *http.Request) (any, error) {
		var in json.RawMessage
		if err := body(r, &in); err != nil {
			return nil, err
		}
		err := saveDesk(in)
		go n.SpreadFiles(context.WithoutCancel(r.Context()))
		return struct{}{}, err
	})
	handle("POST /release/{action}", func(r *http.Request) (any, error) {
		var in api.UpdateAction
		if err := body(r, &in); err != nil {
			return nil, err
		}
		return struct{}{}, n.localUpdateAction(r.Context(), r.PathValue("action"), in)
	})
	handle("GET /notices", func(*http.Request) (any, error) { return readNotices(), nil })
	handle("POST /stores/{action}", func(r *http.Request) (any, error) {
		var in api.StoreRequest
		if err := body(r, &in); err != nil {
			return nil, err
		}
		return struct{}{}, n.localStoreAction(r.Context(), r.PathValue("action"), in)
	})
	handle("POST /files/pull", func(r *http.Request) (any, error) {
		return struct{}{}, pullSharedFiles(r.Context(), n.Cluster())
	})
	handle("GET /backup", func(*http.Request) (any, error) { return n.localBackupState(), nil })
	handle("POST /backup/{action}", func(r *http.Request) (any, error) {
		var in api.BackupRequest
		if err := body(r, &in); err != nil {
			return nil, err
		}
		return n.localBackup(r.Context(), r.PathValue("action"), in)
	})
	handle("GET /apps", func(r *http.Request) (any, error) { return n.localApps(r.Context()) })
	handle("GET /apps/{id}/logs", func(r *http.Request) (any, error) { return localLogs(r.Context(), r.PathValue("id")) })
	handle("GET /apps/{id}/password", func(r *http.Request) (any, error) { return localPassword(r.PathValue("id")) })
	mux.HandleFunc("GET /apps/{id}/data", n.serveAppData)
	handle("POST /apps/pull", func(r *http.Request) (any, error) {
		return struct{}{}, n.pullApps(r.Context(), n.Cluster(), true)
	})
	handle("POST /apps/secrets", func(r *http.Request) (any, error) {
		in := map[string]string{}
		if err := body(r, &in); err != nil {
			return nil, err
		}
		for name := range in {
			if !appIDRe.MatchString(name) {
				return nil, errors.New("bad name")
			}
		}
		return struct{}{}, saveAppSecrets(in)
	})
	handle("POST /apps/{id}/cert", func(r *http.Request) (any, error) {
		var in Cert
		if err := body(r, &in); err != nil {
			return nil, err
		}
		if !appIDRe.MatchString(r.PathValue("id")) {
			return nil, errors.New("bad name")
		}
		if err := checkCert(in.Cert, in.Key, "", time.Now()); err != nil {
			return nil, err
		}
		return struct{}{}, saveCert(r.PathValue("id"), in)
	})
	handle("GET /packages/{id}", func(r *http.Request) (any, error) {
		id := r.PathValue("id")
		if !appIDRe.MatchString(id) || !isPackage(id) {
			return nil, errors.New("no such package")
		}
		p, err := loadPackage(id)
		if err != nil {
			return nil, err
		}
		return api.Package{Data: p.Tar()}, nil
	})
	handle("POST /packages", func(r *http.Request) (any, error) {
		var in api.Package
		if err := body(r, &in); err != nil {
			return nil, err
		}
		_, err := storePackage(in.Data)
		return struct{}{}, err
	})
	handle("DELETE /packages/{id}", func(r *http.Request) (any, error) {
		id := r.PathValue("id")
		if !appIDRe.MatchString(id) || isPackage(id) && slices.Contains(allInstalled(), id) {
			return nil, errors.New("the app is installed")
		}
		return struct{}{}, os.RemoveAll(filepath.Join(packagesDir, id))
	})
}
