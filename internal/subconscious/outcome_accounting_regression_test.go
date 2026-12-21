package subconscious

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestSettleUnattributedStepsLeaveLaterTasksUnknown(t *testing.T) {
	for _, model := range []string{"m", "unknown-model"} {
		t.Run(model, func(t *testing.T) {
			f := newSettleFixture(t)
			c := clusterID("s1", 1, settleT+10)
			f.rows(segmentStarted("s1", 1, settleT), taskStarted(taskA, "feat/a", settleT+10, "s1"),
				taskSeen(taskA, "s1", 1, settleT+10), eligible(c, "research", "prompt", false, settleT+100),
				taskStarted(taskB, "feat/b", settleT+day, "s1"), taskSeen(taskB, "s1", 1, settleT+day))
			f.step("s1", "", "first", settleT+20, "feat/a", 1, "m")
			f.step("s1", "", "unattributed", settleT+200, "feat/unknown", 1, model)
			got := outcomesBy(settlementCLI(t, f, true))
			for _, key := range []string{"system_cost ", "rule_cost research"} {
				row := got[key]
				if row == nil || row["later_tasks"] != nil || row["cohort_usd"] != nil {
					t.Errorf("%s = %v, want unknown later tasks and cohort cost", key, row)
				}
				// The cluster's cost is its contexts' spend and needs no task.
				if model == "m" {
					settleNear(t, key+" cost", row["usd"], map[string]float64{"system_cost ": 2, "rule_cost research": 1}[key])
				} else if row["status"] != statusMissing {
					t.Errorf("%s = %v, want missing cost for an unpriced step", key, row)
				}
			}
		})
	}
}

// TestTaskCoverageKnownByReason: a settled outcome keeps its later-task count
// only when it has no reason or its gap is an unpriced step; every structural
// gap makes the count unknown.
func TestTaskCoverageKnownByReason(t *testing.T) {
	for reason, known := range map[string]bool{
		"": true, "unpriced step legacy-id": true,
		"unknown task start": false, "unattributed step legacy-id": false, "unparsed transcript call": false,
		"untimed transcript call": false, "unreadable transcript": false, "unreadable transcript directory": false,
		"missing session transcript": false,
	} {
		if got := taskCoverageKnown(reason); got != known {
			t.Errorf("taskCoverageKnown(%q) = %v, want %v", reason, got, known)
		}
	}
}

// TestChecksCLIStructuralGapsDoNotPowerLaterWork runs the checks end to end
// once per behaviour; TestTaskCoverageKnownByReason classifies every reason.
func TestChecksCLIStructuralGapsDoNotPowerLaterWork(t *testing.T) {
	for _, reason := range []string{"unknown task start", "", "unpriced step legacy-id"} {
		t.Run(reason, func(t *testing.T) {
			f := newSettleFixture(t)
			for arm := range 2 {
				for cluster := range 60 {
					for _, kind := range []string{"system_cost", "rule_cost"} {
						row := map[string]any{"event": "outcome_settled", "kind": kind,
							"cluster": fmt.Sprintf("%s/%d/%d", kind, arm, cluster), "period": 1,
							"holdout": arm == 0, "status": statusComplete, "usd": 1.0, "later_tasks": 10.0,
							"window": []float64{settleT, settleT + week}, "at": settleT + week}
						if kind == "rule_cost" {
							row["holdout"] = false
							row["agent"], row["stimulus"], row["arm"] = "m", "s", armWithheld
							if arm == 1 {
								row["arm"] = armDelivered
							}
						}
						if cluster >= 30 {
							delete(row, "usd")
							row["status"], row["reason"], row["later_tasks"] = statusMissing, reason, 100*float64(1-arm)
						}
						f.rows(row)
					}
				}
			}
			if err := writeJSON(filepath.Join(f.a.state, experimentFile), map[string]any{"period": 1}); err != nil {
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
				if check.Name != "later work" && check.Name != "power" {
					continue
				}
				seen++
				if reason != "" && !strings.HasPrefix(reason, "unpriced step") {
					key := "relative change"
					if check.Name == "power" {
						key = "smallest excludable later-work margin"
					}
					value, present := check.Evidence[key]
					if check.Status != checkPass || !present || math.Abs(value) > 1e-12 {
						t.Errorf("%s/%s retained unknown counts: %+v", check.Scope, check.Name, check)
					}
				} else if check.Name == "later work" {
					if check.Status != checkFail || math.Abs(check.Evidence["relative change"]+10.0/11) > .05 {
						t.Errorf("%s discarded known counts with unpriced steps: %+v", check.Scope, check)
					}
				} else if check.Evidence["smallest excludable later-work margin"] <= 0 {
					t.Errorf("%s discarded unpriced-step later-work power: %+v", check.Scope, check)
				}
			}
			if seen != 4 {
				t.Fatalf("saw %d checks, want system/rule later work and power", seen)
			}
		})
	}
}

