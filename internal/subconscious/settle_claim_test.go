package subconscious

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestSettleRecoverableClaimWaitsForLaterJudging(t *testing.T) {
	testAgentsDir(t)
	t.Setenv("SUBCONSCIOUS_LEARNING", "")
	t.Setenv("SUBCONSCIOUS_WITHHOLD", "")
	t.Setenv("SUBCONSCIOUS_FOLLOWUP", "3")
	f, _ := ruleFixtureWith(t, false)
	claim := filepath.Join(f.a.state, "notes", "s1", "j1.claimed-999999")
	if err := f.a.writeState(claim, noteRecord{Job: "j1", Agent: "research", Note: "Recovered finding", Created: nowSeconds()}); err != nil {
		t.Fatal(err)
	}
	got := outcomesBy(settlementCLI(t, f, false))
	if got["system_cost "] != nil || got["rule_cost research"] != nil {
		t.Fatalf("recoverable claim was permanently settled: %v", got)
	}
	hookRun(t, f.a, []string{"recover-notes", f.a.state}, nil)
	if output := hookRun(t, f.a, []string{"hook", "tool"}, hookTestEvent("s1")); !strings.Contains(output, "Recovered finding") {
		t.Fatalf("claim did not recover and deliver: %q", output)
	}
	got = outcomesBy(settlementCLI(t, f, false))
	if got["system_cost "] != nil || got["rule_cost research"] != nil {
		t.Fatalf("recovered delivery settled before judging: %v", got)
	}
	f.rows(attempt("judge", "j1", "late-judge", settleT+10*day, .02)...)
	f.rows(map[string]any{"event": "reviewed", "job": "j1", "verdict": "used", "at": settleT + 10*day + 20})
	got = outcomesBy(settlementCLI(t, f, false))
	settleNear(t, "system spend after recovered claim", got["system_cost "]["spend_usd"], .39)
	settleNear(t, "judging after recovered claim", got["rule_cost research"]["learning_usd"], .02)
	if rows := hookEvents(t, f.a.state, "delivered"); len(rows) != 1 {
		t.Fatalf("recovered note delivered %d times", len(rows))
	}
}

func TestSettleClaimStatesMatchRecovery(t *testing.T) {
	for _, tc := range []struct {
		name, terminal                                          string
		live, stale, corrupt, invalidPID, overflowPID, wrongJob bool
		wait                                                    bool
	}{
		{name: "fresh dead", wait: true},
		{name: "fresh live", live: true, wait: true},
		{name: "stale live", live: true, stale: true, wait: true},
		{name: "stale dead", stale: true},
		{name: "corrupt dead", corrupt: true},
		{name: "invalid PID", invalidPID: true},
		{name: "overflow PID", overflowPID: true},
		{name: "wrong job", wrongJob: true},
		{name: "delivered", terminal: "delivered"},
		{name: "withheld", terminal: "withheld"},
		{name: "expired", terminal: "expired"},
		{name: "merged", terminal: "merged"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, _ := ruleFixtureWith(t, false)
			pid := 999999
			if tc.live {
				pid = os.Getpid()
			}
			claim := filepath.Join(f.a.state, "notes", "s1", fmt.Sprintf("j1.claimed-%d", pid))
			if tc.invalidPID {
				claim = filepath.Join(f.a.state, "notes", "s1", "j1.claimed-invalid")
			}
			if tc.overflowPID {
				claim = filepath.Join(f.a.state, "notes", "s1", "j1.claimed-999999999999999999999999999999999999")
			}
			created := nowSeconds()
			if tc.stale {
				created -= (noteTTL + time.Minute).Seconds()
			}
			note := noteRecord{Job: "j1", Agent: "research", Note: "Finding", Created: created}
			if tc.wrongJob {
				note.Job = "other"
			}
			if err := f.a.writeState(claim, note); err != nil {
				t.Fatal(err)
			}
			if tc.corrupt {
				if err := os.WriteFile(claim, []byte("invalid"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			if tc.terminal != "" {
				f.rows(map[string]any{"event": tc.terminal, "job": "j1", "agent": "research", "at": settleT + 300})
			}
			got := outcomesBy(settlementCLI(t, f, false))
			row := got["system_cost "]
			if tc.wait {
				if row != nil {
					t.Fatalf("live/recoverable claim was settled: %v", row)
				}
				return
			}
			if row == nil {
				t.Fatal("terminal or unrecoverable claim held settlement")
			}
			if tc.terminal == "delivered" {
				if row["spend_usd"] != nil {
					t.Fatalf("unresolved paused judging was priced: %v", row)
				}
			} else {
				settleNear(t, "settled spend", row["spend_usd"], .37)
			}
			if tc.invalidPID || tc.overflowPID {
				return
			}
			hookRun(t, f.a, []string{"recover-notes", f.a.state}, nil)
			if _, err := os.Stat(claim); !os.IsNotExist(err) {
				t.Fatalf("unrecoverable claim survived cleanup: %v", err)
			}
		})
	}
}
