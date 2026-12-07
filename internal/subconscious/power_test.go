package subconscious

import (
	"math"
	"math/rand/v2"
	"testing"
)

// TestMinimumDetectableTextbookValues checks the closed form against three
// textbook sample sizes for a two-sided 5% test with 80% power, where
// (z_.975 + z_.8)² = 7.84886 and the per-arm size is n = 2·7.84886·σ²/δ²:
//
//  1. δ = 0.5σ needs n = 62.79 ≈ 63 per arm by the normal-approximation
//     formula above (Chow, Shao and Wang 2008, §3.2.1); 63 per arm therefore
//     detects 0.49916σ.
//  2. Cohen's small effect δ = 0.2σ needs n = 392.4 ≈ 393 per arm (Cohen 1988,
//     "Statistical Power Analysis", table 2.4.1 gives 393 by the normal
//     approximation); 393 per arm detects 0.19986σ.
//  3. Groups of m = 20 with ρ = 0.05 have design effect 1 + 19·0.05 = 1.95
//     (Donner and Klar 2000, eq. 5.1: inflate the individual size by it), so
//     δ = 0.5σ needs 62.79·1.95/20 = 6.1221 groups per arm, and that many
//     groups detect exactly 0.5σ.
func TestMinimumDetectableTextbookValues(t *testing.T) {
	n5 := 2 * 7.848879734349509 / 0.25
	cases := []struct {
		name            string
		n, m, rho, want float64
	}{
		{"63 per arm", 63, 1, 0, 0.49916},
		{"393 per arm", 393, 1, 0, 0.19986},
		{"6.12 groups of 20 at rho 0.05", n5 * 1.95 / 20, 20, 0.05, 0.5},
	}
	for _, c := range cases {
		if got := minimumDetectable(c.n, c.n, c.m, c.rho, 1, 0.05, 0.8); math.Abs(got-c.want) > 1e-4 {
			t.Errorf("%s: %.5f, want %.5f", c.name, got, c.want)
		}
	}
	if math.Abs(designEffect(20, 0.05)-1.95) > 1e-12 {
		t.Error("design effect")
	}
	// Must fail: 10 groups of 20 at ρ = 0.05 cannot detect 0.3σ.
	if mde := minimumDetectable(10, 10, 20, 0.05, 1, 0.05, 0.8); powered(mde, 0.3) != verdictFailed {
		t.Errorf("underpowered design reported %s (mde %.3f)", powered(mde, 0.3), mde)
	}
	if powered(minimumDetectable(0, 10, 1, 0, 1, 0.05, 0.8), 0.3) != verdictNotShown {
		t.Error("an empty arm must be not shown")
	}
}

// TestSmallestExcludable: with se 1, a one-sided guard at probability 0.95
// passes with 80% power at a true difference of zero only when the margin is
// at least z_.95 + z_.8 = 1.644854 + 0.841621 = 2.486475; the two one-sided
// tests of equivalence need z_.95 + z_.9 = 1.644854 + 1.281552 = 2.926405.
func TestSmallestExcludable(t *testing.T) {
	if got := smallestExcludable(1, 0.95, 0.8, false); math.Abs(got-2.486475) > 1e-5 {
		t.Errorf("one-sided %.6f", got)
	}
	if got := smallestExcludable(1, 0.95, 0.8, true); math.Abs(got-2.926405) > 1e-5 {
		t.Errorf("two-sided %.6f", got)
	}
}

// TestPowerBySimulationAgreesWithClosedForm: a z-test of two arms of 63 unit
// normals has 80% power near δ = 0.5. Simulated over 400 replicates the power
// at 0.5 lies within 3 standard errors of 0.8, at 0.2 well below it.
func TestPowerBySimulationAgreesWithClosedForm(t *testing.T) {
	detect := func(diff float64, seed uint64) bool {
		rng := rand.New(rand.NewPCG(seed, 9))
		s0, s1 := 0.0, 0.0
		for range 63 {
			s0 += rng.NormFloat64()
			s1 += diff + rng.NormFloat64()
		}
		z := (s1 - s0) / 63 / math.Sqrt(2.0/63)
		return math.Abs(z) > 1.959964
	}
	smallest, powers := powerBySimulation(detect, []float64{0.2, 0.5, 0.8}, 400, 21, 0.75)
	if math.Abs(powers[1]-0.8) > 3*math.Sqrt(0.16/400) {
		t.Errorf("power at 0.5: %.3f", powers[1])
	}
	if powers[0] > 0.4 || smallest != 0.5 {
		t.Errorf("powers %v smallest %v", powers, smallest)
	}
	_, again := powerBySimulation(detect, []float64{0.2, 0.5, 0.8}, 400, 21, 0.75)
	for i := range again {
		if again[i] != powers[i] {
			t.Fatal("same seed, different powers")
		}
	}
}
