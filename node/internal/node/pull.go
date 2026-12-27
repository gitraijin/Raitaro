package node

// Which folders a standby copies, when, and from whom (delta.go does it). Each
// app that follows the active machine is one set, and the shared files are one
// if such an app uses them.
//
// A round: ask for the tree of the active machine; when it differs, fetch whole
// files that are missing here while the app goes on, then pause it for the
// moment in which the rest is written down. The longer that takes, the longer
// the break until the next round.

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"golang.org/x/sys/unix"

	"raitaro/internal/api"
	"raitaro/internal/pack"
)

const (
	filesSet     = "_files" // the id of the shared files; no app can be called that
	filesTop     = "files"  // their folder below /data (pack.FilesDir)
	filesTrash   = "files-trash"
	trashDays    = 30
	pullEvery    = 30 * time.Second
	pullShare    = 20       // at most one part in this many of the time is spent copying
	wholeAtLeast = 32 << 20 // less than this comes with the delta
	wholeAtOnce  = 1 << 30  // bytes in one request, so that a break does not cost much
	pullRoom     = 5 << 30  // stays free on the disk of the standby

	copyingFrom = "copying:" // in standbyMark: a copy has begun and never been complete
)

func setOf(id string) (copySet, bool) {
	if id == filesSet {
		return copySet{id: id, base: dataDir, data: ".", stage: "raitaro/copy-files", trash: filesTrash + "/" + time.Now().Format("2006-01-02"),
			paths: []string{filesTop}}, true
	}
	if !appIDRe.MatchString(id) {
		return copySet{}, false
	}
	s := copySet{id: id, base: filepath.Join(dataDir, "apps"), data: id, stage: ".copy-" + id}
	s.paths, s.shares = movePaths(id)
	return s, true
}

func usesFiles(id string) bool {
	if !isPackage(id) {
		return false
	}
	p, err := loadPackage(id)
	return err == nil && p.Has("files")
}

func usesMedia(id string) bool {
	if !isPackage(id) {
		return false
	}
	p, err := loadPackage(id)
	return err == nil && p.Has("media")
}

func usesFilesNeeds(needs []string) bool { return slices.Contains(needs, "files") }

// blockCache keeps the sums of large files, so that a database is not read as a
// whole in every round.
type blockCache struct {
	mu   sync.Mutex
	sums map[string]cachedSums
}

type cachedSums struct {
	size, time int64
	sums       [][]byte
}

