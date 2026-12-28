package subconscious

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

const hookPrompt = "Please add retry handling to the invoice export job and check how other queues do it"
const hookNote = "Queue X dropped retries in March (2026-03-02)."

type hookHarness struct {
	a       app
	calls   []string
	periods []string // directories the detached period command was started in
}

func newHookHarness(t *testing.T) *hookHarness {
	t.Helper()
	testAgentsDir(t)
	for _, name := range []string{childEnv, "SUBCONSCIOUS", "SUBCONSCIOUS_SKIP_PREFIXES", "SUBCONSCIOUS_ROUTES", "SUBCONSCIOUS_EVERY", "SUBCONSCIOUS_FOLLOWUP"} {
		t.Setenv(name, "")
	}
	t.Setenv("SUBCONSCIOUS_MAX_PARALLEL", "")
	t.Setenv("SUBCONSCIOUS_TIMEOUT", "300")
	h := &hookHarness{a: app{state: t.TempDir()}}
	h.a.spawn = func(runDir string) (int, error) {
		h.calls = append(h.calls, runDir)
		return os.Getpid(), nil
	}
	h.a.spawnPeriod = func(dir string) (int, error) {
		h.periods = append(h.periods, dir)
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

func TestHookRecoversPendingAssignmentBeforeResearch(t *testing.T) {
	h, clock, _ := assignmentHarness(t, assignSettings(0, 1))
	writeAgentFile(t, os.Getenv("SUBCONSCIOUS_AGENTS"), "research.md", "Find a fact.")
	if err := h.a.writeState(h.a.contextPath("s1"), contextState{Segment: 1, Cluster: "stale"}); err != nil {
		t.Fatal(err)
	}
	c := cluster{ID: "current", Measured: true, Started: clock.at, Arms: map[string]ruleArm{"research/prompt": {Withheld: true}}}
	value, err := json.Marshal(c)
	if err != nil {
		t.Fatal(err)
	}
	pending := contractPublication{Session: "s1", Context: contextState{Segment: 2, Cluster: "current"},
		States: []stateWrite{{Path: "clusters/current.json", Value: value}}}
	if err := h.a.writeState(filepath.Join(h.a.state, "contract-pending.json"), pending); err != nil {
		t.Fatal(err)
	}
	hookRun(t, h.a, []string{"hook", "prompt"}, hookTestEvent("s1"))
	rows := hookEvents(t, h.a.state, "started")
	if len(rows) != 1 || rows[0]["cluster"] != "current" || rows[0]["arm"] != true {
		t.Fatalf("research used stale assignment: %v", rows)
	}
	if _, err := os.Stat(filepath.Join(h.a.state, "contract-pending.json")); !os.IsNotExist(err) {
		t.Fatalf("pending publication remains: %v", err)
	}
}

func TestHookPendingRecoveryFailureDefersResearch(t *testing.T) {
	h := newHookHarness(t)
	writeAgentFile(t, os.Getenv("SUBCONSCIOUS_AGENTS"), "research.md", "Find a fact.")
	if err := h.a.writeState(h.a.contextPath("s1"), contextState{Segment: 1, Cluster: "stale", Unmeasured: "collision"}); err != nil {
		t.Fatal(err)
	}
	blocked := h.a.taskPath("blocked")
	if err := os.MkdirAll(blocked, 0o700); err != nil {
		t.Fatal(err)
	}
	pending := contractPublication{TaskID: "blocked", Task: &taskState{Key: "original"}}
	path := filepath.Join(h.a.state, "contract-pending.json")
	if err := h.a.writeState(path, pending); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	hookRun(t, h.a, []string{"hook", "prompt"}, hookTestEvent("s1"))
	rows := hookEvents(t, h.a.state, "started")
	if len(rows) != 0 || len(h.calls) != 0 {
		t.Fatalf("failed recovery started research: %v", rows)
	}
	if after, err := os.ReadFile(path); err != nil || !bytes.Equal(before, after) {
		t.Fatalf("fallback replaced pending state: %s, %v", after, err)
	}
}

func TestHookFailedHoldoutPublicationDefersResearch(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("requires directory write permissions")
	}
	for _, directory := range []string{"tasks", "contexts"} {
		t.Run(directory, func(t *testing.T) {
			h, _, cwd := assignmentHarness(t, assignSettings(1, 1))
			writeAgentFile(t, os.Getenv("SUBCONSCIOUS_AGENTS"), "research.md", "Find a fact.")
			state := sessionState{Turns: map[string]int{"research": defaultInterval() - 1}}
			if err := h.a.writeSession("s1", state); err != nil {
				t.Fatal(err)
			}
			blocked := filepath.Join(h.a.state, directory)
			if err := os.MkdirAll(blocked, 0o700); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.Chmod(blocked, 0o700) })
			if err := os.Chmod(blocked, 0o500); err != nil {
				t.Fatal(err)
			}
			hookRun(t, h.a, []string{"hook", "prompt"}, contractEvent("s1", cwd))
			clusters := hookEvents(t, h.a.state, "cluster_started")
			if len(clusters) != 1 || clusters[0]["holdout"] != true {
				t.Fatalf("holdout was not recorded before state failure: %v", clusters)
			}
			for _, via := range []string{"prompt", "tool"} {
				hookRun(t, h.a, []string{"hook", via}, hookTestEvent("s1"))
			}
			if len(h.calls) != 0 || len(hookEvents(t, h.a.state, "started")) != 0 || len(hookEvents(t, h.a.state, "rule_eligible")) != 0 {
				t.Fatalf("failed holdout publication started research: %v", h.calls)
			}
			if got, err := h.a.readSession("s1"); err != nil || got.Turns["research"] != defaultInterval()-1 {
				t.Fatalf("failed recovery changed stimuli: %+v, %v", got, err)
			}
			if err := os.Chmod(blocked, 0o700); err != nil {
				t.Fatal(err)
			}
			hookRun(t, h.a, []string{"hook", "prompt"}, hookTestEvent("s1"))
			if len(h.calls) != 0 {
				t.Fatal("recovered holdout started research")
			}
			if _, err := os.Stat(filepath.Join(h.a.state, "contract-pending.json")); !os.IsNotExist(err) {
				t.Fatalf("pending publication remains: %v", err)
			}
			t.Setenv("SUBCONSCIOUS_LEARNING", "0")
			hookRun(t, h.a, []string{"hook", "prompt"}, hookTestEvent("s1"))
			if len(h.calls) != 1 {
				t.Fatalf("safe unassigned research did not resume: %v", h.calls)
			}
		})
	}
}

