package subconscious

import (
	"encoding/json"
	"path/filepath"
	"testing"
	"time"
)

func TestReconcileAndSettlementShareAttemptPrices(t *testing.T) {
	for _, phase := range []string{"binding", "judge"} {
		for _, tc := range []struct {
			name                                               string
			start, job, persisted, conflict, duplicate, legacy bool
			known                                              bool
		}{
			{name: "matched start", start: true, job: true, known: true},
			{name: "missing start", job: true, known: true},
			{name: "legacy finish", job: true, legacy: true, known: true},
			{name: "persisted call time", job: true, persisted: true, known: true},
			{name: "unmatched job with start", start: true, known: true},
			{name: "unmatched job without start"},
			{name: "unmatched job persisted time", persisted: true, known: true},
			{name: "conflicting binding identity", start: true, job: true, conflict: true, known: true},
			{name: "first finished once", start: true, job: true, duplicate: true, known: true},
		} {
			t.Run(phase+"/"+tc.name, func(t *testing.T) {
				f := newSettleFixture(t)
				midnight := time.Unix(int64(settleT), 0).UTC().Truncate(24 * time.Hour).Add(24 * time.Hour)
				callStart, finished := midnight.Add(-time.Minute), midnight.Add(time.Minute)
				jobAt := seconds(callStart.Add(-time.Minute))
				f.clock = seconds(finished) + 9*day
				old := priceRate{Model: "m", Version: "old", Effective: callStart.Format(time.DateOnly), Basis: "api", Input: 1, CacheRead: .1, Output: 5, AcceptRequested: true}
				newRate := old
				newRate.Version, newRate.Effective, newRate.Input, newRate.CacheRead, newRate.Output = "new", midnight.Format(time.DateOnly), 10, 1, 50
				card := filepath.Join(t.TempDir(), "prices.json")
				if err := writeJSON(card, priceBook{Schema: 1, Rates: []priceRate{old, newRate}}); err != nil {
					t.Fatal(err)
				}
				t.Setenv("SUBCONSCIOUS_PRICE_CARD", card)
				if tc.job {
					c := clusterID("s1", 1, jobAt)
					f.rows(segmentStarted("s1", 1, jobAt-10), taskStarted(taskA, "feat/a", jobAt, "s1"), taskSeen(taskA, "s1", 1, jobAt),
						eligible(c, "research", "prompt", false, jobAt), started("job", "research", "prompt", "", "", jobAt),
						map[string]any{"event": "finished", "job": "job", "priced_calls": bill(.25), "at": seconds(callStart)})
					f.step("s1", "", "main", jobAt+1, "feat/a", 1, "m")
				}
				id := "attempt"
				if tc.legacy {
					id = ""
				}
				if tc.start {
					f.rows(map[string]any{"event": "utility_attempt_started", "phase": phase, "job": "job", "attempt_id": id, "at": seconds(callStart)})
				}
				call := pricedCall{Requested: "m", Usage: &tokenUsage{Input: 1_000_000, CacheRead: 1_000_000, Output: 1_000_000}}
				if tc.persisted {
					call.PricedAt = callStart
				}
				finish := map[string]any{"event": "utility_attempt_finished", "phase": phase, "job": "job", "attempt_id": id, "at": seconds(finished), "priced_calls": []pricedCall{call}}
				f.rows(finish)
				if tc.duplicate {
					f.rows(finish)
				}
				if tc.conflict {
					contractFile(t, filepath.Join(f.a.state, "runs", "job", "binding", "codex.log"), "{\"model\":\"m\"}\n{\"model\":\"other\"}\n")
				}
				known := tc.known && !(tc.conflict && phase == "binding")
				got := outcomesBy(settlementCLI(t, f, false))
				if tc.job {
					key, want := "operating_usd", 6.35
					if phase == "judge" {
						key, want = "learning_usd", 6.1
					}
					row := got["rule_cost research"]
					if known {
						settleNear(t, "settled attempt cost", row[key], want)
					} else if row[key] != nil {
						t.Fatalf("unknown settled attempt was priced: %v", row)
					}
				}
				var report reconcileReport
				if err := json.Unmarshal([]byte(hookRun(t, f.a, []string{"settle", "--reconcile", "14"}, nil)), &report); err != nil {
					t.Fatal(err)
				}
				wantUSD, wantUnknown := 0.0, 0
				if tc.job {
					wantUSD = .25
				}
				if known {
					wantUSD += 6.1
				} else {
					wantUnknown = 1
				}
				if !near(report.SpendTotal.USD, wantUSD) || report.SpendTotal.UnknownCalls != wantUnknown {
					t.Fatalf("reconciled spend = %+v, want $%.2f with %d unknown calls", report.SpendTotal, wantUSD, wantUnknown)
				}
				wantCalls := 1
				if tc.job {
					wantCalls++
				}
				if report.SpendTotal.Calls != wantCalls {
					t.Fatalf("reconciled calls = %d, want %d", report.SpendTotal.Calls, wantCalls)
				}
			})
		}
	}
}
