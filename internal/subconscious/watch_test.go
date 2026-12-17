package subconscious

import (
	"encoding/json"
	"fmt"
	"os"
	"testing"
	"time"
)

func TestWatchFirstPeriodReleasesSyntheticOwners(t *testing.T) {
	rows := []ledgerRow{
		{Event: "segment_started", Session: "s1", Segment: 1, At: 1},
		{Event: "task_started", Task: "a", At: 2},
		{Event: "task_seen", Session: "s1", Segment: 1, Task: "a", At: 2},
		{Event: "period_started", Period: 1, Seed: assignSeed, At: 3},
		{Event: "segment_started", Session: "s1", Segment: 2, At: 4},
		{Event: "task_seen", Session: "s1", Segment: 2, Task: "a", At: 5},
		{Event: "period_started", Period: 2, Seed: assignSeed, At: 6},
		{Event: "segment_started", Session: "s2", Segment: 1, At: 7},
		{Event: "task_seen", Session: "s2", Segment: 1, Task: "a", At: 8},
	}
	m := replayClusters(rows, defaultClusterSettings).store
	early, real := clusterID("s1", 1, 2), clusterID("s1", 2, 5)
	if m.owners[segKey{"s1", 1}] != early || m.owners[segKey{"s1", 2}] != real || m.owners[segKey{"s2", 1}] != real || !m.clusters[real].Measured {
		t.Fatalf("incorrect ownership at experimental boundary: %v", m.owners)
	}
}

func TestWatchSameSegmentTransition(t *testing.T) {
	var rows []settleRow
	for i, r := range []ledgerRow{
		{Event: "segment_started", Session: "s", Segment: 1, At: 1},
		{Event: "task_seen", Session: "s", Segment: 1, Task: "a", At: 2},
		{Event: "period_started", Period: 1, Seed: assignSeed, At: 3},
		{Event: "cluster_started", Session: "s", Segment: 1, Cluster: clusterID("s", 1, 5), At: 5},
		{Event: "task_seen", Session: "s", Segment: 1, Task: "b", At: 5},
	} {
		rows = append(rows, settleRow{ledgerRow: r, line: i})
	}
	x := newSettleIndex(settleInput{rows: rows, set: defaultClusterSettings, now: 6})
	if x.clusterAt("s", 4) != clusterID("s", 1, 2) || x.clusterAt("s", 5) != clusterID("s", 1, 5) {
		t.Fatal("same-segment ownership not split at first assigned sighting")
	}
}

func TestWatchImbalancedTie(t *testing.T) {
	var w watchEvidence
	for i := 0; i < 20; i++ {
		w.observe(i < 15, .5, 100, true)
	}
	if w.probability() != .5 {
		t.Fatal("identical losses must not pick a winner")
	}
}

func TestAdaptiveWatch(t *testing.T) {
	var good, bad, unknown watchEvidence
	for i := 0; i < 200; i++ {
		on := i%2 == 0
		value := 80.
		if on {
			value = 1
		}
		good.observe(on, .5, value, true)
		bad.observe(!on, .5, value, true)
		unknown.observe(on, .5, value, false)
	}
	if good.probability() <= .5 || good.probability() > .9 || bad.probability() >= .5 || bad.probability() < .1 || unknown.probability() != .5 {
		t.Fatalf("good %v bad %v unknown %v", good.probability(), bad.probability(), unknown.probability())
	}
}

func TestWatchUsesMatureQualityAdjustedBills(t *testing.T) {
	e := experiment{Settings: defaultExperimentSettings, Learning: true}
	rows := []settleRow{{ledgerRow: ledgerRow{Event: "rule_eligible", Agent: "a", Stimulus: "prompt", At: 1}}}
	add := func(fields map[string]any) {
		raw, _ := json.Marshal(fields)
		r, ok := parseSettleRow(len(rows), raw)
		if !ok {
			t.Fatal(string(raw))
		}
		rows = append(rows, r)
	}
	end := 10 + e.clusterSettings().Horizon
	add(map[string]any{"event": "period_started", "seed": assignSeed, "watch": map[string]float64{"a/prompt": .5}})
	seed := (experiment{Seed: assignSeed}).seed()
	for i := 0; i < 20; i++ {
		id := fmt.Sprint(i)
		cost := 80.
		d := draw(seed, id, "watch", "a/prompt")
		for (d < .5) != (i%2 == 0) {
			id += "a"
			d = draw(seed, id, "watch", "a/prompt")
		}
		if d < .5 {
			cost = 0
		}
		add(map[string]any{"event": "cluster_started", "cluster": id, "holdout": false, "holdout_p": .1, "draw": .6, "at": 10, "watch_draws": map[string]watchDraw{"a/prompt": {.5, d}}})
		add(map[string]any{"event": "outcome_settled", "cluster": id, "kind": "system_cost", "window": []float64{10, end}, "holdout": false, "status": "complete", "usd": cost, "spend_usd": 0})
		add(map[string]any{"event": "outcome_settled", "cluster": id, "kind": "system_acceptance", "window": []float64{10, end}, "holdout": false, "status": "complete", "tasks": 1, "accepted": 1})
	}
	p := func(at float64) float64 { return nextWatch(rows, e, at)["a/prompt"] }
	if p(end-1) != .5 || p(end) <= .5 {
		t.Fatalf("pending %v settled %v", p(end-1), p(end))
	}
	for i := 4; i < len(rows); i += 6 {
		rows[i].extra.Accepted = json.RawMessage("0")
	}
	if p(end) >= .5 {
		t.Fatal("cheap failure rewarded")
	}
	for i := 4; i < len(rows); i += 6 {
		rows[i].extra.MissingTasks = 1
	}
	if p(end) != .5 {
		t.Fatal("missing acceptance treated as success")
	}
	for i := 4; i < len(rows); i += 6 {
		rows[i].TaskCount = 2
	}
	if p(end) >= .5 {
		t.Fatal("confirmed failure hidden by missing task")
	}
}

func TestWatchRolloverAndReplay(t *testing.T) {
	settings := assignSettings(0, .3)
	settings.PeriodDays = 1
	h, clock, cwd := assignmentHarness(t, settings)
	writeAgentFile(t, os.Getenv("SUBCONSCIOUS_AGENTS"), "first.md", "Find a fact.")
	assignPrompt(t, h, "s1", cwd)
	clock.advance(25 * time.Hour)
	hookRun(t, h.a, []string{"period", h.a.state}, nil)
	e, err := h.a.readExperiment()
	if err != nil || e.Watch["first/prompt"] != .5 {
		t.Fatalf("next policy %+v %v", e.Watch, err)
	}
	session := "s2"
	for draw(e.seed(), clusterID(session, 1, clock.at), "watch", "first/prompt") < .5 {
		session += "a"
	}
	before := len(h.calls)
	assignPrompt(t, h, session, clusterWorktree(t, contractRepo(t, "main"), "y", "feat/y"))
	if len(h.calls) != before || len(hookEvents(t, h.a.state, "cluster_started")) != 2 {
		t.Fatal("unwatched rule launched or cluster absent")
	}
	clusterAgree(t, h.a)
}
