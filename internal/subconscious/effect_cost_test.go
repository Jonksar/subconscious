package subconscious

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestQuoteCostUsesUniqueBilledMessage(t *testing.T) {
	path := filepath.Join(t.TempDir(), "messages.jsonl")
	first := new(transcript).step("m").text()
	second := strings.ReplaceAll(first, "working", "checked fact")
	contractFile(t, path, first+second)
	excerpt, n, err := reviewExcerpt(path, seconds(valueT0)-1)
	if err != nil || n != 1 || excerpt.text != "working\nchecked fact" {
		t.Fatal(excerpt, n, err)
	}
	c := excerpt.quoteCost("working checked fact", valueBook)
	if c == nil || c.USD == nil || *c.USD != 1 || c.ID == "" {
		t.Fatal(c)
	}
	if excerpt.quoteCost("", valueBook) != nil || excerpt.quoteCost("not there", valueBook) != nil || excerpt.quoteCost("working", priceBook{}) != nil {
		t.Fatal("unmatched or unpriced quote")
	}
	contractFile(t, path, first+strings.ReplaceAll(second, "msg-0", "msg-1")+strings.ReplaceAll(first, "msg-0", "msg-2"))
	excerpt, _, _ = reviewExcerpt(path, seconds(valueT0)-1)
	if excerpt.quoteCost("working", valueBook) != nil || excerpt.quoteCost("working checked fact", valueBook) != nil {
		t.Fatal("ambiguous or cross-call quote priced")
	}
	third := strings.ReplaceAll(strings.ReplaceAll(first, "msg-0", "msg-2"), "working", "working checked fact")
	contractFile(t, path, first+strings.ReplaceAll(second, "msg-0", "msg-1")+third)
	excerpt, _, _ = reviewExcerpt(path, seconds(valueT0)-1)
	if excerpt.quoteCost("working checked fact", valueBook) != nil {
		t.Fatal("ambiguous cross-call quote priced")
	}
	contractFile(t, path, first+strings.ReplaceAll(second, "10:00:00Z", "10:01:00Z"))
	excerpt, _, _ = reviewExcerpt(path, seconds(valueT0))
	if excerpt.text != "checked fact" || excerpt.quoteCost("checked fact", valueBook) != nil {
		t.Fatal("message started before delivery")
	}
}

func TestReviewPricesObservedQuoteWithoutTrustingJudgeAmounts(t *testing.T) {
	card := filepath.Join(t.TempDir(), "prices.json")
	if err := writeJSON(card, valueBook); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SUBCONSCIOUS_PRICE_CARD", card)
	type row struct{ id, text string }
	for _, tc := range []struct {
		name, quote string
		rows        []row
		calls       int
	}{
		{"single quote", "working", []row{{"a", "working"}}, 1},
		{"repeat within one row", "checked fact", []row{{"a", "checked fact and checked fact"}}, 1},
		{"repeat across chunks of one message", "checked fact", []row{{"a", "checked"}, {"a", "fact checked"}, {"a", "fact"}}, 1},
		{"repeat in different messages", "checked fact", []row{{"a", "checked fact"}, {"b", "checked fact"}}, 0},
		{"repeat in message without ID", "checked fact", []row{{"", "checked fact"}, {"a", "checked fact"}}, 0},
		{"repeat across a message boundary", "checked fact", []row{{"a", "checked"}, {"b", "fact"}, {"c", "checked fact"}}, 0},
		{"overlapping repeat across a message boundary", "checked fact checked", []row{{"a", "checked fact checked fact"}, {"b", "checked"}}, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := app{state: t.TempDir()}
			checkinJudge(t, fmt.Sprintf(`{"verdict":"used","effect":"verification","evidence":%q,"reason":"checked"}`, tc.quote))
			path := filepath.Join(t.TempDir(), "messages.jsonl")
			at := time.Now().UTC().Add(-4 * time.Hour)
			var lines []string
			for _, row := range tc.rows {
				lines = append(lines, strings.Replace(stepLine(row.id, "m", at.Add(time.Second), nil), `"working"`, fmt.Sprintf("%q", row.text), 1))
			}
			contractFile(t, path, strings.Join(lines, "\n")+"\n")
			checkinDelivered(t, a, "priced", at, path)
			if got := hookRun(t, a, []string{"review"}, nil); got != "priced used checked\n" {
				t.Fatal(got)
			}
			want := effectDollars{Calls: tc.calls, USD: float64(tc.calls)}
			if got := dashboardJSON(t, a, "").Effects.Costs["verification"]; got != want {
				t.Fatalf("verification cost = %+v, want %+v", got, want)
			}
		})
	}
}

