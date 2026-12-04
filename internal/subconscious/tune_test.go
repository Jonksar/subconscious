package subconscious

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

const tuneOriginal = "---\nwords: cache, retry\nwhen: A request involves cache behavior.\n---\nLook for cache limits in public docs.\n"
const tuneRevised = "---\nwords: cache\nwhen: A request changes cache behavior.\n---\nLook for cache limits in public docs.\n"

func tuneFixture(t *testing.T, verdicts int) (app, string) {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("SUBCONSCIOUS_AGENTS", dir)
	path := filepath.Join(dir, "cache.md")
	if err := os.WriteFile(path, []byte(tuneOriginal), 0o640); err != nil {
		t.Fatal(err)
	}
	a := app{state: t.TempDir()}
	for i := 0; i < verdicts; i++ {
		checkinRows(t, filepath.Join(a.state, "ledger.jsonl"),
			map[string]any{"at": i + 1, "event": "started", "job": fmt.Sprint(i), "agent": "cache", "prompt": "request about cache", "word": "cache"},
			map[string]any{"at": i + 2, "event": "finished", "job": fmt.Sprint(i), "agent": "cache", "note": "a source finding", "useful": true},
			map[string]any{"at": i + 3, "event": "reviewed", "job": fmt.Sprint(i), "agent": "cache", "verdict": "used", "reason": "the finding was applied"},
		)
	}
	return a, path
}

func TestTuneRequiresEnoughVerdicts(t *testing.T) {
	a, path := tuneFixture(t, 9)
	a.tuneCommand = func(string, string) ([]byte, error) {
		t.Fatal("ran model with insufficient evidence")
		return nil, nil
	}
	if err := a.tune(&bytes.Buffer{}, "cache", true); err == nil || !strings.Contains(err.Error(), "10") {
		t.Fatalf("error = %v", err)
	}
	if got := workerRead(t, path); got != tuneOriginal {
		t.Fatalf("file changed: %q", got)
	}
}

func TestTuneRejectsInvalidAnswers(t *testing.T) {
	for _, answer := range []string{
		tuneRevised,
		"<<<FILE\n" + tuneRevised + "FILE>>>\n",
		"<<<FILE\n---\nwords: cache\nwhen: Worthwhile.\n---\nFILE>>>\nChanges:\n- empty body",
		"<<<FILE\n" + tuneRevised + "FILE>>>\nNo changes section\n",
		"<<<FILE\n" + tuneRevised + "FILE>>> trailing\nChanges:\n- bad marker",
	} {
		t.Run(answer, func(t *testing.T) {
			a, path := tuneFixture(t, 10)
			a.tuneCommand = func(string, string) ([]byte, error) { return []byte(answer), nil }
			if err := a.tune(&bytes.Buffer{}, "cache", true); err == nil {
				t.Fatal("invalid answer accepted")
			}
			if got := workerRead(t, path); got != tuneOriginal {
				t.Fatalf("file changed: %q", got)
			}
		})
	}
}

