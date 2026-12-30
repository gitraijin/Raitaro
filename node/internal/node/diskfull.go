package node

import (
	"context"
	"log"
	"slices"
	"time"

	"raitaro/internal/api"
)

// A full disk does not bring Postgres down: it goes on and refuses whatever
// needs room. The machine would stay the active one with a Lightning that can
// write nothing, next to a standby with an empty disk. So the active machine
// hands over before it comes to that.

const (
	diskLeast = 1 << 30       // with less than this left, a machine should not be the active one
	diskTaker = 4 * diskLeast // and this much the other one needs, so that it does not go back and forth
)

// diskTaken is the machine that should take over from this one, or -1.
func diskTaken(free uint64, standby []string, others []Member, room map[string]uint64) int {
	if free >= diskLeast {
		return -1
	}
	best := -1
	for i, m := range others {
		if r := room[m.node()]; slices.Contains(standby, m.node()) && r >= diskTaker && (best < 0 || r > room[others[best].node()]) {
			best = i
		}
	}
	return best
}

func (n *Node) watchFullDisk(ctx context.Context) {
	wait := 5 * time.Second
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
		wait = 5 * time.Second
		c := n.Cluster()
		total, free := disk()
		if c == nil || c.Secrets == nil || total == 0 || free >= diskLeast || !n.Active() || n.switching.Load() {
			continue
		}
		look, cancel := context.WithTimeout(ctx, 15*time.Second)
		standby, err := syncStandby(look, c)
		room := map[string]uint64{}
		for _, m := range c.Members {
			var r api.Machine
			if m.ID != c.Self && m.data() && callPeer(look, c, m, "GET", "/resources", nil, &r) == nil {
				room[m.node()] = r.DiskFree
			}
		}
		cancel()
		if err != nil {
			continue
		}
		to := diskTaken(free, standby, c.Members, room)
		if to < 0 {
			continue
		}
		log.Printf("the data disk is full (%d MB left): handing over to %s", free>>20, c.Members[to].Name)
		act, cancel := context.WithTimeout(ctx, 2*time.Minute)
		if err := n.Switchover(act, c.Members[to].node()); err != nil {
			log.Printf("handing over: %v", err)
		}
		cancel()
		wait = 30 * time.Second // stopping Lightning again and again helps nobody
	}
}
