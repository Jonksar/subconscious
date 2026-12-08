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
// treated row is truncated, so only the treated shift dB moves the call.
// Holding the completion factors fixed (which leaves the rule's completed
// watching spend unshifted) or holding the whole spend fixed gives a different
// point, so the check must re-evaluate both.
func TestSensitivityTippingPointMatchesBruteForceSpend(t *testing.T) {
	var outcomes []clusterOutcome
	watch := apiCost{known: true, usd: 0.08}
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
			rule.Arm, rule.Status, rule.USD, rule.Operating.usd, rule.Watching = armDelivered, statusCensored, 2, 0.48, &watch
			if c%2 == 1 {
				rule.USD, rule.Operating.usd = 1, 0.18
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
	// fitAt is the reporting fit shifted by shift·unit (unit 1) on the treated
	// arm's truncated rows, optionally leaving the completion factors or the
	// treated mean unshifted.
	fitAt := func(shift float64, shiftCompletion, shiftTreated bool) *modelFit {
		fit := &modelFit{Seed: o.Seed, drawSet: drawSet{Draws: map[string][]float64{}}, Unknown: map[string]string{}, completion: map[int][]float64{}}
		fit.Draws["G/m/s"], fit.Draws["N/gross"] = make([]float64, n), make([]float64, n)
		for j := range n {
			fit.Draws["G/m/s"][j], fit.Draws["N/gross"][j] = 0.5, 0.45
		}
		for i, row := range outcomes {
			if row.Status == statusCensored {
				fit.completion[i] = make([]float64, n)
				for j := range n {
					fit.completion[i][j] = factor(row)
					if shiftCompletion {
						fit.completion[i][j] += shift / row.USD
					}
				}
			}
		}
		mean := treatedMean
		if shiftTreated {
			mean += shift
		}
		setTreated(fit, n, map[string]float64{"m/s": mean, "": mean})
		return fit
	}
	design, err := newModelDesign(outcomes)
	if err != nil {
		t.Fatal(err)
	}
	reporting := fitAt(0, true, true)
	addSpend(outcomes, design, o, reporting)
	s := quickCheckSettings()
	s.Model, s.Fit = o, reporting
	d := newCheckData(outcomes, nil, s)
	for _, tc := range []struct {
		scope, utility string
		scale          float64
	}{{"m/s", "U/m/s", 1}, {"system", "N", 1 - o.Holdout}} {
		t.Run(tc.scope, func(t *testing.T) {
			i := slices.IndexFunc(d.scopes, func(sc checkScope) bool { return sc.name == tc.scope })
			if i < 0 {
				t.Fatal("no scope")
			}
			got := d.sensitivity(d.scopes[i])
			// tipping finds the smallest delivered shift that withdraws the
			// keep, by a scan on a 0.001 grid and bisection.
			tipping := func(shiftCompletion, shiftTreated bool) float64 {
				call := func(shift float64) call {
					fit := fitAt(shift, shiftCompletion, shiftTreated)
					addSpend(outcomes, design, o, fit)
					utility := slices.Clone(fit.Draws[tc.utility])
					for j := range utility {
						// The gross saving falls by the shift times the
						// treated arm's incomplete share, which is 1.
						utility[j] -= tc.scale * shift
					}
					return decide(utility, s.Keep, s.Retire)
				}
				if call(0) != callKeep {
					t.Fatal("fixture does not keep")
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
				return hi
			}
			want := tipping(true, true)
			fixedSpend := tipping(false, false)
			t.Logf("%s: check %.6f at (%.6f, %.6f); brute force %.6f; spend held fixed %.6f",
				tc.scope, got.Evidence["tipping shift"], got.Evidence["tipping withheld"], got.Evidence["tipping delivered"], want, fixedSpend)
			if got.Evidence["call"] != float64(callKeep) || math.Abs(got.Evidence["tipping shift"]-want) > 1e-4 ||
				math.Abs(got.Evidence["tipping delivered"]-want) > 1e-3 {
				t.Errorf("tipping point %.6f (delivered %.6f), brute force %.6f: %+v", got.Evidence["tipping shift"], got.Evidence["tipping delivered"], want, got)
			}
			if math.Abs(fixedSpend-want) < 1e-3 {
				t.Errorf("fixture does not separate re-evaluated spend %.6f from fixed spend %.6f", want, fixedSpend)
			}
			if tc.scope == "m/s" {
				if fixedCompletion := tipping(false, true); math.Abs(fixedCompletion-want) < 1e-4 {
					t.Errorf("fixture does not separate shifted completion %.6f from fixed completion %.6f", want, fixedCompletion)
				}
			}
		})
	}
}
