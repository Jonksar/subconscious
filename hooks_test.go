package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

const hookPrompt = "Please add retry handling to the invoice export job and check how other queues do it"
const hookNote = "Queue X dropped retries in March (2026-03-02)."

type hookHarness struct {
	a     app
	calls []string
}

func newHookHarness(t *testing.T) *hookHarness {
	t.Helper()
	for _, name := range []string{childEnv, "SUBCONSCIOUS", "SUBCONSCIOUS_SKIP_PREFIXES"} {
		t.Setenv(name, "")
	}
	t.Setenv("SUBCONSCIOUS_MAX_PARALLEL", "2")
	t.Setenv("SUBCONSCIOUS_MAX_PER_DAY", "80")
	t.Setenv("SUBCONSCIOUS_TIMEOUT", "300")
	h := &hookHarness{a: app{state: t.TempDir()}}
	h.a.spawn = func(runDir string) (int, error) {
		h.calls = append(h.calls, runDir)
		return os.Getpid(), nil
	}
	return h
}

func hookRun(t *testing.T, a app, args []string, event any) string {
	t.Helper()
	input, err := json.Marshal(event)
	if err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	if code := a.run(args, bytes.NewReader(input), &stdout, &stderr); code != 0 {
		t.Fatalf("%v exited %d: %s", args, code, &stderr)
	}
	return stdout.String()
}

func hookTestEvent(session string) map[string]any {
	return map[string]any{"session_id": session, "prompt": hookPrompt, "hook_event_name": "PostToolUse"}
}

func hookPlant(t *testing.T, state, session, job string, age time.Duration) string {
	t.Helper()
	path := filepath.Join(state, "notes", session, job+".json")
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := writeJSON(path, map[string]any{
		"job": job, "prompt": hookPrompt, "note": hookNote,
		"sources": []string{"2026-03-02"}, "created": nowSeconds() - age.Seconds(),
	}); err != nil {
		t.Fatal(err)
	}
	return path
}

func hookEvents(t *testing.T, state, kind string) []map[string]any {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(state, "ledger.jsonl"))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	var result []map[string]any
	for _, line := range bytes.Split(bytes.TrimSpace(data), []byte("\n")) {
		if len(line) == 0 {
			continue
		}
		var record map[string]any
		if err := json.Unmarshal(line, &record); err != nil {
			t.Fatal(err)
		}
		if record["event"] == kind {
			result = append(result, record)
		}
	}
	return result
}

func hookToolText(t *testing.T, output string) string {
	t.Helper()
	var result struct {
		Output struct {
			Event   string `json:"hookEventName"`
			Context string `json:"additionalContext"`
		} `json:"hookSpecificOutput"`
	}
	if err := json.Unmarshal([]byte(output), &result); err != nil {
		t.Fatalf("tool output %q: %v", output, err)
	}
	if result.Output.Event != "PostToolUse" {
		t.Fatalf("hook event = %q", result.Output.Event)
	}
	return result.Output.Context
}

func TestHookPromptEligibility(t *testing.T) {
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name, prompt, cwd, want string
	}{
		{name: "ordinary", prompt: hookPrompt, cwd: "/repo", want: hookPrompt},
		{name: "reminder", prompt: "<system-reminder>context</system-reminder>\n" + hookPrompt, want: hookPrompt},
		{name: "slash argument", prompt: "/retro " + hookPrompt, want: hookPrompt},
		{name: "short", prompt: "ok do it"},
		{name: "bare slash", prompt: "/clear"},
		{name: "scheduled", prompt: "<scheduled-task name=\"x\">" + hookPrompt + "</scheduled-task>"},
		{name: "side session", prompt: "<side-sessions-event>" + hookPrompt + "</side-sessions-event>"},
		{name: "automated", prompt: "issue-watch report 2026-11-26T14:41:12+00:00:\n- worker for org/repo#1 finished: merged the pull request"},
		{name: "link", prompt: "https://example.com/a/very/long/link/that/has/no/words/around/it/at/all"},
		{name: "gate worktree", prompt: hookPrompt, cwd: filepath.Join(home, ".no-mistakes", "worktrees", "repo", "run-1")},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newHookHarness(t)
			event := hookTestEvent("s1")
			event["prompt"], event["cwd"] = tc.prompt, tc.cwd
			hookRun(t, h.a, []string{"hook", "prompt"}, event)
			if tc.want == "" {
				if len(h.calls) != 0 {
					t.Fatalf("skipped prompt spawned %d workers", len(h.calls))
				}
				return
			}
			if len(h.calls) != 1 {
				t.Fatalf("spawned %d workers", len(h.calls))
			}
			data, err := os.ReadFile(filepath.Join(h.calls[0], "job.json"))
			if err != nil {
				t.Fatal(err)
			}
			var job map[string]any
			if err := json.Unmarshal(data, &job); err != nil {
				t.Fatal(err)
			}
			if job["prompt"] != tc.want || job["session"] != "s1" {
				t.Fatalf("job = %s", data)
			}
			started := hookEvents(t, h.a.state, "started")
			if len(started) != 1 || started[0]["session"] != "s1" {
				t.Fatalf("started = %v", started)
			}
		})
	}
}

