package subconscious

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSettleOrphanJobRecoversResearchBindingAndJudgingSpend(t *testing.T) {
	for _, source := range []string{"persisted-cluster", "persisted-session", "late-started"} {
		t.Run(source, func(t *testing.T) {
			f, c := ruleFixture(t)
			j := job{ID: "orphan", Session: "s1", Agent: "research", Stimulus: "prompt", Group: "orphan-group", Cluster: c, Created: settleT + 200}
			if source == "persisted-session" {
				j.Cluster = ""
			}
			if source != "late-started" {
				if err := f.a.writeState(filepath.Join(f.a.state, "runs", j.ID, "job.json"), j); err != nil {
					t.Fatal(err)
				}
			}
			f.rows(map[string]any{"event": "finished", "job": j.ID, "session": j.Session, "agent": j.Agent, "note": "orphan finding", "priced_calls": bill(.25), "at": settleT + 210})
			f.rows(attempt("binding", j.ID, "orphan-binding", settleT+220, .05)...)
			f.rows(attempt("judge", j.ID, "orphan-judge", settleT+230, .03)...)
			if source == "late-started" {
				f.rows(started(j.ID, j.Agent, j.Stimulus, "", j.Group, j.Created))
			}
			got := outcomesBy(settlementCLI(t, f, true))
			settleNear(t, "system spend", got["system_cost "]["spend_usd"], .72)
			settleNear(t, "research operating", got["rule_cost research"]["operating_usd"], .52)
			settleNear(t, "research learning", got["rule_cost research"]["learning_usd"], .05)
			settleNear(t, "other learning", got["rule_cost other"]["learning_usd"], .08)
			settleNear(t, "third operating", got["rule_cost third"]["operating_usd"], .07)
			var report reconcileReport
			if err := json.Unmarshal([]byte(hookRun(t, f.a, []string{"settle", "--reconcile", "10"}, nil)), &report); err != nil {
				t.Fatal(err)
			}
			if report.SpendTotal.Calls != 10 || report.SpendTotal.UnknownCalls != 0 || !near(report.SpendTotal.USD, .72) ||
				report.Spend["operating"] == nil || !near(report.Spend["operating"].USD, .59) ||
				report.Spend["learning"] == nil || !near(report.Spend["learning"].USD, .13) {
				t.Fatalf("reconciled orphan spend = %+v, buckets %+v", report.SpendTotal, report.Spend)
			}
		})
	}
}

func TestSettleOrphanWithheldResearchRemainsLearningSpend(t *testing.T) {
	f, c := ruleFixture(t)
	withheld := true
	j := job{ID: "orphan", Session: "s1", Agent: "other", Stimulus: "word", Word: "x", Cluster: c, Arm: &withheld, Created: settleT + 200}
	if err := f.a.writeState(filepath.Join(f.a.state, "runs", j.ID, "job.json"), j); err != nil {
		t.Fatal(err)
	}
	f.rows(map[string]any{"event": "finished", "job": j.ID, "session": j.Session, "agent": j.Agent, "priced_calls": bill(.25), "at": settleT + 210})
	got := outcomesBy(settlementCLI(t, f, true))
	settleNear(t, "system spend", got["system_cost "]["spend_usd"], .64)
	settleNear(t, "withheld operating", got["rule_cost other"]["operating_usd"], 0)
	settleNear(t, "withheld learning", got["rule_cost other"]["learning_usd"], .33)
	var report reconcileReport
	if err := json.Unmarshal([]byte(hookRun(t, f.a, []string{"settle", "--reconcile", "10"}, nil)), &report); err != nil {
		t.Fatal(err)
	}
	if report.Spend["learning"] == nil || !near(report.Spend["learning"].USD, .35) || report.SpendTotal.UnknownCalls != 0 || !near(report.SpendTotal.USD, .64) {
		t.Fatalf("withheld orphan spend = %+v, buckets %+v", report.SpendTotal, report.Spend)
	}
}

