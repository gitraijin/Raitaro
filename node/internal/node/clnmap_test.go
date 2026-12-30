package node

import (
	"bytes"
	"compress/gzip"
	"os"
	"path/filepath"
	"testing"
)

func TestClnMap(t *testing.T) {
	for _, c := range []struct {
		network, chain string
		want           bool
	}{{"mainnet", "prune", true}, {"mainnet", "full", false}, {"signet", "prune", false}, {"regtest", "prune", false}} {
		if clnMapWanted(c.network, c.chain) != c.want {
			t.Errorf("%s %s", c.network, c.chain)
		}
	}
	file := filepath.Join(t.TempDir(), "map.gz")
	if id, data, err := readClnMap(file); id != "" || data != nil || err != nil {
		t.Error("an image without a map is fine")
	}
	put := func(data []byte) {
		var b bytes.Buffer
		z := gzip.NewWriter(&b)
		z.Write(data)
		z.Close()
		os.WriteFile(file, b.Bytes(), 0o600)
	}
	want := bytes.Repeat([]byte("map"), 1000)
	put(want)
	id, data, err := readClnMap(file)
	if len(id) != 64 || !bytes.Equal(data, want) || err != nil {
		t.Error(id, len(data), err)
	}
	put([]byte("x"))
	if _, _, err := readClnMap(file); err == nil {
		t.Error("a map of one byte")
	}
	os.WriteFile(file, []byte("no gzip"), 0o600)
	if _, _, err := readClnMap(file); err == nil {
		t.Error("not a map")
	}
}
