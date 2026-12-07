package subconscious

import (
	"encoding/json"
	"testing"
)

func TestReconcilePreservesEveryPricedCallBesideUnknownCalls(t *testing.T) {
	for _, source := range []struct {
		name, event, phase, bucket, outcome string
		job                                 bool
	}{
		{"research", "finished", "", "operating", "operating_usd", true},
		{"unknown-job research", "finished", "", "no cluster: research of an unknown job", "", false},
		{"binding", "utility_attempt_finished", "binding", "operating", "operating_usd", true},
		{"judge", "utility_attempt_finished", "judge", "learning", "learning_usd", true},
		{"unknown-job binding", "utility_attempt_finished", "binding", "no cluster: binding", "", false},
		{"unknown-job judge", "utility_attempt_finished", "judge", "no cluster: judge", "", false},
		{"manual research", "utility_attempt_finished", "manual_research", "no cluster: manual_research", "", false},
		{"stimulus evaluation", "utility_attempt_finished", "stimulus", "no cluster: stimulus", "", false},
		{"writer", "utility_attempt_finished", "writer", "no cluster: writer", "", false},
		{"inventor", "inventor_call_finished", "succeeded", "no cluster: succeeded", "", false},
	} {
		for _, mixed := range []bool{false, true} {
			name := "priced"
			if mixed {
				name = "mixed"
			}
			t.Run(source.name+"/"+name, func(t *testing.T) {
				f := newSettleFixture(t)
				c := clusterID("s1", 1, settleT+100)
				f.rows(segmentStarted("s1", 1, settleT), taskStarted(taskA, "feat/a", settleT+100, "s1"),
					taskSeen(taskA, "s1", 1, settleT+100), eligible(c, "research", "prompt", false, settleT+100))
				f.step("s1", "", "main", settleT+101, "feat/a", 1, "m")
				wantCalls, wantUnknown := 2, 0
				calls := append(bill(.25), bill(.5)...)
				if mixed {
					calls = []map[string]any{{}, calls[0], {}, calls[1]}
					wantCalls, wantUnknown = 4, 2
				}
				if source.job {
					f.rows(started("job", "research", "prompt", "", "", settleT+100))
					if source.event != "finished" {
						f.rows(map[string]any{"event": "finished", "job": "job", "priced_calls": bill(0), "at": settleT + 110})
						wantCalls++
					}
				}
				if source.event == "utility_attempt_finished" {
					f.rows(map[string]any{"event": "utility_attempt_started", "job": "job", "phase": source.phase,
						"attempt_id": "attempt", "at": settleT + 120})
				}
				f.rows(map[string]any{"event": source.event, "job": "job", "phase": source.phase,
					"attempt_id": "attempt", "priced_calls": calls, "at": settleT + 130})
				if source.outcome != "" {
					row := outcomesBy(settlementCLI(t, f, true))["rule_cost research"]
					if row == nil {
						t.Fatal("missing rule outcome")
					}
					if mixed {
						if row[source.outcome] != nil {
							t.Fatalf("partly unpriced settled cost became known: %v", row)
						}
					} else {
						settleNear(t, "settled cost", row[source.outcome], .75)
					}
				}
				f.flush()
				var report reconcileReport
				if err := json.Unmarshal([]byte(hookRun(t, f.a, []string{"settle", "--reconcile", "10"}, nil)), &report); err != nil {
					t.Fatal(err)
				}
				if got := report.SpendTotal; got.Calls != wantCalls || got.UnknownCalls != wantUnknown || !near(got.USD, .75) {
					t.Fatalf("total = %+v, want %d calls, %d unknown calls, $0.75", got, wantCalls, wantUnknown)
				}
				bucketCalls := wantCalls
				if source.event == "utility_attempt_finished" && source.job && source.phase == "judge" {
					bucketCalls--
				}
				if got := report.Spend[source.bucket]; got == nil || got.Calls != bucketCalls || got.UnknownCalls != wantUnknown || !near(got.USD, .75) {
					t.Fatalf("bucket %q = %+v, want %d calls, %d unknown calls, $0.75", source.bucket, got, bucketCalls, wantUnknown)
				}
			})
		}
	}
}
