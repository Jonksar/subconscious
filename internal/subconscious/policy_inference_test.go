package subconscious

import (
	"encoding/json"
	"math"
	"math/rand/v2"
	"testing"
)

func TestPolicyLegacyScoreHasNoRepeatedInterval(t *testing.T) {
	var r continuousReport
	if err := json.Unmarshal([]byte(`{"net":{"low":-4,"high":0,"radius":12}}`), &r); err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	var saved struct {
		Net map[string]any `json:"net"`
	}
	if err := json.Unmarshal(data, &saved); err != nil {
		t.Fatal(err)
	}
	if saved.Net["anytime_95"] != nil || saved.Net["radius"] != 12. {
		t.Fatalf("legacy interval changed: %s", data)
	}
}

func TestPolicyHurdle(t *testing.T) {
	var p policyEvidence
	// Equal arms; positive mean among off is 12, 50% positive. On has
	// two zero main bills, but its background calls cost $1 and $3.
	p.add(true, .5, 0, true, 0, true)
	p.add(true, .5, 12, true, 0, true)
	p.add(false, .5, 0, true, 1, true)
	p.add(false, .5, 0, true, 3, true)
	r := p.result()
	if r.Off.Zero != 1 || *r.Off.PositiveShare != .5 || *r.Off.PositiveMean != 12 || *r.On.PositiveShare != 0 || r.On.PositiveMean != nil || *r.MainScore != 3 || *r.Spend != 1 || *r.Net != 2 {
		t.Fatalf("unexpected result %+v", r)
	}
	p.add(false, .5, 0, false, 2, true)
	r = p.result()
	if r.Net != nil || r.MainScore != nil || r.On.PositiveShare != nil || r.On.Missing != 1 || r.On.Zero != 2 || *r.Spend != 1.2 {
		t.Fatalf("missing main %+v", r)
	}
	var q policyEvidence
	q.add(true, .25, 2, true, 0, true)
	q.add(false, .75, 1, true, 1, false)
	v := q.result()
	if v.Spend != nil || v.Net != nil || *v.MainScore != 2.5 || v.On.Missing != 0 || v.UnknownSpend != 1 {
		t.Fatalf("partial spend %+v", v)
	}
}

