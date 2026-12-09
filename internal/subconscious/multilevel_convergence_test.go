package subconscious

import (
	"reflect"
	"strings"
	"testing"
)

func TestMultilevelAuxiliaryDrawsShareConvergenceGate(t *testing.T) {
	d, err := newDesign([]obsRow{
		{Unit: "a", Stratum: "w", Block: 1, Parent: "m", Child: "m/s", Value: 1, Censored: true},
		{Unit: "b", Stratum: "w", Block: 1, Parent: "m", Child: "m/s", Treated: true, Value: 1},
		{Unit: "system", Stratum: "w", Block: 1, Value: 1, Censored: true},
	})
	if err != nil {
		t.Fatal(err)
	}
	pr := defaultModelPriors().cost()
	key := func(child string) string { return "contrast/" + child }
	for _, stuck := range []bool{false, true} {
		t.Run(map[bool]string{false: "constant", true: "stuck auxiliary"}[stuck], func(t *testing.T) {
			target := newMultilevelTarget(d, pr, false)
			results := make([]chainResult, 4)
			for c := range results {
				for range 100 {
					q := make([]float64, target.dim())
					if stuck {
						q[target.oLSig] = .1 * float64(c)
					}
					results[c].draws = append(results[c].draws, q)
				}
			}
			quantities := func(target logDensity, q []float64) map[string]float64 {
				return target.(*multilevelTarget).quantities(q, key, []int{5, 7, 9})
			}
			for _, chain := range results {
				for _, q := range chain.draws {
					named := quantities(target, q)
					if named["contrast/m/s"] != 0 || named["contrast/"] != 0 {
						t.Fatal("control contrast moved")
					}
					if _, ok := named["completion/5"]; !ok {
						t.Fatal("child completion lost its original row index")
					}
					if _, ok := named["completion/9"]; !ok {
						t.Fatal("system completion lost its original row index")
					}
				}
			}
			fit := drawSet{Draws: map[string][]float64{}}
			err := collectDraws(results, target, quantities, &fit)
			if stuck {
				if err == nil || !strings.Contains(err.Error(), "completion/5") || !strings.Contains(err.Error(), "R-hat") {
					t.Fatalf("auxiliary-only chain disagreement passed: %v", err)
				}
				return
			}
			if err != nil || fit.MaxRhat != 1 || fit.MinBulkESS != 400 || fit.MinTailESS != 400 {
				t.Fatalf("identical constant quantities failed: %+v, %v", fit, err)
			}
		})
	}
}

func TestMultilevelFailedGateLeavesCallerDrawsUnchanged(t *testing.T) {
	d, err := newDesign([]obsRow{{Unit: "a", Stratum: "w", Block: 1, Value: 1, Censored: true}})
	if err != nil {
		t.Fatal(err)
	}
	fit := drawSet{Draws: map[string][]float64{"existing": {3}}, MaxRhat: 1, MinBulkESS: 500, MinTailESS: 500}
	want := drawSet{Draws: map[string][]float64{"existing": {3}}, MaxRhat: 1, MinBulkESS: 500, MinTailESS: 500}
	output, err := fitMultilevel(d, defaultModelPriors().cost(), false,
		samplerOptions{chains: 4, draws: 2, maxDepth: 1, targetAccept: .95, seed: 1, fixedStep: .01},
		func(child string) string { return "contrast/" + child }, &fit)
	if err == nil {
		t.Fatal("two draws per chain passed the convergence gate")
	}
	if !reflect.DeepEqual(fit, want) || len(output.Completion) != 0 || output.Variance.Draws != 0 {
		t.Fatalf("failed gate leaked sampled outputs: %+v, %+v", fit, output)
	}
}
