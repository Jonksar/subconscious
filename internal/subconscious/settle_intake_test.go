package subconscious

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Work from before the contract's first row belongs to no window. A task it
// shows was already open when recording began, which is all a later window
// needs, so its outcomes are not made unknown.
func TestSettleStepsBeforeTheContractLeaveTheTaskStartKnown(t *testing.T) {
	for _, earlierSession := range []bool{false, true} {
		for _, agent := range []string{"", "helper"} {
			t.Run(fmt.Sprintf("earlier-session=%v/agent=%s", earlierSession, agent), func(t *testing.T) {
				f := newSettleFixture(t)
				c := clusterID("s1", 1, settleT+10)
				if earlierSession {
					f.rows(segmentStarted("s0", 1, settleT-2*day))
				}
				f.rows(segmentStarted("s1", 1, settleT), taskStarted(taskA, "feat/a", settleT+10, "s1"), taskSeen(taskA, "s1", 1, settleT+10),
					eligible(c, "research", "prompt", false, settleT+100),
					map[string]any{"event": "acceptance_checked", "task": taskA, "accepted": true, "accepted_at": settleT + day,
						"covered_from": settleT + 10, "covered_to": settleT + day, "at": settleT + day})
				f.step("s1", agent, "before-install", settleT-day, "feat/a", .5, "m")
				f.step("s1", "", "after", settleT+200, "feat/a", 2, "m")
				got := outcomesBy(settlementCLI(t, f, true))
				for _, key := range []string{"system_cost ", "rule_cost research"} {
					if row := got[key]; row["status"] != statusComplete || row["usd"] != float64(2) {
						t.Errorf("%s = %v, want complete at 2", key, row)
					}
				}
				for _, key := range []string{"system_acceptance ", "rule_acceptance research"} {
					if row := got[key]; row["status"] != statusComplete || row["accepted"] != float64(1) || row["missing_tasks"] != float64(0) {
						t.Errorf("%s = %v, want complete acceptance", key, row)
					}
				}
			})
		}
	}
}

// A context task has no merge of its own. It is accepted when a branch task
// sighted in its session inside the window is accepted, not accepted when
// that work is fully reported and unmerged or when there is none, and missing
// when the branch work's reporting stops short of the window.
func TestSettleContextTaskAcceptanceFollowsBranchWorkInItsSession(t *testing.T) {
	const ctxTask = "ctx-task"
	for _, tc := range []struct {
		name         string
		branch       bool
		accepted     bool
		acceptedAt   float64
		coveredTo    float64
		wantStatus   string
		wantAccepted float64
		wantMissing  float64
	}{
		{"no branch work", false, false, 0, 0, statusComplete, 0, 0},
		{"branch work merged", true, true, settleT + day, settleT + day, statusComplete, 1, 0},
		{"branch work merged before window", true, true, settleT, settleT, statusComplete, 0, 0},
		{"branch work merged at window start", true, true, settleT + 10, settleT + 10, statusComplete, 1, 0},
		{"branch work merged before sighting", true, true, settleT + 50, settleT + 50, statusComplete, 1, 0},
		{"branch work merged at window end", true, true, settleT + 10 + week, settleT + 8*day, statusComplete, 0, 0},
		{"branch work unmerged, fully reported", true, false, 0, settleT + 8*day, statusComplete, 0, 0},
		{"branch work unmerged, reporting stops early", true, false, 0, settleT + 2*day, statusMissing, 0, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newSettleFixture(t)
			f.rows(segmentStarted("s1", 1, settleT),
				map[string]any{"event": "task_started", "task": ctxTask, "kind": "context", "workspace": "/r", "repo": "/r", "base": "main", "session": "s1", "at": settleT + 10},
				taskSeen(ctxTask, "s1", 1, settleT+10))
			f.step("s1", "", "m1", settleT+20, "main", 1, "m")
			rule := eligible(clusterID("s1", 1, settleT+10), "research", "prompt", false, settleT+10)
			rule["cohort"] = []string{ctxTask}
			f.rows(rule)
			if tc.branch {
				f.rows(taskStarted(taskA, "feat/a", settleT-day, "s1"), taskSeen(taskA, "s1", 1, settleT+100))
				f.step("s1", "", "m2", settleT+200, "feat/a", 1, "m")
				check := map[string]any{"event": "acceptance_checked", "task": taskA, "accepted": tc.accepted,
					"covered_from": settleT - day, "covered_to": tc.coveredTo, "at": tc.coveredTo}
				if tc.accepted {
					check["accepted_at"] = tc.acceptedAt
				}
				f.rows(check)
			}
			got := outcomesBy(settlementCLI(t, f, true))
			for _, key := range []string{"system_acceptance ", "rule_acceptance research"} {
				row := got[key]
				if row == nil {
					t.Fatalf("no %s outcome; have %v", key, fmt.Sprint(got))
				}
				if row["status"] != tc.wantStatus || row["accepted"] != tc.wantAccepted || row["missing_tasks"] != tc.wantMissing || row["tasks"] != float64(1) {
					t.Errorf("%s = %v, want %s accepted %v missing %v", key, row, tc.wantStatus, tc.wantAccepted, tc.wantMissing)
				}
			}
		})
	}
}

