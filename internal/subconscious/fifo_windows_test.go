//go:build windows

package subconscious

import "testing"

// mkfifo skips the test: Windows has no named pipes in the file system.
func mkfifo(t *testing.T, _ string) {
	t.Helper()
	t.Skip("named pipes in the file system are Unix-only")
}