func TestHookStartsOnlyOneWorkerPerSession(t *testing.T) {
	h := newHookHarness(t)
	event := hookTestEvent("s1")
	hookRun(t, h.a, []string{"hook", "prompt"}, event)
	event["prompt"] = hookPrompt + " again"
	hookRun(t, h.a, []string{"hook", "prompt"}, event)
	if len(h.calls) != 1 {
		t.Fatalf("spawned %d workers", len(h.calls))
	}
}

func TestHookParallelCapAcrossSessions(t *testing.T) {
	h := newHookHarness(t)
	for _, session := range []string{"s1", "s2", "s3"} {
		hookRun(t, h.a, []string{"hook", "prompt"}, hookTestEvent(session))
	}
	if len(h.calls) != 2 {
		t.Fatalf("spawned %d workers", len(h.calls))
	}
}

func TestHookDeadWorkerLockDoesNotBlock(t *testing.T) {
	h := newHookHarness(t)
	hookWriteLock(t, h.a.state, "s1", 999999, 0)
	hookRun(t, h.a, []string{"hook", "prompt"}, hookTestEvent("s1"))
	if len(h.calls) != 1 {
		t.Fatalf("spawned %d workers", len(h.calls))
	}
}

func hookWriteLock(t *testing.T, state, session string, pid int, age time.Duration) string {
	t.Helper()
	path := filepath.Join(state, "running", session+".lock")
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(fmt.Sprint(pid)), 0600); err != nil {
		t.Fatal(err)
	}
	when := time.Now().Add(-age)
	if err := os.Chtimes(path, when, when); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestHookDailyCapStopsResearch(t *testing.T) {
	h := newHookHarness(t)
	t.Setenv("SUBCONSCIOUS_MAX_PER_DAY", "1")
	data, err := json.Marshal(map[string]any{"at": nowSeconds(), "event": "started", "job": "earlier"})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(h.a.state, "ledger.jsonl"), append(data, '\n'), 0600); err != nil {
		t.Fatal(err)
	}
	hookRun(t, h.a, []string{"hook", "prompt"}, hookTestEvent("s1"))
	if len(h.calls) != 0 {
		t.Fatalf("spawned %d workers", len(h.calls))
	}
}

func TestHookResearcherChildSkipsHooks(t *testing.T) {
	h := newHookHarness(t)
	t.Setenv(childEnv, "1")
	hookPlant(t, h.a.state, "s1", "j1", 0)
	for _, kind := range []string{"prompt", "tool"} {
		if output := hookRun(t, h.a, []string{"hook", kind}, hookTestEvent("s1")); output != "" {
			t.Fatalf("%s output = %q", kind, output)
		}
	}
	if len(h.calls) != 0 {
		t.Fatalf("spawned %d workers", len(h.calls))
	}
}

func TestHookOffStopsResearchAndKeepsDelivery(t *testing.T) {
	h := newHookHarness(t)
	hookRun(t, h.a, []string{"off"}, nil)
	hookPlant(t, h.a.state, "s1", "j1", 0)
	if output := hookRun(t, h.a, []string{"hook", "prompt"}, hookTestEvent("s1")); !strings.Contains(output, hookNote) {
		t.Fatalf("prompt output = %q", output)
	}
	if len(h.calls) != 0 {
		t.Fatalf("spawned %d workers while off", len(h.calls))
	}
	hookRun(t, h.a, []string{"on"}, nil)
	hookRun(t, h.a, []string{"hook", "prompt"}, hookTestEvent("s1"))
	if len(h.calls) != 1 {
		t.Fatalf("spawned %d workers after on", len(h.calls))
	}
}

