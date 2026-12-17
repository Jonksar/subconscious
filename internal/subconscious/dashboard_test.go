package subconscious

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	"testing"
	"time"
)

func TestDashboardHistoricalEffects(t *testing.T) {
	testAgentsDir(t)
	a := app{state: t.TempDir()}
	ledger := filepath.Join(a.state, "ledger.jsonl")
	const events = `{"event":"finished","job":"a","useful":true,"note":"original <T> && õ\u2028\u2029"}
{"event":"delivered","job":"a"}
{"event":"reviewed","job":"a","verdict":"used","evidence":"quoted","reason":"checked","at":1}
{"event":"finished","job":"b","useful":true,"note":"other"}
{"event":"delivered","job":"b"}
{"event":"reviewed","job":"b","verdict":"used","evidence":"quoted","at":1}`
	contractFile(t, ledger, events)
	h := dashboardTestHandler(t, a, "127.0.0.1", "7843")
	etag := ""
	read := func() noteEffectsSummary {
		t.Helper()
		w := dashboardHTTPRequest(h, "GET", "/data.json", "127.0.0.1:7843", etag)
		var p dashboardPayload
		if w.Code != 200 {
			t.Fatalf("expected fresh aggregates, got HTTP %d", w.Code)
		}
		if err := json.Unmarshal(w.Body.Bytes(), &p); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(w.Body.String(), "quoted") {
			t.Fatal("private quote leaked in polling data")
		}
		etag = w.Header().Get("ETag")
		return p.Effects
	}
	if p := read(); p.Assessed != 0 {
		t.Fatal(p)
	}
	file := filepath.Join(a.state, "dashboard-effects.json")
	key := sha256.Sum256([]byte(`["a","original \u003cT\u003e \u0026\u0026 õ\u2028\u2029","quoted","checked"]`))
	other := sha256.Sum256([]byte(`["b","other","quoted",""]`))
	contractFile(t, file, fmt.Sprintf(`{"%x":"rework","%x":"none"}`, key, other))
	if p := read(); p.Assessed != 2 || p.Historical != 2 || p.Signals["rework"] != 1 || p.Signals["none"] != 1 {
		t.Fatal(p)
	}
	rows, _, _ := a.dashboardLedger()
	history, err := a.loadHistoricalEffects()
	if err != nil {
		t.Fatal(err)
	}
	notes := dashboardNotes(rows, history)
	if !slices.ContainsFunc(notes, func(n dashboardNote) bool { return n.Historical && n.Effect == "rework" }) {
		t.Fatal(notes)
	}
	if got, err := os.ReadFile(ledger); err != nil || strings.TrimSpace(string(got)) != events {
		t.Fatal("dashboard changed ledger")
	}
	contractFile(t, ledger, events+`
{"event":"reviewed","job":"a","verdict":"used","evidence":"quoted","reason":"checked","at":2,"effect":"harm"}
{"event":"reviewed","job":"b","verdict":"used","evidence":"changed","at":2}`)
	if p := read(); p.Assessed != 1 || p.Historical != 0 || p.Signals["harm"] != 1 {
		t.Fatal(p)
	}
	contractFile(t, file, `{`)
	if p := read(); !p.HistoryError || p.Assessed != 1 {
		t.Fatal(p)
	}
}

func TestDashboardNoteEffects(t *testing.T) {
	testAgentsDir(t)
	a := app{state: t.TempDir()}
	contractFile(t, filepath.Join(a.state, "ledger.jsonl"), `{"event":"finished","job":"a","useful":true,"note":"õa"}
{"event":"delivered","job":"a"}
{"event":"reviewed","job":"a","at":1,"verdict":"used","effect":"harm","evidence":"old"}
{"event":"reviewed","job":"a","at":2,"verdict":"used","effect":"rework","evidence":"changed approach"}
{"event":"finished","job":"b","useful":true,"note":"b"}
{"event":"delivered","job":"b"}
{"event":"reviewed","job":"b","verdict":"used"}
{"event":"finished","job":"c","useful":true,"note":"c"}
{"event":"withheld","job":"c"}
{"event":"reviewed","job":"c","verdict":"used","effect":"harm","evidence":"not delivered"}
{"event":"finished","job":"d","useful":true,"note":"d"}
{"event":"delivered","job":"d"}
{"event":"reviewed","job":"d","verdict":"used","effect":"none","evidence":"cited"}
{"event":"delivered","job":"missing"}
{"event":"reviewed","job":"missing","verdict":"used","effect":"harm","evidence":"orphan"}`)
	p := dashboardJSON(t, a, "days=1&mind=other").Effects
	if p.Delivered != 4 || p.MissingText != 1 || p.Characters != 4 || p.Used != 4 || p.Assessed != 2 || p.Signals["rework"] != 1 || p.Signals["harm"] != 0 {
		t.Fatalf("note effects: %+v", p)
	}
	rows, _, _ := a.dashboardLedger()
	var tagged int
	for _, n := range dashboardNotes(rows, nil) {
		if n.Effect != "" {
			tagged++
			if n.Effect != "rework" || n.Evidence != "changed approach" {
				t.Fatalf("unexpected note effect: %+v", n)
			}
		}
	}
	if tagged != 1 {
		t.Fatal("expected one tagged note")
	}
}

func TestDashboardObservedCosts(t *testing.T) {
	testAgentsDir(t)
	a := app{state: t.TempDir()}
	contractFile(t, filepath.Join(a.state, "ledger.jsonl"), `{"event":"outcome_settled","kind":"system_cost","cluster":"a","status":"complete","holdout":true,"usd":100}
{"event":"outcome_settled","kind":"system_cost","cluster":"a","status":"complete","holdout":true,"usd":0}
{"event":"outcome_settled","kind":"system_cost","cluster":"b","status":"complete","holdout":false,"usd":2,"spend_usd":0.5}
{"event":"outcome_settled","kind":"system_cost","cluster":"c","status":"complete","holdout":false,"usd":8,"spend_usd":null}
{"event":"outcome_settled","kind":"system_cost","cluster":"d","status":"censored","holdout":false,"usd":60}
{"event":"outcome_settled","kind":"system_cost","cluster":"e","status":"complete","holdout":true}
{"event":"outcome_settled","kind":"system_cost","cluster":"f","status":"complete","usd":120}
{"event":"outcome_settled","kind":"system_cost","cluster":"g","status":"complete","holdout":false,"usd":4,"spend_usd":0}
{"event":"outcome_settled","kind":"rule_cost","cluster":"c","status":"complete","holdout":false,"usd":100,"operating_usd":0.75,"learning_usd":null}`)
	p := dashboardJSON(t, a, "days=1&mind=other").Progress
	if want := (observedCosts{Count: 1}); p.Off != want {
		t.Errorf("off costs = %+v, want %+v", p.Off, want)
	}
	if want := (observedCosts{Count: 3, Total: 14, Unpriced: 1, Background: 0.5, MissingMainUSD: 8}); p.On != want {
		t.Errorf("enabled costs = %+v, want %+v", p.On, want)
	}
}

