package subconscious

import (
	"bytes"
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestUnfinishedAttemptCLIVisibilityKeepsUnknownCostAndReservation(t *testing.T) {
	a, c := fixtureInventor(t)
	version := agentVersion{Agent: "cache", ID: "cache-version"}
	ledger := filepath.Join(a.state, "ledger.jsonl")
	checkinRows(t, ledger,
		map[string]any{"event": "utility_attempt_started", "attempt_id": "utility-pending", "agent": version.Agent, "agent_version": version},
		map[string]any{"event": "inventor_call_started", "attempt_id": "inventor-pending", "at": time.Now().Add(-time.Hour).Unix(),
			"cohort": "cache", "reserved_usd": c.CallCap, "billing_basis": "api"},
	)
	before := workerRead(t, ledger)
	for _, finished := range []bool{false, true} {
		if finished {
			calls := []pricedCall{{Model: c.Model, Usage: &tokenUsage{Input: 10000}, USD: usdPtr(.01),
				Rate: &priceRate{Model: c.Model, Version: "observed-v1", Effective: "2025-01-01", Basis: "api", Input: 1, Output: 1}}}
			checkinRows(t, ledger,
				map[string]any{"event": "utility_attempt_finished", "attempt_id": "utility-pending", "agent": version.Agent, "agent_version": version, "priced_calls": calls},
				map[string]any{"event": "inventor_call_finished", "attempt_id": "inventor-pending", "cohort": "cache", "billing_basis": "api", "priced_calls": calls},
			)
		}
		var out, stderr bytes.Buffer
		if code := a.run([]string{"utility", "show"}, nil, &out, &stderr); code != 0 {
			t.Fatalf("utility exited %d: %s", code, &stderr)
		}
		var report utilityReport
		if err := json.Unmarshal(out.Bytes(), &report); err != nil {
			t.Fatal(err)
		}
		out.Reset()
		if code := a.run([]string{"inventor", "status"}, nil, &out, &stderr); code != 0 {
			t.Fatalf("inventor exited %d: %s", code, &stderr)
		}
		var status struct {
			Status     string   `json:"status"`
			Spent      float64  `json:"reserved_or_spent_usd"`
			Unresolved []string `json:"unresolved_attempts"`
		}
		if err := json.Unmarshal(out.Bytes(), &status); err != nil {
			t.Fatal(err)
		}
		if !finished {
			if len(report.Unresolved) != 2 || report.Unresolved[0] != "inventor-pending" || report.Unresolved[1] != "utility-pending" ||
				report.Population.UnknownCalls != 2 || report.Population.Net != nil || report.Inventor.UnknownOwnCalls != 1 ||
				status.Status != "paused_unresolved_cost" || !near(status.Spent, c.CallCap) || len(status.Unresolved) != 1 || status.Unresolved[0] != "inventor-pending" {
				t.Fatalf("unfinished cost or reservation lost: utility %+v, status %+v", report, status)
			}
			if workerRead(t, ledger) != before {
				t.Fatal("read-only visibility changed the ledger")
			}
		} else if len(report.Unresolved) != 0 || report.Population.UnknownCalls != 0 || !near(report.Population.PricedUSD, .02) ||
			status.Status != "ready" || !near(status.Spent, .01) || len(status.Unresolved) != 0 {
			t.Fatalf("normal finishes not reflected: utility %+v, status %+v", report, status)
		}
	}
}

func TestPriceSeparatesCacheAndLeavesUnknownUnpriced(t *testing.T) {
	card := priceRate{Model: "example", Version: "v1", Effective: "2026-01-01", Basis: "api", Input: 2, CacheRead: 1, CacheWrite: 3, Output: 4}
	tokens := tokenUsage{Input: 100, CacheRead: 50, CacheWrite: 20, Output: 30}
	bill := priceCall(card.Model, &tokens, &card)
	if bill.USD == nil || math.Abs(*bill.USD-0.00043) > 1e-12 {
		t.Fatalf("bill = %#v", bill)
	}
	if priceCall(card.Model, nil, &card).USD != nil || priceCall("other", &tokens, &card).USD != nil {
		t.Fatal("missing usage or exact model price was priced")
	}
}

func near(a, b float64) bool { return math.Abs(a-b) < 1e-10 }

func TestUtilityAttributionAndCoverage(t *testing.T) {
	good := agentVersion{Agent: "good", ID: "version-good", Child: "child-good", Run: "run"}
	bad := agentVersion{Agent: "bad", ID: "version-bad", Child: "child-bad", Run: "run"}
	usd := func(amount float64) []pricedCall {
		return []pricedCall{{USD: &amount, Rate: &priceRate{Basis: "api"}}}
	}
	a, b := fixtureEvidence(good.ID, "good"), fixtureEvidence(bad.ID, "bad")
	a.Paired = &pairedCosts{usdPtr(1), usdPtr(.20)}
	a.Jobs = []string{"good-job"}
	b.Paired = nil
	b.Estimated = &avoidedCosts{usdPtr(.20), usdPtr(0), usdPtr(.10), usdPtr(.15)}
	b.Jobs = []string{"bad-job"}
	duplicate := a
	duplicate.Decision = "duplicate"
	duplicate.Control = "alternate-control"
	rows := []ledgerRow{
		{Event: "inventor_published", Cohort: "cache", Version: &good},
		{Event: "inventor_published", Cohort: "cache", Version: &bad},
		{Event: "inventor_call_started", Attempt: "run/writing", Reserve: .10, Cohort: "cache"},
		{Event: "inventor_call_finished", Attempt: "run/writing", Calls: usd(.10), Cohort: "cache"},
		{Event: "started", Job: "good-job", Session: a.Session, Version: &good},
		{Event: "finished", Job: "good-job", Version: &good, Calls: usd(.07)},
		{Event: "utility_attempt_started", Attempt: "judge", Job: "good-job", Version: &good},
		{Event: "utility_attempt_finished", Attempt: "judge", Job: "good-job", Version: &good, Calls: usd(.03)},
		{Event: "started", Job: "bad-job", Session: b.Session, Version: &bad},
		{Event: "finished", Job: "bad-job", Version: &bad, Calls: usd(.15)},
		{Event: "retired", Agent: "bad"},
		{Event: "utility_decision", Decision: &a},
		{Event: "utility_decision", Decision: &duplicate},
		{Event: "utility_decision", Decision: &b},
	}
	report := measureUtility(rows, "api")
	if len(report.Decisions) != 2 || !near(*report.Versions[good.ID].Net, .70) ||
		!near(*report.Versions[bad.ID].Net, -.20) || !near(*report.Inventor.Net, .40) ||
		!near(*report.Population.Net, .40) || !near(report.Cohorts["cache"].EstimatedHarm, .15) {
		t.Fatalf("wrong attribution: %+v, decisions=%+v", report, report.Decisions)
	}
	rows = append(rows, ledgerRow{Event: "started", Job: "other-wake", Version: &bad}, ledgerRow{Event: "finished", Job: "other-wake", Version: &bad})
	report = measureUtility(rows, "api")
	if report.Inventor.Net != nil || report.Versions[bad.ID].UnknownCalls != 1 || !near(report.Inventor.KnownNet, .40) {
		t.Fatalf("missing usage disappeared: %+v", report.Inventor)
	}
}

func TestUptakeAndReducedCorrectnessDoNotEarnCredit(t *testing.T) {
	v := agentVersion{Agent: "ordinary", ID: "version-ordinary"}
	e := fixtureEvidence(v.ID, "reduced-correctness")
	e.OutcomeCandidate = "failed"
	rows := []ledgerRow{
		{Event: "started", Job: "job", Version: &v},
		{Event: "finished", Job: "job", Version: &v, Calls: []pricedCall{{USD: usdPtr(.1), Rate: &priceRate{Basis: "api"}}}},
		{Event: "reviewed", Job: "job", Version: &v, Verdict: "used"},
		{Event: "utility_decision", Decision: &e},
	}
	report := measureUtility(rows, "api")
	if report.Population.KnownNet != -.1 || report.Population.Net != nil || report.Population.UnknownQuality != 1 || report.Population.Paired != 0 {
		t.Fatalf("unverified correctness received credit: %+v", report.Population)
	}
}

func TestCodexCostRequiresReportedModelAndDisjointUsage(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "codex.log")
	const entry = `{"type":"turn.completed","usage":{"input_tokens":210,"cached_input_tokens":50,"output_tokens":10,"reasoning_output_tokens":8}}`
	file := func(text string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
	}
	card := priceRate{Model: "requested", Version: "v1", Effective: "2025-01-01", Basis: "quota_estimate", Input: 2, CacheRead: 1, Output: 4}
	book := priceBook{Schema: 1, Rates: []priceRate{card}}
	file(entry)
	if bill := codexBill(path, "requested", lastUsage(path), book, time.Now()); bill.USD != nil || bill.Usage.Input != 160 {
		t.Fatalf("requested model treated as observed: %+v", bill)
	}
	file(strings.Replace(entry, `"usage":`, `"model":"requested","usage":`, 1))
	bill := codexBill(path, "requested", lastUsage(path), book, time.Now())
	if bill.USD == nil || !near(*bill.USD, .00041) || bill.Rate.Basis != "quota_estimate" {
		t.Fatalf("wrong quota estimate or double-counted reasoning: %+v", bill)
	}
	file("OpenAI Codex v1\nmodel: requested\n--------\n" + strings.Repeat("x", 256*1024) + "\n" +
		strings.Replace(entry, `"usage":`, `"model":"other","usage":`, 1))
	bill = codexBill(path, "requested", lastUsage(path), book, time.Now())
	if bill.USD != nil || bill.Rate != nil || bill.Model != "" {
		t.Errorf("incomplete model scan was priced: %+v", bill)
	}
	if bill.Usage == nil || *bill.Usage != (tokenUsage{Input: 160, CacheRead: 50, Output: 10}) {
		t.Errorf("incomplete model scan lost parsed usage: %+v", bill)
	}
}