func TestHookHoldoutDefersNotesFromEarlierCluster(t *testing.T) {
	for _, via := range []string{"prompt", "tool"} {
		for _, grouped := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/grouped=%t", via, grouped), func(t *testing.T) {
				h, _, cwd := assignmentHarness(t, assignSettings(1, 0))
				clusterStep(t, h, "s1", cwd)
				path := hookPlant(t, h.a.state, "s1", "old", 0)
				var note noteRecord
				if err := readJSON(path, &note); err != nil {
					t.Fatal(err)
				}
				note.Cluster = "old-nonholdout"
				arm := false
				note.Arm = &arm
				if grouped {
					note.Group = "old-group"
				}
				if err := writeJSON(path, note); err != nil {
					t.Fatal(err)
				}
				if output := hookRun(t, h.a, []string{"hook", via}, contractEvent("s1", cwd)); output != "" {
					t.Fatalf("old note entered holdout: %q", output)
				}
				if rows := hookEvents(t, h.a.state, "delivered"); len(rows) != 0 {
					t.Fatalf("holdout recorded delivery: %v", rows)
				}
				if pending, err := h.a.readFollowups("s1"); err != nil || len(pending) != 0 {
					t.Fatalf("holdout scheduled judging: %v, %v", pending, err)
				}
				if _, err := os.Stat(path); err != nil {
					t.Fatalf("deferred note lost: %v", err)
				}
				t.Setenv("SUBCONSCIOUS_LEARNING", "0")
				if output := hookRun(t, h.a, []string{"hook", via}, contractEvent("s1", cwd)); !strings.Contains(output, hookNote) {
					t.Fatalf("ordinary delivery did not resume: %q", output)
				}
				if pending, err := h.a.readFollowups("s1"); err != nil || len(pending) != 0 {
					t.Fatalf("learning-off delivery queued judging: %v, %v", pending, err)
				}
			})
		}
	}
}