func TestDashboardProgress(t *testing.T) {
	testAgentsDir(t)
	var rows []json.RawMessage
	if err := json.Unmarshal([]byte(`[
 {"event":"period_started","period":1,"settings":{"horizon_days":7}},
 {"event":"cluster_started","cluster":"a","period":1,"at":10},
 {"event":"cluster_closed","cluster":"a","reason":"collision"},
 {"event":"cluster_started","cluster":"b","period":1,"at":20},
 {"event":"outcome_settled","kind":"rule_cost","agent":"m","stimulus":"turns","cluster":"a","status":"complete"},
 {"event":"outcome_settled","kind":"rule_cost","agent":"m","stimulus":"prompt","cluster":"a","status":"missing","reason":"unknown task start"},
 {"event":"outcome_settled","kind":"system_acceptance","cluster":"a","status":"missing","reason":"acceptance unreported"},
 {"event":"outcome_settled","kind":"system_cost","cluster":"a","status":"censored"},
 {"event":"outcome_settled","kind":"rule_cost","agent":"m","stimulus":"turns","cluster":"a","status":"complete"},
 {"event":"outcome_settled","kind":"rule_acceptance","agent":"m","stimulus":"turns","cluster":"a"},
 {"event":"utility_decision","status":"complete"}]`), &rows); err != nil {
		t.Fatal(err)
	}
	progress := func(events []json.RawMessage) dashboardProgress {
		a := app{state: t.TempDir()}
		var ledger bytes.Buffer
		for _, event := range events {
			ledger.Write(event)
			ledger.WriteByte('\n')
		}
		contractFile(t, filepath.Join(a.state, "ledger.jsonl"), ledger.String())
		return dashboardJSON(t, a, "days=1&mind=other").Progress
	}
	p := progress(rows)
	if p.Started != 2 || p.Closed != 1 || p.Collisions != 1 || p.Total != 5 || p.Complete != 1 || p.Censored != 1 || p.NoStart != 1 || p.NoAcceptance != 1 || p.Other != 1 || p.FirstEnd == nil || !p.FirstEnd.Equal(time.Unix(20+7*86400, 0)) {
		t.Fatalf("progress: %+v", p)
	}
	if progress(rows[1:]).FirstEnd != nil || progress(rows[:3]).FirstEnd != nil {
		t.Fatal("invented a horizon")
	}
	const (
		period   = `{"event":"period_started","period":1,"settings":{"horizon_days":7}}`
		started  = `{"event":"cluster_started","cluster":"a","period":1,"at":1767225600}`
		eligible = `{"event":"rule_eligible","cluster":"a","period":1,"at":1767290400}`
	)
	for _, tc := range []struct {
		name   string
		ledger []string
		end    string
	}{
		{
			name: "later eligibility extends window", ledger: []string{period, started, eligible},
			end: "2026-01-08T18:00:00Z",
		},
		{
			name: "latest eligibility wins",
			ledger: []string{period, started, eligible,
				`{"event":"rule_eligible","cluster":"a","period":1,"at":1767268800}`},
			end: "2026-01-08T18:00:00Z",
		},
		{
			name: "minimum across extended open clusters",
			ledger: []string{period, started,
				`{"event":"cluster_started","cluster":"b","period":1,"at":1767268800}`, eligible},
			end: "2026-01-08T12:00:00Z",
		},
		{
			name: "eligibility uses its own period",
			ledger: []string{`{"event":"period_started","period":1,"settings":{"horizon_days":1}}`, started,
				`{"event":"period_started","period":2,"settings":{"horizon_days":2}}`,
				`{"event":"rule_eligible","cluster":"a","period":2,"at":1767290400}`},
			end: "2026-01-03T18:00:00Z",
		},
		{
			name: "admission floor survives eligibility",
			ledger: []string{`{"event":"period_started","period":1,"settings":{"horizon_days":1,"admission_hours":72}}`,
				started, eligible},
			end: "2026-01-04T00:00:00Z",
		},
		{
			name:   "default admission floor",
			ledger: []string{`{"event":"period_started","period":1,"settings":{"horizon_days":0.25}}`, started},
			end:    "2026-01-02T00:00:00Z",
		},
		{
			name:   "nonpositive admission defaults",
			ledger: []string{`{"event":"period_started","period":1,"settings":{"horizon_days":0.25,"admission_hours":-1}}`, started},
			end:    "2026-01-02T00:00:00Z",
		},
		{
			name: "closed clusters stay excluded",
			ledger: []string{period, started, `{"event":"cluster_closed","cluster":"a","reason":"collision"}`, eligible,
				`{"event":"cluster_started","cluster":"b","period":1,"at":1767312000}`},
			end: "2026-01-09T00:00:00Z",
		},
		{
			name: "unknown start stays unknown after eligibility",
			ledger: []string{period, `{"event":"cluster_started","cluster":"a","period":1}`, eligible,
				`{"event":"cluster_started","cluster":"b","period":1,"at":1767312000}`},
		},
		{
			name:   "unknown eligibility stays unknown",
			ledger: []string{period, started, `{"event":"rule_eligible","cluster":"a","period":1}`, eligible},
		},
		{
			name:   "unknown eligibility period",
			ledger: []string{period, started, `{"event":"rule_eligible","cluster":"a","period":2,"at":1767290400}`},
		},
		{
			name:   "unrepresentable eligibility end",
			ledger: []string{period, started, `{"event":"rule_eligible","cluster":"a","period":1,"at":253402214400}`},
		},
		{
			name: "unrepresentable admission end",
			ledger: []string{`{"event":"period_started","period":1,"settings":{"horizon_days":0.25,"admission_hours":72}}`,
				`{"event":"cluster_started","cluster":"a","period":1,"at":253402214400}`},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var events []json.RawMessage
			if err := json.Unmarshal([]byte("["+strings.Join(tc.ledger, ",")+"]"), &events); err != nil {
				t.Fatal(err)
			}
			got := progress(events).FirstEnd
			if tc.end == "" {
				if got != nil {
					t.Fatalf("first end = %s, want unknown", got)
				}
				return
			}
			want, err := time.Parse(time.RFC3339, tc.end)
			if err != nil {
				t.Fatal(err)
			}
			if got == nil || !got.Equal(want) {
				t.Fatalf("first end = %v, want %s", got, tc.end)
			}
		})
	}
}

func TestDashboardAppBehavior(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node unavailable: dashboard JavaScript behavior check skipped")
	}
	output, err := exec.Command(node, "--test", "dashboard_app_test.js").CombinedOutput()
	if err != nil {
		t.Fatalf("dashboard JavaScript: %v\n%s", err, output)
	}
	t.Logf("%s", output)
}

