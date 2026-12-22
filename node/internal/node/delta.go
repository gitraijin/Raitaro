package node

// Copies of a folder on another machine that only move what has changed. The
// copy goes from one complete state to the next: everything new is written
// aside first (whole files into the stage, the rest into a journal), and only
// when it is all on the disk it is put in place. Doing that twice does no harm,
// so a power cut in the middle is repaired by doing it again.

import (
	"archive/tar"
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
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
	blockSize = 1 << 20
	patchFrom = 4 * blockSize // smaller files are sent whole
	blockSum  = 16            // bytes of SHA-256 that stand for a block

	planName  = ".plan"
	stageNew  = "new"     // whole files, at their later place below it
	stageTemp = "temp"    // one file being written
	journal   = "journal" // being received
	ready     = "ready"   // complete: must be put in place
)

// entry is what is known about one file, folder or link.
type entry struct {
	Mode   fs.FileMode `json:"m"` // type and permissions
	UID    int         `json:"u,omitempty"`
	GID    int         `json:"g,omitempty"`
	Size   int64       `json:"s,omitempty"`
	Time   int64       `json:"t,omitempty"` // of files, in nanoseconds
	Link   string      `json:"l,omitempty"`
	Blocks [][]byte    `json:"b,omitempty"`
	Staged bool        `json:"n,omitempty"` // it is in the stage, not in place yet
}

func (e entry) same(o entry) bool {
	return e.Mode == o.Mode && e.UID == o.UID && e.GID == o.GID && e.Size == o.Size && e.Time == o.Time && e.Link == o.Link
}

type tree map[string]entry

func (t tree) digest() string {
	h := sha256.New()
	for _, name := range sortedKeys(t) {
		e := t[name]
		fmt.Fprintf(h, "%q %o %d %d %d %d %q\n", name, e.Mode, e.UID, e.GID, e.Size, e.Time, e.Link)
	}
	return hex.EncodeToString(h.Sum(nil))
}

