package subconscious

import (
	"fmt"
	"math"
	"testing"
)

func TestOutcomeGuardsUseDecisionPeriodEvidence(t *testing.T) {
	for _, system := range []bool{false, true} {
		for _, name := range []string{"later work", "cohort agreement", "censored share", "missing share", "acceptance missing share", "arm balance", "placebo"} {
			if system && name == "placebo" {
				continue
			}
			t.Run(fmt.Sprintf("system=%v/%s", system, name), func(t *testing.T) {
				d := balanceFixture(t, 360, nil, func(arm, cluster int, row *clusterOutcome, extra map[string]any) {
					row.Period, row.USD = 1, 10000
					extra["later_tasks"], extra["cohort_usd"], extra["pre_usd"] = 10.0, 10000.0, 10000.0
					if cluster >= 300 {
						row.Period, row.USD = 2+(cluster-300)/30, 100-10*float64(arm)
						extra["later_tasks"], extra["cohort_usd"], extra["pre_usd"] = 10-10*float64(arm), 10+20*float64(arm), row.USD
						if name == "censored share" || name == "arm balance" && arm == 1 {
							row.Status = statusCensored
						}
						if name == "missing share" {
							row.Status = statusMissing
						}
					}
					if system {
						row.Agent, row.Stimulus, row.Holdout = "", "", arm == 0
					}
				})
				if name == "acceptance missing share" {
					for i, row := range d.outcomes {
						if row.Period > 1 {
							d.extra[i].MissingTasks = 9
						}
					}
				}
				scope := d.scopes[0]
				if !system {
					scope = d.scopes[1]
				}
				check := d.shares
				switch name {
				case "later work":
					check = d.laterWork
				case "cohort agreement":
					check = d.cohortAgreement
				case "arm balance":
					check = d.armBalance
				case "placebo":
					check = d.placebo
				}
				for _, period := range []int{3, 4, 1} {
					d.s.Model.TargetPeriod = period
					got, want := check(scope), checkFail
					if period == 1 {
						want = checkPass
					}
					if got.Status != want {
						t.Errorf("period %d: %+v, want %s", period, got, want)
					}
					if name == "cohort agreement" {
						margin := 9.5
						if period == 1 {
							margin = 1000
						}
						if math.Abs(got.Evidence["margin usd"]-margin) > 1e-8 {
							t.Errorf("period %d margin %v, want %v", period, got.Evidence["margin usd"], margin)
						}
					}
				}
			})
		}
	}
}

func TestOutcomeGuardsDoNotBorrowStaleCohorts(t *testing.T) {
	d := balanceFixture(t, 302, nil, func(arm, cluster int, row *clusterOutcome, extra map[string]any) {
		row.Period = 1
		extra["later_tasks"], extra["cohort_usd"] = 1.0, 1.0
		if cluster >= 300 {
			row.Period = cluster - 298
		}
	})
	for _, period := range []int{3, 4} {
		d.s.Model.TargetPeriod = period
		for _, check := range []func(checkScope) checkResult{d.shares, d.armBalance, d.laterWork, d.cohortAgreement, d.placebo, d.power} {
			if got := check(d.scopes[1]); got.Status != checkNotShown {
				t.Errorf("period %d stale cohorts satisfied guard: %+v", period, got)
			}
		}
	}
}

func TestPowerUsesDecisionPeriodEvidence(t *testing.T) {
	for _, system := range []bool{false, true} {
		t.Run(fmt.Sprintf("system=%v", system), func(t *testing.T) {
			d := balanceFixture(t, 360, nil, func(arm, cluster int, row *clusterOutcome, extra map[string]any) {
				row.Period = 1
				extra["later_tasks"] = 1.0
				if cluster >= 300 {
					row.Period, row.USD = 2+(cluster-300)/30, math.Exp(float64(2*(cluster%2)-1))
				}
				if system {
					row.Agent, row.Stimulus, row.Holdout = "", "", arm == 0
				}
			})
			scope := d.scopes[0]
			if !system {
				scope = d.scopes[1]
			}
			for _, period := range []int{3, 4, 1} {
				d.s.Model.TargetPeriod = period
				got, want := d.power(scope), checkFail
				n, relative := 30, 0.0
				if period == 4 {
					n = 60
				}
				if period == 1 {
					want = checkPass
				} else {
					normalQuantileSum := 1.959963984540054 + 0.8416212335729143
					logVariance := float64(n) / float64(n-1)
					relative = math.Expm1(normalQuantileSum * math.Sqrt(2*logVariance/float64(n)+logVariance*logVariance/float64(n-1)))
				}
				if got.Status != want || math.Abs(got.Evidence["minimum detectable relative change"]-relative) > 1e-10 {
					t.Errorf("period %d: %+v, want %s and detectable change %v", period, got, want, relative)
				}
			}
		})
	}
}
