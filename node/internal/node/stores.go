package node

// Stores of other people: signed lists of packages (internal/pack/store.go).
// Each machine fetches them by itself; which ones there are, and from which one
// an app came, belongs to the cluster. An app gets new versions only from the
// store it came from.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"raitaro/internal/api"
	"raitaro/internal/pack"
)

const (
	storesConf = StateDir + "/private/stores.json"
	storesDir  = dataDir + "/raitaro/stores"
	storeEvery = 6 * time.Hour
	maxStores  = 20
)

type storeConf struct {
	Stores  []storeEntry      `json:"stores"`
	Origins map[string]string `json:"origins,omitempty"` // app -> store
}

type storeEntry struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	URL  string `json:"url"`
	Key  string `json:"key"`
}

type storeState struct {
	at  time.Time
	err string
}

func readStoreConf() storeConf {
	c := storeConf{}
	if data, err := os.ReadFile(storesConf); err == nil {
		json.Unmarshal(data, &c)
	}
	if c.Origins == nil {
		c.Origins = map[string]string{}
	}
	return c
}

func (c storeConf) save() error {
	data, err := json.Marshal(c)
	if err != nil {
		return err
	}
	_, err = WriteFile(storesConf, data, 0o600, 0, 0)
	return err
}

// storeAddress takes what people paste: https://name/folder, with or without
// store.json, and #KEY behind it.
func storeAddress(s string) (base *url.URL, key string, err error) {
	u, err := url.Parse(strings.TrimSpace(s))
	if err != nil || u.Host == "" || u.Scheme != "https" && u.Scheme != "http" || u.User != nil || u.RawQuery != "" || len(s) > 500 {
		return nil, "", errors.New("the address must look like https://name")
	}
	key, u.Fragment, u.RawFragment = u.Fragment, "", ""
	if u.Scheme == "http" && key == "" {
		return nil, "", errors.New("without https the address needs the key of the store behind a #")
	}
	u.Path = strings.TrimSuffix(strings.TrimSuffix(u.Path, "/"+pack.StoreFile), "/") + "/"
	u.RawPath = ""
	return u, key, nil
}

var storeClient = &http.Client{Timeout: 40 * time.Second}

func fetch(ctx context.Context, base *url.URL, name string, most int64) ([]byte, error) {
	u := *base
	u.Path = path.Join(u.Path, name)
	req, err := http.NewRequestWithContext(ctx, "GET", u.String(), nil)
	if err != nil {
		return nil, err
	}
	res, err := storeClient.Do(req)
	if err != nil {
		return nil, errors.New("the store does not answer")
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		return nil, fmt.Errorf("the store has no %s", name)
	}
	data, err := io.ReadAll(io.LimitReader(res.Body, most+1))
	if err == nil && int64(len(data)) > most {
		err = fmt.Errorf("%s is too large", name)
	}
	return data, err
}

func fetchStore(ctx context.Context, base *url.URL, key string) (s *pack.Store, list, sig []byte, err error) {
	if list, err = fetch(ctx, base, pack.StoreFile, 1<<20); err != nil {
		return
	}
	if sig, err = fetch(ctx, base, pack.StoreFile+".sig", 4096); err != nil {
		return
	}
	s, err = pack.ReadStore(list, sig, key)
	return
}

// LookStore shows a store before anybody trusts it.
func (n *Node) LookStore(ctx context.Context, address string) (*api.Store, error) {
	base, key, err := storeAddress(address)
	if err != nil {
		return nil, err
	}
	s, _, _, err := fetchStore(ctx, base, key)
	if err != nil {
		return nil, err
	}
	out := &api.Store{ID: s.ID(), Name: s.Name, Key: s.Key, URL: base.String() + "#" + s.Key, Apps: []string{}}
	for _, a := range s.Apps {
		out.Apps = append(out.Apps, a.Name)
	}
	return out, nil
}