func TestTuneDryRunAndApply(t *testing.T) {
	for _, apply := range []bool{false, true} {
		t.Run(fmt.Sprint(apply), func(t *testing.T) {
			a, path := tuneFixture(t, 10)
			before := workerRead(t, filepath.Join(a.state, "ledger.jsonl"))
			a.tuneCommand = func(model, prompt string) ([]byte, error) {
				for _, want := range []string{tuneOriginal, "cache", "request about cache", "a source finding", "the finding was applied", "Changes:"} {
					if !strings.Contains(prompt, want) {
						t.Errorf("prompt lacks %q", want)
					}
				}
				return []byte("<<<FILE\n" + tuneRevised + "FILE>>>\nChanges:\n- Narrowed when using rows 0 and 1.\n"), nil
			}
			var out bytes.Buffer
			if err := a.tune(&out, "cache", apply); err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(out.String(), "-words: cache, retry\n") || !strings.Contains(out.String(), "+words: cache\n") || !strings.Contains(out.String(), "Changes:\n") {
				t.Fatalf("output = %q", &out)
			}
			want := tuneOriginal
			if apply {
				want = tuneRevised
			}
			if got := workerRead(t, path); got != want {
				t.Fatalf("file = %q, want %q", got, want)
			}
			files, err := filepath.Glob(filepath.Join(a.state, "tuned", "cache-*.md"))
			if err != nil {
				t.Fatal(err)
			}
			if apply {
				if len(files) != 1 || workerRead(t, files[0]) != tuneOriginal || len(hookEvents(t, a.state, "tuned")) != 1 {
					t.Fatalf("backup files = %v, events = %v", files, hookEvents(t, a.state, "tuned"))
				}
				info, _ := os.Stat(path)
				if info.Mode().Perm() != 0o640 {
					t.Fatalf("permissions = %v", info.Mode())
				}
			} else if len(files) != 0 || !strings.HasPrefix(workerRead(t, filepath.Join(a.state, "ledger.jsonl")), before) ||
				len(hookEvents(t, a.state, "tuned")) != 0 || len(hookEvents(t, a.state, "utility_attempt_finished")) != 1 {
				t.Fatal("dry run should append spend only")
			}
		})
	}
}

func TestTuneIncludesLearnedInterval(t *testing.T) {
	a, path := tuneFixture(t, 10)
	t.Setenv("SUBCONSCIOUS_EVERY", "50")
	if err := writeJSON(filepath.Join(a.state, "intervals.json"), map[string]int{"cache": 98}); err != nil {
		t.Fatal(err)
	}
	a.tuneCommand = func(_, prompt string) ([]byte, error) {
		if !strings.Contains(prompt, "cache, probation 10/20\ninterval 98 steps (starting 50)") {
			t.Errorf("analysis lacks status or intervals")
		}
		return []byte("<<<FILE\n" + tuneRevised + "FILE>>>\nChanges:\n"), nil
	}
	if err := a.tune(&bytes.Buffer{}, "cache", true); err != nil {
		t.Fatal(err)
	}
	if got := workerRead(t, path); got != tuneRevised {
		t.Fatalf("file = %q, want %q", got, tuneRevised)
	}
}

func TestTuneModelFallback(t *testing.T) {
	for _, tc := range []struct {
		name, explicit        string
		commandFails, invalid bool
		want                  []string
		wantErr               bool
	}{
		{"default", "", false, false, []string{"claude-fable-5-2"}, false},
		{"fallback", "", true, false, []string{"claude-fable-5-2", "claude-opus-5-5"}, false},
		{"retired override ignored", "gpt-6-luna", true, false, []string{"claude-fable-5-2", "claude-opus-5-5"}, false},
		{"invalid response", "", false, true, []string{"claude-fable-5-2"}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, _ := tuneFixture(t, 10)
			t.Setenv("SUBCONSCIOUS_TUNE_MODEL", tc.explicit)
			var calls []string
			a.tuneCommand = func(model, prompt string) ([]byte, error) {
				calls = append(calls, model)
				if tc.commandFails && len(calls) == 1 {
					return nil, errors.New("command failed")
				}
				if tc.invalid {
					return []byte("invalid"), nil
				}
				return []byte("<<<FILE\n" + tuneRevised + "FILE>>>\nChanges:\n- Based on rows 0 and 1.\n"), nil
			}
			err := a.tune(&bytes.Buffer{}, "cache", false)
			if (err != nil) != tc.wantErr || !reflect.DeepEqual(calls, tc.want) {
				t.Fatalf("calls %v, err %v", calls, err)
			}
		})
	}
}

