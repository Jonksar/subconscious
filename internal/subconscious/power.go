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
