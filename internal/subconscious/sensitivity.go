package subconscious

// Delta adjustment and tipping-point analysis for outcomes that are missing
// or censored (Rubin 1987; van Buuren 2018, "Flexible Imputation of Missing
// Data", 2nd ed., §9.2, the mice delta-adjustment workflow; Ratitch, O'Kelly
// and Tosiello 2013, "Missing data in clinical trials: from clinical
// assumptions to statistical analysis using pattern mixture models", Pharm.
// Stat. 12(6)). Each arm's incomplete outcomes are shifted by its own delta
// (deltaA for arm 0, deltaB for arm 1); the caller refits or reweights the
// comparison under the shift and reports the decision. The tipping point is
// the smallest Euclidean norm of (deltaA, deltaB) that changes the decision
// made at (0, 0), with its direction. A decision is robust when that norm
// exceeds a margin fixed in advance.

import "math"

type tipping struct {
	Found          bool    // a shift within maxNorm changes the decision
	Norm           float64 // smallest norm found; maxNorm when not found
	DeltaA, DeltaB float64 // the shift at that norm
}

// tippingPoint searches directions evenly spaced on the circle, brackets the
// first change along each ray on a grid of steps up to maxNorm, bisects it,
// then refines the best direction by golden-section search on the angle.
// decide must be deterministic.
func tippingPoint(decide func(deltaA, deltaB float64) int, maxNorm float64, directions, steps int) tipping {
	base := decide(0, 0)
	along := func(theta float64) (float64, bool) {
		ca, sb := math.Cos(theta), math.Sin(theta)
		prev := 0.0
		for s := 1; s <= steps; s++ {
			r := maxNorm * float64(s) / float64(steps)
			if decide(r*ca, r*sb) != base {
				lo, hi := prev, r
				for range 40 {
					mid := (lo + hi) / 2
					if decide(mid*ca, mid*sb) != base {
						hi = mid
					} else {
						lo = mid
					}
				}
				return hi, true
			}
			prev = r
		}
		return maxNorm, false
	}
	best := tipping{Norm: maxNorm}
	bestTheta := 0.0
	for i := range directions {
		theta := 2 * math.Pi * float64(i) / float64(directions)
		if r, ok := along(theta); ok && (!best.Found || r < best.Norm) {
			best.Found, best.Norm, bestTheta = true, r, theta
		}
	}
	if !best.Found {
		return best
	}
	// Golden-section refinement of the angle within one grid spacing.
	width := 2 * math.Pi / float64(directions)
	a, b := bestTheta-width, bestTheta+width
	g := (math.Sqrt(5) - 1) / 2
	radius := func(theta float64) float64 {
		r, _ := along(theta)
		return r
	}
	c, d := b-g*(b-a), a+g*(b-a)
	fc, fd := radius(c), radius(d)
	for range 30 {
		if fc < fd {
			b, d, fd = d, c, fc
			c = b - g*(b-a)
			fc = radius(c)
		} else {
			a, c, fc = c, d, fd
			d = a + g*(b-a)
			fd = radius(d)
		}
	}
	theta, r := c, fc
	if fd < fc {
		theta, r = d, fd
	}
	if r < best.Norm {
		best.Norm, bestTheta = r, theta
	}
	best.DeltaA, best.DeltaB = best.Norm*math.Cos(bestTheta), best.Norm*math.Sin(bestTheta)
	return best
}
