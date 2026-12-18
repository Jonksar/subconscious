package subconscious

import (
	"encoding/json"
	"fmt"
	"testing"
)

func TestWatchLegacyBillAllocation(t *testing.T) {
	const key = "a/prompt"
	policy := map[string]float64{key: .5}
	e := experiment{Settings: defaultExperimentSettings, Learning: true, Seed: assignSeed, Watch: policy}
	end := 10 + e.clusterSettings().Horizon
	probability := func(t *testing.T, status string, window []float64, usd, spend, known any) float64 {
		t.Helper()
		var rows []settleRow
		add := func(fields map[string]any) {
			t.Helper()
			raw, err := json.Marshal(fields)
			if err != nil {
				t.Fatal(err)
			}
			r, ok := parseSettleRow(len(rows), raw)
			if !ok {
				t.Fatalf("bad fixture: %s", raw)
			}
			rows = append(rows, r)
		}
		add(map[string]any{"event": "period_started", "seed": assignSeed, "watch": policy})
		add(map[string]any{"event": "rule_eligible", "agent": "a", "stimulus": "prompt", "at": 1})
		for i := range 10 {
			watched := i < 5
			id := fmt.Sprint(i)
			watches := watchDraws(e.seed(), id, policy)
			for (watches[key].Draw < .5) != watched {
				id += "a"
				watches = watchDraws(e.seed(), id, policy)
			}
			add(map[string]any{"event": "cluster_started", "cluster": id, "holdout": false, "holdout_p": .1, "draw": .6, "at": 10, "watch_draws": watches})
			bill := map[string]any{"event": "outcome_settled", "cluster": id, "kind": "system_cost", "holdout": false}
			if watched {
				bill["status"], bill["window"], bill["usd"], bill["spend_usd"] = "complete", []float64{10, end}, 0, 0
			} else {
				bill["status"], bill["window"], bill["usd"], bill["spend_usd"], bill["known_spend_usd"] = status, window, usd, spend, known
			}
			add(bill)
			add(map[string]any{"event": "outcome_settled", "cluster": id, "kind": "system_acceptance", "window": []float64{10, end}, "holdout": false, "status": "complete", "tasks": 1, "accepted": 1})
		}
		return nextWatch(rows, e, end)[key]
	}
	full, partial := []float64{10, end}, []float64{10, end - 1}
	paid80 := probability(t, statusComplete, full, 80, 0, nil)
	if paid80 <= .5 {
		t.Fatalf("complete $80 skipped bills should favor watch, got %v", paid80)
	}
	for _, test := range []struct {
		name, status      string
		window            []float64
		usd, spend, known any
		want              float64
	}{
		{"bad full spend", statusComplete, full, 80, "bad", nil, .5},
		{"bad known spend keeps main only", statusComplete, full, 80, 10, "bad", paid80},
		{"bad main keeps full spend", statusComplete, full, "bad", 80, nil, paid80},
		{"negative full spend preserves main", statusComplete, full, 80, -1, nil, paid80},
		{"partial missing keeps full spend", statusMissing, partial, 50, 80, nil, paid80},
		{"partial censored uses main floor and full spend", statusCensored, partial, 60, 20, nil, paid80},
		{"partial censored keeps main when full spend is bad", statusCensored, partial, 80, "bad", 10, paid80},
		{"wrong window start", statusCensored, []float64{11, end - 1}, 80, 0, nil, .5},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := probability(t, test.status, test.window, test.usd, test.spend, test.known); got != test.want {
				t.Errorf("watch probability = %v, want %v", got, test.want)
			}
		})
	}
}