func TestDashboardMalformedOptionalPricePreservesLedgerEvidence(t *testing.T) {
	var cost, review ledgerRow
	if err := json.Unmarshal([]byte(`{"event":"outcome_settled","kind":"system_cost","status":"complete","usd":17,"spend_usd":3,"known_spend_usd":"unknown"}`), &cost); err != nil || cost.OutcomeUSD == nil || *cost.OutcomeUSD != 17 || cost.SpendUSD == nil || *cost.SpendUSD != 3 {
		t.Errorf("lost complete cost: %v", err)
	}
	if err := json.Unmarshal([]byte(`{"event":"reviewed","verdict":"used","quote_cost":{"call_hash":"x","usd":"unknown"}}`), &review); err != nil || review.Verdict != "used" || review.QuoteCost != nil {
		t.Errorf("lost review or retained invalid price: %v", err)
	}
}

func TestDashboardEffectDollars(t *testing.T) {
	a := app{state: t.TempDir()}
	makeJob := func(id, effect string) dashboardJob {
		return dashboardJob{recordJob: recordJob{Finished: &ledgerRow{Useful: true, Note: "body"}, Delivered: &ledgerRow{}, Review: &ledgerRow{Job: id, Verdict: "used", Evidence: "quote", Effect: effect}}}
	}
	one, two, three := makeJob("a", "verification"), makeJob("b", "verification"), makeJob("c", "research")
	one.Review.QuoteCost = &quotePrice{ID: "same", USD: usdPtr(2)}
	two.Review.QuoteCost = one.Review.QuoteCost
	three.Review.QuoteCost = &quotePrice{ID: "free", USD: usdPtr(0)}
	jobs := []dashboardJob{one, two, three, makeJob("d", "harm")}
	s := a.summarizeNoteEffects(jobs)
	if s.Costs["verification"].USD != 2 || s.Costs["verification"].Calls != 1 || s.Costs["research"].Calls != 1 || s.Costs["harm"].Calls != 0 {
		t.Fatal(s)
	}
	data, _ := json.Marshal(s)
	if strings.Contains(string(data), "same") {
		t.Fatal("poll leaked call identifier")
	}
	if err := writeJSON(filepath.Join(a.state, effectPricesFile), map[string]effectReference{
		three.priceKey("research"): {Quote: &quotePrice{ID: "bad", USD: usdPtr(12)}, Benchmark: &quotePrice{ID: "comparison", USD: usdPtr(5)}},
	}); err != nil {
		t.Fatal(err)
	}
	s = a.summarizeNoteEffects(jobs)
	if got := s.Costs["research"]; got.USD != 0 || got.Benchmarks != 1 || got.BenchmarkUSD != 5 {
		t.Fatal(got)
	}
	for _, invalid := range []string{`null`, `{"k":{}}`, `{"k":{"quote":{"usd":2}}}`, `{"k":{"quote":{"call_hash":"x"}}}`, `{"k":{"benchmark":{"call_hash":"x","usd":-1}}}`} {
		contractFile(t, filepath.Join(a.state, effectPricesFile), invalid)
		got := a.summarizeNoteEffects(jobs)
		if !got.PriceError || got.Costs["verification"].USD != 2 || got.Costs["research"].Benchmarks != 0 {
			t.Fatalf("bad reference should warn without losing native bills: %+v", got)
		}
	}
	if err := writeJSON(filepath.Join(a.state, effectPricesFile), map[string]effectReference{
		three.priceKey("research"): {Benchmark: &quotePrice{ID: "comparison", USD: usdPtr(5)}},
	}); err != nil {
		t.Fatal(err)
	}
	three.Review.Reason = "changed"
	two.Review.Effect = "harm"
	s = a.summarizeNoteEffects(jobs)
	if s.Costs["research"].Benchmarks != 0 {
		t.Fatal("stale comparison")
	}
	if s.Costs["verification"].Calls != 0 || s.Costs["harm"].Calls != 0 {
		t.Fatal("cross-category duplicate included")
	}
}