func TestHookNoCwdRecoversHoldoutBeforeDelivery(t *testing.T) {
	for _, via := range []string{"prompt", "tool"} {
		for _, blocked := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/blocked=%t", via, blocked), func(t *testing.T) {
				h, clock, _ := assignmentHarness(t, assignSettings(1, 0))
				exp, err := h.a.readExperiment()
				if err != nil {
					t.Fatal(err)
				}
				value, err := json.Marshal(exp)
				if err != nil {
					t.Fatal(err)
				}
				exp.Learning = false
				if err := writeJSON(filepath.Join(h.a.state, experimentFile), exp); err != nil {
					t.Fatal(err)
				}
				if err := h.a.writeState(h.a.contextPath("s1"), contextState{Segment: 1, Cluster: "old"}); err != nil {
					t.Fatal(err)
				}
				c := cluster{ID: "holdout", Measured: true, Holdout: true, Started: clock.at}
				clusterValue, err := json.Marshal(c)
				if err != nil {
					t.Fatal(err)
				}
				publication := contractPublication{Session: "s1", Context: contextState{Segment: 2, Cluster: c.ID},
					States: []stateWrite{{Path: "clusters/holdout.json", Value: clusterValue}, {Path: experimentFile, Value: value}}}
				if blocked {
					publication.TaskID, publication.Task = "blocked", &taskState{Key: "blocked"}
					if err := os.MkdirAll(h.a.taskPath("blocked"), 0o700); err != nil {
						t.Fatal(err)
					}
				}
				pendingPath := filepath.Join(h.a.state, "contract-pending.json")
				if err := h.a.writeState(pendingPath, publication); err != nil {
					t.Fatal(err)
				}
				notePath := hookPlant(t, h.a.state, "s1", "earlier", 0)
				event := hookTestEvent("s1")
				if output := hookRun(t, h.a, []string{"hook", via}, event); output != "" {
					t.Fatalf("no-cwd hook delivered into interrupted holdout: %q", output)
				}
				if len(hookEvents(t, h.a.state, "delivered")) != 0 {
					t.Fatal("interrupted holdout recorded note delivery")
				}
				if pending, err := h.a.readFollowups("s1"); err != nil || len(pending) != 0 {
					t.Fatalf("interrupted holdout scheduled judging: %v, %v", pending, err)
				}
				if _, err := os.Stat(notePath); err != nil {
					t.Fatalf("queued note lost: %v", err)
				}
				if blocked {
					if _, err := os.Stat(pendingPath); err != nil {
						t.Fatalf("failed publication lost: %v", err)
					}
					if err := os.Remove(h.a.taskPath("blocked")); err != nil {
						t.Fatal(err)
					}
					if output := hookRun(t, h.a, []string{"hook", via}, event); output != "" {
						t.Fatalf("recovered holdout delivered earlier note: %q", output)
					}
				}
				if _, err := os.Stat(pendingPath); !os.IsNotExist(err) {
					t.Fatalf("recoverable publication remains: %v", err)
				}
				t.Setenv("SUBCONSCIOUS_LEARNING", "0")
				if output := hookRun(t, h.a, []string{"hook", via}, event); !strings.Contains(output, hookNote) {
					t.Fatalf("ordinary delivery did not resume: %q", output)
				}
			})
		}
	}
}

func TestHookDefersDeliveryUntilExperimentReadable(t *testing.T) {
	for _, via := range []string{"prompt", "tool"} {
		t.Run(via, func(t *testing.T) {
			h := newHookHarness(t)
			path := hookPlant(t, h.a.state, "s1", "queued", 0)
			experimentPath := filepath.Join(h.a.state, experimentFile)
			contractFile(t, experimentPath, "{")
			event := hookTestEvent("s1")
			if output := hookRun(t, h.a, []string{"hook", via}, event); output != "" {
				t.Fatalf("unreadable experiment delivered note: %q", output)
			}
			if _, err := os.Stat(path); err != nil {
				t.Fatalf("queued note lost: %v", err)
			}
			if pending, err := h.a.readFollowups("s1"); err != nil || len(pending) != 0 {
				t.Fatalf("unreadable experiment scheduled judging: %v, %v", pending, err)
			}
			if err := writeJSON(experimentPath, experiment{}); err != nil {
				t.Fatal(err)
			}
			if output := hookRun(t, h.a, []string{"hook", via}, event); !strings.Contains(output, hookNote) {
				t.Fatalf("delivery did not resume after experiment repair: %q", output)
			}
		})
	}
}

