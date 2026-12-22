package subconscious

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// hostError is the message the host writes itself when the provider refuses a call.
func (f *settleFixture) hostError(session string, at float64) {
	line, _ := json.Marshal(map[string]any{"type": "assistant", "timestamp": time.Unix(int64(at), 0).UTC(), "sessionId": session,
		"cwd": "/r", "message": map[string]any{"id": fmt.Sprintf("e%v", at), "model": "<synthetic>",
			"content": []any{map[string]any{"type": "text", "text": "API Error: 429"}}, "usage": map[string]any{"input_tokens": 0, "output_tokens": 0}}})
	path := filepath.Join(f.root, "p", session+".jsonl")
	f.files[path] = append(f.files[path], string(line))
}

func unansweredRows(run settleRun) (rows []map[string]any) {
	for _, row := range run.rows {
		if row["event"] == unansweredEvent {
			rows = append(rows, row)
		}
	}
	return rows
}

func TestSettleProvesAClusterUnanswered(t *testing.T) {
	for _, tc := range []struct {
		name  string
		build func(*settleFixture)
		cost  any // of the system outcome; nil when missing
		want  int
	}{
		{"host errors only", func(f *settleFixture) { f.hostError("s1", settleT+20) }, 0.0, 1},
		{"answered after the window", func(f *settleFixture) {
			f.hostError("s1", settleT+20)
			f.step("s1", "", "late", settleT+week+20, "feat/a", 1, "m")
		}, 0.0, 1},
		{"one free answer", func(f *settleFixture) {
			f.hostError("s1", settleT+20)
			f.step("s1", "", "m1", settleT+30, "feat/a", 0, "m")
		}, 0.0, 0},
		{"free answer to a subagent", func(f *settleFixture) {
			f.hostError("s1", settleT+20)
			f.step("s1", "sub", "m1", settleT+30, "feat/a", 0, "m")
		}, 0.0, 0},
		{"paid answer", func(f *settleFixture) { f.step("s1", "", "m1", settleT+30, "feat/a", 1, "m") }, 1.0, 0},
		{"no transcript", func(*settleFixture) {}, nil, 0},
		{"unreadable line", func(f *settleFixture) {
			f.hostError("s1", settleT+20)
			path := filepath.Join(f.root, "p", "s1.jsonl")
			f.files[path] = append(f.files[path], `{"type":"assistant","timestamp":"`+time.Unix(int64(settleT+30), 0).UTC().Format(time.RFC3339)+`",`)
		}, nil, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newSettleFixture(t)
			c := clusterID("s1", 1, settleT+10)
			f.rows(segmentStarted("s1", 1, settleT), taskStarted(taskA, "feat/a", settleT+10, "s1"), taskSeen(taskA, "s1", 1, settleT+10))
			tc.build(f)
			run, _ := f.settle(false, &fakeRunner{})
			if usd := outcomesBy(run.rows)["system_cost "]["usd"]; usd != tc.cost {
				t.Fatalf("system cost = %v, want %v", usd, tc.cost)
			}
			rows := unansweredRows(run)
			if len(rows) != tc.want {
				t.Fatalf("unanswered rows = %v, want %d", rows, tc.want)
			}
			if tc.want == 1 && rows[0]["cluster"] != c {
				t.Fatalf("unanswered row = %v, want cluster %s", rows[0], c)
			}
			if again, _ := f.settle(false, &fakeRunner{}); len(again.rows) != 0 {
				t.Fatalf("second run wrote %v", again.rows)
			}
		})
	}
}

