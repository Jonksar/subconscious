package subconscious

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// tieredBook bills "m" at 5x every class once a request's prompt is over
// 100,000 tokens.
var tieredBook = priceBook{Schema: 1, Rates: []priceRate{{Model: "m", Version: "v1", Effective: "2026-01-01", Basis: "api",
	Input: 1, CacheRead: .1, CacheWrite: 1.25, CacheWrite1h: usdPtr(2), Output: 5,
	LongContext: &longContextRate{Over: 100_000, Input: 5, CacheRead: .5, CacheWrite: 6.25, CacheWrite1h: usdPtr(10), Output: 25}}}}

func usageJSON(input, read, write5, output int) json.RawMessage {
	raw, _ := json.Marshal(map[string]any{"input_tokens": input, "output_tokens": output, "cache_read_input_tokens": read,
		"cache_creation_input_tokens": write5, "cache_creation": map[string]any{"ephemeral_5m_input_tokens": write5}})
	return raw
}

func TestPriceStepUsesTheLongTierOnlyOverThreshold(t *testing.T) {
	for _, tc := range []struct {
		name               string
		input, read, write int
		want, readRate     float64
	}{
		{"at threshold", 40_000, 50_000, 10_000, (40_000*1 + 50_000*.1 + 10_000*1.25 + 100*5.0) / 1e6, .1 / 1e6},
		{"one over", 40_001, 50_000, 10_000, (40_001*5 + 50_000*.5 + 10_000*6.25 + 100*25.0) / 1e6, .5 / 1e6},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cost, read, write, _ := priceStep("m", valueT0, usageJSON(tc.input, tc.read, tc.write, 100), tieredBook)
			if !cost.known || !near(cost.usd, tc.want) || !near(read.usd, tc.readRate) || !near(write.usd, tc.readRate*12.5) {
				t.Fatalf("cost %+v read %+v write %+v, want %v at read rate %v", cost, read, write, tc.want, tc.readRate)
			}
		})
	}
}

func TestPriceStepTiersEachIterationOnItsOwnPrompt(t *testing.T) {
	raw, _ := json.Marshal(map[string]any{"input_tokens": 150_002, "output_tokens": 30, "cache_read_input_tokens": 0, "cache_creation_input_tokens": 0,
		"iterations": []map[string]any{
			{"type": "message", "input_tokens": 50_001, "output_tokens": 10, "cache_read_input_tokens": 0, "cache_creation_input_tokens": 0},
			{"type": "message", "input_tokens": 100_001, "output_tokens": 20, "cache_read_input_tokens": 0, "cache_creation_input_tokens": 0},
		}})
	cost, _, _, parts := priceStep("m", valueT0, raw, tieredBook)
	under, over := (50_001+10*5.0)/1e6, (100_001*5+20*25.0)/1e6
	if !cost.known || !near(cost.usd, under+over) || len(parts) != 2 || !near(parts[0].cost.usd, under) || !near(parts[1].cost.usd, over) {
		t.Fatalf("cost %+v parts %+v, want %v + %v", cost, parts, under, over)
	}
}

func TestPriceStepPricesIterationsWithoutAggregateTierRate(t *testing.T) {
	rate := tieredBook.Rates[0]
	long := *rate.LongContext
	long.CacheWrite1h = nil
	rate.LongContext = &long
	book := priceBook{Schema: 1, Rates: []priceRate{rate}}
	for _, tc := range []struct {
		name   string
		change func(map[string]any)
		known  bool
	}{
		{"base rate for each call", func(map[string]any) {}, true},
		{"unsupported service tier", func(u map[string]any) { u["service_tier"] = "priority" }, false},
		{"unsupported geography", func(u map[string]any) { u["inference_geo"] = "us" }, false},
		{"unsupported speed", func(u map[string]any) { u["speed"] = "fast" }, false},
		// The host reports only the first call's split at the top level.
		{"top-level split covers the first call only", func(u map[string]any) {
			u["cache_creation"] = map[string]any{"ephemeral_1h_input_tokens": 1_000}
		}, true},
		{"per-call splits do not account for the cache writes", func(u map[string]any) {
			u["cache_creation"] = map[string]any{"ephemeral_1h_input_tokens": 1_000}
			u["iterations"].([]map[string]any)[1]["cache_creation"] = map[string]any{"ephemeral_1h_input_tokens": 500}
		}, false},
		{"message totals differ", func(u map[string]any) { u["output_tokens"] = 19 }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			u := map[string]any{"input_tokens": 118_000, "output_tokens": 20, "cache_read_input_tokens": 0,
				"cache_creation_input_tokens": 2_000, "cache_creation": map[string]any{"ephemeral_1h_input_tokens": 2_000},
				"iterations": []map[string]any{
					{"type": "message", "input_tokens": 59_000, "output_tokens": 10, "cache_read_input_tokens": 0,
						"cache_creation_input_tokens": 1_000, "cache_creation": map[string]any{"ephemeral_1h_input_tokens": 1_000}},
					{"type": "message", "input_tokens": 59_000, "output_tokens": 10, "cache_read_input_tokens": 0,
						"cache_creation_input_tokens": 1_000, "cache_creation": map[string]any{"ephemeral_1h_input_tokens": 1_000}},
				}}
			tc.change(u)
			raw, err := json.Marshal(u)
			if err != nil {
				t.Fatal(err)
			}
			cost, read, write, parts := priceStep("m", valueT0, raw, book)
			perCall := (59_000 + 1_000*2 + 10*5.0) / 1e6
			if cost.known != tc.known || tc.known && !near(cost.usd, 2*perCall) || read.known || write.known || len(parts) != 2 {
				t.Fatalf("cost %+v read %+v write %+v parts %+v, want known=%v and cost %v", cost, read, write, parts, tc.known, 2*perCall)
			}
			for _, part := range parts {
				if part.model != "m" || part.cost.known != tc.known || tc.known && !near(part.cost.usd, perCall) {
					t.Fatalf("part %+v, want model m, known=%v and cost %v", part, tc.known, perCall)
				}
			}
		})
	}
}