func TestTunePreservesConcurrentEditsAndBackupCollisions(t *testing.T) {
	for _, kind := range []string{"concurrent edit", "backup collision"} {
		t.Run(kind, func(t *testing.T) {
			a, path := tuneFixture(t, 10)
			want := tuneOriginal
			a.tuneCommand = func(string, string) ([]byte, error) {
				if kind == "concurrent edit" {
					want = "another editor's revision\n"
					if err := os.WriteFile(path, []byte(want), 0o640); err != nil {
						t.Fatal(err)
					}
				} else {
					dir := filepath.Join(a.state, "tuned")
					if err := os.Mkdir(dir, 0o700); err != nil {
						t.Fatal(err)
					}
					for _, at := range []time.Time{time.Now(), time.Now().Add(time.Second)} {
						backup := filepath.Join(dir, "cache-"+at.Format("20060102-150405")+".md")
						if err := os.WriteFile(backup, []byte("previous backup"), 0o600); err != nil {
							t.Fatal(err)
						}
					}
				}
				return []byte("<<<FILE\n" + tuneRevised + "FILE>>>\nChanges:\n- Based on rows 0 and 1.\n"), nil
			}
			if err := a.tune(&bytes.Buffer{}, "cache", true); err == nil {
				t.Fatal("unsafe apply succeeded")
			}
			if got := workerRead(t, path); got != want {
				t.Fatalf("file = %q, want %q", got, want)
			}
			if events := hookEvents(t, a.state, "tuned"); len(events) != 0 {
				t.Fatalf("tuned events = %v", events)
			}
			if kind == "backup collision" {
				files, _ := filepath.Glob(filepath.Join(a.state, "tuned", "*.md"))
				for _, file := range files {
					if workerRead(t, file) != "previous backup" {
						t.Fatalf("overwrote backup %s", file)
					}
				}
			}
		})
	}
}

func TestTuneApplyFollowsExistingSymlink(t *testing.T) {
	a, path := tuneFixture(t, 10)
	target := filepath.Join(filepath.Dir(path), "source.md")
	linkedDir := filepath.Join(t.TempDir(), "agents")
	if err := os.Symlink(filepath.Dir(path), linkedDir); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SUBCONSCIOUS_AGENTS", linkedDir)
	if err := os.Rename(path, target); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, path); err != nil {
		t.Fatal(err)
	}
	a.tuneCommand = func(string, string) ([]byte, error) {
		return []byte("<<<FILE\n" + tuneRevised + "FILE>>>\nChanges:\n- Based on rows 0 and 1.\n"), nil
	}
	if err := a.tune(&bytes.Buffer{}, "cache", true); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Lstat(path); err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("symlink replaced: %v, %v", info, err)
	}
	if got := workerRead(t, target); got != tuneRevised {
		t.Fatalf("target = %q", got)
	}
}

func TestTuneApplyRefusesSymlinkOutsideAgents(t *testing.T) {
	for _, apply := range []bool{false, true} {
		t.Run(fmt.Sprint(apply), func(t *testing.T) {
			a, path := tuneFixture(t, 10)
			outside := filepath.Dir(path) + "-sibling"
			if err := os.Mkdir(outside, 0o700); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { os.RemoveAll(outside) })
			target := filepath.Join(outside, "cache.md")
			if err := os.Rename(path, target); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(target, path); err != nil {
				t.Fatal(err)
			}
			a.tuneCommand = func(string, string) ([]byte, error) {
				return []byte("<<<FILE\n" + tuneRevised + "FILE>>>\nChanges:\n"), nil
			}
			args := []string{"tune", "cache"}
			if apply {
				args = append(args, "--apply")
			}
			var out, stderr bytes.Buffer
			code := a.run(args, strings.NewReader(""), &out, &stderr)
			if apply {
				if code != 1 || strings.Count(stderr.String(), "\n") != 1 || !strings.Contains(stderr.String(), "outside") {
					t.Fatalf("apply exit %d, stderr %q, want one-line outside-directory refusal", code, &stderr)
				}
			} else if code != 0 {
				t.Fatalf("dry run exit %d, stderr %q", code, &stderr)
			}
			if got := workerRead(t, target); got != tuneOriginal {
				t.Fatalf("outside target changed: %q", got)
			}
			if files, err := os.ReadDir(filepath.Join(a.state, "tuned")); !os.IsNotExist(err) || len(files) != 0 {
				t.Fatalf("unexpected tune backups: %v, %v", files, err)
			}
		})
	}
}

