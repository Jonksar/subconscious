package subconscious

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

var (
	valueBook = priceBook{Schema: 1, Rates: []priceRate{{Model: "m", Version: "v1", Effective: "2026-01-01", Basis: "api", Input: 1, CacheRead: .1, CacheWrite: 1.25, CacheWrite1h: usdPtr(2), Output: 5}}}
	valueT0   = time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
)

// transcript builds a host transcript in which every main-agent step costs
// exactly $1 at valueBook and steps are one minute apart.
type transcript struct {
	lines []string
	n     int
	start time.Time
}

func (t *transcript) step(model string, tools ...map[string]any) *transcript {
	if t.start.IsZero() {
		t.start = valueT0
	}
	content := []map[string]any{{"type": "text", "text": "working"}}
	var results []map[string]any
	for _, input := range tools {
		name := "Bash"
		if _, ok := input["new_string"]; ok {
			name = "Edit"
		} else if _, ok := input["content"]; ok {
			name = "Write"
		}
		id := fmt.Sprintf("tool-%d-%d", t.n, len(content))
		content = append(content, map[string]any{"type": "tool_use", "id": id, "name": name, "input": input})
		results = append(results, map[string]any{"type": "tool_result", "tool_use_id": id, "content": "success"})
	}
	line, _ := json.Marshal(map[string]any{
		"type": "assistant", "timestamp": t.start.Add(time.Duration(t.n) * time.Minute),
		"message": map[string]any{"id": fmt.Sprint("msg-", t.n), "model": model, "content": content,
			"usage": map[string]any{"input_tokens": 0, "output_tokens": 0, "service_tier": "standard", "cache_creation_input_tokens": 800_000,
				"cache_creation": map[string]any{"ephemeral_5m_input_tokens": 800_000}}},
	})
	t.n++
	t.lines = append(t.lines, string(line))
	if len(results) > 0 {
		line, _ = json.Marshal(map[string]any{"type": "user", "message": map[string]any{"role": "user", "content": results}})
		t.lines = append(t.lines, string(line))
	}
	return t
}

func (t *transcript) human(text string) *transcript {
	line, _ := json.Marshal(map[string]any{"type": "user", "message": map[string]any{"role": "user", "content": text}})
	t.lines = append(t.lines, string(line))
	return t
}

func (t *transcript) text() string { return strings.Join(t.lines, "\n") + "\n" }

func write(target, old, new string) map[string]any {
	return map[string]any{"file_path": target, "old_string": old, "new_string": new}
}

func slices_contains(list []string, part string) bool {
	return strings.Contains(strings.Join(list, "\n"), part)
}

func init() {
	os.Setenv("SUBCONSCIOUS_WITHHOLD", "0") // learning off unless a test turns it on
	if _, set := os.LookupEnv("SUBCONSCIOUS_PRICE_CARD"); !set {
		os.Setenv("SUBCONSCIOUS_PRICE_CARD", "") // never the developer's own card
	}
	os.Setenv("SUBCONSCIOUS_TRANSCRIPTS", filepath.Join(os.TempDir(), "subconscious-no-transcripts"))
}

// learn keeps the old report and its history but publishes no policy: every
// rule wakes in full, and the report retires nothing.