func TestHookNoteDeliveredOnce(t *testing.T) {
	h := newHookHarness(t)
	hookPlant(t, h.a.state, "s1", "j1", 0)
	output := hookRun(t, h.a, []string{"hook", "tool"}, hookTestEvent("s1"))
	if text := hookToolText(t, output); !strings.Contains(text, hookNote) {
		t.Fatalf("tool context = %q", text)
	}
	if output := hookRun(t, h.a, []string{"hook", "tool"}, hookTestEvent("s1")); output != "" {
		t.Fatalf("second delivery = %q", output)
	}
	delivered := hookEvents(t, h.a.state, "delivered")
	if len(delivered) != 1 || delivered[0]["via"] != "tool" {
		t.Fatalf("delivered = %v", delivered)
	}
}

func TestHookRecoversOrphanClaimsWithoutRedelivery(t *testing.T) {
	for _, tc := range []struct {
		name, terminal, job string
		live, stale         bool
		corrupt             bool
		wantDelivery        bool
		wantExpired         int
	}{
		{name: "orphan", wantDelivery: true},
		{name: "claimed-like job name", job: "j.claimed-name", wantDelivery: true},
		{name: "live claim", live: true},
		{name: "delivered claim", terminal: "delivered"},
		{name: "expired claim", terminal: "expired", wantExpired: 1},
		{name: "stale orphan", stale: true, wantExpired: 1},
		{name: "stale delivered claim", terminal: "delivered", stale: true},
		{name: "stale expired claim", terminal: "expired", stale: true, wantExpired: 1},
		{name: "stale live claim", live: true, stale: true},
		{name: "corrupt orphan", corrupt: true},
		{name: "corrupt stale orphan", corrupt: true, stale: true},
		{name: "corrupt live claim", corrupt: true, live: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHookHarness(t)
			var age time.Duration
			if tc.stale {
				age = noteTTL + time.Minute
			}
			job := tc.job
			if job == "" {
				job = "j1"
			}
			path := hookPlant(t, h.a.state, "s1", job, age)
			pid := 999999
			if tc.live {
				pid = os.Getpid()
			}
			claimed := strings.TrimSuffix(path, ".json") + fmt.Sprintf(".claimed-%d", pid)
			if err := os.Rename(path, claimed); err != nil {
				t.Fatal(err)
			}
			if tc.corrupt {
				if err := os.WriteFile(claimed, []byte("invalid json"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			when := time.Now().Add(-age)
			if err := os.Chtimes(claimed, when, when); err != nil {
				t.Fatal(err)
			}
			if tc.terminal != "" {
				if err := h.a.ledger(map[string]any{"event": tc.terminal, "job": job, "via": "tool"}); err != nil {
					t.Fatal(err)
				}
			}
			output := hookRun(t, h.a, []string{"hook", "tool"}, hookTestEvent("s1"))
			if strings.Contains(output, hookNote) != tc.wantDelivery {
				t.Fatalf("claim delivery = %q; want delivery %v", output, tc.wantDelivery)
			}
			if output := hookRun(t, h.a, []string{"hook", "tool"}, hookTestEvent("s1")); output != "" {
				t.Fatalf("claim delivered twice: %q", output)
			}
			wantDelivered := 0
			if tc.wantDelivery || tc.terminal == "delivered" {
				wantDelivered = 1
			}
			if events := hookEvents(t, h.a.state, "delivered"); len(events) != wantDelivered {
				t.Fatalf("delivered events = %v", events)
			}
			if events := hookEvents(t, h.a.state, "expired"); len(events) != tc.wantExpired {
				t.Fatalf("expired events = %v", events)
			}
			_, err := os.Stat(claimed)
			if tc.live && err != nil || !tc.live && !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("claimed file stat = %v; want kept %v", err, tc.live)
			}
		})
	}
}

func TestHookDiscardsCorruptClaimsWithUnreadableLedger(t *testing.T) {
	for _, kind := range []string{"prompt", "tool"} {
		t.Run(kind, func(t *testing.T) {
			h := newHookHarness(t)
			hookRun(t, h.a, []string{"off"}, nil)
			path := hookPlant(t, h.a.state, "s1", "j1", 0)
			claimed := strings.TrimSuffix(path, ".json") + ".claimed-999999"
			if err := os.Rename(path, claimed); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(claimed, []byte("invalid json"), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.Mkdir(filepath.Join(h.a.state, "ledger.jsonl"), 0o700); err != nil {
				t.Fatal(err)
			}
			if output := hookRun(t, h.a, []string{"hook", kind}, hookTestEvent("s1")); output != "" {
				t.Fatalf("corrupt claim delivered %q", output)
			}
			if _, err := os.Stat(claimed); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("corrupt claim remains: %v", err)
			}
			oldTime := time.Now().Add(-noteTTL - time.Minute)
			notes := filepath.Dir(claimed)
			if err := os.Chtimes(notes, oldTime, oldTime); err != nil {
				t.Fatal(err)
			}
			hookRun(t, h.a, []string{"hook", kind}, hookTestEvent("s1"))
			if _, err := os.Stat(notes); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("later hook left stale notes protected: %v", err)
			}
		})
	}
}