func TestDashboardKeepsFirstAttemptFinish(t *testing.T) {
	testAgentsDir(t)
	t.Setenv("SUBCONSCIOUS_PRICE_CARD", "")
	a := app{state: t.TempDir()}
	now := time.Now().Unix()
	for _, family := range []struct{ start, finish, id string }{
		{"utility_attempt_started", "utility_attempt_finished", "judge"},
		{"inventor_call_started", "inventor_call_finished", "author"},
	} {
		for i, event := range []string{family.start, family.finish, family.finish} {
			row := map[string]any{"at": now, "event": event, "attempt_id": family.id, "agent": "research"}
			if i > 0 {
				row["priced_calls"] = []pricedCall{{Model: "reported", Usage: &tokenUsage{Output: int64(i)}, USD: usdPtr(float64(i) / 4), Rate: &priceRate{Model: "reported", Basis: "api", Output: 250000}}}
			}
			checkinRows(t, filepath.Join(a.state, "ledger.jsonl"), row)
		}
	}
	data := dashboardJSON(t, a, "")
	if data.Spend.PricedUSD == nil || !near(*data.Spend.PricedUSD, .5) || data.Spend.UnpricedRuns != 0 || data.Spend.Tokens != (dashboardTokens{Output: 2, Runs: 2}) || len(data.Cost) != 0 {
		t.Fatalf("first terminal spend = %+v, cost = %+v", data.Spend, data.Cost)
	}
	other := dashboardJSON(t, a, "basis=quota_estimate")
	if other.Spend.PricedUSD != nil || other.Spend.UnpricedRuns != 2 || other.Spend.Tokens != data.Spend.Tokens {
		t.Fatalf("first terminal crossed basis: %+v", other.Spend)
	}
}

