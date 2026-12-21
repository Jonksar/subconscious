package subconscious

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func settlementCLI(t *testing.T, f *settleFixture, dry bool) []map[string]any {
	t.Helper()
	f.flush()
	args := []string{"settle"}
	if dry {
		args = append(args, "--dry-run")
	}
	out := hookRun(t, f.a, args, nil)
	if !dry {
		data, err := os.ReadFile(filepath.Join(f.a.state, "ledger.jsonl"))
		if err != nil {
			t.Fatal(err)
		}
		out = string(data)
	}
	var rows []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		if line == "" {
			continue
		}
		var row map[string]any
		if err := json.Unmarshal([]byte(line), &row); err != nil {
			t.Fatal(err)
		}
		rows = append(rows, row)
	}
	return rows
}

func TestDashboardPricingPreservesSettledCostsWhenTranscriptExpires(t *testing.T) {
	f, c := ruleFixture(t)
	f.rows(map[string]any{"event": "outcome_settled", "kind": "system_cost", "cluster": c, "status": statusComplete,
		"holdout": false, "usd": 17, "spend_usd": nil, "logic": 4, "at": settleT + week})
	f.flush()
	f.files = nil
	if err := os.Remove(filepath.Join(f.root, "p", "s1.jsonl")); err != nil {
		t.Fatal(err)
	}
	for _, row := range settlementCLI(t, f, true) {
		if row["kind"] == "system_cost" && row["cluster"] == c {
			t.Fatalf("display-only pricing would replace prior cost: %v", row["status"])
		}
	}
}

func TestSettleDashboardPartialSpend(t *testing.T) {
	testAgentsDir(t)
	for _, tc := range []struct {
		name, phase     string
		research, calls []map[string]any
	}{
		{"unpriced judge", "judge", bill(3), []map[string]any{{}}},
		{"mixed research", "judge", append([]map[string]any{{}}, bill(3)...), bill(0)},
		{"mixed judge", "judge", bill(1), append(bill(2), map[string]any{})},
		{"mixed binding", "binding", bill(1), append([]map[string]any{{}}, bill(2)...)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newSettleFixture(t)
			c := clusterID("s1", 1, settleT+10)
			f.rows(segmentStarted("s1", 1, settleT), taskStarted(taskA, "feat/a", settleT+10, "s1"), taskSeen(taskA, "s1", 1, settleT+10),
				map[string]any{"event": "cluster_started", "cluster": c, "session": "s1", "segment": 1, "period": 1, "holdout": false,
					"tasks": []string{taskA}, "workspace": "/r", "at": settleT + 10},
				map[string]any{"event": "task_admitted", "cluster": c, "task": taskA, "group": "open", "at": settleT + 10},
				eligible(c, "research", "prompt", false, settleT+100),
				started("job", "research", "prompt", "", "", settleT+100),
				map[string]any{"event": "finished", "job": "job", "priced_calls": tc.research, "at": settleT + 110})
			utility := attempt(tc.phase, "job", "j", settleT+120, 0)
			utility[1]["priced_calls"] = tc.calls
			f.rows(utility...)
			f.step("s1", "", "main", settleT+101, "feat/a", 2, "m")
			row := outcomesBy(settlementCLI(t, f, false))["system_cost "]
			if row["status"] != statusComplete || row["spend_usd"] != nil {
				t.Fatalf("want complete outcome with unknown spend: %v", row)
			}
			got := dashboardJSON(t, f.a, "").Progress.On
			if got != (observedCosts{Count: 1, Total: 2, Background: 3, Unpriced: 1, MissingMainUSD: 2}) {
				t.Fatalf("enabled costs = %+v, want $2 main + $3 known background with missing prices", got)
			}
			settleNear(t, "known background", row["known_spend_usd"], 3)
		})
	}
}

func TestSettleIncompleteTranscriptsNeverPublishZero(t *testing.T) {
	for _, kind := range []string{"malformed", "missing-id", "untimed", "missing", "open-error", "read-error"} {
		t.Run(kind, func(t *testing.T) {
			f, _ := ruleFixture(t)
			f.flush()
			f.files = nil
			path := filepath.Join(f.root, "p", "s1.jsonl")
			switch kind {
			case "malformed":
				contractFile(t, path, `{"type":"assistant","message":{"id":"billed"},`+"\n")
			case "missing-id":
				contractFile(t, path, `{"type":"assistant","message":{"model":"m","usage":{"input_tokens":1000000}}}`+"\n")
			case "untimed":
				contractFile(t, path, `{"type":"assistant","message":{"id":"billed","model":"m","usage":{"input_tokens":1000000}}}`+"\n")
			case "open-error":
				if runtime.GOOS == "windows" || os.Geteuid() == 0 {
					t.Skip("requires file read permissions")
				}
				if err := os.Chmod(path, 0); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = os.Chmod(path, 0600) })
			case "missing", "read-error":
				if err := os.Remove(path); err != nil {
					t.Fatal(err)
				}
				if kind == "read-error" {
					if err := os.Mkdir(path, 0700); err != nil {
						t.Fatal(err)
					}
				}
			}
			got := outcomesBy(settlementCLI(t, f, false))
			for _, key := range []string{"system_cost ", "rule_cost research", "rule_cost other", "rule_cost third"} {
				row := got[key]
				if row["status"] != statusMissing || row["usd"] != nil || row["cohort_usd"] != nil || row["later_tasks"] != nil {
					t.Errorf("%s = %v", key, row)
				}
			}
		})
	}
}

