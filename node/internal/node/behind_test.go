package node

import "testing"

func TestBehind(t *testing.T) {
	for _, c := range []struct {
		blocks, headers int64
		want            bool
	}{{981985, 982142, true}, {982142, 982142, false}, {982136, 982142, false}, {982135, 982142, true}, {0, 0, false}} {
		if got := behind(c.blocks, c.headers); got != c.want {
			t.Errorf("behind(%d, %d) = %v", c.blocks, c.headers, got)
		}
	}
}