func TestPairedTotalsDoNotChargeIncludedIncumbentSpendTwice(t *testing.T) {
	incumbent := agentVersion{Agent: "incumbent", ID: "version-incumbent"}
	candidate := agentVersion{Agent: "child", ID: "version-child", Child: "child", Run: "run"}
	e := fixtureEvidence(candidate.ID, "matched")
	e.Jobs = []string{"candidate-job"}
	e.IncludedJobs = []string{"incumbent-job"}
	bill := func(amount float64) []pricedCall { return []pricedCall{{USD: &amount, Rate: &priceRate{Basis: "api"}}} }
	rows := []ledgerRow{
		{Event: "inventor_published", Cohort: "cache", Version: &candidate},
		{Event: "started", Job: "candidate-job", Session: e.Session, Version: &candidate},
		{Event: "finished", Job: "candidate-job", Version: &candidate, Calls: bill(.05)},
		{Event: "started", Job: "incumbent-job", Session: e.Session, Version: &incumbent},
		{Event: "finished", Job: "incumbent-job", Version: &incumbent, Calls: bill(.10)},
		{Event: "utility_decision", Decision: &e},
	}
	for _, state := range []string{"known", "unfinished", "missing-usage"} {
		t.Run(state, func(t *testing.T) {
			current := append([]ledgerRow(nil), rows...)
			switch state {
			case "unfinished":
				current = append(current[:4], current[5:]...)
			case "missing-usage":
				current[4].Calls = nil
			}
			report := measureUtility(current, "api")
			if len(report.Decisions) != 1 {
				t.Fatalf("decisions = %+v", report.Decisions)
			}
			for _, result := range []struct {
				name string
				net  *float64
			}{
				{"decision", report.Decisions[0].Net},
				{"candidate", report.Versions[candidate.ID].Net},
				{"inventor", report.Inventor.Net},
				{"cohort", report.Cohorts[e.Cohort].Net},
				{"population", report.Population.Net},
			} {
				if state == "known" {
					if result.net == nil || !near(*result.net, .45) {
						t.Errorf("%s net = %v, want 0.45", result.name, result.net)
					}
				} else if result.net != nil {
					t.Errorf("%s net = %g, want unknown", result.name, *result.net)
				}
			}
			if state == "known" && (!near(report.Population.PricedUSD, .15) || !near(report.Population.IncludedUSD, .10)) {
				t.Fatalf("included spend double counted: %+v", report.Population)
			}
		})
	}
}