// A zero settled before the rule existed is proved from its transcript, and the
// proof appends to the ledger without writing the outcome again. While the
// transcript is gone nothing is claimed.
func TestSettleProvesAnOlderZeroUnansweredWithoutRewritingIt(t *testing.T) {
	f := newSettleFixture(t)
	c := clusterID("s1", 1, settleT+10)
	f.rows(segmentStarted("s1", 1, settleT), taskStarted(taskA, "feat/a", settleT+10, "s1"), taskSeen(taskA, "s1", 1, settleT+10),
		map[string]any{"event": "outcome_settled", "kind": "system_cost", "cluster": c, "logic": 4, "status": statusComplete, "usd": 0,
			"window": []float64{settleT + 10, settleT + 10 + week}, "at": settleT + week + 10},
		map[string]any{"event": "outcome_settled", "kind": "system_acceptance", "cluster": c, "logic": 4, "status": statusComplete,
			"accepted": 0, "tasks": 1, "missing_tasks": 0, "at": settleT + week + 10})
	ledger := filepath.Join(f.a.state, "ledger.jsonl")
	before, err := os.ReadFile(ledger)
	if err != nil {
		t.Fatal(err)
	}
	if run, _ := f.settle(false, nil); len(run.rows) != 0 {
		t.Fatalf("claimed something without a transcript: %v", run.rows)
	}
	f.hostError("s1", settleT+20)
	path := filepath.Join(f.root, "p", "s1.jsonl")
	good := f.files[path]
	f.files[path] = append(slices.Clone(good), `{"type":"assistant","timestamp":"`+time.Unix(int64(settleT+30), 0).UTC().Format(time.RFC3339)+`",`)
	if run, _ := f.settle(false, nil); len(run.rows) != 0 {
		t.Fatalf("claimed something past an unreadable line: %v", run.rows)
	}
	f.files[path] = good
	if run, _ := f.settle(true, nil); len(unansweredRows(run)) != 1 {
		t.Fatalf("dry run rows = %v", run.rows)
	}
	run, _ := f.settle(false, nil)
	if len(run.rows) != 1 || len(unansweredRows(run)) != 1 {
		t.Fatalf("rows = %v, want only the proof", run.rows)
	}
	after, err := os.ReadFile(ledger)
	if err != nil || !strings.HasPrefix(string(after), string(before)) {
		t.Fatalf("the ledger was rewritten: %v", err)
	}
	rows, err := f.a.settleLedger()
	if err != nil {
		t.Fatal(err)
	}
	if kept, left := splitOutcomes(rows); len(kept) != 0 || len(left) != 1 {
		t.Fatalf("kept %v, left out %v", kept, left)
	}
}

func TestUnansweredClustersLeaveTheModelInBothArms(t *testing.T) {
	outcome := func(cluster, kind, rule string, usd float64) map[string]any {
		row := featureOutcome(cluster, kind, rule)
		row["usd"], row["window"] = usd, []float64{2, 9}
		return row
	}
	started := func(cluster string, holdout bool) map[string]any {
		return map[string]any{"event": "cluster_started", "cluster": cluster, "holdout": holdout, "period": 1}
	}
	proof := func(cluster, kind, rule string) map[string]any {
		row := map[string]any{"event": unansweredEvent, "cluster": cluster, "kind": kind, "window": []float64{1, 9}}
		if rule != "" {
			row["agent"], row["stimulus"] = rule, "prompt"
		}
		return row
	}
	rows := featureLedger(t, started("on", false), started("off", true), started("free", false), started("paid", false),
		outcome("on", "system_cost", "", 0), outcome("on", "system_acceptance", "", 0), outcome("on", "rule_cost", "research", 0),
		outcome("on", "rule_cost", "late", 3), // answered after the cluster's window, inside this rule's
		outcome("off", "system_cost", "", 0), outcome("free", "system_cost", "", 0), outcome("paid", "system_cost", "", 2),
		proof("on", "system_cost", ""), proof("on", "rule_cost", "research"), proof("off", "system_cost", ""),
		proof("paid", "system_cost", "")) // a proof never hides a cost
	kept, left := splitOutcomes(rows)
	names := func(outcomes []clusterOutcome) (out []string) {
		for _, o := range outcomes {
			out = append(out, o.Cluster+"/"+o.Agent)
		}
		return out
	}
	if got := fmt.Sprint(names(kept)); got != "[on/late free/ paid/]" {
		t.Errorf("kept %s, want the free answer and every paid outcome", got)
	}
	if got := fmt.Sprint(names(left)); got != "[on/ on/research off/]" {
		t.Errorf("left out %s", got)
	}
	if got := settledOutcomes(rows); fmt.Sprint(names(got)) != fmt.Sprint(names(kept)) {
		t.Errorf("model rows = %v", names(got))
	}
	rates := reportWakeRates(rows, newSettleIndex(settleInput{rows: rows}))
	if _, ok := rates["research\x00prompt"]; ok || rates["late\x00prompt"].Clusters != 1 {
		t.Errorf("wake rates %v, want only the answered rule", rates)
	}
	longer := outcome("off", "system_cost", "", 0)
	longer["window"] = []float64{2, 10}
	if _, left := splitOutcomes(featureLedger(t, longer, proof("off", "system_cost", ""))); len(left) != 0 {
		t.Error("a proof covered a window longer than its own")
	}
}

