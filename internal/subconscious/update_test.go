package subconscious

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// fakeRelease serves VERSION, checksums.txt and this platform's asset.
func fakeRelease(t *testing.T, latest string, binary []byte, sum string) *httptest.Server {
	t.Helper()
	name := assetName(runtime.GOOS, runtime.GOARCH)
	if sum == "" {
		digest := sha256.Sum256(binary)
		sum = hex.EncodeToString(digest[:])
	}
	files := map[string]string{
		"/VERSION":       latest + "\n",
		"/checksums.txt": sum + "  " + name + "\n" + strings.Repeat("0", 64) + "  subconscious-other-os\n",
		"/" + name:       string(binary),
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, ok := files[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		w.Write([]byte(body))
	}))
	t.Cleanup(server.Close)
	t.Setenv("SUBCONSCIOUS_UPDATE_URL", server.URL)
	return server
}

// installedBinary points the updater at a stand-in for the running binary.
func installedBinary(t *testing.T, running string) string {
	t.Helper()
	exe := filepath.Join(t.TempDir(), "subconscious")
	if err := os.WriteFile(exe, []byte("old binary"), 0o755); err != nil {
		t.Fatal(err)
	}
	oldVersion, oldPath := version, executablePath
	version = running
	executablePath = func() (string, error) { return exe, nil }
	t.Cleanup(func() { version, executablePath = oldVersion, oldPath })
	return exe
}

func ledgerEvents(t *testing.T, a app) []string {
	t.Helper()
	rows, err := a.readLedger()
	if err != nil {
		t.Fatal(err)
	}
	var events []string
	for _, row := range rows {
		events = append(events, row.Event)
	}
	return events
}

func TestNewerVersion(t *testing.T) {
	for _, tc := range []struct {
		latest, current string
		want            bool
	}{
		{"v0.2.0", "v0.1.9", true},
		{"v0.10.0", "v0.9.0", true},
		{"v1.0.0", "v1.0.0", false},
		{"v0.9.0", "v1.0.0", false},
		{"v1.0.0", "dev", true},
		{"garbage", "v1.0.0", false},
		{"1.0.0", "v0.1.0", false},
	} {
		if got := newerVersion(tc.latest, tc.current); got != tc.want {
			t.Errorf("newerVersion(%q, %q) = %v, want %v", tc.latest, tc.current, got, tc.want)
		}
	}
}

func TestUpdateReplacesBinaryWhenNewer(t *testing.T) {
	exe := installedBinary(t, "v0.1.0")
	fakeRelease(t, "v0.2.0", []byte("new binary"), "")
	a := app{state: t.TempDir()}
	var out bytes.Buffer
	if code := a.run([]string{"update"}, nil, &out, &out); code != 0 {
		t.Fatalf("update exited %d: %s", code, out.String())
	}
	if got, _ := os.ReadFile(exe); string(got) != "new binary" {
		t.Fatalf("binary = %q, want the release asset", got)
	}
	if info, _ := os.Stat(exe); runtime.GOOS != "windows" && info.Mode().Perm()&0o100 == 0 {
		t.Fatalf("updated binary is not executable: %v", info.Mode())
	}
	if !strings.Contains(out.String(), "v0.1.0 -> v0.2.0") {
		t.Fatalf("output %q does not report the update", out.String())
	}
	if events := ledgerEvents(t, a); len(events) != 1 || events[0] != "updated" {
		t.Fatalf("ledger events = %v, want [updated]", events)
	}
	leftovers, _ := filepath.Glob(filepath.Join(filepath.Dir(exe), ".subconscious-update-*"))
	if len(leftovers) != 0 {
		t.Fatalf("temporary files left behind: %v", leftovers)
	}
}

func TestUpdateCheckOnlyReports(t *testing.T) {
	exe := installedBinary(t, "v0.1.0")
	fakeRelease(t, "v0.2.0", []byte("new binary"), "")
	var out bytes.Buffer
	if code := (app{state: t.TempDir()}).run([]string{"update", "--check"}, nil, &out, &out); code != 0 {
		t.Fatalf("update --check exited %d: %s", code, out.String())
	}
	if got, _ := os.ReadFile(exe); string(got) != "old binary" {
		t.Fatalf("--check changed the binary to %q", got)
	}
	if !strings.Contains(out.String(), "v0.2.0 available") {
		t.Fatalf("output %q does not report the new version", out.String())
	}
}

func TestUpdateUpToDateKeepsBinary(t *testing.T) {
	exe := installedBinary(t, "v0.2.0")
	fakeRelease(t, "v0.2.0", []byte("new binary"), "")
	var out bytes.Buffer
	if code := (app{state: t.TempDir()}).run([]string{"update"}, nil, &out, &out); code != 0 {
		t.Fatalf("update exited %d: %s", code, out.String())
	}
	if got, _ := os.ReadFile(exe); string(got) != "old binary" || !strings.Contains(out.String(), "up to date") {
		t.Fatalf("binary %q, output %q; want unchanged and up to date", got, out.String())
	}
}