func TestSettleOrphanWithoutValidMetadataKeepsAffectedSpendUnknown(t *testing.T) {
	for _, metadata := range []string{"missing", "corrupt", "wrong-id", "wrong-session", "wrong-cluster", "missing-created", "missing-stimulus", "unsafe-job"} {
		t.Run(metadata, func(t *testing.T) {
			f, c := ruleFixture(t)
			j := job{ID: "orphan", Session: "s1", Agent: "research", Stimulus: "prompt", Cluster: c, Created: settleT + 200}
			jobID := j.ID
			path := filepath.Join(f.a.state, "runs", j.ID, "job.json")
			switch metadata {
			case "corrupt":
				contractFile(t, path, "{")
			case "wrong-id":
				j.ID = "another-job"
			case "wrong-session":
				j.Session = "another-session"
			case "wrong-cluster":
				j.Cluster = "another-cluster"
			case "missing-created":
				j.Created = 0
			case "missing-stimulus":
				j.Stimulus = ""
			case "unsafe-job":
				jobID = "../orphan"
			}
			if metadata != "missing" && metadata != "corrupt" && metadata != "unsafe-job" {
				if err := f.a.writeState(path, j); err != nil {
					t.Fatal(err)
				}
			}
			f.rows(map[string]any{"event": "finished", "job": jobID, "session": "s1", "agent": "research", "priced_calls": bill(.25), "at": settleT + 210})
			f.rows(attempt("binding", jobID, "orphan-binding", settleT+220, .05)...)
			f.rows(attempt("judge", jobID, "orphan-judge", settleT+230, .03)...)
			got := outcomesBy(settlementCLI(t, f, true))
			for _, check := range []struct{ row, field string }{
				{"system_cost ", "spend_usd"},
				{"rule_cost research", "operating_usd"}, {"rule_cost research", "learning_usd"},
				{"rule_cost third", "operating_usd"}, {"rule_cost third", "learning_usd"},
				{"rule_cost other", "learning_usd"},
			} {
				if got[check.row] == nil || got[check.row][check.field] != nil {
					t.Errorf("%s %s was priced: %v", check.row, check.field, got[check.row])
				}
			}
			settleNear(t, "withheld operating", got["rule_cost other"]["operating_usd"], 0)
			var report reconcileReport
			if err := json.Unmarshal([]byte(hookRun(t, f.a, []string{"settle", "--reconcile", "10"}, nil)), &report); err != nil {
				t.Fatal(err)
			}
			if report.SpendTotal.Calls != 10 || report.SpendTotal.UnknownCalls != 0 || !near(report.SpendTotal.USD, .72) ||
				!near(report.Spend["operating"].USD, .29) || !near(report.Spend["learning"].USD, .10) {
				t.Fatalf("unattributed spend = %+v, buckets %+v", report.SpendTotal, report.Spend)
			}
		})
	}
}

func TestSettleOrphanOutsideClusterDoesNotChangeClusterSpend(t *testing.T) {
	for _, source := range []string{"another-session", "before-first-segment"} {
		t.Run(source, func(t *testing.T) {
			f, _ := ruleFixture(t)
			session := "another-session"
			if source == "before-first-segment" {
				session = "s1"
				j := job{ID: "orphan", Session: session, Agent: "research", Stimulus: "prompt", Created: settleT - 100}
				if err := f.a.writeState(filepath.Join(f.a.state, "runs", j.ID, "job.json"), j); err != nil {
					t.Fatal(err)
				}
			}
			f.rows(map[string]any{"event": "finished", "job": "orphan", "session": session, "agent": "research", "priced_calls": bill(.25), "at": settleT + 210})
			f.rows(attempt("binding", "orphan", "orphan-binding", settleT+220, .05)...)
			f.rows(attempt("judge", "orphan", "orphan-judge", settleT+230, .03)...)
			got := outcomesBy(settlementCLI(t, f, true))
			settleNear(t, "system spend", got["system_cost "]["spend_usd"], .39)
			settleNear(t, "research operating", got["rule_cost research"]["operating_usd"], .22)
			settleNear(t, "research learning", got["rule_cost research"]["learning_usd"], .02)
		})
	}
}

