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
	got, meanVariance, ok := censoredNormalVariance(values, censored)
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
	best, bestMu, bestS := math.Inf(1), 0.0, 0.0
	for mu := -0.5; mu <= 0.5; mu += 0.001 {
		for s := 0.8; s <= 2.0; s += 0.0005 {
			if v := nll(mu, s); v < best {
				best, bestMu, bestS = v, mu, s
			}
		}
	}
	want := bestS * bestS * 60 / 59
	if math.Abs(got-want) > 0.003 {
		t.Errorf("Tobit variance %.5f, grid maximum %.5f", got, want)
	}
	eps := 1e-4
	h00 := (nll(bestMu+eps, bestS) - 2*best + nll(bestMu-eps, bestS)) / (eps * eps)
	h11 := (nll(bestMu, bestS*math.Exp(eps)) - 2*best + nll(bestMu, bestS*math.Exp(-eps))) / (eps * eps)
	h01 := (nll(bestMu+eps, bestS*math.Exp(eps)) - nll(bestMu+eps, bestS*math.Exp(-eps)) -
		nll(bestMu-eps, bestS*math.Exp(eps)) + nll(bestMu-eps, bestS*math.Exp(-eps))) / (4 * eps * eps)
	wantMeanVariance := (h11 - 2*want*h01 + want*want*h00) / (h00*h11 - h01*h01)
	if math.Abs(meanVariance-wantMeanVariance) > 1e-4 {
		t.Errorf("Tobit mean variance %.6f, grid likelihood curvature %.6f", meanVariance, wantMeanVariance)
	}
	exact := make([]bool, len(values))
	if asBounds, _, _ := censoredNormalVariance(values, exact); !(got > asBounds) {
		t.Errorf("Tobit variance %.5f not above bounds taken as exact %.5f", got, asBounds)
	}
	if v, meanVariance, _ := censoredNormalVariance(values[:5], exact[:5]); math.Abs(v-stat.Variance(values[:5], nil)) > 1e-12 || meanVariance != v/5+v*v/8 {
		t.Errorf("uncensored variance %.6f, mean variance %.6f", v, meanVariance)
	}
}

func TestCensoredNormalMeanVarianceIncludesJointScaleInformation(t *testing.T) {
	hazard := math.Sqrt(2 / math.Pi)
	var values []float64
	var censored []bool
	for i := range 80 {
		value := 0.0
		if i < 40 {
			value = -hazard + float64(2*(i%2)-1)*math.Sqrt(1-2/math.Pi)
		}
		values, censored = append(values, value), append(censored, i >= 40)
	}
	v, meanVariance, ok := censoredNormalVariance(values, censored)
	wantV := 80.0 / 79
	wantMeanVariance := (2 + 2*wantV*hazard + wantV*wantV*(1+2/math.Pi)) / (40 * (2 + 2/math.Pi))
	if !ok || math.Abs(v-80.0/79) > 1e-6 || math.Abs(meanVariance-wantMeanVariance) > 1e-6 {
		t.Fatalf("variance %v, mean variance %v, ok %v; want %v and %v", v, meanVariance, ok, 80.0/79, wantMeanVariance)
	}
	for _, tc := range []struct {
		values   []float64
		censored []bool
	}{
		{[]float64{0, 1}, []bool{true, true}},
		{[]float64{0, 1}, []bool{false, true}},
		{[]float64{0, 0, 1}, []bool{false, false, true}},
	} {
		if _, _, ok := censoredNormalVariance(tc.values, tc.censored); ok {
			t.Errorf("underidentified arm reported information: %v, %v", tc.values, tc.censored)
		}
	}
}

func TestPowerCensoredOutcomesCarryLessMeanInformation(t *testing.T) {
	for _, system := range []bool{false, true} {
		t.Run(fmt.Sprintf("system=%v", system), func(t *testing.T) {
			hazard := math.Sqrt(2 / math.Pi)
			var outcomes []clusterOutcome
			for arm := range 2 {
				for i := range 80 {
					logCost, status := 0.0, statusCensored
					if i < 40 {
						logCost, status = -hazard+float64(2*(i%2)-1)*math.Sqrt(1-2/math.Pi), statusComplete
					}
					row := clusterOutcome{Cluster: fmt.Sprintf("%d/%d", arm, i), Period: 1, Agent: "m", Stimulus: "s",
						Arm: armWithheld, Status: status, USD: math.Exp(logCost)}
					if arm == 1 {
						row.Arm = armDelivered
					}
					if system {
						row.Agent, row.Stimulus, row.Holdout = "", "", arm == 0
					}
					outcomes = append(outcomes, row)
				}
			}
			s := defaultCheckSettings()
			s.SensitivityMargin = .8
			d := newCheckData(outcomes, nil, s)
			scope := d.scopes[0]
			if !system {
				scope = d.scopes[1]
			}
			got := d.power(scope)
			v := 80.0 / 79
			meanVariance := (2 + 2*v*hazard + v*v*(1+2/math.Pi)) / (40 * (2 + 2/math.Pi))
			want := math.Expm1((1.959963984540054 + 0.8416212335729143) * math.Sqrt(2*meanVariance))
			if got.Status != checkFail || math.Abs(got.Evidence["minimum detectable relative change"]-want) > 1e-5 || got.Evidence["censored outcomes"] != 80 {
				t.Fatalf("power %+v; want fail with detectable change %v", got, want)
			}
			fullInformation := math.Expm1((1.959963984540054 + 0.8416212335729143) * math.Sqrt(2*(v/80+v*v/158)))
			if fullInformation >= .8 || want <= .8 {
				t.Fatalf("fixture does not cross the decision boundary: full information %v, censored %v", fullInformation, want)
			}
		})
	}
}