func TestSettleAbandonedResearchHasUnknownSpend(t *testing.T) {
	f, _ := ruleFixture(t)
	f.rows(started("abandoned", "research", "prompt", "", "g-lost", settleT+200))
	got := outcomesBy(settlementCLI(t, f, true))
	if row := got["system_cost "]; row["spend_usd"] != nil {
		t.Fatalf("abandoned research was priced: %v", row)
	}
	if row := got["rule_cost research"]; row["operating_usd"] != nil {
		t.Fatalf("abandoned rule research was priced: %v", row)
	}
	settleNear(t, "unaffected operating cost", got["rule_cost third"]["operating_usd"], .07)
}

func TestSettleLiveResearchAndQueuedNotesWait(t *testing.T) {
	for _, pending := range []string{"research", "delivery"} {
		t.Run(pending, func(t *testing.T) {
			f, _ := ruleFixture(t)
			job := "still-running"
			f.rows(started(job, "research", "prompt", "", "g-live", settleT+200))
			if pending == "research" {
				if err := f.a.writeState(filepath.Join(f.a.state, "running", agentLock("s1", "research")), runningLock{PID: os.Getpid(), Job: job}); err != nil {
					t.Fatal(err)
				}
			} else {
				f.rows(map[string]any{"event": "finished", "job": job, "note": "awaiting delivery", "priced_calls": bill(.03), "at": settleT + 210})
				if err := f.a.writeState(filepath.Join(f.a.state, "notes", "s1", job+".json"), noteRecord{Job: job, Created: nowSeconds()}); err != nil {
					t.Fatal(err)
				}
			}
			rows := settlementCLI(t, f, false)
			got := outcomesBy(rows)
			for _, key := range []string{"system_cost ", "rule_cost research", "rule_cost other", "rule_cost third"} {
				if got[key] != nil {
					t.Errorf("%s settled while %s was pending: %v", key, pending, got[key])
				}
			}
			if got["system_acceptance "] == nil {
				t.Fatal("pending spend blocked acceptance")
			}
		})
	}
}

func TestSettleStaleResearchReservationDoesNotBlock(t *testing.T) {
	f, _ := ruleFixture(t)
	f.rows(started("abandoned", "research", "prompt", "", "g-lost", settleT+200))
	path := filepath.Join(f.a.state, "running", agentLock("s1", "research"))
	if err := f.a.writeState(path, runningLock{Job: "abandoned"}); err != nil {
		t.Fatal(err)
	}
	stale := time.Now().Add(-researchTimeout() - 121*time.Second)
	if err := os.Chtimes(path, stale, stale); err != nil {
		t.Fatal(err)
	}
	got := outcomesBy(settlementCLI(t, f, false))
	if row := got["system_cost "]; row == nil || row["spend_usd"] != nil {
		t.Fatalf("abandoned reservation was waiting or priced: %v", row)
	}
}

func TestSettleAcceptanceCountsByWindowEnd(t *testing.T) {
	for _, tc := range []struct {
		name string
		at   *float64
		want float64
	}{
		{"prior", floatPointer(settleT), 1},
		{"at-start", floatPointer(settleT + 10), 1},
		{"inside", floatPointer(settleT + day), 1},
		{"at-end", floatPointer(settleT + week + 10), 0},
		{"unknown-time", nil, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newSettleFixture(t)
			f.rows(segmentStarted("s1", 1, settleT), taskStarted(taskA, "feat/a", settleT+10, "s1"), taskSeen(taskA, "s1", 1, settleT+10))
			check := map[string]any{"event": "acceptance_checked", "task": taskA, "accepted": true, "covered_from": settleT + 10, "covered_to": settleT + 2*day, "at": settleT + 2*day}
			if tc.at != nil {
				check["accepted_at"] = *tc.at
			}
			f.rows(check)
			f.step("s1", "", "m1", settleT+20, "feat/a", 1, "m")
			row := outcomesBy(settlementCLI(t, f, true))["system_acceptance "]
			if row["accepted"] != tc.want {
				t.Fatalf("acceptance = %v", row)
			}
			if tc.at == nil && row["missing_tasks"] != float64(1) {
				t.Fatalf("unknown acceptance time was treated as observed: %v", row)
			}
		})
	}
}

func floatPointer(value float64) *float64 { return &value }

func TestSettleAcceptedTaskStatePersists(t *testing.T) {
	f := newSettleFixture(t)
	f.rows(segmentStarted("s1", 1, settleT), taskStarted(taskA, "feat/a", settleT+10, "s1"), taskSeen(taskA, "s1", 1, settleT+10),
		map[string]any{"event": "acceptance_checked", "task": taskA, "accepted": true, "accepted_at": settleT + day, "covered_from": settleT + 10, "covered_to": settleT + 2*day, "at": settleT + 2*day})
	f.step("s1", "", "m1", settleT+20, "feat/a", 1, "m")
	if err := f.a.writeState(f.a.taskPath(taskA), taskState{Key: "/r\x00feat/a", Kind: "branch", FirstSeen: settleT + 10}); err != nil {
		t.Fatal(err)
	}
	settlementCLI(t, f, false)
	var state taskState
	if err := readJSON(f.a.taskPath(taskA), &state); err != nil || !state.Accepted || state.Key != "/r\x00feat/a" {
		t.Fatalf("accepted task state = %+v, %v", state, err)
	}
}

