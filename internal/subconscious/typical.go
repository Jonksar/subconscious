package subconscious

import "math"

// The typical-session question (docs/design/goal.md, Typical session): the
// change in the geometric mean cost. Its limits, population and reading were
// fixed before any cluster was assigned at this holdout probability.
const (
	typicalHoldout = 0.5
	typicalFloor   = 0.01
	typicalCeiling = 10_000.0
	// typicalSpendGap bounds the unpriced part of a cluster's sub-mind spend.
	typicalSpendGap = 10.0
)

// typicalLog maps a cost to its position in [0, 1] between the limits, in logs.
func typicalLog(usd float64) float64 {
	return math.Log(min(max(usd, typicalFloor), typicalCeiling)/typicalFloor) / math.Log(typicalCeiling/typicalFloor)
}

// typicalResult gives relative changes in cost, enabled against off: -0.1 is 10% cheaper.
type typicalResult struct {
	Off      int        `json:"off"`
	On       int        `json:"on"`
	Gaps     int        `json:"gaps"` // incomplete costs
	Reading  string     `json:"reading"`
	Change   scoreRange `json:"change_anytime_95"`
	Complete scoreRange `json:"complete_only_anytime_95"`
}

type typicalEvidence struct {
	off, on, gaps int
	all, complete scoreSequence
	sum           float64 // positions of earlier complete clusters
}

// add takes clusters in the order they started. With an unknown main cost the
// total can reach the ceiling; with only spend unknown, typicalSpendGap more.
func (e *typicalEvidence) add(off bool, h float64, v trialParts) {
	usd := v.main + v.spend
	if h < typicalHoldout || h >= 1 || !money(usd) {
		return
	}
	complete := v.priced && v.billed
	known := e.off + e.on - e.gaps
	centre := 0.5
	if known > 0 {
		centre = e.sum / float64(known)
	}
	lo := typicalLog(usd) - centre
	hi := lo
	if !complete {
		hi = 1 - centre
		if v.priced {
			hi = typicalLog(usd+typicalSpendGap) - centre
		}
		e.gaps++
	}
	// The score's mean is (1-h) times the off arm's position less the enabled
	// one's, whatever the centre, because the centre precedes the draw.
	if off {
		e.off++
		lo, hi = lo*(1-h)/h, hi*(1-h)/h
	} else {
		e.on++
		lo, hi = -hi, -lo
	}
	e.all.add(h, lo, hi)
	if complete {
		e.complete.add(h, lo, hi)
		e.sum += typicalLog(usd)
	}
}

func (e *typicalEvidence) result() *typicalResult {
	if e.off == 0 || e.on == 0 {
		return nil
	}
	n := e.off + e.on
	r := &typicalResult{Off: e.off, On: e.on, Gaps: e.gaps, Reading: "not shown",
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