func TestSettleOrphanAttemptsKeepMissingResearchUnknownAndJudgingKnown(t *testing.T) {
	f, c := ruleFixture(t)
	j := job{ID: "orphan", Session: "s1", Agent: "research", Stimulus: "prompt", Group: "orphan-group", Cluster: c, Created: settleT + 200}
	if err := f.a.writeState(filepath.Join(f.a.state, "runs", j.ID, "job.json"), j); err != nil {
		t.Fatal(err)
	}
	f.rows(attempt("binding", j.ID, "orphan-binding", settleT+220, .05)...)
	f.rows(attempt("judge", j.ID, "orphan-judge", settleT+230, .03)...)
	got := outcomesBy(settlementCLI(t, f, true))
	if got["system_cost "]["spend_usd"] != nil || got["rule_cost research"]["operating_usd"] != nil {
		t.Fatalf("missing research was priced: %v, %v", got["system_cost "], got["rule_cost research"])
	}
	settleNear(t, "known judging", got["rule_cost research"]["learning_usd"], .05)
	settleNear(t, "unaffected operating", got["rule_cost third"]["operating_usd"], .07)
	var report reconcileReport
	if err := json.Unmarshal([]byte(hookRun(t, f.a, []string{"settle", "--reconcile", "10"}, nil)), &report); err != nil {
		t.Fatal(err)
	}
	if report.SpendTotal.Calls != 10 || report.SpendTotal.UnknownCalls != 1 || !near(report.SpendTotal.USD, .47) ||
		report.Spend["operating"] == nil || report.Spend["operating"].UnknownCalls != 1 || !near(report.Spend["operating"].USD, .34) ||
		report.Spend["learning"] == nil || !near(report.Spend["learning"].USD, .13) {
		t.Fatalf("phase-only orphan spend = %+v, buckets %+v", report.SpendTotal, report.Spend)
	}
}

func TestSettleOrphanQueuedNoteWaitsForLaterJudgingSpend(t *testing.T) {
	t.Setenv("SUBCONSCIOUS_LEARNING", "")
	t.Setenv("SUBCONSCIOUS_WITHHOLD", "")
	f, c := ruleFixture(t)
	j := job{ID: "orphan", Session: "s1", Agent: "research", Stimulus: "prompt", Cluster: c, Created: settleT + 200}
	if err := f.a.writeState(filepath.Join(f.a.state, "runs", j.ID, "job.json"), j); err != nil {
		t.Fatal(err)
	}
	f.rows(map[string]any{"event": "finished", "job": j.ID, "session": j.Session, "agent": j.Agent, "note": "awaiting delivery", "priced_calls": bill(.25), "at": settleT + 210})
	notePath := filepath.Join(f.a.state, "notes", j.Session, j.ID+".json")
	if err := f.a.writeState(notePath, noteRecord{Job: j.ID, Agent: j.Agent, Created: nowSeconds()}); err != nil {
		t.Fatal(err)
	}
	run, _ := f.settle(false, &fakeRunner{})
	got := outcomesBy(run.rows)
	for _, key := range []string{"system_cost ", "rule_cost research", "rule_cost other", "rule_cost third"} {
		if got[key] != nil {
			t.Errorf("%s settled before orphan delivery: %v", key, got[key])
		}
	}
	if len(run.waiting) != 4 {
		t.Fatalf("waiting for orphan delivery = %v", run.waiting)
	}
	if err := os.Remove(notePath); err != nil {
		t.Fatal(err)
	}
	f.rows(map[string]any{"event": "delivered", "job": j.ID, "agent": j.Agent, "at": settleT + 220})
	if err := f.a.writeSession(j.Session, sessionState{LastStep: f.clock - 60}); err != nil {
		t.Fatal(err)
	}
	if err := f.a.writeFollowups(j.Session, []followup{{Job: j.ID, Agent: j.Agent, Delivered: settleT + 220}}); err != nil {
		t.Fatal(err)
	}
	run, _ = f.settle(false, &fakeRunner{})
	got = outcomesBy(run.rows)
	for _, key := range []string{"system_cost ", "rule_cost research", "rule_cost other", "rule_cost third"} {
		if got[key] != nil {
			t.Errorf("%s settled before orphan judging: %v", key, got[key])
		}
	}
	if len(run.waiting) != 4 {
		t.Fatalf("waiting for orphan judging = %v", run.waiting)
	}
	f.rows(attempt("judge", j.ID, "late-judge", settleT+230, .03)...)
	f.rows(map[string]any{"event": "reviewed", "job": j.ID, "at": settleT + 250})
	if err := f.a.writeFollowups(j.Session, nil); err != nil {
		t.Fatal(err)
	}
	run, _ = f.settle(false, &fakeRunner{})
	got = outcomesBy(run.rows)
	settleNear(t, "system spend after judging", got["system_cost "]["spend_usd"], .67)
	settleNear(t, "operating after judging", got["rule_cost research"]["operating_usd"], .47)
	settleNear(t, "learning after judging", got["rule_cost research"]["learning_usd"], .05)
}