func dashboardHistoricalSpend(t *testing.T, phase, basis string, jobStart, attemptStart, finished time.Time, undatedStart bool, calls []pricedCall, log string) dashboardSpend {
	t.Helper()
	a := app{state: t.TempDir()}
	ledger := filepath.Join(a.state, "ledger.jsonl")
	if !jobStart.IsZero() {
		checkinRows(t, ledger, map[string]any{"event": "started", "job": "job", "agent": "alpha", "at": jobStart.Unix()})
	}
	row := map[string]any{"event": "finished", "job": "job", "agent": "alpha", "at": finished.Unix(), "priced_calls": calls}
	if phase == "row only" {
		delete(row, "priced_calls")
		row["model"], row["input_tokens"], row["cached_input_tokens"], row["output_tokens"] = "m", 1_000_000, 0, 0
	} else if phase != "research" {
		family := "utility_attempt"
		if phase == "inventor" {
			family = "inventor_call"
		}
		if undatedStart {
			checkinRows(t, ledger, map[string]any{"event": family + "_started", "job": "job", "agent": "alpha", "phase": phase, "attempt_id": "attempt", "at": 0})
		}
		if !attemptStart.IsZero() {
			checkinRows(t, ledger, map[string]any{"event": family + "_started", "job": "job", "agent": "alpha", "phase": phase, "attempt_id": "attempt", "at": attemptStart.Unix()})
		}
		row["event"], row["phase"], row["attempt_id"] = family+"_finished", phase, "attempt"
	}
	checkinRows(t, ledger, row)
	if log != "" {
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
	data := dashboardJSON(t, a, "days=14&basis="+basis)
	if data.PriceError != "" {
		t.Fatalf("price card: %s", data.PriceError)
	}
	return data.Spend
}

func TestDashboardHistoricalPricingUsesCallStart(t *testing.T) {
	testAgentsDir(t)
	midnight := time.Now().UTC().Truncate(24 * time.Hour)
	before, after := midnight.Add(-time.Minute), midnight.Add(time.Minute)
	old := priceRate{Model: "m", Version: "old", Effective: before.Format(time.DateOnly), Basis: "api", Input: 1, Output: 1, AcceptRequested: true}
	current := old
	current.Version, current.Effective, current.Input = "current", midnight.Format(time.DateOnly), 10
	for _, phase := range []string{"research", "row only", "binding", "judge", "inventor"} {
		for _, tc := range []struct {
			name                   string
			job, attempt, priced   time.Time
			missingRate, noConsent bool
			quota                  bool
			undated                bool
			want                   float64
			known                  bool
		}{
			{name: "crosses rate date", job: before, attempt: before, want: 1, known: true},
			{name: "persisted time wins", job: after, attempt: after, priced: before, want: 1, known: true},
			{name: "persisted without starts", priced: before, want: 1, known: true},
			{name: "quota historical start", job: before, attempt: before, quota: true, want: 1, known: true},
			{name: "missing attempt start", job: before, want: 1, known: true},
			{name: "attempt after job", job: before, attempt: after, want: 10, known: true},
			{name: "first positive attempt start", job: before, attempt: after, undated: true, want: 10, known: true},
			{name: "no start"},
			{name: "no historical rate", job: before, attempt: before, missingRate: true},
			{name: "no historical consent", job: before, attempt: before, noConsent: true},
		} {
			if phase == "row only" && !tc.priced.IsZero() || (phase == "research" || phase == "row only") && (tc.name == "attempt after job" || tc.undated) {
				continue
			}
			t.Run(phase+"/"+tc.name, func(t *testing.T) {
				historical := old
				latest, basis := current, "api"
				if tc.quota {
					basis = "quota_estimate"
					historical.Basis, latest.Basis = basis, basis
				}
				historical.AcceptRequested = !tc.noConsent
				book := priceBook{Schema: 1, Rates: []priceRate{latest}}
				if !tc.missingRate {
					book.Rates = append(book.Rates, historical)
				}
				card := filepath.Join(t.TempDir(), "prices.json")
				if err := writeJSON(card, book); err != nil {
					t.Fatal(err)
				}
				t.Setenv("SUBCONSCIOUS_PRICE_CARD", card)
				calls := []pricedCall{{Requested: "m", PricedAt: tc.priced, Usage: &tokenUsage{Input: 1_000_000}}}
				spend := dashboardHistoricalSpend(t, phase, basis, tc.job, tc.attempt, after.Add(time.Minute), tc.undated, calls, "")
				unknown := 1
				if tc.known {
					unknown = 0
				}
				if (spend.PricedUSD != nil) != tc.known || spend.PricedUSD != nil && !near(*spend.PricedUSD, tc.want) || spend.UnpricedRuns != unknown || spend.Tokens != (dashboardTokens{Uncached: 1_000_000, Runs: 1}) {
					t.Fatalf("spend = %+v, want known=%v, USD=%g", spend, tc.known, tc.want)
				}
			})
		}
	}
}

func TestDashboardHistoricalPricingRespectsRetainedIdentity(t *testing.T) {
	testAgentsDir(t)
	rate := priceRate{Model: "m", Version: "v1", Effective: "2000-01-01", Basis: "api", Input: 1, Output: 1, AcceptRequested: true}
	card := filepath.Join(t.TempDir(), "prices.json")
	if err := writeJSON(card, priceBook{Schema: 1, Rates: []priceRate{rate}}); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SUBCONSCIOUS_PRICE_CARD", card)
	start := time.Now().Add(-time.Hour)
	const clean = `{"type":"turn.completed","model":"m","usage":{}}`
	for _, phase := range []string{"research", "row only", "binding", "judge", "inventor"} {
		for _, tc := range []struct {
			name, model, identity, log string
			frozen, known              bool
		}{
			{name: "missing log", known: true},
			{name: "matching log", model: "m", identity: "reported", log: clean, known: true},
			{name: "unreported log", log: `{"type":"turn.completed","usage":{}}`, known: true},
			{name: "contrary log", model: "m", identity: "reported", log: clean + "\n" + `{"model":"other"}`},
			{name: "conflicting serving models", log: clean + "\n" + `{"type":"turn.completed","model":"other","usage":{}}`},
			{name: "incomplete scan", log: clean + "\n" + strings.Repeat("x", 256*1024)},
			{name: "stored rejection", model: "m", identity: "rejected", log: clean},
			{name: "stored different model", model: "other", log: clean},
			{name: "frozen bill", model: "m", identity: "reported", log: clean + "\n" + `{"model":"other"}`, frozen: true, known: true},
		} {
			if phase == "row only" && (tc.identity == "rejected" || tc.model == "other" || tc.frozen) {
				continue
			}
			t.Run(phase+"/"+tc.name, func(t *testing.T) {
				call := pricedCall{Requested: "m", Model: tc.model, Identity: tc.identity, Usage: &tokenUsage{Input: 1_000_000}}
				want := 1.0
				if tc.frozen {
					call.USD, call.Rate, want = usdPtr(.25), &rate, .25
				}
				known := tc.known
				if (phase == "judge" || phase == "inventor") && tc.log != "" {
					known = tc.identity != "rejected" && tc.model != "other"
				}
				spend := dashboardHistoricalSpend(t, phase, "api", start, start, start.Add(time.Minute), false, []pricedCall{call}, tc.log)
				unknown := 1
				if known {
					unknown = 0
				}
				if (spend.PricedUSD != nil) != known || spend.PricedUSD != nil && !near(*spend.PricedUSD, want) || spend.UnpricedRuns != unknown || spend.Tokens != (dashboardTokens{Uncached: 1_000_000, Runs: 1}) {
					t.Fatalf("spend = %+v, want known=%v, USD=%g", spend, known, want)
				}
			})
		}
	}
}

func TestDashboardLegacyUsageStaysUnpricedWithMatchingCard(t *testing.T) {
	testAgentsDir(t)
	a := app{state: t.TempDir()}
	card := filepath.Join(a.state, "prices.json")
	t.Setenv("SUBCONSCIOUS_PRICE_CARD", card)
	frozen := priceRate{Model: "reported", Version: "frozen", Effective: "2000-01-01", Basis: "api", Input: 2, CacheRead: 1, Output: 4}
	current := frozen
	current.Version, current.Input, current.CacheRead, current.Output = "current", 20, 10, 40
	if err := writeJSON(card, priceBook{Schema: 1, Rates: []priceRate{current}}); err != nil {
		t.Fatal(err)
	}
	now := time.Now().Unix()
	usage := tokenUsage{Input: 20, CacheRead: 5, Output: 3}
	bill := pricedCall{Model: frozen.Model, Usage: &usage, Rate: &frozen, USD: usdPtr(.000057)}
	checkinRows(t, filepath.Join(a.state, "ledger.jsonl"),
		map[string]any{"at": now, "event": "started", "job": "legacy", "agent": "alpha"},
		map[string]any{"at": now, "event": "finished", "job": "legacy", "model": current.Model, "woke": true, "input_tokens": 100, "cached_input_tokens": 25, "output_tokens": 10},
		map[string]any{"at": now, "event": "started", "job": "declined", "agent": "alpha"},
		map[string]any{"at": now, "event": "finished", "job": "declined", "model": current.Model, "woke": false, "input_tokens": 40, "cached_input_tokens": 10, "output_tokens": 5},
		map[string]any{"at": now, "event": "started", "job": "modern", "agent": "alpha"},
		map[string]any{"at": now, "event": "finished", "job": "modern", "woke": true, "priced_calls": []pricedCall{bill}},
		map[string]any{"at": now, "event": "started", "job": "unrated", "agent": "alpha"},
		map[string]any{"at": now, "event": "finished", "job": "unrated", "woke": true, "priced_calls": []pricedCall{{Model: current.Model, Usage: &usage}}},
		map[string]any{"at": now, "event": "reviewed", "job": "legacy", "verdict": "used"},
	)
	for _, family := range []string{"utility_attempt", "inventor_call"} {
		checkinRows(t, filepath.Join(a.state, "ledger.jsonl"),
			map[string]any{"at": now, "event": family + "_started", "attempt_id": family, "agent": "alpha"},
			map[string]any{"at": now, "event": family + "_finished", "attempt_id": family, "agent": "alpha", "priced_calls": []pricedCall{{Model: current.Model, Usage: &usage}}},
		)
	}
	for _, basis := range []string{"api", "quota_estimate"} {
		data := dashboardJSON(t, a, "days=1&basis="+basis)
		unknown, dollars := 6, 0.0
		if basis == "api" {
			unknown, dollars = 5, .000057
		}
		for _, spend := range []dashboardSpend{data.Spend, data.Trend[0].Spend} {
			if spend.UnpricedRuns != unknown || spend.Tokens != (dashboardTokens{Uncached: 185, Cached: 55, Output: 27, Runs: 6}) || spend.PerUsedTokens == nil || *spend.PerUsedTokens != 267 || (spend.PricedUSD != nil) != (basis == "api") || spend.PricedUSD != nil && !near(*spend.PricedUSD, dollars) || (spend.PerUsedUSD != nil) != (basis == "api") || spend.PerUsedUSD != nil && !near(*spend.PerUsedUSD, dollars) {
				t.Fatalf("%s total/day spend = %+v", basis, spend)
			}
		}
		for _, mind := range data.Minds {
			want := dashboardTokens{Uncached: 165, Cached: 50, Output: 24, Runs: 5}
			missing, priced := unknown-1, basis == "api"
			if mind.Name == "inventor" {
				want = dashboardTokens{Uncached: 20, Cached: 5, Output: 3, Runs: 1}
				missing, priced = 1, false
			}
			if mind.Spend.Tokens != want || mind.Spend.UnpricedRuns != missing || (mind.Spend.PricedUSD != nil) != priced || mind.Spend.PricedUSD != nil && !near(*mind.Spend.PricedUSD, dollars) {
				t.Fatalf("%s mind spend = %+v", basis, mind)
			}
		}
		for _, item := range data.SpendPerUsed {
			if item.Name == "alpha" && (item.Used != 1 || item.Spend.PerUsedTokens == nil || *item.Spend.PerUsedTokens != 239 || item.Spend.UnpricedRuns != unknown-1 || (item.Spend.PerUsedUSD != nil) != (basis == "api") || item.Spend.PerUsedUSD != nil && !near(*item.Spend.PerUsedUSD, dollars)) {
				t.Fatalf("%s per-used spend = %+v", basis, item)
			}
			if item.Name == "inventor" && (item.Used != 0 || item.Spend.PerUsedTokens != nil || item.Spend.PerUsedUSD != nil) {
				t.Fatalf("%s zero-used spend = %+v", basis, item)
			}
		}
		if data.Used != 1 || len(data.Cost) != 1 || (data.Cost[0].Research != nil) != (basis == "api") || data.Cost[0].Research != nil && (data.Cost[0].Research.Count != 1 || !near(data.Cost[0].Research.Median, .000057)) || data.Cost[0].Declined != nil || data.Cost[0].ResearchTokens == nil || data.Cost[0].ResearchTokens.Count != 3 || data.Cost[0].ResearchTokens.Median != 28 || data.Cost[0].DeclinedTokens == nil || data.Cost[0].DeclinedTokens.Median != 45 {
			t.Fatalf("%s quartiles and used denominator = %+v", basis, data)
		}
		var out, stderr bytes.Buffer
		if code := a.run([]string{"utility", "show", basis}, nil, &out, &stderr); code != 0 {
			t.Fatalf("utility show exit %d: %s", code, &stderr)
		}
		var report utilityReport
		if err := json.Unmarshal(out.Bytes(), &report); err != nil {
			t.Fatal(err)
		}
		if !near(report.Population.PricedUSD, dollars) || report.Population.UnknownCalls != data.Spend.UnpricedRuns || report.Population.Net != nil || !near(data.Utility.KnownNetUSD, report.Population.KnownNet) {
			t.Fatalf("%s dashboard spend %+v disagrees with utility %+v", basis, data.Spend, report.Population)
		}
	}
}

func dashboardJSON(t *testing.T, a app, query string) dashboardPayload {
	t.Helper()
	w := dashboardHTTPRequest(dashboardTestHandler(t, a, "127.0.0.1", "7843"), "GET", "/data.json?"+query, "127.0.0.1:7843", "")
	var data dashboardPayload
	if w.Code != 200 {
		t.Fatalf("GET data = %d, %s", w.Code, w.Body)
	}
	if err := json.Unmarshal(w.Body.Bytes(), &data); err != nil {
		t.Fatal(err)
	}
	return data
}

func TestDashboardPayload(t *testing.T) {
	dir := testAgentsDir(t)
	writeAgentFile(t, dir, "dashboard-child.md", "Find a fact.")
	writeAgentFile(t, dir, "retired-mind.md", "Find another fact.")
	a := app{state: t.TempDir()}
	ledger := filepath.Join(a.state, "ledger.jsonl")
	card := filepath.Join(a.state, "prices.json")
	t.Setenv("SUBCONSCIOUS_PRICE_CARD", card)
	t.Setenv("SUBCONSCIOUS_EVERY", "65")
	rate := priceRate{Model: "metered-model", Version: "rate-1", Effective: "2000-01-01", Basis: "api", Input: 2, CacheRead: 1, Output: 4}
	if err := writeJSON(card, priceBook{Schema: 1, Rates: []priceRate{rate}}); err != nil {
		t.Fatal(err)
	}
	now := time.Now().Local()
	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())
	midnight := today.AddDate(0, 0, -6)
	before, at := midnight.Add(-time.Second).Unix(), midnight.Unix()
	child := agentVersion{Agent: "dashboard-child", ID: "version-child", Child: "child", Run: "inventor-run"}
	bill := func(dollars float64) []pricedCall {
		return []pricedCall{{Model: rate.Model, Usage: &tokenUsage{Output: int64(dollars / rate.Output * 1e6)}, Rate: &rate, USD: &dollars}}
	}
	checkinRows(t, ledger,
		map[string]any{"at": before - 86400, "event": "finished", "job": "too-old", "agent": "outside"},
		map[string]any{"at": before, "event": "started", "job": "cross-midnight", "agent": "retired-mind", "stimulus": "word"},
		map[string]any{"at": at, "event": "finished", "job": "cross-midnight", "model": rate.Model, "woke": false, "input_tokens": 100000, "cached_input_tokens": 20000, "output_tokens": 10000, "interval": 75, "agent": "retired-mind"},
		map[string]any{"at": at, "event": "started", "job": "silent", "stimulus": "turns"},
		map[string]any{"at": at, "event": "finished", "job": "silent", "model": "missing-model", "input_tokens": 100, "cached_input_tokens": 0, "output_tokens": 10},
		map[string]any{"at": at, "event": "finished", "job": "missing-usage", "model": "missing-model"},
		map[string]any{"at": at, "event": "retired", "agent": "retired-mind"},
		map[string]any{"at": at, "event": "inventor_published", "cohort": "cache", "agent_version": child},
		map[string]any{"at": at, "event": "inventor_call_started", "attempt_id": "writing", "cohort": "cache"},
		map[string]any{"at": at, "event": "inventor_call_finished", "attempt_id": "writing", "cohort": "cache", "priced_calls": bill(.025)},
		map[string]any{"at": at, "event": "utility_attempt_started", "attempt_id": "judging", "job": "note-0", "agent": child.Agent, "agent_version": child},
		map[string]any{"at": at, "event": "utility_attempt_finished", "attempt_id": "judging", "job": "note-0", "agent": child.Agent, "agent_version": child, "priced_calls": bill(.05)},
	)
	causes := []string{"late", "off-topic", "already-known", "no-action", "unseen"}
	for i, cause := range append([]string{"", ""}, causes...) {
		job := fmt.Sprintf("note-%d", i)
		verdict := "ignored"
		switch i {
		case 0:
			verdict = "used"
		case 1:
			verdict = "unclear"
		}
		checkinRows(t, ledger,
			map[string]any{"at": at, "event": "started", "job": job, "agent": child.Agent, "agent_version": child, "session": "local"},
			map[string]any{"at": at, "event": "finished", "job": job, "agent": child.Agent, "agent_version": child, "useful": true, "priced_calls": bill(.10)},
			map[string]any{"at": at, "event": "delivered", "job": job},
			map[string]any{"at": at + 1, "event": "reviewed", "job": job, "agent": child.Agent, "verdict": verdict, "cause": cause},
		)
	}
	for i, mode := range []string{"paired", "estimated", "quality", "economics"} {
		e := fixtureEvidence(child.ID, mode)
		e.Session, e.ResolvedAt = "local", midnight
		switch mode {
		case "paired":
			e.Jobs = []string{"note-0"}
		case "estimated":
			e.Paired = nil
			e.Estimated = &avoidedCosts{usdPtr(.3), usdPtr(0), usdPtr(0), usdPtr(0)}
		case "quality":
			e.OutcomeCandidate = "unknown"
		case "economics":
			e.Paired = nil
		}
		checkinRows(t, ledger, map[string]any{"at": at + int64(i) + 2, "event": "utility_decision", "decision": e})
	}
	valueCalls(t, a, map[string]string{child.Agent: "explore"})

	data := dashboardJSON(t, a, "days=7")
	if data.Basis != "api" || data.Days != 7 || data.Used != 1 || data.Spend.UnpricedRuns != 3 || data.Spend.PricedUSD == nil || !near(*data.Spend.PricedUSD, .775) || data.Spend.PerUsedUSD == nil || !near(*data.Spend.PerUsedUSD, .775) {
		t.Fatalf("headline = %+v, spend = %+v", data, data.Spend)
	}
	if len(data.Trend) != 7 || data.Trend[0].Day != midnight.Format(time.DateOnly) || data.Trend[0].Runs != 10 ||
		data.Trend[0].Declined != 1 || data.Trend[0].Silent != 2 || data.Trend[0].NoteNotUsed != 6 || data.Trend[0].NoteUsed != 1 ||
		data.Trend[0].Spend.PricedUSD == nil || !near(*data.Trend[0].Spend.PricedUSD, .775) || data.Trend[0].Spend.UnpricedRuns != 3 ||
		data.Trend[1].Runs != 0 || data.Trend[1].Spend.PricedUSD != nil {
		t.Fatalf("trend = %+v", data.Trend)
	}
	if len(data.Minds) != 4 || data.Minds[0].Name != child.Agent || data.Minds[1].Name != "inventor" || data.Minds[2].Name != "retired-mind" || data.Minds[3].Name != "research" {
		t.Fatalf("mind ordering = %+v", data.Minds)
	}
	mind, inventor, retired, legacy := data.Minds[0], data.Minds[1], data.Minds[2], data.Minds[3]
	if mind.Status != "configured" || mind.Group != 0 || mind.Prompt != 7 || mind.Notes != 7 || mind.Delivered != 7 || mind.Used != 1 || mind.Ignored != 5 || mind.Unclear != 1 ||
		mind.UsedRate == nil || !near(*mind.UsedRate, 20) || mind.Spend.PricedUSD == nil || !near(*mind.Spend.PricedUSD, .75) ||
		inventor.Status != "protected" || retired.Status != "retired" || retired.Group != 1 || retired.Declined != 1 || retired.Word != 0 || retired.Interval != 65 || retired.Spend.PricedUSD != nil || retired.Spend.UnpricedRuns != 1 ||
		legacy.Group != 2 || legacy.Turns != 1 || legacy.Spend.UnpricedRuns != 2 || legacy.Spend.PricedUSD != nil {
		t.Fatalf("minds = %+v", data.Minds)
	}

	gotCauses := map[string]int{}
	for _, cause := range data.Causes {
		gotCauses[cause.Name] = cause.Count
	}
	for _, cause := range causes {
		if gotCauses[cause] != 1 {
			t.Fatalf("causes = %v", gotCauses)
		}
	}
	u := data.Utility
	if u.Eligible != 4 || u.Paired != 1 || u.Estimated != 1 || u.UnknownQuality != 1 || u.UnknownEconomics != 1 || u.Scored != 2 ||
		u.NetUSD != nil || u.Per100USD != nil || len(u.Versions) != 1 || u.Versions[0].ID != child.ID || u.Versions[0].Scored != 2 ||
		!u.Inventor.Protected || u.Inventor.Children != 1 || !near(u.Inventor.OwnUSD, .025) || !near(u.Inventor.KnownNetUSD, u.KnownNetUSD) {
		t.Fatalf("utility = %+v", u)
	}

	if data.LedgerRows != 44 || data.UnreadableLines != 0 || data.LatestEvent == nil || data.LatestEvent.Unix() != at+5 || data.StateDir != a.state || data.PriceCard != card {
		t.Fatalf("footer = %+v", data)
	}
	day := dashboardJSON(t, a, "days=1")
	if day.Used != 0 || day.Spend.PricedUSD != nil || len(day.Minds) != 0 || len(day.Trend) != 1 || day.Trend[0].Runs != 0 || day.Utility.Scored != 0 {
		t.Fatalf("today = %+v", day)
	}
	quota := dashboardJSON(t, a, "days=7&basis=quota_estimate")
	if quota.Spend.PricedUSD != nil || quota.Spend.UnpricedRuns != 12 || quota.MissingRateModel != rate.Model || quota.Utility.Scored != 0 {
		t.Fatalf("quota = %+v", quota)
	}
}

