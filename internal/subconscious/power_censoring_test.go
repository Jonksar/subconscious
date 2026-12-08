package subconscious

import (
	"fmt"
	"math"
	"testing"

	"gonum.org/v1/gonum/stat"
)

// TestPowerDoesNotTreatCensoredBoundsAsExactCosts: censored bounds next to
// complete costs that are all equal leave the log-cost scale unidentified, so
// power is not shown rather than read from the bounds.
func TestPowerDoesNotTreatCensoredBoundsAsExactCosts(t *testing.T) {
	for _, system := range []bool{false, true} {
		for _, censoredArm := range []int{0, 1, 2} {
			for _, censoredCount := range []int{1, 20} {
				t.Run(fmt.Sprintf("system=%v/arm=%d/count=%d", system, censoredArm, censoredCount), func(t *testing.T) {
					d := balanceFixture(t, 200, nil, func(arm, cluster int, row *clusterOutcome, extra map[string]any) {
						if system {
							row.Agent, row.Stimulus, row.Holdout = "", "", arm == 0
						}
						if cluster < censoredCount && (arm == censoredArm || censoredArm == 2) {
							row.Status = statusCensored
						}
					})
					scope := d.scopes[0]
					if !system {
						scope = d.scopes[1]
					}
					got := d.power(scope)
					if got.Status != checkNotShown {
						t.Fatalf("censored lower bounds showed cost power: %+v", got)
					}
					if _, ok := got.Evidence["minimum detectable relative change"]; ok {
						t.Fatalf("reported a detectable change from lower bounds: %+v", got)
					}
					if ok, _ := trusted([]checkResult{got}, scope.keep[0]); ok {
						t.Fatalf("censored power left the decision trusted: %+v", got)
					}
					for i := range d.outcomes {
						if d.outcomes[i].Status == statusCensored {
							d.outcomes[i].Status, d.outcomes[i].USD = statusComplete, math.Exp(8)
						}
					}
					p := float64(censoredCount) / 200
					variance := 200.0 / 199 * p * (1 - p) * 64
					meanVariance := variance/200 + variance*variance/398
					if censoredArm == 2 {
						meanVariance *= 2
					}
					want := math.Expm1((1.959963984540054 + 0.8416212335729143) * math.Sqrt(meanVariance))
					got = d.power(scope)
					if got.Status != checkFail || math.Abs(got.Evidence["minimum detectable relative change"]-want) > 1e-10 {
						t.Fatalf("completed tail: %+v, want fail with detectable change %v", got, want)
					}
					for i := range d.outcomes {
						d.outcomes[i].USD = 1
					}
					if got := d.power(scope); got.Status != checkPass || got.Evidence["minimum detectable relative change"] != 0 {
						t.Fatalf("uncensored constant costs lost power: %+v", got)
					}
				})
			}
		}
	}
}

func TestPowerCensoringUsesSelectedEvidencePeriods(t *testing.T) {
	for _, system := range []bool{false, true} {
		for _, tc := range []struct {
			name       string
			target     int
			lastPeriod int
			want       checkStatus
		}{
			{"explicit earlier", 1, 3, checkPass},
			{"current censored", 2, 3, checkNotShown},
			{"current complete", 3, 3, checkPass},
			{"predictive censored", 4, 3, checkNotShown},
			{"predictive excludes stale censoring", 5, 4, checkPass},
		} {
			t.Run(fmt.Sprintf("system=%v/%s", system, tc.name), func(t *testing.T) {
				d := balanceFixture(t, 200*tc.lastPeriod, nil, func(arm, cluster int, row *clusterOutcome, extra map[string]any) {
					row.Period = 1 + cluster/200
					if system {
						row.Agent, row.Stimulus, row.Holdout = "", "", arm == 0
					}
					if row.Period == 2 && arm == 1 && cluster%200 == 0 {
						row.Status = statusCensored
					}
				})
				d.s.Model.TargetPeriod = tc.target
				scope := d.scopes[0]
				if !system {
					scope = d.scopes[1]
				}
				if got := d.power(scope); got.Status != tc.want {
					t.Fatalf("%+v, want %s", got, tc.want)
				}
			})
		}
	}
}

// TestCensoredNormalVarianceMatchesGridMaximum: the Tobit variance equals the
// maximum of the censored log likelihood found by a fine grid, is wider than
// the variance of the bounds taken as exact, and with no censoring is the
// sample variance.
func TestCensoredNormalVarianceMatchesGridMaximum(t *testing.T) {
	var values []float64
	var censored []bool
	for i := range 60 {
		z := -2.2 + 4.4*float64(i)/59
		values, censored = append(values, z), append(censored, false)
		if i >= 45 && i%2 == 0 {
			values[i], censored[i] = z-0.7, true // a long window cut short: a bound below the value
		}
	}
	got, ok := censoredNormalVariance(values, censored)
	if !ok {
		t.Fatal("no variance")
	}
	nll := func(mu, s float64) float64 {
		total := 0.0
		for i, v := range values {
			z := (v - mu) / s
			if censored[i] {
				total -= math.Log(0.5 * math.Erfc(z/math.Sqrt2))
			} else {
				total += 0.5*z*z + math.Log(s)
			}
		}
		return total
	}
	best, bestS := math.Inf(1), 0.0
	for mu := -0.5; mu <= 0.5; mu += 0.001 {
		for s := 0.8; s <= 2.0; s += 0.0005 {
			if v := nll(mu, s); v < best {
				best, bestS = v, s
			}
		}
	}
	want := bestS * bestS * 60 / 59
	if math.Abs(got-want) > 0.003 {
		t.Errorf("Tobit variance %.5f, grid maximum %.5f", got, want)
	}
	exact := make([]bool, len(values))
	if asBounds, _ := censoredNormalVariance(values, exact); !(got > asBounds) {
		t.Errorf("Tobit variance %.5f not above bounds taken as exact %.5f", got, asBounds)
	}
	if v, _ := censoredNormalVariance(values[:5], exact[:5]); math.Abs(v-stat.Variance(values[:5], nil)) > 1e-12 {
		t.Errorf("uncensored variance %.6f", v)
	}
}
