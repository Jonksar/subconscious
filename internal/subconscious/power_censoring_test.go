package subconscious

import (
	"fmt"
	"math"
	"testing"
)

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
