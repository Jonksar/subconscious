package subconscious

import (
	"math"
	"math/rand/v2"
	"strings"
	"testing"
	"time"
)

// overflowingNormal is a standard normal whose density overflows to +Inf
// beyond ±2.5, as the cost model's does when a residual sd nears zero.
type overflowingNormal struct{}

func (overflowingNormal) dim() int { return 1 }

func (overflowingNormal) logp(q, grad []float64) float64 {
	grad[0] = -q[0]
	if math.Abs(q[0]) > 2.5 {
		return math.Inf(1)
	}
	return -0.5 * q[0] * q[0]
}

// returnsWithin fails the test when f is still running after a generous limit:
// the defects these tests cover looped for ever.
func returnsWithin(t *testing.T, limit time.Duration, f func()) {
	t.Helper()
	done := make(chan struct{})
	go func() { defer close(done); f() }()
	select {
	case <-done:
	case <-time.After(limit):
		t.Fatalf("sampler still running after %s", limit)
	}
}

// TestSamplerRejectsOverflowedDensity: a +Inf log density is an overflow, not
// an infinitely likely point, so no chain may move there.
func TestSamplerRejectsOverflowedDensity(t *testing.T) {
	returnsWithin(t, 30*time.Second, func() {
		results, err := sampleChains(func() logDensity { return overflowingNormal{} },
			func(rng *rand.Rand, q []float64) { q[0] = rng.Float64() - 0.5 },
			samplerOptions{chains: 4, warmup: 300, draws: 300, targetAccept: 0.8, maxDepth: 10, seed: 1})
		if err != nil {
			t.Errorf("sampling failed: %v", err)
			return
		}
		for c, r := range results {
			if len(r.draws) != 300 || math.IsNaN(r.stepSize) {
				t.Errorf("chain %d: %d draws, step size %v", c, len(r.draws), r.stepSize)
			}
			for _, q := range r.draws {
				if !(math.Abs(q[0]) <= 2.5) {
					t.Errorf("chain %d kept overflowed draw %v", c, q[0])
					break
				}
			}
		}
	})
}

// TestStepSizeSearchStopsOnNaN: halving or doubling NaN stays NaN, so the
// search must fail instead of repeating.
func TestStepSizeSearchStopsOnNaN(t *testing.T) {
	returnsWithin(t, 30*time.Second, func() {
		c := newChain(correlatedNormal{}, rand.New(rand.NewPCG(1, 1)), samplerOptions{maxDepth: 10})
		c.sample.lp = c.target.logp(c.sample.q, c.sample.g)
		c.eps = math.NaN()
		if err := c.initStepSize(); err == nil {
			t.Error("a NaN step size was accepted")
		}
	})
}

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
