package subconscious

import (
	"fmt"
	"math"
	"slices"
	"strings"
	"testing"
)

func TestModelSpendUsesSelectedPeriod(t *testing.T) {
	var rows []clusterOutcome
	for period := 1; period <= 2; period++ {
		for i := range 60 {
			watching := apiCost{known: true, usd: float64(period)}
			row := clusterOutcome{Cluster: fmt.Sprintf("%d/%d", period, i), Period: period, Agent: "m", Stimulus: "s", Arm: armWithheld,
				Status: statusComplete, USD: 20, Watching: &watching, Operating: watching}
			if i%2 == 0 {
				row.Arm, row.Operating.usd = armDelivered, float64(5*period)
			}
			system := clusterOutcome{Cluster: row.Cluster, Period: period, Holdout: i%2 != 0, Status: statusComplete, USD: 40,
				Spend: apiCost{known: true, usd: float64(4 * period)}}
			rows = append(rows, row, system)
			if period == 1 {
				older := row
				older.Stimulus, older.Arm, older.Watching, older.Operating = "old", armDelivered, nil, apiCost{known: true, usd: 3}
				rows = append(rows, older)
			}
		}
	}
	for _, target := range []int{0, 1, 2, 3} {
		t.Run(fmt.Sprintf("target%d", target), func(t *testing.T) {
			d, err := newModelDesign(rows)
			if err != nil {
				t.Fatal(err)
			}
			if target != 0 {
				d.predict(target)
			}
			o := defaultModelOptions()
			o.Chains, o.Draws, o.TargetPeriod, o.Seed = 1, 4000, target, 19
			fit := &modelFit{drawSet: drawSet{Draws: map[string][]float64{}}, Unknown: map[string]string{}}
			for _, key := range []string{"G/m/s", "G/m/old", "N/gross"} {
				fit.Draws[key] = make([]float64, o.Draws)
				for j := range o.Draws {
					fit.Draws[key][j] = 20
				}
			}
			// Every row costs 20 (rules) or 40 (system), so the treated means
			// are those, and spend is spend per dollar times them.
			setTreated(fit, o.Draws, map[string]float64{"m/s": 20, "m/old": 20, "": 40})
			addSpend(rows, d, o, fit)
			if target == 3 {
				for _, key := range []string{"C/m/s", "U/m/s", "S", "N"} {
					if len(fit.Draws[key]) != o.Draws {
						t.Fatalf("supported forecast %s is absent", key)
					}
				}
				low := 0
				for j, cost := range fit.Draws["C/m/s"] {
					if math.Abs(cost-5) < 1e-10 {
						low++
					} else if math.Abs(cost-10) > 1e-10 {
						t.Fatalf("future operating spend averaged periods: %.6f", cost)
					}
					if math.Abs(fit.Draws["U/m/s"][j]-(20-cost)) > 1e-10 {
						t.Fatal("utility lost paired spend")
					}
				}
				if low < 1800 || low > 2200 {
					t.Fatalf("period source probabilities depend on cluster counts: %d low draws", low)
				}
				for j, spend := range fit.Draws["S"] {
					// Spend 4 or 8 per non-holdout cluster, times 1 − h.
					if math.Abs(spend-3.6) > 1e-10 && math.Abs(spend-7.2) > 1e-10 {
						t.Fatalf("future system spend mixed historical holdout shares: %.6f", spend)
					}
					if math.Abs(fit.Draws["N"][j]-(20-spend)) > 1e-10 {
						t.Fatal("system utility lost paired spend")
					}
				}
				if fit.Unknown["U/m/old"] != "predictive operating spend needs two historical periods" {
					t.Fatal("one historical period manufactured predictive spread")
				}
				return
			}
			period := target
			if period == 0 {
				period = 2
			}
			// S is the non-holdout spend per cluster, 4 per period, times the
			// configured non-holdout share 1 − h, as the gross saving is.
			s := (1 - o.Holdout) * float64(4*period)
			for key, want := range map[string]float64{"C/m/s": float64(5 * period), "U/m/s": float64(20 - 5*period), "S": s, "N": 20 - s} {
				mean, _, _, known := fit.summary(key)
				if !known || math.Abs(mean-want) > 0.05 {
					t.Errorf("%s = %.5f known %v, want %.2f", key, mean, known, want)
				}
			}
			if period == 2 {
				if _, _, _, known := fit.summary("U/m/old"); known || !strings.Contains(fit.Unknown["U/m/old"], "two historical periods") {
					t.Fatal("historical-only rule borrowed operating spend while current system spend existed")
				}
			}
		})
	}
}