func (c *blockCache) get(set, name string, e entry) [][]byte {
	if c == nil {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if s := c.sums[set+"/"+name]; s.size == e.Size && s.time == e.Time {
		return s.sums
	}
	return nil
}

func (c *blockCache) put(set, name string, e entry, sums [][]byte) {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.sums == nil {
		c.sums = map[string]cachedSums{}
	}
	c.sums[set+"/"+name] = cachedSums{e.Size, e.Time, sums}
}

func (c *blockCache) take(set, name string) [][]byte {
	if c == nil {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	s := c.sums[set+"/"+name].sums
	delete(c.sums, set+"/"+name)
	return s
}

// holdData: while an app starts, no copy of its data is made or put in place.
// Each app has a lock of its own, so that a slow one does not hold up the wallet.
func (n *Node) holdData(id string) (release func()) {
	v, _ := n.dataMu.LoadOrStore(id, &sync.Mutex{})
	m := v.(*sync.Mutex)
	m.Lock()
	return m.Unlock
}

// copyState is what the desktop shows about a copy.
type copyState struct {
	At       time.Time // the last time it was complete and up to date
	Progress float64   // of a long copy, -1 when there is none
	Err      string
	next     time.Time
	digest   string
}

func (n *Node) copyState(id string) copyState {
	if v, ok := n.copies.Load(id); ok {
		return v.(copyState)
	}
	return copyState{Progress: -1}
}

func (n *Node) setCopy(id string, change func(*copyState)) {
	s := n.copyState(id)
	change(&s)
	n.copies.Store(id, s)
}

// --- giving -------------------------------------------------------------------

// givesSet: the shared files are given by the active machine, and by one an app
// that uses them moves away from.
func (n *Node) givesSet(ctx context.Context, c *Cluster, id string) bool {
	if id != filesSet {
		return n.givesData(ctx, c, id)
	}
	for app, s := range readSeen() {
		if s.Placement.From == c.Self && usesFiles(app) {
			return true
		}
	}
	return n.Active() && filesFollow(readSeen())
}

// filesFollow: the shared files are where they belong, and a standby copies them.
// As long as one of the apps is on its way, the files of its machine are, too.
func filesFollow(places map[string]seen) bool {
	follow := false
	for id, s := range places {
		if s.Placement.Mode != modeGone && usesFiles(id) {
			if s.Placement.From != 0 {
				return false
			}
			follow = follow || s.Placement.Mode == modeFollow
		}
	}
	return follow
}

// peerCopies answers a standby, or the machine an app moves to.
func (n *Node) peerCopies(mux *http.ServeMux) {
	handle := func(pattern string, h func(w http.ResponseWriter, r *http.Request, s copySet, root *os.Root) error) {
		mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
			s, ok := setOf(r.PathValue("id"))
			if c := n.Cluster(); !ok || c == nil || !n.givesSet(r.Context(), c, s.id) {
				http.Error(w, "not here", http.StatusConflict)
				return
			}
			if s.id != filesSet {
				s.paths, s.shares = syncPaths(s.id)
			} else if err := os.WriteFile(copyMark(filesSet), []byte(standbyCopied), 0o600); err != nil { // they are the cluster's now
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			root, err := os.OpenRoot(filepath.Join(s.base, s.data))
			if err == nil {
				defer root.Close()
				err = h(w, r, s, root)
			}
			if err != nil {
				log.Printf("copy of %s for another machine: %v", s.id, err)
				http.Error(w, err.Error(), http.StatusInternalServerError)
			}
		})
	}
	handle("GET /copies/{id}", func(w http.ResponseWriter, r *http.Request, s copySet, root *os.Root) error {
		t, err := readTree(root, s.paths)
		if err != nil {
			return err
		}
		digest := t.digest()
		if r.Header.Get("If-None-Match") == digest {
			w.WriteHeader(http.StatusNotModified)
			return nil
		}
		w.Header().Set("Etag", digest)
		return writeZipped(w, t)
	})
	handle("POST /copies/{id}/whole", func(w http.ResponseWriter, r *http.Request, s copySet, root *os.Root) error {
		var names []string
		if err := readZipped(r.Body, &names); err != nil {
			return err
		}
		if err := writeWhole(w, root, s.paths, names); err != nil {
			log.Printf("copy of %s for another machine: %v", s.id, err)
			panic(http.ErrAbortHandler) // the other side must not take it for complete
		}
		return nil
	})
	handle("POST /copies/{id}/delta", func(w http.ResponseWriter, r *http.Request, s copySet, root *os.Root) error {
		have := tree{}
		if err := readZipped(r.Body, &have); err != nil {
			return err
		}
		f, err := os.CreateTemp(filepath.Join(dataDir, "raitaro"), ".delta-*")
		if err != nil {
			return err
		}
		defer f.Close()
		os.Remove(f.Name())
		if err := n.quiet(r.Context(), s.id, func() error {
			return writeDelta(f, root, s.paths, s.shares, have, r.URL.Query().Has("merge"))
		}); err != nil {
			return err
		}
		if _, err := f.Seek(0, io.SeekStart); err != nil {
			return err
		}
		io.Copy(w, f)
		return nil
	})
}

// quiet runs f while the app is paused, so that what it reads looks like the
// disk after a power cut, which every serious database survives. The shared
// files have no such whole; each file counts for itself.
func (n *Node) quiet(ctx context.Context, id string, f func() error) error {
	if id != filesSet {
		// Not while it starts: what waits there for a database would see a dead one.
		defer n.holdData(id)()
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
		}
	}
	return f()
}

func writeZipped(w io.Writer, v any) error {
	z := gzip.NewWriter(w)
	return errors.Join(json.NewEncoder(z).Encode(v), z.Close())
}

func readZipped(r io.Reader, v any) error {
	z, err := gzip.NewReader(r)
	if err != nil {
		return err
	}
	return json.NewDecoder(io.LimitReader(z, 2<<30)).Decode(v)
}

