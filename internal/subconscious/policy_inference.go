package subconscious

import (
	"encoding/json"
	"math"
)

// Treated minus control, weighting each cluster by the probability of treatment.
// This compares the accepted fraction of each starting cohort, not pooled tasks.
type acceptanceContrast struct {
	Low      float64    `json:"low"`
	High     float64    `json:"high"`
	Gaps     int        `json:"gaps"`
	Sequence scoreRange `json:"anytime_95"`
}

type acceptanceEvidence struct {
	low, high float64
	gaps      int
	sequence  scoreSequence
}

func (q *acceptanceEvidence) add(start, outcome settleRow, horizon float64) {
	q.addAssignment(start, outcome, horizon, *start.Holdout, start.HoldoutP)
}

func (q *acceptanceEvidence) addAssignment(start, outcome settleRow, horizon float64, control bool, h float64) {
	var counts struct {
		Tasks    *int `json:"tasks"`
		Accepted *int `json:"accepted"`
		Missing  *int `json:"missing_tasks"`
	}
	lo, hi := 0., 1.
	if matchingWindow(start, outcome, horizon) && outcome.extra.Status == statusComplete && json.Unmarshal(outcome.raw, &counts) == nil && counts.Tasks != nil && counts.Accepted != nil && counts.Missing != nil {
		n, a, m := *counts.Tasks, *counts.Accepted, *counts.Missing
		if n > 0 && a >= 0 && m >= 0 && m <= n && a <= n-m {
			lo, hi = float64(a)/float64(n), float64(a+m)/float64(n)
		}
	}
	if lo != hi {
		q.gaps++
	}
	if control {
		lo, hi = lo*(1-h)/h, hi*(1-h)/h
	} else {
		lo, hi = -hi, -lo
	}
	q.low += lo
	q.high += hi
	q.sequence.add(h, lo, hi)
}

func (q *acceptanceEvidence) result(n float64) *acceptanceContrast {
	ci := q.sequence.bounds(n)
	w := q.sequence.support
	return &acceptanceContrast{Low: -q.high / w, High: -q.low / w, Gaps: q.gaps, Sequence: scoreRange{Low: max(-1, -ci.High*n/w), High: min(1, -ci.Low*n/w), EmptyIntersection: ci.EmptyIntersection}}
}

// A nonparametric two-part estimate. The positive share and conditional
// mean use the same assignment weights. Their product times weight/n
// is this arm's main-dollar contribution to the policy score.
type mainHurdle struct {
	Zero          int      `json:"zero"`
	Positive      int      `json:"positive"`
	Missing       int      `json:"missing"`
	Weight        float64  `json:"weight"`
	PositiveShare *float64 `json:"positive_share"`
	ShareLow      float64  `json:"positive_share_low"`
	ShareHigh     float64  `json:"positive_share_high"`
	PositiveMean  *float64 `json:"positive_mean_usd"`
}

type policyResult struct {
	Off          mainHurdle `json:"off"`
	On           mainHurdle `json:"on"`
	UnknownSpend int        `json:"unknown_spend"`
	MainScore    *float64   `json:"main_score_usd"`
	Spend        *float64   `json:"mean_spend_usd"`
	Net          *float64   `json:"net_score_usd"`
}

type hurdleEvidence struct {
	mainHurdle
	positiveWeight, uncertainWeight, amount float64
}

func (a hurdleEvidence) result() mainHurdle {
	if a.Weight > 0 {
		a.ShareLow = a.positiveWeight / a.Weight
		a.ShareHigh = min(1, (a.positiveWeight+a.uncertainWeight)/a.Weight)
		if a.uncertainWeight == 0 {
			a.PositiveShare = &a.ShareLow
		}
	}
	if a.Weight > 0 && a.Missing == 0 {
		if a.positiveWeight > 0 {
			m := a.amount / a.positiveWeight
			a.PositiveMean = &m
		}
	}
	return a.mainHurdle
}

type policyEvidence struct {
	off, on    hurdleEvidence
	n, unknown int
	spend      float64
}

func (p *policyEvidence) add(off bool, h, main float64, priced bool, spend float64, billed bool) {
	a, w := &p.on, 1.
	if off {
		a, w = &p.off, (1-h)/h
	} else if billed && money(spend) {
		p.spend += spend
	} else {
		p.unknown++
	}
	p.n++
	a.Weight += w
	switch {
	case !priced || !money(main):
		a.Missing++
		if main > 0 && money(main) {
			a.positiveWeight += w
		} else {
			a.uncertainWeight += w
		}
	case main == 0:
		a.Zero++
	default:
		a.Positive++
		a.positiveWeight += w
		a.amount += w * main
	}
}

func (p policyEvidence) result() *policyResult {
	if p.off.Weight == 0 || p.on.Weight == 0 {
		return nil
	}
	n := float64(p.n)
	r := &policyResult{Off: p.off.result(), On: p.on.result(), UnknownSpend: p.unknown}
	if p.unknown == 0 {
		s := p.spend / n
		r.Spend = &s
	}
	if p.off.Missing+p.on.Missing == 0 {
		main := (p.off.amount - p.on.amount) / n
		r.MainScore = &main
		if r.Spend != nil {
			net := main - *r.Spend
			r.Net = &net
		}
	}
	return r
}

// For a full capped score X and conditional mean m, the expected factor
// (1+lambda*X)/(1+lambda*m) is one. Ville's inequality bounds all
// prefixes at once. The observed endpoints enclose each full X, so neither
// censoring nor missingness needs to be random. Use fixed bets; stop an
// upper bet before its first inadmissible assignment, even if it drew on.
const betCount = 24

type scoreSequence struct {
	lower, upper [betCount]float64
	stopped      [betCount]bool
	support      float64
}

type scoreRange struct {
	Low               float64 `json:"low"`
	High              float64 `json:"high"`
	EmptyIntersection bool    `json:"empty_intersection,omitempty"`
}

func (s *scoreSequence) add(h, lo, hi float64) {
	s.support += 1 - h
	for j := range betCount {
		fraction := math.Ldexp(1, -j-1)
		s.lower[j] += math.Log1p(fraction * lo)
		if fraction*(1-h) >= h {
			s.stopped[j] = true
		}
		if !s.stopped[j] {
			s.upper[j] += math.Log1p(-fraction * hi)
		}
	}
}

func (s *scoreSequence) bounds(n float64) scoreRange {
	lo, hi := -s.support, s.support
	for j := range betCount {
		// Sum 1/((j+1)(j+2)) <= 1. Reserve 2.5% for each direction.
		penalty := math.Log(40 * float64((j+1)*(j+2)))
		scale := math.Ldexp(1, j+1)
		// By AM-GM, the arithmetic mean of (1+lambda*m) is at
		// least its geometric mean even when the policy changes.
		lo = max(lo, n*math.Expm1((s.lower[j]-penalty)/n)*scale)
		if !s.stopped[j] {
			hi = min(hi, -n*math.Expm1((s.upper[j]-penalty)/n)*scale)
		}
	}
	// An empty intersection is possible on an exceptional path. Never
	// turn it into a directional claim.
	if lo > hi {
		return scoreRange{Low: -s.support / n, High: s.support / n, EmptyIntersection: true}
	}
	return scoreRange{Low: lo / n, High: hi / n}
}