func TestCodexRequestedIdentityNeedsCardOptIn(t *testing.T) {
	path := filepath.Join(t.TempDir(), "codex.log")
	write := func(text string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
	}
	// Codex's JSON log names no model; this one reports 1,000 input tokens of
	// which 600 were cache reads and 100 cache writes.
	const unreported = `{"type":"thread.started"}` + "\n" +
		`{"type":"turn.completed","usage":{"input_tokens":1000,"cached_input_tokens":600,"cache_write_input_tokens":100,"output_tokens":50}}`
	rate := priceRate{Model: "luna", Version: "v1", Effective: "2025-01-01", Basis: "api", Input: 0.10, CacheRead: 0.01, CacheWrite: 0.125, Output: 0.50}
	strict := priceBook{Schema: 1, Rates: []priceRate{rate}}
	rate.AcceptRequested = true
	opted := priceBook{Schema: 1, Rates: []priceRate{rate}}

	write(unreported)
	if bill := codexBill(path, "luna", lastUsage(path), strict, time.Now()); bill.USD != nil || bill.Identity != "unreported" {
		t.Fatalf("priced without the card's opt-in: %+v", bill)
	}
	bill := codexBill(path, "luna", lastUsage(path), opted, time.Now())
	want := (300*0.10 + 600*0.01 + 100*0.125 + 50*0.50) / 1e6
	if bill.USD == nil || !near(*bill.USD, want) || bill.Identity != "requested" || bill.Model != "luna" ||
		*bill.Usage != (tokenUsage{Input: 300, CacheRead: 600, CacheWrite: 100, Output: 50}) {
		t.Fatalf("opted-in bill = %+v, want $%g as requested", bill, want)
	}
	write(strings.Replace(unreported, `"usage":`, `"model":"other","usage":`, 1))
	if bill := codexBill(path, "luna", lastUsage(path), opted, time.Now()); bill.USD != nil || bill.Identity != "rejected" {
		t.Fatalf("a reported different model was overridden: %+v", bill)
	}
	write(strings.Replace(unreported, `"cache_write_input_tokens":100`, `"cache_write_input_tokens":500`, 1))
	if bill := codexBill(path, "luna", lastUsage(path), opted, time.Now()); bill.Usage != nil || bill.USD != nil {
		t.Fatalf("cache writes above uncached input were accepted: %+v", bill)
	}
}

