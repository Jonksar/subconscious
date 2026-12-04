package subconscious

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// selectionRows gives sub-mind "mind" twenty settled verdicts with a used rate
// that alone would retire it (2 of 20), plus n scored paired decisions with the
// given control and candidate main-agent costs and a priced background run.
func selectionRows(n int, control, candidate float64, priced bool) []ledgerRow {
	v := agentVersion{Agent: "mind", ID: "version-mind"}
	var rows []ledgerRow
	for i := range 20 {
		verdict := "ignored"
		if i < 2 {
			verdict = "used"
		}
		rows = append(rows, ledgerRow{Event: "reviewed", Agent: "mind", Verdict: verdict, Cause: "off-topic", RetireCheck: i == 19})
	}
	for i := range n {
		job := fmt.Sprintf("job-%d", i)
		e := fixtureEvidence(v.ID, fmt.Sprintf("decision-%d", i))
		e.Control = "control-" + job
		e.Reference = "evidence " + job
		e.Paired = &pairedCosts{usdPtr(control), usdPtr(candidate)}
		e.Jobs = []string{job}
		var calls []pricedCall
		if priced {
			calls = []pricedCall{{USD: usdPtr(.01), Rate: &priceRate{Basis: "api"}}}
		}
		rows = append(rows,
			ledgerRow{Event: "started", Job: job, Session: e.Session, Version: &v},
			ledgerRow{Event: "finished", Job: job, Version: &v, Calls: calls},
			ledgerRow{Event: "utility_decision", Decision: &e, Version: &v})
	}
	return rows
}

func TestUtilitySelectionCalls(t *testing.T) {
	for _, tc := range []struct {
		name               string
		n                  int
		control, candidate float64
		priced             bool
		want               string
	}{
		{"too few decisions", utilityScoredMin - 1, .10, .50, true, ""},
		{"losing money", utilityScoredMin, .10, .50, true, "retire"},
		{"losing money even with unpriced research", utilityScoredMin, .10, .50, false, "retire"},
		{"saving money fully priced", utilityScoredMin, .50, .10, true, "keep"},
		{"saving only before unpriced research", utilityScoredMin, .50, .10, false, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			call, ok := utilityCalls(selectionRows(tc.n, tc.control, tc.candidate, tc.priced))["mind"]
			got := ""
			if ok {
				got = map[bool]string{true: "keep", false: "retire"}[call.Keep]
			}
			if got != tc.want {
				t.Fatalf("call = %q (%+v), want %q", got, call, tc.want)
			}
		})
	}
}

func TestUtilitySelectionOverridesUsedRate(t *testing.T) {
	sync := func(t *testing.T, rows []ledgerRow) mindStatus {
		t.Helper()
		a := app{state: t.TempDir()}
		rows, err := a.syncUtilitySelection(rows)
		if err != nil {
			t.Fatal(err)
		}
		return mindStatuses(rows)["mind"]
	}
	t.Run("kept despite a low used rate", func(t *testing.T) {
		status := sync(t, selectionRows(utilityScoredMin, .50, .10, true))
		if status.isRetired() || !status.kept || status.String() != "persists on utility +$3.9000 over 10 decisions" {
			t.Fatalf("status = %+v (%s)", status, status)
		}
	})
	t.Run("retired on a negative net", func(t *testing.T) {
		rows := selectionRows(utilityScoredMin, .10, .50, true)
		rows = rows[20:] // a good used rate cannot save it
		rows = append([]ledgerRow{{Event: "reviewed", Agent: "mind", Verdict: "used"}}, rows...)
		status := sync(t, rows)
		if !status.isRetired() || status.String() != "retired on utility -$4.1000 over 10 decisions" {
			t.Fatalf("status = %+v (%s)", status, status)
		}
	})
	t.Run("revival waits for fresh evidence", func(t *testing.T) {
		rows := selectionRows(utilityScoredMin, .10, .50, true)
		rows = append(rows, ledgerRow{Event: "retired", Agent: "mind", SelectedBy: "utility", Scored: 10, NetUSD: usdPtr(-4.1)},
			ledgerRow{Event: "revived", Agent: "mind"}, ledgerRow{Event: "reviewed", Agent: "mind", Verdict: "used"})
		if _, ok := utilityCalls(rows)["mind"]; ok {
			t.Fatal("old evidence judged a revived sub-mind")
		}
		if status := sync(t, rows); status.isRetired() {
			t.Fatalf("revived sub-mind retired again: %+v", status)
		}
	})
}

func selectionCLI(t *testing.T) (app, agentVersion) {
	t.Helper()
	dir := testAgentsDir(t)
	writeAgentFile(t, dir, "mind.md", tuneOriginal)
	t.Setenv("SUBCONSCIOUS_INVENTOR_CONFIG", "")
	a := app{state: t.TempDir()}
	var report utilityReport
	if err := json.Unmarshal([]byte(hookRun(t, a, []string{"utility", "show"}, nil)), &report); err != nil {
		t.Fatal(err)
	}
	if len(report.Active) != 1 || report.Active[0].Agent != "mind" {
		t.Fatalf("active versions = %v", report.Active)
	}
	return a, report.Active[0]
}

func recordSelectionCLI(t *testing.T, a app, e decisionEvidence) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "decision.json")
	if err := writeJSON(path, e); err != nil {
		t.Fatal(err)
	}
	hookRun(t, a, []string{"utility", "record", path}, nil)
}

