package node

import (
	"errors"
	"testing"
)

func TestRetryBusy(t *testing.T) {
	busy, other := errors.New("umount /boot: target is busy."), errors.New("umount /boot: not mounted")
	for _, x := range []struct {
		answers []error
		want    error
		calls   int
	}{
		{[]error{nil}, nil, 1},
		{[]error{busy, busy, nil}, nil, 3},
		{[]error{busy, other}, other, 2},
		{[]error{busy, busy, busy, busy, nil}, busy, 4},
	} {
		calls := 0
		err := retryBusy(4, 0, func() error { calls++; return x.answers[calls-1] })
		if err != x.want || calls != x.calls {
			t.Errorf("%v after %d calls, want %v after %d", err, calls, x.want, x.calls)
		}
	}
}