func TestSettlePreEligibilityAcceptanceRemainsInFixedCohort(t *testing.T) {
	for _, withheld := range []bool{false, true} {
		for _, censored := range []bool{false, true} {
			t.Run(fmt.Sprintf("withheld=%v/censored=%v", withheld, censored), func(t *testing.T) {
				f := newSettleFixture(t)
				c := clusterID("s1", 1, settleT+10)
				rule := eligible(c, "research", "prompt", withheld, settleT+100)
				rule["cohort"] = []string{taskA, taskB}
				f.rows(segmentStarted("s1", 1, settleT), taskStarted(taskA, "feat/a", settleT+10, "s1"),
					taskSeen(taskA, "s1", 1, settleT+10), taskStarted(taskB, "feat/b", settleT+30, "s1"),
					taskSeen(taskB, "s1", 1, settleT+30),
					map[string]any{"event": "acceptance_checked", "task": taskA, "accepted": true, "accepted_at": settleT + 50,
						"covered_from": settleT + 10, "covered_to": settleT + 60, "at": settleT + 60}, rule,
					map[string]any{"event": "acceptance_checked", "task": taskB, "accepted": false,
						"covered_from": settleT + 30, "covered_to": f.clock, "at": f.clock})
				f.step("s1", "", "first", settleT+20, "feat/a", 1, "m")
				f.step("s1", "", "fix-up", settleT+200, "feat/a", 2, "m")
				f.step("s1", "", "sibling", settleT+210, "feat/b", 3, "m")
				if censored {
					f.rows(map[string]any{"event": "learning_switched", "on": false, "at": settleT + day})
				}
				got := outcomesBy(settlementCLI(t, f, true))
				missing := 0.0
				if censored {
					missing = 1
				}
				if row := got["rule_acceptance research"]; row == nil || row["tasks"] != float64(2) || row["accepted"] != float64(1) || row["missing_tasks"] != missing {
					t.Errorf("rule acceptance = %v, want two cohort tasks, one accepted, %v missing", row, missing)
				}
				if row := got["system_acceptance "]; row == nil || row["tasks"] != float64(1) || row["accepted"] != float64(1) || row["missing_tasks"] != float64(0) {
					t.Errorf("system acceptance = %v, want the accepted opening task", row)
				}
				settleNear(t, "rule cost", got["rule_cost research"]["usd"], 5)
				settleNear(t, "fixed cohort cost", got["rule_cost research"]["cohort_usd"], 5)
			})
		}
	}
}