func TestDashboardShowsNetAndKeptZeroSpendWithCompleteEvidence(t *testing.T) {
	testAgentsDir(t)
	t.Setenv("SUBCONSCIOUS_PRICE_CARD", "")
	a := app{state: t.TempDir()}
	ledger := filepath.Join(a.state, "ledger.jsonl")
	now := time.Now().Add(-time.Hour)
	at := now.Unix()
	v := agentVersion{Agent: "history", ID: "version-history"}
	e := fixtureEvidence(v.ID, "priced")
	e.ResolvedAt = now
	e.Jobs = []string{"research"}
	checkinRows(t, ledger,
		map[string]any{"at": at, "event": "started", "job": "research", "agent": v.Agent, "agent_version": v, "session": e.Session},
		map[string]any{"at": at, "event": "finished", "job": "research", "agent": v.Agent, "useful": true, "priced_calls": []pricedCall{
			{Model: "known", Usage: &tokenUsage{}, USD: usdPtr(0), Rate: &priceRate{Basis: "api"}},
		}},
		map[string]any{"at": at, "event": "reviewed", "job": "research", "agent": v.Agent, "verdict": "used"},
		map[string]any{"at": at, "event": "utility_decision", "decision": e},
	)
	data := dashboardJSON(t, a, "days=7")
	if data.Spend.PricedUSD == nil || *data.Spend.PricedUSD != 0 || data.Spend.UnpricedRuns != 0 || data.Spend.PerUsedUSD == nil || *data.Spend.PerUsedUSD != 0 {
		t.Fatalf("explicit zero spend = %+v", data.Spend)
	}
	u := data.Utility
	if u.Scored != 1 || u.Eligible != 1 || u.NetUSD == nil || *u.NetUSD != .5 || u.Per100USD == nil || *u.Per100USD != 50 ||
		len(u.Versions) != 1 || u.Versions[0].NetUSD == nil || *u.Versions[0].NetUSD != .5 {
		t.Fatalf("complete utility = %+v", u)
	}
}

