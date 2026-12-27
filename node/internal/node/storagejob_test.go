package node

import (
	"os"
	"path/filepath"
	"testing"
)

func TestStorageJobEndsWhileAsked(t *testing.T) {
	path := filepath.Join(t.TempDir(), "job.json")
	write := func(s string) { os.WriteFile(path, []byte(s), 0o600) }
	stopped := func() bool { return false }
	write(`{"phase":"copy"}`)
	if j := jobIn(path, stopped); j == nil || j.Error == "" {
		t.Fatalf("a job that stopped halfway: %+v", j)
	}
	if j := jobIn(path, func() bool { write(`{"phase":"ready"}`); return false }); j == nil || j.Error != "" || j.Phase != "ready" {
		t.Fatalf("a job that got ready in between: %+v", j)
	}
	write(`{"phase":"copy"}`)
	if j := jobIn(path, func() bool { os.Remove(path); return false }); j != nil {
		t.Fatalf("a job that ended in between: %+v", j)
	}
}