func TestSettleWritesAgainWhatOlderLogicSettled(t *testing.T) {
	f, c := ruleFixture(t)
	old := map[string]any{"event": "outcome_settled", "kind": "system_cost", "cluster": c, "status": statusMissing,
		"reason": "unknown task start", "holdout": false, "period": 1, "logic": 3, "at": settleT + week}
	f.rows(old)
	run, _ := f.settle(false, &fakeRunner{})
	if row := outcomesBy(run.rows)["system_cost "]; row["status"] != statusComplete || row["logic"] != settleLogic {
		t.Fatalf("older outcome was not settled again: %v", row)
	}
	rows, err := f.a.settleLedger()
	if err != nil {
		t.Fatal(err)
	}
	standing := 0
	for _, row := range rows {
		if row.Event == "outcome_settled" && row.Kind == "system_cost" && row.Cluster == c {
			standing++
			if row.extra.Status != statusComplete {
				t.Fatalf("the older row still stands: %s", row.raw)
			}
		}
	}
	if standing != 1 {
		t.Fatalf("%d rows stand for one outcome", standing)
	}
	if again, _ := f.settle(true, &fakeRunner{}); len(outcomesBy(again.rows)) != 0 {
		t.Fatalf("a current outcome was settled again: %v", again.rows)
	}
}

func TestSettleBorrowedBranchSightingsKeepContextCohortCost(t *testing.T) {
	for _, agent := range []string{"", "helper"} {
		for _, repo := range []string{"/r", "", "/another-repo"} {
			for _, compact := range []bool{false, true} {
				t.Run(fmt.Sprintf("agent=%s/context-repo=%s/compact=%v", agent, repo, compact), func(t *testing.T) {
					f := newSettleFixture(t)
					ctx := taskOfBranch("s1", "", "", "").id()
					c := clusterID("s1", 1, settleT+10)
					f.rows(segmentStarted("owner", 1, settleT-100), taskStarted(taskA, "feat/a", settleT-100, "owner"), taskSeen(taskA, "owner", 1, settleT-100),
						segmentStarted("s1", 1, settleT),
						map[string]any{"event": "task_started", "task": ctx, "kind": "context", "workspace": repo, "repo": repo, "base": "main", "session": "s1", "at": settleT + 10},
						taskSeen(ctx, "s1", 1, settleT+10))
					rule := eligible(c, "research", "prompt", true, settleT+20)
					rule["cohort"] = []string{ctx}
					f.rows(rule)
					trigger, continuation := settleT+30, settleT+40
					if compact {
						seen := taskSeen(ctx, "s1", 2, settleT+100)
						seen["step"] = "trigger"
						f.rows(segmentStarted("s1", 2, settleT+90), seen)
						trigger, continuation = settleT+98, settleT+110
					}
					f.step("s1", "", "main-transcript", settleT, "main", 0, "m")
					f.toolStep("s1", agent, "trigger-step", trigger, "feat/a", .5, "m", "trigger")
					f.step("s1", agent, "continuation", continuation, "feat/a", .5, "m")
					got := outcomesBy(settlementCLI(t, f, true))
					for _, key := range []string{"system_cost ", "rule_cost research"} {
						row := got[key]
						if row["cluster"] != c || row["status"] != statusComplete {
							t.Fatalf("%s = %v, want the borrower's complete outcome", key, row)
						}
						settleNear(t, key+" total", row["usd"], 1)
						settleNear(t, key+" context cohort", row["cohort_usd"], 1)
					}
				})
			}
		}
	}
}