// StoreAction: add (URL with the key that was looked at), remove, refresh.
func (n *Node) StoreAction(ctx context.Context, action string, r api.StoreRequest) error {
	if s := n.Setup(); s == nil || s.Chain == "witness" {
		return errors.New("this machine runs no apps")
	}
	switch action {
	case "refresh":
		return n.refreshStores(ctx, true)
	case "add", "remove", "origin":
		err := n.onLeader(ctx, "/stores/"+action, r, func() error { return n.localStoreAction(ctx, action, r) })
		if err == nil && action != "origin" {
			err = n.refreshStores(ctx, false)
		}
		return err
	}
	return errors.New("action must be add, remove or refresh")
}

func (n *Node) localStoreAction(ctx context.Context, action string, r api.StoreRequest) error {
	n.storesMu.Lock()
	defer n.storesMu.Unlock()
	c := readStoreConf()
	switch action {
	case "add":
		base, key, err := storeAddress(r.URL)
		if err != nil {
			return err
		}
		if key == "" {
			return errors.New("the address needs the key of the store behind a #")
		}
		s, _, _, err := fetchStore(ctx, base, key)
		if err != nil {
			return err
		}
		e := storeEntry{ID: s.ID(), Name: s.Name, URL: base.String(), Key: s.Key}
		if i := slices.IndexFunc(c.Stores, func(o storeEntry) bool { return o.ID == e.ID }); i >= 0 {
			c.Stores[i] = e // it moved
		} else if len(c.Stores) >= maxStores {
			return errors.New("that are too many stores")
		} else {
			c.Stores = append(c.Stores, e)
		}
	case "remove": // what was installed from it stays, without new versions
		c.Stores = slices.DeleteFunc(c.Stores, func(e storeEntry) bool { return e.ID == r.ID })
	case "origin":
		if c.Origins[r.App] == r.ID {
			return nil
		}
		if r.ID == "" {
			delete(c.Origins, r.App)
		} else {
			c.Origins[r.App] = r.ID
		}
	default:
		return errors.New("no such action")
	}
	if err := c.save(); err != nil {
		return err
	}
	n.SpreadFiles(ctx)
	return nil
}

// Stores are the ones that were added, and how the last look at them went.
func (n *Node) Stores() []api.Store {
	out := []api.Store{}
	for _, e := range readStoreConf().Stores {
		s := api.Store{ID: e.ID, Name: e.Name, URL: e.URL, Key: e.Key, Apps: []string{}}
		if l := cachedStore(e); l != nil {
			for _, a := range l.Apps {
				s.Apps = append(s.Apps, a.Name)
			}
		}
		if v, ok := n.storeStates.Load(e.ID); ok {
			s.Error, s.At = v.(storeState).err, v.(storeState).at.Unix()
		}
		out = append(out, s)
	}
	return out
}

func cachedStore(e storeEntry) *pack.Store {
	list, err := os.ReadFile(filepath.Join(storesDir, e.ID, pack.StoreFile))
	if err != nil {
		return nil
	}
	sig, _ := os.ReadFile(filepath.Join(storesDir, e.ID, pack.StoreFile+".sig"))
	s, err := pack.ReadStore(list, sig, e.Key)
	if err != nil {
		return nil
	}
	return s
}

func (n *Node) watchStores(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(20 * time.Second):
		}
		if s := n.Setup(); s != nil && s.Chain != "witness" && dataReady() {
			n.refreshStores(ctx, false)
		}
	}
}

// refreshStores fetches what is due, all of them when now is set.
func (n *Node) refreshStores(ctx context.Context, now bool) error {
	n.refreshMu.Lock()
	defer n.refreshMu.Unlock()
	c := readStoreConf()
	if entries, err := os.ReadDir(storesDir); err == nil {
		for _, d := range entries {
			if !slices.ContainsFunc(c.Stores, func(e storeEntry) bool { return e.ID == d.Name() }) {
				os.RemoveAll(filepath.Join(storesDir, d.Name()))
				n.storeStates.Delete(d.Name())
			}
		}
	}
	var errs []error
	for _, e := range c.Stores {
		v, _ := n.storeStates.Load(e.ID)
		last, _ := v.(storeState)
		wait := storeEvery
		if last.err != "" {
			wait = 15 * time.Minute
		}
		if !now && time.Since(last.at) < wait {
			continue
		}
		err := refreshStore(ctx, e, storesDir)
		st := storeState{at: time.Now()}
		if err != nil {
			st.err = err.Error()
			log.Printf("store %s: %v", e.Name, err)
			errs = append(errs, fmt.Errorf("%s: %w", e.Name, err))
		}
		n.storeStates.Store(e.ID, st)
	}
	return errors.Join(errs...)
}