func TestTuneApplyRechecksResolvedAgentsDirectory(t *testing.T) {
	a, path := tuneFixture(t, 10)
	link := filepath.Join(t.TempDir(), "agents")
	if err := os.Symlink(filepath.Dir(path), link); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SUBCONSCIOUS_AGENTS", link)
	a.tuneCommand = func(string, string) ([]byte, error) {
		other := t.TempDir()
		if err := os.Symlink(path, filepath.Join(other, "cache.md")); err != nil {
			t.Fatal(err)
		}
		if err := os.Remove(link); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(other, link); err != nil {
			t.Fatal(err)
		}
		return []byte("<<<FILE\n" + tuneRevised + "FILE>>>\nChanges:\n"), nil
	}
	if err := a.tune(&bytes.Buffer{}, "cache", true); err == nil || !strings.Contains(err.Error(), "outside") {
		t.Fatalf("apply error = %v, want outside-directory refusal after directory changes", err)
	}
	if got := workerRead(t, path); got != tuneOriginal {
		t.Fatalf("original target changed: %q", got)
	}
}

func TestTuneApplyRefusesPendingRetirementDuringGeneration(t *testing.T) {
	a, path := tuneFixture(t, 10)
	a.tuneCommand = func(string, string) ([]byte, error) {
		addVerdicts(t, a, "cache", 0, 29)
		checkinRows(t, filepath.Join(a.state, "ledger.jsonl"), map[string]any{
			"event": "reviewed", "agent": "cache", "verdict": "ignored", "retirement_check": true,
		})
		return []byte("<<<FILE\n" + tuneRevised + "FILE>>>\nChanges:\n"), nil
	}
	var out, stderr bytes.Buffer
	if code := a.run([]string{"tune", "cache", "--apply"}, nil, &out, &stderr); code != 1 || !strings.Contains(stderr.String(), "retired") {
		t.Fatalf("tune apply exited %d, stderr %q", code, &stderr)
	}
	if got := workerRead(t, path); got != tuneOriginal || len(hookEvents(t, a.state, "tuned")) != 0 {
		t.Fatalf("pending retirement changed file: %q", got)
	}
}

func TestTuneCommandIsIsolated(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "claude")
	t.Setenv("PATH", dir)
	t.Setenv("SUBCONSCIOUS", "on")
	t.Setenv(tokenCommandEnv, "invalid-relative-token-command")
	script := `#!/bin/sh
[ "$SUBCONSCIOUS" = off ] && [ "$SUBCONSCIOUS_CHILD" = 1 ] || exit 1
[ "$1" = -p ] && [ "$2" = --model ] && [ "$3" = claude-fable-5-2 ] || exit 2
[ "$4" = --tools ] && [ "$5" = "" ] || exit 3
[ "$6" = --no-session-persistence ] && [ "$7" = --output-format ] && [ "$8" = json ] || exit 4
IFS= read -r prompt
[ "$prompt" = evidence ] || exit 5
printf '%s' '{"type":"result","subtype":"success","result":"evidence","modelUsage":{"claude-fable-5-2":{"inputTokens":1,"cacheReadInputTokens":0,"cacheCreationInputTokens":0,"outputTokens":1}}}'
`
	if err := os.WriteFile(bin, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	got, err := runClosedClaude("claude-fable-5-2", "evidence\n", 0, false, maxInventorAnswer, "")
	if err != nil || got.Text != "evidence" || got.Models[got.Model] == nil {
		t.Fatalf("command result %+v, err %v", got, err)
	}
}

