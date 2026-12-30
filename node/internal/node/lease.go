package node

import (
	"context"
	"fmt"
	"log"
	"net/http"
	"time"
)

// In this file lnd stands for Core Lightning, too.
//
// Two lnd with the same wallet can lose the channels' money. What keeps an old
// one quiet when another machine takes over:
//
//  1. lnd only runs next to the primary database, and an old primary cannot
//     commit anything, because commits need the standby.
//  2. Nothing lnd sends leaves the machine before a round has confirmed it as
//     the active one (gate.go). Rounds run back to back while lnd waits.
//  3. When the answer is no, lnd's connections are cut and lnd is killed.

const (
	roundEvery = time.Second
	leaseLife  = 3 * time.Second
	// Without any answer for this long, lnd is stopped although nobody said no.
	leaseGiveUp = 10 * time.Second
)

// The wall clock may jump, and one set back would keep an old answer fresh for
// hours. This one only runs forward. It starts at an hour, so that zero, never
// confirmed, is long ago from the first moment on.
var started = time.Now().Add(-time.Hour)

func sinceStart() time.Duration { return time.Since(started) }

// Active: this machine was confirmed as the active one just now.
func (n *Node) Active() bool {
	return sinceStart()-time.Duration(n.confirmed.Load()) < leaseLife
}

// confirm asks whether lnd may run here. sure = false means nobody could say.
func (n *Node) confirm(ctx context.Context) (yes, sure bool) {
	if n.Setup() == nil || !dataReady() {
		return false, true
	}
	c := n.Cluster()
	if c == nil {
		return unitState(unitPostgres) == "active" && postgresReady(), true
	}
	if !c.self().data() || n.removed.Load() {
		return false, true
	}
	ctx, cancel := context.WithTimeout(ctx, 2500*time.Millisecond)
	defer cancel()
	leader, err := leaderName(ctx, c)
	if err != nil {
		return false, false
	}
	if leader != c.self().node() {
		return false, true
	}
	// Holding the lock is not enough: Postgres must also be the primary by now.
	req, err := http.NewRequestWithContext(ctx, "GET", fmt.Sprintf("http://[%s]:8008/primary", c.self().Addr), nil)
	if err != nil {
		return false, false
	}
	res, err := rpcClient.Do(req)
	if err != nil {
		return false, unitState(unitPostgres) != "active"
	}
	res.Body.Close()
	return res.StatusCode == http.StatusOK, true
}

func (n *Node) runLease(ctx context.Context) {
	was := false
	for {
		round := n.gate.begin()
		yes, sure := n.confirm(ctx)
		if n.handedOver.Load() {
			yes, sure = false, true
		}
		n.gate.end(round, yes)
		switch {
		case yes:
			n.confirmed.Store(int64(sinceStart()))
			if !was {
				was = true
				log.Print("this machine is active")
				n.wake()
			}
		case sure || sinceStart()-time.Duration(n.confirmed.Load()) > leaseGiveUp:
			if was {
				was = false
				log.Print("this machine is not active any more")
			}
			n.confirmed.Store(0)
			killLightning(ctx)
		}
		select {
		case <-ctx.Done():
			return
		case <-n.gate.wakeup: // lnd is waiting to send: next round now
		case <-time.After(roundEvery):
		}
	}
}

// killLightning ends both, whatever was chosen: nothing may be left running.
func killLightning(ctx context.Context) {
	for _, unit := range []string{unitLnd, unitCln} {
		switch unitState(unit) {
		case "active", "activating", "reloading", "deactivating":
			log.Printf("killing %s", unit)
			if err := systemctl(ctx, "kill", "-s", "KILL", unit); err != nil {
				log.Print(err)
			}
			systemctl(ctx, "stop", unit)
		}
	}
}