func TestResearchCLIPricingRespectsAllNamedModels(t *testing.T) {
	workerEnv(t)
	t.Setenv("SUBCONSCIOUS_MODEL", "luna")
	t.Setenv("SUBCONSCIOUS_CODEX_BIN", workerScript(t, `while [ "$1" != "-o" ]; do shift; done
cat >/dev/null
cat "$PRICING_LOG_FILE"
printf '%s' '{"repeats":false,"useful":false,"sources":[]}' > "$2"`))
	const usage = `"usage":{"input_tokens":1000,"cached_input_tokens":600,"cache_write_input_tokens":100,"output_tokens":50}`
	const completed = `{"type":"turn.completed",` + usage + `}`
	const same = `{"type":"turn.completed","model":"luna",` + usage + `}`
	const other = `{"type":"turn.completed","model":"other",` + usage + `}`
	for _, tc := range []struct {
		name, log, observed string
		strict, opted       bool
		fallback            bool
	}{
		{"unreported", completed, "", false, true, true},
		{"large tool result", `{"type":"item.completed","item":{"text":"` + strings.Repeat("a", 300*1024) + `"}}` + "\n" + same, "luna", true, true, false},
		{"large nested conflict", `{"type":"item.completed","item":{"text":"` + strings.Repeat("a", 300*1024) + `","model":"other"}}` + "\n" + same, "luna", true, false, false},
		{"reported requested", same, "luna", true, true, false},
		{"reported other with rate", other, "other", true, false, false},
		{"failed requested", strings.Replace(same, "turn.completed", "turn.failed", 1), "luna", true, true, false},
		{"failed other with rate", strings.Replace(other, "turn.completed", "turn.failed", 1), "other", true, false, false},
		{"header requested", "OpenAI Codex v1\nmodel: luna\n--------\n" + completed, "luna", true, true, false},
		{"header other with rate", "OpenAI Codex v1\nmodel: other\n--------\n" + completed, "other", true, false, false},
		{"started requested", `{"type":"turn.started","model":"luna"}` + "\n" + completed, "", false, false, false},
		{"started other", `{"type":"turn.started","model":"other"}` + "\n" + completed, "", false, false, false},
		{"completed without usage requested", `{"type":"turn.completed","model":"luna"}` + "\n" + completed, "", false, false, false},
		{"completed without usage other", `{"type":"turn.completed","model":"other"}` + "\n" + completed, "", false, false, false},
		{"failed without usage requested", `{"type":"turn.failed","model":"luna"}` + "\n" + completed, "", false, false, false},
		{"failed without usage other", `{"type":"turn.failed","model":"other"}` + "\n" + completed, "", false, false, false},
		{"untyped requested with usage", `{"model":"luna",` + usage + `}`, "", false, false, false},
		{"untyped other with usage", `{"model":"other",` + usage + `}`, "", false, false, false},
		{"nested requested", `{"payload":{"model":"luna"}}` + "\n" + completed, "", false, false, false},
		{"nested other", `{"payload":{"model":"other"}}` + "\n" + completed, "", false, false, false},
		{"array requested", `[{"payload":[{"model":"luna"}]}]` + "\n" + completed, "", false, false, false},
		{"array other", `[{"payload":[{"model":"other"}]}]` + "\n" + completed, "", false, false, false},
		{"nested conflict in usage event", strings.Replace(same, `"usage":`, `"payload":{"model":"other"},"usage":`, 1), "luna", true, false, false},
		{"conflict before serving proof", `{"model":"other"}` + "\n" + same, "luna", true, false, false},
		{"conflict after serving proof", same + "\n" + `{"model":"other"}`, "luna", true, false, false},
		{"nested conflict before serving proof", `{"payload":[{"model":"other"},{"model":"luna"}]}` + "\n" + same, "luna", true, false, false},
		{"nested conflict after serving proof", same + "\n" + `{"payload":[{"model":"luna"},{"model":"other"}]}`, "luna", true, false, false},
		{"conflicting serving proof", other + "\n" + same, "", false, false, false},
		{"repeated serving proof", same + "\n" + same, "luna", true, true, false},
		{"empty model", `{"model":""}` + "\n" + completed, "", false, true, true},
		{"null model", `{"model":null}` + "\n" + completed, "", false, true, true},
		{"non-string model", `{"model":42}` + "\n" + completed, "", false, true, true},
		{"incomplete scan", strings.Repeat("x", 256*1024) + "\n" + same, "", false, false, false},
	} {
		for _, opt := range []bool{false, true} {
			mode := "strict"
			if opt {
				mode = "opted"
			}
			t.Run(tc.name+"/"+mode, func(t *testing.T) {
				a := app{state: t.TempDir()}
				log := filepath.Join(t.TempDir(), "codex.log")
				if err := os.WriteFile(log, []byte(tc.log), 0600); err != nil {
					t.Fatal(err)
				}
				t.Setenv("PRICING_LOG_FILE", log)
				rate := priceRate{Model: "luna", Version: "v1", Effective: "2025-01-01", Basis: "api", Input: .10, CacheRead: .01, CacheWrite: .125, Output: .50, AcceptRequested: opt}
				otherRate := priceRate{Model: "other", Version: "v1", Effective: "2025-01-01", Basis: "api", Input: .20, CacheRead: .02, CacheWrite: .25, Output: 1}
				pricePath := filepath.Join(t.TempDir(), "prices.json")
				if err := writeJSON(pricePath, priceBook{Schema: 1, Rates: []priceRate{rate, otherRate}}); err != nil {
					t.Fatal(err)
				}
				t.Setenv("SUBCONSCIOUS_PRICE_CARD", pricePath)
				before := time.Now()
				var out, stderr bytes.Buffer
				if code := a.run([]string{"research", "Check cache expiry."}, nil, &out, &stderr); code != 0 || stderr.Len() != 0 {
					t.Fatalf("research exited %d: stdout %s, stderr %s", code, &out, &stderr)
				}
				rows := hookEvents(t, a.state, "utility_attempt_finished")
				if len(rows) != 1 {
					t.Fatalf("finished attempts = %v", rows)
				}
				data, err := json.Marshal(rows[0]["priced_calls"])
				if err != nil {
					t.Fatal(err)
				}
				var bills []pricedCall
				if err := json.Unmarshal(data, &bills); err != nil || len(bills) != 1 {
					t.Fatalf("priced calls = %s: %v", data, err)
				}
				bill := bills[0]
				if bill.PricedAt.Before(before) || bill.PricedAt.After(time.Now()) {
					t.Fatalf("call pricing time = %v, command started %v", bill.PricedAt, before)
				}
				priced := tc.strict
				if opt {
					priced = tc.opted
				}
				model := tc.observed
				if opt && tc.fallback {
					model = "luna"
				}
				if (bill.USD != nil) != priced || (bill.Identity == "requested") != (opt && tc.fallback) || bill.Requested != "luna" || bill.Model != model {
					t.Fatalf("bill = %s, want priced=%v, model=%q, requested identity=%v", data, priced, model, opt && tc.fallback)
				}
				if bill.Usage == nil || *bill.Usage != (tokenUsage{Input: 300, CacheRead: 600, CacheWrite: 100, Output: 50}) {
					t.Fatalf("usage = %+v", bill.Usage)
				}
				if priced {
					want := .0000735
					if model == "other" {
						want = .000147
					}
					if !near(*bill.USD, want) || bill.Rate == nil || bill.Rate.Model != model {
						t.Fatalf("bill = %s, want $%g", data, want)
					}
				} else if bill.Rate != nil {
					t.Fatalf("unpriced call retained a rate: %s", data)
				}
				t.Setenv("SUBCONSCIOUS_TRANSCRIPTS", t.TempDir())
				for _, phase := range []string{"research", "binding", "judge"} {
					rule := valueBillingRule(t, phase, bills, before, time.Now(), false, "")
					cost := rule.Research
					if phase == "judge" {
						cost = rule.Judging
					}
					if (cost != nil) != priced {
						t.Fatalf("%s value cost = %v, runtime priced=%v, bill=%s", phase, cost, priced, data)
					}
				}
			})
		}
	}
}
