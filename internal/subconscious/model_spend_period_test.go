package subconscious

import (
	"fmt"
	"math"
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
			addSpend(rows, d, o, fit)
			if target == 3 {
				for _, key := range []string{"C/m/s", "U/m/s", "S", "N"} {
					if _, _, _, known := fit.summary(key); known || !strings.Contains(fit.Unknown[key], "selected period") {
						t.Errorf("unseen-period %s borrowed past spend: %+v", key, fit)
					}
				}
				return
			}
			period := target
			if period == 0 {
				period = 2
			}
			for key, want := range map[string]float64{"C/m/s": float64(5 * period), "U/m/s": float64(20 - 5*period), "S": float64(2 * period), "N": float64(20 - 2*period)} {
				mean, _, _, known := fit.summary(key)
				if !known || math.Abs(mean-want) > 0.05 {
					t.Errorf("%s = %.5f known %v, want %.2f", key, mean, known, want)
				}
			}
			if period == 2 {
				if _, _, _, known := fit.summary("U/m/old"); known || !strings.Contains(fit.Unknown["U/m/old"], "selected period") {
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
