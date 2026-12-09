package subconscious

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func settlementCLI(t *testing.T, f *settleFixture, dry bool) []map[string]any {
	t.Helper()
	f.flush()
	args := []string{"settle"}
	if dry {
		args = append(args, "--dry-run")
	}
	out := hookRun(t, f.a, args, nil)
	if !dry {
		data, err := os.ReadFile(filepath.Join(f.a.state, "ledger.jsonl"))
		if err != nil {
			t.Fatal(err)
		}
		out = string(data)
	}
	var rows []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		if line == "" {
			continue
		}
		var row map[string]any
		if err := json.Unmarshal([]byte(line), &row); err != nil {
			t.Fatal(err)
		}
		rows = append(rows, row)
	}
	return rows
}

func TestSettleIncompleteTranscriptsNeverPublishZero(t *testing.T) {
	for _, kind := range []string{"malformed", "missing-id", "untimed", "missing", "open-error", "read-error"} {
		t.Run(kind, func(t *testing.T) {
			f, _ := ruleFixture(t)
			f.flush()
			f.files = nil
			path := filepath.Join(f.root, "p", "s1.jsonl")
			switch kind {
			case "malformed":
				contractFile(t, path, `{"type":"assistant","message":{"id":"billed"},`+"\n")
			case "missing-id":
				contractFile(t, path, `{"type":"assistant","message":{"model":"m","usage":{"input_tokens":1000000}}}`+"\n")
			case "untimed":
				contractFile(t, path, `{"type":"assistant","message":{"id":"billed","model":"m","usage":{"input_tokens":1000000}}}`+"\n")
			case "open-error":
				if runtime.GOOS == "windows" || os.Geteuid() == 0 {
					t.Skip("requires file read permissions")
				}
				if err := os.Chmod(path, 0); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = os.Chmod(path, 0600) })
			case "missing", "read-error":
				if err := os.Remove(path); err != nil {
					t.Fatal(err)
				}
				if kind == "read-error" {
					if err := os.Mkdir(path, 0700); err != nil {
						t.Fatal(err)
					}
				}
			}
			got := outcomesBy(settlementCLI(t, f, false))
			for _, key := range []string{"system_cost ", "rule_cost research", "rule_cost other", "rule_cost third"} {
				row := got[key]
				if row["status"] != statusMissing || row["usd"] != nil || row["cohort_usd"] != nil || row["later_tasks"] != nil {
					t.Errorf("%s = %v", key, row)
				}
			}
		})
	}
}

func TestSettleAbandonedResearchHasUnknownSpend(t *testing.T) {
	f, _ := ruleFixture(t)
	f.rows(started("abandoned", "research", "prompt", "", "g-lost", settleT+200))
	got := outcomesBy(settlementCLI(t, f, true))
	if row := got["system_cost "]; row["spend_usd"] != nil {
		t.Fatalf("abandoned research was priced: %v", row)
	}
	if row := got["rule_cost research"]; row["operating_usd"] != nil {
		t.Fatalf("abandoned rule research was priced: %v", row)
	}
	settleNear(t, "unaffected operating cost", got["rule_cost third"]["operating_usd"], .07)
}

func TestSettleLiveResearchAndQueuedNotesWait(t *testing.T) {
	for _, pending := range []string{"research", "delivery"} {
		t.Run(pending, func(t *testing.T) {
			f, _ := ruleFixture(t)
			job := "still-running"
			f.rows(started(job, "research", "prompt", "", "g-live", settleT+200))
			if pending == "research" {
				if err := f.a.writeState(filepath.Join(f.a.state, "running", agentLock("s1", "research")), runningLock{PID: os.Getpid(), Job: job}); err != nil {
					t.Fatal(err)
				}
			} else {
				f.rows(map[string]any{"event": "finished", "job": job, "note": "awaiting delivery", "priced_calls": bill(.03), "at": settleT + 210})
				if err := f.a.writeState(filepath.Join(f.a.state, "notes", "s1", job+".json"), noteRecord{Job: job, Created: nowSeconds()}); err != nil {
					t.Fatal(err)
				}
			}
			rows := settlementCLI(t, f, false)
			got := outcomesBy(rows)
			for _, key := range []string{"system_cost ", "rule_cost research", "rule_cost other", "rule_cost third"} {
				if got[key] != nil {
					t.Errorf("%s settled while %s was pending: %v", key, pending, got[key])
				}
			}
			if got["system_acceptance "] == nil {
				t.Fatal("pending spend blocked acceptance")
			}
		})
	}
}