func TestModelSelectedPeriodSpendKeepsCensoredIndices(t *testing.T) {
	watch1, watch2, withheld1, withheld2 := apiCost{known: true, usd: 2}, apiCost{known: true, usd: 5}, apiCost{known: true, usd: 3}, apiCost{known: true, usd: 7}
	rows := []clusterOutcome{
		{Cluster: "a", Period: 1, Agent: "m", Stimulus: "s", Arm: armDelivered, Status: statusCensored, USD: 10, Watching: &watch1, Operating: apiCost{known: true, usd: 6}},
		{Cluster: "system1", Period: 1, Status: statusComplete, USD: 40, Spend: apiCost{known: true, usd: 2}},
		{Cluster: "b", Period: 2, Agent: "m", Stimulus: "s", Arm: armDelivered, Status: statusCensored, USD: 20, Watching: &watch2, Operating: apiCost{known: true, usd: 15}},
		{Cluster: "system2", Period: 2, Status: statusComplete, USD: 50, Spend: apiCost{known: true, usd: 20}},
		{Cluster: "c", Period: 1, Agent: "m", Stimulus: "s", Arm: armWithheld, Status: statusComplete, USD: 30, Watching: &withheld1, Operating: withheld1},
		{Cluster: "d", Period: 2, Agent: "m", Stimulus: "s", Arm: armWithheld, Status: statusComplete, USD: 50, Watching: &withheld2, Operating: withheld2},
	}
	for _, period := range []int{1, 2} {
		d, err := newModelDesign(rows)
		if err != nil {
			t.Fatal(err)
		}
		d.predict(period)
		o := defaultModelOptions()
		o.Chains, o.Draws, o.TargetPeriod = 1, 4000, period
		fit := &modelFit{drawSet: drawSet{Draws: map[string][]float64{"G/m/s": make([]float64, o.Draws)}}, Unknown: map[string]string{}, completion: map[int][]float64{0: make([]float64, o.Draws), 2: make([]float64, o.Draws)}}
		for j := range o.Draws {
			fit.Draws["G/m/s"][j], fit.completion[0][j], fit.completion[2][j] = 60, 2, 3
		}
		// The treated mean is the completed cost of the period's delivered row.
		setTreated(fit, o.Draws, map[string]float64{"m/s": float64(10*2) + float64(period-1)*(20*3-10*2)})
		addSpend(rows, d, o, fit)
		want := 11.5
		if period == 2 {
			want = 41
		}
		mean, _, _, known := fit.summary("C/m/s")
		if !known || math.Abs(mean-want) > 0.12 {
			t.Errorf("period %d completed spend %.4f, want %.2f", period, mean, want)
		}
	}
}