func TestUpdateRejectsChecksumMismatch(t *testing.T) {
	exe := installedBinary(t, "v0.1.0")
	fakeRelease(t, "v0.2.0", []byte("tampered binary"), strings.Repeat("ab", 32))
	a := app{state: t.TempDir()}
	var out bytes.Buffer
	if code := a.run([]string{"update"}, nil, &out, &out); code == 0 {
		t.Fatal("update with a bad checksum succeeded")
	}
	if got, _ := os.ReadFile(exe); string(got) != "old binary" {
		t.Fatalf("binary replaced despite checksum mismatch: %q", got)
	}
	if events := ledgerEvents(t, a); len(events) != 1 || events[0] != "update-failed" {
		t.Fatalf("ledger events = %v, want [update-failed]", events)
	}
}

func TestAutoUpdateFailureIsSilentAndLogged(t *testing.T) {
	exe := installedBinary(t, "v0.1.0")
	server := fakeRelease(t, "v0.2.0", []byte("new binary"), "")
	server.Close()
	a := app{state: t.TempDir()}
	var out bytes.Buffer
	if code := a.run([]string{"auto-update", a.state}, nil, &out, &out); code != 0 || out.Len() != 0 {
		t.Fatalf("auto-update exited %d with output %q", code, out.String())
	}
	if got, _ := os.ReadFile(exe); string(got) != "old binary" {
		t.Fatalf("binary changed after a failed check: %q", got)
	}
	if events := ledgerEvents(t, a); len(events) != 1 || events[0] != "update-failed" {
		t.Fatalf("ledger events = %v, want [update-failed]", events)
	}
}

func TestAutoUpdateInstallsNewRelease(t *testing.T) {
	exe := installedBinary(t, "v0.1.0")
	fakeRelease(t, "v0.2.0", []byte("new binary"), "")
	a := app{state: t.TempDir()}
	a.autoUpdate()
	if got, _ := os.ReadFile(exe); string(got) != "new binary" {
		t.Fatalf("binary = %q after auto-update", got)
	}
	if events := ledgerEvents(t, a); len(events) != 1 || events[0] != "updated" {
		t.Fatalf("ledger events = %v, want [updated]", events)
	}
}

func TestAutoUpdateSkipsDevBuildsAndOptOut(t *testing.T) {
	for _, tc := range []struct{ name, running, env string }{
		{"dev build", "dev", ""},
		{"opted out", "v0.1.0", "off"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			exe := installedBinary(t, tc.running)
			fakeRelease(t, "v0.2.0", []byte("new binary"), "")
			t.Setenv("SUBCONSCIOUS_AUTO_UPDATE", tc.env)
			spawned := 0
			a := app{state: t.TempDir(), spawnUpdate: func() error { spawned++; return nil }}
			a.scheduleUpdateCheck()
			a.autoUpdate()
			if got, _ := os.ReadFile(exe); string(got) != "old binary" || spawned != 0 {
				t.Fatalf("binary %q, %d spawns; want no update", got, spawned)
			}
		})
	}
}

func TestHookSchedulesUpdateCheckAtMostDaily(t *testing.T) {
	installedBinary(t, "v0.1.0")
	t.Setenv("SUBCONSCIOUS_UPDATE_URL", "http://127.0.0.1:1") // the hook must not fetch it
	spawned := 0
	a := app{state: t.TempDir(), spawnUpdate: func() error { spawned++; return nil }}
	var out bytes.Buffer
	for range 3 {
		if code := a.run([]string{"hook", "tool"}, strings.NewReader("{}"), &out, &out); code != 0 {
			t.Fatalf("hook exited %d", code)
		}
	}
	if spawned != 1 || out.Len() != 0 {
		t.Fatalf("hook spawned %d update checks and printed %q; want 1 and nothing", spawned, out.String())
	}
	old := time.Now().Add(-25 * time.Hour)
	if err := os.Chtimes(filepath.Join(a.state, updateCheckFile), old, old); err != nil {
		t.Fatal(err)
	}
	a.run([]string{"hook", "tool"}, strings.NewReader("{}"), &out, &out)
	if spawned != 2 {
		t.Fatalf("a day later the hook spawned %d checks in total, want 2", spawned)
	}
}

func TestVersionCommand(t *testing.T) {
	installedBinary(t, "v1.2.3")
	var out bytes.Buffer
	if code := (app{}).run([]string{"version"}, nil, &out, &out); code != 0 || out.String() != "v1.2.3\n" {
		t.Fatalf("version exited %d with %q", code, out.String())
	}
}