func TestSettleContextAndOwnedBranchRevisitsKeepTheirCohorts(t *testing.T) {
	f := newSettleFixture(t)
	ctx := taskOfBranch("s1", "", "", "").id()
	c := clusterID("s1", 1, settleT+10)
	f.rows(segmentStarted("owner", 1, settleT-100), taskStarted(taskA, "feat/a", settleT-100, "owner"), taskSeen(taskA, "owner", 1, settleT-100),
		segmentStarted("s1", 1, settleT),
		map[string]any{"event": "task_started", "task": ctx, "kind": "context", "workspace": "/r", "repo": "/r", "base": "main", "session": "s1", "at": settleT + 10},
		taskSeen(ctx, "s1", 1, settleT+10))
	rule := eligible(c, "research", "prompt", true, settleT+20)
	rule["cohort"] = []string{ctx}
	owned := taskSeen(taskB, "s1", 1, settleT+100)
	owned["step"] = "owned-trigger"
	start := taskStarted(taskB, "feat/b", settleT+100, "s1")
	start["step"] = "owned-trigger"
	f.rows(rule, start, owned)
	f.step("s1", "", "context-first", settleT+30, "feat/a", .25, "m")
	f.toolStep("s1", "", "owned-first", settleT+98, "feat/b", .25, "m", "owned-trigger")
	f.step("s1", "", "context-revisit", settleT+200, "feat/a", .25, "m")
	f.step("s1", "", "owned-revisit", settleT+300, "feat/b", .25, "m")
	got := outcomesBy(settlementCLI(t, f, true))
	for _, key := range []string{"system_cost ", "rule_cost research"} {
		row := got[key]
		if row["cluster"] != c || row["status"] != statusComplete {
			t.Fatalf("%s = %v, want complete", key, row)
		}
		settleNear(t, key+" total", row["usd"], 1)
		settleNear(t, key+" context cohort", row["cohort_usd"], .5)
	}
}

func TestSettleBorrowedBranchCallBeforeOwnerRegistrationKeepsContextCost(t *testing.T) {
	for _, agent := range []string{"", "helper"} {
		t.Run("agent="+agent, func(t *testing.T) {
			f := newSettleFixture(t)
			ctx := taskOfBranch("s1", "", "", "").id()
			c := clusterID("s1", 1, settleT+10)
			f.rows(segmentStarted("s1", 1, settleT),
				map[string]any{"event": "task_started", "task": ctx, "kind": "context", "workspace": "/r", "repo": "/r", "base": "main", "session": "s1", "at": settleT + 10},
				taskSeen(ctx, "s1", 1, settleT+10))
			rule := eligible(c, "research", "prompt", true, settleT+20)
			rule["cohort"] = []string{ctx}
			f.rows(rule, segmentStarted("owner", 1, settleT+35), taskStarted(taskA, "feat/a", settleT+35, "owner"), taskSeen(taskA, "owner", 1, settleT+35))
			f.step("s1", "", "main-transcript", settleT, "main", 0, "m")
			f.toolStep("s1", agent, "borrowed-call", settleT+30, "feat/a", 1, "m", "borrowed-tool")
			var rows []map[string]any
			for _, row := range settlementCLI(t, f, true) {
				if row["cluster"] == c {
					rows = append(rows, row)
				}
			}
			got := outcomesBy(rows)
			for _, key := range []string{"system_cost ", "rule_cost research"} {
				row := got[key]
				if row["status"] != statusComplete {
					t.Fatalf("%s = %v, want complete", key, row)
				}
				settleNear(t, key+" total", row["usd"], 1)
				settleNear(t, key+" context cohort", row["cohort_usd"], 1)
				settleNear(t, key+" later tasks", row["later_tasks"], 0)
			}
		})
	}
}