func TestPolicySettledRows(t *testing.T) {
	var rows []settleRow
	appendRow := func(raw string) {
		r, ok := parseSettleRow(len(rows), []byte(raw))
		if !ok {
			t.Fatal("bad fixture")
		}
		rows = append(rows, r)
	}
	appendRow(`{"event":"cluster_started","at":11,"cluster":"b","holdout":false,"holdout_p":0.5,"draw":0.9}`)
	appendRow(`{"event":"cluster_started","at":10,"cluster":"a","holdout":true,"holdout_p":0.25,"draw":0.1}`)
	appendRow(`{"event":"outcome_settled","cluster":"a","kind":"system_cost","holdout":true,"window":[10,20],"status":"complete","usd":3,"spend_usd":0}`)
	run := func() continuousReport {
		return continuousEstimate(rows, &settleIndex{in: settleInput{now: 30, set: clusterSettings{Horizon: 10}}}, 0, nil)
	}
	for _, test := range []struct {
		fields      string
		unknown     int
		mainMissing int
		low, high   float64
		spendMean   float64
		netHigh     float64
	}{
		{`"window":[11,21],"status":"complete","usd":0,"spend_usd":2`, 0, 0, 0, 0, 1, 3.5},
		{`"window":[11,21],"status":"missing","spend_usd":2`, 0, 1, 0, 1, 1, 3.5},
		{`"window":[11,16],"status":"missing","spend_usd":2`, 1, 1, 0, 1, 0, 3.5},
		{`"window":[11,16],"status":"censored","usd":1,"spend_usd":1`, 1, 1, 1, 1, 0, 3.5},
		{`"window":[11,16],"status":"censored","usd":0,"spend_usd":2`, 1, 1, 0, 1, 0, 3.5},
		{`"window":[11,21],"status":"complete","usd":2,"spend_usd":"bad"`, 1, 0, 1, 1, 0, 3.5},
		{`"window":[11,21],"status":"complete","usd":17,"spend_usd":3,"known_spend_usd":"bad"`, 0, 0, 1, 1, 1.5, -5.5},
		{`"window":[11,21],"status":"complete","usd":17,"spend_usd":"bad","known_spend_usd":3`, 1, 0, 1, 1, 0, -5.5},
		{`"window":[11,21],"status":"complete","usd":"bad","spend_usd":3`, 0, 1, 0, 1, 1.5, 3},
		{`"window":[11,21],"status":"complete","usd":17,"spend_usd":0,"known_spend_usd":"bad"`, 0, 0, 1, 1, 0, -4},
		{`"window":[11,21],"status":"complete","usd":17,"spend_usd":"bad","known_spend_usd":0`, 1, 0, 1, 1, 0, -4},
		{`"window":[11,21],"status":"missing","spend_usd":3,"known_spend_usd":"bad"`, 0, 1, 0, 1, 1.5, 3},
		{`"window":[11,16],"status":"censored","usd":1,"spend_usd":"bad","known_spend_usd":3`, 1, 1, 1, 1, 0, 2.5},
	} {
		rows = rows[:3]
		appendRow(`{"event":"outcome_settled","cluster":"b","kind":"system_cost","holdout":false,` + test.fields + `}`)
		r := run()
		p := r.Policy
		u := r.Net.Uncapped
		complete := test.mainMissing == 0 && test.unknown == 0
		wantLow := -45.5
		if complete {
			wantLow = test.netHigh
		}
		if p.UnknownSpend != test.unknown || p.On.Missing != test.mainMissing || p.On.ShareLow != test.low || p.On.ShareHigh != test.high ||
			(p.Spend == nil) != (test.unknown > 0) || p.Spend != nil && *p.Spend != test.spendMean ||
			(p.MainScore == nil) != (test.mainMissing > 0) || (p.Net != nil) != complete || p.Net != nil && *p.Net != test.netHigh ||
			r.Net.Low != wantLow || r.Net.High != test.netHigh || u.High == nil || *u.High != test.netHigh || (u.Gaps == 0) != complete {
			t.Errorf("%s: policy %+v; net %+v", test.fields, p, r.Net)
		}
	}
}

func TestPolicyReportRepeatedLookIntervals(t *testing.T) {
	var rows []settleRow
	for i, raw := range []string{
		`{"event":"cluster_started","at":10,"cluster":"a","holdout":true,"holdout_p":0.5,"draw":0.1}`,
		`{"event":"cluster_started","at":11,"cluster":"b","holdout":false,"holdout_p":0.5,"draw":0.9}`,
	} {
		r, ok := parseSettleRow(i, []byte(raw))
		if !ok {
			t.Fatal("bad fixture")
		}
		rows = append(rows, r)
	}
	r := continuousEstimate(rows, &settleIndex{in: settleInput{now: 30, set: clusterSettings{Horizon: 10}}}, 0, nil)
	data, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	var report struct {
		Net, Acceptance map[string]json.RawMessage
		Work            map[string]map[string]json.RawMessage
	}
	if err := json.Unmarshal(data, &report); err != nil {
		t.Fatal(err)
	}
	if report.Net["anytime_95"] == nil || report.Acceptance["anytime_95"] == nil {
		t.Errorf("net or acceptance omitted its repeated-look interval: %s", data)
	}
	for _, key := range []string{"lookup", "check", "repair", "other", "advice"} {
		if work := report.Work[key]; work["low"] == nil || work["anytime_95"] != nil {
			t.Errorf("%s should have fixed-look bounds only: %v", key, work)
		}
	}
}

