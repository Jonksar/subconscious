package subconscious

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"
)

func TestSettleTranscriptGapsOnlyAffectTheirSession(t *testing.T) {
	for _, source := range []string{"main", "subagent", "directory"} {
		for _, fault := range []string{"malformed", "no-id", "untimed", "unreadable"} {
			if source == "directory" && fault != "unreadable" {
				continue
			}
			t.Run(source+"/"+fault, func(t *testing.T) {
				f := newSettleFixture(t)
				c1, c2 := clusterID("s1", 1, settleT+10), clusterID("s2", 1, settleT+10)
				f.rows(segmentStarted("s1", 1, settleT), taskStarted(taskA, "feat/a", settleT+10, "s1"), taskSeen(taskA, "s1", 1, settleT+10),
					segmentStarted("s2", 1, settleT), taskStarted(taskB, "feat/b", settleT+10, "s2"), taskSeen(taskB, "s2", 1, settleT+10),
					eligible(c1, "healthy", "prompt", false, settleT+100), eligible(c2, "damaged", "prompt", false, settleT+100))
				f.step("s1", "", "before", settleT+20, "feat/a", 1, "m")
				f.step("s1", "", "after", settleT+200, "feat/a", 3, "m")
				f.step("s2", "", "other", settleT+200, "feat/b", 2, "m")
				f.flush()
				f.files = nil
				path := filepath.Join(f.root, "p", "s2.jsonl")
				if source == "subagent" || source == "directory" {
					path = filepath.Join(f.root, "p", "s2", "subagents", "agent-bad.jsonl")
				}
				var line string
				switch fault {
				case "malformed":
					line = "{invalid\n"
				case "no-id":
					line = stepLine("", "m", time.Unix(int64(settleT+200), 0), map[string]any{"sessionId": "s2"}) + "\n"
				case "untimed":
					line = stepLine("untimed", "m", time.Time{}, map[string]any{"sessionId": "s2"}) + "\n"
				case "unreadable":
					line = stepLine("locked", "m", time.Unix(int64(settleT+200), 0), map[string]any{"sessionId": "s2"}) + "\n"
				}
				contractFile(t, path, line)
				if fault == "unreadable" {
					if runtime.GOOS == "windows" || os.Geteuid() == 0 {
						t.Skip("requires file read permissions")
					}
					if source == "directory" {
						path = filepath.Dir(path)
					}
					if err := os.Chmod(path, 0); err != nil {
						t.Fatal(err)
					}
					t.Cleanup(func() { _ = os.Chmod(path, 0700) })
				}
				rows := settlementCLI(t, f, false)
				seen := 0
				for _, row := range rows {
					if row["event"] != "outcome_settled" || row["kind"] != "system_cost" && row["kind"] != "rule_cost" {
						continue
					}
					seen++
					if row["cluster"] == c2 {
						if row["status"] != statusMissing || row["usd"] != nil || row["later_tasks"] != nil {
							t.Errorf("damaged session cost = %v", row)
						}
						continue
					}
					want := 4.0
					if row["kind"] == "rule_cost" {
						want = 3
						settleNear(t, "healthy pre cost", row["pre_usd"], 1)
					}
					if row["cluster"] != c1 || row["status"] != statusComplete {
						t.Errorf("healthy session cost = %v", row)
					}
					settleNear(t, "healthy cost", row["usd"], want)
					settleNear(t, "healthy later tasks", row["later_tasks"], 0)
				}
				if seen != 4 {
					t.Fatalf("cost outcomes = %d, want four", seen)
				}
				if source == "directory" {
					_, coverage, err := readSteps(f.root, time.Time{}, time.Time{})
					if err != nil {
						t.Fatal(err)
					}
					if report := reportCoverageOf(coverage, reconcileReport{}, nil); report.FilesRead != 2 {
						t.Fatalf("readable main transcript count = %d, want two", report.FilesRead)
					}
				}
			})
		}
	}
}

