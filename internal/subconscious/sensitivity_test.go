package subconscious

import (
	"math"
	"testing"
)

// TestTippingPointOfALinearContrast: under delta adjustment (van Buuren 2018,
// §9.2) a contrast linear in the shifts, c + a·δA + b·δB, changes sign on a
// line; the nearest point of that line to the origin is at distance
// |c|/√(a² + b²) in direction −c·(a, b)/(a² + b²). For c = 1, a = 0.3,
// b = −0.2: distance 1/√0.13 = 2.773501, point (−2.307692, 1.538462).
func TestTippingPointOfALinearContrast(t *testing.T) {
	decide := func(dA, dB float64) int {
		if 1+0.3*dA-0.2*dB > 0 {
			return 1
		}
		return 0
	}
	got := tippingPoint(decide, 5, 16, 20)
	if !got.Found {
		t.Fatal("no tipping point found")
	}
	if math.Abs(got.Norm-1/math.Sqrt(0.13)) > 1e-4 {
		t.Errorf("norm %.6f, want %.6f", got.Norm, 1/math.Sqrt(0.13))
	}
	if math.Abs(got.DeltaA+1/0.13*0.3) > 1e-3 || math.Abs(got.DeltaB-1/0.13*0.2) > 1e-3 {
		t.Errorf("point (%.6f, %.6f), want (-2.307692, 1.538462)", got.DeltaA, got.DeltaB)
	}
	// Robust within a margin of 2.5, not within 3.
	if !(got.Norm > 2.5) || got.Norm > 3 {
		t.Errorf("norm %.4f", got.Norm)
	}
}

// TestTippingPointFragileAndRobust: a decision that flips at a shift of 0.05
// in the second arm alone is fragile (the must-fail case against a margin of
// 0.1); one that never flips within the search radius reports none.
func TestTippingPointFragileAndRobust(t *testing.T) {
	fragile := tippingPoint(func(_, dB float64) int { return boolInt(dB < 0.05) }, 1, 16, 20)
	if !fragile.Found || math.Abs(fragile.Norm-0.05) > 1e-4 || fragile.Norm >= 0.1 {
		t.Errorf("fragile: %+v", fragile)
	}
	robust := tippingPoint(func(_, _ float64) int { return 1 }, 1, 16, 20)
	if robust.Found || robust.Norm != 1 {
		t.Errorf("robust: %+v", robust)
	}
}