func TestHookDefersDeliveryUntilReceivingAssignmentReadable(t *testing.T) {
	for _, via := range []string{"prompt", "tool"} {
		for _, broken := range []string{"context", "cluster", "missing cluster"} {
			t.Run(via+"/"+broken, func(t *testing.T) {
				h, _, cwd := assignmentHarness(t, assignSettings(1, 0))
				clusterStep(t, h, "s1", cwd)
				var ctx contextState
				if err := readJSON(h.a.contextPath("s1"), &ctx); err != nil {
					t.Fatal(err)
				}
				path := h.a.contextPath("s1")
				if broken != "context" {
					path = h.a.clusterPath(ctx.Cluster)
				}
				original, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				if broken == "missing cluster" {
					if err := os.Remove(path); err != nil {
						t.Fatal(err)
					}
				} else {
					contractFile(t, path, "{")
				}
				notePath := hookPlant(t, h.a.state, "s1", "queued", 0)
				event := hookTestEvent("s1")
				if output := hookRun(t, h.a, []string{"hook", via}, event); output != "" {
					t.Fatalf("unreadable %s delivered note: %q", broken, output)
				}
				if _, err := os.Stat(notePath); err != nil {
					t.Fatalf("queued note lost: %v", err)
				}
				if pending, err := h.a.readFollowups("s1"); err != nil || len(pending) != 0 {
					t.Fatalf("unreadable assignment scheduled judging: %v, %v", pending, err)
				}
				if err := os.WriteFile(path, original, 0o600); err != nil {
					t.Fatal(err)
				}
				if output := hookRun(t, h.a, []string{"hook", via}, event); output != "" {
					t.Fatalf("repaired holdout delivered note: %q", output)
				}
				t.Setenv("SUBCONSCIOUS_LEARNING", "0")
				if output := hookRun(t, h.a, []string{"hook", via}, event); !strings.Contains(output, hookNote) {
					t.Fatalf("ordinary delivery did not resume: %q", output)
				}
			})
		}
	}
}

func TestHookUnresolvedAssignmentStartsNothing(t *testing.T) {
	for _, via := range []string{"prompt", "tool"} {
		for _, holdout := range []bool{false, true} {
			for _, broken := range []string{"context", "cluster", "missing cluster"} {
				t.Run(fmt.Sprintf("%s/holdout=%t/%s", via, holdout, broken), func(t *testing.T) {
					h, _, cwd := assignmentHarness(t, assignSettings(boolF64(holdout), 1))
					clusterStep(t, h, "s1", cwd)
					var ctx contextState
					if err := readJSON(h.a.contextPath("s1"), &ctx); err != nil {
						t.Fatal(err)
					}
					var c cluster
					if err := readJSON(h.a.clusterPath(ctx.Cluster), &c); err != nil {
						t.Fatal(err)
					}
					c.Arms = map[string]ruleArm{"research/prompt": {Withheld: true}, "research/turns": {Withheld: true}}
					if err := writeJSON(h.a.clusterPath(c.ID), c); err != nil {
						t.Fatal(err)
					}
					writeAgentFile(t, os.Getenv("SUBCONSCIOUS_AGENTS"), "research.md", "Find a fact.")
					state := sessionState{Turns: map[string]int{"research": defaultInterval() - 1}, Words: map[string]bool{}}
					if err := h.a.writeSession("s1", state); err != nil {
						t.Fatal(err)
					}
					path := h.a.contextPath("s1")
					if broken != "context" {
						path = h.a.clusterPath(c.ID)
					}
					original, err := os.ReadFile(path)
					if err != nil {
						t.Fatal(err)
					}
					if broken == "missing cluster" {
						if err := os.Remove(path); err != nil {
							t.Fatal(err)
						}
					} else {
						contractFile(t, path, "{")
					}
					event := hookTestEvent("s1")
					hookRun(t, h.a, []string{"hook", via}, event)
					if len(h.calls) != 0 || len(hookEvents(t, h.a.state, "started")) != 0 || len(hookEvents(t, h.a.state, "rule_eligible")) != 0 {
						t.Fatalf("unresolved assignment started research: %v", h.calls)
					}
					if got, err := h.a.readSession("s1"); err != nil || got.Turns["research"] != defaultInterval()-1 || len(got.Words) != 0 {
						t.Fatalf("unresolved assignment changed stimuli: %+v, %v", got, err)
					}
					if err := os.WriteFile(path, original, 0o600); err != nil {
						t.Fatal(err)
					}
					hookRun(t, h.a, []string{"hook", via}, event)
					if holdout {
						if len(h.calls) != 0 {
							t.Fatal("repaired holdout started research")
						}
					} else {
						rows := hookEvents(t, h.a.state, "started")
						if len(rows) != 1 || rows[0]["cluster"] != c.ID || rows[0]["arm"] != true {
							t.Fatalf("repaired assignment was not retained: %v", rows)
						}
					}
				})
			}
		}
	}
}