func TestSettleLearningSwitchUsesLedgerOrder(t *testing.T) {
	for _, after := range []bool{false, true} {
		t.Run(fmt.Sprintf("switch-after-creation-%t", after), func(t *testing.T) {
			f := newSettleFixture(t)
			at := settleT + 10
			c := clusterID("s1", 1, at)
			f.rows(segmentStarted("s1", 1, settleT), taskStarted(taskA, "feat/a", at, "s1"))
			switchRow := map[string]any{"event": "learning_switched", "on": true, "at": at}
			if !after {
				f.rows(switchRow)
			}
			f.rows(taskSeen(taskA, "s1", 1, at), map[string]any{"event": "cluster_started", "cluster": c, "session": "s1", "learning": true, "at": at})
			if after {
				f.rows(switchRow)
			}
			f.step("s1", "", "m1", at+10, "feat/a", 1, "m")
			row := outcomesBy(settlementCLI(t, f, true))["system_cost "]
			wantStatus, wantUSD := statusComplete, 1.0
			if after {
				wantStatus, wantUSD = statusCensored, 0
			}
			if row["status"] != wantStatus || row["usd"] != wantUSD {
				t.Fatalf("system cost = %v", row)
			}
		})
	}
}

func TestSettleIdleFollowupCannotJudgeAfterSessionResumes(t *testing.T) {
	for _, learning := range []string{"on", "off"} {
		t.Run(learning, func(t *testing.T) {
			testAgentsDir(t)
			t.Setenv("SUBCONSCIOUS", "0")
			t.Setenv("SUBCONSCIOUS_WITHHOLD", "")
			t.Setenv("SUBCONSCIOUS_LEARNING", "")
			t.Setenv("SUBCONSCIOUS_FOLLOWUP", "1")
			f, _ := ruleFixtureWith(t, false)
			f.rows(map[string]any{"event": "delivered", "job": "j1", "agent": "research", "at": settleT + 130})
			if err := f.a.writeFollowups("s1", []followup{{Job: "j1", Agent: "research", Delivered: settleT + 130, TurnsLeft: 1}}); err != nil {
				t.Fatal(err)
			}
			if err := f.a.writeSession("s1", sessionState{LastStep: settleT + week + 50}); err != nil {
				t.Fatal(err)
			}

			if learning == "off" {
				t.Setenv("SUBCONSCIOUS_LEARNING", "0")
			}
			got := outcomesBy(settlementCLI(t, f, false))
			if got["system_cost "] == nil {
				t.Fatalf("idle follow-up held settlement: %v", got)
			}
			if learning == "on" {
				settleNear(t, "settled spend", got["system_cost "]["spend_usd"], .37)
			} else if got["system_cost "]["spend_usd"] != nil {
				t.Fatalf("paused learning spend was treated as known: %v", got["system_cost "])
			}
			if pending, err := f.a.readFollowups("s1"); err != nil || len(pending) != 1 || pending[0].Job != "j1" {
				t.Fatalf("settlement changed the queue: %+v, %v", pending, err)
			}
			t.Setenv("SUBCONSCIOUS_LEARNING", "")
			t.Setenv("SUBCONSCIOUS", "")
			hookRun(t, f.a, []string{"hook", "session"}, map[string]any{"session_id": "s1", "source": "resume"})
			subagent := hookTestEvent("s1")
			subagent["agent_id"] = "child"
			hookRun(t, f.a, []string{"hook", "tool"}, subagent)
			hookRun(t, f.a, []string{"hook", "prompt"}, map[string]any{"session_id": "s1", "prompt": "/clear"})
			f.step("s1", "", "resumed", f.clock-60, "feat/a", 0, "m")
			f.flush()
			var launched []string
			f.a.spawnFollowup = func(dir string) (int, error) {
				launched = append(launched, dir)
				return os.Getpid(), nil
			}
			for range 10 {
				hookRun(t, f.a, []string{"hook", "tool"}, hookTestEvent("s1"))
			}
			for _, dir := range launched {
				hookRun(t, f.a, []string{"followup", dir}, nil)
			}
			if pending, err := f.a.readFollowups("s1"); err != nil || len(pending) != 0 {
				t.Fatalf("settled follow-up survived resumption: %+v, %v", pending, err)
			}
			if _, err := os.Stat(filepath.Join(f.a.state, "runs", "j1", "followup.json")); !os.IsNotExist(err) {
				t.Fatalf("settled follow-up launched after resumption: %v", err)
			}
			for _, row := range hookEvents(t, f.a.state, "utility_attempt_started") {
				if row["phase"] == "judge" {
					t.Fatalf("settled follow-up incurred late spend: %v", row)
				}
			}
			if rows := hookEvents(t, f.a.state, "followup_expired"); len(rows) != 1 || rows[0]["job"] != "j1" || rows[0]["session"] != "s1" {
				t.Fatalf("resumed follow-up expiry = %v", rows)
			}
		})
	}
}

