package subconscious

import (
	"os"
	"path/filepath"
	"testing"
)

func TestTryLockExclusiveReportsContentionAndReleasesOnClose(t *testing.T) {
	path := filepath.Join(t.TempDir(), "worker.lock")
	first, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		t.Fatal(err)
	}
	defer first.Close()
	second, err := os.OpenFile(path, os.O_RDWR, 0600)
	if err != nil {
		t.Fatal(err)
	}
	defer second.Close()
	if locked, err := tryLockExclusive(first); !locked || err != nil {
		t.Fatalf("first lock = %v, %v; want acquired", locked, err)
	}
	if locked, err := tryLockExclusive(second); locked || err != nil {
		t.Fatalf("second lock = %v, %v; want busy", locked, err)
	}
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}
	if locked, err := tryLockExclusive(second); !locked || err != nil {
		t.Fatalf("lock after closing first handle = %v, %v; want acquired", locked, err)
	}
}
