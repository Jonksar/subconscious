package subconscious

import (
	"fmt"
	"math"
	"slices"
	"testing"
)

// TestSensitivityTippingPointMatchesBruteForceSpend: the sensitivity check's
// tipping point for rule and system utility equals one found by brute force,
// which at each candidate shift rebuilds the shifted fit (each truncated row's
// completion factor grows by shift·unit/cost, the treated mean by shift·unit)
// and reruns the spend estimator. The untreated arm is complete and every
// treated row is truncated, so only the treated shift dB moves the call, and
// the truncated rows differ in cost and spend, so the spend rate changes with
// the shift and is not a linear function of it.
func TestSensitivityTippingPointMatchesBruteForceSpend(t *testing.T) {
	var outcomes []clusterOutcome
	for c := range 100 {
		cluster := fmt.Sprintf("c%03d", c)
		holdout := c < 40
		system := clusterOutcome{Cluster: cluster, Workspace: "w", Period: 1, Holdout: holdout, Status: statusComplete, USD: 1,
			Spend: apiCost{known: true}, Tasks: 1}
		if !holdout {
			system.Status, system.USD, system.Spend.usd = statusCensored, 2, 0.6
			if c%2 == 1 {
				system.USD, system.Spend.usd = 1, 0.1
			}
		}
		outcomes = append(outcomes, system)
		if holdout {
			continue
		}
		rule := clusterOutcome{Cluster: cluster, Workspace: "w", Period: 1, Agent: "m", Stimulus: "s", Arm: armWithheld,
			Status: statusComplete, USD: 1, Operating: apiCost{known: true}, Tasks: 1}
		if c >= 70 {
			rule.Arm, rule.Status, rule.USD, rule.Operating.usd = armDelivered, statusCensored, 2, 0.4
			if c%2 == 1 {
				rule.USD, rule.Operating.usd = 1, 0.1
			}
		}
		outcomes = append(outcomes, rule)
	}
	o := defaultModelOptions()
	o.Chains, o.Draws, o.Seed, o.Holdout = 1, 400, 29, 0.4
	n := o.Draws
	factor := func(row clusterOutcome) float64 {
		if row.USD == 2 {
			return 1.5
		}
		return 1.2
	}
	const treatedMean = 2.0
	base := func(shift float64) *modelFit {
		fit := &modelFit{Seed: o.Seed, drawSet: drawSet{Draws: map[string][]float64{}}, Unknown: map[string]string{}, completion: map[int][]float64{}}
		fit.Draws["G/m/s"], fit.Draws["N/gross"] = make([]float64, n), make([]float64, n)
		for j := range n {
			fit.Draws["G/m/s"][j], fit.Draws["N/gross"][j] = 0.5, 0.45
		}
		for i, row := range outcomes {
			if row.Status == statusCensored {
				fit.completion[i] = make([]float64, n)
				for j := range n {
					fit.completion[i][j] = factor(row) + shift/row.USD // unit is 1
				}
			}
		}
		setTreated(fit, n, map[string]float64{"m/s": treatedMean + shift, "": treatedMean + shift})
		return fit
	}
	design, err := newModelDesign(outcomes)
	if err != nil {
		t.Fatal(err)
	}
	reporting := base(0)
	addSpend(outcomes, design, o, reporting)
	s := quickCheckSettings()
	s.Model, s.Fit = o, reporting
	d := newCheckData(outcomes, nil, s)
	for _, tc := range []struct {
		scope, utility, gross string
		scale                 float64
	}{{"m/s", "U/m/s", "G/m/s", 1}, {"system", "N", "N/gross", 1 - o.Holdout}} {
		t.Run(tc.scope, func(t *testing.T) {
			i := slices.IndexFunc(d.scopes, func(sc checkScope) bool { return sc.name == tc.scope })
			if i < 0 {
				t.Fatal("no scope")
			}
			got := d.sensitivity(d.scopes[i])
			call := func(shift float64) call {
				fit := base(shift)
				addSpend(outcomes, design, o, fit)
				utility := slices.Clone(fit.Draws[tc.utility])
				for j := range utility {
					utility[j] -= tc.scale * shift // the gross saving falls by the shift times the treated arm's incomplete share, 1
				}
				return decide(utility, s.Keep, s.Retire)
			}
			if call(0) != callKeep || got.Evidence["call"] != float64(callKeep) {
				t.Fatalf("fixture does not keep: %+v", got)
			}
			lo, hi := 0.0, 0.0
			for step := 1; step <= 1000; step++ {
				if call(float64(step)/1000) != callKeep {
					lo, hi = float64(step-1)/1000, float64(step)/1000
					break
				}
			}
			if hi == 0 {
				t.Fatal("brute force found no tipping point")
			}
			for range 40 {
				mid := (lo + hi) / 2
				if call(mid) != callKeep {
					hi = mid
				} else {
					lo = mid
				}
			}
			// The linear scaling of the unit-shift change the check used to
			// make gives a different point.
			linear := 0.0
			{
				at := func(shift float64) []float64 {
					fit := base(shift)
					addSpend(outcomes, design, o, fit)
					return fit.Draws[tc.utility]
				}
				u0, u1 := at(0), at(1)
				utility := make([]float64, n)
				lo, hi := 0.0, 1.0
				for range 60 {
					mid := (lo + hi) / 2
					for j := range utility {
						utility[j] = u0[j] + mid*(u1[j]-u0[j]) - tc.scale*mid
					}
					if decide(utility, s.Keep, s.Retire) != callKeep {
						hi = mid
					} else {
						lo = mid
					}
				}
				linear = hi
			}
			t.Logf("%s: check %.6f at (%.6f, %.6f); brute force %.6f; linear scaling %.6f",
				tc.scope, got.Evidence["tipping shift"], got.Evidence["tipping withheld"], got.Evidence["tipping delivered"], hi, linear)
			if math.Abs(got.Evidence["tipping shift"]-hi) > 1e-4 || math.Abs(got.Evidence["tipping delivered"]-hi) > 1e-3 {
				t.Errorf("tipping point %.6f (delivered %.6f), brute force %.6f", got.Evidence["tipping shift"], got.Evidence["tipping delivered"], hi)
			}
			if math.Abs(linear-hi) < 1e-3 {
				t.Errorf("fixture does not separate the exact shift %.6f from linear scaling %.6f", hi, linear)
			}
		})
	}
}