// --- taking -------------------------------------------------------------------

var errOldPeer = errors.New("this machine runs an older Raitaro")

// ask sends one request about a set to another member.
func askCopy(ctx context.Context, c *Cluster, from Member, method, path string, body any, match string) (*http.Response, error) {
	var in io.Reader
	if body != nil {
		var b bytes.Buffer
		if err := writeZipped(&b, body); err != nil {
			return nil, err
		}
		in = &b
	}
	req, err := http.NewRequestWithContext(ctx, method, "http://"+net.JoinHostPort(from.Addr, peerPort)+"/copies/"+path, in)
	if err != nil {
		return nil, err
	}
	req.SetBasicAuth("raitaro", c.Secrets.Peer)
	if match != "" {
		req.Header.Set("If-None-Match", match)
	}
	res, err := copyClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%s is not answering", from.Name)
	}
	switch res.StatusCode {
	case http.StatusOK, http.StatusNotModified, http.StatusConflict:
		return res, nil
	}
	defer res.Body.Close()
	if res.StatusCode == http.StatusNotFound {
		return nil, errOldPeer
	}
	text, _ := io.ReadAll(io.LimitReader(res.Body, 1024))
	return nil, errors.New(strings.TrimSpace(string(text)))
}

func freeSpace() int64 {
	var st unix.Statfs_t
	if unix.Statfs(dataDir, &st) != nil {
		return 0
	}
	return int64(st.Bavail) * st.Bsize
}

type copyMode int

const (
	copyFollow copyMode = iota // this machine is a standby
	copyMove                   // the app lives here from now on
	copyMerge                  // the shared files of another machine come to those here
)

// pullSet copies one set from another member. It returns false when that one
// has nothing to give right now, or when this machine must not take it.
func (n *Node) pullSet(ctx context.Context, c *Cluster, from Member, s copySet, mode copyMode) (bool, error) {
	if s.id == filesSet { // several apps can bring them along at once
		n.filesMu.Lock()
		defer n.filesMu.Unlock()
	}
	if s.isReady() { // the power went away while it was put in place
		if ok, err := n.applySet(ctx, s, mode); !ok || err != nil {
			return false, err
		}
	}
	match := ""
	if mode == copyFollow {
		match = n.copyState(s.id).digest
	}
	res, err := askCopy(ctx, c, from, "GET", s.id, nil, match)
	if err != nil {
		return false, err
	}
	defer res.Body.Close()
	switch res.StatusCode {
	case http.StatusNotModified:
		n.setCopy(s.id, func(x *copyState) { x.At, x.Err, x.Progress = time.Now(), "", -1 })
		return true, nil
	case http.StatusConflict:
		return false, nil
	}
	theirs := tree{}
	if err := readZipped(res.Body, &theirs); err != nil {
		return false, err
	}
	have, err := s.tree()
	if err != nil {
		return false, err
	}
	staged, err := s.staged()
	if err != nil {
		return false, err
	}
	if err := n.fetchWhole(ctx, c, from, s, theirs, have, staged); err != nil {
		return false, err
	}
	if staged, err = s.staged(); err != nil {
		return false, err
	}
	stageRoot, base := filepath.Join(s.base, s.stage, stageNew), filepath.Join(s.base, s.data)
	for name, e := range staged {
		_, there := have[name]
		if _, wanted := theirs[name]; wanted && !there {
			e.Staged = true
			have[name] = e
		}
	}
	// Of large files that differ the other side needs to know the parts.
	for name, e := range have {
		if t, ok := theirs[name]; !ok || t.same(e) || !e.Mode.IsRegular() || !t.Mode.IsRegular() || e.Size < patchFrom {
			continue
		}
		if e.Blocks = n.blocks.get(s.id, name, e); e.Blocks == nil {
			dir := base
			if e.Staged {
				dir = stageRoot
			}
			root, err := os.OpenRoot(dir)
			if err != nil {
				return false, err
			}
			e.Blocks, err = blocksOfFile(root, name)
			root.Close()
			if errors.Is(err, os.ErrNotExist) { // the app has just stopped here
				delete(have, name)
				continue
			}
			if err != nil {
				return false, err
			}
			if !e.Staged {
				n.blocks.put(s.id, name, e, e.Blocks)
			}
		}
		have[name] = e
	}
	where := s.id + "/delta"
	if mode == copyMerge {
		where += "?merge"
	}
	delta, err := askCopy(ctx, c, from, "POST", where, have, "")
	if err != nil {
		return false, err
	}
	defer delta.Body.Close()
	if delta.StatusCode != http.StatusOK {
		return false, nil
	}
	if err := s.putJournal(delta.Body); err != nil {
		return false, err
	}
	ok, err := n.applySet(ctx, s, mode)
	if !ok && err == nil {
		err = os.Remove(filepath.Join(s.base, s.stage, ready)) // nothing of it was used; nobody may do so later
		if errors.Is(err, os.ErrNotExist) {
			err = nil // the app took it when it started
		}
	}
	return ok, err
}

