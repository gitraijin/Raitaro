package node

import (
	"os"
	"path/filepath"
	"testing"
)

func TestClearDir(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"a.efi", "b.efi"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Mkdir(filepath.Join(dir, "sub"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := clearDir(dir); err != nil {
		t.Fatal(err)
	}
	left, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("dir itself must stay: %v", err)
	}
	if len(left) != 0 {
		t.Fatalf("left behind: %v", left)
	}
	if err := clearDir(filepath.Join(dir, "missing")); err == nil {
		t.Fatal("a missing dir must be an error")
	}
}
