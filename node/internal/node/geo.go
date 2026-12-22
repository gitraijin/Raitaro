package node

// In which country an address is, for the map of the peers. The table is part of the
// program (webdev/geo.py): nobody outside learns whom this node talks to.

import (
	"bytes"
	"compress/gzip"
	_ "embed"
	"encoding/binary"
	"io"
	"net/netip"
	"sort"
	"sync"
)

//go:embed geo.bin.gz
var geoPacked []byte

type geoTable struct {
	width  int // bytes of an address
	starts []byte
	names  []byte
}

var geoTables = sync.OnceValue(func() (out [2]geoTable) {
	z, err := gzip.NewReader(bytes.NewReader(geoPacked))
	if err != nil {
		return
	}
	data, err := io.ReadAll(z)
	if err != nil {
		return
	}
	for i, width := range []int{4, 6} {
		n := int(binary.BigEndian.Uint32(data))
		data = data[4:]
		out[i] = geoTable{width: width, starts: data[:n*width], names: data[n*width : n*width+2*n]}
		data = data[n*width+2*n:]
	}
	return
})

// country is a code of two letters, or "".
func country(a netip.Addr) string {
	a = a.Unmap()
	if !a.IsValid() || !a.IsGlobalUnicast() || a.IsPrivate() {
		return ""
	}
	t, key := geoTables()[0], a.AsSlice()
	if a.Is6() {
		t = geoTables()[1]
	}
	if t.width == 0 {
		return ""
	}
	key = key[:t.width]
	i := sort.Search(len(t.names)/2, func(i int) bool { return bytes.Compare(t.starts[i*t.width:(i+1)*t.width], key) > 0 }) - 1
	if i < 0 {
		return ""
	}
	return string(t.names[2*i : 2*i+2])
}
