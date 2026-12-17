package subconscious

import (
	"errors"
	"path/filepath"
	"strings"
)

// A quote identifies the bill for the containing message, not the marginal
// cost of checking a note or the counterfactual cost of ignoring it.
type quotePrice struct {
	ID  string   `json:"call_hash"`
	USD *float64 `json:"usd"`
}

type reviewPart struct{ id, text string }
type reviewWindow struct {
	text  string
	parts []reviewPart
	calls map[string]transcriptLine
}

func (w reviewWindow) quoteCost(quote string, book priceBook) *quotePrice {
	normalize := func(s string) string { return strings.Join(strings.Fields(s), " ") }
	quote = normalize(quote)
	if quote == "" {
		return nil
	}
	occurrences := func(text string) int {
		count := 0
		for {
			start := strings.Index(text, quote)
			if start < 0 {
				return count
			}
			count++
			text = text[start+1:]
		}
	}
	remaining := occurrences(normalize(w.text))
	if remaining == 0 {
		return nil
	}
	var match string
	for i := 0; i < len(w.parts); {
		id := w.parts[i].id
		var span strings.Builder
		for i < len(w.parts) && w.parts[i].id == id {
			span.WriteString(w.parts[i].text)
			span.WriteByte(' ')
			i++
		}
		count := occurrences(normalize(span.String()))
		if count == 0 {
			continue
		}
		if id == "" || (match != "" && match != id) {
			return nil
		}
		match = id
		remaining -= count
	}
	call := w.calls[match]
	if remaining != 0 || !call.call() {
		return nil
	}
	c, _, _, _ := priceStep(call.Message.Model, call.Timestamp, call.Message.Usage, book)
	if !c.known || !money(c.usd) {
		return nil
	}
	return &quotePrice{ID: contentID(match), USD: c.pointer()}
}

const effectPricesFile = "dashboard-effect-prices.json"

// Private, optional evidence for reviews predating call metering. A benchmark
// must refer to an independently priced comparable, never a per-signal tariff.
type effectReference struct {
	Quote     *quotePrice `json:"quote,omitempty"`
	Benchmark *quotePrice `json:"benchmark,omitempty"`
}

type effectDollars struct {
	Calls        int     `json:"calls"`
	USD          float64 `json:"usd"`
	Benchmarks   int     `json:"benchmarks"`
	BenchmarkUSD float64 `json:"benchmark_usd"`
}

func (j dashboardJob) priceKey(effect string) string {
	r := j.Review
	return contentID([]string{r.Job, j.Finished.Note, r.Evidence, r.Reason, effect})
}

type pricedEffect struct {
	effect string
	usd    float64
}
type effectIndex map[string]pricedEffect

func (p *quotePrice) valid() bool {
	return p != nil && strings.TrimSpace(p.ID) != "" && p.USD != nil && money(*p.USD)
}

func (index effectIndex) add(effect string, p *quotePrice) {
	if !p.valid() {
		return
	}
	entry := pricedEffect{effect, *p.USD}
	if prior, ok := index[p.ID]; ok && prior != entry {
		// One shared bill cannot be assigned uniquely to competing explanations.
		entry = pricedEffect{}
	}
	index[p.ID] = entry
}

func (a app) loadEffectPrices() (map[string]effectReference, error) {
	refs := make(map[string]effectReference)
	if err := readJSONOptional(filepath.Join(a.state, effectPricesFile), &refs); err != nil {
		return nil, err
	}
	if refs == nil {
		return nil, errors.New("expected a map of effect prices")
	}
	for key, ref := range refs {
		if key == "" || (ref.Quote == nil && ref.Benchmark == nil) ||
			(ref.Quote != nil && !ref.Quote.valid()) || (ref.Benchmark != nil && !ref.Benchmark.valid()) {
			return nil, errors.New("invalid effect price reference")
		}
	}
	return refs, nil
}