func TestSettleDatedTranscriptGapsRespectWindowBoundaries(t *testing.T) {
	for _, source := range []string{"main", "subagent"} {
		for _, fault := range []string{"no-id", "malformed-field"} {
			for _, at := range []float64{settleT + 50, settleT + 200, settleT + week + 150} {
				t.Run(fmt.Sprintf("%s/%s/%.0f", source, fault, at-settleT), func(t *testing.T) {
					f := newSettleFixture(t)
					c := clusterID("s1", 1, settleT+10)
					f.rows(segmentStarted("s1", 1, settleT), taskStarted(taskA, "feat/a", settleT+10, "s1"), taskSeen(taskA, "s1", 1, settleT+10),
						eligible(c, "research", "prompt", false, settleT+100))
					f.step("s1", "", "before", settleT+20, "feat/a", 1, "m")
					f.step("s1", "", "after", settleT+200, "feat/a", 3, "m")
					f.flush()
					f.files = nil
					path := filepath.Join(f.root, "p", "s1.jsonl")
					if source == "subagent" {
						path = filepath.Join(f.root, "p", "s1", "subagents", "agent-bad.jsonl")
					}
					var raw map[string]any
					if err := json.Unmarshal([]byte(stepLine("", "m", time.Unix(int64(at), 0), nil)), &raw); err != nil {
						t.Fatal(err)
					}
					if fault == "malformed-field" {
						raw["isMeta"] = 7
					}
					data, _ := json.Marshal(raw)
					if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
						t.Fatal(err)
					}
					file, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0600)
					if err != nil {
						t.Fatal(err)
					}
					_, err = file.Write(append(data, '\n'))
					file.Close()
					if err != nil {
						t.Fatal(err)
					}
					got := outcomesBy(settlementCLI(t, f, false))
					system, rule := got["system_cost "], got["rule_cost research"]
					if at < settleT+week+10 {
						if system["status"] != statusMissing || system["usd"] != nil || system["later_tasks"] != nil {
							t.Errorf("system = %v", system)
						}
					} else {
						settleNear(t, "system", system["usd"], 4)
						settleNear(t, "system later tasks", system["later_tasks"], 0)
					}
					if at >= settleT+100 && at < settleT+week+100 {
						if rule["status"] != statusMissing || rule["usd"] != nil || rule["later_tasks"] != nil {
							t.Errorf("rule = %v", rule)
						}
					} else {
						settleNear(t, "rule", rule["usd"], 3)
						settleNear(t, "rule later tasks", rule["later_tasks"], 0)
					}
					if at < settleT+100 {
						if rule["pre_usd"] != nil {
							t.Errorf("pre cost was known: %v", rule)
						}
					} else {
						settleNear(t, "pre", rule["pre_usd"], 1)
					}
				})
			}
		}
	}
}

func TestUnreadableProjectDiscoveryKeepsGlobalCoverageUnknown(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("requires directory read permissions")
	}
	f := newSettleFixture(t)
	f.rows(segmentStarted("s1", 1, settleT), taskStarted(taskA, "feat/a", settleT+10, "s1"), taskSeen(taskA, "s1", 1, settleT+10))
	f.step("s1", "", "healthy", settleT+20, "feat/a", 1, "m")
	f.flush()
	f.files = nil
	project := filepath.Join(f.root, "locked")
	contractFile(t, filepath.Join(project, "hidden.jsonl"), stepLine("hidden", "m", time.Unix(int64(settleT+20), 0), nil)+"\n")
	if err := os.Chmod(project, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(project, 0700) })
	row := outcomesBy(settlementCLI(t, f, false))["system_cost "]
	if row["status"] != statusComplete {
		t.Fatalf("unrelated project blocked healthy session: %v", row)
	}
	settleNear(t, "healthy session", row["usd"], 1)
	settleNear(t, "healthy later tasks", row["later_tasks"], 0)
	_, coverage, err := readSteps(f.root, time.Unix(int64(settleT), 0), time.Unix(int64(f.clock), 0))
	if err != nil {
		t.Fatal(err)
	}
	r := reconcileReport{StepTotal: reconcileBucket{Steps: 1, USD: 1}, Steps: map[string]*reconcileBucket{bucketMeasured: {Steps: 1, USD: 1}}}
	if share := unmeasuredShare(coverage, r, nil); share != nil {
		t.Fatalf("unreadable project produced known global spend share %.2f", *share)
	}
	if report := reportCoverageOf(coverage, r, nil); report.FilesRead != 1 || len(report.Unreadable) != 1 || report.Unreadable[0] != project {
		t.Fatalf("project discovery coverage = %+v", report)
	}
}
