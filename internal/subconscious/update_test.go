package subconscious

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func updateBinaries(t *testing.T) map[string][]byte {
	t.Helper()
	binaries := map[string][]byte{}
	for _, v := range []string{"dev", "v0.1.0", "v0.2.0", "v0.3.0"} {
		path := filepath.Join(t.TempDir(), "subconscious.exe")
		cmd := exec.Command("go", "build", "-o", path, "-ldflags=-X github.com/Jonksar/subconscious/internal/subconscious.version="+v, "./cmd/subconscious")
		cmd.Dir = "../.."
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("build %s: %v: %s", v, err, out)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		binaries[v] = data
	}
	return binaries
}

func installUpdateBinary(t *testing.T, data []byte) string {
	t.Helper()
	exe := filepath.Join(t.TempDir(), "subconscious")
	if runtime.GOOS == "windows" {
		exe += ".exe"
	}
	if err := os.WriteFile(exe, data, 0o755); err != nil {
		t.Fatal(err)
	}
	return exe
}

func updateCommand(t *testing.T, exe, state, release string, args ...string) *exec.Cmd {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	t.Cleanup(cancel)
	cmd := exec.CommandContext(ctx, exe, args...)
	cmd.Env = append(os.Environ(), "SUBCONSCIOUS_STATE="+state, "SUBCONSCIOUS_UPDATE_URL="+release, "SUBCONSCIOUS_AUTO_UPDATE=on")
	return cmd
}

func assertUpdateVersion(t *testing.T, exe, want string) {
	t.Helper()
	out, err := exec.Command(exe, "version").CombinedOutput()
	if err != nil || strings.TrimSpace(string(out)) != want {
		t.Fatalf("installed version = %q, %v; want %s", out, err, want)
	}
}

func updateLedgerEvents(t *testing.T, state string) []string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(state, "ledger.jsonl"))
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	data = bytes.TrimSpace(data)
	if len(data) == 0 {
		return nil
	}
	var events []string
	for _, line := range bytes.Split(data, []byte("\n")) {
		var row struct{ Event string }
		if err := json.Unmarshal(line, &row); err != nil {
			t.Fatal(err)
		}
		events = append(events, row.Event)
	}
	return events
}

