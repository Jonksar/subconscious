package subconscious

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
)

type settlementMetadataRunner struct {
	metadata string
	missing  bool
	base     string
	ancestor bool
}

func (r settlementMetadataRunner) run(_ string, _ time.Duration, name string, args ...string) ([]byte, int, error) {
	call := strings.Join(args, " ")
	if name == "gh" {
		if r.missing {
			return nil, -1, errors.New("metadata unavailable")
		}
		if r.base != "" && !strings.Contains(call, "--base "+r.base+" ") {
			return []byte(r.metadata), 0, nil
		}
		if r.base != "" {
			return []byte("[]"), 0, nil
		}
		if strings.Contains(call, "--state merged") && strings.Contains(r.metadata, `"mergedAt":null`) {
			return []byte("[]"), 0, nil
		}
		return []byte(r.metadata), 0, nil
	}
	switch {
	case strings.Contains(call, "remote.origin.url"):
		return []byte("https://github.com/o/r.git\n"), 0, nil
	case strings.Contains(call, "merge-base --is-ancestor h0 final") && r.ancestor:
		return nil, 0, nil
	case strings.Contains(call, "rev-parse"):
		return []byte("h0\n"), 0, nil
	}
	return nil, 1, nil
}

func TestSettleAcceptanceUsesMatchingPullRequestMetadata(t *testing.T) {
	stamp := func(at float64) string { return time.Unix(int64(at), 0).UTC().Format(time.RFC3339) }
	metadata := func(created, merged float64, head, commit string) string {
		pr := map[string]any{"createdAt": stamp(created), "mergedAt": nil, "headRefOid": head, "commits": []map[string]string{{"oid": commit}}}
		if merged != 0 {
			pr["mergedAt"] = stamp(merged)
		}
		raw, err := json.Marshal([]any{pr})
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	for _, tc := range []struct {
		name     string
		runner   settlementMetadataRunner
		checked  bool
		accepted bool
	}{
		{"unavailable", settlementMetadataRunner{missing: true}, false, false},
		{"absent", settlementMetadataRunner{metadata: "[]"}, false, false},
		{"malformed", settlementMetadataRunner{metadata: "invalid"}, false, false},
		{"wrong-base", settlementMetadataRunner{metadata: metadata(settleT+20, settleT+day, "h0", "h0"), base: "main"}, false, false},
		{"unrelated-head", settlementMetadataRunner{metadata: metadata(settleT+20, settleT+day, "old", "old")}, false, false},
		{"old-merge", settlementMetadataRunner{metadata: metadata(settleT-day, settleT-1, "h0", "h0")}, false, false},
		{"reused-branch", settlementMetadataRunner{metadata: metadata(settleT-day, settleT+day, "final", "new"), ancestor: true}, false, false},
		{"initial-base-tip", settlementMetadataRunner{metadata: metadata(settleT+20, settleT+day, "final", "new"), ancestor: true}, true, true},
		{"existing-open-pr", settlementMetadataRunner{metadata: metadata(settleT-day, settleT+day, "h0", "h0")}, true, true},
		{"head-in-commits", settlementMetadataRunner{metadata: metadata(settleT-day, settleT+day, "final", "h0")}, true, true},
		{"unmerged", settlementMetadataRunner{metadata: metadata(settleT+20, 0, "h0", "h0")}, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newSettleFixture(t)
			c := clusterID("s1", 1, settleT+10)
			f.rows(segmentStarted("s1", 1, settleT), taskStarted(taskA, "feat/a", settleT+10, "s1"), taskSeen(taskA, "s1", 1, settleT+10),
				eligible(c, "research", "prompt", false, settleT+100))
			f.step("s1", "", "m1", settleT+200, "feat/a", 1, "m")
			run, _ := f.settle(true, tc.runner)
			var checks []map[string]any
			for _, row := range run.rows {
				if row["event"] == "acceptance_checked" {
					checks = append(checks, row)
				}
			}
			if !tc.checked {
				if len(checks) != 0 {
					t.Fatalf("unavailable task acceptance gained coverage: %v", checks)
				}
			} else if len(checks) != 1 || checks[0]["accepted"] != tc.accepted || checks[0]["source"] != "gh" || checks[0]["covered_from"] != settleT+10 || checks[0]["covered_to"] != f.clock {
				t.Fatalf("acceptance checks = %v", checks)
			}
			got := outcomesBy(run.rows)
			for _, kind := range []string{"system_acceptance ", "rule_acceptance research"} {
				row := got[kind]
				if !tc.checked {
					if row["status"] != statusMissing || row["missing_tasks"] != 1 {
						t.Errorf("%s = %v, want missing", kind, row)
					}
					continue
				}
				want := 0
				if tc.accepted {
					want = 1
				}
				if row["status"] != statusComplete || row["accepted"] != want || row["missing_tasks"] != 0 {
					t.Errorf("%s = %v, want %d accepted", kind, row, want)
				}
			}
		})
	}
}