func TestSettleUnknownSessionActivityKeepsFollowupPending(t *testing.T) {
	t.Setenv("SUBCONSCIOUS_LEARNING", "")
	t.Setenv("SUBCONSCIOUS_WITHHOLD", "")
	for _, state := range []string{"missing", "unreadable", "recent legacy"} {
		t.Run(state, func(t *testing.T) {
			f, _ := ruleFixtureWith(t, false)
			f.rows(map[string]any{"event": "delivered", "job": "j1", "agent": "research", "at": settleT + 130})
			if err := f.a.writeFollowups("s1", []followup{{Job: "j1", Agent: "research", Delivered: settleT + 130}}); err != nil {
				t.Fatal(err)
			}
			if state == "unreadable" {
				contractFile(t, f.a.sessionPath("s1"), "{")
			} else if state == "recent legacy" {
				if err := f.a.writeSession("s1", sessionState{}); err != nil {
					t.Fatal(err)
				}
				recent := time.Unix(int64(f.clock-60), 0)
				if err := os.Chtimes(f.a.sessionPath("s1"), recent, recent); err != nil {
					t.Fatal(err)
				}
			}
			for _, dry := range []bool{true, false} {
				if got := outcomesBy(settlementCLI(t, f, dry)); got["system_cost "] != nil || got["rule_cost research"] != nil {
					t.Fatalf("unknown activity permitted settlement: %v", got)
				}
			}
		})
	}
}

func TestSettleAfterCleanupExpiresAbandonedFollowup(t *testing.T) {
	f, _ := ruleFixtureWith(t, false)
	f.rows(map[string]any{"event": "delivered", "job": "j1", "agent": "research", "at": settleT + 130})
	if err := f.a.writeFollowups("s1", []followup{{Job: "j1", Agent: "research", Delivered: settleT + 130, TurnsLeft: 9}}); err != nil {
		t.Fatal(err)
	}
	if err := f.a.writeSession("s1", sessionState{LastStep: settleT + 140}); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-runTTL - time.Hour)
	if err := os.Chtimes(f.a.sessionPath("s1"), old, old); err != nil {
		t.Fatal(err)
	}
	lock := filepath.Join(f.a.state, "running", followupLock("s1", "research"))
	run := filepath.Join(f.a.state, "runs", "j1")
	work := followupWork{followup: followup{Job: "j1", Agent: "research"}, Session: "s1"}
	if err := f.a.writeState(filepath.Join(run, "followup.json"), work); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(run, old, old); err != nil {
		t.Fatal(err)
	}
	if err := f.a.writeState(lock, runningLock{PID: os.Getpid(), Job: "j1"}); err != nil {
		t.Fatal(err)
	}
	f.flush()
	delete(f.files, filepath.Join(f.a.state, "ledger.jsonl"))
	worker := []string{"worker", filepath.Join(f.a.state, "runs", "cleanup")}
	hookRun(t, f.a, worker, nil)
	if _, err := os.Stat(f.a.sessionPath("s1")); err != nil || len(hookEvents(t, f.a.state, "followup_expired")) != 0 {
		t.Fatalf("cleanup expired a running follow-up: %v", err)
	}
	if _, err := os.Stat(run); err != nil {
		t.Fatalf("cleanup removed a running follow-up directory: %v", err)
	}
	if err := os.Chtimes(lock, old, old); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		hookRun(t, f.a, worker, nil)
	}
	if rows := hookEvents(t, f.a.state, "followup_expired"); len(rows) != 1 || rows[0]["job"] != "j1" {
		t.Fatalf("expected one expiry before cleanup: %v", rows)
	}
	for _, path := range []string{lock, run, f.a.sessionPath("s1")} {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatalf("abandoned follow-up kept %s: %v", path, err)
		}
	}
	if queue, err := f.a.readFollowups("s1"); err != nil || len(queue) != 0 {
		t.Fatalf("abandoned queue: %v, %v", queue, err)
	}
	got := outcomesBy(settlementCLI(t, f, false))
	settleNear(t, "settled spend", got["system_cost "]["spend_usd"], .37)
}

func TestSettleLegacySessionActivityExpiresBeforeResume(t *testing.T) {
	t.Setenv("SUBCONSCIOUS_LEARNING", "")
	t.Setenv("SUBCONSCIOUS_WITHHOLD", "")
	f, _ := ruleFixtureWith(t, false)
	f.rows(map[string]any{"event": "delivered", "job": "j1", "agent": "research", "at": settleT + 130})
	if err := f.a.writeFollowups("s1", []followup{{Job: "j1", Agent: "research", Delivered: settleT + 130, TurnsLeft: 1}}); err != nil {
		t.Fatal(err)
	}
	if err := f.a.writeSession("s1", sessionState{}); err != nil {
		t.Fatal(err)
	}
	prior := time.Unix(int64(f.clock-90000), 0)
	if err := os.Chtimes(f.a.sessionPath("s1"), prior, prior); err != nil {
		t.Fatal(err)
	}
	got := outcomesBy(settlementCLI(t, f, false))
	settleNear(t, "legacy quiet spend", got["system_cost "]["spend_usd"], .37)
	if pending, err := f.a.readFollowups("s1"); err != nil || len(pending) != 1 || pending[0].Job != "j1" {
		t.Fatalf("settlement changed legacy queue: %+v, %v", pending, err)
	}
	hookRun(t, f.a, []string{"hook", "tool"}, hookTestEvent("s1"))
	if rows := hookEvents(t, f.a.state, "followup_expired"); len(rows) != 1 || rows[0]["job"] != "j1" || rows[0]["session"] != "s1" {
		t.Fatalf("legacy expiry = %v", rows)
	}
	if pending, err := f.a.readFollowups("s1"); err != nil || len(pending) != 0 {
		t.Fatalf("legacy queue revived: %+v, %v", pending, err)
	}
	if _, err := os.Stat(filepath.Join(f.a.state, "runs", "j1", "followup.json")); !os.IsNotExist(err) {
		t.Fatalf("legacy stale follow-up launched: %v", err)
	}
}

