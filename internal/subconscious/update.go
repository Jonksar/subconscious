package subconscious

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"
)

// version is set at release build time with
// -ldflags "-X github.com/Jonksar/subconscious/internal/subconscious.version=vX.Y.Z".
// Builds from source keep "dev" and never update themselves.
var version = "dev"

const (
	defaultReleaseURL = "https://github.com/Jonksar/subconscious/releases/latest/download"
	updateCheckFile   = "update-check"
	updateInterval    = 24 * time.Hour
	maxAssetBytes     = 200 << 20
)

// executablePath is replaced in tests.
var executablePath = func() (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", err
	}
	return filepath.EvalSymlinks(exe)
}

func releaseURL() string {
	return strings.TrimRight(envOr("SUBCONSCIOUS_UPDATE_URL", defaultReleaseURL), "/")
}

func assetName(goos, goarch string) string {
	name := "subconscious-" + goos + "-" + goarch
	if goos == "windows" {
		name += ".exe"
	}
	return name
}

// parseVersion reads vMAJOR.MINOR.PATCH. Anything else, "dev" included, is not a release.
func parseVersion(v string) ([3]int, bool) {
	var parts [3]int
	fields := strings.Split(strings.TrimPrefix(strings.TrimSpace(v), "v"), ".")
	if !strings.HasPrefix(strings.TrimSpace(v), "v") || len(fields) != 3 {
		return parts, false
	}
	for i, field := range fields {
		n, err := strconv.Atoi(field)
		if err != nil || n < 0 {
			return parts, false
		}
		parts[i] = n
	}
	return parts, true
}

func newerVersion(latest, current string) bool {
	l, lok := parseVersion(latest)
	c, cok := parseVersion(current)
	if !lok {
		return false
	}
	if !cok {
		return true
	}
	for i := range l {
		if l[i] != c[i] {
			return l[i] > c[i]
		}
	}
	return false
}

func fetch(url string, limit int64) ([]byte, error) {
	client := http.Client{Timeout: 2 * time.Minute}
	resp, err := client.Get(url)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("GET %s: %s", url, resp.Status)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("GET %s: larger than %d bytes", url, limit)
	}
	return data, nil
}

func latestVersion() (string, error) {
	data, err := fetch(releaseURL()+"/VERSION", 64)
	if err != nil {
		return "", err
	}
	latest := strings.TrimSpace(string(data))
	if _, ok := parseVersion(latest); !ok {
		return "", fmt.Errorf("release VERSION %q is not vMAJOR.MINOR.PATCH", latest)
	}
	return latest, nil
}

// checksumFor finds the SHA-256 of name in a sha256sum-style checksums.txt.
func checksumFor(sums []byte, name string) (string, error) {
	scanner := bufio.NewScanner(bytes.NewReader(sums))
	for scanner.Scan() {
		fields := strings.Fields(scanner.Text())
		if len(fields) == 2 && strings.TrimPrefix(fields[1], "*") == name {
			return strings.ToLower(fields[0]), nil
		}
	}
	return "", fmt.Errorf("checksums.txt has no entry for %s", name)
}

type updateResult struct {
	From, To string
	Updated  bool
}

// selfUpdate installs the latest release over the running binary when it is
// newer (or when this is a dev build). With check set it only reports.
func selfUpdate(check bool) (updateResult, error) {
	result := updateResult{From: version}
	latest, err := latestVersion()
	if err != nil {
		return result, err
	}
	result.To = latest
	if !newerVersion(latest, version) || check {
		return result, nil
	}
	name := assetName(runtime.GOOS, runtime.GOARCH)
	sums, err := fetch(releaseURL()+"/checksums.txt", 1<<20)
	if err != nil {
		return result, err
	}
	want, err := checksumFor(sums, name)
	if err != nil {
		return result, err
	}
	binary, err := fetch(releaseURL()+"/"+name, maxAssetBytes)
	if err != nil {
		return result, err
	}
	sum := sha256.Sum256(binary)
	if got := hex.EncodeToString(sum[:]); got != want {
		return result, fmt.Errorf("%s checksum %s, want %s", name, got, want)
	}
	exe, err := executablePath()
	if err != nil {
		return result, err
	}
	tmp, err := os.CreateTemp(filepath.Dir(exe), ".subconscious-update-*")
	if err != nil {
		return result, err
	}
	defer os.Remove(tmp.Name())
	_, err = tmp.Write(binary)
	if err = errors.Join(err, tmp.Close(), os.Chmod(tmp.Name(), 0o755)); err != nil {
		return result, err
	}
	if err := replaceExecutable(tmp.Name(), exe); err != nil {
		return result, err
	}
	result.Updated = true
	return result, nil
}

func (a app) runUpdate(args []string, out io.Writer) error {
	check := len(args) == 1 && args[0] == "--check"
	if len(args) > 1 || (len(args) == 1 && !check) {
		return errors.New("usage: subconscious update [--check]")
	}
	result, err := selfUpdate(check)
	if err != nil {
		if a.state != "" {
			_ = a.ledger(map[string]any{"event": "update-failed", "from": version, "via": "manual", "error": cut(err.Error(), 300)})
		}
		return err
	}
	switch {
	case result.Updated:
		if a.state != "" {
			_ = a.ledger(map[string]any{"event": "updated", "from": result.From, "to": result.To, "via": "manual"})
		}
		fmt.Fprintf(out, "updated %s -> %s\n", result.From, result.To)
	case newerVersion(result.To, version):
		fmt.Fprintf(out, "%s available (running %s); run: subconscious update\n", result.To, version)
	default:
		fmt.Fprintf(out, "up to date (%s)\n", version)
	}
	return nil
}

func autoUpdateEnabled() bool {
	_, release := parseVersion(version)
	return release && !strings.EqualFold(os.Getenv("SUBCONSCIOUS_AUTO_UPDATE"), "off")
}

// scheduleUpdateCheck runs inside a hook: no network, no output. At most once
// a day it starts a detached auto-update worker.
func (a app) scheduleUpdateCheck() {
	if !autoUpdateEnabled() {
		return
	}
	stamp := filepath.Join(a.state, updateCheckFile)
	if info, err := os.Stat(stamp); err == nil && time.Since(info.ModTime()) < updateInterval {
		return
	}
	if os.MkdirAll(a.state, 0o777) != nil || os.WriteFile(stamp, nil, 0o666) != nil {
		return
	}
	now := time.Now()
	_ = os.Chtimes(stamp, now, now)
	if a.spawnUpdate != nil {
		_ = a.spawnUpdate()
		return
	}
	_, _ = a.spawnDetached("auto-update", a.state)
}

// autoUpdate is the detached worker. Every failure is silent apart from the
// ledger row, and leaves the current binary in place.
func (a app) autoUpdate() {
	if !autoUpdateEnabled() {
		return
	}
	if os.MkdirAll(a.state, 0o777) != nil {
		return
	}
	lock, err := os.OpenFile(filepath.Join(a.state, ".update.lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return
	}
	defer lock.Close()
	if lockExclusive(lock) != nil {
		return
	}
	result, err := selfUpdate(false)
	switch {
	case err != nil:
		_ = a.ledger(map[string]any{"event": "update-failed", "from": version, "via": "auto", "error": cut(err.Error(), 300)})
	case result.Updated:
		_ = a.ledger(map[string]any{"event": "updated", "from": result.From, "to": result.To, "via": "auto"})
	}
}
