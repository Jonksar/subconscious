package subconscious

import (
	"encoding/json"
	"math"
	"testing"
)

func TestContinuousMissingChargeSensitivity(t *testing.T) {
	var b costTrial
	b.add(true, .25, 1, false)
	b.add(true, .5, 0, false)
	b.add(false, .5, 120, false)
	b.add(false, .75, 3, true)
	u := b.result().Uncapped
	if u.Low != nil || u.High != nil || u.Sensitivity == nil {
		t.Fatalf("missing sides %+v", u)
	}
	s := u.Sensitivity
	if s.Off != 2 || s.On != 1 || s.OffWeight != 1 || s.OnWeight != .25 || s.Recorded != -30 {
		t.Fatalf("sensitivity %+v", s)
	}
}

func TestContinuousUncapped(t *testing.T) {
	var b costTrial
	b.add(true, .25, 100, true)
	b.add(false, .5, 0, true)
	u := b.result().Uncapped
	if u.Low == nil || u.High == nil || *u.Low != 150 || *u.High != 150 || u.Gaps != 0 {
		t.Fatalf("complete scores 300 and 0: %+v", u)
	}
	missingOff := b
	missingOff.add(true, .5, 120, false)
	u = missingOff.result().Uncapped
	if u.Low == nil || *u.Low != 140 || u.High != nil || u.Gaps != 1 {
		t.Fatalf("incomplete off bill above cap: %+v", u)
	}
	b.add(false, .5, 120, false)
	u = b.result().Uncapped
	if u.Low != nil || u.High == nil || *u.High != 60 || u.Gaps != 1 {
		t.Fatalf("incomplete above cap: %+v", u)
	}
	b.add(true, .5, 0, false)
	u = b.result().Uncapped
	if u.Low != nil || u.High != nil || u.Gaps != 2 {
		t.Fatalf("both directions open: %+v", u)
	}
}

func TestContinuousCostBounds(t *testing.T) {
	var b costTrial
	b.add(true, .5, 0, true)
	b.add(false, .5, 4, true)
	r := b.result()
	if r == nil || r.Low != -2 || r.High != -2 || r.Off != 1 || r.On != 1 || r.Gaps != 0 {
		t.Fatalf("zero-cost arm: %+v", r)
	}
	b.add(false, .5, 1, false)
	r = b.result()
	if r.Gaps != 1 || math.Abs(r.Low+104.0/3) > 1e-8 || math.Abs(r.High+5.0/3) > 1e-8 {
		t.Fatalf("partial cost: %+v", r)
	}
	var mixed costTrial
	mixed.add(true, .25, 10, true)
	mixed.add(false, .75, 2, true)
	if got := mixed.result(); got.Low != 14 || got.High != 14 {
		t.Fatalf("weighted: %+v", got)
	}
	var sparse costTrial
	sparse.add(false, .5, 2, true)
	if sparse.result() != nil {
		t.Fatal("single arm comparison")
	}
}