func TestSettleQuietFollowupCannotIncurManualReviewSpend(t *testing.T) {
	for _, mode := range []string{"readable", "queue error", "state error", "pending expiry"} {
		t.Run(mode, func(t *testing.T) {
			if mode == "pending expiry" && (runtime.GOOS == "windows" || os.Geteuid() == 0) {
				t.Skip("requires file write permissions")
			}
			f := newSettleFixture(t)
			checkinJudge(t, `{"verdict":"used","evidence":"Applied the finding.","reason":"used"}`)
			f.clock = nowSeconds()
			opened, delivered := f.clock-8*day, f.clock-90000
			transcript := filepath.Join(t.TempDir(), "review.jsonl")
			checkinTranscript(t, transcript, time.Unix(int64(delivered+1), 0), "one", "Applied the finding.")
			f.rows(segmentStarted("session", 1, opened), taskStarted(taskA, "feat/a", opened+10, "session"), taskSeen(taskA, "session", 1, opened+10),
				map[string]any{"event": "started", "job": "job", "session": "session", "agent": "research", "stimulus": "prompt", "transcript": transcript, "at": opened + 100},
				map[string]any{"event": "finished", "job": "job", "note": "A finding", "priced_calls": bill(.10), "at": opened + 110},
				map[string]any{"event": "delivered", "job": "job", "session": "session", "agent": "research", "at": delivered})
			f.step("session", "", "main", opened+20, "feat/a", 1, "m")
			if err := f.a.writeSession("session", sessionState{LastStep: delivered}); err != nil {
				t.Fatal(err)
			}
			if err := f.a.writeFollowups("session", []followup{{Job: "job", Agent: "research", Delivered: delivered, TurnsLeft: 1}}); err != nil {
				t.Fatal(err)
			}
			got := outcomesBy(settlementCLI(t, f, false))
			settleNear(t, "settled spend before manual review", got["system_cost "]["spend_usd"], .10)
			if rows := hookEvents(t, f.a.state, "followup_expired"); len(rows) != 0 {
				t.Fatalf("settlement expired the note: %v", rows)
			}
			if mode != "readable" {
				ledger := filepath.Join(f.a.state, "ledger.jsonl")
				switch mode {
				case "queue error":
					contractFile(t, filepath.Join(f.a.state, "followups", "session.json"), "{")
				case "state error":
					contractFile(t, f.a.sessionPath("session"), "{")
				case "pending expiry":
					if err := os.Chmod(ledger, 0400); err != nil {
						t.Fatal(err)
					}
					t.Cleanup(func() { _ = os.Chmod(ledger, 0600) })
				}
				var stdout, stderr bytes.Buffer
				if code := f.a.run([]string{"review"}, strings.NewReader(""), &stdout, &stderr); code == 0 {
					t.Fatalf("unreadable expiry state allowed review: %s", &stdout)
				}
				if rows := hookEvents(t, f.a.state, "utility_attempt_started"); len(rows) != 0 {
					t.Fatalf("failed expiry incurred spend: %v", rows)
				}
				if err := os.Chmod(ledger, 0600); err != nil {
					t.Fatal(err)
				}
				if mode == "queue error" {
					if err := f.a.writeFollowups("session", []followup{{Job: "job", Agent: "research", Delivered: delivered, TurnsLeft: 1}}); err != nil {
						t.Fatal(err)
					}
				} else if mode == "state error" {
					if err := f.a.writeSession("session", sessionState{LastStep: delivered}); err != nil {
						t.Fatal(err)
					}
				}
			}
			if output := hookRun(t, f.a, []string{"review"}, nil); output != "" {
				t.Fatalf("settled note was manually judged: %q", output)
			}
			if rows := hookEvents(t, f.a.state, "followup_expired"); len(rows) != 1 || rows[0]["job"] != "job" {
				t.Fatalf("manual review did not expire the queued note: %v", rows)
			}
			for _, event := range []string{"reviewed", "utility_attempt_started"} {
				if rows := hookEvents(t, f.a.state, event); len(rows) != 0 {
					t.Fatalf("settled note produced %s: %v", event, rows)
				}
			}
			if pending, err := f.a.readFollowups("session"); err != nil || len(pending) != 0 {
				t.Fatalf("manual expiry left queued work: %+v, %v", pending, err)
			}
		})
	}
}

