package subconscious

import "math"

// The typical-session question (docs/design/goal.md, Typical session): the
// change in the geometric mean cost. Its limits, reference, population and
// reading were fixed before any cluster was assigned at this holdout probability.
const (
	typicalHoldout = 0.5
	typicalFloor   = 0.01
	typicalCeiling = 10_000.0
	// typicalReference is close to the geometric mean of earlier clusters. It is
	// a constant because a centre learned from the data would move the scores of
	// later clusters whenever an earlier cost settles late.
	typicalReference = 2.0
	// typicalSpendGap bounds the unpriced part of a cluster's sub-mind spend.
	typicalSpendGap = 10.0
)

// typicalLog maps a cost to its position between the limits, in logs, relative
// to the reference. The limits are 1 apart.
func typicalLog(usd float64) float64 {
	return math.Log(min(max(usd, typicalFloor), typicalCeiling)/typicalReference) / math.Log(typicalCeiling/typicalFloor)
}

// typicalResult gives relative changes in cost, enabled against off: -0.1 is 10% cheaper.
type typicalResult struct {
	Off      int        `json:"off"`
	On       int        `json:"on"`
	Gaps     int        `json:"gaps"`     // incomplete costs
	OffFree  int        `json:"off_free"` // no main-agent cost
	OnFree   int        `json:"on_free"`
	Reading  string     `json:"reading"`
	Change   scoreRange `json:"change_anytime_95"`
	Complete scoreRange `json:"complete_only_anytime_95"`
}

type typicalEvidence struct {
	n, free       [2]int // off, enabled
	gaps          int
	all, complete scoreSequence
}

// add takes clusters in the order they started. With an unknown main cost the
// total can reach the ceiling; with only spend unknown, typicalSpendGap more.
// A cluster without main cost counts at the reference, inside the range it had
// while its cost was unknown, so settling it only narrows the interval.
func (e *typicalEvidence) add(off bool, h float64, v trialParts) {
	if h < typicalHoldout || h >= 1 || !money(v.main+v.spend) {
		return
	}
	arm := boolInt01(!off)
	e.n[arm]++
	if v.priced && v.main == 0 {
		v.main = typicalReference
		e.free[arm]++
	}
	complete := v.priced && v.billed
	lo := typicalLog(v.main + v.spend)
	hi := lo
	if !complete {
		hi = typicalLog(typicalCeiling)
		if v.priced {
			hi = typicalLog(v.main + v.spend + typicalSpendGap)
		}
		e.gaps++
	}
	// The score's mean is (1-h) times the off arm's position less the enabled one's.
	if off {
		lo, hi = lo*(1-h)/h, hi*(1-h)/h
	} else {
		lo, hi = -hi, -lo
	}
	e.all.add(h, lo, hi)
	if complete {
		e.complete.add(h, lo, hi)
	}
}

func (e *typicalEvidence) result() *typicalResult {
	if e.n[0] == 0 || e.n[1] == 0 {
		return nil
	}
	n := e.n[0] + e.n[1]
	r := &typicalResult{Off: e.n[0], On: e.n[1], Gaps: e.gaps, OffFree: e.free[0], OnFree: e.free[1], Reading: "not shown",
		Change: typicalChange(&e.all, n), Complete: typicalChange(&e.complete, n-e.gaps)}
	switch {
	case r.Change.EmptyIntersection:
	case r.Change.High < 0:
		r.Reading = "cheaper"
	case r.Change.Low > 0:
		r.Reading = "dearer"
	}
	return r
}

// typicalChange turns the bounds on the mean score into a relative change in cost.
func typicalChange(s *scoreSequence, n int) scoreRange {
	if n == 0 {
		s = &scoreSequence{support: 1}
		n = 1
	}
	ci := s.bounds(float64(n))
	change := func(score float64) float64 {
		position := min(1, max(-1, score*float64(n)/s.support))
		return math.Expm1(-position * math.Log(typicalCeiling/typicalFloor))
	}
	return scoreRange{Low: change(ci.High), High: change(ci.Low), EmptyIntersection: ci.EmptyIntersection}
}
