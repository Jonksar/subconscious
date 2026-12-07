package subconscious

import (
	"math"
	"math/rand/v2"
	"testing"
)

// pinnedDraws is -1.0, -0.9, ..., 1.0 written out, so no rounding moves a draw
// across a bound.
var pinnedDraws = []float64{-1.0, -0.9, -0.8, -0.7, -0.6, -0.5, -0.4, -0.3, -0.2, -0.1, 0,
	0.1, 0.2, 0.3, 0.4, 0.5, 0.6, 0.7, 0.8, 0.9, 1.0}

// TestRopeShareMatchesDefinition reproduces bayestestR::rope(x, range, ci = 1)
// on the pinned vector. With ci = 1 the HDI is the whole sample and the
// percentage in ROPE is sum(x >= lo & x <= hi) / length(x):
//
//	range [-0.1, 0.1]: draws -0.1, 0, 0.1        → 3/21  = 0.142857
//	range [-0.5, 0.25]: -0.5 … 0.2 (8 draws)    → 8/21  = 0.380952
//	range [0.95, 2]:    1.0                      → 1/21  = 0.047619
func TestRopeShareMatchesDefinition(t *testing.T) {
	cases := []struct{ lo, hi, want float64 }{{-0.1, 0.1, 3.0 / 21}, {-0.5, 0.25, 8.0 / 21}, {0.95, 2, 1.0 / 21}}
	for _, c := range cases {
		if got := ropeShare(pinnedDraws, c.lo, c.hi); math.Abs(got-c.want) > 1e-12 {
			t.Errorf("rope [%v, %v] = %.6f, want %.6f", c.lo, c.hi, got, c.want)
		}
	}
	if !math.IsNaN(ropeShare(nil, 0, 1)) {
		t.Error("no draws must give NaN")
	}
}

func normalDraws(n int, mean, sd float64, seed uint64) []float64 {
	rng := rand.New(rand.NewPCG(seed, 1))
	out := make([]float64, n)
	for i := range out {
		out[i] = mean + sd*rng.NormFloat64()
	}
	return out
}

// TestEquivalenceNeverPassesForLackOfEvidence: narrow draws at zero pass,
// narrow draws far away fail (the must-fail case), and wide draws at zero are
// not shown, whatever the margin's centre.
func TestEquivalenceNeverPassesForLackOfEvidence(t *testing.T) {
	cases := []struct {
		name     string
		mean, sd float64
		want     standing
	}{
		{"narrow at zero", 0, 0.02, verdictPassed},
		{"narrow far away", 0.5, 0.02, verdictFailed},
		{"wide at zero", 0, 1, verdictNotShown},
	}
	for _, c := range cases {
		if got := equivalence(normalDraws(4000, c.mean, c.sd, 3), -0.1, 0.1, 0.95); got != c.want {
			t.Errorf("%s: %s, want %s", c.name, got, c.want)
		}
	}
	if got := equivalence(nil, -1, 1, 0.95); got != verdictNotShown {
		t.Errorf("no draws: %s", got)
	}
	// P(in [-0.1, 0.1]) = 3/21 on the pinned vector: neither 0.95 inside nor outside.
	if got := equivalence(pinnedDraws, -0.1, 0.1, 0.95); got != verdictNotShown {
		t.Errorf("pinned: %s", got)
	}
}

// TestNonInferiorityOneSided: P(δ ≥ −m) on the pinned vector with m = 0.85 is
// 19/21 = 0.905 (all but -1.0 and -0.9): not shown at 0.95, passed at 0.90.
// A difference clearly below −m fails; a wide one is not shown.
func TestNonInferiorityOneSided(t *testing.T) {
	if got := nonInferior(pinnedDraws, 0.85, 0.95); got != verdictNotShown {
		t.Errorf("pinned at 0.95: %s", got)
	}
	if got := nonInferior(pinnedDraws, 0.85, 0.90); got != verdictPassed {
		t.Errorf("pinned at 0.90: %s", got)
	}
	if got := nonInferior(normalDraws(4000, -0.3, 0.05, 4), 0.1, 0.95); got != verdictFailed {
		t.Errorf("clearly inferior: %s", got)
	}
	if got := nonInferior(normalDraws(4000, 0, 2, 5), 0.1, 0.95); got != verdictNotShown {
		t.Errorf("wide: %s", got)
	}
	// Better is never a failure, however far.
	if got := nonInferior(normalDraws(4000, 3, 0.05, 6), 0.1, 0.95); got != verdictPassed {
		t.Errorf("superior: %s", got)
	}
}

// TestScepticalGuard: harm under the neutral prior fails whatever the
// sceptical fit says; no harm under the sceptical prior passes; a fit that
// only the neutral prior finds harmless is not shown.
func TestScepticalGuard(t *testing.T) {
	safe := normalDraws(4000, 0, 0.01, 7)
	harm := normalDraws(4000, -0.2, 0.02, 8)
	unsure := normalDraws(4000, -0.03, 0.04, 9)
	if got := scepticalGuard(safe, safe, 0.05, 0.95); got != verdictPassed {
		t.Errorf("safe: %s", got)
	}
	if got := scepticalGuard(safe, harm, 0.05, 0.95); got != verdictFailed {
		t.Errorf("harmful: %s", got)
	}
	if got := scepticalGuard(unsure, safe, 0.05, 0.95); got != verdictNotShown {
		t.Errorf("unsure: %s", got)
	}
}