func TestTuneEvidenceIsBoundedAndUsesLedgerFirst(t *testing.T) {
	a, _ := tuneFixture(t, 0)
	ledger := filepath.Join(a.state, "ledger.jsonl")
	for i := 0; i < 45; i++ {
		id := fmt.Sprintf("judged-%02d", i)
		checkinRows(t, ledger,
			map[string]any{"at": i, "event": "started", "job": id, "agent": "cache", "prompt": strings.Repeat("õ", 700), "stimulus": "word", "word": "cache"},
			map[string]any{"at": i + 1, "event": "finished", "job": id, "note": strings.Repeat("ö", 1000)},
			map[string]any{"at": i + 2, "event": "reviewed", "job": id, "verdict": "ignored", "cause": "off-topic", "evidence": "observed behavior", "reason": "kept working"},
		)
	}
	for i := 0; i < 25; i++ {
		for _, woke := range []bool{false, true} {
			id := fmt.Sprintf("silent-%t-%02d", woke, i)
			checkinRows(t, ledger,
				map[string]any{"at": i, "event": "started", "job": id, "agent": "cache", "prompt": strings.Repeat("ü", 350)},
				map[string]any{"at": i + 1, "event": "finished", "job": id, "woke": woke, "reason": "gate decision", "note": "draft that was never sent"},
			)
		}
	}
	saved := filepath.Join(a.state, "runs", "judged-44", "job.json")
	if err := os.MkdirAll(filepath.Dir(saved), 0o700); err != nil {
		t.Fatal(err)
	}
	checkinRows(t, saved, map[string]any{"prompt": "SHOULD_NOT_REPLACE_LEDGER"})
	a.tuneCommand = func(_ string, prompt string) ([]byte, error) {
		if strings.Count(prompt, "(judged)\n") != 40 || strings.Count(prompt, "(declined)\n") != 20 || strings.Count(prompt, "(no note)\n") != 20 {
			t.Fatalf("evidence counts are wrong: judged %d, declined %d, silent %d", strings.Count(prompt, "(judged)\n"), strings.Count(prompt, "(declined)\n"), strings.Count(prompt, "(no note)\n"))
		}
		for _, text := range []string{strings.Repeat("õ", 601), strings.Repeat("ö", 901), strings.Repeat("ü", 301), "SHOULD_NOT_REPLACE_LEDGER", "Row judged-04 (judged)"} {
			if strings.Contains(prompt, text) {
				t.Errorf("prompt contains excluded evidence %q", text)
			}
		}
		for _, text := range []string{strings.Repeat("õ", 600), strings.Repeat("ö", 900), strings.Repeat("ü", 300), "stimulus: word", "cause: off-topic", "evidence: observed behavior"} {
			if !strings.Contains(prompt, text) {
				t.Errorf("prompt lacks %q", text)
			}
		}
		if strings.Index(prompt, "Row judged-44") > strings.Index(prompt, "Row judged-43") {
			t.Error("judged notes are not newest first")
		}
		if strings.LastIndex(prompt, "(judged)\n") > strings.Index(prompt, "(declined)\n") ||
			strings.LastIndex(prompt, "(declined)\n") > strings.Index(prompt, "(no note)\n") {
			t.Error("evidence is not grouped by outcome")
		}
		return []byte("<<<FILE\n" + tuneRevised + "FILE>>>\nChanges:\n- Based on rows judged-44 and judged-43.\n"), nil
	}
	if err := a.tune(&bytes.Buffer{}, "cache", false); err != nil {
		t.Fatal(err)
	}
}

func TestTuneAcceptsNoSuggestedChanges(t *testing.T) {
	a, path := tuneFixture(t, 10)
	a.tuneCommand = func(_, _ string) ([]byte, error) {
		return []byte("<<<FILE\n" + tuneOriginal + "FILE>>>\nChanges:\n"), nil
	}
	var out, stderr bytes.Buffer
	if code := a.run([]string{"tune", "cache"}, strings.NewReader(""), &out, &stderr); code != 0 {
		t.Fatalf("tune exited %d: %s", code, &stderr)
	}
	if strings.Contains(out.String(), "@@") || !strings.Contains(out.String(), "Changes:") || workerRead(t, path) != tuneOriginal {
		t.Fatalf("unchanged proposal returned %q", &out)
	}
}

