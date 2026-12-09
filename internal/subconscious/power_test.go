package subconscious

import (
	"math"
	"math/rand/v2"
	"testing"
)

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