func TestDashboardAnalyticsFromLedger(t *testing.T) {
	testAgentsDir(t)
	t.Setenv("SUBCONSCIOUS_PRICE_CARD", "")
	a := app{state: t.TempDir()}
	ledger := filepath.Join(a.state, "ledger.jsonl")
	now := time.Date(2026, 12, 2, 20, 0, 0, 0, time.Local)
	at := time.Date(2026, 11, 30, 13, 0, 0, 0, time.Local).Unix() // Monday
	for i, lag := range []int{9, 10, 30, 60, 120, 300, 1801, -1, -2, -2, -2, -3} {
		job, name, cwd, stimulus := fmt.Sprint(i), "alpha", "/src/one", "word"
		if i >= 8 {
			name, cwd, stimulus = "beta", "/src/two/", "turns"
		}
		if i == 7 {
			stimulus = "prompt"
		}
		finished := at + int64(i) + 1
		checkinRows(t, ledger,
			map[string]any{"at": at, "event": "started", "job": job, "agent": name, "cwd": cwd, "stimulus": stimulus, "word": "cache"},
			map[string]any{"at": finished, "event": "finished", "job": job, "agent": name, "woke": lag != -2, "useful": lag >= -1,
				"interval": 50 + 10*i, "priced_calls": []pricedCall{{Model: "known", Usage: &tokenUsage{}, USD: usdPtr(float64(i+1) / 100), Rate: &priceRate{Basis: "api"}}}},
		)
		switch {
		case lag >= 0:
			verdict, cause := "used", ""
			if i != 0 {
				verdict, cause = "ignored", "off-topic"
			}
			checkinRows(t, ledger,
				map[string]any{"at": finished + int64(lag), "event": "delivered", "job": job},
				map[string]any{"at": finished + int64(lag) + 1, "event": "reviewed", "job": job, "agent": name, "verdict": verdict, "cause": cause},
			)
		case lag == -1:
			checkinRows(t, ledger, map[string]any{"at": finished + 300, "event": "expired", "job": job, "agent": name})
		}
	}
	data, err := a.dashboardData(dashboardFilter{Basis: "api", Days: 7}, now, a.cachedEstimate())
	if err != nil {
		t.Fatal(err)
	}
	payload, err := json.Marshal(data)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(payload, &fields); err != nil {
		t.Fatal(err)
	}
	if _, present := fields["probation"]; present || data.Takeaways["probation"] != "" {
		t.Fatalf("obsolete selection policy remains in dashboard: %s", payload)
	}
	for i, count := range []int{12, 9, 8, 7, 7, 1} {
		if data.Funnel[i].Count != count {
			t.Fatalf("funnel = %+v", data.Funnel)
		}
	}
	if data.Funnel[1].Share == nil || *data.Funnel[1].Share != 75 {
		t.Fatalf("funnel step share = %+v", data.Funnel[1])
	}
	// The series starts at the fifth settled verdict: earlier points swing too much to read.
	if len(data.UsedRate) != 1 || len(data.UsedRate[0].Points) != 3 || data.UsedRate[0].Points[0].Settled != usedRateMinSettled ||
		!near(data.UsedRate[0].Points[0].Value, 20) || !near(data.UsedRate[0].Points[2].Value, 100.0/7) {
		t.Fatalf("used rate = %+v", data.UsedRate)
	}
	for i, bucket := range data.Lag {
		if bucket.Used+bucket.NotUsed != 1 || (bucket.Used == 1) != (i == 0) {
			t.Fatalf("lag = %+v", data.Lag)
		}
	}
	if len(data.Lag) != 8 || data.Lag[7].Name != "Expired undelivered" {
		t.Fatalf("lag = %+v", data.Lag)
	}
	if len(data.Words) != 1 || data.Words[0] != (dashboardWord{"cache", 7, 1, 6, 0}) ||
		data.Stimuli[0].Notes != 1 || data.Stimuli[1].Used != 1 || data.Stimuli[2].Wakes != 4 {
		t.Fatalf("stimuli = %+v, words = %+v", data.Stimuli, data.Words)
	}
	if len(data.Heatmap) != 168 || data.Heatmap[13].Count != 12 || data.Heatmap[13].Level != 5 {
		t.Fatalf("Monday 13:00 = %+v", data.Heatmap[13])
	}

	if len(data.Projects) != 2 || data.Projects[0].Name != "one" || data.Projects[0].NoteUsed != 1 ||
		data.Projects[1].Name != "two" || data.Projects[1].Declined != 3 || data.Projects[1].Silent != 1 {
		t.Fatalf("projects = %+v", data.Projects)
	}
	even, odd := data.Cost[0].Research, data.Cost[1].Declined
	if even == nil || odd == nil || even.Count != 8 || odd.Count != 3 ||
		!near(even.Q1, .0275) || !near(even.Median, .045) || !near(even.Q3, .0625) ||
		!near(odd.Q1, .095) || !near(odd.Median, .10) || !near(odd.Q3, .105) {
		t.Fatalf("quartiles = %+v / %+v", even, odd)
	}
	if len(data.CauseGroups) != 2 || data.CauseGroups[1].Count != 6 {
		t.Fatalf("causes = %+v", data.CauseGroups)
	}
	if data.Takeaways["funnel"] == "" || data.Takeaways["lag"] != "" {
		t.Fatalf("takeaways = %+v", data.Takeaways)
	}
	for _, filter := range []dashboardFilter{
		{Basis: "api", Days: 7, Mind: "beta"}, {Basis: "api", Days: 7, Project: "two"},
	} {
		slice, err := a.dashboardData(filter, now, a.cachedEstimate())
		if err != nil || len(slice.Minds) != 1 || slice.Minds[0].Name != "beta" || slice.Funnel[0].Count != 4 ||
			len(slice.Takeaways) != 0 || len(slice.MindOptions) != 2 || len(slice.ProjectOptions) != 2 {
			t.Fatalf("selection = %+v, %v", slice, err)
		}
		spend := slice.SpendPerUsed[0]
		if spend.Used != 0 || spend.Spend.PerUsedUSD != nil || spend.Spend.PricedUSD == nil || !near(*spend.Spend.PricedUSD, .42) || spend.Color != data.SpendPerUsed[1].Color {
			t.Fatalf("zero-use spend = %+v", spend)
		}
	}
}

