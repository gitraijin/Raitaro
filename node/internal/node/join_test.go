package node

import (
	"testing"
	"time"
)

// A machine that joins right after "cluster init" must not get the number of the first.
func TestMembersForJoin(t *testing.T) {
	asked := 0
	members, last, err := membersForJoin(1, time.Second, func() ([]Member, int, error) {
		if asked++; asked < 3 {
			return nil, 0, nil // not on record yet
		}
		return []Member{{ID: 1}}, 1, nil
	})
	if err != nil || len(members) != 1 || last != 1 {
		t.Fatal(members, last, err)
	}
	if _, _, err := membersForJoin(1, 50*time.Millisecond, func() ([]Member, int, error) { return nil, 0, nil }); err == nil {
		t.Fatal("somebody was let in without a record of the first machine")
	}
}