func TestSettleCallBeforeOwnBranchRegistrationKeepsContextCohortUnknown(t *testing.T) {
	for _, agent := range []string{"", "helper"} {
		t.Run("agent="+agent, func(t *testing.T) {
			f := newSettleFixture(t)
			ctx := taskOfBranch("s1", "", "", "").id()
			c := clusterID("s1", 1, settleT+10)
			f.rows(segmentStarted("s1", 1, settleT),
				map[string]any{"event": "task_started", "task": ctx, "kind": "context", "workspace": "/r", "repo": "/r", "base": "main", "session": "s1", "at": settleT + 10},
				taskSeen(ctx, "s1", 1, settleT+10))
			rule := eligible(c, "research", "prompt", true, settleT+20)
			rule["cohort"] = []string{ctx}
			start := taskStarted(taskB, "feat/b", settleT+35, "s1")
			start["step"] = "owned-tool"
			seen := taskSeen(taskB, "s1", 1, settleT+35)
			seen["step"] = "owned-tool"
			f.rows(rule, start, seen)
			f.step("s1", "", "main-transcript", settleT, "main", 0, "m")
			f.toolStep("s1", agent, "before-registration", settleT+30, "feat/b", 1, "m", "earlier-tool")
			f.toolStep("s1", agent, "registered-call", settleT+34, "feat/b", 0, "m", "owned-tool")
			got := outcomesBy(settlementCLI(t, f, true))
			for _, key := range []string{"system_cost ", "rule_cost research"} {
				row := got[key]
				if row["status"] != statusComplete || row["cohort_usd"] != nil || row["later_tasks"] != nil {
					t.Fatalf("%s = %v, want known total with unknown cohort and later tasks", key, row)
				}
				settleNear(t, key+" total", row["usd"], 1)
			}
		})
	}
}