func TestPolicyAcceptance(t *testing.T) {
	var rows []settleRow
	for _, raw := range []string{
		`{"event":"cluster_started","at":10,"cluster":"a","holdout":true,"holdout_p":0.5,"draw":0.1}`,
		`{"event":"cluster_started","at":11,"cluster":"b","holdout":false,"holdout_p":0.5,"draw":0.9}`,
		`{"event":"outcome_settled","cluster":"a","kind":"system_acceptance","holdout":true,"window":[10,20],"status":"complete","tasks":2,"accepted":1,"missing_tasks":0}`,
		`{"event":"outcome_settled","cluster":"b","kind":"system_acceptance","holdout":false,"window":[11,21],"status":"complete","tasks":4,"accepted":3,"missing_tasks":1}`,
	} {
		r, ok := parseSettleRow(len(rows), []byte(raw))
		if !ok {
			t.Fatal("bad fixture")
		}
		rows = append(rows, r)
	}
	run := func() *acceptanceContrast {
		return continuousEstimate(rows, &settleIndex{in: settleInput{now: 30, set: clusterSettings{Horizon: 10}}}, 0, nil).Acceptance
	}
	q := run()
	if q.Low != .25 || q.High != .5 || q.Gaps != 1 || q.Sequence.Low < -1 || q.Sequence.High > 1 {
		t.Fatalf("partial task cohort: %+v", q)
	}
	rows[3].raw = []byte(`{"tasks":4,"accepted":4,"missing_tasks":1}`)
	if q = run(); q.Low != -.5 || q.High != .5 || q.Gaps != 1 {
		t.Fatalf("invalid counts: %+v", q)
	}
	rows = rows[:2]
	if q = run(); q.Low != -1 || q.High != 1 || q.Gaps != 2 {
		t.Fatalf("no outcomes: %+v", q)
	}
}

func TestPolicySequential(t *testing.T) {
	b := costTrial{sequence: &scoreSequence{}}
	partial := costTrial{sequence: &scoreSequence{}}
	for range 5000 {
		b.add(true, .5, 10, true)
		b.add(false, .5, 2, true)
		partial.add(true, .5, 10, true)
		partial.add(false, .5, 2, false)
	}
	a, c := b.result().Sequence, partial.result().Sequence
	if !(a.Low > 0 && a.Low < 4 && a.High > 4 && a.High < 5 && c.Low < 0 && c.High == a.High) {
		t.Fatalf("full %+v partial %+v", a, c)
	}
	extreme := costTrial{sequence: &scoreSequence{}}
	extreme.add(true, .001, 100, false)
	extreme.add(false, .999, 0, false)
	if _, err := json.Marshal(extreme.result()); err != nil {
		t.Fatal(err)
	}
}

func TestPolicyCalibration(t *testing.T) {
	rng := rand.New(rand.NewPCG(1234, 5678))
	const runs = 1000
	const horizon = 5000
	for _, benefit := range []float64{0, 6, -6} {
		misses, detect, early := 0, 0, 0
		var bias float64
		for range runs {
			b := costTrial{sequence: &scoreSequence{}}
			truth, actual := 0., 0.
			missed := false
			for i := 1; i <= horizon; i++ {
				h := .25
				if i > 100 && actual < 0 {
					h = .5
				}
				y0, y1 := 0., 0.
				if i%2 == 0 {
					y0, y1 = 12+benefit, 12
				}
				truth += (1 - h) * (y0 - y1)
				off := rng.Float64() < h
				cost := y1
				if off {
					cost = y0
					actual += (1 - h) / h * y0
				} else {
					actual -= y1
				}
				// Simulate cost-dependent censoring, restricted to paid on-arm calls.
				full := off || cost == 0 || i%57 != 0
				if !full {
					cost /= 2
				}
				b.add(off, h, cost, full)
				if i%10 == 0 && b.on > 0 && b.off > 0 {
					ci := b.result().Sequence
					if i == 1000 && (ci.Low > 0 && benefit > 0 || ci.High < 0 && benefit < 0) {
						early++
					}
					mu := truth / float64(i)
					if ci.Low > mu || ci.High < mu {
						missed = true
					}
				}
			}
			if missed {
				misses++
			}
			bias += (actual - truth) / horizon
			ci := b.result().Sequence
			if ci.Low > 0 && benefit > 0 || ci.High < 0 && benefit < 0 {
				detect++
			}
		}
		t.Logf("effect %.0f: %d/%d paths missed, %d early, %d final sign detections, mean score error %.5f", benefit, misses, runs, early, detect, bias/runs)
		if misses > 50 || math.Abs(bias/runs) > .1 || benefit != 0 && detect < runs*8/10 {
			t.Fatal("coverage or bias")
		}
	}
}