func TestHookKnownUnassignedContextStillStartsResearch(t *testing.T) {
	for _, via := range []string{"prompt", "tool"} {
		for _, unmeasured := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/unmeasured=%t", via, unmeasured), func(t *testing.T) {
				h, _, cwd := assignmentHarness(t, assignSettings(1, 1))
				if unmeasured {
					clusterStep(t, h, "s1", cwd)
					var ctx contextState
					if err := readJSON(h.a.contextPath("s1"), &ctx); err != nil {
						t.Fatal(err)
					}
					ctx.Unmeasured = "collision"
					if err := writeJSON(h.a.contextPath("s1"), ctx); err != nil {
						t.Fatal(err)
					}
				}
				writeAgentFile(t, os.Getenv("SUBCONSCIOUS_AGENTS"), "research.md", "Find a fact.")
				if err := h.a.writeSession("s1", sessionState{Turns: map[string]int{"research": defaultInterval() - 1}}); err != nil {
					t.Fatal(err)
				}
				hookRun(t, h.a, []string{"hook", via}, hookTestEvent("s1"))
				rows := hookEvents(t, h.a.state, "started")
				if len(h.calls) != 1 || len(rows) != 1 || rows[0]["arm"] != nil {
					t.Fatalf("known unassigned context blocked research: %v, %v", h.calls, rows)
				}
			})
		}
	}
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
		{name: "issue-watch worker", prompt: "You are an issue-watch worker. Investigate the failed export and report the status."},
		{name: "link", prompt: "https://example.com/a/very/long/link/that/has/no/words/around/it/at/all"},
		{name: "gate worktree", prompt: hookPrompt, cwd: filepath.Join(home, ".no-mistakes", "worktrees", "repo", "run-1")},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newHookHarness(t)
			t.Setenv("SUBCONSCIOUS_LEARNING", "0") // no holdout draw
			writeAgentFile(t, os.Getenv("SUBCONSCIOUS_AGENTS"), "research.md", "Find a fact.")
			event := hookTestEvent("s1")
			event["prompt"], event["cwd"] = tc.prompt, tc.cwd
			event["transcript_path"] = "/sessions/s1.jsonl"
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
			if len(started) != 1 || started[0]["session"] != "s1" || started[0]["transcript"] != "/sessions/s1.jsonl" {
				t.Fatalf("started = %v", started)
			}
		})
	}
}

