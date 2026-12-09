//go:build darwin || linux

package subconscious

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

func TestEstimateReportsNonregularTranscriptsAsUnreadable(t *testing.T) {
	exe := filepath.Join(t.TempDir(), "subconscious")
	build := exec.Command("go", "build", "-o", exe, "./cmd/subconscious")
	build.Dir = "../.."
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build: %v: %s", err, out)
	}
	for _, kind := range []string{"FIFO", "symlink to FIFO", "symlink to regular file"} {
		t.Run(kind, func(t *testing.T) {
			root := t.TempDir()
			projects := filepath.Join(root, "transcripts")
			path := filepath.Join(projects, "p", "session.jsonl")
			if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
				t.Fatal(err)
			}
			target := path
			if kind != "FIFO" {
				target = filepath.Join(root, "target")
			}
			if kind == "symlink to regular file" {
				if err := os.WriteFile(target, []byte(stepLine("main", "m", time.Now().Add(-time.Minute), nil)+"\n"), 0600); err != nil {
					t.Fatal(err)
				}
			} else if out, err := exec.Command("mkfifo", target).CombinedOutput(); err != nil {
				t.Fatalf("mkfifo: %v: %s", err, out)
			}
			if target != path {
				if err := os.Symlink(target, path); err != nil {
					t.Fatal(err)
				}
			}
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, exe, "estimate", "--json")
			cmd.Env = append(os.Environ(), "HOME="+root, "SUBCONSCIOUS_STATE="+filepath.Join(root, "state"),
				"SUBCONSCIOUS_TRANSCRIPTS="+projects, "SUBCONSCIOUS_AGENTS="+filepath.Join(root, "agents"), "SUBCONSCIOUS_PRICE_CARD=")
			out, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("estimate must finish without waiting for a pipe writer: %v: %s", err, out)
			}
			var report struct {
				Acceptance struct {
					Coverage struct {
						Unreadable []string `json:"unreadable_files"`
						Steps      int      `json:"steps"`
					} `json:"coverage"`
				} `json:"acceptance"`
			}
			if err := json.Unmarshal(out, &report); err != nil {
				t.Fatalf("invalid estimate: %v: %s", err, out)
			}
			coverage := report.Acceptance.Coverage
			if kind == "symlink to regular file" {
				if len(coverage.Unreadable) != 0 || coverage.Steps != 1 {
					t.Fatalf("regular symlink must retain its step: %+v", coverage)
				}
			} else if !slices.Equal(coverage.Unreadable, []string{path}) || coverage.Steps != 0 {
				t.Fatalf("nonregular input must remain an explicit coverage gap: %+v", coverage)
			}
		})
	}
}