// readTree looks at everything below the paths. Nothing is followed: a link is
// copied as a link, and os.Root keeps every access inside.
func readTree(root *os.Root, paths []string) (tree, error) {
	out := tree{}
	for _, p := range paths {
		if _, err := root.Lstat(p); errors.Is(err, fs.ErrNotExist) {
			continue
		}
		err := fs.WalkDir(root.FS(), p, func(name string, d fs.DirEntry, err error) error {
			var fi fs.FileInfo
			if err == nil {
				fi, err = d.Info()
			}
			if errors.Is(err, fs.ErrNotExist) {
				return nil // gone while we looked
			}
			if err != nil {
				return err
			}
			e := entry{Mode: fi.Mode() & (fs.ModeType | 0o777)}
			if s, ok := fi.Sys().(*syscall.Stat_t); ok {
				e.UID, e.GID = int(s.Uid), int(s.Gid)
			}
			switch {
			case fi.IsDir():
			case fi.Mode().IsRegular():
				e.Size, e.Time = fi.Size(), fi.ModTime().UnixNano()
			case fi.Mode()&fs.ModeSymlink != 0:
				if e.Link, err = root.Readlink(name); err != nil {
					return nil
				}
				e.Mode = fs.ModeSymlink
			default:
				return nil // sockets and the like
			}
			out[name] = e
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	return out, nil
}

func hashBlocks(r io.Reader) ([][]byte, error) {
	var out [][]byte
	buf := make([]byte, blockSize)
	for {
		n, err := io.ReadFull(r, buf)
		if n > 0 {
			sum := sha256.Sum256(buf[:n])
			out = append(out, sum[:blockSum])
		}
		if err == io.EOF || err == io.ErrUnexpectedEOF {
			return out, nil
		}
		if err != nil {
			return nil, err
		}
	}
}

func blocksOfFile(root *os.Root, name string) ([][]byte, error) {
	f, err := root.Open(name)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return hashBlocks(f)
}

// plan comes first in a delta: what to do besides writing files.
type plan struct {
	Digest string   `json:"digest"`
	Delete []string `json:"delete,omitempty"` // deepest first
	Take   []string `json:"take,omitempty"`   // from the stage
	Other  tree     `json:"other,omitempty"`  // folders, links
	Files  tree     `json:"files,omitempty"`  // files that change; without content where only this did
}

// comes: what will stand at a place after it, if it changes.
func (p plan) comes(name string) (e entry, ok bool) {
	if e, ok = p.Other[name]; !ok {
		e, ok = p.Files[name]
	}
	return e, ok
}

const paxBlocks = "RAITARO.blocks" // the numbers of the blocks in a patch

// writeDelta writes what turns "have" into what is below the paths now. With
// merge nothing is deleted and nothing newer is replaced.
func writeDelta(w io.Writer, root *os.Root, paths, shares []string, have tree, merge bool) error {
	now, err := readTree(root, paths)
	if err != nil {
		return err
	}
	p := plan{Digest: now.digest(), Other: tree{}, Files: tree{}}
	var send []string
	for _, name := range sortedKeys(now) {
		e, h := now[name], have[name]
		_, there := have[name]
		if merge && there && (h.Time > e.Time || h.Mode.Type() != e.Mode.Type()) {
			continue
		}
		switch {
		case there && h.same(e):
			if h.Staged {
				p.Take = append(p.Take, name)
				p.Files[name] = e
			}
		case !e.Mode.IsRegular():
			p.Other[name] = e
		default:
			p.Files[name] = e
			if h.Staged && len(h.Blocks) > 0 { // only the rest of it is sent
				p.Take = append(p.Take, name)
			}
			send = append(send, name)
		}
		// Something of another kind stands in the way.
		if there && h.Mode.Type() != e.Mode.Type() {
			p.Delete = append(p.Delete, name)
		}
	}
	if !merge {
		for name, h := range have {
			top, _, _ := strings.Cut(name, "/")
			// A shared folder that is gone as a whole is more likely a mistake.
			if _, here := now[name]; !here && !h.Staged && (now[top].Mode != 0 || top != filesTop && len(now) > 0) {
				p.Delete = append(p.Delete, name)
			}
		}
	}
	slices.Sort(p.Delete)
	slices.Reverse(p.Delete)

	t := tar.NewWriter(w)
	small := func(name string, data []byte) error {
		if err := t.WriteHeader(&tar.Header{Name: name, Mode: 0o600, Size: int64(len(data))}); err != nil {
			return err
		}
		_, err := t.Write(data)
		return err
	}
	data, err := json.Marshal(p)
	if err != nil {
		return err
	}
	if err := small(planName, data); err != nil {
		return err
	}
	for _, name := range send {
		if err := sendFile(t, root, name, now[name], have[name]); err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
	}
	for _, name := range shares {
		if data, err := os.ReadFile(filepath.Join(secretsDir, name)); err == nil {
			if err := small(sharesDir+"/"+name, data); err != nil {
				return err
			}
		}
	}
	if err := small(doneName, nil); err != nil {
		return err
	}
	return t.Close()
}

// sendFile writes a file, or only its blocks that differ from have.
func sendFile(t *tar.Writer, root *os.Root, name string, e, have entry) error {
	f, err := root.Open(name)
	if errors.Is(err, fs.ErrNotExist) {
		return nil // gone since; the next copy says so
	}
	if err != nil {
		return err
	}
	defer f.Close()
	h := &tar.Header{Name: name, Mode: 0o600, Size: e.Size, Format: tar.FormatPAX}
	if len(have.Blocks) == 0 {
		if err := t.WriteHeader(h); err != nil {
			return err
		}
		return copyExactly(t, f, e.Size)
	}
	sums, err := hashBlocks(io.LimitReader(f, e.Size))
	if err != nil {
		return err
	}
	var numbers []int
	h.Size = 0
	for i, sum := range sums {
		if i >= len(have.Blocks) || !bytes.Equal(sum, have.Blocks[i]) {
			numbers = append(numbers, i)
			h.Size += min(blockSize, e.Size-int64(i)*blockSize)
		}
	}
	list, _ := json.Marshal(numbers)
	h.PAXRecords = map[string]string{paxBlocks: string(list)}
	if err := t.WriteHeader(h); err != nil {
		return err
	}
	for _, i := range numbers {
		from := int64(i) * blockSize
		size := min(blockSize, e.Size-from)
		if err := copyExactly(t, io.NewSectionReader(f, from, size), size); err != nil {
			return err
		}
	}
	return nil
}

// copyExactly fills up with zeros what a file has lost meanwhile. Its time has
// changed then, so the next copy brings it in order.
func copyExactly(w io.Writer, r io.Reader, size int64) error {
	n, err := io.CopyN(w, r, size)
	if err == io.EOF {
		_, err = io.CopyN(w, zeros{}, size-n)
	}
	return err
}

type zeros struct{}

func (zeros) Read(p []byte) (int, error) { clear(p); return len(p), nil }

// writeWhole streams whole files for the stage.
func writeWhole(w io.Writer, root *os.Root, paths, names []string) error {
	t := tar.NewWriter(w)
	for _, name := range names {
		if !below(paths, name) {
			return fmt.Errorf("%q is none of the app's files", name)
		}
		fi, err := root.Lstat(name)
		if err != nil || !fi.Mode().IsRegular() {
			continue
		}
		e := entry{Size: fi.Size(), Time: fi.ModTime().UnixNano()}
		if time.Since(fi.ModTime()) < time.Second {
			e.Time = 1 // written this very moment: the copy may be torn, so it must look old
		}
		f, err := root.Open(name)
		if err != nil {
			continue
		}
		h := &tar.Header{Name: name, Mode: 0o600, Size: e.Size, ModTime: time.Unix(0, e.Time), Format: tar.FormatPAX}
		if err = t.WriteHeader(h); err == nil {
			err = copyExactly(t, f, e.Size)
		}
		f.Close()
		if err != nil {
			return err
		}
	}
	if err := t.WriteHeader(&tar.Header{Name: doneName, Mode: 0o600}); err != nil {
		return err
	}
	return t.Close()
}

// below: a clean name inside one of the paths.
func below(paths []string, name string) bool {
	top, _, _ := strings.Cut(name, "/")
	return fs.ValidPath(name) && slices.Contains(paths, top)
}

// copySet is one folder with its copy: base holds both, so that files can be
// moved from the stage to their place.
type copySet struct {
	id     string
	base   string // a folder with data and stage in it
	data   string // the folder below base, "." for base itself
	stage  string
	trash  string // below base; where files go that a copy replaces, "" for nowhere
	paths  []string
	shares []string
}

func (s copySet) in(name string) string { return path.Join(s.data, name) }

// staged is what waits in the stage.
func (s copySet) staged() (tree, error) {
	root, err := os.OpenRoot(filepath.Join(s.base, s.stage, stageNew))
	if errors.Is(err, fs.ErrNotExist) {
		return tree{}, nil
	}
	if err != nil {
		return nil, err
	}
	defer root.Close()
	t, err := readTree(root, s.paths)
	maps.DeleteFunc(t, func(_ string, e entry) bool { return !e.Mode.IsRegular() })
	return t, err
}

func (s copySet) tree() (tree, error) {
	if err := os.MkdirAll(filepath.Join(s.base, s.data), 0o700); err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(filepath.Join(s.base, s.data))
	if err != nil {
		return nil, err
	}
	defer root.Close()
	return readTree(root, s.paths)
}

// putStage writes the files of a writeWhole stream into the stage. got hears
// of every piece.
func (s copySet) putStage(r io.Reader, want tree, got func(int64)) error {
	dir := filepath.Join(s.base, s.stage, stageNew)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	t := tar.NewReader(r)
	for {
		h, err := t.Next()
		if err != nil {
			return fmt.Errorf("the copy was cut off: %w", err)
		}
		if h.Name == doneName {
			return nil
		}
		e, ok := want[h.Name]
		if !ok || h.Typeflag != tar.TypeReg {
			return fmt.Errorf("%q does not belong into the copy", h.Name)
		}
		if err := root.MkdirAll(path.Dir(h.Name), 0o700); err != nil {
			return err
		}
		f, err := root.OpenFile(h.Name, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
		if err != nil {
			return err
		}
		_, err = io.Copy(f, &counted{t, got})
		// Owner and mode now, so that a file that did not change meanwhile counts as the same.
		if err = errors.Join(err, f.Chown(e.UID, e.GID), f.Chmod(e.Mode.Perm()), f.Close(), root.Chtimes(h.Name, h.ModTime, h.ModTime)); err != nil {
			return err
		}
	}
}

type counted struct {
	r   io.Reader
	got func(int64)
}

func (c *counted) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.got(int64(n))
	return n, err
}

// putJournal keeps a delta on the disk; only a complete one is named ready.
func (s copySet) putJournal(r io.Reader) error {
	dir := filepath.Join(s.base, s.stage)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	f, err := os.OpenFile(filepath.Join(dir, journal), os.O_RDWR|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	if _, err := io.Copy(f, r); err != nil {
		return err
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return err
	}
	if err := s.checkJournal(f); err != nil {
		return err
	}
	// The files in the stage belong to it: all of it on the disk, then the name.
	if err := unix.Syncfs(int(f.Fd())); err != nil {
		return err
	}
	if err := os.Rename(filepath.Join(dir, journal), filepath.Join(dir, ready)); err != nil {
		return err
	}
	return unix.Syncfs(int(f.Fd()))
}

func readPlan(t *tar.Reader) (p plan, err error) {
	h, err := t.Next()
	if err != nil || h.Name != planName {
		return p, errors.New("the copy has no plan")
	}
	return p, json.NewDecoder(t).Decode(&p)
}

// checkJournal: complete, and nothing in it leads out of the app's folders.
func (s copySet) checkJournal(r io.Reader) error {
	t := tar.NewReader(bufio.NewReader(r))
	p, err := readPlan(t)
	if err != nil {
		return err
	}
	for _, names := range [][]string{p.Delete, p.Take, sortedKeys(p.Other), sortedKeys(p.Files)} {
		for _, name := range names {
			if !below(s.paths, name) {
				return fmt.Errorf("%q does not belong into the copy", name)
			}
		}
	}
	for {
		h, err := t.Next()
		if err != nil {
			return errors.New("the copy was cut off")
		}
		if h.Name == doneName {
			return nil
		}
		dir, name, _ := strings.Cut(h.Name, "/")
		if _, ok := p.Files[h.Name]; !ok && !(dir == sharesDir && slices.Contains(s.shares, name)) {
			return fmt.Errorf("%q does not belong into the copy", h.Name)
		}
	}
}

// isReady: a complete copy waits to be put in place.
func (s copySet) isReady() bool {
	_, err := os.Stat(filepath.Join(s.base, s.stage, ready))
	return err == nil
}

// apply puts a complete copy in place. blocks, if any, learns the sums of what
// was written. It returns the digest the folder should have now.
func (s copySet) apply(blocks *blockCache) (string, error) {
	dir := filepath.Join(s.base, s.stage)
	f, err := os.Open(filepath.Join(dir, ready))
	if err != nil {
		return "", err
	}
	defer f.Close()
	root, err := os.OpenRoot(s.base)
	if err != nil {
		return "", err
	}
	defer root.Close()
	if err := root.MkdirAll(s.data, 0o700); err != nil {
		return "", err
	}
	t := tar.NewReader(bufio.NewReaderSize(f, blockSize))
	p, err := readPlan(t)
	if err != nil {
		return "", err
	}
	for _, name := range p.Delete {
		// The second time what comes in its place may stand there already.
		if e, ok := p.comes(name); ok {
			if fi, err := root.Lstat(s.in(name)); err == nil && fi.Mode().Type() == e.Mode.Type() {
				continue
			}
		}
		if err := s.discard(root, name, true); err != nil {
			return "", err
		}
	}
	for _, name := range sortedKeys(p.Other) {
		e, at := p.Other[name], s.in(name)
		if e.Mode.IsDir() {
			if err := root.Mkdir(at, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
				return "", err
			}
			if err := errors.Join(root.Chown(at, e.UID, e.GID), root.Chmod(at, e.Mode.Perm())); err != nil {
				return "", err
			}
			continue
		}
		if err := root.Remove(at); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return "", err
		}
		if err := errors.Join(root.Symlink(e.Link, at), root.Lchown(at, e.UID, e.GID)); err != nil {
			return "", err
		}
	}
	finish := func(name string) error {
		e, at := p.Files[name], s.in(name)
		when := time.Unix(0, e.Time)
		return errors.Join(root.Chown(at, e.UID, e.GID), root.Chmod(at, e.Mode.Perm()), root.Chtimes(at, when, when))
	}
	for _, name := range p.Take {
		from := path.Join(s.stage, stageNew, name)
		if _, err := root.Lstat(from); errors.Is(err, fs.ErrNotExist) {
			continue // taken the last time
		}
		if err := errors.Join(s.discard(root, name, false), root.Rename(from, s.in(name)), finish(name)); err != nil {
			return "", err
		}
	}
	for {
		h, err := t.Next()
		if err != nil {
			return "", errors.New("the copy was cut off")
		}
		if h.Name == doneName {
			break
		}
		if dir, name, _ := strings.Cut(h.Name, "/"); dir == sharesDir {
			data, err := io.ReadAll(io.LimitReader(t, 64<<10))
			if err != nil {
				return "", err
			}
			if err := writeSecret(name, strings.TrimSpace(string(data))); err != nil {
				return "", err
			}
			continue
		}
		if list, ok := h.PAXRecords[paxBlocks]; ok {
			err = s.patch(root, h.Name, list, p.Files[h.Name], t, blocks)
		} else {
			err = s.replace(root, h.Name, t)
		}
		if err = errors.Join(err, finishIf(err, finish, h.Name)); err != nil {
			return "", err
		}
	}
	if err := unix.Syncfs(int(f.Fd())); err != nil {
		return "", err
	}
	return p.Digest, os.RemoveAll(dir)
}

func finishIf(err error, finish func(string) error, name string) error {
	if err != nil {
		return nil
	}
	return finish(name)
}

// discard takes away what stands at a place: into the trash, if there is one.
func (s copySet) discard(root *os.Root, name string, folders bool) error {
	at := s.in(name)
	fi, err := root.Lstat(at)
	if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) {
		return nil
	}
	if err != nil {
		return err
	}
	if fi.IsDir() {
		if !folders {
			return fmt.Errorf("%s is a folder", name)
		}
		// Its files are gone before it. What is left nobody has listed.
		if err := root.Remove(at); err == nil || s.trash != "" && !errors.Is(err, syscall.ENOTEMPTY) {
			return err
		}
		if s.trash == "" {
			return root.RemoveAll(at)
		}
	}
	if s.trash == "" {
		return root.Remove(at)
	}
	to := path.Join(s.trash, name)
	if err := root.MkdirAll(path.Dir(to), 0o755); err != nil {
		return err
	}
	if _, err := root.Lstat(to); err == nil {
		to += time.Now().Format(".150405.000000")
	}
	return root.Rename(at, to)
}

func (s copySet) replace(root *os.Root, name string, r io.Reader) error {
	temp := path.Join(s.stage, stageTemp)
	f, err := root.OpenFile(temp, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	_, err = io.Copy(f, r)
	if err = errors.Join(err, f.Close()); err != nil {
		return err
	}
	if s.trash != "" {
		if err := s.discard(root, name, false); err != nil {
			return err
		}
	}
	return root.Rename(temp, s.in(name))
}

func (s copySet) patch(root *os.Root, name, list string, e entry, r io.Reader, blocks *blockCache) error {
	var numbers []int
	if err := json.Unmarshal([]byte(list), &numbers); err != nil {
		return err
	}
	f, err := root.OpenFile(s.in(name), os.O_WRONLY, 0)
	if err != nil {
		return err
	}
	defer f.Close()
	sums := blocks.take(s.id, name)
	buf := make([]byte, blockSize)
	for _, i := range numbers {
		from := int64(i) * blockSize
		size := min(blockSize, e.Size-from)
		if i < 0 || size <= 0 {
			return errors.New("the copy has a block outside of its file")
		}
		if _, err := io.ReadFull(r, buf[:size]); err != nil {
			return err
		}
		if _, err := f.WriteAt(buf[:size], from); err != nil {
			return err
		}
		if sums != nil && i <= len(sums) {
			sum := sha256.Sum256(buf[:size])
			if i == len(sums) {
				sums = append(sums, nil)
			}
			sums[i] = sum[:blockSum]
		}
	}
	if err := f.Truncate(e.Size); err != nil {
		return err
	}
	if want := int((e.Size + blockSize - 1) / blockSize); sums != nil && len(sums) >= want {
		blocks.put(s.id, name, e, sums[:want])
	}
	return nil
}