func TestDashboardKeepsSubMindColorsAcrossFiltersAndFoldsTail(t *testing.T) {
	testAgentsDir(t)
	t.Setenv("SUBCONSCIOUS_PRICE_CARD", "")
	t.Setenv("SUBCONSCIOUS_EVERY", "50")
	a := app{state: t.TempDir()}
	ledger := filepath.Join(a.state, "ledger.jsonl")
	now := time.Now().Unix()
	for i := range 10 {
		name := fmt.Sprintf("mind-%d", i)
		project := "/src/even"
		if i%2 == 1 {
			project = "/src/odd"
		}
		// Five settled verdicts each, so every sub-mind has a used-rate series to colour.
		for n := range usedRateMinSettled {
			job := fmt.Sprintf("%s-%d", name, n)
			checkinRows(t, ledger,
				map[string]any{"at": now, "event": "started", "agent": name, "job": job, "cwd": project},
				map[string]any{"at": now, "event": "finished", "agent": name, "job": job, "interval": 50},
				map[string]any{"at": now, "event": "reviewed", "agent": name, "job": job, "verdict": "used"},
			)
		}
	}
	full := dashboardJSON(t, a, "days=1")
	// "Other" folds three sub-minds: 15 verdicts, plotted from the fifth.
	if len(full.Minds) != 10 || len(full.UsedRate) != 8 ||
		full.UsedRate[0].Name != "Other" || full.UsedRate[0].Color != -1 || len(full.UsedRate[0].Points) != 11 {
		t.Fatalf("folded verdict series = %+v", full.UsedRate)
	}
	for _, query := range []string{"days=1&mind=mind-5", "days=1&project=odd"} {
		selected := dashboardJSON(t, a, query)
		mind := slices.IndexFunc(selected.UsedRate, func(s dashboardSeries) bool { return s.Name == "mind-5" })
		if mind < 0 || selected.UsedRate[mind].Color != 5 {
			t.Fatalf("%s changed the color for mind-5: %+v", query, selected.UsedRate)
		}
	}
	selected := dashboardJSON(t, a, "days=1&mind=mind-9")
	if len(selected.UsedRate) != 1 || selected.UsedRate[0].Name != "mind-9" || selected.UsedRate[0].Color != -1 {
		t.Fatalf("filtered mind retains the Other color: %+v", selected.UsedRate)
	}
}