func TestSettleStaleResearchReservationDoesNotBlock(t *testing.T) {
	f, _ := ruleFixture(t)
	f.rows(started("abandoned", "research", "prompt", "", "g-lost", settleT+200))
	path := filepath.Join(f.a.state, "running", agentLock("s1", "research"))
	if err := f.a.writeState(path, runningLock{Job: "abandoned"}); err != nil {
		t.Fatal(err)
	}
	stale := time.Now().Add(-researchTimeout() - 121*time.Second)
	if err := os.Chtimes(path, stale, stale); err != nil {
		t.Fatal(err)
	}
	got := outcomesBy(settlementCLI(t, f, false))
	if row := got["system_cost "]; row == nil || row["spend_usd"] != nil {
		t.Fatalf("abandoned reservation was waiting or priced: %v", row)
	}
}

func TestSettleAcceptanceCountsByWindowEnd(t *testing.T) {
	for _, tc := range []struct {
		name string
		at   *float64
		want float64
	}{
		{"prior", floatPointer(settleT), 1},
		{"at-start", floatPointer(settleT + 10), 1},
		{"inside", floatPointer(settleT + day), 1},
		{"at-end", floatPointer(settleT + week + 10), 0},
		{"unknown-time", nil, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newSettleFixture(t)
			f.rows(segmentStarted("s1", 1, settleT), taskStarted(taskA, "feat/a", settleT+10, "s1"), taskSeen(taskA, "s1", 1, settleT+10))
			check := map[string]any{"event": "acceptance_checked", "task": taskA, "accepted": true, "covered_from": settleT + 10, "covered_to": settleT + 2*day, "at": settleT + 2*day}
			if tc.at != nil {
				check["accepted_at"] = *tc.at
			}
			f.rows(check)
			f.step("s1", "", "m1", settleT+20, "feat/a", 1, "m")
			row := outcomesBy(settlementCLI(t, f, true))["system_acceptance "]
			if row["accepted"] != tc.want {
				t.Fatalf("acceptance = %v", row)
			}
			if tc.at == nil && row["missing_tasks"] != float64(1) {
				t.Fatalf("unknown acceptance time was treated as observed: %v", row)
			}
		})
	}
}

func floatPointer(value float64) *float64 { return &value }

func TestSettleAcceptedTaskStatePersists(t *testing.T) {
	f := newSettleFixture(t)
	f.rows(segmentStarted("s1", 1, settleT), taskStarted(taskA, "feat/a", settleT+10, "s1"), taskSeen(taskA, "s1", 1, settleT+10),
		map[string]any{"event": "acceptance_checked", "task": taskA, "accepted": true, "accepted_at": settleT + day, "covered_from": settleT + 10, "covered_to": settleT + 2*day, "at": settleT + 2*day})
	f.step("s1", "", "m1", settleT+20, "feat/a", 1, "m")
	if err := f.a.writeState(f.a.taskPath(taskA), taskState{Key: "/r\x00feat/a", Kind: "branch", FirstSeen: settleT + 10}); err != nil {
		t.Fatal(err)
	}
	settlementCLI(t, f, false)
	var state taskState
	if err := readJSON(f.a.taskPath(taskA), &state); err != nil || !state.Accepted || state.Key != "/r\x00feat/a" {
		t.Fatalf("accepted task state = %+v, %v", state, err)
	}
}

