package subconscious

import (
	"math"
	"testing"
)

// TestBinomialTwoSidedMatchesBinomTest: the two-sided exact p-value of R's
// binom.test is the total probability of outcomes no more likely than the
// observed one. Computed from that definition with exact binomial terms:
//
//	binom.test(7, 20, 0.5)   → 0.263176 (= 2·P(X ≤ 7) by symmetry, 2·0.131588)
//	binom.test(2, 20, 0.3)   → 0.052628 (P(X ≤ 2) + P(X ≥ 11))
//	binom.test(10, 20, 0.5)  → 1
func TestBinomialTwoSidedMatchesBinomTest(t *testing.T) {
	cases := []struct {
		k, n int
		p    float64
		want float64
	}{{7, 20, 0.5, 0.26317596435546875}, {2, 20, 0.3, 0.05262794872972706}, {10, 20, 0.5, 1}}
	for _, c := range cases {
		if got := binomialTwoSided(c.k, c.n, c.p); math.Abs(got-c.want) > 1e-9 {
			t.Errorf("binom(%d, %d, %v) = %.9f, want %.9f", c.k, c.n, c.p, got, c.want)
		}
	}
	// Must fail: 600 of 1000 at 0.5 is a sample-ratio mismatch.
	if p := binomialTwoSided(600, 1000, 0.5); p > 1e-6 {
		t.Errorf("600/1000 at 0.5: p = %g, want tiny", p)
	}
}

// TestChiSquareGoodness: observed (30, 50, 20) against equal shares gives
// X² = (3.33² + 16.67² + 13.33²)/33.33 = 14 exactly, and with 2 degrees of
// freedom the survival is exp(−X²/2) = exp(−7) = 0.000911882.
func TestChiSquareGoodness(t *testing.T) {
	x, p := chiSquareGoodness([]float64{30, 50, 20}, []float64{1, 1, 1})
	if math.Abs(x-14) > 1e-9 || math.Abs(p-math.Exp(-7)) > 1e-12 {
		t.Errorf("X² %.9f p %.9g, want 14 and %.9g", x, p, math.Exp(-7))
	}
	if _, p := chiSquareGoodness([]float64{70, 30}, []float64{0.7, 0.3}); p != 1 {
		t.Errorf("exact match: p %v, want 1", p)
	}
}

// TestPermutationBalanceMovesWholeUnits: three units per arm with unit means
// (1, 2, 3) and (4, 5, 6), two rows per unit. The observed difference is 3;
// of the C(6,3) = 20 relabellings of units only the observed one and its
// mirror reach |3|, so Fisher's exact p is 2/20 = 0.1. Row-level shuffling
// would give a smaller p; the Monte Carlo p must sit at 0.1 within its error.
func TestPermutationBalanceMovesWholeUnits(t *testing.T) {
	var value []float64
	var arm []int
	var unit []string
	for u, v := range []float64{1, 2, 3, 4, 5, 6} {
		for range 2 {
			value = append(value, v)
			arm = append(arm, boolInt(u >= 3))
			unit = append(unit, string(rune('a'+u)))
		}
	}
	diff, p := permutationBalance(value, arm, unit, 20000, 11)
	if diff != 3 {
		t.Errorf("difference %v, want 3", diff)
	}
	if math.Abs(p-0.1) > 0.01 {
		t.Errorf("p %.4f, want 0.1 ± 0.01", p)
	}
	d2, p2 := permutationBalance(value, arm, unit, 20000, 11)
	if d2 != diff || p2 != p {
		t.Error("same seed gave a different result")
	}
	// Must fail: a clear shift over 40 units per arm.
	value, arm, unit = nil, nil, nil
	for u := range 80 {
		value = append(value, float64(u%7)+boolF(u >= 40)*3)
		arm = append(arm, boolInt(u >= 40))
		unit = append(unit, string(rune(0x100+u)))
	}
	if _, p := permutationBalance(value, arm, unit, 2000, 12); p > 0.01 {
		t.Errorf("shifted arms: p %.4f, want ≤ 0.01", p)
	}
}

func boolF(b bool) float64 {
	if b {
		return 1
	}
	return 0
}

// TestKishAndTopShare: Kish ESS of (1, 1, 1, 1) is 4; of (1, 2, 3, 4) it is
// 10²/30 = 3.3333. The top unit of (1, 2, 3, 4) holds 4/10; the top two 7/10.
func TestKishAndTopShare(t *testing.T) {
	if got := kishESS([]float64{1, 1, 1, 1}); got != 4 {
		t.Errorf("equal weights: %v", got)
	}
	if got := kishESS([]float64{1, 2, 3, 4}); math.Abs(got-10.0/3) > 1e-12 {
		t.Errorf("1..4: %v", got)
	}
	if got := topShare([]float64{3, 1, 4, 2}, 1); got != 0.4 {
		t.Errorf("top 1: %v", got)
	}
	if got := topShare([]float64{3, 1, 4, 2}, 2); math.Abs(got-0.7) > 1e-12 {
		t.Errorf("top 2: %v", got)
	}
	// Must fail a 5% cap: one value of 100 among 99 ones holds 100/199.
	values := []float64{100}
	for range 99 {
		values = append(values, 1)
	}
	if got := topShare(values, 1); got < 0.05 {
		t.Errorf("dominant: %v", got)
	}
}