func TestSettleUnrecordedRunDirectoriesDoNotChangeSpend(t *testing.T) {
	for _, metadata := range []string{"valid", "empty", "malformed"} {
		t.Run(metadata, func(t *testing.T) {
			f, c := ruleFixture(t)
			j := job{ID: "orphan", Session: "s1", Agent: "research", Stimulus: "prompt", Cluster: c, Created: settleT + 200}
			path := filepath.Join(f.a.state, "runs", j.ID, "job.json")
			switch metadata {
			case "valid":
				if err := f.a.writeState(path, j); err != nil {
					t.Fatal(err)
				}
			case "empty":
				if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
					t.Fatal(err)
				}
			case "malformed":
				contractFile(t, path, "{")
			}
			got := outcomesBy(settlementCLI(t, f, false))
			settleNear(t, "system spend", got["system_cost "]["spend_usd"], .39)
			settleNear(t, "research operating", got["rule_cost research"]["operating_usd"], .22)
			settleNear(t, "research learning", got["rule_cost research"]["learning_usd"], .02)
			var report reconcileReport
			if err := json.Unmarshal([]byte(hookRun(t, f.a, []string{"settle", "--reconcile", "10"}, nil)), &report); err != nil {
				t.Fatal(err)
			}
			if report.SpendTotal.Calls != 7 || report.SpendTotal.UnknownCalls != 0 || !near(report.SpendTotal.USD, .39) {
				t.Fatalf("unrecorded job reconciliation = %+v", report.SpendTotal)
			}
		})
	}
}

func TestSettleManualResearchDirectoryDoesNotChangeClusterSpend(t *testing.T) {
	f, _ := ruleFixture(t)
	if err := os.MkdirAll(filepath.Join(f.a.state, "runs", "20261208-120000-123456-manual"), 0700); err != nil {
		t.Fatal(err)
	}
	f.rows(attempt("manual_research", "", "manual", settleT+220, .25)...)
	got := outcomesBy(settlementCLI(t, f, true))
	settleNear(t, "system spend", got["system_cost "]["spend_usd"], .39)
	settleNear(t, "research operating", got["rule_cost research"]["operating_usd"], .22)
	settleNear(t, "research learning", got["rule_cost research"]["learning_usd"], .02)
}

func TestHookPublishesResearchStartBeforeSpawningWorker(t *testing.T) {
	h := newHookHarness(t)
	writeAgentFile(t, os.Getenv("SUBCONSCIOUS_AGENTS"), "research.md", "Find a fact.")
	h.a.spawn = func(runDir string) (int, error) {
		var j job
		if err := readJSON(filepath.Join(runDir, "job.json"), &j); err != nil {
			t.Fatal(err)
		}
		rows := hookEvents(t, h.a.state, "started")
		if len(rows) != 1 || rows[0]["job"] != j.ID || rows[0]["session"] != j.Session {
			t.Fatalf("worker spawned before its start was published: %v", rows)
		}
		h.calls = append(h.calls, runDir)
		return os.Getpid(), nil
	}
	hookRun(t, h.a, []string{"hook", "prompt"}, hookTestEvent("s1"))
	if len(h.calls) != 1 {
		t.Fatalf("spawned workers = %v", h.calls)
	}
}

