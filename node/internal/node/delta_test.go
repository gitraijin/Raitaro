package node

import (
	"bytes"
	"fmt"
	"io/fs"
	"maps"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type copyTest struct {
	t        *testing.T
	from, to string // base folders
	set      copySet
	blocks   blockCache
}

func newCopyTest(t *testing.T, trash string) *copyTest {
	c := &copyTest{t: t, from: t.TempDir(), to: t.TempDir()}
	c.set = copySet{id: "x", base: c.to, data: "x", stage: ".copy-x", trash: trash, paths: []string{"data"}}
	for _, base := range []string{c.from, c.to} {
		if err := os.MkdirAll(base+"/x", 0o700); err != nil {
			t.Fatal(err)
		}
	}
	return c
}

func (c *copyTest) root(base string) *os.Root {
	r, err := os.OpenRoot(base + "/x")
	if err != nil {
		c.t.Fatal(err)
	}
	c.t.Cleanup(func() { r.Close() })
	return r
}

func (c *copyTest) put(base, name string, data []byte, when int64) {
	c.t.Helper()
	at := filepath.Join(base, "x/data", name)
	if err := os.MkdirAll(filepath.Dir(at), 0o755); err != nil {
		c.t.Fatal(err)
	}
	if err := os.WriteFile(at, data, 0o644); err != nil {
		c.t.Fatal(err)
	}
	if err := os.Chtimes(at, time.Unix(when, 0), time.Unix(when, 0)); err != nil {
		c.t.Fatal(err)
	}
}

// delta does what pullSet does without the network, and returns its size.
func (c *copyTest) delta(merge bool) int {
	c.t.Helper()
	have, err := c.set.tree()
	if err != nil {
		c.t.Fatal(err)
	}
	staged, _ := c.set.staged()
	for name, e := range staged {
		if _, there := have[name]; !there {
			e.Staged = true
			have[name] = e
		}
	}
	for name, e := range have {
		if e.Mode.IsRegular() && e.Size >= patchFrom {
			at := c.to + "/x"
			if e.Staged {
				at = filepath.Join(c.to, c.set.stage, stageNew)
			}
			root, _ := os.OpenRoot(at)
			e.Blocks, err = blocksOfFile(root, name)
			root.Close()
			if err != nil {
				c.t.Fatal(err)
			}
			have[name] = e
			c.blocks.put("x", name, e, e.Blocks)
		}
	}
	var b bytes.Buffer
	if err := writeDelta(&b, c.root(c.from), c.set.paths, nil, have, merge); err != nil {
		c.t.Fatal(err)
	}
	size := b.Len()
	if err := c.set.putJournal(&b); err != nil {
		c.t.Fatal(err)
	}
	return size
}

func (c *copyTest) apply() {
	c.t.Helper()
	digest, err := c.set.apply(&c.blocks)
	if err != nil {
		c.t.Fatal(err)
	}
	if t, _ := readTree(c.root(c.from), c.set.paths); t.digest() != digest {
		c.t.Fatal("not the digest of the source")
	}
}

func (c *copyTest) equal() {
	c.t.Helper()
	a, _ := readTree(c.root(c.from), c.set.paths)
	b, _ := readTree(c.root(c.to), c.set.paths)
	if a.digest() != b.digest() {
		for _, name := range sortedKeys(a) {
			if e, ok := b[name]; !ok || !e.same(a[name]) {
				c.t.Errorf("%s: %+v, want %+v", name, e, a[name])
			}
		}
		for name := range b {
			if _, ok := a[name]; !ok {
				c.t.Errorf("%s should be gone", name)
			}
		}
		c.t.FailNow()
	}
	for name, e := range a {
		if e.Mode.IsRegular() {
			x, _ := os.ReadFile(filepath.Join(c.from, "x", name))
			y, _ := os.ReadFile(filepath.Join(c.to, "x", name))
			if !bytes.Equal(x, y) {
				c.t.Fatalf("%s: other content", name)
			}
		}
	}
}

func noise(r *rand.Rand, n int) []byte {
	b := make([]byte, n)
	for i := range b {
		b[i] = byte(r.Uint32())
	}
	return b
}

// Whatever changes, also from a file into a folder and back: the copy becomes
// the same, also when the power goes away at any moment while it is put in place.
func TestDeltaFollowsEveryChange(t *testing.T) {
	r := rand.New(rand.NewPCG(1, 2))
	c := newCopyTest(t, "")
	names := []string{"a", "b", "c", "a/a", "a/b", "b/a", "b/b/c", "c/a"}
	when := int64(1000)
	for round := range 150 {
		for range 1 + r.IntN(4) {
			name := names[r.IntN(len(names))]
			at := filepath.Join(c.from, "x/data", name)
			for dir := filepath.Dir(name); dir != "."; dir = filepath.Dir(dir) { // a file in the way
				if fi, err := os.Lstat(filepath.Join(c.from, "x/data", dir)); err == nil && !fi.IsDir() {
					os.Remove(filepath.Join(c.from, "x/data", dir))
				}
			}
			when++
			os.MkdirAll(filepath.Dir(at), 0o755)
			switch r.IntN(5) {
			case 0:
				os.RemoveAll(at)
			case 1:
				os.RemoveAll(at)
				os.Symlink("nowhere", at)
			case 2:
				os.RemoveAll(at)
				os.Mkdir(at, 0o750)
			default:
				os.RemoveAll(at)
				c.put(c.from, name, noise(r, r.IntN(2000)), when)
			}
		}
		if round%3 == 0 { // files that arrived before, as fetchWhole leaves them
			c.stageMissing()
		}
		c.delta(false)
		if round%2 == 0 {
			c.interrupt(r)
		}
		c.apply()
		c.equal()
	}
}

func (c *copyTest) stageMissing() {
	c.t.Helper()
	root := c.root(c.from)
	theirs, _ := readTree(root, c.set.paths)
	have, _ := c.set.tree()
	maps.DeleteFunc(theirs, func(name string, e entry) bool { _, there := have[name]; return there || !e.Mode.IsRegular() })
	var b bytes.Buffer
	if err := writeWhole(&b, root, c.set.paths, sortedKeys(theirs)); err != nil {
		c.t.Fatal(err)
	}
	if err := c.set.putStage(&b, theirs, func(int64) {}); err != nil {
		c.t.Fatal(err)
	}
}

// interrupt puts the copy in place but keeps the journal, as if the power had
// gone before it was removed; sometimes only a part of the stage was used.
func (c *copyTest) interrupt(r *rand.Rand) {
	c.t.Helper()
	dir := filepath.Join(c.to, c.set.stage)
	keep := c.t.TempDir()
	if out, err := exec.Command("cp", "-a", dir+"/.", keep).CombinedOutput(); err != nil {
		c.t.Fatal(string(out))
	}
	c.apply()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		c.t.Fatal(err)
	}
	if err := os.Rename(filepath.Join(keep, ready), filepath.Join(dir, ready)); err != nil {
		c.t.Fatal(err)
	}
}