func TestSettleNewPullRequestCreatedInTaskStartSecondMatches(t *testing.T) {
	f := newSettleFixture(t)
	at := settleT + 10.5
	c := clusterID("s1", 1, at)
	f.rows(segmentStarted("s1", 1, settleT), taskStarted(taskA, "feat/a", at, "s1"), taskSeen(taskA, "s1", 1, at),
		eligible(c, "research", "prompt", false, settleT+100))
	f.step("s1", "", "m1", settleT+200, "feat/a", 1, "m")
	metadata := fmt.Sprintf(`[{"createdAt":%q,"mergedAt":%q,"headRefOid":"final","commits":[{"oid":"new"}]}]`,
		time.Unix(int64(settleT+10), 0).UTC().Format(time.RFC3339), time.Unix(int64(settleT+day), 0).UTC().Format(time.RFC3339))
	run, _ := f.settle(true, settlementMetadataRunner{metadata: metadata, ancestor: true})
	got := outcomesBy(run.rows)
	for _, key := range []string{"system_acceptance ", "rule_acceptance research"} {
		if row := got[key]; row["status"] != statusComplete || row["accepted"] != 1 || row["missing_tasks"] != 0 {
			t.Errorf("%s = %v, want accepted", key, row)
		}
	}
}

// A step dated before its task's start row is assigned to no task: a
// transcript's branch label is weaker evidence than the contract. It voids
// nothing, and here it falls before the cluster's window.
func TestSettleStepBeforeItsTaskStartVoidsNoOutcome(t *testing.T) {
	for _, agent := range []string{"", "helper"} {
		for _, before := range []float64{settleT, settleT + 5} {
			t.Run(fmt.Sprintf("%s/%.0f", agent, before-settleT), func(t *testing.T) {
				f := newSettleFixture(t)
				c := clusterID("s1", 1, settleT+10)
				f.rows(segmentStarted("s1", 1, settleT), taskStarted(taskA, "feat/a", settleT+10, "s1"), taskSeen(taskA, "s1", 1, settleT+10),
					eligible(c, "research", "prompt", false, settleT+100),
					map[string]any{"event": "acceptance_checked", "task": taskA, "accepted": true, "accepted_at": settleT + day,
						"covered_from": settleT + 10, "covered_to": settleT + 8*day, "at": settleT + 8*day})
				f.step("s1", agent, "earlier-work", before, "feat/a", .5, "m")
				f.step("s1", "", "after", settleT+200, "feat/a", 2, "m")
				got := outcomesBy(settlementCLI(t, f, true))
				for _, key := range []string{"system_cost ", "system_acceptance ", "rule_cost research", "rule_acceptance research"} {
					row := got[key]
					if row["status"] != statusComplete || row["reason"] != nil {
						t.Errorf("%s = %v, want complete", key, row)
					}
					if strings.Contains(key, "acceptance") {
						if row["accepted"] != float64(1) || row["missing_tasks"] != float64(0) {
							t.Errorf("%s = %v, want the cohort's acceptance", key, row)
						}
					} else {
						settleNear(t, key+" cost", row["usd"], 2)
						settleNear(t, key+" cohort cost", row["cohort_usd"], 2)
					}
				}
			})
		}
	}
}

func TestSettleStepBeforeALaterTaskStartLeavesOnlyCohortFiguresUnknown(t *testing.T) {
	f := newSettleFixture(t)
	c := clusterID("s1", 1, settleT+10)
	f.rows(segmentStarted("s1", 1, settleT), taskStarted(taskA, "feat/a", settleT+10, "s1"), taskSeen(taskA, "s1", 1, settleT+10),
		eligible(c, "research", "prompt", false, settleT+100),
		taskStarted(taskB, "feat/b", settleT+300, "s1"), taskSeen(taskB, "s1", 1, settleT+300),
		map[string]any{"event": "acceptance_checked", "task": taskA, "accepted": true, "accepted_at": settleT + day,
			"covered_from": settleT + 10, "covered_to": settleT + 8*day, "at": settleT + 8*day})
	f.step("s1", "", "first", settleT+20, "feat/a", 1, "m")
	f.step("s1", "", "before-start", settleT+150, "feat/b", .5, "m")
	f.step("s1", "", "after", settleT+400, "feat/b", 2, "m")
	got := outcomesBy(settlementCLI(t, f, true))
	for key, usd := range map[string]float64{"system_cost ": 3.5, "rule_cost research": 2.5} {
		row := got[key]
		if row["status"] != statusComplete || row["cohort_usd"] != nil || row["later_tasks"] != nil {
			t.Errorf("%s = %v, want a known cost with unknown cohort cost and later tasks", key, row)
		}
		settleNear(t, key+" cost", row["usd"], usd)
	}
	for _, key := range []string{"system_acceptance ", "rule_acceptance research"} {
		if row := got[key]; row["status"] != statusComplete || row["accepted"] != float64(1) || row["missing_tasks"] != float64(0) {
			t.Errorf("%s = %v, want complete acceptance of the frozen cohort", key, row)
		}
	}
}