func TestHookDoesNotSpawnResearchWhenStartCannotBePublished(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("requires file read permissions")
	}
	h := newHookHarness(t)
	writeAgentFile(t, os.Getenv("SUBCONSCIOUS_AGENTS"), "research.md", "Find a fact.")
	ledger := filepath.Join(h.a.state, "ledger.jsonl")
	if err := os.WriteFile(ledger, nil, 0600); err != nil {
		t.Fatal(err)
	}
	h.a.now = func() float64 {
		entries, _ := os.ReadDir(filepath.Join(h.a.state, "runs"))
		if len(entries) != 0 {
			if err := os.Chmod(ledger, 0400); err != nil {
				t.Fatal(err)
			}
		}
		return nowSeconds()
	}
	t.Cleanup(func() { _ = os.Chmod(ledger, 0600) })
	hookRun(t, h.a, []string{"hook", "prompt"}, hookTestEvent("s1"))
	if len(h.calls) != 0 || len(hookEvents(t, h.a.state, "started")) != 0 {
		t.Fatalf("worker spawned after failed start publication: %v", h.calls)
	}
	entries, err := os.ReadDir(filepath.Join(h.a.state, "runs"))
	if err != nil || len(entries) != 0 {
		t.Fatalf("persisted job before failed publication = %v, %v", entries, err)
	}
	if err := os.Chmod(ledger, 0600); err != nil {
		t.Fatal(err)
	}
	if err := h.a.recoverContract(); err != nil {
		t.Fatal(err)
	}
	if out := hookRun(t, h.a, []string{"stats"}, nil); !strings.Contains(out, "Runs: 0\n") {
		t.Fatalf("failed publication recovered a wake: %s", out)
	}
}

func TestHookFailedLaunchIsZeroSpendWithoutAWake(t *testing.T) {
	h := newHookHarness(t)
	writeAgentFile(t, os.Getenv("SUBCONSCIOUS_AGENTS"), "research.md", "Find a fact.")
	h.a.spawn = func(string) (int, error) { return 0, errors.New("worker launch refused") }
	hookRun(t, h.a, []string{"hook", "prompt"}, hookTestEvent("s1"))
	finished := hookEvents(t, h.a.state, "finished")
	if len(finished) != 1 || finished[0]["cause"] != "launch_failed" || finished[0]["woke"] != false {
		t.Fatalf("failed launch completion = %v", finished)
	}
	if out := hookRun(t, h.a, []string{"record", "research"}, nil); !strings.Contains(out, "wakes 0, declines 0") {
		t.Fatalf("failed launch counted in record: %s", out)
	}
	if out := hookRun(t, h.a, []string{"stats"}, nil); !strings.Contains(out, "Runs: 0\n") || !strings.Contains(out, "Wakes: 0 prompt, 0 word, 0 turns") {
		t.Fatalf("failed launch counted in stats: %s", out)
	}
	var utility utilityReport
	if err := json.Unmarshal([]byte(hookRun(t, h.a, []string{"utility", "show"}, nil)), &utility); err != nil {
		t.Fatal(err)
	}
	if utility.Population.Calls != 0 || utility.Population.UnknownCalls != 0 || utility.Population.PricedUSD != 0 {
		t.Fatalf("failed launch utility spend = %+v", utility.Population)
	}
	f, _ := ruleFixture(t)
	for _, event := range []string{"started", "finished"} {
		for _, row := range hookEvents(t, h.a.state, event) {
			row["at"] = settleT + 200
			delete(row, "cluster")
			f.rows(row)
		}
	}
	got := outcomesBy(settlementCLI(t, f, false))
	settleNear(t, "failed launch system spend", got["system_cost "]["spend_usd"], .39)
	settleNear(t, "failed launch operating", got["rule_cost research"]["operating_usd"], .22)
	var report reconcileReport
	if err := json.Unmarshal([]byte(hookRun(t, f.a, []string{"settle", "--reconcile", "10"}, nil)), &report); err != nil {
		t.Fatal(err)
	}
	if report.SpendTotal.Calls != 7 || report.SpendTotal.UnknownCalls != 0 || !near(report.SpendTotal.USD, .39) {
		t.Fatalf("failed launch reconciliation = %+v", report.SpendTotal)
	}
}

