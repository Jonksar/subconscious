package subconscious

import (
	"fmt"
	"math"
	"reflect"
	"testing"
)

func TestModelDeliveredOperatingCostMatchesGainDenominator(t *testing.T) {
	for _, watching := range []bool{false, true} {
		t.Run(fmt.Sprintf("watching-%t", watching), func(t *testing.T) {
			var rows []clusterOutcome
			for i := range 200 {
				row := clusterOutcome{Cluster: fmt.Sprintf("c%d", i), Agent: "m", Stimulus: "s", Arm: armDelivered,
					Status: statusComplete, USD: 20, Operating: apiCost{known: true, usd: 10}}
				if i >= 140 {
					row.Arm, row.Operating.usd = armWithheld, 0
				}
				if watching {
					watch := apiCost{known: true, usd: 2}
					if row.Arm == armWithheld {
						watch.usd = 4
					}
					row.Watching = &watch
					row.Operating.usd += watch.usd
				}
				rows = append(rows, row)
			}
			d, err := newModelDesign(rows)
			if err != nil {
				t.Fatal(err)
			}
			o := defaultModelOptions()
			o.Chains, o.Draws = 1, 1000
			gain := make([]float64, o.Draws)
			for i := range gain {
				gain[i] = 8
			}
			fit := &modelFit{drawSet: drawSet{Draws: map[string][]float64{"G/m/s": gain}}, Unknown: map[string]string{}}
			addSpend(rows, d, o, fit)
			wantC, wantU, tolerance := 10.0, -2.0, 1e-10
			if watching {
				wantC, wantU, tolerance = 12.6, -4.6, 0.02
			}
			for name, want := range map[string]float64{"C/m/s": wantC, "U/m/s": wantU} {
				mean, _, _, known := fit.summary(name)
				if !known || math.Abs(mean-want) > tolerance {
					t.Errorf("%s = %.6f (%t), want %.2f", name, mean, known, want)
				}
			}
		})
	}
}

func TestModelInvalidOperatingSplitLeavesUtilityUnknown(t *testing.T) {
	for _, tc := range []struct {
		name      string
		operating apiCost
		watching  *apiCost
	}{
		{"unknown operating", apiCost{}, nil},
		{"unknown watching", apiCost{known: true, usd: 10}, &apiCost{}},
		{"negative watching", apiCost{known: true, usd: 10}, &apiCost{known: true, usd: -1}},
		{"watching exceeds operating", apiCost{known: true, usd: 10}, &apiCost{known: true, usd: 11}},
		{"nonfinite operating", apiCost{known: true, usd: math.Inf(1)}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rows := []clusterOutcome{{Cluster: "c", Agent: "m", Stimulus: "s", Arm: armDelivered,
				Status: statusComplete, USD: 20, Operating: tc.operating, Watching: tc.watching}}
			d, err := newModelDesign(rows)
			if err != nil {
				t.Fatal(err)
			}
			fit := &modelFit{drawSet: drawSet{Draws: map[string][]float64{"G/m/s": {8}}}, Unknown: map[string]string{}}
			o := defaultModelOptions()
			o.Chains, o.Draws = 1, 1
			addSpend(rows, d, o, fit)
			if _, _, _, known := fit.summary("U/m/s"); known || fit.Unknown["U/m/s"] == "" {
				t.Fatalf("invalid spend produced known utility: %+v", fit)
			}
		})
	}
}

func TestModelContrastsUseSelectedPeriod(t *testing.T) {
	obs := []obsRow{
		{Unit: "a", Block: 1, Child: "part", Parent: "family", Value: 1, Trials: 1},
		{Unit: "b", Block: 2, Child: "part", Parent: "family", Value: 1, Trials: 1},
		{Unit: "a", Block: 1, Value: 1, Trials: 1},
		{Unit: "b", Block: 2, Value: 1, Trials: 1},
	}
	d, err := newDesign(obs)
	if err != nil {
		t.Fatal(err)
	}
	cost := multilevelTruth{Children: []string{"part"}, Blocks: []int{1, 2, 3}, Block: []float64{0, math.Log(2), math.Log(3)},
		Alpha: math.Log(100), AlphaOverall: math.Log(200), Base: []float64{0}, Lambda: []float64{0},
		Effect: []float64{math.Log(2), math.Log(4), math.Log(2)}, OverallEffect: []float64{math.Log(4), math.Log(2), math.Log(3)}}
	accept := logisticTruth{Children: []string{"part"}, Blocks: []int{1, 2, 3}, Block: []float64{0, math.Log(3), math.Log(9)},
		Base: []float64{0}, Effect: []float64{math.Log(3), -math.Log(3), math.Log(3)}, OverallEffect: []float64{-math.Log(3), math.Log(3), -math.Log(9)}}
	for _, tc := range []struct {
		period                                                       int
		childCost, overallCost, childProbability, overallProbability float64
	}{
		{1, 50, 150, 0.25, -0.25},
		{2, 150, 200, -0.25, 0.15},
		{3, 150, 400, 0.0642857142857143, -0.4},
	} {
		d.predict(tc.period)
		for name, got := range armMeanContrasts(d, cost) {
			want := tc.childCost
			if name == "" {
				want = tc.overallCost
			}
			if math.Abs(got-want) > 1e-9 {
				t.Errorf("period %d cost %q = %.9f, want %.9f", tc.period, name, got, want)
			}
		}
		for name, got := range probabilityContrasts(d, accept) {
			want := tc.childProbability
			if name == "" {
				want = tc.overallProbability
			}
			if math.Abs(got-want) > 1e-9 {
				t.Errorf("period %d acceptance %q = %.9f, want %.9f", tc.period, name, got, want)
			}
		}
	}
}