// fetchWhole brings files that are not here at all into the stage, in pieces: a
// break costs only the last one. The app goes on meanwhile.
func (n *Node) fetchWhole(ctx context.Context, c *Cluster, from Member, s copySet, theirs, have, staged tree) error {
	want, total, room := tree{}, int64(0), int64(0)
	for name, e := range theirs {
		room += e.Size - have[name].Size - staged[name].Size
		_, there := have[name]
		if _, waits := staged[name]; there || waits || !e.Mode.IsRegular() {
			continue
		}
		want[name] = e
		total += e.Size
	}
	if free := freeSpace() - pullRoom; room > free {
		return fmt.Errorf("the copy needs %d GB more than there is on this machine", (room-free)>>30+1)
	}
	if total < wholeAtLeast {
		return nil
	}
	done := int64(0)
	got := func(k int64) {
		done += k
		n.setCopy(s.id, func(x *copyState) { x.Progress = min(1, float64(done)/float64(total)) })
	}
	names := sortedKeys(want)
	for len(names) > 0 {
		k, size := 0, int64(0)
		for k < len(names) && k < 20000 && (k == 0 || size < wholeAtOnce) {
			size += want[names[k]].Size
			k++
		}
		res, err := askCopy(ctx, c, from, "POST", s.id+"/whole", names[:k], "")
		if err != nil {
			return err
		}
		if res.StatusCode != http.StatusOK {
			res.Body.Close()
			return fmt.Errorf("%s stopped giving its data", from.Name)
		}
		err = s.putStage(res.Body, want, got)
		res.Body.Close()
		if err != nil {
			return err
		}
		names = names[k:]
	}
	return nil
}

// applySet puts a complete copy in place, unless the folder is in use here.
func (n *Node) applySet(ctx context.Context, s copySet, mode copyMode) (bool, error) {
	defer n.holdData(s.id)()
	ctx = context.WithoutCancel(ctx) // else a running app could look like one that is not
	if mode == copyFollow && n.Active() {
		return false, nil // it is ours now: a copy must not replace what it writes
	}
	if s.id != filesSet {
		if _, running := runningProjects(ctx)["raitaro-"+s.id]; running {
			return false, nil
		}
	}
	digest, err := s.apply(&n.blocks)
	if err != nil {
		return false, err
	}
	n.setCopy(s.id, func(x *copyState) {
		x.At, x.Err, x.Progress, x.digest = time.Now(), "", -1, ""
		if mode == copyFollow {
			x.digest = digest
		}
	})
	return true, markCopied(s.id)
}

func markCopied(id string) error {
	if list, _ := os.ReadDir(filepath.Join(appData(id), ownDBDir)); id != filesSet && len(list) > 0 {
		os.Remove(filepath.Join(appData(id), ownDBDone)) // it came with the copy, so it is in use
	}
	return os.WriteFile(copyMark(id), []byte(standbyCopied), 0o600)
}

// finishCopies: an app is about to start. A copy that was being put in place
// when the power went away has to be finished before.
func (n *Node) finishCopies(id string) error {
	sets := []string{id}
	if usesFiles(id) {
		sets = append(sets, filesSet)
	}
	for _, id := range sets {
		n.setCopy(id, func(x *copyState) { x.digest = "" }) // from now on it is something else
		if err := n.finishCopy(id); err != nil {
			return fmt.Errorf("putting the copy of its data in place: %w", err)
		}
	}
	return nil
}

