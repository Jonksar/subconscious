package subconscious

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestLargeLogPricingRejectsTruncationWithoutLosingUsage(t *testing.T) {
	path := filepath.Join(t.TempDir(), "codex.log")
	for _, size := range []int{legacyLogLimit, 9 << 20} {
		log := `{"type":"item.completed","text":"` + strings.Repeat("a", size) + `"}` + "\n" + `{"model":"different"` + "\n" + `{"type":"turn.completed","usage":{"input_tokens":12,"cached_input_tokens":0,"output_tokens":1}}` + "\n"
		contractFile(t, path, log)
		bill := codexBill(path, "m", lastUsage(path), priceBook{}, time.Now())
		if bill.Identity != "rejected" || bill.Usage == nil || bill.Usage.Input != 12 {
			t.Fatalf("usage/identity %+v", bill)
		}
	}
}

func TestOriginalBillingEvidence(t *testing.T) {
	a := app{state: t.TempDir()}
	book := priceBook{Schema: 1, Rates: []priceRate{{Model: "m", Version: "v1", Basis: "api", Effective: "2025-01-01", Input: 1, CacheRead: .1, Output: 2, AcceptRequested: true}}}
	card := filepath.Join(a.state, "prices.json")
	if err := writeJSON(card, book); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SUBCONSCIOUS_PRICE_CARD", card)
	dir := filepath.Join(a.state, "runs", "one")
	if err := os.MkdirAll(filepath.Join(dir, "binding"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := writeJSON(filepath.Join(dir, "job.json"), job{ID: "one", Agent: "a", Session: "s"}); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "codex.log")
	binding := filepath.Join(dir, "binding", "codex.log")
	log := `{"type":"thread.started"}` + "\n" + `{"type":"item.completed","item":{"text":"` + strings.Repeat("a", 300*1024) + `"}}` + "\n" + `{"type":"turn.completed","usage":{"input_tokens":100,"cached_input_tokens":0,"output_tokens":10}}` + "\n"
	at := time.Now()
	c := pricedCall{Requested: "m", Identity: "rejected", PricedAt: at, Usage: &tokenUsage{Input: 100, Output: 10}}
	b := pricedCall{Requested: "m", Model: "m", Identity: "requested", PricedAt: at}
	r := ledgerRow{Event: "finished", Job: "one", Session: "s", Model: "m", Agent: "a", RawExit: json.RawMessage("0"), At: seconds(at), Calls: []pricedCall{c}}
	for _, bad := range []string{strings.Replace(log, "100,", "101,", 1), strings.Replace(log, `"item":`, `"model":"other","item":`, 1), log + "bad\n", strings.Replace(log, strings.Repeat("a", 300*1024), "small", 1)} {
		contractFile(t, path, bad)
		if _, _, ok := a.verifyOldBill(r, book); ok {
			t.Fatal("accepted conflicting, mismatched or incomplete evidence")
		}
	}
	contractFile(t, path, log)
	contractFile(t, binding, invalidPluginTransport)
	checkinRows(t, filepath.Join(a.state, "ledger.jsonl"), map[string]any{"event": "finished", "agent": "a", "model": "m", "session": "s", "job": "one", "exit": 0, "at": seconds(at), "priced_calls": r.Calls}, map[string]any{"event": "utility_attempt_finished", "agent": "a", "job": "one", "phase": "binding", "attempt_id": "attempt", "at": seconds(at), "priced_calls": []pricedCall{b}})
	before := workerRead(t, filepath.Join(a.state, "ledger.jsonl"))
	if err := a.recoverPrices(false, io.Discard); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(a.state, priceProofFile)); !os.IsNotExist(err) {
		t.Fatal("dry run wrote proofs")
	}
	for range 2 {
		if err := a.recoverPrices(true, io.Discard); err != nil {
			t.Fatal(err)
		}
	}
	if workerRead(t, filepath.Join(a.state, "ledger.jsonl")) != before {
		t.Fatal("recovery altered original records")
	}
	verified := book.withProofs(a.state)
	if len(verified.proofs) != 2 {
		t.Fatalf("proofs: %d", len(verified.proofs))
	}
	if got := known([]pricedCall{c}, verified, at, path); !got.known || !near(got.usd, .00012) {
		t.Fatalf("rescanned bill %+v", got)
	}
	if got := known([]pricedCall{b}, verified, at, binding); !got.known || got.usd != 0 {
		t.Fatalf("pre-launch bill %+v", got)
	}
	data, err := a.dashboardData(dashboardFilter{Basis: "api", Days: 14}, at.Add(time.Second), cachedEstimate{})
	if err != nil || data.Spend.PricedUSD == nil || !near(*data.Spend.PricedUSD, .00012) || data.Spend.UnpricedRuns != 0 || data.Spend.Tokens.Runs != 1 {
		t.Fatalf("dashboard: %+v %v", data.Spend, err)
	}
	rows, err := a.settleLedger()
	if err != nil {
		t.Fatal(err)
	}
	x := newSettleIndex(settleInput{rows: rows, state: a.state, book: book, now: seconds(at) + 1, set: defaultClusterSettings})
	bills := x.spendRows(seconds(at)-5, seconds(at)+5)
	if len(bills) != 2 || !bills[0].cost.known || !bills[1].cost.known || !near(bills[0].cost.usd+bills[1].cost.usd, .00012) {
		t.Fatalf("coverage: %+v", bills)
	}
	verified.Rates[0].AcceptRequested = false
	if known([]pricedCall{c}, verified, at, path).known {
		t.Fatal("ignored revoked fallback permission")
	}
	verified.Rates[0].AcceptRequested = true
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	contractFile(t, path, strings.Replace(log, "100,", "101,", 1))
	if err := os.Chtimes(path, info.ModTime(), info.ModTime()); err != nil {
		t.Fatal(err)
	}
	if known([]pricedCall{c}, verified, at, path).known {
		t.Fatal("same-size, same-time usage change ignored")
	}
	contractFile(t, path, log+`{"model":"other"}`)
	if known([]pricedCall{c}, verified, at, path).known {
		t.Fatal("accepted changed log")
	}
	if err := a.recoverPrices(true, io.Discard); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if known([]pricedCall{c}, book.withProofs(a.state), at, path).known {
		t.Fatal("revoked proof resurrected after pruning")
	}
	contractFile(t, binding, "timeout")
	if known([]pricedCall{b}, verified, at, binding).known {
		t.Fatal("missing usage treated as zero")
	}
}