func TestPredictiveSpendKeepsZeroAndUnknownPeriods(t *testing.T) {
	for _, high := range []float64{0, 10} {
		var rows []clusterOutcome
		for period := 1; period <= 2; period++ {
			n, spend := 200, 0.0
			if period == 2 {
				n, spend = 20, high
			}
			for i := range n {
				row := clusterOutcome{Cluster: fmt.Sprintf("%d/%d", period, i), Period: period, Agent: "m", Stimulus: "s", Arm: armDelivered, Status: statusComplete, USD: 1, Operating: apiCost{known: true, usd: spend}}
				rows = append(rows, row, clusterOutcome{Cluster: row.Cluster, Period: period, Status: statusComplete, USD: 1, Spend: apiCost{known: true, usd: spend}})
			}
		}
		d, err := newModelDesign(rows)
		if err != nil {
			t.Fatal(err)
		}
		d.predict(3)
		o := defaultModelOptions()
		o.Chains, o.Draws, o.Holdout = 1, 2000, 0.25
		fit := &modelFit{drawSet: drawSet{Draws: map[string][]float64{"G/m/s": make([]float64, o.Draws), "N/gross": make([]float64, o.Draws)}}, Unknown: map[string]string{}}
		setTreated(fit, o.Draws, map[string]float64{"m/s": 1, "": 1})
		addSpend(rows, d, o, fit)
		zero := 0
		for _, value := range fit.Draws["C/m/s"] {
			if value == 0 {
				zero++
			} else if math.Abs(value-high) > 1e-10 {
				t.Fatalf("nonnegative empirical prediction invented a value %.6f", value)
			}
		}
		if high == 0 && zero != o.Draws {
			t.Fatal("known-zero expense became a positive forecast")
		}
		if high > 0 && (zero < 850 || zero > 1150) {
			t.Fatalf("unequal cluster counts erased zero-period mass: %d", zero)
		}
		rows[0].Operating = apiCost{}
		rows[1].Spend = apiCost{}
		addSpend(rows, d, o, fit)
		if len(fit.Draws["C/m/s"]) != 0 || len(fit.Draws["N"]) != 0 || fit.Unknown["U/m/s"] == "" || fit.Unknown["S"] == "" {
			t.Fatal("unknown historical expense was dropped from predictive support")
		}
		rows[0].Operating = apiCost{known: true, usd: -1}
		rows[1].Spend = apiCost{known: true, usd: -1}
		addSpend(rows, d, o, fit)
		if len(fit.Draws["C/m/s"]) != 0 || len(fit.Draws["N"]) != 0 || fit.Unknown["S"] == "" {
			t.Fatal("invalid known historical expense became a forecast")
		}
	}
}

func TestPredictiveSpendUsesNoFuturePeriods(t *testing.T) {
	rows := []clusterOutcome{{Cluster: "past1", Period: 1, Agent: "m", Stimulus: "s", Arm: armDelivered, Status: statusComplete, USD: 1, Operating: apiCost{known: true, usd: 1}},
		{Cluster: "past2", Period: 2, Agent: "m", Stimulus: "s", Arm: armDelivered, Status: statusComplete, USD: 1, Operating: apiCost{known: true, usd: 10}},
		{Cluster: "future", Period: 4, Agent: "m", Stimulus: "s", Arm: armDelivered, Status: statusComplete, USD: 1, Operating: apiCost{known: true, usd: 1000}}}
	d, err := newModelDesign(rows)
	if err != nil {
		t.Fatal(err)
	}
	d.predict(3)
	o := defaultModelOptions()
	o.Chains, o.Draws = 1, 400
	fit := &modelFit{drawSet: drawSet{Draws: map[string][]float64{"G/m/s": make([]float64, o.Draws)}}, Unknown: map[string]string{}}
	setTreated(fit, o.Draws, map[string]float64{"m/s": 1})
	addSpend(rows, d, o, fit)
	if len(fit.Draws["C/m/s"]) != o.Draws {
		t.Fatal("no predictive spend")
	}
	for _, value := range fit.Draws["C/m/s"] {
		if math.Abs(value-1) > 1e-10 && math.Abs(value-10) > 1e-10 {
			t.Fatalf("future data filled a historical prediction: %.2f", value)
		}
	}
}