// refreshStore brings the folder of a store up to its list: a folder for each
// app like those of the image. What does not fit its sum is left out.
func refreshStore(ctx context.Context, e storeEntry, root string) error {
	base, _, err := storeAddress(e.URL + "#" + e.Key)
	if err != nil {
		return err
	}
	s, list, sig, err := fetchStore(ctx, base, e.Key)
	if err != nil {
		return err
	}
	dir := filepath.Join(root, e.ID)
	if data, err := os.ReadFile(filepath.Join(dir, pack.StoreFile)); err == nil {
		if old := (pack.Store{}); json.Unmarshal(data, &old) == nil && s.Time < old.Time {
			return errors.New("the store hands out an older list than before")
		}
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	var errs []error
	for _, a := range s.Apps {
		to := filepath.Join(dir, a.ID)
		if data, err := os.ReadFile(filepath.Join(to, "package.tar")); err == nil {
			if p, err := pack.Read(data); err == nil && p.Sum() == a.Sum {
				continue
			}
		}
		if err := fetchApp(ctx, base, a, to); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", a.ID, err))
		}
	}
	entries, _ := os.ReadDir(dir)
	for _, d := range entries {
		if d.IsDir() && !slices.ContainsFunc(s.Apps, func(a pack.StoreApp) bool { return a.ID == d.Name() }) {
			os.RemoveAll(filepath.Join(dir, d.Name()))
		}
	}
	_, err1 := WriteFile(filepath.Join(dir, pack.StoreFile+".sig"), sig, 0o600, os.Getuid(), os.Getgid())
	_, err2 := WriteFile(filepath.Join(dir, pack.StoreFile), list, 0o600, os.Getuid(), os.Getgid())
	return errors.Join(append(errs, err1, err2)...)
}

func fetchApp(ctx context.Context, base *url.URL, a pack.StoreApp, to string) error {
	data, err := fetch(ctx, base, a.File(), pack.MaxSize)
	if err != nil {
		return err
	}
	p, err := pack.Read(data)
	if err != nil {
		return err
	}
	if p.Sum() != a.Sum || p.Manifest.ID != a.ID || p.Manifest.Version != a.Version {
		return errors.New("the package is not the one of the list")
	}
	return writePackage(to, p)
}

// withStores adds what the stores offer. The image and what is there already
// win; between two stores the first one does.
func withStores(list []api.App, c storeConf, offers func(storeEntry) []api.App) []api.App {
	for _, e := range c.Stores {
		for _, o := range offers(e) {
			o.Store, o.StoreName, o.Shipped = e.ID, e.Name, true
			i := slices.IndexFunc(list, func(a api.App) bool { return a.ID == o.ID })
			switch {
			case i < 0:
				list = append(list, o)
			case c.Origins[o.ID] != e.ID || list[i].Shipped:
			case !list[i].Installed:
				list[i] = o
			default:
				list[i].Store, list[i].StoreName, list[i].Shipped = e.ID, e.Name, true
				if newerVersion(o.Version, list[i].Version) {
					list[i].Update = o.Version
				}
			}
		}
	}
	return list
}

// storePackageOf is a package the image has, or that store.
func storePackageOf(id, store string) (*pack.Package, error) {
	if store == "" {
		return shipped(id)
	}
	if !appIDRe.MatchString(id) || !storeIDRe.MatchString(store) {
		return nil, os.ErrNotExist
	}
	data, err := os.ReadFile(filepath.Join(storesDir, store, id, "package.tar"))
	if err != nil {
		return nil, errors.New("the store does not have the app any more")
	}
	return pack.Read(data)
}

// storeFile looks for a file of an app in the stores: an app that nobody
// installed yet has its manifest and its picture only there.
func storeFile(id, name string) []byte {
	for _, e := range readStoreConf().Stores {
		if data, err := os.ReadFile(filepath.Join(storesDir, e.ID, id, name)); err == nil {
			return data
		}
	}
	return nil
}
