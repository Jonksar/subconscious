package subconscious

import (
	"fmt"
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