func TestUnansweredNeedsEveryTranscriptDirectoryRead(t *testing.T) {
	c := &settleCluster{cluster: cluster{ID: "c", Started: 1, Sessions: []string{"s1"}}}
	x := &settleIndex{in: settleInput{coverage: &stepCoverage{mainPaths: []string{"/p/s1.jsonl"}}}}
	key := outcomeKey("system_cost", "c", "", "")
	if x.unanswered(c, key, 9) == nil {
		t.Fatal("no proof from a complete read")
	}
	x.in.coverage.gaps = []stepGap{{reason: "unreadable transcript directory"}}
	if row := x.unanswered(c, key, 9); row != nil {
		t.Errorf("proof %v with an unread directory", row)
	}
}

// The rule a cluster's window can outlast is judged on its own end, and work
// before the rule became eligible still counts as an answer.
func TestSettleProvesARuleOutcomeOnItsOwnWindow(t *testing.T) {
	for _, tc := range []struct {
		name string
		at   float64 // the one answered call
		want string
	}{
		{"never", 0, "[system_cost rule_cost]"},
		{"before eligibility", settleT + 30, "[]"},
		{"after the cluster's window, inside the rule's", settleT + 10 + week + 50, "[system_cost]"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newSettleFixture(t)
			c := clusterID("s1", 1, settleT+10)
			f.rows(segmentStarted("s1", 1, settleT), taskStarted(taskA, "feat/a", settleT+10, "s1"), taskSeen(taskA, "s1", 1, settleT+10),
				eligible(c, "research", "prompt", false, settleT+100))
			f.hostError("s1", settleT+20)
			if tc.at > 0 {
				f.step("s1", "", "m1", tc.at, "feat/a", 1, "m")
			}
			run, _ := f.settle(false, &fakeRunner{})
			var kinds []any
			for _, row := range unansweredRows(run) {
				kinds = append(kinds, row["kind"])
			}
			if got := fmt.Sprint(kinds); got != tc.want {
				t.Errorf("proved %s, want %s", got, tc.want)
			}
		})
	}
}

func TestArmBalanceReportsAndTestsTheUnansweredShare(t *testing.T) {
	check := func(left [2]int) checkResult {
		d := balanceFixture(t, 200, nil, nil)
		for arm, n := range left {
			for i := range n {
				o := clusterOutcome{Cluster: fmt.Sprintf("left %d/%d", arm, i), Agent: "m", Stimulus: "s", Arm: armWithheld, Status: statusComplete,
					Operating: apiCost{usd: 0.5, known: i > 0}, Learning: apiCost{known: true}}
				if arm == 1 {
					o.Arm = armDelivered
				}
				d.left = append(d.left, o, clusterOutcome{Cluster: o.Cluster, Agent: "other", Stimulus: "s", Arm: o.Arm, Status: statusComplete})
			}
		}
		return d.armBalance(d.scopes[1])
	}
	if got := check([2]int{}); got.Status != checkPass {
		t.Errorf("nothing unanswered: %+v", got)
	}
	got := check([2]int{0, 100})
	if got.Status != checkFail {
		t.Errorf("unanswered in one arm only: %+v", got)
	}
	for label, want := range map[string]float64{"unanswered untreated": 0, "unanswered treated": 100, "ended untreated": 200, "ended treated": 300,
		"unanswered spend": 49.5, "unanswered with unknown spend": 1} {
		if got.Evidence[label] != want {
			t.Errorf("%s = %v, want %v", label, got.Evidence[label], want)
		}
	}
	d := balanceFixture(t, 3, nil, nil)
	d.left = []clusterOutcome{{Cluster: "x", Agent: "m", Stimulus: "s", Arm: armDelivered, Status: statusComplete}}
	if few := d.armBalance(d.scopes[1]); few.Status != checkNotShown || few.Evidence["unanswered treated"] != 1 {
		t.Errorf("the count is missing while data is scarce: %+v", few)
	}
}