func (n *Node) finishCopy(id string) error {
	s, ok := setOf(id)
	if !ok || !s.isReady() {
		return nil
	}
	if id == filesSet { // the caller has the lock of the app only
		defer n.holdData(id)()
		if !s.isReady() {
			return nil
		}
	}
	if _, err := s.apply(&n.blocks); err != nil {
		return err
	}
	return markCopied(id)
}

// copyMark says how far the copy of a set is: nothing was copied yet (empty), it
// is on its way (copyingFrom and a member), or it was complete once.
func copyMark(id string) string {
	if id == filesSet {
		return filepath.Join(dataDir, "raitaro", "files-shared")
	}
	return standbyMark(id)
}

// noteCopying remembers whose data is on its way, until a copy is complete.
// Without it an app would begin empty here when that machine fails.
func noteCopying(id string, from int) error {
	mark, err := os.ReadFile(copyMark(id))
	switch {
	case id == filesSet && errors.Is(err, os.ErrNotExist):
		if err := setAsideFiles(); err != nil {
			return err
		}
	case err != nil || len(mark) > 0:
		return nil
	}
	return os.WriteFile(copyMark(id), fmt.Append(nil, copyingFrom, from), 0o600)
}

// incompleteFrom: the member that still has the data of an app this machine has
// only a part of, else 0.
func incompleteFrom(id string) (from int) {
	mark, _ := os.ReadFile(copyMark(id))
	if text, ok := strings.CutPrefix(string(mark), copyingFrom); ok {
		fmt.Sscan(text, &from)
	}
	if from == 0 && id != filesSet && usesFiles(id) {
		return incompleteFrom(filesSet)
	}
	return from
}

// forgetCopying: the user wants the app without what did not arrive.
func forgetCopying(id string) error {
	var err error
	if incompleteFrom(filesSet) != 0 && usesFiles(id) {
		err = os.WriteFile(copyMark(filesSet), []byte(standbyCopied), 0o600)
	}
	if incompleteFrom(id) != 0 {
		err = errors.Join(err, os.WriteFile(copyMark(id), nil, 0o600))
	}
	return err
}

// markInstalled: an app was installed or updated here. A standby that has a copy
// already keeps it.
func markInstalled(id string, run, update bool) error {
	_, err := os.Stat(standbyMark(id))
	switch {
	case run:
		if err != nil {
			return nil
		}
		return os.Remove(standbyMark(id))
	case !update:
		return os.WriteFile(standbyMark(id), nil, 0o600)
	case err != nil: // it ran here until now
		return os.WriteFile(standbyMark(id), []byte(standbyCopied), 0o600)
	}
	return nil
}

// runPulls keeps the copies of a standby fresh.
func (n *Node) runPulls(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(pullEvery / 3):
		}
		c, s := n.Cluster(), n.Setup()
		if c != nil && s != nil && c.Secrets != nil && c.self().data() && !n.removed.Load() && dataReady() && !n.Active() {
			n.pullApps(ctx, c, false)
			emptyTrash(filepath.Join(dataDir, filesTrash), time.Now())
		}
	}
}