// TestPredictiveSpendKeepsCensorCompletionDrawPairing: a truncated row's
// watching spend is completed by its own completion factor of the same draw.
// Each source period has one row, so the bootstrap mean is that row's
// completed watching spend (its active spend is zero).
func TestPredictiveSpendKeepsCensorCompletionDrawPairing(t *testing.T) {
	watchA, watchB := apiCost{known: true, usd: 1}, apiCost{known: true, usd: 10}
	rows := []clusterOutcome{
		{Cluster: "a", Period: 1, Agent: "m", Stimulus: "s", Arm: armDelivered, Status: statusCensored, USD: 10, Operating: watchA, Watching: &watchA},
		{Cluster: "sys1", Period: 1, Status: statusComplete, USD: 40, Spend: apiCost{known: true}},
		{Cluster: "b", Period: 2, Agent: "m", Stimulus: "s", Arm: armDelivered, Status: statusCensored, USD: 20, Operating: watchB, Watching: &watchB},
		{Cluster: "sys2", Period: 2, Status: statusComplete, USD: 50, Spend: apiCost{known: true}},
	}
	d, err := newModelDesign(rows)
	if err != nil {
		t.Fatal(err)
	}
	d.predict(3)
	o := defaultModelOptions()
	o.Chains, o.Draws, o.TargetPeriod = 1, 400, 3
	fit := &modelFit{drawSet: drawSet{Draws: map[string][]float64{"G/m/s": make([]float64, o.Draws)}}, Unknown: map[string]string{}, completion: map[int][]float64{0: make([]float64, o.Draws), 2: make([]float64, o.Draws)}}
	for j := range o.Draws {
		fit.completion[0][j], fit.completion[2][j] = 2+float64(j)/400, 3+float64(j)/200
	}
	setTreated(fit, o.Draws, map[string]float64{"m/s": 50})
	addSpend(rows, d, o, fit)
	if len(fit.Draws["C/m/s"]) != o.Draws {
		t.Fatal("completed history produced no predictive spend")
	}
	for j, cost := range fit.Draws["C/m/s"] {
		a, b := fit.completion[0][j], 10*fit.completion[2][j]
		if math.Abs(cost-a) > 1e-10 && math.Abs(cost-b) > 1e-10 {
			t.Fatalf("draw %d mixed completion indices or posterior draws: %.6f, want %.6f or %.6f", j, cost, a, b)
		}
	}
}

// setTreated gives a synthetic fit constant treated arm means (the cost
// model's draws that the spend rate multiplies), keyed by rule and "" for
// the system.
func setTreated(fit *modelFit, n int, means map[string]float64) {
	fit.treated = map[string][]float64{}
	for name, mean := range means {
		fit.treated[name] = make([]float64, n)
		for j := range n {
			fit.treated[name][j] = mean
		}
	}
}

// An outcome cut short before any cost was observed has no cost to complete
// its spend from: the rate and the watching mean are taken over the others,
// and the comparison's spend stays known.
func TestModelSpendLeavesOutAnOutcomeCutShortAtZero(t *testing.T) {
	watch, withheld, none := apiCost{known: true, usd: 2}, apiCost{known: true, usd: 3}, apiCost{known: true}
	rows := []clusterOutcome{
		{Cluster: "a", Period: 1, Agent: "m", Stimulus: "s", Arm: armDelivered, Status: statusCensored, USD: 10, Watching: &watch, Operating: apiCost{known: true, usd: 6}},
		{Cluster: "system1", Period: 1, Status: statusComplete, USD: 40, Spend: apiCost{known: true, usd: 2}},
		{Cluster: "c", Period: 1, Agent: "m", Stimulus: "s", Arm: armWithheld, Status: statusComplete, USD: 30, Watching: &withheld, Operating: withheld},
	}
	spend := func(rows []clusterOutcome) (float64, bool) {
		d, err := newModelDesign(rows)
		if err != nil {
			t.Fatal(err)
		}
		d.predict(1)
		o := defaultModelOptions()
		o.Chains, o.Draws, o.TargetPeriod = 1, 4000, 1
		fit := &modelFit{drawSet: drawSet{Draws: map[string][]float64{"G/m/s": make([]float64, o.Draws)}}, Unknown: map[string]string{}, completion: map[int][]float64{0: make([]float64, o.Draws)}}
		for j := range o.Draws {
			fit.Draws["G/m/s"][j], fit.completion[0][j] = 60, 2
		}
		setTreated(fit, o.Draws, map[string]float64{"m/s": 20})
		addSpend(rows, d, o, fit)
		mean, _, _, known := fit.summary("C/m/s")
		if !known {
			t.Fatalf("spend unknown: %q", fit.Unknown["C/m/s"])
		}
		return mean, known
	}
	want, _ := spend(rows)
	cut := clusterOutcome{Cluster: "z", Period: 1, Agent: "m", Stimulus: "s", Arm: armDelivered, Status: statusCensored, Watching: &none, Operating: none}
	got, _ := spend(append(slices.Clone(rows), cut))
	if math.Abs(got-want) > 0.12 {
		t.Fatalf("spend with an outcome cut short at zero = %.4f, want %.4f as without it", got, want)
	}
}