func TestSettleLearningOffQueuedJudgingSettlesUnknownAndLiveAttemptWaits(t *testing.T) {
	for _, switchAt := range []string{"environment", "experiment"} {
		for _, state := range []string{"queued", "reserved", "interrupted", "live", "unreadable"} {
			t.Run(switchAt+"-"+state, func(t *testing.T) {
				t.Setenv("SUBCONSCIOUS_LEARNING", "")
				t.Setenv("SUBCONSCIOUS_WITHHOLD", "")
				f, _ := ruleFixtureWith(t, false)
				f.rows(map[string]any{"event": "delivered", "job": "j1", "agent": "research", "at": settleT + 180},
					map[string]any{"event": "learning_switched", "on": false, "at": settleT + 300})
				if err := f.a.writeFollowups("s1", []followup{{Job: "j1", Agent: "research", Delivered: settleT + 180}}); err != nil {
					t.Fatal(err)
				}
				if switchAt == "environment" {
					t.Setenv("SUBCONSCIOUS_LEARNING", "0")
				} else if err := f.a.writeState(filepath.Join(f.a.state, experimentFile), experiment{Period: 1, Learning: false}); err != nil {
					t.Fatal(err)
				}
				if state == "interrupted" || state == "live" || state == "unreadable" {
					f.rows(map[string]any{"event": "utility_attempt_started", "phase": "judge", "job": "j1", "attempt_id": "active", "at": settleT + 250})
				}
				if state == "reserved" || state == "live" {
					lock, err := f.a.lockReview("j1")
					if err != nil {
						t.Fatal(err)
					}
					defer lock.Close()
				}
				if state == "unreadable" {
					if err := os.MkdirAll(filepath.Join(f.a.state, "review-locks", "j1.lock"), 0700); err != nil {
						t.Fatal(err)
					}
				}
				got := outcomesBy(settlementCLI(t, f, false))
				if state == "live" || state == "unreadable" {
					if got["system_cost "] != nil || got["rule_cost research"] != nil {
						t.Fatalf("live metered judging settled: %v", got)
					}
					return
				}
				if row := got["system_cost "]; row == nil || row["status"] != statusCensored || row["spend_usd"] != nil {
					t.Fatalf("paused system spend = %v", row)
				}
				if row := got["rule_cost research"]; row == nil || row["status"] != statusCensored || row["learning_usd"] != nil {
					t.Fatalf("paused learning spend = %v", row)
				}
				settleNear(t, "known operating", got["rule_cost research"]["operating_usd"], .22)
				settleNear(t, "withheld operating", got["rule_cost other"]["operating_usd"], 0)
				settleNear(t, "withheld learning", got["rule_cost other"]["learning_usd"], .08)
				settleNear(t, "other operating", got["rule_cost third"]["operating_usd"], .07)
			})
		}
	}
}