// pullApps fetches the data of all following apps from the active machine; with
// now also what was fetched just before.
func (n *Node) pullApps(ctx context.Context, c *Cluster, now bool) error {
	if now {
		// A long copy gives way: the switch waits for the short ones only.
		if stop := n.pullStop.Load(); stop != nil {
			(*stop)()
		}
	}
	n.pullMu.Lock()
	defer n.pullMu.Unlock()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	n.pullStop.Store(&cancel)
	leader, err := leaderName(ctx, c)
	if err != nil {
		return err
	}
	i := slices.IndexFunc(c.Members, func(m Member) bool { return m.node() == leader && m.ID != c.Self })
	if i < 0 {
		return errors.New("there is no other active machine")
	}
	places, _ := readPlacements(ctx, c)
	installed := allInstalled()
	var sets []string
	all := map[string]seen{}
	for _, id := range sortedKeys(places) {
		all[id] = seen{Placement: places[id]}
		if places[id].Mode == modeFollow && places[id].From == 0 && slices.Contains(installed, id) {
			sets = append(sets, id)
		}
	}
	if filesFollow(all) {
		sets = append(sets, filesSet)
	}
	var errs []error
	for _, id := range sets {
		if now {
			break
		}
		// Before the first long copy: with all that has not even begun.
		mark, err := os.ReadFile(copyMark(id))
		if err == nil && len(mark) > 0 || err != nil && id != filesSet {
			continue
		}
		if res, err := askCopy(ctx, c, c.Members[i], "GET", id, nil, ""); err == nil {
			res.Body.Close()
			if res.StatusCode == http.StatusOK {
				errs = append(errs, noteCopying(id, c.Members[i].ID))
			}
		}
	}
	for _, id := range sets {
		state := n.copyState(id)
		if now && incompleteFrom(id) != 0 || !now && time.Now().Before(state.next) {
			continue // what is far from complete does not hold up a switch
		}
		s, _ := setOf(id)
		began := time.Now()
		_, err := n.pullSet(ctx, c, c.Members[i], s, copyFollow)
		if errors.Is(err, errOldPeer) && id != filesSet {
			_, err = n.pullWhole(ctx, c, c.Members[i], id, false)
		}
		took := time.Since(began)
		n.setCopy(id, func(x *copyState) {
			x.Progress = -1
			x.next = time.Now().Add(max(pullEvery-took, min(took*pullShare, 30*time.Minute)))
			if err != nil {
				x.Err = err.Error()
			}
		})
		if err != nil && ctx.Err() == nil {
			log.Printf("copying %s from %s: %v", id, c.Members[i].Name, err)
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// pullMoved fetches the data of an app that comes to live here.
func (n *Node) pullMoved(ctx context.Context, c *Cluster, from Member, id string) (bool, error) {
	s, _ := setOf(id)
	done, err := n.pullSet(ctx, c, from, s, copyMove)
	if errors.Is(err, errOldPeer) {
		return n.pullWhole(ctx, c, from, id, true)
	}
	if !done || err != nil || !usesFiles(id) {
		return done, err
	}
	files, _ := setOf(filesSet)
	return n.pullSet(ctx, c, from, files, copyMerge)
}

// setAsideFiles: this machine takes over the shared files of the cluster for the
// first time. Its own ones must not vanish with that.
func setAsideFiles() error {
	list, _ := os.ReadDir(pack.FilesDir)
	if len(list) == 0 {
		return nil
	}
	keep := filepath.Join(dataDir, filesTrash, "before-the-cluster")
	return errors.Join(os.MkdirAll(filepath.Dir(keep), 0o755), os.Rename(pack.FilesDir, keep))
}

// moveProgress is how far an app is that comes to live here.
func (n *Node) moveProgress(id string) float64 {
	if s := n.copyState(id); s.Progress >= 0 || !usesFiles(id) {
		return s.Progress
	}
	return n.copyState(filesSet).Progress
}

// emptyTrash removes what the copies replaced more than a month ago. Only
// folders with a date for a name are its own.
func emptyTrash(dir string, now time.Time) {
	list, _ := os.ReadDir(dir)
	for _, d := range list {
		if day, err := time.Parse("2006-01-02", d.Name()); err == nil && now.Sub(day) > trashDays*24*time.Hour {
			os.RemoveAll(filepath.Join(dir, d.Name()))
		}
	}
}

// copyInfo adds to an app of this machine what its copy is like.
func (n *Node) copyInfo(a *api.App) {
	if !a.Installed || a.Running {
		return
	}
	s := n.copyState(a.ID)
	if usesFilesNeeds(a.Needs) {
		if f := n.copyState(filesSet); f.Err != "" || f.Progress >= 0 || f.At.Before(s.At) {
			if s.Err == "" && s.Progress < 0 {
				s = f
			}
		}
	}
	if s.At.IsZero() && s.Err == "" && s.Progress < 0 {
		return
	}
	a.Copy = &api.AppCopy{Progress: s.Progress, Error: s.Err}
	if !s.At.IsZero() {
		a.Copy.At = s.At.Unix()
	}
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}
