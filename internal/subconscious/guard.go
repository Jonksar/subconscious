package subconscious

// Equivalence and non-inferiority by the region of practical equivalence
// (ROPE; Kruschke 2018, "Rejecting or Accepting Parameter Values in Bayesian
// Estimation", AMPPS 1(2)), in its posterior-probability form: the share of
// posterior draws inside a margin fixed in advance, as bayestestR::rope with
// ci = 1 computes it (bounds inclusive). A guard passes only when that
// probability is high, fails only when the probability of the opposite is
// high, and is otherwise not shown. Wide draws therefore give "not shown":
// a guard never passes for lack of evidence.

import "math"

type standing string

const (
	verdictPassed   standing = "passed"
	verdictFailed   standing = "failed"
	verdictNotShown standing = "not shown"
)

// ropeShare is the share of draws in [lo, hi]; NaN without draws.
func ropeShare(draws []float64, lo, hi float64) float64 {
	if len(draws) == 0 {
		return math.NaN()
	}
	n := 0
	for _, v := range draws {
		if v >= lo && v <= hi {
			n++
		}
	}
	return float64(n) / float64(len(draws))
}

// equivalence passes when P(lo ≤ δ ≤ hi) ≥ prob and fails when the
// probability that δ lies outside the interval is at least prob.
func equivalence(draws []float64, lo, hi, prob float64) standing {
	inside := ropeShare(draws, lo, hi)
	switch {
	case math.IsNaN(inside): // no draws
		return verdictNotShown
	case inside >= prob:
		return verdictPassed
	case 1-inside >= prob:
		return verdictFailed
	}
	return verdictNotShown
}

// nonInferior is the one-sided form for a difference δ where lower is worse:
// passed when P(δ ≥ −margin) ≥ prob, failed when P(δ < −margin) ≥ prob.
func nonInferior(draws []float64, margin, prob float64) standing {
	if len(draws) == 0 {
		return verdictNotShown
	}
	n := 0
	for _, v := range draws {
		if v >= -margin {
			n++
		}
	}
	above := float64(n) / float64(len(draws))
	switch {
	case above >= prob:
		return verdictPassed
	case 1-above >= prob:
		return verdictFailed
	}
	return verdictNotShown
}

// scepticalGuard is a harm guard on a difference δ (treated minus untreated,
// lower is worse) fitted under two priors (Spiegelhalter, Freedman and Parmar
// 1994): passed when, under the sceptical prior, P(δ ≥ −margin) ≥ prob;
// failed (shown harmful) when, under the neutral prior, P(δ < −margin) ≥ prob;
// not shown otherwise.
func scepticalGuard(sceptical, neutral []float64, margin, prob float64) standing {
	if nonInferior(neutral, margin, prob) == verdictFailed {
		return verdictFailed
	}
	if nonInferior(sceptical, margin, prob) == verdictPassed {
		return verdictPassed
	}
	return verdictNotShown
}