func TestSettleLearningOffJudgingUsesPendingWorkEvidence(t *testing.T) {
	for _, mode := range []string{"environment", "withhold", "experiment"} {
		for _, state := range []string{"none", "finished", "saved", "saved-reviewed", "queue-unreadable", "saved-unreadable", "other-job-queued", "unfinished"} {
			t.Run(mode+"-"+state, func(t *testing.T) {
				t.Setenv("SUBCONSCIOUS_LEARNING", "")
				t.Setenv("SUBCONSCIOUS_WITHHOLD", "")
				f, _ := ruleFixtureWith(t, false)
				f.rows(map[string]any{"event": "delivered", "job": "j1", "agent": "research", "at": settleT + 180},
					map[string]any{"event": "learning_switched", "on": false, "at": settleT + 300})
				switch mode {
				case "environment":
					t.Setenv("SUBCONSCIOUS_LEARNING", "0")
				case "withhold":
					t.Setenv("SUBCONSCIOUS_WITHHOLD", "0")
				case "experiment":
					if err := f.a.writeState(filepath.Join(f.a.state, experimentFile), experiment{Period: 1, Learning: false}); err != nil {
						t.Fatal(err)
					}
				}
				work := followupWork{followup{Job: "j1", Agent: "research", Delivered: settleT + 180}, "s1"}
				switch state {
				case "saved", "saved-reviewed":
					if err := f.a.writeState(filepath.Join(f.a.state, "runs", "j1", "followup.json"), work); err != nil {
						t.Fatal(err)
					}
				case "saved-unreadable":
					if err := os.MkdirAll(filepath.Join(f.a.state, "runs", "j1", "followup.json"), 0700); err != nil {
						t.Fatal(err)
					}
				case "queue-unreadable":
					contractFile(t, filepath.Join(f.a.state, "followups", "s1.json"), "{")
				case "other-job-queued":
					if err := f.a.writeFollowups("s1", []followup{{Job: "j2", Agent: "research", Delivered: settleT + 180}}); err != nil {
						t.Fatal(err)
					}
				case "unfinished":
					f.rows(map[string]any{"event": "utility_attempt_started", "phase": "judge", "job": "j1", "attempt_id": "interrupted", "at": settleT + 250})
				}
				learning := 0.0
				if state == "finished" || state == "saved-reviewed" {
					f.rows(attempt("judge", "j1", "finished", settleT+250, .02)...)
					learning = .02
				}
				if state == "saved-reviewed" {
					if err := f.a.writeFollowups("s1", []followup{work.followup}); err != nil {
						t.Fatal(err)
					}
					f.rows(map[string]any{"event": "reviewed", "job": "j1", "agent": "research", "verdict": "used", "at": settleT + 280})
				}
				got := outcomesBy(settlementCLI(t, f, false))
				unknown := state == "saved" || state == "queue-unreadable" || state == "saved-unreadable" || state == "unfinished"
				for _, check := range []struct{ row, field string }{{"system_cost ", "spend_usd"}, {"rule_cost research", "learning_usd"}} {
					row := got[check.row]
					if row == nil || row["status"] != statusCensored {
						t.Fatalf("judging outcome did not settle: %v", row)
					}
					if unknown {
						if row[check.field] != nil {
							t.Errorf("unresolved judging was priced: %v", row)
						}
					} else if check.field == "spend_usd" {
						settleNear(t, "system spend", row[check.field], .37+learning)
					} else {
						settleNear(t, "judging spend", row[check.field], learning)
					}
				}
				settleNear(t, "research operating", got["rule_cost research"]["operating_usd"], .22)
				settleNear(t, "withheld learning", got["rule_cost other"]["learning_usd"], .08)
				settleNear(t, "third operating", got["rule_cost third"]["operating_usd"], .07)
				settleNear(t, "third learning", got["rule_cost third"]["learning_usd"], 0)
			})
		}
	}
}

