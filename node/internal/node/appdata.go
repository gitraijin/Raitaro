package node

// The data of apps that follow the active machine. A standby copies it every
// 30 seconds, when it has changed, and once more in a planned switch, after the
// app has stopped (pull.go; delta.go has the copy itself). After a sudden
// failure the last seconds can be missing: an app that must not lose any belongs
// into the replicated database.
//
// What is copied says the app: "sync: [config, state]" in the app.yml of an app
// of the image, all its folders for an added one; "shares: name" are secrets.
// The app is paused while the copy is written down, so the copy looks like the
// disk after a power cut, which every serious database survives.

import (
	"archive/tar"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

const (
	maxAppData = 4 << 30
	sharesDir  = ".secrets"
	doneName   = ".complete" // the last entry: the copy was not cut off

	moveTimeout   = 48 * time.Hour // photos and films can be many
	standbyCopied = "copied"       // in standbyMark: the data of the active machine is here
)

func appData(id string) string { return filepath.Join(dataDir, "apps", id) }

// standbyMark: the app is a standby here; before it starts, finishStandby.
func standbyMark(id string) string { return filepath.Join(appConfigRoot, id, ".standby") }

func syncPaths(id string) (paths, shares []string) {
	if isPackage(id) {
		p, err := loadPackage(id)
		if err != nil {
			return nil, nil
		}
		if p.HTTPS() != nil {
			return append(sortedKeys(p.Folders()), "tls"), []string{"app-" + id}
		}
		return sortedKeys(p.Folders()), []string{"app-" + id}
	}
	data := imageManifest(id)
	paths = manifestList(data, "sync")
	if ownDatabase(id) {
		paths = append(paths, ownDBDir)
	}
	return paths, manifestList(data, "shares")
}

// movePaths are what may arrive when an app moves here: its machine may still
// have it on a database of its own.
func movePaths(id string) (paths, shares []string) {
	paths, shares = syncPaths(id)
	if hasDatabase(id) && !slices.Contains(paths, ownDBDir) {
		paths = append(paths, ownDBDir)
	}
	return paths, shares
}

// walkData visits the plain files and folders below the given paths. The app
// writes there, so nothing is followed that leads out (os.Root).
func walkData(root *os.Root, paths []string, visit func(name string, fi fs.FileInfo) error) error {
	for _, p := range paths {
		if _, err := root.Lstat(p); errors.Is(err, fs.ErrNotExist) {
			continue
		}
		err := fs.WalkDir(root.FS(), p, func(name string, d fs.DirEntry, err error) error {
			if errors.Is(err, fs.ErrNotExist) {
				return nil // gone while we looked
			}
			if err != nil {
				return err
			}
			if !d.Type().IsRegular() && !d.IsDir() {
				return nil
			}
			fi, err := d.Info()
			if errors.Is(err, fs.ErrNotExist) {
				return nil
			}
			if err != nil {
				return err
			}
			return visit(name, fi)
		})
		if err != nil {
			return err
		}
	}
	return nil
}

func dataDigest(root *os.Root, paths []string) (string, error) {
	h, size := sha256.New(), int64(0)
	err := walkData(root, paths, func(name string, fi fs.FileInfo) error {
		if fi.IsDir() {
			fmt.Fprintf(h, "%q %v\n", name, fi.Mode())
			return nil
		}
		size += fi.Size()
		fmt.Fprintf(h, "%q %v %d %d\n", name, fi.Mode(), fi.Size(), fi.ModTime().UnixNano())
		return nil
	})
	if size > maxAppData {
		return "", errors.New("the app's data is too large to be copied")
	}
	return hex.EncodeToString(h.Sum(nil)), err
}

func writeData(w io.Writer, root *os.Root, paths, shares []string) error {
	t := tar.NewWriter(w)
	err := walkData(root, paths, func(name string, fi fs.FileInfo) error {
		h, err := tar.FileInfoHeader(fi, "")
		if err != nil {
			return err
		}
		h.Name, h.Format = name, tar.FormatPAX
		if fi.IsDir() {
			return t.WriteHeader(h)
		}
		f, err := root.Open(name)
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		defer f.Close()
		if err := t.WriteHeader(h); err != nil {
			return err
		}
		_, err = io.CopyN(t, f, h.Size)
		return err
	})
	if err != nil {
		return err
	}
	for _, name := range shares {
		data, err := os.ReadFile(filepath.Join(secretsDir, name))
		if err != nil {
			continue
		}
		if err := t.WriteHeader(&tar.Header{Name: sharesDir + "/" + name, Mode: 0o600, Size: int64(len(data))}); err != nil {
			return err
		}
		if _, err := t.Write(data); err != nil {
			return err
		}
	}
	if err := t.WriteHeader(&tar.Header{Name: doneName, Mode: 0o600}); err != nil {
		return err
	}
	return t.Close()
}

// givesData: a standby may copy from the active machine; an app that moves may
// be fetched from where it was, once it has stopped there. Until the active
// machine has fetched it, there is nothing to copy from that one.
func (n *Node) givesData(ctx context.Context, c *Cluster, id string) bool {
	if from := readSeen()[id].Placement.From; from != 0 {
		_, running := runningProjects(ctx)["raitaro-"+id]
		return from == c.Self && !running && !n.appBusy(id)
	}
	return n.Active() && slices.Contains(allInstalled(), id) && clusterKind(id) == modeFollow
}

// serveAppData answers a standby, or the machine an app moves to.
func (n *Node) serveAppData(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if c := n.Cluster(); c == nil || !appIDRe.MatchString(id) || !n.givesData(r.Context(), c, id) {
		http.Error(w, "not here", http.StatusConflict)
		return
	}
	f, digest, err := n.snapshot(r.Context(), id, r.Header.Get("If-None-Match"))
	if err != nil {
		log.Printf("app %s: copy for a standby: %v", id, err)
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if f == nil {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	defer f.Close()
	w.Header().Set("Etag", digest)
	io.Copy(w, f)
}

// snapshot writes the data into a file without a name; nil when it is still
// what the caller has.
func (n *Node) snapshot(ctx context.Context, id, have string) (*os.File, string, error) {
	root, err := os.OpenRoot(appData(id))
	if err != nil {
		return nil, "", err
	}
	defer root.Close()
	paths, shares := syncPaths(id)
	digest, err := dataDigest(root, paths)
	if err != nil || digest == have {
		return nil, digest, err
	}
	f, err := os.CreateTemp(filepath.Join(dataDir, "raitaro"), ".appdata-*")
	if err != nil {
		return nil, "", err
	}
	os.Remove(f.Name())
	if _, running := runningProjects(ctx)["raitaro-"+id]; running {
		if _, err := appCompose(ctx, id, "pause"); err == nil {
			defer func() {
				ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
				defer cancel()
				if _, err := appCompose(ctx, id, "unpause"); err != nil {
					log.Printf("app %s: going on after the copy: %v", id, err)
				}
			}()
		}
		if digest, err = dataDigest(root, paths); err != nil {
			f.Close()
			return nil, "", err
		}
	}
	if err = writeData(f, root, paths, shares); err == nil {
		_, err = f.Seek(0, io.SeekStart)
	}
	if err != nil {
		f.Close()
		return nil, "", err
	}
	return f, digest, nil
}

// deadAfter: a machine without power does not close its connections. Without
// this a copy would wait for it until the context ends.
const deadAfter = 20 * time.Second

var copyClient = &http.Client{Transport: &http.Transport{
	DisableKeepAlives: true,
	DialContext: (&net.Dialer{
		Timeout:         5 * time.Second,
		KeepAliveConfig: net.KeepAliveConfig{Enable: true, Idle: deadAfter / 4, Interval: deadAfter / 4, Count: 3},
		Control: func(_, _ string, c syscall.RawConn) error {
			var err error
			return errors.Join(c.Control(func(fd uintptr) {
				err = unix.SetsockoptInt(int(fd), unix.IPPROTO_TCP, unix.TCP_USER_TIMEOUT, int(deadAfter.Milliseconds()))
			}), err)
		},
	}).DialContext,
}}

// pullWhole is how members before 0.4 give the data of an app: all of it each
// time. It is needed while a cluster is being updated, and can go after that.
func (n *Node) pullWhole(ctx context.Context, c *Cluster, from Member, id string, move bool) (bool, error) {
	req, err := http.NewRequestWithContext(ctx, "GET", "http://"+net.JoinHostPort(from.Addr, peerPort)+"/apps/"+id+"/data", nil)
	if err != nil {
		return false, err
	}
	req.SetBasicAuth("raitaro", c.Secrets.Peer)
	if have, ok := n.synced.Load(id); ok && !move {
		req.Header.Set("If-None-Match", have.(string))
	}
	res, err := copyClient.Do(req)
	if err != nil {
		return false, fmt.Errorf("%s is not answering", from.Name)
	}
	defer res.Body.Close()
	switch res.StatusCode {
	case http.StatusNotModified:
		return true, nil
	case http.StatusConflict:
		return false, nil // not installed there yet, or it has just lost its role
	case http.StatusOK:
	default:
		text, _ := io.ReadAll(io.LimitReader(res.Body, 1024))
		return false, errors.New(strings.TrimSpace(string(text)))
	}
	stage := filepath.Join(dataDir, "apps", ".copy-"+id)
	if err := errors.Join(os.RemoveAll(stage), os.MkdirAll(stage, 0o700)); err != nil {
		return false, err
	}
	defer os.RemoveAll(stage)
	paths, shares := syncPaths(id)
	if move {
		paths, shares = movePaths(id)
	}
	if err := unpackData(res.Body, stage, paths, shares); err != nil {
		return false, err
	}

	defer n.holdData(id)()
	if _, running := runningProjects(ctx)["raitaro-"+id]; running || !move && n.Active() {
		return false, nil // it is ours now: a copy must not replace what it writes
	}
	own := ownDatabaseIn(stage)
	if err := putData(stage, appData(id), paths); err != nil {
		return false, err
	}
	for _, name := range shares {
		if data, err := os.ReadFile(filepath.Join(stage, sharesDir, name)); err == nil {
			if err := writeSecret(name, strings.TrimSpace(string(data))); err != nil {
				return false, err
			}
		}
	}
	if own {
		os.Remove(filepath.Join(appData(id), ownDBDone))
	}
	if err := os.WriteFile(standbyMark(id), []byte(standbyCopied), 0o600); err != nil {
		return false, err
	}
	n.synced.Store(id, res.Header.Get("Etag"))
	return true, nil
}

// unpackData writes a copy into dir and is done only when it was complete.
func unpackData(r io.Reader, dir string, paths, shares []string) error {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	if err := root.Mkdir(sharesDir, 0o700); err != nil {
		return err
	}
	type later struct {
		name string
		mode os.FileMode
		time time.Time
	}
	var folders []later
	t, left := tar.NewReader(r), int64(maxAppData)
	for {
		h, err := t.Next()
		if err != nil {
			return errors.New("the copy was cut off")
		}
		if h.Name == doneName {
			break
		}
		name := path.Clean(h.Name)
		top, rest, _ := strings.Cut(name, "/")
		if !slices.Contains(paths, top) && !(top == sharesDir && slices.Contains(shares, rest)) {
			return fmt.Errorf("%q does not belong into the copy", h.Name)
		}
		mode := fs.FileMode(h.Mode & 0o777)
		switch h.Typeflag {
		case tar.TypeDir:
			if err := root.Mkdir(name, 0o700); err != nil {
				return err
			}
			folders = append(folders, later{name, mode, h.ModTime})
		case tar.TypeReg:
			if left -= h.Size; left < 0 {
				return errors.New("the copy is too large")
			}
			f, err := root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
			if err != nil {
				return err
			}
			_, err = io.Copy(f, t)
			if err = errors.Join(err, f.Chown(h.Uid, h.Gid), f.Chmod(mode), f.Close(), root.Chtimes(name, h.ModTime, h.ModTime)); err != nil {
				return err
			}
			continue
		default:
			return fmt.Errorf("%q is no plain file", h.Name)
		}
		if err := root.Chown(name, h.Uid, h.Gid); err != nil {
			return err
		}
	}
	for _, f := range slices.Backward(folders) {
		if err := errors.Join(root.Chmod(f.name, f.mode), root.Chtimes(f.name, f.time, f.time)); err != nil {
			return err
		}
	}
	return nil
}

// putData swaps the copy in. The disk has it all before the old data goes.
func putData(stage, dir string, paths []string) error {
	d, err := os.Open(stage)
	if err != nil {
		return err
	}
	err = unix.Syncfs(int(d.Fd()))
	d.Close()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	old := filepath.Join(stage, ".old")
	if err := os.Mkdir(old, 0o700); err != nil {
		return err
	}
	for _, p := range paths {
		if _, err := os.Lstat(filepath.Join(stage, p)); errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err := os.Rename(filepath.Join(dir, p), filepath.Join(old, p)); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		if err := os.Rename(filepath.Join(stage, p), filepath.Join(dir, p)); err != nil {
			return errors.Join(err, os.Rename(filepath.Join(old, p), filepath.Join(dir, p)))
		}
	}
	return nil
}

// finishStandby: an app that was a standby here starts. Its setup did less then
// (no macaroon without lnd) and did not know the secrets and settings that came
// with the copy, so it runs again.
func (n *Node) finishStandby(ctx context.Context, id string) error {
	if err := n.finishCopies(id); err != nil {
		return err
	}
	mark, err := os.ReadFile(standbyMark(id))
	if err != nil {
		return nil
	}
	if isPackage(id) {
		err = n.setupPackage(id)
	} else {
		err = setupApp(ctx, id, false)
	}
	if err != nil {
		if string(mark) != standbyCopied {
			return err
		}
		// It has all it needs from the copy: rather start with that.
		log.Printf("app %s: setting it up again: %v", id, err)
		return nil
	}
	return os.Remove(standbyMark(id))
}

// moveHere fetches the data of an app from the machine it lived on. The record
// loses its "from" only when everything is here; the app starts after that.
func (n *Node) moveHere(ctx context.Context, id string) error {
	c := n.Cluster()
	if c == nil || c.Secrets == nil {
		return errors.New("this node has no cluster")
	}
	ctx, cancel := context.WithTimeout(ctx, moveTimeout)
	defer cancel()
	from := 0
	for asked := time.Now(); ; {
		p := readSeen()[id].Placement
		from = p.From
		i := slices.IndexFunc(c.Members, func(m Member) bool { return m.ID == from })
		if i < 0 || p.From == c.Self {
			break // nothing to fetch (any more), or its machine left the cluster
		}
		done, err := n.pullMoved(ctx, c, c.Members[i], id)
		if err != nil {
			return fmt.Errorf("its data is still on %s: %w", c.Members[i].Name, err)
		}
		if done {
			break
		}
		if time.Since(asked) > 3*time.Minute {
			return fmt.Errorf("its data is still on %s, where the app does not stop", c.Members[i].Name)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(2 * time.Second):
		}
	}
	places, err := readPlacements(ctx, c)
	if err != nil {
		return err
	}
	p := places[id]
	if p.From != from {
		return errors.New("its place changed while the data was copied")
	}
	p.From = 0
	return n.publish(ctx, c, p)
}