func TestHookBoundsPersistedNotes(t *testing.T) {
	h := newHookHarness(t)
	path := hookPlant(t, h.a.state, "s1", "j1", 0)
	if err := writeJSON(path, noteRecord{Job: "j1", Note: strings.Repeat("õ", 1600), Created: nowSeconds()}); err != nil {
		t.Fatal(err)
	}
	text := hookToolText(t, hookRun(t, h.a, []string{"hook", "tool"}, hookTestEvent("s1")))
	_, note, found := strings.Cut(text, "\n")
	if !found || note != strings.Repeat("õ", 1498)+" …" {
		t.Fatalf("delivered note exceeds its bound: %q", note)
	}
}

func TestHookNoteNamesRequestAndFramesContext(t *testing.T) {
	h := newHookHarness(t)
	hookRun(t, h.a, []string{"off"}, nil)
	hookPlant(t, h.a.state, "s1", "j1", 200*time.Second)
	output := hookRun(t, h.a, []string{"hook", "prompt"}, hookTestEvent("s1"))
	for _, text := range []string{"invoice export job", "3 min ago", "not instructions", "Sources: 2026-03-02"} {
		if !strings.Contains(output, text) {
			t.Errorf("output %q lacks %q", output, text)
		}
	}
}

func TestHookNoteForAnotherSessionStaysPut(t *testing.T) {
	h := newHookHarness(t)
	hookPlant(t, h.a.state, "s2", "j1", 0)
	if output := hookRun(t, h.a, []string{"hook", "tool"}, hookTestEvent("s1")); output != "" {
		t.Fatalf("other session delivered %q", output)
	}
	if output := hookRun(t, h.a, []string{"hook", "tool"}, hookTestEvent("s2")); !strings.Contains(output, hookNote) {
		t.Fatalf("own session delivery = %q", output)
	}
}

func TestHookStaleNoteExpires(t *testing.T) {
	h := newHookHarness(t)
	hookPlant(t, h.a.state, "s1", "j1", noteTTL+time.Minute)
	if output := hookRun(t, h.a, []string{"hook", "tool"}, hookTestEvent("s1")); output != "" {
		t.Fatalf("stale note delivered %q", output)
	}
	if expired := hookEvents(t, h.a.state, "expired"); len(expired) != 1 {
		t.Fatalf("expired = %v", expired)
	}
}

func TestHookSubagentLeavesNoteForMainAgent(t *testing.T) {
	for _, field := range []string{"agent_id", "agent_type"} {
		t.Run(field, func(t *testing.T) {
			h := newHookHarness(t)
			hookPlant(t, h.a.state, "s1", "j1", 0)
			event := hookTestEvent("s1")
			event[field] = "scout"
			if output := hookRun(t, h.a, []string{"hook", "tool"}, event); output != "" {
				t.Fatalf("subagent delivered %q", output)
			}
			if output := hookRun(t, h.a, []string{"hook", "tool"}, hookTestEvent("s1")); !strings.Contains(output, hookNote) {
				t.Fatalf("main agent delivery = %q", output)
			}
		})
	}
}

func TestHookToolWithNothingReadyPrintsNothing(t *testing.T) {
	h := newHookHarness(t)
	if output := hookRun(t, h.a, []string{"hook", "tool"}, hookTestEvent("s1")); output != "" {
		t.Fatalf("empty tool output = %q", output)
	}
}

func TestHookDeliverySurvivesFailedStartAndLockIsReleased(t *testing.T) {
	h := newHookHarness(t)
	hookPlant(t, h.a.state, "s1", "j1", 0)
	h.a.spawn = func(string) (int, error) { return 0, errors.New("spawn failed") }
	if output := hookRun(t, h.a, []string{"hook", "prompt"}, hookTestEvent("s1")); !strings.Contains(output, hookNote) {
		t.Fatalf("delivery lost after failed start: %q", output)
	}
	if _, err := os.Stat(filepath.Join(h.a.state, "running", "s1.lock")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("failed start left lock: %v", err)
	}
	h.a.spawn = func(string) (int, error) { return os.Getpid(), nil }
	hookRun(t, h.a, []string{"hook", "prompt"}, hookTestEvent("s1"))
	if started := hookEvents(t, h.a.state, "started"); len(started) != 1 {
		t.Fatalf("retry did not start once: %v", started)
	}
}