func TestArmBalanceCountsPeriodsWithNoAnsweredOutcome(t *testing.T) {
	left := func(period int, arm string) clusterOutcome {
		return clusterOutcome{Cluster: fmt.Sprintf("left %d %s", period, arm), Agent: "m", Stimulus: "s", Period: period, Arm: arm,
			Status: statusComplete, Operating: apiCost{usd: 0.5, known: true}, Learning: apiCost{known: true}}
	}
	for _, tc := range []struct {
		name                            string
		target                          int
		kept, untreated, treated, spend float64
	}{
		{"outages between answered periods and in the target period", 3, 200, 1, 2, 1.5},
		{"outages before and after an answered target period", 2, 100, 0, 0, 0},
		{"no target period", 0, 100, 1, 1, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := balanceFixture(t, 200, nil, func(_, cluster int, row *clusterOutcome, _ map[string]any) { row.Period = 2 * (cluster % 2) })
			d.s.Model.TargetPeriod = tc.target
			d.left = []clusterOutcome{left(1, armDelivered), left(3, armDelivered), left(3, armWithheld)}
			got := d.armBalance(d.scopes[1])
			for label, want := range map[string]float64{"unanswered untreated": tc.untreated, "unanswered treated": tc.treated,
				"ended untreated": tc.kept + tc.untreated, "ended treated": tc.kept + tc.treated, "unanswered spend": tc.spend} {
				if got.Evidence[label] != want {
					t.Errorf("%s = %v, want %v", label, got.Evidence[label], want)
				}
			}
			if diff := got.Evidence["unanswered share difference"]; diff != 0 {
				t.Errorf("share difference %v, want 0 over the answered periods", diff)
			}
		})
	}
}

func TestArmBalanceOmitsUnansweredCountsWithoutAnsweredOutcomes(t *testing.T) {
	d := newCheckData(nil, nil, defaultCheckSettings())
	d.left = []clusterOutcome{{Cluster: "x", Status: statusComplete}}
	got := d.armBalance(d.scopes[0])
	if got.Status != checkNotShown || len(got.Evidence) != 0 {
		t.Errorf("counts claimed without an answered outcome: %+v", got)
	}
}

func TestArmBalanceReportsLearningSpendOfUnansweredRuleOutcomes(t *testing.T) {
	for _, tc := range []struct {
		name                string
		arm                 string
		operating, learning any
		want                map[string]float64
	}{
		{"withheld", armWithheld, 0.0, 0.4, map[string]float64{"unanswered spend": 0.4}},
		{"delivered", armDelivered, 0.3, 0.1, map[string]float64{"unanswered spend": 0.4}},
		{"unknown learning", armWithheld, 0.0, nil, map[string]float64{"unanswered with unknown spend": 1}},
		{"unknown operating", armDelivered, nil, 0.1, map[string]float64{"unanswered with unknown spend": 1}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			row := map[string]any{"event": "outcome_settled", "kind": "rule_cost", "cluster": "left", "agent": "m", "stimulus": "s", "arm": tc.arm,
				"status": statusComplete, "usd": 0, "window": []float64{2, 9}, "operating_usd": tc.operating, "learning_usd": tc.learning}
			proof := map[string]any{"event": unansweredEvent, "kind": "rule_cost", "cluster": "left", "agent": "m", "stimulus": "s", "window": []float64{1, 9}}
			d := balanceFixture(t, 30, nil, nil)
			_, d.left = splitOutcomes(featureLedger(t, row, proof))
			got := d.armBalance(d.scopes[1]).Evidence
			for _, label := range []string{"unanswered spend", "unanswered with unknown spend"} {
				value, reported := got[label]
				if want, expected := tc.want[label]; reported != expected || math.Abs(value-want) > 1e-12 {
					t.Errorf("%s = %v (reported %v), want %v (reported %v)", label, value, reported, want, expected)
				}
			}
		})
	}
}