func TestTuneDryRunPreservesPendingIntervalFiles(t *testing.T) {
	a, path := tuneFixture(t, 10)
	update := intervalUpdate{Job: "0", Agent: "cache", Interval: 75}
	checkinRows(t, filepath.Join(a.state, "ledger.jsonl"), map[string]any{"event": "finished", "job": "0", "agent": "cache", "interval": 75})
	if err := writeJSON(filepath.Join(a.state, pendingIntervalsFile), update); err != nil {
		t.Fatal(err)
	}
	if err := writeJSON(filepath.Join(a.state, intervalsFile), intervals{"cache": 50}); err != nil {
		t.Fatal(err)
	}
	pending := workerRead(t, filepath.Join(a.state, pendingIntervalsFile))
	before := workerRead(t, filepath.Join(a.state, "ledger.jsonl"))
	a.tuneCommand = func(_, prompt string) ([]byte, error) {
		if !strings.Contains(prompt, "interval 75 steps") {
			t.Errorf("pending interval missing from tune evidence")
		}
		return []byte("<<<FILE\n" + tuneRevised + "FILE>>>\nChanges:\n"), nil
	}
	var out, stderr bytes.Buffer
	if code := a.run([]string{"tune", "cache"}, nil, &out, &stderr); code != 0 {
		t.Fatalf("exit %d: %s", code, &stderr)
	}
	if workerRead(t, path) != tuneOriginal || workerRead(t, filepath.Join(a.state, pendingIntervalsFile)) != pending ||
		workerRead(t, filepath.Join(a.state, intervalsFile)) != "{\"cache\":50}\n" {
		t.Fatal("dry run changed interval or agent files")
	}
	var rows []map[string]any
	for line := range strings.SplitSeq(strings.TrimPrefix(workerRead(t, filepath.Join(a.state, "ledger.jsonl")), before), "\n") {
		if line == "" {
			continue
		}
		var row map[string]any
		if err := json.Unmarshal([]byte(line), &row); err != nil {
			t.Fatal(err)
		}
		rows = append(rows, row)
		if row["event"] != "utility_attempt_started" && row["event"] != "utility_attempt_finished" {
			t.Fatalf("unexpected dry-run event %v", row)
		}
	}
	if len(rows) != 2 {
		t.Fatalf("dry-run ledger rows = %v", rows)
	}
}