func valueCalls(t *testing.T, a app, calls map[string]string) {
	t.Helper()
	minds, err := a.loadMinds(nil, true)
	if err != nil {
		t.Fatal(err)
	}
	report := valueReport{Generated: time.Now().UTC()}
	for name, call := range calls {
		stimuli := []string{"prompt"}
		for _, mind := range minds {
			if mind.Name == name {
				stimuli = append(stimuli, "turns")
				for _, word := range mind.Words {
					stimuli = append(stimuli, ruleStimulus("word", word))
				}
			}
		}
		for _, stimulus := range stimuli {
			rule := &ruleValue{Agent: name, Stimulus: stimulus, Wakes: minExperience, Call: call}
			switch call {
			case "keep":
				rule.Utility = &[3]float64{1, 2, 3}
			case "retire":
				rule.Utility = &[3]float64{-3, -2, -1}
			}
			report.Rules = append(report.Rules, rule)
		}
	}
	if err := os.MkdirAll(a.state, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := writeJSONAtomic(filepath.Join(a.state, "value.json"), report); err != nil {
		t.Fatal(err)
	}
}

// billedCosts is what settlement charges one research job: its research and
// binding, and its judging.
type billedCosts struct{ Research, Judging *float64 }

// valueBillingRule records one job's calls in a phase and returns what
// settlement charges for them, repriced from the ledger.
func valueBillingRule(t *testing.T, phase string, calls any, started, finished time.Time, missingStart bool, log string, more ...map[string]any) billedCosts {
	a := app{state: t.TempDir()}
	ledger := filepath.Join(a.state, "ledger.jsonl")
	checkinRows(t, ledger, map[string]any{"event": "started", "job": "job", "agent": "mind", "stimulus": "prompt", "at": started.Unix()})
	row := map[string]any{"event": "finished", "job": "job", "at": finished.Unix(), "priced_calls": calls}
	if phase == "research" {
		if calls == nil {
			row["model"], row["input_tokens"], row["cached_input_tokens"], row["output_tokens"] = "m", 2_000_000, 1_000_000, 1_000_000
		}
	} else {
		checkinRows(t, ledger, map[string]any{"event": "finished", "job": "job", "at": finished.Unix(), "priced_calls": []map[string]any{{"usd": .25, "rate": valueBook.Rates[0]}}})
		checkinRows(t, ledger, map[string]any{"event": "delivered", "job": "job", "at": finished.Unix()})
		if !missingStart {
			checkinRows(t, ledger, map[string]any{"event": "utility_attempt_started", "job": "job", "phase": phase, "attempt_id": "attempt", "at": started.Unix()})
		}
		row["event"], row["phase"], row["attempt_id"] = "utility_attempt_finished", phase, "attempt"
	}
	checkinRows(t, ledger, row)
	checkinRows(t, ledger, more...)
	if log != "" && phase != "judge" {
		path := filepath.Join(a.state, "runs", "job")
		if phase == "binding" {
			path = filepath.Join(path, "binding")
		}
		if err := os.MkdirAll(path, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(path, "codex.log"), []byte(log), 0600); err != nil {
			t.Fatal(err)
		}
	}
	rows, err := a.settleLedger()
	if err != nil {
		t.Fatal(err)
	}
	book, err := readPrices()
	if err != nil {
		t.Fatal(err)
	}
	exp, err := a.readExperiment()
	if err != nil {
		t.Fatal(err)
	}
	j := newSettleIndex(settleInput{rows: rows, set: exp.clusterSettings(), book: book, state: a.state}).jobs["job"]
	if j == nil {
		t.Fatal("no job")
	}
	return billedCosts{sumCosts(append(slices.Clone(j.research), j.binding...)...).pointer(), sumCosts(j.judging...).pointer()}
}

func TestRepricingPreservesIdentityEvidence(t *testing.T) {
	t.Setenv("SUBCONSCIOUS_TRANSCRIPTS", t.TempDir())
	rate := valueBook.Rates[0]
	rate.AcceptRequested = true
	other := rate
	other.Model, other.Input, other.Output = "other", 10, 50
	card := filepath.Join(t.TempDir(), "prices.json")
	if err := writeJSON(card, priceBook{Schema: 1, Rates: []priceRate{rate, other}}); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SUBCONSCIOUS_PRICE_CARD", card)
	at := time.Now().Add(-time.Hour)
	usage := &tokenUsage{Input: 1_000_000, CacheRead: 1_000_000, Output: 1_000_000}
	const reported = `{"type":"turn.completed","model":"m","usage":{"input_tokens":1,"cached_input_tokens":0,"output_tokens":0}}`
	for _, tc := range []struct {
		name, model, identity, log string
		known                      bool
	}{
		{"reported", "m", "reported", "", true},
		{"unreported", "", "unreported", "", true},
		{"previously requested", "m", "requested", "", true},
		{"different model", "other", "different", "", false},
		{"nested different model", "m", "different", "", false},
		{"conflicting models", "", "rejected", "", false},
		{"failed scan", "", "rejected", "", false},
		{"legacy matching model", "m", "", "", true},
		{"legacy empty model", "", "", "", true},
		{"legacy different stored model", "other", "", "", false},
		{"legacy stored conflict with clean log", "other", "", reported, false},
		{"rejected with clean log", "m", "rejected", reported, false},
		{"different with clean log", "m", "different", reported, false},
		{"reported with contrary log", "m", "reported", reported + "\n" + `{"model":"other"}`, false},
		{"requested with contrary log", "m", "requested", reported + "\n" + `{"model":"other"}`, false},
		{"unreported with incomplete log", "", "unreported", strings.Repeat("x", 256*1024), false},
		{"legacy verified log", "m", "", reported, true},
		{"legacy unreported log", "", "", `{"type":"turn.completed","usage":{}}`, true},
		{"legacy nested conflict", "m", "", reported + "\n" + `{"model":"other"}`, false},
		{"legacy serving conflict", "", "", reported + "\n" + strings.Replace(reported, `"m"`, `"other"`, 1), false},
		{"legacy incomplete scan", "", "", reported + "\n" + strings.Repeat("x", 256*1024), false},
	} {
		for _, phase := range []string{"research", "binding", "judge"} {
			t.Run(tc.name+"/"+phase, func(t *testing.T) {
				calls := []pricedCall{{Model: tc.model, Requested: "m", Identity: tc.identity, Usage: usage}}
				rule := valueBillingRule(t, phase, calls, at, at.Add(time.Minute), false, tc.log)
				cost, want := rule.Research, 6.1
				if phase == "binding" {
					want = 6.35
				} else if phase == "judge" {
					cost = rule.Judging
				}
				known := tc.known
				if phase == "judge" && tc.log != "" {
					known = tc.identity != "rejected" && tc.identity != "different" && tc.model != "other"
				}
				if (cost != nil) != known || cost != nil && !near(*cost, want) {
					t.Fatalf("%s cost = %v, want known=%v, USD=%g", phase, cost, known, want)
				}
			})
		}
	}
}

func TestRepricingUsesCallStartDate(t *testing.T) {
	t.Setenv("SUBCONSCIOUS_TRANSCRIPTS", t.TempDir())
	midnight := time.Now().UTC().Truncate(24 * time.Hour)
	started, finished := midnight.Add(-time.Minute), midnight.Add(time.Minute)
	rate := priceRate{Model: "m", Version: "old", Effective: started.Format(time.DateOnly), Basis: "api", Input: 1, CacheRead: .1, Output: 5, AcceptRequested: true}
	newRate := rate
	newRate.Version, newRate.Effective, newRate.Input, newRate.CacheRead, newRate.Output = "new", midnight.Format(time.DateOnly), 10, 1, 50
	usage := &tokenUsage{Input: 1_000_000, CacheRead: 1_000_000, Output: 1_000_000}
	for _, tc := range []struct {
		name                  string
		persisted, missing    bool
		consent, usage, dated bool
		rowOnly               bool
	}{
		{name: "legacy start", consent: true, usage: true, dated: true},
		{name: "persisted call time", persisted: true, consent: true, usage: true, dated: true},
		{name: "missing attempt start", missing: true, consent: true, usage: true, dated: true},
		{name: "persisted without attempt start", persisted: true, missing: true, consent: true, usage: true, dated: true},
		{name: "no consent at start", usage: true, dated: true},
		{name: "missing usage", consent: true, dated: true},
		{name: "no rate at start", consent: true, usage: true},
		{name: "row only start", consent: true, usage: true, dated: true, rowOnly: true},
		{name: "row only no consent", usage: true, dated: true, rowOnly: true},
		{name: "row only no dated rate", consent: true, usage: true, rowOnly: true},
	} {
		for _, phase := range []string{"research", "binding", "judge"} {
			if tc.rowOnly && phase != "research" || tc.missing && phase == "research" {
				continue
			}
			t.Run(tc.name+"/"+phase, func(t *testing.T) {
				old := rate
				old.AcceptRequested = tc.consent
				book := priceBook{Schema: 1, Rates: []priceRate{newRate}}
				if tc.dated {
					book.Rates = append(book.Rates, old)
				}
				card := filepath.Join(t.TempDir(), "prices.json")
				if err := writeJSON(card, book); err != nil {
					t.Fatal(err)
				}
				t.Setenv("SUBCONSCIOUS_PRICE_CARD", card)
				call := pricedCall{Requested: "m"}
				if tc.usage {
					call.Usage = usage
				}
				ledgerStart := started
				if tc.persisted {
					call.PricedAt, ledgerStart = started, midnight
				}
				var calls any = []pricedCall{call}
				log := ""
				if tc.rowOnly {
					calls = nil
					log = `{"type":"turn.completed","usage":{}}`
				}
				rule := valueBillingRule(t, phase, calls, ledgerStart, finished, tc.missing, log)
				cost, want := rule.Research, 6.1
				if phase == "binding" {
					want = 6.35
				} else if phase == "judge" {
					cost = rule.Judging
				}
				known := tc.consent && tc.usage && tc.dated
				if (cost != nil) != known || cost != nil && !near(*cost, want) {
					t.Fatalf("%s cost = %v, want known=%v, USD=%g", phase, cost, known, want)
				}
			})
		}
	}
}

func TestRepricingRowUsageRespectsIdentityEvidence(t *testing.T) {
	t.Setenv("SUBCONSCIOUS_TRANSCRIPTS", t.TempDir())
	rate := valueBook.Rates[0]
	rate.AcceptRequested = true
	other := rate
	other.Model = "other"
	card := filepath.Join(t.TempDir(), "prices.json")
	if err := writeJSON(card, priceBook{Schema: 1, Rates: []priceRate{rate, other}}); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SUBCONSCIOUS_PRICE_CARD", card)
	at := time.Now().Add(-time.Hour)
	const reported = `{"type":"turn.completed","model":"m","usage":{"input_tokens":1,"cached_input_tokens":0,"output_tokens":0}}`
	for _, tc := range []struct {
		name, log string
		known     bool
	}{
		{"reported requested", reported, true},
		{"verified unreported", `{"type":"turn.completed","usage":{}}`, true},
		{"missing log with consent", "", true},
		{"reported other with rate", strings.Replace(reported, `"m"`, `"other"`, 1), false},
		{"unverified model", `{"model":"m"}`, false},
		{"nested conflict", reported + "\n" + `{"payload":{"model":"other"}}`, false},
		{"conflicting serving models", reported + "\n" + strings.Replace(reported, `"m"`, `"other"`, 1), false},
		{"incomplete scan", reported + "\n" + strings.Repeat("x", 256*1024), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rule := valueBillingRule(t, "research", nil, at, at.Add(time.Minute), false, tc.log)
			if (rule.Research != nil) != tc.known || rule.Research != nil && !near(*rule.Research, 6.1) {
				t.Fatalf("row-only research = %v, want known=%v, USD=6.1", rule.Research, tc.known)
			}
		})
	}
}

