package node

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"math/rand/v2"
	"os"
	"path/filepath"
	"testing"
)

func TestCopyDisk(t *testing.T) {
	image := make([]byte, 9<<20+77)
	for i := range image {
		image[i] = byte(rand.Uint32())
	}
	sum := sha256.Sum256(image)
	want := hex.EncodeToString(sum[:])
	var packed bytes.Buffer
	z := gzip.NewWriter(&packed)
	z.Write(image)
	z.Close()
	copyOf := func(data []byte, want string) ([]byte, error) {
		seed, dev := filepath.Join(t.TempDir(), "s.gz"), filepath.Join(t.TempDir(), "dev")
		os.WriteFile(seed, data, 0o600)
		os.WriteFile(dev, make([]byte, 12<<20), 0o600)
		err := copyDisk(seed, dev, int64(len(image)), want)
		got, _ := os.ReadFile(dev)
		return got, err
	}
	if got, err := copyOf(packed.Bytes(), want); err != nil || !bytes.Equal(got[:len(image)], image) {
		t.Fatal("not copied:", err)
	}
	// A medium that is damaged or changed leaves nothing that starts.
	for name, c := range map[string]struct {
		data []byte
		want string
	}{"cut off": {packed.Bytes()[:packed.Len()/2], want}, "changed": {packed.Bytes(), hex.EncodeToString(make([]byte, 32))}} {
		got, err := copyOf(c.data, c.want)
		if !errors.Is(err, errSeed) || !bytes.Equal(got[:1<<20], make([]byte, 1<<20)) {
			t.Errorf("%s: %v", name, err)
		}
	}
}
