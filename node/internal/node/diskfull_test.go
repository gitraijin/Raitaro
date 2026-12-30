package node

import "testing"

func TestDiskTaken(t *testing.T) {
	const gb = 1 << 30
	members := []Member{{ID: 1}, {ID: 2}, {ID: 3}}
	for name, c := range map[string]struct {
		free    uint64
		standby []string
		room    map[string]uint64
		want    int
	}{
		"room here":                {2 * gb, []string{"m2"}, map[string]uint64{"m2": 50 * gb}, -1},
		"full, the other has room": {gb / 2, []string{"m2"}, map[string]uint64{"m2": 50 * gb}, 1},
		"not caught up":            {gb / 2, nil, map[string]uint64{"m2": 50 * gb}, -1},
		"both full":                {gb / 2, []string{"m2"}, map[string]uint64{"m2": 2 * gb}, -1},
		"no answer":                {gb / 2, []string{"m2"}, nil, -1},
		"the one with most room":   {0, []string{"m2", "m3"}, map[string]uint64{"m2": 5 * gb, "m3": 50 * gb}, 2},
	} {
		if got := diskTaken(c.free, c.standby, members, c.room); got != c.want {
			t.Errorf("%s: %d, want %d", name, got, c.want)
		}
	}
}