func TestRepricingLegacyBindingAttemptsUseJobStart(t *testing.T) {
	t.Setenv("SUBCONSCIOUS_TRANSCRIPTS", t.TempDir())
	midnight := time.Now().UTC().Truncate(24 * time.Hour)
	started, finished := midnight.Add(-time.Minute), midnight.Add(time.Minute)
	rate := priceRate{Model: "m", Version: "old", Effective: started.Format(time.DateOnly), Basis: "api", Input: 1, CacheRead: .1, Output: 5, AcceptRequested: true}
	newRate := rate
	newRate.Version, newRate.Effective, newRate.Input, newRate.CacheRead, newRate.Output = "new", midnight.Format(time.DateOnly), 10, 1, 50
	card := filepath.Join(t.TempDir(), "prices.json")
	if err := writeJSON(card, priceBook{Schema: 1, Rates: []priceRate{rate, newRate}}); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SUBCONSCIOUS_PRICE_CARD", card)
	call := pricedCall{Requested: "m", Usage: &tokenUsage{Input: 1_000_000, CacheRead: 1_000_000, Output: 1_000_000}}
	for _, tc := range []struct {
		name, log string
		known     bool
	}{
		{"missing log", "", true},
		{"shared matching log", `{"type":"turn.completed","model":"m","usage":{}}`, true},
		{"shared contrary log", `{"type":"turn.completed","model":"other","usage":{}}`, false},
	} {
		for _, count := range []int{1, 2} {
			t.Run(fmt.Sprintf("%s/%d", tc.name, count), func(t *testing.T) {
				calls := []pricedCall{call}
				want := 12.45
				if count == 2 {
					calls, want = append(calls, call), 24.65
				}
				rule := valueBillingRule(t, "binding", calls, started, finished, true, tc.log,
					map[string]any{"event": "utility_attempt_finished", "job": "job", "phase": "binding", "attempt_id": "retry", "at": finished.Unix(), "priced_calls": calls})
				if (rule.Research != nil) != tc.known || rule.Research != nil && !near(*rule.Research, want) {
					t.Fatalf("binding research = %v, want known=%v, USD=%g", rule.Research, tc.known, want)
				}
			})
		}
	}
}