func TestSettleAcceptedTaskClosesDespiteAStepBeforeItsStart(t *testing.T) {
	f := newSettleFixture(t)
	f.rows(segmentStarted("s1", 1, settleT), taskStarted(taskA, "feat/a", settleT+10, "s1"), taskSeen(taskA, "s1", 1, settleT+10))
	f.step("s1", "", "earlier-work", settleT+5, "feat/a", .5, "m")
	f.step("s1", "", "after", settleT+20, "feat/a", 1, "m")
	if err := f.a.writeState(f.a.taskPath(taskA), taskState{Key: "/r\x00feat/a", Kind: "branch", FirstSeen: settleT + 10}); err != nil {
		t.Fatal(err)
	}
	metadata := fmt.Sprintf(`[{"createdAt":%q,"mergedAt":%q,"headRefOid":"h0","commits":[{"oid":"h0"}]}]`,
		time.Unix(int64(settleT), 0).UTC().Format(time.RFC3339), time.Unix(int64(settleT+day), 0).UTC().Format(time.RFC3339))
	run, _ := f.settle(false, settlementMetadataRunner{metadata: metadata})
	var state taskState
	if err := readJSON(f.a.taskPath(taskA), &state); err != nil || !state.Accepted {
		t.Fatalf("accepted task stayed open: %+v, %v", state, err)
	}
	if row := outcomesBy(run.rows)["system_acceptance "]; row["status"] != statusComplete || row["accepted"] != 1 || row["missing_tasks"] != 0 {
		t.Fatalf("a step before the task's start voided its acceptance: %v", row)
	}
}

func TestSettleTriggeringToolStepHasKnownTaskStart(t *testing.T) {
	f := newSettleFixture(t)
	c := clusterID("s1", 1, settleT+10)
	start := taskStarted(taskA, "feat/a", settleT+10, "s1")
	start["step"] = "trigger"
	f.rows(segmentStarted("s1", 1, settleT), start, taskSeen(taskA, "s1", 1, settleT+10),
		eligible(c, "research", "prompt", false, settleT+100),
		map[string]any{"event": "acceptance_checked", "task": taskA, "accepted": true, "accepted_at": settleT + day,
			"covered_from": settleT + 10, "covered_to": settleT + 8*day, "at": settleT + 8*day})
	f.toolStep("s1", "", "trigger-step", settleT+8, "feat/a", .5, "m", "trigger")
	f.step("s1", "", "after", settleT+200, "feat/a", 2, "m")
	got := outcomesBy(settlementCLI(t, f, true))
	for _, key := range []string{"system_cost ", "system_acceptance ", "rule_cost research", "rule_acceptance research"} {
		if row := got[key]; row["status"] != statusComplete {
			t.Errorf("%s = %v, want complete", key, row)
		}
	}
	settleNear(t, "system cost", got["system_cost "]["usd"], 2)
	settleNear(t, "rule cost", got["rule_cost research"]["usd"], 2)
}

func TestSettleLaterSessionSightingsKeepGlobalTaskStart(t *testing.T) {
	f := newSettleFixture(t)
	c := clusterID("s1", 1, settleT+10)
	f.rows(segmentStarted("s1", 1, settleT), taskStarted(taskA, "feat/a", settleT+10, "s1"), taskSeen(taskA, "s1", 1, settleT+10),
		segmentStarted("s2", 1, settleT+20), taskSeen(taskA, "s2", 1, settleT+50),
		eligible(c, "research", "prompt", false, settleT+100),
		map[string]any{"event": "acceptance_checked", "task": taskA, "accepted": true, "accepted_at": settleT + day,
			"covered_from": settleT + 10, "covered_to": settleT + 8*day, "at": settleT + 8*day})
	f.step("s1", "", "first", settleT+15, "feat/a", 1, "m")
	f.step("s2", "", "before-sighting", settleT+30, "feat/a", .5, "m")
	f.step("s2", "", "after", settleT+200, "feat/a", 2, "m")
	got := outcomesBy(settlementCLI(t, f, true))
	for _, key := range []string{"system_cost ", "system_acceptance ", "rule_cost research", "rule_acceptance research"} {
		if row := got[key]; row["status"] != statusComplete {
			t.Errorf("%s = %v, want complete", key, row)
		}
	}
	settleNear(t, "system cost", got["system_cost "]["usd"], 3.5)
	settleNear(t, "rule cost", got["rule_cost research"]["usd"], 2)
}