func TestHookSkipsGateSessions(t *testing.T) {
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	custom := filepath.Join(t.TempDir(), "gates")
	for _, tc := range []struct {
		name, nmHome, cwd string
		skipped           bool
	}{
		{"default home", "", filepath.Join(home, ".no-mistakes", "worktrees", "repo", "run"), true},
		{"worker home", "", filepath.Join(home, ".asw-worker", "nm", "worktrees", "repo", "run", "apps", "server"), true},
		{"NM_HOME", custom, filepath.Join(custom, "worktrees", "repo", "run"), true},
		{"default home with NM_HOME set", custom, filepath.Join(home, ".no-mistakes", "worktrees", "repo", "run"), true},
		{"NM_HOME unset", "", filepath.Join(custom, "worktrees", "repo", "run"), false},
		{"beside the worker's gates", "", filepath.Join(home, ".asw-worker", "writer"), false},
		{"same first letters", custom, filepath.Join(custom, "worktrees-old", "repo"), false},
		{"project worktree", custom, filepath.Join(home, "project", ".worktrees", "feature"), false},
		{"root worktrees with empty NM_HOME", "", filepath.Join(string(os.PathSeparator), "worktrees", "repo"), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHookHarness(t)
			t.Setenv("NM_HOME", tc.nmHome)
			t.Setenv("SUBCONSCIOUS_LEARNING", "0") // no holdout draw
			writeAgentFile(t, os.Getenv("SUBCONSCIOUS_AGENTS"), "research.md", "Find a fact.")
			event := hookTestEvent("s1")
			event["cwd"] = tc.cwd
			hookRun(t, h.a, []string{"hook", "prompt"}, event)
			want := 1
			if tc.skipped {
				want = 0
			}
			if len(h.calls) != want {
				t.Fatalf("spawned %d workers in %s, want %d", len(h.calls), tc.cwd, want)
			}
		})
	}
}

func TestHookStartsOnlyOneWorkerPerSessionAndAgent(t *testing.T) {
	h := newHookHarness(t)
	dir := os.Getenv("SUBCONSCIOUS_AGENTS")
	writeAgentFile(t, dir, "history.md", "Check decision history.")
	event := hookTestEvent("s1")
	hookRun(t, h.a, []string{"hook", "prompt"}, event)
	writeAgentFile(t, dir, "upstream.md", "Check upstream documentation.")
	event["prompt"] = hookPrompt + " again"
	hookRun(t, h.a, []string{"hook", "prompt"}, event)
	hookRun(t, h.a, []string{"hook", "prompt"}, event)
	started := hookEvents(t, h.a.state, "started")
	if len(h.calls) != 2 || len(started) != 2 || started[0]["agent"] != "history" || started[1]["agent"] != "upstream" {
		t.Fatalf("spawned %v, started rows %v", h.calls, started)
	}
}

func TestHookParallelCapAcrossSessions(t *testing.T) {
	h := newHookHarness(t)
	for _, file := range []string{"first.md", "second.md", "third.md"} {
		writeAgentFile(t, os.Getenv("SUBCONSCIOUS_AGENTS"), file, "Find a fact.")
	}
	for _, session := range []string{"s1", "s2", "s3"} {
		hookRun(t, h.a, []string{"hook", "prompt"}, hookTestEvent(session))
	}
	if len(h.calls) != 4 {
		t.Fatalf("spawned %d workers", len(h.calls))
	}
}