func TestSettleResumedLearningWaitsAndIncludesFinishedJudging(t *testing.T) {
	t.Setenv("SUBCONSCIOUS_LEARNING", "0")
	t.Setenv("SUBCONSCIOUS_WITHHOLD", "")
	f, _ := ruleFixtureWith(t, false)
	f.rows(map[string]any{"event": "delivered", "job": "j1", "agent": "research", "at": settleT + 180},
		map[string]any{"event": "learning_switched", "on": false, "at": settleT + 300})
	if err := f.a.writeSession("s1", sessionState{LastStep: f.clock - 60}); err != nil {
		t.Fatal(err)
	}
	if err := f.a.writeFollowups("s1", []followup{{Job: "j1", Agent: "research", Delivered: settleT + 180}}); err != nil {
		t.Fatal(err)
	}
	if got := outcomesBy(settlementCLI(t, f, true))["rule_cost research"]; got == nil || got["learning_usd"] != nil {
		t.Fatalf("off learning amount = %v", got)
	}
	t.Setenv("SUBCONSCIOUS_LEARNING", "")
	if got := outcomesBy(settlementCLI(t, f, true)); got["system_cost "] != nil || got["rule_cost research"] != nil {
		t.Fatalf("resumed pending judge settled: %v", got)
	}
	f.rows(attempt("judge", "j1", "resumed", settleT+400, .02)...)
	f.rows(map[string]any{"event": "reviewed", "job": "j1", "agent": "research", "verdict": "used", "at": settleT + 420})
	if err := f.a.writeFollowups("s1", nil); err != nil {
		t.Fatal(err)
	}
	got := outcomesBy(settlementCLI(t, f, false))
	settleNear(t, "resumed system spend", got["system_cost "]["spend_usd"], .39)
	settleNear(t, "resumed learning", got["rule_cost research"]["learning_usd"], .02)
}

func TestSettlementAndAuditRefuseMalformedExperiment(t *testing.T) {
	for _, args := range [][]string{{"settle", "--dry-run"}, {"settle"}, {"settle", "--reconcile", "10"}, {"experiment", "show", "--audit"}} {
		t.Run(strings.Join(args, "-"), func(t *testing.T) {
			f, _ := ruleFixture(t)
			f.flush()
			contractFile(t, filepath.Join(f.a.state, experimentFile), "{")
			before, err := os.ReadFile(filepath.Join(f.a.state, "ledger.jsonl"))
			if err != nil {
				t.Fatal(err)
			}
			var out, stderr bytes.Buffer
			if code := f.a.run(args, strings.NewReader(""), &out, &stderr); code == 0 || out.Len() != 0 || stderr.Len() == 0 {
				t.Fatalf("invalid experiment accepted: exit %d, out %q, err %q", code, &out, &stderr)
			}
			after, err := os.ReadFile(filepath.Join(f.a.state, "ledger.jsonl"))
			if err != nil || !bytes.Equal(before, after) {
				t.Fatalf("invalid experiment changed ledger: %v", err)
			}
		})
	}
}

func TestSettleLearningOnManualPreflightWaitsWithoutFollowupQueue(t *testing.T) {
	t.Setenv("SUBCONSCIOUS_LEARNING", "")
	t.Setenv("SUBCONSCIOUS_WITHHOLD", "")
	f, _ := ruleFixtureWith(t, false)
	f.rows(map[string]any{"event": "delivered", "job": "j1", "agent": "research", "at": settleT + 180})
	lock, err := f.a.lockReview("j1")
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	if got := outcomesBy(settlementCLI(t, f, false)); got["system_cost "] != nil || got["rule_cost research"] != nil {
		t.Fatalf("live manual judge settled: %v", got)
	}
	f.rows(map[string]any{"event": "utility_attempt_started", "phase": "judge", "job": "j1", "attempt_id": "manual", "at": settleT + 250},
		map[string]any{"event": "utility_attempt_finished", "phase": "judge", "job": "j1", "attempt_id": "manual", "priced_calls": bill(.02), "at": settleT + 400},
		map[string]any{"event": "reviewed", "job": "j1", "agent": "research", "verdict": "used", "at": settleT + 420})
	if err := lock.Close(); err != nil {
		t.Fatal(err)
	}
	got := outcomesBy(settlementCLI(t, f, false))
	settleNear(t, "manual judge system spend", got["system_cost "]["spend_usd"], .39)
	settleNear(t, "manual judge learning", got["rule_cost research"]["learning_usd"], .02)
}