func TestRepricingRejectsUnreadableLog(t *testing.T) {
	t.Setenv("SUBCONSCIOUS_TRANSCRIPTS", t.TempDir())
	rate := valueBook.Rates[0]
	rate.AcceptRequested = true
	card := filepath.Join(t.TempDir(), "prices.json")
	if err := writeJSON(card, priceBook{Schema: 1, Rates: []priceRate{rate}}); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SUBCONSCIOUS_PRICE_CARD", card)
	a := app{state: t.TempDir()}
	if err := os.MkdirAll(filepath.Join(a.state, "runs", "job", "codex.log"), 0700); err != nil {
		t.Fatal(err)
	}
	checkinRows(t, filepath.Join(a.state, "ledger.jsonl"),
		map[string]any{"event": "started", "job": "job", "agent": "mind", "at": time.Now().Add(-time.Hour).Unix()},
		map[string]any{"event": "finished", "job": "job", "model": "m", "input_tokens": 2_000_000, "cached_input_tokens": 1_000_000, "output_tokens": 1_000_000})
	rows, err := a.settleLedger()
	if err != nil {
		t.Fatal(err)
	}
	book, _ := readPrices()
	exp, err := a.readExperiment()
	if err != nil {
		t.Fatal(err)
	}
	j := newSettleIndex(settleInput{rows: rows, set: exp.clusterSettings(), book: book, state: a.state}).jobs["job"]
	if j == nil || sumCosts(j.research...).known {
		t.Fatalf("unreadable log was priced: %+v", j)
	}
}