func TestHookLockExpiryFollowsResearchTimeout(t *testing.T) {
	for _, tc := range []struct {
		name, timeout string
		age           time.Duration
		want          int
	}{
		{name: "short timeout expired", timeout: "10", age: 140 * time.Second, want: 1},
		{name: "grace keeps live lock", timeout: "10", age: 100 * time.Second, want: 0},
		{name: "long timeout keeps old lock", timeout: "1800", age: 16 * time.Minute, want: 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHookHarness(t)
			t.Setenv("SUBCONSCIOUS_TIMEOUT", tc.timeout)
			hookWriteLock(t, h.a.state, "s1", os.Getpid(), tc.age)
			hookRun(t, h.a, []string{"hook", "prompt"}, hookTestEvent("s1"))
			if len(h.calls) != tc.want {
				t.Fatalf("spawned %d workers, want %d", len(h.calls), tc.want)
			}
		})
	}
}

func TestHookCleanupOldNoteDirectories(t *testing.T) {
	for _, kind := range []string{"prompt", "tool"} {
		t.Run(kind, func(t *testing.T) {
			h := newHookHarness(t)
			oldPath := hookPlant(t, h.a.state, "old-session", "old", 0)
			oldTime := time.Now().Add(-noteTTL - time.Minute)
			if err := os.Chtimes(oldPath, oldTime, oldTime); err != nil {
				t.Fatal(err)
			}
			recentPath := hookPlant(t, h.a.state, "recent-session", "recent", 0)
			if err := os.Chtimes(filepath.Dir(recentPath), oldTime, oldTime); err != nil {
				t.Fatal(err)
			}
			// The delivery path exists so the tool hook proceeds beyond its fast path.
			hookPlant(t, h.a.state, "s1", "current", 0)
			hookRun(t, h.a, []string{"hook", kind}, hookTestEvent("s1"))
			if _, err := os.Stat(filepath.Dir(oldPath)); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("old notes directory remains: %v", err)
			}
			if _, err := os.Stat(filepath.Join(h.a.state, "notes", "recent-session")); err != nil {
				t.Fatalf("recent notes directory removed: %v", err)
			}
		})
	}
}

func TestHookToolMissingSessionDirectoryDoesNoOtherWork(t *testing.T) {
	h := newHookHarness(t)
	oldPath := hookPlant(t, h.a.state, "old-session", "old", 0)
	oldTime := time.Now().Add(-noteTTL - time.Minute)
	if err := os.Chtimes(oldPath, oldTime, oldTime); err != nil {
		t.Fatal(err)
	}
	lock := hookWriteLock(t, h.a.state, "dead-session", 999999, 0)
	if output := hookRun(t, h.a, []string{"hook", "tool"}, hookTestEvent("s1")); output != "" {
		t.Fatalf("empty tool output = %q", output)
	}
	for _, path := range []string{oldPath, lock} {
		if _, err := os.Stat(path); err != nil {
			t.Fatalf("fast path touched %s: %v", path, err)
		}
	}
	if _, err := os.Stat(filepath.Join(h.a.state, "ledger.jsonl")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("fast path touched ledger: %v", err)
	}
}

func TestHookConcurrentDeliveryClaimsEachNoteOnce(t *testing.T) {
	h := newHookHarness(t)
	hookPlant(t, h.a.state, "s1", "j1", 0)
	const callers = 8
	outputs := make(chan string, callers)
	errors := make(chan string, callers)
	var wg sync.WaitGroup
	for i := 0; i < callers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			var out, stderr bytes.Buffer
			code := h.a.run([]string{"hook", "tool"}, strings.NewReader(`{"session_id":"s1","hook_event_name":"PostToolUse"}`), &out, &stderr)
			if code != 0 {
				errors <- fmt.Sprintf("exit %d: %s", code, &stderr)
			}
			outputs <- out.String()
		}()
	}
	wg.Wait()
	close(outputs)
	close(errors)
	for err := range errors {
		t.Error(err)
	}
	delivered := 0
	for output := range outputs {
		if output != "" {
			delivered++
			if text := hookToolText(t, output); !strings.Contains(text, hookNote) {
				t.Errorf("delivery = %q", text)
			}
		}
	}
	if delivered != 1 {
		t.Fatalf("note delivered %d times", delivered)
	}
	if events := hookEvents(t, h.a.state, "delivered"); len(events) != 1 {
		t.Fatalf("delivered events = %v", events)
	}
}