func TestSettleLiveFollowupKeepsIdleQueueUntilRetryFinishes(t *testing.T) {
	t.Setenv("SUBCONSCIOUS_LEARNING", "")
	t.Setenv("SUBCONSCIOUS_WITHHOLD", "")
	t.Setenv("SUBCONSCIOUS_FOLLOWUP", "3")
	f, _ := ruleFixtureWith(t, false)
	f.rows(map[string]any{"event": "delivered", "job": "j1", "agent": "research", "at": settleT + 130},
		map[string]any{"event": "delivered", "job": "j2", "agent": "research", "at": settleT + 180})
	work := followupWork{followup{Job: "j1", Agent: "research", Delivered: settleT + 130}, "s1"}
	if err := f.a.writeFollowups("s1", []followup{work.followup, {Job: "j2", Agent: "research", Delivered: settleT + 180}}); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(f.a.state, "runs", "j1")
	if err := f.a.writeState(filepath.Join(dir, "followup.json"), work); err != nil {
		t.Fatal(err)
	}
	if err := f.a.writeState(filepath.Join(f.a.state, "running", followupLock("s1", "research")), runningLock{PID: os.Getpid(), Job: "j1"}); err != nil {
		t.Fatal(err)
	}
	if err := f.a.writeSession("s1", sessionState{LastStep: settleT + week + 50}); err != nil {
		t.Fatal(err)
	}
	got := outcomesBy(settlementCLI(t, f, false))
	if got["system_cost "] != nil || got["rule_cost research"] != nil {
		t.Fatalf("live follow-up settled before it could judge: %v", got)
	}
	if pending, err := f.a.readFollowups("s1"); err != nil || len(pending) != 2 || pending[0] != work.followup {
		t.Fatalf("settlement changed the live queue: %+v, %v", pending, err)
	}
	hookRun(t, f.a, []string{"followup", dir}, nil)
	if pending, err := f.a.readFollowups("s1"); err != nil || len(pending) != 2 || pending[0].Job != "j1" || pending[0].Tries != 1 || pending[0].TurnsLeft != 3 {
		t.Fatalf("live follow-up did not retry: %+v, %v", pending, err)
	}
	got = outcomesBy(settlementCLI(t, f, false))
	settleNear(t, "spend after idle retry", got["system_cost "]["spend_usd"], .37)
	if pending, err := f.a.readFollowups("s1"); err != nil || len(pending) != 2 {
		t.Fatalf("settlement changed the retry queue: %+v, %v", pending, err)
	}
}

func TestSettleRetainsLegacyPIDOnlyFollowup(t *testing.T) {
	t.Setenv("SUBCONSCIOUS_LEARNING", "")
	t.Setenv("SUBCONSCIOUS_WITHHOLD", "")
	f, _ := ruleFixtureWith(t, false)
	f.rows(map[string]any{"event": "delivered", "job": "j1", "agent": "research", "at": settleT + 130})
	a := f.a
	slot := filepath.Join(a.state, "running", followupLock("s1", "research"))
	contractFile(t, slot, fmt.Sprint(os.Getpid()))
	run := filepath.Join(a.state, "runs", "j1")
	contractFile(t, filepath.Join(run, "followup.json"), `{"job":"j1","agent":"research","session":"s1"}`)
	other := filepath.Join(a.state, "runs", "other")
	contractFile(t, filepath.Join(other, "followup.json"), `{"job":"other","agent":"specialist","session":"s1"}`)
	contractFile(t, a.sessionPath("s1"), `{"last_step":1}`)
	old := time.Now().Add(-runTTL - time.Hour)
	for _, path := range []string{run, other, a.sessionPath("s1")} {
		if err := os.Chtimes(path, old, old); err != nil {
			t.Fatal(err)
		}
	}
	cleanup := []string{"worker", filepath.Join(a.state, "runs", "cleanup")}
	hookRun(t, a, cleanup, nil)
	if _, err := os.Stat(run); err != nil {
		t.Fatalf("cleanup lost legacy follow-up work: %v", err)
	}
	if _, err := os.Stat(other); !os.IsNotExist(err) {
		t.Fatalf("legacy slot kept another agent's run: %v", err)
	}
	if got := outcomesBy(settlementCLI(t, f, false)); got["system_cost "] != nil || got["rule_cost research"] != nil {
		t.Fatalf("settled with a legacy follow-up running: %v", got)
	}
	if err := os.Chtimes(slot, old, old); err != nil {
		t.Fatal(err)
	}
	hookRun(t, a, cleanup, nil)
	if _, err := os.Stat(run); !os.IsNotExist(err) {
		t.Fatalf("cleanup retained the run after the legacy slot aged out: %v", err)
	}
	got := outcomesBy(settlementCLI(t, f, false))
	settleNear(t, "spend after legacy slot aged out", got["system_cost "]["spend_usd"], .37)
}