func TestSettleBindingUsesAttemptTimeAtTruncation(t *testing.T) {
	for _, withheld := range []bool{false, true} {
		for _, paired := range []bool{false, true} {
			for _, offset := range []float64{-5, 0, 100} {
				t.Run(fmt.Sprintf("withheld=%v/paired=%v/offset=%v", withheld, paired, offset), func(t *testing.T) {
					f := newSettleFixture(t)
					c := clusterID("s1", 1, settleT+10)
					f.rows(segmentStarted("s1", 1, settleT), taskStarted(taskA, "feat/a", settleT+10, "s1"),
						taskSeen(taskA, "s1", 1, settleT+10), eligible(c, "research", "prompt", withheld, settleT+100),
						started("job", "research", "prompt", "", "", settleT+110),
						map[string]any{"event": "finished", "job": "job", "priced_calls": bill(.1), "at": settleT + 120},
						map[string]any{"event": "learning_switched", "on": false, "at": settleT + day})
					binding := attempt("binding", "job", "binding", settleT+day+offset, .6)
					occurred := offset
					if !paired {
						binding = binding[1:]
						occurred += 10
					}
					f.rows(binding...)
					f.step("s1", "", "main", settleT+200, "feat/a", 1, "m")
					got := outcomesBy(settlementCLI(t, f, true))
					operating, learning, calls := .7, 0.0, 0
					if occurred >= 0 {
						operating, learning, calls = .1, .6, 1
					}
					if withheld {
						operating, learning, calls = 0, .7, 2
					}
					settleNear(t, "operating", got["rule_cost research"]["operating_usd"], operating)
					settleNear(t, "learning", got["rule_cost research"]["learning_usd"], learning)
					settleNear(t, "system caused spend", got["system_cost "]["spend_usd"], .7)
					var report reconcileReport
					if err := json.Unmarshal([]byte(hookRun(t, f.a, []string{"settle", "--reconcile", "10"}, nil)), &report); err != nil {
						t.Fatal(err)
					}
					bucket := report.Spend["learning"]
					if calls == 0 && bucket != nil || calls > 0 && (bucket == nil || bucket.Calls != calls || !near(bucket.USD, learning)) {
						t.Errorf("learning reconciliation = %+v, want %d calls and $%v", bucket, calls, learning)
					}
					if report.SpendTotal.Calls != 2 || !near(report.SpendTotal.USD, .7) {
						t.Errorf("reconciliation counted calls more than once: %+v", report.SpendTotal)
					}
				})
			}
		}
	}
}

func TestSettleBindingSharesRespectEachRulesWindow(t *testing.T) {
	for _, paired := range []bool{false, true} {
		t.Run(fmt.Sprintf("paired=%v", paired), func(t *testing.T) {
			f := newSettleFixture(t)
			c := clusterID("s1", 1, settleT+10)
			f.rows(segmentStarted("s1", 1, settleT), taskStarted(taskA, "feat/a", settleT+10, "s1"),
				taskSeen(taskA, "s1", 1, settleT+10), eligible(c, "research", "prompt", false, settleT+100),
				eligible(c, "other", "prompt", false, settleT+200),
				started("first", "research", "prompt", "", "shared", settleT+300),
				started("second", "other", "prompt", "", "shared", settleT+310),
				map[string]any{"event": "finished", "job": "first", "note": "first", "priced_calls": bill(.1), "at": settleT + 320},
				map[string]any{"event": "finished", "job": "second", "note": "second", "priced_calls": bill(.1), "at": settleT + 330})
			binding := attempt("binding", "first", "binding", settleT+week+120, .6)
			if !paired {
				binding = binding[1:]
			}
			f.rows(binding...)
			f.step("s1", "", "main", settleT+400, "feat/a", 1, "m")
			got := outcomesBy(settlementCLI(t, f, true))
			settleNear(t, "earlier rule operating", got["rule_cost research"]["operating_usd"], .1)
			settleNear(t, "earlier rule learning", got["rule_cost research"]["learning_usd"], .3)
			settleNear(t, "later rule operating", got["rule_cost other"]["operating_usd"], .4)
			settleNear(t, "later rule learning", got["rule_cost other"]["learning_usd"], 0)
			settleNear(t, "system caused spend", got["system_cost "]["spend_usd"], .8)
			var report reconcileReport
			if err := json.Unmarshal([]byte(hookRun(t, f.a, []string{"settle", "--reconcile", "10"}, nil)), &report); err != nil {
				t.Fatal(err)
			}
			if bucket := report.Spend["learning"]; bucket == nil || bucket.Calls != 1 || !near(bucket.USD, .6) {
				t.Errorf("waking-rule reconciliation = %+v, want one learning call at $0.6", bucket)
			}
			if report.SpendTotal.Calls != 3 || !near(report.SpendTotal.USD, .8) {
				t.Errorf("reconciliation counted shared binding more than once: %+v", report.SpendTotal)
			}
		})
	}
}