func TestPriceCallUsesTheLongTierOverThreshold(t *testing.T) {
	rate := &tieredBook.Rates[0]
	over := priceCall("m", &tokenUsage{Input: 60_000, CacheRead: 40_000, CacheWrite: 1, Output: 100}, rate)
	if over.USD == nil || !near(*over.USD, (60_000*5+40_000*.5+1*6.25+100*25.0)/1e6) {
		t.Fatalf("over-threshold call = %+v", over)
	}
	at := priceCall("m", &tokenUsage{Input: 60_000, CacheRead: 40_000, Output: 100}, rate)
	if at.USD == nil || !near(*at.USD, (60_000+40_000*.1+100*5.0)/1e6) {
		t.Fatalf("at-threshold call = %+v", at)
	}
	plain := valueBook.Rates[0]
	flat := priceCall("m", &tokenUsage{Input: 900_000, CacheRead: 900_000, CacheWrite: 900_000, Output: 100}, &plain)
	if flat.USD == nil || *flat.USD != (900_000*1+900_000*.1+900_000*1.25+100*5.0)/1e6 {
		t.Fatalf("a rate without long_context changed price: %+v", flat)
	}
}

func TestReadPricesValidatesLongContext(t *testing.T) {
	card := filepath.Join(t.TempDir(), "rates.json")
	t.Setenv("SUBCONSCIOUS_PRICE_CARD", card)
	if err := writeJSON(card, tieredBook); err != nil {
		t.Fatal(err)
	}
	book, err := readPrices()
	if err != nil || book.Rates[0].LongContext == nil || book.Rates[0].LongContext.Over != 100_000 || book.Rates[0].LongContext.Output != 25 {
		t.Fatalf("valid card = %+v, %v", book, err)
	}
	base := `{"schema":1,"rates":[{"model":"m","version":"v1","effective":"2026-01-01","basis":"api","uncached_input_per_million":1,"cache_read_per_million":0.1,"cache_write_per_million":1.25,"output_per_million":5,"long_context":%s}]}`
	for name, block := range map[string]string{
		"zero threshold":    `{"over_prompt_tokens":0,"uncached_input_per_million":5,"cache_read_per_million":0.5,"cache_write_per_million":6.25,"output_per_million":25}`,
		"missing output":    `{"over_prompt_tokens":100000,"uncached_input_per_million":5,"cache_read_per_million":0.5,"cache_write_per_million":6.25}`,
		"missing read":      `{"over_prompt_tokens":100000,"uncached_input_per_million":5,"cache_write_per_million":6.25,"output_per_million":25}`,
		"zero input":        `{"over_prompt_tokens":100000,"uncached_input_per_million":0,"cache_read_per_million":0.5,"cache_write_per_million":6.25,"output_per_million":25}`,
		"negative 1h":       `{"over_prompt_tokens":100000,"uncached_input_per_million":5,"cache_read_per_million":0.5,"cache_write_per_million":6.25,"cache_write_1h_per_million":-1,"output_per_million":25}`,
		"unknown field":     `{"over_prompt_tokens":100000,"uncached_input_per_million":5,"cache_read_per_million":0.5,"cache_write_per_million":6.25,"output_per_million":25,"extra":1}`,
		"missing threshold": `{"uncached_input_per_million":5,"cache_read_per_million":0.5,"cache_write_per_million":6.25,"output_per_million":25}`,
	} {
		if err := os.WriteFile(card, []byte(strings.Replace(base, "%s", block, 1)), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := readPrices(); err == nil {
			t.Errorf("%s: malformed long_context accepted", name)
		}
	}
}