func TestDeltaSendsOnlyChangedBlocks(t *testing.T) {
	r := rand.New(rand.NewPCG(3, 4))
	c := newCopyTest(t, "")
	data := noise(r, 9*blockSize+100)
	c.put(c.from, "db", data, 1)
	c.stageMissing()
	if n := c.delta(false); n > 64<<10 {
		t.Errorf("%d bytes, though the file is in the stage", n)
	}
	c.apply()
	c.equal()

	data[3*blockSize+5]++
	data = append(data, noise(r, blockSize)...)
	c.put(c.from, "db", data, 2)
	if n := c.delta(false); n > 3*blockSize+64<<10 {
		t.Errorf("%d bytes for three blocks", n)
	}
	c.interrupt(r)
	c.apply()
	c.equal()

	c.put(c.from, "db", data[:5*blockSize+7], 3) // shorter
	c.delta(false)
	c.apply()
	c.equal()
	e := entry{Size: 5*blockSize + 7, Time: time.Unix(3, 0).UnixNano()}
	want, _ := hashBlocks(bytes.NewReader(data[:5*blockSize+7]))
	if got := c.blocks.get("x", "data/db", e); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Error("the remembered sums are not those of the file")
	}
}

func TestDeltaMerge(t *testing.T) {
	c := newCopyTest(t, "trash/day")
	c.put(c.from, "newer-there", []byte("there"), 20)
	c.put(c.from, "newer-here", []byte("there"), 10)
	c.put(c.from, "only-there", []byte("there"), 10)
	c.put(c.to, "newer-there", []byte("here"), 10)
	c.put(c.to, "newer-here", []byte("here"), 20)
	c.put(c.to, "only-here", []byte("here"), 10)
	c.delta(true)
	c.apply()
	for name, want := range map[string]string{"x/data/newer-there": "there", "x/data/newer-here": "here", "x/data/only-there": "there",
		"x/data/only-here": "here", "trash/day/data/newer-there": "here"} {
		if got, _ := os.ReadFile(filepath.Join(c.to, name)); string(got) != want {
			t.Errorf("%s: %q, want %q", name, got, want)
		}
	}
}