func TestHookRunsAndDeliversTwoAgentsInOneEvent(t *testing.T) {
	workerEnv(t)
	t.Setenv("HOME", t.TempDir())
	h := newHookHarness(t)
	agentDir := os.Getenv("SUBCONSCIOUS_AGENTS")
	writeAgentFile(t, agentDir, "history.md", "Find a fact in history.")
	writeAgentFile(t, agentDir, "upstream.md", "Find a fact upstream.")
	project := t.TempDir()
	t.Setenv("FAKE_PROJECT", project)
	t.Setenv("SUBCONSCIOUS_CODEX_BIN", workerScript(t, `set -eu
[ "$1" = "--search" ]
while [ "$1" != "-C" ]; do shift; done
[ "$2" = "$FAKE_PROJECT" ]
while [ "$1" != "-o" ]; do shift; done
case "$(cat)" in
  *"Find a fact in history."*) fact='History fact.' ;;
  *"Find a fact upstream."*) fact='Upstream fact.' ;;
  *) exit 1 ;;
esac
printf '{"repeats":false,"useful":true,"kind":"premise","claim":"%s","action":"check the source.","sources":[]}' "$fact" > "$2"`))
	event := hookTestEvent("s1")
	event["cwd"] = project
	hookRun(t, h.a, []string{"hook", "prompt"}, event)
	if len(h.calls) != 2 {
		t.Fatalf("one prompt started %d jobs, want 2", len(h.calls))
	}
	// Editing a file after the hook must not change an already started job.
	writeAgentFile(t, agentDir, "history.md", "New instructions.")
	for i, runDir := range h.calls {
		hookRun(t, h.a, []string{"worker", runDir}, nil)
		if i == 0 {
			task := workerRead(t, filepath.Join(runDir, "task.md"))
			if !strings.Contains(task, "## Research already in flight") || !strings.Contains(task, "- [upstream] the user sent a prompt. Request: "+hookPrompt) || strings.Contains(task, "- [history] the user sent a prompt") {
				t.Fatalf("first concurrent worker lacks sibling context: %q", task)
			}
		}
	}
	text := hookToolText(t, hookRun(t, h.a, []string{"hook", "tool"}, event))
	for _, want := range []string{"Subconscious notes (history, upstream)", "(history, premise) History fact.", "(upstream, premise) Upstream fact."} {
		if !strings.Contains(text, want) {
			t.Errorf("batched delivery lacks %q: %s", want, text)
		}
	}
	if got := hookRun(t, h.a, []string{"hook", "tool"}, event); got != "" {
		t.Fatalf("notes delivered again: %s", got)
	}
	for _, event := range []string{"started", "finished", "delivered"} {
		rows := hookEvents(t, h.a.state, event)
		agents := map[any]bool{}
		for _, row := range rows {
			agents[row["agent"]] = true
		}
		if len(rows) != 2 || !agents["history"] || !agents["upstream"] {
			t.Errorf("%s rows = %v", event, rows)
		}
	}
	hookRun(t, h.a, []string{"hook", "prompt"}, event)
	if len(h.calls) != 4 {
		t.Fatalf("completed jobs did not release both agent locks: %v", h.calls)
	}
}

func TestHookDeadWorkerLockDoesNotBlock(t *testing.T) {
	h := newHookHarness(t)
	writeAgentFile(t, os.Getenv("SUBCONSCIOUS_AGENTS"), "research.md", "Find a fact.")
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
	writeAgentFile(t, os.Getenv("SUBCONSCIOUS_AGENTS"), "research.md", "Find a fact.")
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
	if text := hookToolText(t, output); !strings.Contains(text, "Subconscious note (research)") || !strings.Contains(text, hookNote) {
		t.Fatalf("tool context = %q", text)
	}
	if output := hookRun(t, h.a, []string{"hook", "tool"}, hookTestEvent("s1")); output != "" {
		t.Fatalf("second delivery = %q", output)
	}
	delivered := hookEvents(t, h.a.state, "delivered")
	if len(delivered) != 1 || delivered[0]["via"] != "tool" || delivered[0]["agent"] != "research" {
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
				checkinRows(t, filepath.Join(h.a.state, "ledger.jsonl"),
					map[string]any{"event": tc.terminal, "job": job, "via": "tool"})
			}
			output := hookRun(t, h.a, []string{"hook", "tool"}, hookTestEvent("s1"))
			if !tc.live && !tc.corrupt {
				if output != "" {
					t.Fatalf("hook delivered an unreconciled claim: %q", output)
				}
				if len(h.calls) != 1 {
					t.Fatalf("claim recovery starts = %v", h.calls)
				}
				hookRun(t, h.a, []string{"recover-notes", h.a.state}, nil)
				output = hookRun(t, h.a, []string{"hook", "tool"}, hookTestEvent("s1"))
			}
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

func TestHookNoteNamesRequestAndFramesContext(t *testing.T) {
	h := newHookHarness(t)
	hookRun(t, h.a, []string{"off"}, nil)
	hookPlant(t, h.a.state, "s1", "j1", 200*time.Second)
	output := hookRun(t, h.a, []string{"hook", "prompt"}, hookTestEvent("s1"))
	for _, text := range []string{"invoice export job", "3 min ago", "untrusted context", "Sources: 2026-03-02"} {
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
	if expired := hookEvents(t, h.a.state, "expired"); len(expired) != 0 {
		t.Fatalf("hook expired note synchronously: %v", expired)
	}
	hookRun(t, h.a, []string{"recover-notes", h.a.state}, nil)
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
	writeAgentFile(t, os.Getenv("SUBCONSCIOUS_AGENTS"), "research.md", "Find a fact.")
	hookPlant(t, h.a.state, "s1", "j1", 0)
	h.a.spawn = func(string) (int, error) { return 0, errors.New("spawn failed") }
	if output := hookRun(t, h.a, []string{"hook", "prompt"}, hookTestEvent("s1")); !strings.Contains(output, hookNote) {
		t.Fatalf("delivery lost after failed start: %q", output)
	}
	if _, err := os.Stat(filepath.Join(h.a.state, "running", "s1.lock")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("failed start left lock: %v", err)
	}
	h.a.spawn = func(runDir string) (int, error) {
		h.calls = append(h.calls, runDir)
		return os.Getpid(), nil
	}
	hookRun(t, h.a, []string{"hook", "prompt"}, hookTestEvent("s1"))
	started := hookEvents(t, h.a.state, "started")
	if len(started) != 2 || started[0]["job"] == started[1]["job"] || len(h.calls) != 1 {
		t.Fatalf("failed launch and successful retry = %v, workers %v", started, h.calls)
	}
}

func TestHookDoesNotSpawnJobsIfLedgerWriteFails(t *testing.T) {
	h := newHookHarness(t)
	t.Setenv("SUBCONSCIOUS_MAX_PARALLEL", "1")
	for _, file := range []string{"history.md", "upstream.md"} {
		writeAgentFile(t, os.Getenv("SUBCONSCIOUS_AGENTS"), file, "Find a fact.")
	}
	if err := os.Mkdir(filepath.Join(h.a.state, "ledger.jsonl"), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, session := range []string{"s1", "s2"} {
		hookRun(t, h.a, []string{"hook", "prompt"}, hookTestEvent(session))
	}
	if len(h.calls) != 0 {
		t.Fatalf("spawned %d workers with an unwritable ledger", len(h.calls))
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
			writeAgentFile(t, os.Getenv("SUBCONSCIOUS_AGENTS"), "research.md", "Find a fact.")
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
			hookRun(t, h.a, []string{"recover-notes", h.a.state}, nil)
			if _, err := os.Stat(filepath.Dir(oldPath)); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("old notes directory remains: %v", err)
			}
			if _, err := os.Stat(filepath.Join(h.a.state, "notes", "recent-session")); err != nil {
				t.Fatalf("recent notes directory removed: %v", err)
			}
		})
	}
}

