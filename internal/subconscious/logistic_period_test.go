package subconscious

import (
	"fmt"
	"reflect"
	"testing"
)

func TestAcceptancePeriodEffectsPreserveHarmAndPredictiveUncertainty(t *testing.T) {
	t.Parallel()
	var rows []obsRow
	for period := range 2 {
		for cluster := range 80 {
			treated := cluster%2 == 0
			accepted, trials := 140, 200
			if treated {
				accepted = 190
			}
			if period == 1 {
				accepted, trials = 16, 20
				if treated {
					accepted = 8
				}
			}
			row := obsRow{Unit: fmt.Sprintf("p%d/c%03d", period, cluster), Stratum: "site", Block: period,
				Treated: treated, Value: 1, Successes: accepted, Trials: trials}
			child := row
			child.Parent, child.Child = "family", "part"
			oldOnly := row
			oldOnly.Parent, oldOnly.Child = "old-family", "past-only"
			if period == 1 {
				oldOnly.Successes, oldOnly.Trials = 0, 0
			}
			rows = append(rows, row, child, oldOnly)
		}
	}
	full, err := newDesign(rows)
	if err != nil {
		t.Fatal(err)
	}
	full.predict(1)
	future, err := newDesign(rows)
	if err != nil {
		t.Fatal(err)
	}
	future.predict(2)
	o := testModelOptions(47)
	o.Warmup, o.Draws, o.Priors.AcceptCluster = 600, 800, 0.1
	key := func(child string) string {
		if child == "" {
			return "overall"
		}
		return child
	}
	var observedFits, predictedFits [2]drawSet
	for i, centre := range []float64{0, o.Priors.scepticalCentre()} {
		t.Run(fmt.Sprintf("prior-%d", i), func(t *testing.T) {
			observedFits[i] = drawSet{Draws: map[string][]float64{}}
			if err := fitLogistic(full, o.Priors.accept(), centre, o.sampler(uint64(i+1)), key, &observedFits[i]); err != nil {
				t.Fatal(err)
			}
			predictedFits[i] = drawSet{Draws: map[string][]float64{}}
			if err := fitLogistic(future, o.Priors.accept(), centre, o.sampler(uint64(i+1)), key, &predictedFits[i]); err != nil {
				t.Fatal(err)
			}
			fit, prediction := modelFit{drawSet: observedFits[i]}, modelFit{drawSet: predictedFits[i]}
			for _, name := range []string{"overall", "part"} {
				mean, lo, hi, known := fit.summary(name)
				if !known || mean < -0.45 || mean > -0.30 || hi >= -0.20 {
					t.Errorf("%s current acceptance mean %.4f, upper90%% %.4f, known %v; observed contrast is -0.4", name, mean, hi, known)
				}
				_, futureLo, futureHi, predicted := prediction.summary(name)
				if !predicted || futureHi-futureLo <= 3*(hi-lo) || futureLo >= -0.1 || futureHi <= 0.1 {
					t.Errorf("%s unseen-period interval [%.4f, %.4f], observed [%.4f, %.4f], known %v", name, futureLo, futureHi, lo, hi, predicted)
				}
			}
		})
	}
	for _, name := range []string{"overall", "part"} {
		if got := scepticalGuard(observedFits[1].Draws[name], observedFits[0].Draws[name], .05, .95); got != verdictFailed {
			t.Errorf("%s observed harm guard = %v", name, got)
		}
		if got := scepticalGuard(predictedFits[1].Draws[name], predictedFits[0].Draws[name], .05, .95); got == verdictPassed {
			t.Errorf("%s uncertain future acceptance was certified safe", name)
		}
	}
}

func TestAcceptanceWithoutAnyEvidenceProducesNoContrast(t *testing.T) {
	for _, targetPresent := range []bool{false, true} {
		t.Run(fmt.Sprintf("target-rows-%t", targetPresent), func(t *testing.T) {
			rows := []obsRow{{Unit: "old-a", Block: 0, Value: 1},
				{Unit: "old-b", Block: 0, Value: 1, Treated: true}}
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
