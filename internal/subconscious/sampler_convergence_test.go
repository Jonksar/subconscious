package subconscious

import (
	"math"
	"strings"
	"testing"
)

func TestSamplerGatesUnreportedParameters(t *testing.T) {
	independent := arChains(4, 500, 0, 3)
	sticky := arChains(4, 500, .98, 4)
	for _, tc := range []struct {
		name        string
		value       func(int, int) float64
		divergences int
		failure     string
	}{
		{name: "independent", value: func(c, i int) float64 { return independent[c][i] }},
		{name: "stuck", value: func(c, _ int) float64 { return float64(c) }, failure: "R-hat"},
		{name: "low ESS", value: func(c, i int) float64 { return sticky[c][i] }, failure: "ESS"},
		{name: "NaN", value: func(int, int) float64 { return math.NaN() }, failure: "not finite"},
		{name: "infinite", value: func(int, int) float64 { return math.Inf(1) }, failure: "not finite"},
		{name: "divergent", value: func(c, i int) float64 { return independent[c][i] }, divergences: 1, failure: "divergent"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			results := make([]chainResult, 4)
			for c := range results {
				for i := range 500 {
					results[c].draws = append(results[c].draws, []float64{0, tc.value(c, i)})
				}
			}
			results[0].divergences = tc.divergences
			quantities := func(_ logDensity, q []float64) map[string]float64 {
				return map[string]float64{"visible": q[0]}
			}
			fit := drawSet{Draws: map[string][]float64{}}
			err := collectDraws(results, correlatedNormal{}, quantities, &fit)
			if tc.failure != "" {
				if err == nil || !strings.Contains(err.Error(), tc.failure) {
					t.Fatalf("got %v, want %s failure despite a constant callback quantity", err, tc.failure)
				}
				return
			}
			if err != nil {
				t.Fatalf("independent unreported parameter failed: %v", err)
			}
			if len(fit.Draws) != 1 || len(fit.Draws["visible"]) != 2000 {
				t.Fatalf("published draws = %v, want only 2000 visible draws", fit.Draws)
			}
			for _, v := range fit.Draws["visible"] {
				if v != 0 {
					t.Fatalf("visible draw = %v, want 0", v)
				}
			}
		})
	}
}
