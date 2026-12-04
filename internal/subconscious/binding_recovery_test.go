package subconscious

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestBindingRecoveryAndMeteringCLI(t *testing.T) {
	exe := filepath.Join(t.TempDir(), "subconscious")
	build := exec.Command("go", "build", "-o", exe, "./cmd/subconscious")
	build.Dir = "../.."
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build: %v: %s", err, out)
	}
	run := func(t *testing.T, state string, args ...string) {
		t.Helper()
		cmd := exec.Command(exe, args...)
		cmd.Env = append(os.Environ(), "SUBCONSCIOUS_STATE="+state)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%v: %v: %s", args, err, out)
		}
	}
	for _, tc := range []struct {
		name              string
		failed, published bool
		missingNotes      bool
	}{
		{name: "saved result before expiry"},
		{name: "ledger published without receipts", published: true},
		{name: "saved result without note files", missingNotes: true},
		{name: "saved failure before expiry", failed: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			state := t.TempDir()
			t.Setenv(childEnv, "")
			t.Setenv("SUBCONSCIOUS", "off")
			t.Setenv("SUBCONSCIOUS_AUTO_UPDATE", "off")
			t.Setenv("SUBCONSCIOUS_EVERY", "50")
			old := time.Now().Add(-4 * 24 * time.Hour).Truncate(time.Second)
			notes := []noteRecord{
				{Job: "a", Agent: "kept", Group: "group", Stimulus: "turns", Created: float64(old.Unix())},
				{Job: "b", Agent: "folded", Group: "group", Stimulus: "turns", Created: float64(old.Unix())},
			}
			for _, note := range notes {
				path := filepath.Join(state, "notes", "old-session", note.Job+".json")
				if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
					t.Fatal(err)
				}
				if err := writeJSON(path, note); err != nil {
					t.Fatal(err)
				}
				if err := os.Chtimes(path, old, old); err != nil {
					t.Fatal(err)
				}
			}
			var result bindingResult
			if err := json.Unmarshal([]byte(`{"keep":[{"id":"a","conflict":""}],"merged":[{"id":"b","into":"a"}]}`), &result); err != nil {
				t.Fatal(err)
			}
			binding := bindingState{Done: true, Notes: notes, Result: &result}
			if tc.failed {
				binding.Result = nil
			}
			path := filepath.Join(state, "groups", "old-session", "group.json")
			if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
				t.Fatal(err)
			}
			if err := writeJSON(path, binding); err != nil {
				t.Fatal(err)
			}
			if err := os.Chtimes(path, old, old); err != nil {
				t.Fatal(err)
			}
			recorded := filepath.Join(filepath.Dir(path), "recorded.json")
			if err := writeJSON(recorded, bindingState{Done: true, Recorded: true}); err != nil {
				t.Fatal(err)
			}
			if err := os.Chtimes(recorded, old, old); err != nil {
				t.Fatal(err)
			}
			if tc.published {
				checkinRows(t, filepath.Join(state, "ledger.jsonl"),
					map[string]any{"event": "merged", "job": "b", "into": "a", "agent": "folded"},
					map[string]any{"event": "bound", "group": "group", "kept": 1, "merged": 1},
				)
			}
			if tc.missingNotes {
				if err := os.RemoveAll(filepath.Join(state, "notes")); err != nil {
					t.Fatal(err)
				}
			}
			lock := filepath.Join(state, "running", ".note-recovery")
			if err := os.MkdirAll(filepath.Dir(lock), 0700); err != nil {
				t.Fatal(err)
			}
			if err := writeJSON(lock, runningLock{PID: os.Getpid()}); err != nil {
				t.Fatal(err)
			}
			hook := exec.Command(exe, "hook", "prompt")
			hook.Env = append(os.Environ(), "SUBCONSCIOUS_STATE="+state)
			hook.Stdin = strings.NewReader(`{"session_id":"current"}`)
			if out, err := hook.CombinedOutput(); err != nil || len(out) != 0 {
				t.Fatalf("hook: %v: %s", err, out)
			}
			if _, err := os.Stat(path); err != nil {
				t.Fatalf("hook removed unpublished binding: %v", err)
			}
			run(t, state, "recover-notes", state)
			run(t, state, "recover-notes", state)
			if _, err := os.Stat(recorded); !os.IsNotExist(err) {
				t.Fatalf("recorded stale binding survived recovery cleanup: %v", err)
			}
			event := "bound"
			if tc.failed {
				event = "bind-failed"
			}
			if rows := hookEvents(t, state, event); len(rows) != 1 {
				t.Fatalf("%s = %v", event, rows)
			}
			wantMerged, wantExpired := 1, 1
			if tc.failed {
				wantMerged, wantExpired = 0, 2
			} else if tc.missingNotes {
				wantExpired = 0
			}
			if rows := hookEvents(t, state, "merged"); len(rows) != wantMerged {
				t.Fatalf("merged = %v", rows)
			}
			if rows := hookEvents(t, state, "expired"); len(rows) != wantExpired {
				t.Fatalf("expired = %v", rows)
			}
			if !tc.missingNotes {
				var values map[string]int
				if err := readJSON(filepath.Join(state, "intervals.json"), &values); err != nil {
					t.Fatal(err)
				}
				wantFolded := 0
				if tc.failed {
					wantFolded = 75
				}
				if values["kept"] != 75 || values["folded"] != wantFolded {
					t.Fatalf("intervals = %v", values)
				}
			}
		})
	}
	for _, via := range []string{"tool", "prompt"} {
		t.Run("routine cleanup without notes/"+via, func(t *testing.T) {
			t.Setenv(childEnv, "")
			t.Setenv("SUBCONSCIOUS", "off")
			t.Setenv("SUBCONSCIOUS_AUTO_UPDATE", "off")
			state := t.TempDir()
			root := filepath.Join(state, "groups", "old-session")
			if err := os.MkdirAll(root, 0700); err != nil {
				t.Fatal(err)
			}
			states := map[string]string{
				"recorded": `{"done":true,"recorded":true}`,
				"waiting":  `{}`,
				"released": `{"released":true}`,
				"success":  `{"done":true,"notes":[{"job":"kept"},{"job":"folded"}],"result":{"keep":[{"id":"kept","conflict":""}],"merged":[{"id":"folded","into":"kept"}]}}`,
				"failed":   `{"done":true}`,
				"late":     `{"done":true,"released":true}`,
				"fresh":    `{"done":true,"recorded":true}`,
				"invalid":  `{`,
			}
			old := time.Now().Add(-4 * 24 * time.Hour)
			for id, data := range states {
				path := filepath.Join(root, id+".json")
				if err := os.WriteFile(path, []byte(data), 0600); err != nil {
					t.Fatal(err)
				}
				if id != "fresh" {
					if err := os.Chtimes(path, old, old); err != nil {
						t.Fatal(err)
					}
				}
			}
			hook := exec.Command(exe, "hook", via)
			hook.Env = append(os.Environ(), "SUBCONSCIOUS_STATE="+state)
			hook.Stdin = strings.NewReader(`{"session_id":"current"}`)
			if out, err := hook.CombinedOutput(); err != nil || len(out) != 0 {
				t.Fatalf("hook: %v: %s", err, out)
			}
			for id := range states {
				_, err := os.Stat(filepath.Join(root, id+".json"))
				removed := id == "recorded" || id == "waiting" || id == "released"
				if removed && !os.IsNotExist(err) || !removed && err != nil {
					t.Fatalf("binding %s removed=%v: %v", id, removed, err)
				}
			}
			for _, path := range []string{filepath.Join(state, "running", ".note-recovery"), filepath.Join(state, "ledger.jsonl")} {
				if _, err := os.Stat(path); !os.IsNotExist(err) {
					t.Fatalf("routine hook triggered recovery or ledger publication: %s: %v", path, err)
				}
			}
		})
	}
	t.Run("recovery preserves run retention", func(t *testing.T) {
		workerEnv(t)
		t.Setenv("SUBCONSCIOUS_CODEX_BIN", workerScript(t, "cat >/dev/null\nexit 7"))
		state := t.TempDir()
		checkinRows(t, filepath.Join(state, "ledger.jsonl"),
			map[string]any{"event": "merged", "job": "folded", "into": "kept"},
			map[string]any{"event": "bound", "group": "pending"},
			map[string]any{"event": "delivered", "job": "old-note"},
			map[string]any{"event": "bound", "group": "old-group"},
			map[string]any{"event": "expired", "job": "pruned-note"},
			map[string]any{"event": "bind-failed", "group": "pruned-group"},
		)
		path := filepath.Join(state, "groups", "old-session", "pending.json")
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(`{"done":true,"notes":[{"job":"kept"},{"job":"folded"}],"result":{"keep":[{"id":"kept","conflict":""}],"merged":[{"id":"folded","into":"kept"}]}}`), 0600); err != nil {
			t.Fatal(err)
		}
		old := time.Now().Add(-4 * 24 * time.Hour).Truncate(time.Second)
		for _, id := range []string{"folded", "pending", "old-note", "old-group"} {
			dir := filepath.Join(state, "runs", id)
			if err := os.MkdirAll(dir, 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, "codex.log"), []byte("old research payload"), 0600); err != nil {
				t.Fatal(err)
			}
			marker := ""
			if id == "folded" {
				marker = ".note-terminal"
			} else if id == "pending" {
				marker = ".bound-terminal"
			}
			if marker != "" {
				if err := os.WriteFile(filepath.Join(dir, marker), nil, 0600); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.Chtimes(dir, old, old); err != nil {
				t.Fatal(err)
			}
		}
		run(t, state, "recover-notes", state)
		run(t, state, "recover-notes", state)
		for _, id := range []string{"pruned-note", "pruned-group"} {
			if _, err := os.Stat(filepath.Join(state, "runs", id)); !os.IsNotExist(err) {
				t.Fatalf("recreated pruned run %s: %v", id, err)
			}
		}
		for _, id := range []string{"folded", "pending", "old-note", "old-group"} {
			info, err := os.Stat(filepath.Join(state, "runs", id))
			if err != nil || !info.ModTime().Equal(old) {
				t.Fatalf("recovery refreshed old run %s: %v, %v", id, info, err)
			}
		}
		runDir := filepath.Join(state, "runs", "cleanup")
		if err := os.MkdirAll(runDir, 0700); err != nil {
			t.Fatal(err)
		}
		if err := writeJSON(filepath.Join(runDir, "job.json"), job{ID: "cleanup", Agent: "research", Session: "current"}); err != nil {
			t.Fatal(err)
		}
		run(t, state, "worker", runDir)
		run(t, state, "recover-notes", state)
		for _, id := range []string{"folded", "pending", "old-note", "old-group"} {
			if _, err := os.Stat(filepath.Join(state, "runs", id)); !os.IsNotExist(err) {
				t.Fatalf("old run %s survived pruning: %v", id, err)
			}
		}
	})
	for _, mode := range []string{"success", "invalid", "failure", "released", "replaced"} {
		t.Run("metering/"+mode, func(t *testing.T) {
			workerEnv(t)
			state := t.TempDir()
			t.Setenv("BINDING_MODE", mode)
			t.Setenv("BINDING_STATE", filepath.Join(state, "groups", "session", "group.json"))
			t.Setenv("SUBCONSCIOUS_BIND_WAIT", "45")
			t.Setenv("SUBCONSCIOUS_CODEX_BIN", workerScript(t, `set -eu
if [ "$1" = mcp ]; then printf '%s' '[]'; exit; fi
while [ "$1" != -o ]; do shift; done
output=$2
cat >/dev/null
printf '%s\n' '{"type":"turn.completed","model":"gpt-6-luna","usage":{"input_tokens":100,"cached_input_tokens":20,"output_tokens":10}}'
case "$output" in
  */binding/answer.json)
    case "$BINDING_MODE" in
      failure) exit 7;;
      invalid) printf '%s' '{}' > "$output"; exit;;
      released) printf '%s' '{"released":true,"done":true}' > "$BINDING_STATE";;
      replaced) printf '%s' '{"pid":999999}' > "$BINDING_STATE";;
    esac
    printf '%s' '{"keep":[{"id":"a","conflict":""}],"merged":[{"id":"b","into":"a"}]}' > "$output";;
  *) printf '%s' '{"repeats":false,"useful":true,"kind":"premise","claim":"A sourced fact.","action":"check it","sources":[]}' > "$output";;
esac`))
			pricePath := filepath.Join(state, "prices.json")
			if err := writeJSON(pricePath, priceBook{Schema: 1, Rates: []priceRate{{Model: defaultModel, Version: "rate", Effective: "2000-01-01", Basis: "api", Input: 2, CacheRead: 1, Output: 4}}}); err != nil {
				t.Fatal(err)
			}
			t.Setenv("SUBCONSCIOUS_PRICE_CARD", pricePath)
			runDir := filepath.Join(state, "runs", "b")
			if err := os.MkdirAll(runDir, 0700); err != nil {
				t.Fatal(err)
			}
			version := &agentVersion{Agent: "second", ID: "started-version"}
			if err := writeJSON(filepath.Join(runDir, "job.json"), job{ID: "b", Agent: "second", Version: version, Group: "group", Session: "session"}); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(state, "notes", "session", "a.json")
			if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
				t.Fatal(err)
			}
			if err := writeJSON(path, noteRecord{Job: "a", Agent: "first", Group: "group", Created: float64(time.Now().Unix())}); err != nil {
				t.Fatal(err)
			}
			run(t, state, "worker", runDir)
			for _, event := range []string{"utility_attempt_started", "utility_attempt_finished"} {
				rows := hookEvents(t, state, event)
				if len(rows) != 1 || rows[0]["phase"] != "binding" || rows[0]["job"] != "b" || rows[0]["agent"] != "second" {
					t.Fatalf("%s = %v", event, rows)
				}
				data, err := json.Marshal(rows[0])
				if err != nil {
					t.Fatal(err)
				}
				var row ledgerRow
				if err := json.Unmarshal(data, &row); err != nil {
					t.Fatal(err)
				}
				if row.Version == nil || row.Version.ID != version.ID {
					t.Fatalf("version = %+v", row.Version)
				}
				if strings.HasSuffix(event, "finished") && (len(row.Calls) != 1 || row.Calls[0].USD == nil || !near(*row.Calls[0].USD, .00022)) {
					t.Fatalf("binding cost = %+v", row.Calls)
				}
			}
		})
	}
}