func TestSettleBindingCutoffPreservesLegacyPricingTime(t *testing.T) {
	for _, paired := range []bool{false, true} {
		t.Run(fmt.Sprintf("paired=%v", paired), func(t *testing.T) {
			f := newSettleFixture(t)
			midnight := time.Unix(int64(settleT), 0).UTC().Truncate(24 * time.Hour).Add(24 * time.Hour)
			cut := float64(midnight.Unix())
			old := valueBook.Rates[0]
			old.Version, old.Effective, old.AcceptRequested = "old", time.Unix(int64(settleT), 0).UTC().Format(time.DateOnly), true
			current := old
			current.Version, current.Effective, current.Input = "new", midnight.Format(time.DateOnly), 10
			card := filepath.Join(t.TempDir(), "rates.json")
			if err := writeJSON(card, priceBook{Schema: 1, Rates: []priceRate{old, current}}); err != nil {
				t.Fatal(err)
			}
			t.Setenv("SUBCONSCIOUS_PRICE_CARD", card)
			c := clusterID("s1", 1, settleT+10)
			f.rows(segmentStarted("s1", 1, settleT), taskStarted(taskA, "feat/a", settleT+10, "s1"),
				taskSeen(taskA, "s1", 1, settleT+10), eligible(c, "research", "prompt", false, settleT+100),
				started("job", "research", "prompt", "", "", settleT+110),
				map[string]any{"event": "finished", "job": "job", "priced_calls": bill(.1), "at": settleT + 120},
				map[string]any{"event": "learning_switched", "on": false, "at": cut})
			if paired {
				f.rows(map[string]any{"event": "utility_attempt_started", "phase": "binding", "job": "job", "attempt_id": "binding", "at": cut + 10})
			}
			f.rows(map[string]any{"event": "utility_attempt_finished", "phase": "binding", "job": "job", "attempt_id": "binding", "at": cut + 20,
				"priced_calls": []pricedCall{{Requested: "m", Usage: &tokenUsage{Input: 1_000_000}}}})
			f.step("s1", "", "main", settleT+200, "feat/a", 1, "m")
			got := outcomesBy(settlementCLI(t, f, true))
			learning := 1.0
			if paired {
				learning = 10
			}
			settleNear(t, "operating", got["rule_cost research"]["operating_usd"], .1)
			settleNear(t, "learning", got["rule_cost research"]["learning_usd"], learning)
			settleNear(t, "system caused spend", got["system_cost "]["spend_usd"], learning+.1)
			var report reconcileReport
			if err := json.Unmarshal([]byte(hookRun(t, f.a, []string{"settle", "--reconcile", "10"}, nil)), &report); err != nil {
				t.Fatal(err)
			}
			if bucket := report.Spend["learning"]; bucket == nil || bucket.Calls != 1 || !near(bucket.USD, learning) {
				t.Errorf("learning reconciliation = %+v, want one call and $%v", bucket, learning)
			}
			if report.SpendTotal.Calls != 2 || !near(report.SpendTotal.USD, learning+.1) {
				t.Errorf("priced reconciliation = %+v", report.SpendTotal)
			}
		})
	}
}