func TestSettleLearningSwitchUsesLedgerOrder(t *testing.T) {
	for _, after := range []bool{false, true} {
		t.Run(fmt.Sprintf("switch-after-creation-%t", after), func(t *testing.T) {
			f := newSettleFixture(t)
			at := settleT + 10
			c := clusterID("s1", 1, at)
			f.rows(segmentStarted("s1", 1, settleT), taskStarted(taskA, "feat/a", at, "s1"))
			switchRow := map[string]any{"event": "learning_switched", "on": true, "at": at}
			if !after {
				f.rows(switchRow)
			}
			f.rows(taskSeen(taskA, "s1", 1, at), map[string]any{"event": "cluster_started", "cluster": c, "session": "s1", "learning": true, "at": at})
			if after {
				f.rows(switchRow)
			}
			f.step("s1", "", "m1", at+10, "feat/a", 1, "m")
			row := outcomesBy(settlementCLI(t, f, true))["system_cost "]
			wantStatus, wantUSD := statusComplete, 1.0
			if after {
				wantStatus, wantUSD = statusCensored, 0
			}
			if row["status"] != wantStatus || row["usd"] != wantUSD {
				t.Fatalf("system cost = %v", row)
			}
		})
	}
}

func TestSettlePublicationIncludesInterveningSpend(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("requires shell command fixtures")
	}
	for _, change := range []string{"finished", "queued"} {
		t.Run(change, func(t *testing.T) {
			f, _ := ruleFixture(t)
			ledger := filepath.Join(f.a.state, "ledger.jsonl")
			data, err := os.ReadFile(ledger)
			if err != nil {
				t.Fatal(err)
			}
			repoJSON, _ := json.Marshal(t.TempDir())
			data = bytes.ReplaceAll(data, []byte(`"repo":"/r"`), append([]byte(`"repo":`), repoJSON...))
			if err := os.WriteFile(ledger, data, 0600); err != nil {
				t.Fatal(err)
			}
			bin := t.TempDir()
			contractFile(t, filepath.Join(bin, "git"), "#!/bin/sh\nprintf 'git@github.com:o/r.git\\n'\n")
			late := map[string]any{"event": "started", "job": "late", "session": "s1", "agent": "research", "stimulus": "prompt", "at": settleT + 200}
			startJSON, _ := json.Marshal(late)
			finishJSON, _ := json.Marshal(map[string]any{"event": "finished", "job": "late", "note": "late note", "priced_calls": bill(.25), "at": settleT + 210})
			script := "#!/bin/sh\nif [ ! -f \"$RACE_LEDGER.once\" ]; then\n touch \"$RACE_LEDGER.once\"\n printf '%s\\n' '" + string(startJSON) + "' '" + string(finishJSON) + "' >> \"$RACE_LEDGER\"\n"
			if change == "queued" {
				noteJSON, _ := json.Marshal(noteRecord{Job: "late", Created: nowSeconds()})
				script += " mkdir -p \"$RACE_NOTES\"\n printf '%s\\n' '" + string(noteJSON) + "' > \"$RACE_NOTES/late.json\"\n"
			}
			script += "fi\nprintf '[]\\n'\n"
			contractFile(t, filepath.Join(bin, "gh"), script)
			for _, name := range []string{"git", "gh"} {
				if err := os.Chmod(filepath.Join(bin, name), 0700); err != nil {
					t.Fatal(err)
				}
			}
			t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
			t.Setenv("RACE_LEDGER", filepath.Join(f.a.state, "ledger.jsonl"))
			t.Setenv("RACE_NOTES", filepath.Join(f.a.state, "notes", "s1"))
			got := outcomesBy(settlementCLI(t, f, false))
			if change == "queued" {
				if got["system_cost "] != nil || got["rule_cost research"] != nil {
					t.Fatalf("settled with intervening queued note: %v", got)
				}
			} else {
				settleNear(t, "system spend", got["system_cost "]["spend_usd"], .64)
				settleNear(t, "rule operating spend", got["rule_cost research"]["operating_usd"], .47)
			}
		})
	}
}
