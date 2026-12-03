//go:build !windows

package subconscious

import (
	"syscall"
	"testing"
)

// mkfifo creates a named pipe so a test can control when a reader sees data.
func mkfifo(t *testing.T, path string) {
	t.Helper()
	if err := syscall.Mkfifo(path, 0600); err != nil {
		t.Fatal(err)
	}
}
