package subconscious

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestUnixInstallerHooksRunFromAnotherDirectory(t *testing.T) {
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		t.Skip("Unix installer supports macOS and Linux")
	}
	installer, err := filepath.Abs("../../install.sh")
	if err != nil {
		t.Fatal(err)
	}
	asset := "subconscious-" + runtime.GOOS + "-" + runtime.GOARCH
	binary := []byte("#!/bin/sh\nprintf '%s\\n' \"$*\"\n")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/" + asset:
			_, _ = w.Write(binary)
		case "/checksums.txt":
			fmt.Fprintf(w, "%x  %s\n", sha256.Sum256(binary), asset)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	for _, kind := range []string{"default", "relative", "absolute"} {
		t.Run(kind, func(t *testing.T) {
			root := t.TempDir()
			if kind == "relative" {
				root = filepath.Join(root, "working directory\n")
				if err := os.Mkdir(root, 0o755); err != nil {
					t.Fatal(err)
				}
			}
			dir := "bin space's \"quotes\" \\$(exit 19)\n\t"
			switch kind {
			case "default":
				dir = ""
			case "absolute":
				dir = filepath.Join(root, dir)
			}
			// The second run is an upgrade over the first install.
			for run := 0; run < 2; run++ {
				installerHooks(t, installer, root, dir, server.URL)
			}
		})
	}
}

func installerHooks(t *testing.T, installer, root, dir, url string) {
	t.Helper()
	cmd := exec.Command("sh", installer)
	cmd.Dir = root
	cmd.Env = append(os.Environ(), "HOME="+root, "SUBCONSCIOUS_INSTALL_DIR="+dir, "SUBCONSCIOUS_UPDATE_URL="+url)
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("install: %v\n%s", err, output)
	}
	start := strings.Index(string(output), "{\n")
	if start < 0 {
		t.Fatalf("installer did not print hook settings: %s", output)
	}
	var settings struct {
		Hooks map[string][]struct {
			Hooks []struct {
				Command string `json:"command"`
			} `json:"hooks"`
		} `json:"hooks"`
	}
	if err := json.NewDecoder(strings.NewReader(string(output[start:]))).Decode(&settings); err != nil {
		t.Fatalf("invalid hook settings: %v\n%s", err, output)
	}
	if len(settings.Hooks) != 3 {
		t.Fatalf("hook events = %v", settings.Hooks)
	}
	for event, want := range map[string]string{"UserPromptSubmit": "hook prompt\n", "PostToolUse": "hook tool\n", "SessionStart": "hook session\n"} {
		groups := settings.Hooks[event]
		if len(groups) != 1 || len(groups[0].Hooks) != 1 {
			t.Fatalf("%s hooks = %#v", event, groups)
		}
		hook := exec.Command("sh", "-c", groups[0].Hooks[0].Command)
		hook.Dir = t.TempDir()
		if got, err := hook.CombinedOutput(); err != nil || string(got) != want {
			t.Fatalf("%s hook = %q, %v; want %q", event, got, err, want)
		}
	}
}