// Asking the host about a task's acceptance costs a call each time. An open
// task is asked again only after a wait that doubles with every check.
func TestSettleAsksTheHostAboutAnOpenTaskWithADoublingWait(t *testing.T) {
	f := newSettleFixture(t)
	c := clusterID("s1", 1, settleT+10)
	f.rows(segmentStarted("s1", 1, settleT), taskStarted(taskB, "feat/b", settleT+10, "s1"), taskSeen(taskB, "s1", 1, settleT+10),
		map[string]any{"event": "cluster_started", "cluster": c, "session": "s1", "segment": 1, "period": 1, "holdout": false,
			"tasks": []string{taskB}, "workspace": "/r", "at": settleT + 10},
		map[string]any{"event": "task_admitted", "cluster": c, "task": taskB, "group": "open", "at": settleT + 10})
	runner := &fakeRunner{}
	asked := func() int {
		n := 0
		for _, call := range runner.calls {
			if strings.HasPrefix(call, "gh ") {
				n++
			}
		}
		return n
	}
	f.clock = settleT + 100
	for _, step := range []struct {
		after time.Duration
		want  int
	}{{0, 1}, {10 * time.Minute, 1}, {6 * time.Minute, 2}, {20 * time.Minute, 2}, {11 * time.Minute, 3}, {59 * time.Minute, 3}, {2 * time.Minute, 4}} {
		f.clock += step.after.Seconds()
		f.settle(false, runner)
		if got := asked(); got != step.want {
			t.Fatalf("%v later the host was asked %d times, want %d", step.after, got, step.want)
		}
	}
	f.clock = settleT + 10 + week - 60
	before := asked()
	f.settle(false, runner)
	if got := asked(); got != before+1 {
		t.Fatalf("before the window's end the host was asked %d more times, want 1", got-before)
	}
	before = asked()
	f.clock += 120
	run, _ := f.settle(false, runner)
	checks := 0
	for _, row := range run.rows {
		if row["event"] == "acceptance_checked" && row["task"] == taskB {
			checks++
			if row["covered_to"] != f.clock {
				t.Fatalf("window-end acceptance coverage = %v, want %v", row["covered_to"], f.clock)
			}
		}
	}
	if checks != 1 {
		t.Fatalf("window-end acceptance checks = %d, want 1", checks)
	}
	if row := outcomesBy(run.rows)["system_acceptance "]; row["status"] != statusComplete || row["missing_tasks"] != 0 || row["tasks"] != 1 {
		t.Fatalf("window-end acceptance = %v, want complete with no missing tasks", row)
	}
	f.clock += 60
	f.settle(false, runner)
	if asked() != before+1 {
		t.Fatalf("at the window's end the host was asked %d more times; rows %v", asked()-before, run.rows)
	}
}

type failingAcceptanceRunner struct {
	fakeRunner
	ghCalls int
}

func (r *failingAcceptanceRunner) run(dir string, timeout time.Duration, name string, args ...string) ([]byte, int, error) {
	if name == "gh" && len(args) > 0 && args[0] == "api" {
		r.ghCalls++
		return nil, 1, nil
	}
	return r.fakeRunner.run(dir, timeout, name, args...)
}

func TestSettleBacksOffAfterFailedAcceptanceChecks(t *testing.T) {
	f := newSettleFixture(t)
	c := clusterID("s1", 1, settleT+10)
	f.rows(segmentStarted("s1", 1, settleT), taskStarted(taskB, "feat/b", settleT+10, "s1"), taskSeen(taskB, "s1", 1, settleT+10),
		map[string]any{"event": "cluster_started", "cluster": c, "session": "s1", "segment": 1, "period": 1, "holdout": false,
			"tasks": []string{taskB}, "workspace": "/r", "at": settleT + 10},
		map[string]any{"event": "task_admitted", "cluster": c, "task": taskB, "group": "open", "at": settleT + 10})
	runner := &failingAcceptanceRunner{}
	for _, step := range []struct {
		after time.Duration
		want  int
	}{{0, 1}, {10 * time.Minute, 1}, {16 * time.Minute, 2}} {
		f.clock = settleT + 100 + step.after.Seconds()
		run, _ := f.settle(false, runner)
		if runner.ghCalls != step.want {
			t.Fatalf("%v after the first failed check the host was asked %d times, want %d", step.after, runner.ghCalls, step.want)
		}
		for _, row := range run.rows {
			if row["event"] == "acceptance_checked" {
				t.Fatalf("failed check gained acceptance coverage: %v", row)
			}
		}
	}
	data, err := os.ReadFile(filepath.Join(f.a.state, "acceptance-checks.json"))
	if err != nil {
		t.Fatal(err)
	}
	var attempts map[string]struct {
		At    float64 `json:"at"`
		Tries int     `json:"tries"`
	}
	if err := json.Unmarshal(data, &attempts); err != nil {
		t.Fatal(err)
	}
	if got := attempts[taskB]; got.Tries != 2 || got.At != f.clock {
		t.Fatalf("persisted failed checks = %+v, want two tries last checked at %v", got, f.clock)
	}
}