func TestSettleWaitsForFollowupAfterBlockedRetry(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("requires a shell fixture")
	}
	t.Setenv("SUBCONSCIOUS_LEARNING", "")
	t.Setenv("SUBCONSCIOUS_WITHHOLD", "")
	t.Setenv("SUBCONSCIOUS_FOLLOWUP", "2")
	for _, tc := range []struct {
		name                string
		tries               int
		ownQueue, replayOwn bool
	}{
		{"first failure with unrelated publication", 0, false, false},
		{"first failure with unwritable queue", 0, true, false},
		{"first failure with pending queue snapshot", 0, true, true},
		{"final failure with unrelated publication", 1, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.ownQueue && os.Geteuid() == 0 {
				t.Skip("requires file write permissions")
			}
			workerEnv(t)
			f, _ := ruleFixtureWith(t, false)
			a := f.a
			const delivered = settleT + 130
			f.rows(map[string]any{"event": "delivered", "job": "j1", "agent": "research", "at": delivered})
			transcript := filepath.Join(t.TempDir(), "judge.jsonl")
			for i := range 3 {
				checkinTranscript(t, transcript, time.Unix(int64(delivered)+int64(i)+1, 0), fmt.Sprint(i), "Continued work.")
			}
			run := filepath.Join(a.state, "runs", "j1")
			work := followupWork{followup{Job: "j1", Agent: "research", Delivered: delivered, Tries: tc.tries}, "s1"}
			for name, value := range map[string]any{"job.json": job{TranscriptPath: &transcript}, "followup.json": work} {
				if err := a.writeState(filepath.Join(run, name), value); err != nil {
					t.Fatal(err)
				}
			}
			if err := a.writeFollowups("s1", []followup{work.followup}); err != nil {
				t.Fatal(err)
			}
			slot := filepath.Join(a.state, "running", followupLock("s1", "research"))
			if err := a.writeState(slot, runningLock{PID: os.Getpid(), Job: "j1"}); err != nil {
				t.Fatal(err)
			}
			if err := a.writeSession("s1", sessionState{LastStep: f.clock - 60}); err != nil {
				t.Fatal(err)
			}
			old := time.Now().Add(-runTTL - time.Hour)
			if err := os.Chtimes(a.sessionPath("s1"), old, old); err != nil {
				t.Fatal(err)
			}
			queueDir := filepath.Join(a.state, "followups")
			blocked := filepath.Join(queueDir, "other.json")
			if tc.ownQueue {
				t.Cleanup(func() { _ = os.Chmod(queueDir, 0700) })
			} else {
				if err := os.Mkdir(blocked, 0700); err != nil {
					t.Fatal(err)
				}
			}
			t.Setenv("FOLLOWUP_TEST_STATE", a.state)
			t.Setenv("FOLLOWUP_TEST_OWN_QUEUE", fmt.Sprint(tc.ownQueue))
			t.Setenv("FOLLOWUP_TEST_REPLAY_OWN", fmt.Sprint(tc.replayOwn))
			t.Setenv("SUBCONSCIOUS_CODEX_BIN", workerScript(t, `set -eu
cd "$FOLLOWUP_TEST_STATE"
if [ "$FOLLOWUP_TEST_OWN_QUEUE" = true ]; then
  if [ "$FOLLOWUP_TEST_REPLAY_OWN" = true ]; then
    printf '{"offset":%s,"rows":[{"event":"followup_expired","job":"idle","session":"s1"}],"states":[{"path":"followups/s1.json","value":%s}]}\n' "$(wc -c < ledger.jsonl)" "$(cat followups/s1.json)" > contract-pending.json
  fi
  chmod 0500 followups
else
  printf '{"offset":%s,"rows":[{"event":"followup_expired","job":"idle","session":"other"}],"states":[{"path":"followups/other.json","value":null}]}\n' "$(wc -c < ledger.jsonl)" > contract-pending.json
fi
exit 7`))
			var stderr bytes.Buffer
			args := []string{"followup", run}
			if code := a.run(args, nil, &bytes.Buffer{}, &stderr); code != 1 || !strings.Contains(stderr.String(), "followups") {
				t.Fatalf("expected blocked publication at worker exit, got %d: %s", code, &stderr)
			}
			if pending, err := a.readFollowups("s1"); err != nil || len(pending) != 1 || pending[0].Job != "j1" || pending[0].Tries != tc.tries {
				t.Fatalf("blocked retry lost its queued work: %v, %v", pending, err)
			}
			hookRun(t, a, []string{"worker", filepath.Join(a.state, "runs", "cleanup")}, nil)
			if _, err := os.Stat(a.sessionPath("s1")); err != nil {
				t.Fatalf("cleanup lost activity after a blocked retry: %v", err)
			}
			if tc.ownQueue {
				if err := os.Chmod(queueDir, 0700); err != nil {
					t.Fatal(err)
				}
			} else {
				if err := os.Remove(blocked); err != nil {
					t.Fatal(err)
				}
			}
			if got := outcomesBy(settlementCLI(t, f, false)); got["system_cost "] != nil || got["rule_cost research"] != nil {
				t.Fatalf("settled before the retained follow-up finished: %v", got)
			}
			t.Setenv("SUBCONSCIOUS_CODEX_BIN", workerScript(t, "exit 7"))
			wantJudges := 1
			var launches int
			spawn := func(string) (int, error) { return os.Getpid(), nil }
			a.spawn, a.spawnPeriod = spawn, spawn
			a.spawnFollowup = func(string) (int, error) {
				launches++
				return os.Getpid(), nil
			}
			if tc.tries == 0 {
				if pending, err := a.readFollowups("s1"); err != nil || len(pending) != 1 || pending[0].Tries != 1 || pending[0].TurnsLeft != 2 {
					t.Fatalf("recovery lost the delayed retry: %v, %v", pending, err)
				}
				hookRun(t, a, []string{"hook", "tool"}, hookTestEvent("s1"))
				if launches != 0 {
					t.Fatal("retry launched before the configured turn delay")
				}
				hookRun(t, a, []string{"hook", "tool"}, hookTestEvent("s1"))
				if launches != 1 {
					t.Fatalf("expected one delayed retry, got %d launches", launches)
				}
				wantJudges = 2
			} else {
				if err := a.writeState(slot, runningLock{PID: os.Getpid(), Job: "j1"}); err != nil {
					t.Fatal(err)
				}
			}
			hookRun(t, a, args, nil)
			if tc.tries == 1 {
				hookRun(t, a, []string{"hook", "tool"}, hookTestEvent("s1"))
				if pending, err := a.readFollowups("s1"); err != nil || len(pending) != 1 || pending[0].Job != "j1" || launches != 0 {
					t.Fatalf("orphaned claim was dropped or relaunched: %v, %v, %d launches", pending, err, launches)
				}
				if got := outcomesBy(settlementCLI(t, f, false)); got["system_cost "] != nil || got["rule_cost research"] != nil {
					t.Fatalf("orphaned claim did not hold settlement: %v", got)
				}
				f.clock += followupIdle.Seconds() + 60
				for range 2 {
					hookRun(t, a, []string{"hook", "prompt"}, hookTestEvent("s1"))
				}
				var expired int
				for _, row := range hookEvents(t, a.state, "followup_expired") {
					if row["job"] == "j1" {
						expired++
					}
				}
				if expired != 1 {
					t.Fatalf("orphaned claim expired %d times, want one", expired)
				}
			}
			var judges int
			for _, row := range hookEvents(t, a.state, "utility_attempt_started") {
				if row["phase"] == "judge" && row["job"] == "j1" {
					judges++
				}
			}
			if judges != wantJudges {
				t.Fatalf("blocked disposition triggered %d judge calls, want %d", judges, wantJudges)
			}
			if pending, err := a.readFollowups("s1"); err != nil || len(pending) != 0 {
				t.Fatalf("paid attempt remained queued after recovery: %v, %v", pending, err)
			}
		})
	}
}