// With no price card, every cost figure falls back to tokens: nothing is priced,
// nothing is counted as zero dollars, and runs without usage stay out of the totals.
func TestDashboardFallsBackToTokensWithoutPriceCard(t *testing.T) {
	testAgentsDir(t)
	t.Setenv("SUBCONSCIOUS_PRICE_CARD", "")
	a := app{state: t.TempDir()}
	ledger := filepath.Join(a.state, "ledger.jsonl")
	now := time.Now().Unix()
	run := func(job string, woke bool, usage map[string]any) {
		finished := map[string]any{"at": now, "event": "finished", "agent": "alpha", "job": job, "model": "gpt-6-luna", "woke": woke}
		for key, value := range usage {
			finished[key] = value
		}
		checkinRows(t, ledger,
			map[string]any{"at": now, "event": "started", "agent": "alpha", "job": job, "cwd": "/src/app/.claude/worktrees/fix-1"},
			finished,
		)
	}
	// Researched: 100k input of which 60k cached, 1k output. Declined: 20k, 15k cached, 100 output.
	run("researched", true, map[string]any{"input_tokens": 100000, "cached_input_tokens": 60000, "output_tokens": 1000})
	run("declined", false, map[string]any{"input_tokens": 20000, "cached_input_tokens": 15000, "output_tokens": 100})
	run("no-usage", true, nil)
	checkinRows(t, ledger,
		map[string]any{"at": now, "event": "delivered", "agent": "alpha", "job": "researched"},
		map[string]any{"at": now, "event": "reviewed", "agent": "alpha", "job": "researched", "verdict": "used"},
	)

	data := dashboardJSON(t, a, "days=1")
	spend := data.Spend
	if spend.PricedUSD != nil || spend.PerUsedUSD != nil || spend.UnpricedRuns != 3 {
		t.Fatalf("unpriced runs must not be priced: %+v", spend)
	}
	want := dashboardTokens{Uncached: 45000, Cached: 75000, Output: 1100, Runs: 2}
	if spend.Tokens != want || spend.PerUsedTokens == nil || *spend.PerUsedTokens != want.total() {
		t.Fatalf("tokens = %+v, per used = %v", spend.Tokens, spend.PerUsedTokens)
	}
	if day := data.Trend[0].Spend; day.Tokens != want {
		t.Fatalf("day tokens = %+v", day.Tokens)
	}
	if len(data.Cost) != 1 || data.Cost[0].Research != nil || data.Cost[0].ResearchTokens == nil ||
		data.Cost[0].ResearchTokens.Count != 1 || data.Cost[0].ResearchTokens.Median != 101000 ||
		data.Cost[0].DeclinedTokens == nil || data.Cost[0].DeclinedTokens.Median != 20100 {
		t.Fatalf("token quartiles = %+v", data.Cost)
	}
	if len(data.SpendPerUsed) != 1 || data.SpendPerUsed[0].Spend.Tokens != want || data.SpendPerUsed[0].Spend.PerUsedTokens == nil {
		t.Fatalf("per sub-mind tokens = %+v", data.SpendPerUsed)
	}
	// A session in <repo>/.claude/worktrees/<name> is reported under <repo>.
	if !slices.Contains(data.ProjectOptions, "app") || slices.Contains(data.ProjectOptions, "fix-1") {
		t.Fatalf("projects = %v", data.ProjectOptions)
	}
}

func TestDashboardExcludesFailedLaunchFromWakesAndSpend(t *testing.T) {
	testAgentsDir(t)
	t.Setenv("SUBCONSCIOUS_PRICE_CARD", "")
	a := app{state: t.TempDir()}
	now := time.Now().Unix()
	checkinRows(t, filepath.Join(a.state, "ledger.jsonl"),
		map[string]any{"event": "started", "job": "failed", "agent": "alpha", "stimulus": "prompt", "at": now},
		map[string]any{"event": "finished", "job": "failed", "agent": "alpha", "cause": "launch_failed", "woke": false,
			"input_tokens": 0, "cached_input_tokens": 0, "output_tokens": 0, "at": now})
	data := dashboardJSON(t, a, "")
	if data.Funnel[0].Count != 0 || data.Spend.UnpricedRuns != 0 || data.Spend.Tokens.Runs != 0 {
		t.Fatalf("failed launch counted as research: funnel %+v, spend %+v", data.Funnel, data.Spend)
	}
	for _, mind := range data.Minds {
		if mind.Prompt != 0 || mind.Declined != 0 {
			t.Fatalf("failed launch counted as a wake or decline: %+v", mind)
		}
	}
	for _, day := range data.Trend {
		if day.Runs != 0 {
			t.Fatalf("failed launch counted as run: %+v", day)
		}
	}
}
