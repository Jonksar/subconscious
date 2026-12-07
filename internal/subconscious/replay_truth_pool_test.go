package subconscious

import (
	"math/rand/v2"
	"reflect"
	"slices"
	"testing"
)

func replayTruthSourceFixture() *checkData {
	watching := apiCost{known: true, usd: 1}
	var outcomes []clusterOutcome
	for _, source := range []struct {
		cluster          string
		usd, spend, cost float64
		holdout          bool
		arm, status      string
	}{
		{"a", 100, 8, 4, false, armDelivered, statusComplete},
		{"b", 200, 12, 8, false, armDelivered, statusComplete},
		{"withheld", 900, 10, 1, false, armWithheld, statusComplete},
		{"holdout", 1000, 0, 0, true, "", statusComplete},
		{"incomplete", 50, 5, 0, false, armDelivered, statusMissing},
	} {
		outcomes = append(outcomes, clusterOutcome{Cluster: source.cluster, Workspace: "workspace", Period: 3,
			USD: source.usd, Spend: apiCost{known: true, usd: source.spend}, Holdout: source.holdout, Status: statusComplete})
		if !source.holdout {
			outcomes = append(outcomes, clusterOutcome{Cluster: source.cluster, Workspace: "workspace", Period: 3,
				Agent: "m", Stimulus: "a", Arm: source.arm, USD: source.usd, Operating: apiCost{known: true, usd: source.cost},
				Watching: &watching, Status: source.status})
		}
	}
	return newCheckData(outcomes, nil, defaultCheckSettings())
}

func TestCalibrationTruthPoolExcludesSourceHoldoutAndWithheldCosts(t *testing.T) {
	d := replayTruthSourceFixture()
	for _, tc := range []struct {
		name string
		want []string
	}{
		{"system", []string{"a/", "a/m/a", "b/", "b/m/a", "withheld/", "withheld/m/a"}},
		{"m/a", []string{"a/", "a/m/a", "b/", "b/m/a"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var scope checkScope
			for _, candidate := range d.scopes {
				if candidate.name == tc.name {
					scope = candidate
				}
			}
			pool, source, excluded := d.replayPool(scope)
			var got []string
			for _, row := range pool {
				got = append(got, row.Unit+"/"+row.Child)
				original := source[row.Source]
				if original.Holdout || original.Status != statusComplete || row.Child == "m/a" && !scope.system && original.Arm != armDelivered {
					t.Errorf("ineligible source reached calibration truth: %+v", original)
				}
			}
			if !reflect.DeepEqual(got, tc.want) || excluded != 1 {
				t.Fatalf("pool = %v, excluded %d, want %v and one incomplete bundle", got, excluded, tc.want)
			}
		})
	}
}

func TestCalibrationTruthChargesPotentialCostsAcrossSyntheticAssignments(t *testing.T) {
	d := replayTruthSourceFixture()
	for _, scope := range d.scopes {
		pool, source, _ := d.replayPool(scope)
		child := scope.name
		if scope.system {
			child = ""
		}
		for _, assignment := range []struct {
			name              string
			holdout, withhold float64
		}{
			{"all held out", 1, .3},
			{"all withheld", 0, 1},
			{"all delivered", 0, 0},
			{"thirty percent withheld", 0, .3},
		} {
			t.Run(scope.name+"/"+assignment.name, func(t *testing.T) {
				probabilities := map[string]float64{}
				for _, row := range pool {
					probabilities[row.Source] = assignment.withhold
					if row.Child == "" {
						probabilities[row.Source] = assignment.holdout
					}
				}
				potential := slices.Clone(pool)
				replayAssignment(probabilities)(potential, rand.New(rand.NewPCG(17, 1)))
				for _, share := range []float64{0, .9, 1} {
					gross, utility, known := replayTruth(source, func(int) float64 { return share }, child)(potential, 2,
						func(value float64) float64 { return value / 2 })
					wantGross, wantUtility := 75.0, 69.0
					if scope.system {
						wantGross, wantUtility = 0, 0
						if share == .9 {
							wantGross, wantUtility = 180, 171
						} else if share == 1 {
							wantGross, wantUtility = 200, 190
						}
					}
					if !known || !near(gross, wantGross) || !near(utility, wantUtility) {
						t.Errorf("target share %.1f: gross %v, utility %v, known %t; want %v, %v, true", share, gross, utility, known, wantGross, wantUtility)
					}
				}
			})
		}
	}
}