func TestSettlePublicationIncludesInterveningSpend(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("requires shell command fixtures")
	}
	t.Setenv("SUBCONSCIOUS_LEARNING", "")
	t.Setenv("SUBCONSCIOUS_WITHHOLD", "")
	for _, change := range []string{"finished", "queued", "resumed", "transcript removed"} {
		t.Run(change, func(t *testing.T) {
			f, _ := ruleFixture(t)
			if change == "resumed" {
				f, _ = ruleFixtureWith(t, false)
				f.rows(map[string]any{"event": "delivered", "job": "j1", "agent": "research", "at": settleT + 130})
				if err := f.a.writeFollowups("s1", []followup{{Job: "j1", Agent: "research", Delivered: settleT + 130, TurnsLeft: 3}}); err != nil {
					t.Fatal(err)
				}
				if err := f.a.writeSession("s1", sessionState{LastStep: settleT + week + 50}); err != nil {
					t.Fatal(err)
				}
			}
			ledger := filepath.Join(f.a.state, "ledger.jsonl")
			data, err := os.ReadFile(ledger)
			if err != nil {
				t.Fatal(err)
			}
			repoJSON, _ := json.Marshal(t.TempDir())
			data = bytes.ReplaceAll(data, []byte(`"repo":"/r"`), append([]byte(`"repo":`), repoJSON...))
			if err := os.WriteFile(ledger, data, 0600); err != nil {
				t.Fatal(err)
			}
			bin := t.TempDir()
			contractFile(t, filepath.Join(bin, "git"), "#!/bin/sh\nprintf 'git@github.com:o/r.git\\n'\n")
			late := map[string]any{"event": "started", "job": "late", "session": "s1", "agent": "research", "stimulus": "prompt", "at": settleT + 200}
			startJSON, _ := json.Marshal(late)
			finishJSON, _ := json.Marshal(map[string]any{"event": "finished", "job": "late", "note": "late note", "priced_calls": bill(.25), "at": settleT + 210})
			script := "#!/bin/sh\nif [ ! -f \"$RACE_LEDGER.once\" ]; then\n touch \"$RACE_LEDGER.once\"\n printf '%s\\n' '" + string(startJSON) + "' '" + string(finishJSON) + "' >> \"$RACE_LEDGER\"\n"
			if change == "queued" {
				noteJSON, _ := json.Marshal(noteRecord{Job: "late", Created: nowSeconds()})
				script += " mkdir -p \"$RACE_NOTES\"\n printf '%s\\n' '" + string(noteJSON) + "' > \"$RACE_NOTES/late.json\"\n"
			}
			if change == "resumed" {
				stateJSON, _ := json.Marshal(sessionState{LastStep: f.clock - 60})
				script += " printf '%s\\n' '" + string(stateJSON) + "' > \"$RACE_SESSION\"\n"
			}
			if change == "transcript removed" {
				script += " rm \"$RACE_TRANSCRIPT\"\n"
			}
			script += "fi\nprintf '[]\\n'\n"
			contractFile(t, filepath.Join(bin, "gh"), script)
			for _, name := range []string{"git", "gh"} {
				if err := os.Chmod(filepath.Join(bin, name), 0700); err != nil {
					t.Fatal(err)
				}
			}
			t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
			t.Setenv("RACE_LEDGER", filepath.Join(f.a.state, "ledger.jsonl"))
			t.Setenv("RACE_NOTES", filepath.Join(f.a.state, "notes", "s1"))
			t.Setenv("RACE_TRANSCRIPT", filepath.Join(f.root, "p", "s1.jsonl"))
			t.Setenv("RACE_SESSION", f.a.sessionPath("s1"))
			got := outcomesBy(settlementCLI(t, f, false))
			if change == "queued" || change == "resumed" {
				if got["system_cost "] != nil || got["rule_cost research"] != nil {
					t.Fatalf("settled with intervening queued note: %v", got)
				}
				if change == "resumed" {
					if pending, err := f.a.readFollowups("s1"); err != nil || len(pending) != 1 || pending[0].Job != "j1" {
						t.Fatalf("resumed follow-up was discarded: %+v, %v", pending, err)
					}
				}
			} else {
				settleNear(t, "system spend", got["system_cost "]["spend_usd"], .64)
				settleNear(t, "rule operating spend", got["rule_cost research"]["operating_usd"], .47)
				if change == "transcript removed" {
					if got["system_cost "]["status"] != statusComplete {
						t.Fatalf("publication reread the unavailable transcript: %v", got["system_cost "])
					}
					settleNear(t, "initial transcript cost", got["system_cost "]["usd"], 4)
				}
			}
		})
	}
}
