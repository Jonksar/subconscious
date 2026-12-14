package subconscious

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"path/filepath"
	"strings"
	"testing"
)

func TestChecksCLILaterWorkUsesKnownCountsWithoutPrices(t *testing.T) {
	for _, scenario := range []string{"fewer later tasks", "equal later tasks", "unknown task starts"} {
		t.Run(scenario, func(t *testing.T) {
			f := newSettleFixture(t)
			var rows []map[string]any
			for arm := range 2 {
				for cluster := range 1000 {
					later, reason := 10.0, "unpriced step"
					if cluster >= 950 && scenario != "equal later tasks" {
						later = 100 * float64(1-arm)
						if scenario == "unknown task starts" {
							reason = "unknown task start"
						}
					}
					for _, kind := range []string{"system_cost", "rule_cost"} {
						row := map[string]any{"event": "outcome_settled", "kind": kind, "cluster": fmt.Sprintf("%s/%d/%d", kind, arm, cluster),
							"period": 2, "status": statusMissing, "reason": reason, "holdout": arm == 0, "later_tasks": later,
							"window": []float64{settleT, settleT + week}, "at": settleT + week}
						if kind == "rule_cost" {
							row["holdout"] = false
							row["agent"], row["stimulus"], row["arm"] = "m", "s", armWithheld
							if arm == 1 {
								row["arm"] = armDelivered
							}
						}
						rows = append(rows, row)
					}
				}
			}
			f.rows(rows...)
			for _, target := range []int{2, 3} {
				if err := writeJSON(filepath.Join(f.a.state, experimentFile), map[string]any{"period": target}); err != nil {
					t.Fatal(err)
				}
				var out, errOut bytes.Buffer
				if code := f.a.run([]string{"estimate", "--checks", "--replicates", "0"}, nil, &out, &errOut); code != 0 {
					t.Fatalf("exit %d: %s", code, &errOut)
				}
				var report checkReport
				start := strings.Index(out.String(), "{")
				if start < 0 {
					t.Fatalf("checks did not return JSON: %s", &out)
				}
				if err := json.Unmarshal([]byte(out.String()[start:]), &report); err != nil {
					t.Fatal(err)
				}
				seen := 0
				for _, check := range report.Checks {
					if check.Name != "later work" {
						continue
					}
					seen++
					wantStatus, wantChange := checkPass, 0.0
					if scenario == "fewer later tasks" {
						wantStatus, wantChange = checkFail, 9.5/14.5-1
					}
					change, present := check.Evidence["relative change"]
					if check.Status != wantStatus || !present || math.Abs(change-wantChange) > 0.02 {
						t.Errorf("period %d %s: %+v, want %s and relative change %.3f", target, check.Scope, check, wantStatus, wantChange)
					}
				}
				if seen != 2 {
					t.Fatalf("period %d later-work scopes = %d, want system and rule", target, seen)
				}
			}
		})
	}
}

func TestSettleLaterTasksRequireKnownStartsNotPricedSteps(t *testing.T) {
	for _, fault := range []string{"complete", "unpriced", "unknown cohort", "unknown later", "unknown later before window", "missing cohort start", "missing later start"} {
		for _, censored := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/censored=%v", fault, censored), func(t *testing.T) {
				f := newSettleFixture(t)
				c := clusterID("s1", 1, settleT+10)
				f.rows(segmentStarted("s1", 1, settleT))
				if fault != "missing cohort start" {
					f.rows(taskStarted(taskA, "feat/a", settleT+10, "s1"))
				}
				f.rows(taskSeen(taskA, "s1", 1, settleT+10), eligible(c, "research", "prompt", false, settleT+100))
				if fault != "missing later start" {
					f.rows(taskStarted(taskB, "feat/b", settleT+2*day, "s1"))
				}
				f.rows(taskSeen(taskB, "s1", 1, settleT+2*day))
				f.step("s1", "", "first", settleT+20, "feat/a", 1, "m")
				switch fault {
				case "unpriced":
					f.step("s1", "", "unpriced", settleT+200, "feat/a", 1, "unknown-model")
				case "unknown cohort":
					f.step("s1", "", "early", settleT+5, "feat/a", 1, "m")
				case "unknown later":
					f.step("s1", "", "early", settleT+150, "feat/b", 1, "m")
				case "unknown later before window":
					f.step("s1", "", "early", settleT+5, "feat/b", 1, "m")
				}
				if censored {
					f.rows(map[string]any{"event": "learning_switched", "on": false, "at": settleT + 3*day})
				}
				got := outcomesBy(settlementCLI(t, f, true))
				for _, key := range []string{"system_cost ", "rule_cost research"} {
					row := got[key]
					if row == nil {
						t.Fatalf("missing %s outcome", key)
					}
					// A step dated before its task's start row is assigned to no
					// task. Before the window it changes nothing in it.
					if fault == "complete" || fault == "unpriced" || fault == "unknown cohort" || fault == "unknown later before window" {
						settleNear(t, key+" later tasks", row["later_tasks"], 1)
						want := statusComplete
						if censored {
							want = statusCensored
						}
						if fault == "unpriced" {
							want = statusMissing
						}
						if row["status"] != want {
							t.Errorf("%s = %v, want %s", key, row, want)
						}
					} else if _, present := row["later_tasks"]; present {
						t.Errorf("%s publishes an unknown task count: %v", key, row)
					}
				}
			})
		}
	}
}