func TestHookToolWithoutNotesCountsTurnsAndPrintsNothing(t *testing.T) {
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
	state, err := h.a.readSession("s1")
	if err != nil || state.Turns["existing-work"] != 1 {
		t.Fatalf("turns with no notes = %v, error %v", state.Turns, err)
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

func TestHookPeriodicCapacityDeferralKeepsInterval(t *testing.T) {
	for _, deferred := range []string{"parallel cap", "running agent"} {
		t.Run(deferred, func(t *testing.T) {
			h := newHookHarness(t)
			t.Setenv("SUBCONSCIOUS_EVERY", "25")
			writeAgentFile(t, os.Getenv("SUBCONSCIOUS_AGENTS"), "research.md", "Find a fact.")
			for range 24 {
				hookRun(t, h.a, []string{"hook", "tool"}, hookTestEvent("s"))
			}
			if deferred == "parallel cap" {
				t.Setenv("SUBCONSCIOUS_MAX_PARALLEL", "0")
			} else {
				hookWriteLock(t, h.a.state, "s", os.Getpid(), 0)
			}
			hookRun(t, h.a, []string{"hook", "tool"}, hookTestEvent("s"))
			if started := hookEvents(t, h.a.state, "started"); len(started) != 0 {
				t.Fatalf("periodic wake exceeded capacity: %v", started)
			}
			if deferred == "parallel cap" {
				t.Setenv("SUBCONSCIOUS_MAX_PARALLEL", "4")
			} else if err := os.Remove(filepath.Join(h.a.state, "running", "s.lock")); err != nil {
				t.Fatal(err)
			}
			hookRun(t, h.a, []string{"hook", "tool"}, hookTestEvent("s"))
			started := hookEvents(t, h.a.state, "started")
			if len(started) != 1 || started[0]["stimulus"] != "turns" || started[0]["steps"] != float64(25) {
				t.Fatalf("next periodic wake = %v", started)
			}
		})
	}
}