func TestContinuousEvidenceEndToEnd(t *testing.T) {
	var rows []settleRow
	for i, line := range []string{
		`{"event":"cluster_started","cluster":"a","holdout":true,"draw":0.1,"holdout_p":0.5,"at":10}`,
		`{"event":"cluster_started","cluster":"b","holdout":false,"draw":0.9,"holdout_p":0.5,"at":10}`,
		`{"event":"cluster_started","cluster":"c","holdout":false,"draw":0.9,"holdout_p":0.5,"at":27}`,
		`{"event":"outcome_settled","cluster":"a","kind":"system_cost","holdout":true,"window":[10,20],"status":"complete","usd":8,"work_v1":{"lookup":6,"repair":2}}`,
		`{"event":"outcome_settled","cluster":"b","kind":"system_cost","holdout":false,"window":[10,20],"status":"complete","usd":2,"known_spend_usd":1}`,
		`{"event":"started","session":"s","job":"a"}`, `{"event":"started","session":"s","job":"b"}`,
		`{"event":"delivered","job":"a","at":11,"message":"group","message_bytes":12}`,
		`{"event":"delivered","job":"b","at":11,"message":"group","message_bytes":12}`,
	} {
		r, ok := parseSettleRow(i, []byte(line))
		if !ok {
			t.Fatal(i)
		}
		rows = append(rows, r)
	}
	x := &settleIndex{in: settleInput{now: 30, rows: rows, set: clusterSettings{Horizon: 10}, steps: []mainStep{{session: "s", at: dashboardTime(12), write: apiCost{known: true, usd: .01}}}}}
	run := func() continuousReport { return continuousEstimate(rows, x, 0, map[string]workBill{"b": {Check: 2}}) }
	got := run()
	if got.Pending != 1 || got.Net == nil || got.Net.Low != -46 || got.Net.High != 2.5 || got.Work["lookup"].Low != 3 || got.Work["check"].Low != -1 || got.Work["repair"].Low != 1 || got.Attention.Messages != 1 || got.Attention.USD != .03 {
		t.Fatalf("trial %+v net %+v", got, got.Net)
	}
	x.byID = map[string]*settleCluster{"b": {cluster: cluster{ID: "b", Started: 10}, assigned: true, createdLine: 1}}
	x.jobs = map[string]*settleJob{"job": {cluster: "b", at: 11, research: []apiCost{{known: true, usd: 5}}, judging: []apiCost{{known: true, usd: 2}}}}
	x.jobOrder = []string{"job"}
	x.bindings = []settleBinding{{waker: "job", cost: apiCost{known: true, usd: 3}, at: 11}}
	if got := run(); got.Net.Low != -46 || got.Net.High != 2.5 || got.Net.Uncapped.Low != nil || got.Net.Uncapped.High == nil || *got.Net.Uncapped.High != 2.5 || got.Net.Gaps != 1 {
		t.Fatalf("later prices changed the settled floor: %+v", got.Net)
	}
	rows[4], _ = parseSettleRow(4, []byte(`{"event":"outcome_settled","cluster":"b","kind":"system_cost","holdout":false,"window":[10,20],"status":"complete","usd":"oops","spend_usd":0}`))
	if got := run(); got.Net.Gaps != 1 || got.Work["check"].Gaps != 1 {
		t.Fatal("malformed bill silently counted")
	}
	rows[4], _ = parseSettleRow(4, []byte(`{"event":"outcome_settled","cluster":"b","kind":"system_cost","holdout":false,"window":[10,20],"status":"complete","usd":0,"spend_usd":0}`))
	if got := run(); got.Net.Gaps != 0 || got.Work["repair"].Gaps != 0 || got.Work["check"].Low != 0 {
		t.Fatal("complete zero with no priced calls treated as missing")
	}
	rows[4], _ = parseSettleRow(4, []byte(`{"event":"outcome_settled","cluster":"b","kind":"system_cost","holdout":false,"window":[10,20],"status":"missing","spend_usd":40}`))
	if got := run(); got.Net.High != -16 || got.Net.Low != -46 {
		t.Fatal("discarded known background cost")
	}
	rows[4], _ = parseSettleRow(4, []byte(`{"event":"outcome_settled","cluster":"b","kind":"system_cost","holdout":false,"window":[10,14],"status":"censored","usd":70,"spend_usd":10}`))
	if got := run(); got.Net.High != -36 || got.Net.Low != -46 || got.Net.Gaps != 1 {
		t.Fatalf("lost censored floor: %+v", got.Net)
	}
	rows[0].Draw = .9
	rows[0].raw = []byte(`{"draw":0.9}`)
	if got := run(); got.Net != nil || got.Invalid != 1 {
		t.Fatal("inconsistent assignment was trusted")
	}
}

func TestContinuousCallLabels(t *testing.T) {
	for raw, want := range map[string]workKind{
		`[{"type":"tool_use","name":"Read"}]`:                                                      lookupWork,
		`[{"type":"tool_use","name":"Bash","input":{"command":"go test ./..."}}]`:                  checkWork,
		`[{"type":"text","text":"I was wrong about the path."},{"type":"tool_use","name":"Edit"}]`: repairWork,
		`[{"type":"tool_use","name":"Bash","input":{"command":"echo go test"}}]`:                   otherWork,
	} {
		var blocks []workBlock
		if err := json.Unmarshal([]byte(raw), &blocks); err != nil {
			t.Fatal(err)
		}
		if got := classifyWork(blocks); got != want {
			t.Errorf("%s: %v", raw, got)
		}
	}
}
