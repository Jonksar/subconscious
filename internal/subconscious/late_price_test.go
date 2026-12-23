package subconscious

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func lateRate(t *testing.T) {
	t.Helper()
	book := valueBook
	book.Rates = append(slices.Clone(valueBook.Rates), priceRate{Model: "new-model", Version: "v", Effective: "2020-01-01", Basis: "api", Input: 2, Output: 2})
	if err := writeJSON(os.Getenv("SUBCONSCIOUS_PRICE_CARD"), book); err != nil {
		t.Fatal(err)
	}
}

// A cost left missing by a model without a rate is settled again once the card
// has the rate, by appending. Until then, nothing more is written.
func TestSettlePricesAMissingCostOnceTheRateIsKnown(t *testing.T) {
	f, _ := ruleFixture(t)
	f.files = map[string][]string{}
	f.step("s1", "", "m1", settleT+20, "feat/a", 1, "m")
	f.step("s1", "", "m3", settleT+2*day+60, "feat/b", .25, "new-model")
	first, _ := f.settle(false, &fakeRunner{})
	if row := outcomesBy(first.rows)["system_cost "]; row["reason"] != "unpriced step m3" {
		t.Fatalf("system cost = %v", row)
	}
	if again, _ := f.settle(false, &fakeRunner{}); len(again.rows) != 0 {
		t.Fatalf("still unpriced, yet wrote %v", again.rows)
	}
	ledger := filepath.Join(f.a.state, "ledger.jsonl")
	before, err := os.ReadFile(ledger)
	if err != nil {
		t.Fatal(err)
	}
	lateRate(t)
	late, _ := f.settle(false, &fakeRunner{})
	got := outcomesBy(late.rows)
	for _, kind := range []string{"system_cost ", "rule_cost research", "rule_cost other"} {
		if got[kind]["status"] != statusComplete {
			t.Errorf("%s = %v", kind, got[kind])
		}
	}
	settleNear(t, "system cost", got["system_cost "]["usd"], 1.5)
	for kind := range got {
		if strings.Contains(kind, "acceptance") {
			t.Errorf("acceptance settled again: %s", kind)
		}
	}
	after, err := os.ReadFile(ledger)
	if err != nil || !strings.HasPrefix(string(after), string(before)) {
		t.Fatalf("the ledger was rewritten: %v", err)
	}
	if again, _ := f.settle(false, &fakeRunner{}); len(again.rows) != 0 {
		t.Fatalf("settled a known cost again: %v", again.rows)
	}
	rows, err := f.a.settleLedger()
	if err != nil {
		t.Fatal(err)
	}
	for _, o := range settledOutcomes(rows) {
		if o.system() && (o.Status != statusComplete || o.USD != 1.5) {
			t.Errorf("the model reads %+v, want the later row", o)
		}
	}
}

func TestSettleKeepsTheMissingRowWhenTheTranscriptIsGone(t *testing.T) {
	f, _ := ruleFixture(t)
	f.files = map[string][]string{}
	f.step("s1", "", "m3", settleT+60, "feat/a", .25, "new-model")
	f.settle(false, &fakeRunner{})
	lateRate(t)
	path := filepath.Join(f.root, "p", "s1.jsonl")
	delete(f.files, path)
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if run, _ := f.settle(false, &fakeRunner{}); len(run.rows) != 0 {
		t.Errorf("wrote %v without a transcript", run.rows)
	}
}

// Losing the one file that held the unpriced step must not make the rest look
// like the whole cost.
func TestSettleKeepsTheMissingRowWhenTheUnpricedStepIsGone(t *testing.T) {
	f, _ := ruleFixture(t)
	f.files = map[string][]string{}
	f.step("s1", "", "m1", settleT+20, "feat/a", 1, "m")
	f.step("s1", "sub", "m3", settleT+2*day+60, "feat/a", .25, "new-model")
	first, _ := f.settle(false, &fakeRunner{})
	if row := outcomesBy(first.rows)["system_cost "]; row["reason"] != "unpriced step m3" {
		t.Fatalf("system cost = %v", row)
	}
	path := filepath.Join(f.root, "p", "s1", "subagents", "agent-sub.jsonl")
	delete(f.files, path)
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	for _, added := range []bool{false, true} {
		if added {
			lateRate(t)
		}
		if run, _ := f.settle(false, &fakeRunner{}); len(run.rows) != 0 {
			t.Errorf("rate added %v: wrote %v without the step", added, run.rows)
		}
	}
}

