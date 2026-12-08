package subconscious

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestAssignmentAcceptedTriggerRemainsInRuleCohort(t *testing.T) {
	for _, siblings := range []bool{false, true} {
		name := "only-trigger"
		if siblings {
			name = "with-siblings"
		}
		t.Run(name, func(t *testing.T) {
			h, clock, cwd := assignmentHarness(t, assignSettings(0, .3))
			withheld, delivered, _ := assignMinds(clock, .3)
			clusterStep(t, h, "s1", cwd)
			starts := hookEvents(t, h.a.state, "task_started")
			trigger := starts[0]["task"].(string)
			want := map[string]bool{trigger: true}
			accepted := []string{trigger}
			if siblings {
				repo := filepath.Dir(starts[0]["repo"].(string))
				for _, branch := range []string{"open", "accepted"} {
					clock.advance(time.Minute)
					clusterStep(t, h, "s1", clusterWorktree(t, repo, branch, "feat/"+branch))
				}
				starts = hookEvents(t, h.a.state, "task_started")
				want[starts[1]["task"].(string)] = true
				accepted = append(accepted, starts[2]["task"].(string))
			}
			clock.advance(time.Minute)
			f := newSettleFixture(t)
			f.a = h.a
			for _, task := range accepted {
				f.rows(map[string]any{"event": "acceptance_checked", "task": task, "accepted": true,
					"accepted_at": clock.at, "covered_from": starts[0]["at"], "covered_to": clock.at, "at": clock.at})
			}
			settlementCLI(t, f, false)
			for _, agent := range []string{withheld, delivered} {
				writeAgentFile(t, os.Getenv("SUBCONSCIOUS_AGENTS"), agent+".md", "Find a fact.")
			}
			clock.advance(time.Minute)
			assignPrompt(t, h, "s1", cwd)
			rows := hookEvents(t, h.a.state, "rule_eligible")
			if len(rows) != 2 {
				t.Fatalf("eligible rules = %v", rows)
			}
			for _, row := range rows {
				cohort := row["cohort"].([]any)
				if row["task"] != trigger || row["arm"] != (row["agent"] == withheld) || len(cohort) != len(want) {
					t.Fatalf("accepted trigger cohort = %v, want %v", row, want)
				}
				seen := map[string]bool{}
				for _, task := range cohort {
					id := task.(string)
					if !want[id] || seen[id] {
						t.Fatalf("accepted trigger cohort = %v, want %v exactly once", row, want)
					}
					seen[id] = true
				}
			}
		})
	}
}
