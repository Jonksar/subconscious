package subconscious

import (
	"fmt"
	"reflect"
	"testing"
)

func TestAcceptanceCurrentHarmCannotBeHiddenBySafeHistory(t *testing.T) {
	var rows, current []obsRow
	for period := range 2 {
		clusters := 800
		if period == 1 {
			clusters = 80
		}
		for cluster := range clusters {
			treated := cluster%2 == 0
			accepted := 14
			if treated {
				accepted = 19
			}
			if period == 1 {
				accepted = 16
				if treated {
					accepted = 8
				}
			}
			row := obsRow{Unit: fmt.Sprintf("p%d/c%03d", period, cluster), Stratum: "site", Block: period,
				Treated: treated, Value: 1, Successes: accepted, Trials: 20}
			child := row
			child.Parent, child.Child = "family", "part"
			oldOnly := row
			oldOnly.Parent, oldOnly.Child = "old-family", "past-only"
			if period == 1 {
				oldOnly.Successes, oldOnly.Trials = 0, 0
				current = append(current, row, child, oldOnly)
			}
			rows = append(rows, row, child, oldOnly)
		}
	}
	full, err := newDesign(rows)
	if err != nil {
		t.Fatal(err)
	}
	full.predict(1)
	selected, err := newDesign(current)
	if err != nil {
		t.Fatal(err)
	}
	o := testModelOptions(47)
	o.Warmup, o.Draws, o.Priors.AcceptCluster = 600, 800, 0.1
	key := func(child string) string {
		if child == "" {
			return "overall"
		}
		return child
	}
	for i, centre := range []float64{0, o.Priors.scepticalCentre()} {
		t.Run(fmt.Sprintf("prior-%d", i), func(t *testing.T) {
			history := drawSet{Draws: map[string][]float64{}}
			if err := fitLogistic(full, o.Priors.accept(), centre, o.sampler(uint64(i+1)), key, &history); err != nil {
				t.Fatal(err)
			}
			currentOnly := drawSet{Draws: map[string][]float64{}}
			if err := fitLogistic(selected, o.Priors.accept(), centre, o.sampler(uint64(i+1)), key, &currentOnly); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(history.Draws, currentOnly.Draws) {
				t.Fatal("historical safe cohorts changed selected-period acceptance draws")
			}
			if len(history.Draws["past-only"]) != 0 {
				t.Fatal("a scope without selected-period acceptance evidence produced a contrast")
			}
			fit := modelFit{drawSet: history}
			for _, name := range []string{"overall", "part"} {
				mean, _, hi, known := fit.summary(name)
				if !known || mean < -0.45 || mean > -0.30 || hi >= -0.20 {
					t.Errorf("%s current acceptance mean %.4f, upper90%% %.4f, known %v; observed contrast is -0.4", name, mean, hi, known)
				}
			}
		})
	}
}

func TestAcceptanceWithoutTargetEvidenceProducesNoContrast(t *testing.T) {
	for _, targetPresent := range []bool{false, true} {
		t.Run(fmt.Sprintf("target-rows-%t", targetPresent), func(t *testing.T) {
			rows := []obsRow{{Unit: "old-a", Block: 0, Value: 1, Trials: 20, Successes: 16},
				{Unit: "old-b", Block: 0, Value: 1, Treated: true, Trials: 20, Successes: 19}}
			if targetPresent {
				rows = append(rows, obsRow{Unit: "new", Block: 1, Value: 1})
			}
			d, err := newDesign(rows)
			if err != nil {
				t.Fatal(err)
			}
			d.predict(1)
			o := defaultModelOptions()
			draws := drawSet{Draws: map[string][]float64{"existing-cost": {42}}}
			if err := fitLogistic(d, o.Priors.accept(), 0, o.sampler(1), func(string) string { return "acceptance" }, &draws); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(draws.Draws, map[string][]float64{"existing-cost": {42}}) {
				t.Fatalf("missing acceptance evidence replaced or added draws: %v", draws.Draws)
			}
		})
	}
}