func TestBindingRecoveryRequiresRequestedModelConsent(t *testing.T) {
	testAgentsDir(t)
	t.Setenv("SUBCONSCIOUS_TRANSCRIPTS", t.TempDir())
	a := app{state: t.TempDir()}
	card := filepath.Join(a.state, "prices.json")
	t.Setenv("SUBCONSCIOUS_PRICE_CARD", card)
	at := time.Now().UTC().AddDate(0, 0, -2)
	book := priceBook{Schema: 1, Rates: []priceRate{
		{Model: "m", Version: "v1", Effective: at.Format(time.DateOnly), Input: 1, CacheRead: .1, Output: 2},
		{Model: "m", Version: "v2", Basis: "api", Effective: at.AddDate(0, 0, 1).Format(time.DateOnly), Input: 1, CacheRead: .1, Output: 2},
	}}
	setRate := func(basis string, allow bool) {
		t.Helper()
		book.Rates[0].Basis = basis
		book.Rates[0].AcceptRequested = allow
		book.Rates[1].AcceptRequested = !allow
		if err := writeJSON(card, book); err != nil {
			t.Fatal(err)
		}
	}
	dir := filepath.Join(a.state, "runs", "one")
	log := filepath.Join(dir, "binding", "codex.log")
	contractFile(t, log, invalidPluginTransport)
	if err := writeJSON(filepath.Join(dir, "job.json"), job{ID: "one", Agent: "a"}); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(log, at, at); err != nil {
		t.Fatal(err)
	}
	ledger := filepath.Join(a.state, "ledger.jsonl")
	checkinRows(t, ledger, map[string]any{"event": "utility_attempt_finished", "agent": "a", "job": "one", "phase": "binding", "attempt_id": "attempt", "at": seconds(at), "priced_calls": []pricedCall{{Requested: "m", Model: "m", Identity: "requested", PricedAt: at}}})
	original := workerRead(t, ledger)
	apply := func(wantQualified, wantAdded int) {
		t.Helper()
		var out bytes.Buffer
		if err := a.utilityCLI([]string{"recover-prices", "--apply"}, &out); err != nil {
			t.Fatal(err)
		}
		var summary struct {
			Qualified *int `json:"binding_not_started"`
			Added     *int `json:"new_proofs"`
		}
		if json.Unmarshal(out.Bytes(), &summary) != nil || summary.Qualified == nil || *summary.Qualified != wantQualified || summary.Added == nil || *summary.Added != wantAdded {
			t.Fatalf("binding recovery wanted %d qualifying and %d new proofs: %s", wantQualified, wantAdded, &out)
		}
	}
	handler := dashboardTestHandler(t, a, "127.0.0.1", "7843")
	checkSpend := func(basis string, wantZero bool) {
		t.Helper()
		response := dashboardHTTPRequest(handler, "GET", "/data.json?basis="+basis, "localhost:7843", "")
		var data dashboardPayload
		if response.Code != http.StatusOK || json.Unmarshal(response.Body.Bytes(), &data) != nil {
			t.Fatalf("dashboard response = %d: %s", response.Code, response.Body)
		}
		if s := data.Spend; s.Tokens.Runs != 0 || (wantZero && (s.PricedUSD == nil || *s.PricedUSD != 0 || s.UnpricedRuns != 0)) || (!wantZero && (s.PricedUSD != nil || s.UnpricedRuns != 1)) {
			t.Fatalf("binding spend wanted known zero = %v, got %s", wantZero, response.Body)
		}
	}
	setRate("quota_estimate", true)
	apply(0, 0)
	checkSpend("quota_estimate", false)
	setRate("api", false)
	apply(0, 0)
	checkSpend("api", false)
	setRate("api", true)
	apply(1, 1)
	apply(1, 0)
	checkSpend("api", true)
	setRate("quota_estimate", true)
	checkSpend("quota_estimate", false)
	setRate("api", false)
	checkSpend("api", false)
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	checkSpend("api", false)
	setRate("quota_estimate", true)
	checkSpend("quota_estimate", false)
	setRate("api", true)
	checkSpend("api", true)
	if workerRead(t, ledger) != original {
		t.Fatal("binding recovery or dashboard changed the ledger")
	}
}
