package node

import (
	"context"
	"testing"
	"time"

	"raitaro/internal/api"
)

func TestRecentBitcoin(t *testing.T) {
	release := make(chan api.Bitcoin)
	r := recentBitcoin{ask: func(context.Context) api.Bitcoin { return <-release }}
	if b := r.get(time.Millisecond); b.Ready || b.Detail == "" {
		t.Errorf("no answer yet: %+v", b)
	}
	release <- api.Bitcoin{Ready: true, Blocks: 1}
	for r.get(time.Millisecond).Blocks != 1 { // the next question is under way and slow
	}
	go func() { release <- api.Bitcoin{Ready: true, Blocks: 2} }()
	if b := r.get(5 * time.Second); b.Blocks != 2 {
		t.Errorf("a quick answer is the new one: %+v", b)
	}
}