func TestStatisticalContrastsAreInvariantToGroupLabels(t *testing.T) {
	contrasts := func(child, parent, unit, stratum string) [2]map[string]float64 {
		rows := []obsRow{{Unit: unit, Stratum: stratum, Block: 7, Child: child, Parent: parent, Value: 10},
			{Unit: unit, Stratum: stratum, Block: 7, Value: 20}}
		d, err := newDesign(rows)
		if err != nil {
			t.Fatal(err)
		}
		cost := multilevelTruth{Children: []string{child}, Blocks: []int{7}, Block: []float64{0}, Base: []float64{0},
			Alpha: math.Log(10), AlphaOverall: math.Log(20), Effect: []float64{math.Log(2)}, Lambda: []float64{0}, OverallEffect: []float64{math.Log(4)}}
		accept := logisticTruth{Children: []string{child}, Blocks: []int{7}, Block: []float64{0}, Base: []float64{0},
			Effect: []float64{math.Log(3)}, OverallEffect: []float64{math.Log(3)}}
		c, a := armMeanContrasts(d, cost), probabilityContrasts(d, accept)
		return [2]map[string]float64{{"part": c[child], "overall": c[""]}, {"part": a[child], "overall": a[""]}}
	}
	want := contrasts("part-a", "family-a", "unit-a", "site-a")
	got := contrasts("part-z", "family-z", "unit-z", "site-z")
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("relabelled contrasts = %v, want %v", got, want)
	}
	for key, value := range want[0] {
		expected := 5.0
		if key == "overall" {
			expected = 15
		}
		if math.Abs(value-expected) > 1e-10 || math.Abs(want[1][key]-0.25) > 1e-10 {
			t.Errorf("reference contrast %q = %v", key, want)
		}
	}
}

func TestModelInputHashDistinguishesTargetPeriod(t *testing.T) {
	rows := []clusterOutcome{{Cluster: "c", Status: statusComplete, USD: 1}}
	if hashModelInputs(rows, 1) == hashModelInputs(rows, 2) || hashModelInputs(rows, 0) != hashOutcomes(rows) {
		t.Fatal("target period identity was lost")
	}
}

func TestModelUnobservedPeriodRetainsPredictiveSpread(t *testing.T) {
	p := fixedSim(160, 1, testRules(1, 1), 0.8)
	p.Holdout, p.Withhold, p.Features = 0.5, 0.5, 0
	p.Cost.Sigma, p.Cost.SigmaOverall = 0.15, 0.15
	p.Cost.UnitSD, p.Cost.CellSD = 0.03, 0.03
	o := testModelOptions(23)
	o.Warmup, o.Draws, o.SkipAcceptance = 600, 800, true
	o.Holdout, o.Priors.Period = p.Holdout, 0.8
	rows := simulate(p, 29)
	observed, err := fitModel(rows, o)
	if err != nil {
		t.Fatal(err)
	}
	o.TargetPeriod = 1
	predicted, err := fitModel(rows, o)
	if err != nil {
		t.Fatal(err)
	}
	minimumCV := 0.5 * math.Sqrt(math.Expm1(o.Priors.Period*o.Priors.Period))
	for _, name := range []string{"G/" + p.ruleNames()[0], "N/gross"} {
		_, oldLo, oldHi, oldKnown := observed.summary(name)
		mean, lo, hi, known := predicted.summary(name)
		if !oldKnown || !known || hi-lo <= 3*(oldHi-oldLo) {
			t.Errorf("%s observed interval [%.6f, %.6f], predicted [%.6f, %.6f]", name, oldLo, oldHi, lo, hi)
		}
		variance := 0.0
		for _, value := range predicted.Draws[name] {
			variance += (value - mean) * (value - mean) / float64(len(predicted.Draws[name]))
		}
		cv := math.Sqrt(variance) / math.Abs(mean)
		if !(cv > minimumCV) {
			t.Errorf("%s predictive coefficient of variation %.6f, want above %.6f", name, cv, minimumCV)
		}
	}
}