func TestTuneCLIAllowsLargeExistingFileAndChanges(t *testing.T) {
	a, path := tuneFixture(t, 10)
	original := tuneOriginal + strings.Repeat("Detailed public source guidance.\n", 2200)
	if err := os.WriteFile(path, []byte(original), 0600); err != nil {
		t.Fatal(err)
	}
	response := map[string]any{"type": "result", "subtype": "success", "result": "<<<FILE\n" + original + "FILE>>>\nChanges:\n- Preserved the guidance based on rows 0 and 1.\n", "modelUsage": map[string]any{"claude-fable-5-2": map[string]int{"inputTokens": 1, "cacheReadInputTokens": 0, "cacheCreationInputTokens": 0, "outputTokens": 1}}}
	data, err := json.Marshal(response)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	answer := filepath.Join(dir, "response.json")
	if err := os.WriteFile(answer, data, 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TUNE_RESPONSE", answer)
	if err := os.WriteFile(filepath.Join(dir, "claude"), []byte("#!/bin/sh\n/bin/cat \"$TUNE_RESPONSE\"\n"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	var out, stderr bytes.Buffer
	if code := a.run([]string{"tune", "cache"}, nil, &out, &stderr); code != 0 {
		t.Fatalf("exit %d: %s", code, &stderr)
	}
	if !strings.Contains(out.String(), "Changes:\n- Preserved") || strings.Contains(out.String(), "@@") || workerRead(t, path) != original {
		t.Fatalf("large unchanged tune proposal was lost")
	}
}

func TestTuneCLIAcceptsApprovedUsageWithAuxiliaryModels(t *testing.T) {
	for _, reported := range []string{"claude-fable-5-2", "claude-fable-5-2-20261201"} {
		t.Run(reported, func(t *testing.T) {
			a, path := tuneFixture(t, 10)
			dir := t.TempDir()
			usage := map[string]int{"inputTokens": 100, "cacheReadInputTokens": 0, "cacheCreationInputTokens": 0, "outputTokens": 100}
			response := map[string]any{"type": "result", "subtype": "success", "result": "<<<FILE\n" + tuneRevised + "FILE>>>\nChanges:\n- Narrowed using rows 0 and 1.\n", "modelUsage": map[string]any{reported: usage, "auxiliary": usage}}
			answer := filepath.Join(dir, "response.json")
			if err := writeJSON(answer, response); err != nil {
				t.Fatal(err)
			}
			card := filepath.Join(dir, "prices.json")
			if err := writeJSON(card, priceBook{Schema: 1, Rates: []priceRate{
				{Model: reported, Version: "main-v1", Effective: "2025-01-01", Basis: "api", Input: 2, Output: 3},
				{Model: "auxiliary", Version: "aux-v1", Effective: "2025-01-01", Basis: "api", Input: 4, Output: 6},
			}}); err != nil {
				t.Fatal(err)
			}
			t.Setenv("SUBCONSCIOUS_PRICE_CARD", card)
			t.Setenv("TUNE_RESPONSE", answer)
			if err := os.WriteFile(filepath.Join(dir, "claude"), []byte("#!/bin/sh\n/bin/cat \"$TUNE_RESPONSE\"\n"), 0700); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PATH", dir)
			var out, stderr bytes.Buffer
			if code := a.run([]string{"tune", "cache", "--apply"}, nil, &out, &stderr); code != 0 {
				t.Fatalf("exit %d: %s", code, &stderr)
			}
			if workerRead(t, path) != tuneRevised || len(hookEvents(t, a.state, "utility_attempt_finished")) != 1 {
				t.Fatal("valid tune did not apply once")
			}
			out.Reset()
			if code := a.run([]string{"utility", "show"}, nil, &out, &stderr); code != 0 {
				t.Fatalf("utility exit %d: %s", code, &stderr)
			}
			var report utilityReport
			if err := json.Unmarshal(out.Bytes(), &report); err != nil {
				t.Fatal(err)
			}
			if !near(report.Population.PricedUSD, .0015) {
				t.Fatalf("all-model spend = %v, want 0.0015", report.Population.PricedUSD)
			}
		})
	}
}

func TestTuneCLIRejectsUnconfirmedReportedModels(t *testing.T) {
	for _, reported := range []string{"auxiliary", "luna", "claude-fable-5-2-invalid"} {
		t.Run(reported, func(t *testing.T) {
			a, path := tuneFixture(t, 10)
			dir := t.TempDir()
			answer := filepath.Join(dir, "response.json")
			if err := writeJSON(answer, map[string]any{"type": "result", "subtype": "success", "result": "<<<FILE\n" + tuneRevised + "FILE>>>\nChanges:\n", "modelUsage": map[string]any{reported: map[string]int{"inputTokens": 1, "cacheReadInputTokens": 0, "cacheCreationInputTokens": 0, "outputTokens": 1}}}); err != nil {
				t.Fatal(err)
			}
			t.Setenv("TUNE_RESPONSE", answer)
			if err := os.WriteFile(filepath.Join(dir, "claude"), []byte("#!/bin/sh\n/bin/cat \"$TUNE_RESPONSE\"\n"), 0700); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PATH", dir)
			var out, stderr bytes.Buffer
			if code := a.run([]string{"tune", "cache", "--apply"}, nil, &out, &stderr); code == 0 {
				t.Fatal("unconfirmed writer accepted")
			}
			if workerRead(t, path) != tuneOriginal || len(hookEvents(t, a.state, "tuned")) != 0 {
				t.Fatal("unconfirmed writer changed the sub-mind")
			}
		})
	}
}
