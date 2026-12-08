package subconscious

// Power of a two-arm comparison.
//
//   - By simulation through a supplied simulator: the share of replicates in
//     which a supplied test detects each candidate difference, and the
//     smallest difference reaching the target power.
//   - The smallest margin an equivalence or non-inferiority guard can pass
//     with probability 1 − beta when the true difference is zero, given the
//     standard error of the difference: (z_prob + z_{1−beta}) · se one-sided,
//     and (z_prob + z_{1−beta/2}) · se for the two one-sided tests of
//     equivalence (Chow, Shao and Wang 2008, "Sample Size Calculations in
//     Clinical Research", 2nd ed., §3.2).

import (
	"math"

	"gonum.org/v1/gonum/stat"
	"gonum.org/v1/gonum/stat/distuv"
)

// smallestExcludable is the smallest guard margin that passes with the given
// power when the true difference is zero.
func smallestExcludable(se, prob, power float64, twoSided bool) float64 {
	z := distuv.UnitNormal.Quantile
	if twoSided {
		return (z(prob) + z(1-(1-power)/2)) * se
	}
	return (z(prob) + z(power)) * se
}

// powerBySimulation estimates, for each difference, the share of reps in which
// detect(difference, seed) is true, with seeds derived from seed, and returns
// the smallest difference whose power reaches target (+Inf if none does).
func powerBySimulation(detect func(difference float64, seed uint64) bool, differences []float64, reps int, seed uint64, target float64) (float64, []float64) {
	powers := make([]float64, len(differences))
	smallest := math.Inf(1)
	for i, diff := range differences {
		hits := 0
		for r := range reps {
			if detect(diff, seed+uint64(i)*1_000_003+uint64(r)) {
				hits++
			}
		}
		powers[i] = float64(hits) / float64(reps)
		if powers[i] >= target && diff < smallest {
			smallest = diff
		}
	}
	return smallest, powers
}

// powered compares a detectable difference with the smallest difference that
// would change a decision: passed when below it, failed when not, not shown
// when the difference cannot be computed (an empty arm).
func powered(detectable, decision float64) standing {
	switch {
	case math.IsNaN(detectable) || math.IsInf(detectable, 0):
		return verdictNotShown
	case detectable < decision:
		return verdictPassed
	}
	return verdictFailed
}

// censoredNormalVariance is the maximum-likelihood variance of normal values
// some of which are right-censored (the true value is at least the recorded
// one): the Tobit likelihood of the model's censored rows (Tobin 1958; Klein
// and Moeschberger 2003, §3.5), complete rows by their density and censored
// ones by their survival. It is scaled by n/(n−1), so with no censored row it
// is the sample variance. ok is false with fewer than two complete values, or
// when the likelihood has no finite positive scale (complete values all equal).
func censoredNormalVariance(values []float64, censored []bool) (float64, float64, bool) {
	var complete []float64
	for i, v := range values {
		if !censored[i] {
			complete = append(complete, v)
		}
	}
	n := float64(len(values))
	if len(complete) < 2 {
		return 0, 0, false
	}
	if len(complete) == len(values) {
		v := stat.Variance(values, nil)
		return v, v/n + v*v/(2*(n-1)), true
	}
	mean, sd := stat.MeanStdDev(complete, nil)
	if !(sd > 0) {
		return 0, 0, false
	}
	// Negative log likelihood in (mu, log sd) and its gradient, minimised by
	// Newton steps on a finite-difference Hessian of the gradient, halved
	// until the likelihood improves.
	problem := struct {
		Func func(x []float64) float64
		Grad func(g, x []float64)
	}{
		Func: func(x []float64) float64 {
			mu, s := x[0], math.Exp(x[1])
			nll := 0.0
			for i, v := range values {
				z := (v - mu) / s
				if censored[i] {
					logSurvival, _ := logPhiAndHazard(-z)
					nll -= logSurvival
				} else {
					nll += 0.5*z*z + x[1]
				}
			}
			return nll
		},
		Grad: func(g, x []float64) {
			mu, s := x[0], math.Exp(x[1])
			g[0], g[1] = 0, 0
			for i, v := range values {
				z := (v - mu) / s
				if censored[i] {
					_, h := logPhiAndHazard(-z) // φ(z)/(1 − Φ(z))
					g[0] -= h / s
					g[1] -= h * z
				} else {
					g[0] -= z / s
					g[1] += 1 - z*z
				}
			}
		},
	}
	x := []float64{mean, math.Log(sd)}
	g, gp, xp := make([]float64, 2), make([]float64, 2), make([]float64, 2)
	f := problem.Func(x)
	for range 200 {
		problem.Grad(g, x)
		if math.Hypot(g[0], g[1]) < 1e-10*n {
			break
		}
		var h [2][2]float64
		for j := range 2 {
			copy(xp, x)
			xp[j] += 1e-6
			problem.Grad(gp, xp)
			h[0][j], h[1][j] = (gp[0]-g[0])/1e-6, (gp[1]-g[1])/1e-6
		}
		det := h[0][0]*h[1][1] - h[0][1]*h[1][0]
		step := []float64{g[0], g[1]} // gradient descent when the Hessian is not positive definite
		if det > 0 && h[0][0] > 0 {
			step = []float64{(h[1][1]*g[0] - h[0][1]*g[1]) / det, (h[0][0]*g[1] - h[1][0]*g[0]) / det}
		}
		improved := false
		for t := 1.0; t > 1e-12; t /= 2 {
			xp[0], xp[1] = x[0]-t*step[0], x[1]-t*step[1]
			if fp := problem.Func(xp); fp < f {
				x[0], x[1], f, improved = xp[0], xp[1], fp, true
				break
			}
		}
		if !improved {
			break
		}
	}
	s := math.Exp(x[1])
	if !(s > 1e-9) || math.IsInf(s, 0) || math.IsNaN(x[0]) {
		return 0, 0, false
	}
	problem.Grad(g, x)
	if math.Hypot(g[0], g[1]) > 1e-6*n {
		return 0, 0, false
	}
	var h [2][2]float64
	for j := range 2 {
		copy(xp, x)
		xp[j] += 1e-6
		problem.Grad(gp, xp)
		h[0][j], h[1][j] = (gp[0]-g[0])/1e-6, (gp[1]-g[1])/1e-6
	}
	det := h[0][0]*h[1][1] - h[0][1]*h[1][0]
	v := s * s * n / (n - 1)
	meanVariance := (h[1][1] - v*(h[0][1]+h[1][0]) + v*v*h[0][0]) / det
	if !(h[0][0] > 0) || !(det > 0) || math.IsInf(det, 0) || !(meanVariance > 0) || math.IsInf(meanVariance, 0) || math.IsInf(v, 0) {
		return 0, 0, false
	}
	return v, meanVariance, true
}