func serveUpdateRelease(t *testing.T, latest string, binary []byte, checksum string) *httptest.Server {
	t.Helper()
	name := "subconscious-" + runtime.GOOS + "-" + runtime.GOARCH
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	if checksum == "" {
		sum := sha256.Sum256(binary)
		checksum = hex.EncodeToString(sum[:])
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/VERSION":
			fmt.Fprintln(w, latest)
		case "/checksums.txt":
			fmt.Fprintf(w, "%s  %s\n", checksum, name)
		case "/" + name:
			_, _ = w.Write(binary)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	return server
}

func TestUpdateCLI(t *testing.T) {
	binaries := updateBinaries(t)
	binaries["broken"] = []byte("not an executable")
	for _, tc := range []struct {
		name, current, latest, candidate, checksum, mode, want, output, event string
		fail                                                                  bool
	}{
		{name: "manual installs newer", current: "v0.1.0", latest: "v0.2.0", candidate: "v0.2.0", mode: "update", want: "v0.2.0", output: "updated v0.1.0 -> v0.2.0", event: "updated"},
		{name: "check only reports", current: "v0.1.0", latest: "v0.2.0", candidate: "v0.2.0", mode: "update --check", want: "v0.1.0", output: "v0.2.0 available"},
		{name: "same release stays", current: "v0.2.0", latest: "v0.2.0", candidate: "v0.2.0", mode: "update", want: "v0.2.0", output: "up to date"},
		{name: "never downgrade", current: "v0.3.0", latest: "v0.2.0", candidate: "v0.2.0", mode: "update", want: "v0.3.0", output: "up to date"},
		{name: "manual dev installs", current: "dev", latest: "v0.2.0", candidate: "v0.2.0", mode: "update", want: "v0.2.0", output: "updated dev -> v0.2.0", event: "updated"},
		{name: "auto dev stays", current: "dev", latest: "v0.2.0", candidate: "v0.2.0", mode: "auto-update", want: "dev"},
		{name: "auto installs newer", current: "v0.1.0", latest: "v0.2.0", candidate: "v0.2.0", mode: "auto-update", want: "v0.2.0", event: "updated"},
		{name: "bad checksum rejected", current: "v0.1.0", latest: "v0.2.0", candidate: "v0.2.0", checksum: strings.Repeat("ab", 32), mode: "update", want: "v0.1.0", event: "update-failed", fail: true},
		{name: "matching checksum older candidate rejected", current: "v0.1.0", latest: "v0.3.0", candidate: "v0.2.0", mode: "update", want: "v0.1.0", event: "update-failed", fail: true},
		{name: "matching checksum newer candidate rejected", current: "v0.1.0", latest: "v0.2.0", candidate: "v0.3.0", mode: "update", want: "v0.1.0", event: "update-failed", fail: true},
		{name: "matching checksum invalid executable rejected", current: "v0.1.0", latest: "v0.2.0", candidate: "broken", mode: "update", want: "v0.1.0", event: "update-failed", fail: true},
		{name: "matching checksum dev candidate rejected silently", current: "v0.1.0", latest: "v0.2.0", candidate: "dev", mode: "auto-update", want: "v0.1.0", event: "update-failed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			exe := installUpdateBinary(t, binaries[tc.current])
			state := t.TempDir()
			server := serveUpdateRelease(t, tc.latest, binaries[tc.candidate], tc.checksum)
			out, err := updateCommand(t, exe, state, server.URL, strings.Fields(tc.mode)...).CombinedOutput()
			if (err != nil) != tc.fail {
				t.Fatalf("%s: %v: %s", tc.mode, err, out)
			}
			if !strings.Contains(string(out), tc.output) || (tc.mode == "auto-update" && len(out) != 0) {
				t.Fatalf("output = %q, want %q", out, tc.output)
			}
			assertUpdateVersion(t, exe, tc.want)
			events := updateLedgerEvents(t, state)
			if (tc.event == "" && len(events) != 0) || (tc.event != "" && (len(events) != 1 || events[0] != tc.event)) {
				t.Fatalf("ledger events = %v, want %q", events, tc.event)
			}
			leftovers, _ := filepath.Glob(filepath.Join(filepath.Dir(exe), ".subconscious-update-*"))
			if len(leftovers) != 0 {
				t.Fatalf("temporary executables left behind: %v", leftovers)
			}
			if tc.mode == "update --check" {
				if _, err := os.Stat(exe + ".update.lock"); !os.IsNotExist(err) {
					t.Fatalf("--check created an installation lock: %v", err)
				}
			}
		})
	}

	t.Run("GitHub latest pins selected release", func(t *testing.T) {
		exe := installUpdateBinary(t, binaries["v0.1.0"])
		name := "subconscious-" + runtime.GOOS + "-" + runtime.GOARCH
		if runtime.GOOS == "windows" {
			name += ".exe"
		}
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			prefix := "/owner/repo/releases/"
			switch r.URL.Path {
			case prefix + "latest/download/VERSION":
				fmt.Fprintln(w, "v0.2.0")
			case prefix + "download/v0.2.0/checksums.txt":
				sum := sha256.Sum256(binaries["v0.2.0"])
				fmt.Fprintf(w, "%x  %s\n", sum, name)
			case prefix + "download/v0.2.0/" + name:
				_, _ = w.Write(binaries["v0.2.0"])
			case prefix + "latest/download/checksums.txt":
				sum := sha256.Sum256(binaries["v0.1.0"])
				fmt.Fprintf(w, "%x  %s\n", sum, name)
			case prefix + "latest/download/" + name:
				_, _ = w.Write(binaries["v0.1.0"])
			default:
				http.NotFound(w, r)
			}
		}))
		defer server.Close()
		cmd := updateCommand(t, exe, t.TempDir(), "http://github.com/owner/repo/releases/latest/download", "update")
		cmd.Env = append(cmd.Env, "HTTP_PROXY="+server.URL, "NO_PROXY=")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("pinned update: %v: %s", err, out)
		}
		assertUpdateVersion(t, exe, "v0.2.0")
	})

	for _, current := range []string{"dev", "v0.1.0"} {
		t.Run("disabled automatic updates "+current, func(t *testing.T) {
			exe := installUpdateBinary(t, binaries[current])
			state := t.TempDir()
			for _, args := range [][]string{{"auto-update"}, {"hook", "prompt"}, {"hook", "tool"}} {
				cmd := updateCommand(t, exe, state, "http://127.0.0.1:1", args...)
				if current != "dev" {
					cmd.Env = append(cmd.Env, "SUBCONSCIOUS_AUTO_UPDATE=off")
				}
				cmd.Stdin = strings.NewReader("{}")
				if out, err := cmd.CombinedOutput(); err != nil || len(out) != 0 {
					t.Fatalf("%v: %v: %s", args, err, out)
				}
			}
			assertUpdateVersion(t, exe, current)
			if events := updateLedgerEvents(t, state); len(events) != 0 {
				t.Fatalf("disabled updater wrote events: %v", events)
			}
			if _, err := os.Stat(filepath.Join(state, "update-check")); !os.IsNotExist(err) {
				t.Fatalf("disabled updater scheduling stamp: %v", err)
			}
		})
	}

	for _, first := range []string{"update", "auto-update"} {
		for _, second := range []string{"update", "auto-update"} {
			t.Run("stale "+first+" then "+second, func(t *testing.T) {
				exe := installUpdateBinary(t, binaries["v0.1.0"])
				assetStarted, finishAsset := make(chan struct{}), make(chan struct{})
				firstInstalled := make(chan struct{})
				var finish, installed sync.Once
				var versions, assets atomic.Int32
				name := "subconscious-" + runtime.GOOS + "-" + runtime.GOARCH
				if runtime.GOOS == "windows" {
					name += ".exe"
				}
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					switch r.URL.Path {
					case "/VERSION":
						if versions.Add(1) == 1 {
							fmt.Fprintln(w, "v0.3.0")
						} else {
							<-firstInstalled
							fmt.Fprintln(w, "v0.2.0")
						}
					case "/checksums.txt":
						candidate := "v0.3.0"
						if versions.Load() > 1 {
							candidate = "v0.2.0"
						}
						sum := sha256.Sum256(binaries[candidate])
						fmt.Fprintf(w, "%x  %s\n", sum, name)
					case "/" + name:
						candidate := "v0.2.0"
						if assets.Add(1) == 1 {
							candidate = "v0.3.0"
							close(assetStarted)
							<-finishAsset
						}
						_, _ = w.Write(binaries[candidate])
					default:
						http.NotFound(w, r)
					}
				}))
				t.Cleanup(func() {
					finish.Do(func() { close(finishAsset) })
					installed.Do(func() { close(firstInstalled) })
					server.Close()
				})
				var out1, out2 bytes.Buffer
				cmd1 := updateCommand(t, exe, t.TempDir(), server.URL, first)
				cmd1.Stdout, cmd1.Stderr = &out1, &out1
				if err := cmd1.Start(); err != nil {
					t.Fatal(err)
				}
				select {
				case <-assetStarted:
				case <-time.After(10 * time.Second):
					t.Fatal("first updater did not download its candidate")
				}
				cmd2 := updateCommand(t, exe, t.TempDir(), server.URL, second)
				cmd2.Stdout, cmd2.Stderr = &out2, &out2
				if err := cmd2.Start(); err != nil {
					t.Fatal(err)
				}
				finish.Do(func() { close(finishAsset) })
				if err := cmd1.Wait(); err != nil {
					t.Fatalf("first updater: %v: %s", err, out1.String())
				}
				installed.Do(func() { close(firstInstalled) })
				if err := cmd2.Wait(); err != nil {
					t.Fatalf("second updater: %v: %s", err, out2.String())
				}
				assertUpdateVersion(t, exe, "v0.3.0")
				if strings.Contains(out2.String(), "updated") {
					t.Fatalf("stale updater replaced newer binary: %s", out2.String())
				}
				if second == "update" && !strings.Contains(out2.String(), "up to date (v0.3.0)") {
					t.Fatalf("stale updater reported the wrong installed version: %s", out2.String())
				}
			})
		}
	}

	t.Run("concurrent hooks claim first and expired day", func(t *testing.T) {
		exe := installUpdateBinary(t, binaries["v0.1.0"])
		state := t.TempDir()
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Error(w, "unavailable", http.StatusServiceUnavailable)
		}))
		defer server.Close()
		for day := 1; day <= 2; day++ {
			if day == 2 {
				old := time.Now().Add(-25 * time.Hour)
				if err := os.Chtimes(filepath.Join(state, "update-check"), old, old); err != nil {
					t.Fatal(err)
				}
			}
			var group sync.WaitGroup
			for i := 0; i < 24; i++ {
				group.Add(1)
				go func(i int) {
					defer group.Done()
					kind := "tool"
					if i%2 == 0 {
						kind = "prompt"
					}
					cmd := updateCommand(t, exe, state, server.URL, "hook", kind)
					cmd.Stdin = strings.NewReader("{}")
					if out, err := cmd.CombinedOutput(); err != nil || len(out) != 0 {
						t.Errorf("hook: %v: %s", err, out)
					}
				}(i)
			}
			group.Wait()
			deadline := time.Now().Add(5 * time.Second)
			for len(updateLedgerEvents(t, state)) < day && time.Now().Before(deadline) {
				time.Sleep(10 * time.Millisecond)
			}
			time.Sleep(200 * time.Millisecond)
			if events := updateLedgerEvents(t, state); len(events) != day {
				t.Fatalf("day %d: events = %v, want one failed update per day", day, events)
			}
		}
		assertUpdateVersion(t, exe, "v0.1.0")
	})
}
