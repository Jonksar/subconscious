package subconscious

import (
	"encoding/json"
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
	a := app{state: t.TempDir()}
	checkinJudge(t, `{"verdict":"used","effect":"verification","evidence":"working","reason":"checked"}`)
	card := filepath.Join(t.TempDir(), "prices.json")
	if err := writeJSON(card, valueBook); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SUBCONSCIOUS_PRICE_CARD", card)
	path := filepath.Join(t.TempDir(), "messages.jsonl")
	at := time.Now().UTC().Add(-4 * time.Hour)
	tr := transcript{start: at.Add(time.Second)}
	contractFile(t, path, tr.step("m").text())
	checkinDelivered(t, a, "priced", at, path)
	if got := hookRun(t, a, []string{"review"}, nil); got != "priced used checked\n" {
		t.Fatal(got)
	}
	s := dashboardJSON(t, a, "").Effects
	if got := s.Costs["verification"]; got.Calls != 1 || got.USD != 1 {
		t.Fatal(s)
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
