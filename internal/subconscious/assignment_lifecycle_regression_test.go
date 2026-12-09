package subconscious

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestSettleRuleOutcomesKeepEligibilityPeriodAcrossRollover(t *testing.T) {
	f := newSettleFixture(t)
	c := clusterID("s1", 1, settleT+10)
	first := eligible(c, "first", "prompt", false, settleT+100)
	second := eligible(c, "second", "prompt", true, settleT+300)
	second["period"] = 2
	f.rows(segmentStarted("s1", 1, settleT), taskStarted(taskA, "feat/a", settleT+10, "s1"), taskSeen(taskA, "s1", 1, settleT+10),
		map[string]any{"event": "cluster_started", "cluster": c, "session": "s1", "segment": 1, "period": 1, "holdout": false, "workspace": "/r", "at": settleT + 10},
		first, map[string]any{"event": "period_started", "period": 2, "at": settleT + 200}, second,
		map[string]any{"event": "acceptance_checked", "task": taskA, "accepted": true, "accepted_at": settleT + day, "covered_from": settleT + 10, "covered_to": settleT + 8*day, "at": settleT + 8*day})
	f.step("s1", "", "before", settleT+20, "feat/a", 1, "m")
	f.step("s1", "", "after", settleT+400, "feat/a", 2, "m")
	got := outcomesBy(settlementCLI(t, f, true))
	for key, period := range map[string]float64{"system_cost ": 1, "system_acceptance ": 1,
		"rule_cost first": 1, "rule_acceptance first": 1, "rule_cost second": 2, "rule_acceptance second": 2} {
		if row := got[key]; row == nil || row["period"] != period {
			t.Errorf("%s = %v, want period %.0f", key, row, period)
		}
	}
}

func TestSettlePreservesClusterMetadataWithUnusableCovariates(t *testing.T) {
	for _, features := range []any{"invalid", []any{1}, nil} {
		f := newSettleFixture(t)
		c := clusterID("s1", 1, settleT+10)
		f.rows(segmentStarted("s1", 1, settleT), taskStarted(taskA, "feat/a", settleT+10, "s1"), taskSeen(taskA, "s1", 1, settleT+10),
			map[string]any{"event": "cluster_started", "cluster": c, "session": "s1", "segment": 1,
				"learning": false, "features": features, "at": settleT + 10})
		f.step("s1", "", "m1", settleT+20, "feat/a", 1, "m")
		if got := outcomesBy(settlementCLI(t, f, true)); len(got) != 0 {
			t.Fatalf("unmeasured cluster with features %v produced outcomes: %v", features, got)
		}
	}
}

func TestClusterOpenTaskCovariateExcludesAcceptedTasks(t *testing.T) {
	for _, tc := range []struct {
		name   string
		checks []bool
		want   float64
	}{
		{"unaccepted", []bool{false}, 3},
		{"accepted", []bool{true}, 2},
		{"accepted-stays-accepted", []bool{true, true, false}, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, clock := clusterHarness(t)
			repo := contractRepo(t, "main")
			clusterStep(t, h, "a", clusterWorktree(t, repo, "a", "feat/a"))
			clock.advance(time.Minute)
			clusterStep(t, h, "b", clusterWorktree(t, repo, "b", "feat/b"))
			id := hookEvents(t, h.a.state, "task_started")[0]["task"]
			f := newSettleFixture(t)
			f.a = h.a
			for _, accepted := range tc.checks {
				clock.advance(time.Minute)
				f.rows(map[string]any{"event": "acceptance_checked", "task": id, "accepted": accepted,
					"accepted_at": clock.at, "covered_from": settleT, "covered_to": clock.at, "at": clock.at})
			}
			settlementCLI(t, f, false)
			clock.advance(time.Minute)
			clusterStep(t, h, "c", clusterWorktree(t, repo, "c", "feat/c"))
			rows := hookEvents(t, h.a.state, "cluster_started")
			if len(rows) != 3 {
				t.Fatalf("cluster starts = %v", rows)
			}
			for i, want := range []float64{1, 2, tc.want} {
				if got := rows[i]["features"].(map[string]any)["open_tasks"]; got != want {
					t.Errorf("cluster %d open_tasks = %v, want %.0f", i, got, want)
				}
			}
			hookRun(t, h.a, []string{"experiment", "show", "--audit"}, nil)
		})
	}
}

func TestExperimentAuditRejectsChangedClusterCovariates(t *testing.T) {
	for _, field := range []string{"open_tasks", "model", "kind", "workspace"} {
		t.Run(field, func(t *testing.T) {
			h, _ := clusterHarness(t)
			clusterStep(t, h, "s1", clusterWorktree(t, contractRepo(t, "main"), "a", "feat/a"))
			hookRun(t, h.a, []string{"experiment", "show", "--audit"}, nil)
			path := filepath.Join(h.a.state, "ledger.jsonl")
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			var changed bytes.Buffer
			for _, line := range bytes.Split(bytes.TrimSpace(data), []byte("\n")) {
				var row map[string]any
				if err := json.Unmarshal(line, &row); err != nil {
					t.Fatal(err)
				}
				if row["event"] == "cluster_started" {
					row["features"].(map[string]any)[field] = "changed"
				}
				if err := json.NewEncoder(&changed).Encode(row); err != nil {
					t.Fatal(err)
				}
			}
			contractFile(t, path, changed.String())
			var out, stderr bytes.Buffer
			code := h.a.run([]string{"experiment", "show", "--audit"}, nil, &out, &stderr)
			if code == 0 || !strings.Contains(out.String(), "features") || !strings.Contains(out.String(), field) {
				t.Fatalf("altered %s audit exited %d: %s%s", field, code, &out, &stderr)
			}
		})
	}
}