// TestSettleOrphanBindingSplitsAtCallTimes: a binding attempt with no start row
// carries only its finish time, which falls after the window cut. Its calls
// record their own times, and the call made before the cut is operating spend
// while the one after it is learning.
func TestSettleOrphanBindingSplitsAtCallTimes(t *testing.T) {
	for _, tc := range []struct {
		name                          string
		start, second                 float64
		missingTime                   bool
		operating, learning           float64
		operatingCalls, learningCalls int
	}{
		{name: "orphan", second: 10, operating: 1.1, learning: 2, operatingCalls: 2, learningCalls: 1},
		{name: "at cutoff", operating: 1.1, learning: 2, operatingCalls: 2, learningCalls: 1},
		{name: "missing call time", second: 10, missingTime: true, operating: .1, learning: 3, operatingCalls: 1, learningCalls: 2},
		{name: "started before cutoff", start: -40, second: 10, operating: 3.1, operatingCalls: 3},
		{name: "started after cutoff", start: 5, second: 10, operating: .1, learning: 3, operatingCalls: 1, learningCalls: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newSettleFixture(t)
			midnight := time.Unix(int64(settleT), 0).UTC().Truncate(24 * time.Hour).Add(24 * time.Hour)
			cut := float64(midnight.Unix())
			rate := valueBook.Rates[0]
			rate.Effective, rate.AcceptRequested, rate.Input = time.Unix(int64(settleT), 0).UTC().Format(time.DateOnly), true, 1
			card := filepath.Join(t.TempDir(), "rates.json")
			if err := writeJSON(card, priceBook{Schema: 1, Rates: []priceRate{rate}}); err != nil {
				t.Fatal(err)
			}
			t.Setenv("SUBCONSCIOUS_PRICE_CARD", card)
			c := clusterID("s1", 1, settleT+10)
			f.rows(segmentStarted("s1", 1, settleT), taskStarted(taskA, "feat/a", settleT+10, "s1"),
				taskSeen(taskA, "s1", 1, settleT+10), eligible(c, "research", "prompt", false, settleT+100),
				started("job", "research", "prompt", "", "", settleT+110),
				map[string]any{"event": "finished", "job": "job", "priced_calls": bill(.1), "at": settleT + 120},
				map[string]any{"event": "learning_switched", "on": false, "at": cut})
			if tc.start != 0 {
				f.rows(map[string]any{"event": "utility_attempt_started", "phase": "binding", "job": "job", "attempt_id": "binding", "at": cut + tc.start})
			}
			first := midnight.Add(-30 * time.Second)
			if tc.missingTime {
				first = time.Time{}
			}
			f.rows(map[string]any{"event": "utility_attempt_finished", "phase": "binding", "job": "job", "attempt_id": "binding", "at": cut + 20,
				"priced_calls": []pricedCall{
					{Requested: "m", PricedAt: first, Usage: &tokenUsage{Input: 1_000_000}},
					{Requested: "m", PricedAt: midnight.Add(time.Duration(tc.second) * time.Second), Usage: &tokenUsage{Input: 2_000_000}},
				}})
			f.step("s1", "", "main", settleT+200, "feat/a", 1, "m")
			got := outcomesBy(settlementCLI(t, f, true))
			settleNear(t, "operating", got["rule_cost research"]["operating_usd"], tc.operating)
			settleNear(t, "learning", got["rule_cost research"]["learning_usd"], tc.learning)
			settleNear(t, "system caused spend", got["system_cost "]["spend_usd"], 3.1)
			var report reconcileReport
			if err := json.Unmarshal([]byte(hookRun(t, f.a, []string{"settle", "--reconcile", "10"}, nil)), &report); err != nil {
				t.Fatal(err)
			}
			for _, want := range []struct {
				bucket string
				calls  int
				usd    float64
			}{
				{"operating", tc.operatingCalls, tc.operating},
				{"learning", tc.learningCalls, tc.learning},
			} {
				bucket := report.Spend[want.bucket]
				if want.calls == 0 {
					if bucket != nil {
						t.Errorf("unexpected %s bucket: %+v", want.bucket, bucket)
					}
					continue
				}
				if bucket == nil || bucket.Calls != want.calls || bucket.UnknownCalls != 0 || !near(bucket.USD, want.usd) {
					t.Errorf("%s reconciliation = %+v, want %d calls and $%v", want.bucket, bucket, want.calls, want.usd)
				}
			}
			if total := report.SpendTotal; total.Calls != 3 || total.UnknownCalls != 0 || !near(total.USD, 3.1) {
				t.Errorf("reconciled spend = %+v, want three known calls and $3.1", total)
			}
		})
	}
}