func TestDeltaTrash(t *testing.T) {
	c := newCopyTest(t, "trash/day")
	c.put(c.from, "a/photo", []byte("1"), 1)
	c.delta(false)
	c.apply()
	os.RemoveAll(c.from + "/x/data/a")
	c.delta(false)
	c.apply()
	c.equal()
	if got, _ := os.ReadFile(c.to + "/trash/day/data/a/photo"); string(got) != "1" {
		t.Error("a deleted file is not in the trash")
	}
	// The whole folder gone is a mistake, not a wish.
	c.set.paths = []string{"files"}
	os.MkdirAll(c.to+"/x/files", 0o755)
	os.WriteFile(c.to+"/x/files/f", nil, 0o644)
	c.delta(false)
	if _, err := c.set.apply(&c.blocks); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(c.to + "/x/files/f"); err != nil {
		t.Error("the shared files went with a missing folder")
	}
}

func TestDeltaRefuses(t *testing.T) {
	c := newCopyTest(t, "")
	c.put(c.from, "f", []byte("data"), 1)
	var b bytes.Buffer
	if err := writeDelta(&b, c.root(c.from), []string{"data"}, nil, tree{}, false); err != nil {
		t.Fatal(err)
	}
	if err := c.set.putJournal(bytes.NewReader(b.Bytes()[:b.Len()-3000])); err == nil || c.set.isReady() {
		t.Error("took a copy that was cut off")
	}
	c.set.paths = []string{"other"}
	if err := c.set.putJournal(bytes.NewReader(b.Bytes())); err == nil || c.set.isReady() {
		t.Error("took files of other folders")
	}
	// Links lead out of the folder: nothing is written through them.
	c.set.paths = []string{"data"}
	outside := t.TempDir()
	os.Symlink(outside, c.to+"/x/data")
	if err := c.set.putJournal(bytes.NewReader(b.Bytes())); err != nil {
		t.Fatal(err)
	}
	c.set.apply(&c.blocks)
	if list, _ := os.ReadDir(outside); len(list) > 0 {
		t.Error("wrote through a link")
	}
	for _, name := range []string{"../x", "/data/x", "data/../../x", "other", ""} {
		if below([]string{"data"}, name) {
			t.Errorf("%q counts as below data", name)
		}
	}
	if _, err := fs.Stat(c.root(c.from).FS(), "data/f"); err != nil {
		t.Error(err)
	}
}

func TestEmptyTrash(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 12, 22, 0, 0, 0, 0, time.UTC)
	for _, d := range []string{"2026-11-01", "2026-12-20", "before-the-cluster"} {
		os.Mkdir(filepath.Join(dir, d), 0o755)
	}
	emptyTrash(dir, now)
	list, _ := os.ReadDir(dir)
	var names []string
	for _, d := range list {
		names = append(names, d.Name())
	}
	if strings.Join(names, " ") != "2026-12-20 before-the-cluster" {
		t.Error(names)
	}
}