func TestUtilitySelectionCLIRefusesEvidenceWhenRetirementInvalidationFails(t *testing.T) {
	a, v := selectionCLI(t)
	if err := os.Mkdir(filepath.Join(a.state, retiredReadyFile), 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "decision.json")
	if err := writeJSON(path, fixtureEvidence(v.ID, "blocked")); err != nil {
		t.Fatal(err)
	}
	expectRefusal(t, a, retiredReadyFile, "utility", "record", path)
	if rows := hookEvents(t, a.state, "utility_decision"); len(rows) != 0 {
		t.Fatalf("failed invalidation appended utility evidence: %v", rows)
	}
}

func TestUtilitySelectionCLIUtilityOnly(t *testing.T) {
	for _, revived := range []bool{false, true} {
		for _, keep := range []bool{false, true} {
			t.Run(fmt.Sprintf("revived=%t/keep=%t", revived, keep), func(t *testing.T) {
				a, v := selectionCLI(t)
				if revived {
					for i := range 10 {
						e := fixtureEvidence(v.ID, fmt.Sprintf("old-%d", i))
						e.Paired = &pairedCosts{usdPtr(1), usdPtr(2)}
						recordSelectionCLI(t, a, e)
					}
					hookRun(t, a, []string{"revive", "mind"}, nil)
				}
				for i := range 10 {
					e := fixtureEvidence(v.ID, fmt.Sprintf("fresh-%d", i))
					e.Paired = &pairedCosts{usdPtr(1), usdPtr(2)}
					if keep {
						e.Paired = &pairedCosts{usdPtr(4), usdPtr(1)}
					}
					recordSelectionCLI(t, a, e)
					if i == 8 {
						if got := hookRun(t, a, []string{"agents"}, nil); !strings.HasSuffix(got, "\tprobation 0/20\n") {
							t.Fatalf("before ten fresh decisions: %q", got)
						}
					}
				}
				wantEvent, wantStatus, wantNet, wantScored := "retired", "retired on utility", -10.0, 10.0
				if keep {
					wantEvent, wantStatus, wantNet = "utility_kept", "persists on utility", 30
				}
				if revived {
					wantNet -= 10
					wantScored = 20
				}
				if got := hookRun(t, a, []string{"agents"}, nil); !strings.Contains(got, "\t"+wantStatus+" ") {
					t.Fatalf("after ten fresh decisions: %q", got)
				}
				events := hookEvents(t, a.state, wantEvent)
				if len(events) == 0 {
					t.Fatalf("no %s selection recorded", wantEvent)
				}
				last := events[len(events)-1]
				if last["selected_by"] != "utility" || last["price_basis"] != "api" || last["scored"] != wantScored || last["net_usd"] != wantNet {
					t.Fatalf("utility selection metadata = %v", last)
				}
				if rows := hookEvents(t, a.state, "reviewed"); len(rows) != 0 {
					t.Fatalf("utility-only decisions created verdicts: %v", rows)
				}
			})
		}
	}
}

func TestUtilitySelectionCLIExpiresKeep(t *testing.T) {
	for _, tc := range []struct {
		name       string
		incomplete bool
		checked    bool
		laterUsed  int
		want       string
		retired    bool
	}{
		{"zero net", false, true, 0, "retired 0/20 used", true},
		{"unpriced research", true, true, 0, "retired 0/20 used", true},
		{"legacy unmarked verdicts", false, false, 0, "persists 0/20 used", false},
		{"current window recovered", false, true, 20, "persists 20/30 used", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, v := selectionCLI(t)
			for i := range 10 {
				e := fixtureEvidence(v.ID, fmt.Sprintf("saving-%d", i))
				e.Paired = &pairedCosts{usdPtr(2), usdPtr(1)}
				recordSelectionCLI(t, a, e)
			}
			ledger := filepath.Join(a.state, "ledger.jsonl")
			for i := range 20 {
				checkinRows(t, ledger, map[string]any{"event": "reviewed", "agent": "mind", "verdict": "ignored", "retirement_check": tc.checked && i == 19})
			}
			addVerdicts(t, a, "mind", tc.laterUsed, 0)
			if got := hookRun(t, a, []string{"agents"}, nil); !strings.Contains(got, "persists on utility") {
				t.Fatalf("valid keep lost protection: %q", got)
			}
			e := fixtureEvidence(v.ID, "inconclusive")
			e.Paired = &pairedCosts{usdPtr(0), usdPtr(10)}
			if tc.incomplete {
				e.Paired = &pairedCosts{usdPtr(1), usdPtr(1)}
				e.Jobs = []string{"unpriced"}
				checkinRows(t, ledger,
					map[string]any{"event": "started", "job": "unpriced", "session": e.Session, "agent_version": v},
					map[string]any{"event": "finished", "job": "unpriced", "agent_version": v})
			}
			recordSelectionCLI(t, a, e)
			if got := hookRun(t, a, []string{"agents"}, nil); !strings.HasSuffix(got, "\t"+tc.want+"\n") {
				t.Fatalf("expired keep = %q, want %q", got, tc.want)
			}
			wantRetirements := 0
			if tc.retired {
				wantRetirements = 1
			}
			if rows := hookEvents(t, a.state, "retired"); len(rows) != wantRetirements {
				t.Fatalf("retirements = %v, want retired=%t", rows, tc.retired)
			}
			var report utilityReport
			if err := json.Unmarshal([]byte(hookRun(t, a, []string{"utility", "show"}, nil)), &report); err != nil {
				t.Fatal(err)
			}
			if got := report.Versions[v.ID].Status; got != tc.want {
				t.Fatalf("utility report status = %q, want %q", got, tc.want)
			}
		})
	}
}
