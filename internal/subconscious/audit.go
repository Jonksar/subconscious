package subconscious

// Directly observed audits of a randomised comparison.
//
//   - Sample-ratio audit: the realised count of an arm against its recorded
//     assignment probability, by the exact two-sided binomial test
//     (R's binom.test: the total probability of outcomes no more likely than
//     the observed one), and across several arms or levels by Pearson's chi-square
//     goodness of fit (Fabijan et al. 2019, "Diagnosing Sample Ratio Mismatch
//     in Online Controlled Experiments", KDD).
//   - Balance of a covariate between arms by permutation of whole units
//     (Fisher's randomisation test; Good 2005, "Permutation, Parametric and
//     Bootstrap Tests of Hypotheses"): the arm labels move with the unit, so
//     rows of one unit never split across arms. Seeded.
//   - Kish's effective sample size (Kish 1965, "Survey Sampling"):
//     (Σw)² / Σw².
//   - The share of a total held by the k largest values.

import (
	"math"
	"math/rand/v2"
	"slices"

	"gonum.org/v1/gonum/stat"
	"gonum.org/v1/gonum/stat/distuv"
)

// binomialTwoSided is the exact two-sided p-value of k successes in n trials
// at probability p: the total probability of outcomes no more likely than k.
func binomialTwoSided(k, n int, p float64) float64 {
	if n <= 0 || k < 0 || k > n {
		return math.NaN()
	}
	b := distuv.Binomial{N: float64(n), P: p}
	pk := b.Prob(float64(k))
	total := 0.0
	for i := 0; i <= n; i++ {
		if q := b.Prob(float64(i)); q <= pk*(1+1e-7) {
			total += q
		}
	}
	return math.Min(1, total)
}

// chiSquareGoodness is Pearson's statistic and p-value of observed counts
// against the expected shares probs (normalised), with len−1 degrees of freedom.
func chiSquareGoodness(observed, probs []float64) (float64, float64) {
	total, ptotal := 0.0, 0.0
	for i := range observed {
		total += observed[i]
		ptotal += probs[i]
	}
	if len(observed) < 2 || total <= 0 || ptotal <= 0 {
		return math.NaN(), math.NaN()
	}
	expected := make([]float64, len(probs))
	for i, p := range probs {
		expected[i] = total * p / ptotal
	}
	x := stat.ChiSquare(observed, expected)
	return x, distuv.ChiSquared{K: float64(len(observed) - 1)}.Survival(x)
}

// permutationBalance tests whether value differs between arm 0 and arm 1 by
// permuting the arm labels of whole units. Row i has value[i], arm[i] (0 or 1)
// and unit[i]; every row of a unit must carry the same arm. The statistic is
// the absolute difference of the arms' row means. It returns the observed
// difference (arm 1 minus arm 0) and the Monte Carlo p-value
// (1 + #{|perm| ≥ |obs|}) / (1 + perms). NaN when an arm is empty.
func permutationBalance(value []float64, arm []int, unit []string, perms int, seed uint64) (float64, float64) {
	index := map[string]int{}
	var unitArm []int
	rowUnit := make([]int, len(value))
	for i, u := range unit {
		j, ok := index[u]
		if !ok {
			j = len(unitArm)
			index[u] = j
			unitArm = append(unitArm, arm[i])
		}
		rowUnit[i] = j
	}
	diff := func(labels []int) float64 {
		var s [2]float64
		var n [2]int
		for i, v := range value {
			a := labels[rowUnit[i]]
			s[a] += v
			n[a]++
		}
		if n[0] == 0 || n[1] == 0 {
			return math.NaN()
		}
		return s[1]/float64(n[1]) - s[0]/float64(n[0])
	}
	obs := diff(unitArm)
	if math.IsNaN(obs) {
		return obs, math.NaN()
	}
	rng := rand.New(rand.NewPCG(seed, 0xba1a))
	labels := slices.Clone(unitArm)
	extreme := 0
	tol := 1e-12 * math.Max(1, math.Abs(obs))
	for range perms {
		rng.Shuffle(len(labels), func(i, j int) { labels[i], labels[j] = labels[j], labels[i] })
		if d := diff(labels); math.Abs(d) >= math.Abs(obs)-tol {
			extreme++
		}
	}
	return obs, float64(1+extreme) / float64(1+perms)
}

// kishESS is Kish's effective sample size of non-negative weights.
func kishESS(w []float64) float64 {
	s, s2 := 0.0, 0.0
	for _, v := range w {
		s += v
		s2 += v * v
	}
	if s2 == 0 {
		return 0
	}
	return s * s / s2
}

// topShare is the share of the sum of non-negative values held by the k largest.
func topShare(values []float64, k int) float64 {
	sorted := slices.Clone(values)
	slices.Sort(sorted)
	total, top := 0.0, 0.0
	for i, v := range sorted {
		total += v
		if i >= len(sorted)-k {
			top += v
		}
	}
	if total <= 0 {
		return math.NaN()
	}
	return top / total
}