// Losing a subagent file that held only priced steps must not settle the cost
// without them, whether they fell before or after the rules became eligible.
func TestSettleKeepsTheMissingRowWhenAPricedStepIsGone(t *testing.T) {
	for name, at := range map[string]float64{"before eligibility": settleT + 50, "after eligibility": settleT + 300} {
		t.Run(name, func(t *testing.T) {
			f, _ := ruleFixture(t)
			f.files = map[string][]string{}
			f.step("s1", "", "m1", settleT+200, "feat/a", .25, "new-model")
			f.step("s1", "sub", "m3", at, "feat/a", 1, "m")
			first, _ := f.settle(false, &fakeRunner{})
			got := outcomesBy(first.rows)
			for _, kind := range []string{"system_cost ", "rule_cost research", "rule_cost other"} {
				if row := got[kind]; row["reason"] != "unpriced step m1" || row["window_steps"] != 2 {
					t.Fatalf("%s = %v", kind, row)
				}
			}
			if n, ok := got["system_acceptance "]["window_steps"]; ok {
				t.Errorf("acceptance counts %v steps", n)
			}
			path := filepath.Join(f.root, "p", "s1", "subagents", "agent-sub.jsonl")
			delete(f.files, path)
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
			lateRate(t)
			if run, _ := f.settle(false, &fakeRunner{}); len(run.rows) != 0 {
				t.Errorf("wrote %v without the subagent's step", run.rows)
			}
		})
	}
}

func TestSettlePricesAMissingCostWithoutAStepCount(t *testing.T) {
	f, _ := ruleFixture(t)
	f.files = map[string][]string{}
	f.step("s1", "", "m1", settleT+200, "feat/a", .25, "new-model")
	f.settle(false, &fakeRunner{})
	ledger := filepath.Join(f.a.state, "ledger.jsonl")
	raw, err := os.ReadFile(ledger)
	if err != nil {
		t.Fatal(err)
	}
	var old strings.Builder
	for line := range strings.Lines(string(raw)) {
		var row map[string]any
		if err := json.Unmarshal([]byte(line), &row); err != nil {
			t.Fatal(err)
		}
		delete(row, "window_steps")
		if err := json.NewEncoder(&old).Encode(row); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(ledger, []byte(old.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	lateRate(t)
	late, _ := f.settle(false, &fakeRunner{})
	got := outcomesBy(late.rows)
	for _, kind := range []string{"system_cost ", "rule_cost research"} {
		if got[kind]["status"] != statusComplete {
			t.Errorf("%s = %v", kind, got[kind])
		}
		settleNear(t, kind, got[kind]["usd"], .5)
	}
}

func TestSettleCountsZeroSteps(t *testing.T) {
	f, _ := ruleFixture(t)
	f.files = map[string][]string{}
	f.step("s1", "", "m0", settleT+5, "main", 1, "m")
	run, _ := f.settle(false, &fakeRunner{})
	got := outcomesBy(run.rows)
	for _, kind := range []string{"system_cost ", "rule_cost research"} {
		if got[kind]["window_steps"] != 0 {
			t.Errorf("%s = %v, want a count of 0", kind, got[kind])
		}
	}
}

func TestSettleWaitsForEveryPrice(t *testing.T) {
	f, _ := ruleFixture(t)
	f.files = map[string][]string{}
	f.step("s1", "", "m2", settleT+30, "feat/a", .25, "new-model")
	f.step("s1", "", "m3", settleT+40, "feat/a", .25, "another-model")
	f.settle(false, &fakeRunner{})
	lateRate(t)
	if run, _ := f.settle(false, &fakeRunner{}); len(run.rows) != 0 {
		t.Errorf("wrote %v with one model still unpriced", run.rows)
	}
}

func TestPrintEstimateWarnsOfAModelWithoutAPrice(t *testing.T) {
	var out strings.Builder
	rep := estimateReport{}
	if err := printEstimate(&out, rep); err != nil || strings.Contains(out.String(), "WARNING") {
		t.Fatalf("warned without cause: %v\n%s", err, out.String())
	}
	rep.Acceptance.Accuracy.NoRow = []string{unknownModel, "new-model"}
	if err := printEstimate(&out, rep); err != nil || !strings.Contains(out.String(), "WARNING: no price for new-model.") {
		t.Fatalf("no warning: %v\n%s", err, out.String())
	}
	out.Reset()
	rep.Acceptance.Accuracy.CardErr = "duplicate rate"
	if err := printEstimate(&out, rep); err != nil || !strings.Contains(out.String(), "duplicate rate") || strings.Contains(out.String(), "no price for") {
		t.Fatalf("card error not reported in place of the models: %v\n%s", err, out.String())
	}
}
