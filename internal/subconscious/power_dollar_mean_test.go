package subconscious

import (
	"encoding/json"
	"fmt"
	"math"
	"testing"
)

func TestPowerAccountsForArmScaleUncertainty(t *testing.T) {
	for _, system := range []bool{false, true} {
		for _, tc := range []struct {
			name         string
			n            [2]int
			logVariance  [2]float64
			meanVariance float64
			want         checkStatus
		}{
			{"heavy tails", [2]int{10000, 10000}, [2]float64{4, 4}, 8.0/10000 + 16.0/9999, checkFail},
			{"unequal arms", [2]int{40, 160}, [2]float64{0.25, 4}, 0.25/40 + 0.0625/78 + 4.0/160 + 16.0/318, checkFail},
			{"swapped arms", [2]int{160, 40}, [2]float64{4, 0.25}, 0.25/40 + 0.0625/78 + 4.0/160 + 16.0/318, checkFail},
			{"low variance", [2]int{160, 160}, [2]float64{0.04, 0.04}, 0.08/160 + 0.0016/159, checkPass},
			{"constant arms", [2]int{40, 40}, [2]float64{}, 0, checkPass},
			{"withheld singleton", [2]int{1, 40}, [2]float64{4, 4}, 0, checkNotShown},
			{"delivered singleton", [2]int{40, 1}, [2]float64{4, 4}, 0, checkNotShown},
			{"relative change overflow", [2]int{2, 2}, [2]float64{5000, 5000}, 0, checkNotShown},
		} {
			t.Run(fmt.Sprintf("system=%v/%s", system, tc.name), func(t *testing.T) {
				var outcomes []clusterOutcome
				for arm := range 2 {
					for i := range tc.n[arm] {
						logCost := float64(2*(i%2)-1) * math.Sqrt(tc.logVariance[arm]*float64(tc.n[arm]-1)/float64(tc.n[arm]))
						row := clusterOutcome{Cluster: fmt.Sprintf("%d/%d", arm, i), Period: 1, Agent: "m", Stimulus: "s",
							Arm: armWithheld, Status: statusComplete, USD: math.Exp(logCost)}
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
				s.MinPerArm = 1
				d := newCheckData(outcomes, nil, s)
				scope := d.scopes[0]
				if !system {
					scope = d.scopes[1]
				}
				got := d.power(scope)
				if got.Status != tc.want {
					t.Fatalf("%+v, want %s", got, tc.want)
				}
				if tc.want != checkNotShown {
					want := math.Expm1((1.959963984540054 + 0.8416212335729143) * math.Sqrt(tc.meanVariance))
					if math.Abs(got.Evidence["minimum detectable relative change"]-want) > 1e-10 {
						t.Errorf("detectable change %v, want %v", got.Evidence["minimum detectable relative change"], want)
					}
				}
				if _, err := json.Marshal(got); err != nil {
					t.Errorf("power result does not serialize: %v", err)
				}
			})
		}
	}
}
