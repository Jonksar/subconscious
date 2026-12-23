package subconscious

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const candidateMarkdown = "---\nwords: cache expiry\nwhen: The task changes an expiring cached value.\n---\nCheck the documented expiry behavior and compare it with prior successful resolutions.\n"
const goodTriggers = `[{"wake":true,"reason":"Changes expiry."},{"wake":false,"reason":"Only spelling changes."}]`
const badTriggers = `[{"wake":true,"reason":"Changes expiry."},{"wake":true,"reason":"Only spelling changes."}]`

func boolPtr(v bool) *bool      { return &v }
func usdPtr(v float64) *float64 { return &v }

func fixtureInventor(t *testing.T) (app, inventorConfig) {
	t.Helper()
	root := t.TempDir()
	a := app{state: filepath.Join(root, "state")}
	t.Setenv("SUBCONSCIOUS", "on")
	t.Setenv(childEnv, "")
	t.Setenv("SUBCONSCIOUS_AGENTS", filepath.Join(root, "user-agents"))
	t.Setenv("SUBCONSCIOUS_PRICE_CARD", filepath.Join(root, "pricing.json"))
	t.Setenv("SUBCONSCIOUS_INVENTOR_CONFIG", filepath.Join(root, "inventor.json"))
	t.Setenv(tokenCommandEnv, "") // a developer's own token helper must not reach fixture runs
	book := priceBook{Schema: 1, Rates: []priceRate{{Model: "claude-fable-5-2", Version: "fixture-v1", Effective: "2025-01-01", Basis: "api", Input: 500, CacheRead: 100, CacheWrite: 400, Output: 500}}}
	if err := writeJSON(os.Getenv("SUBCONSCIOUS_PRICE_CARD"), book); err != nil {
		t.Fatal(err)
	}
	c := inventorConfig{Schema: 1, Enabled: true, Scope: "scratch", Sessions: []string{"scoped-session"}, Cohort: "cache",
		Topic: "Cache expiry behavior", IncumbentSummary: "Checks existing work.", Model: "claude-fable-5-2", Incumbent: builtinAgents()[0].version().ID,
		Budget: .20, CallCap: .03, CooldownMinutes: 1,
		Sources: []discoverySource{{"authoritative", "https://example.com/spec", "A published specification explains expiry."},
			{"outside_practice", "https://example.org/case-study", "Another implementation verifies expiry before changing configuration."}},
		HeldOut: []triggerCase{{"HELDOUT a cache expiry change", boolPtr(true), boolPtr(false)}, {"HELDOUT a spelling change", boolPtr(false), boolPtr(false)}}}
	writeInventorFixture(t, c)
	return a, c
}

func writeInventorFixture(t *testing.T, c inventorConfig) {
	t.Helper()
	if err := writeJSON(os.Getenv("SUBCONSCIOUS_INVENTOR_CONFIG"), c); err != nil {
		t.Fatal(err)
	}
}

func fixtureEvidence(version, decision string) decisionEvidence {
	return decisionEvidence{Schema: 1, Decision: decision, Control: "control-" + decision, Session: "scoped-session",
		Cohort: "cache", Population: "scratch-incumbents-v1", Version: version, ResolvedAt: time.Now().Add(-time.Minute), Acceptance: "scratch acceptance check",
		Horizon: "24h", Reference: "PRIVATE evidence reference " + decision, OutcomeControl: "correct", OutcomeCandidate: "correct", Basis: "api",
		Paired: &pairedCosts{usdPtr(1), usdPtr(.5)}}
}

func seedInventor(t *testing.T, a app, c inventorConfig) {
	t.Helper()
	for i := range 2 {
		e := fixtureEvidence(c.Incumbent, fmt.Sprintf("decision-%d", i))
		if i == 1 {
			e.OutcomeCandidate = "failed"
		}
		if err := a.recordDecision(io.Discard, e); err != nil {
			t.Fatal(err)
		}
	}
}

func inventorStub(t *testing.T, a *app, answers ...string) *int {
	t.Helper()
	calls := 0
	a.inventorCommand = func(model, prompt string, _ float64) (authorResult, error) {
		t.Helper()
		if strings.Contains(prompt, "PRIVATE") || strings.Contains(prompt, "scoped-session") {
			t.Fatalf("private fields crossed the inventor boundary: %s", prompt)
		}
		if calls < 2 && strings.Contains(prompt, "HELDOUT") {
			t.Fatal("held-out cases leaked into discovery or writing")
		}
		if calls == 0 && (!strings.Contains(prompt, `"control_only_correct":1`) || !strings.Contains(prompt, `"both_correct":1`)) {
			t.Fatalf("missing resolved outcomes: %s", prompt)
		}
		calls++
		if calls > len(answers) {
			t.Fatalf("unexpected call %d", calls)
		}
		return authorResult{Text: answers[calls-1], Model: model, Models: claudeUsed{model: {CostUSD: usdPtr(.01)}}}, nil
	}
	return &calls
}

func TestInventorBudgetStopsBeforeWritingAndChargesZeroChildren(t *testing.T) {
	a, c := fixtureInventor(t)
	c.Budget, c.CallCap = .035, .03
	writeInventorFixture(t, c)
	seedInventor(t, a, c)
	calls := inventorStub(t, &a, `{"action":"new","lens":"local","proposal":"Check documented expiry."}`)
	if err := a.runInventor(io.Discard, false); err != nil {
		t.Fatal(err)
	}
	rows, err := a.readLedger()
	if err != nil {
		t.Fatal(err)
	}
	r := measureUtility(rows, "api")
	if *calls != 1 || len(r.Checks) != 0 || r.Inventor.Net == nil || *r.Inventor.Net != -.01 {
		t.Fatalf("calls=%d checks=%v inventor=%+v", *calls, r.Checks, r.Inventor)
	}
	var status bytes.Buffer
	if err := a.inventorCLI([]string{"status"}, &status); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(status.String(), `"protected_from_fitness": true`) || !strings.Contains(status.String(), `"status": "paused_budget"`) {
		t.Fatal(status.String())
	}
	if _, err := a.syncRetirements(rows); err != nil {
		t.Fatal(err)
	}
	if err := a.inventorCLI([]string{"status"}, &status); err != nil {
		t.Fatal(err)
	}
	if got := c.history(rows).Trials; len(got) != 1 || got[0].Reason != "exploration budget exhausted" {
		t.Fatalf("trials=%+v", got)
	}
}

func TestInventorRejectsFailedReplayAndWrongWriter(t *testing.T) {
	for _, wrong := range []bool{false, true} {
		t.Run(fmt.Sprintf("wrong-writer-%t", wrong), func(t *testing.T) {
			a, c := fixtureInventor(t)
			seedInventor(t, a, c)
			if wrong {
				a.inventorCommand = func(model, prompt string, _ float64) (authorResult, error) {
					if strings.HasPrefix(prompt, discoveryTask) {
						return authorResult{Text: `{"action":"new","lens":"local","proposal":"Check expiry."}`, Model: model, Models: claudeUsed{model: {CostUSD: usdPtr(.01)}}}, nil
					}
					if !strings.HasPrefix(prompt, writerTask) {
						t.Fatal("should have stopped before evaluation")
					}
					return authorResult{Text: candidateMarkdown, Model: "luna", Models: claudeUsed{"luna": {}}}, nil
				}
			} else {
				inventorStub(t, &a, `{"action":"improve","lens":"local","proposal":"Check expiry."}`, candidateMarkdown, badTriggers)
			}
			if err := a.runInventor(io.Discard, false); err != nil {
				t.Fatal(err)
			}
			rows, err := a.readLedger()
			if err != nil {
				t.Fatal(err)
			}
			r := measureUtility(rows, "api")
			if len(r.Checks) != 0 {
				t.Fatal("invalid trial published a candidate")
			}
			if _, err := os.Stat(filepath.Join(a.state, admissionDir)); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("unexpected admissions: %v", err)
			}
			trials := c.history(rows).Trials
			if len(trials) != 1 {
				t.Fatalf("trials=%+v", trials)
			}
			if wrong {
				if !strings.Contains(trials[0].Reason, "wrong_or_unknown_model") || r.Inventor.UnknownOwnCalls != 1 {
					t.Fatalf("trial=%+v inventor=%+v", trials[0], r.Inventor)
				}
			} else if len(trials[0].Checks) != 2 || trials[0].Status != "declined" {
				t.Fatalf("failed replay was not retained: %+v", trials[0])
			}
		})
	}
}

func TestInventorAdmissionKeepsBuiltinsAndChildRetiresNormally(t *testing.T) {
	a, c := fixtureInventor(t)
	seedInventor(t, a, c)
	calls := inventorStub(t, &a, `{"action":"improve","lens":"authoritative","proposal":"Check expiry."}`, candidateMarkdown, goodTriggers)
	if err := a.runInventor(io.Discard, false); err != nil {
		t.Fatal(err)
	}
	rows, err := a.readLedger()
	if err != nil {
		t.Fatal(err)
	}
	var child *inventorCandidate
	for _, row := range rows {
		if row.Event == "inventor_published" {
			child = row.Candidate
		}
	}
	if *calls != 3 || child == nil || child.Parent != c.Incumbent {
		t.Fatalf("calls=%d child=%+v", *calls, child)
	}
	list, err := a.loadMinds(nil, false)
	if err != nil || len(list) != 4 {
		t.Fatalf("unadmitted candidate active: %v %v", list, err)
	}
	if err := a.changeAdmission(io.Discard, child.Lineage.Child, true); err != nil {
		t.Fatal(err)
	}
	e := fixtureEvidence(child.Lineage.ID, "child-loss")
	e.Paired = &pairedCosts{usdPtr(0), usdPtr(.20)}
	if err := a.recordDecision(io.Discard, e); err != nil {
		t.Fatal(err)
	}
	list, err = a.loadMinds(nil, false)
	if err != nil || len(list) != 5 || list[4].version() != child.Lineage {
		t.Fatalf("lineage or population changed: %v %v", list, err)
	}
	// The value report retires nothing since S4; a retirement in the ledger stays in force.
	if err := a.ledger(map[string]any{"event": "retired", "agent": child.Lineage.Agent, "selected_by": "value"}); err != nil {
		t.Fatal(err)
	}
	rows, err = a.readLedger()
	if err != nil {
		t.Fatal(err)
	}
	retired := retiredAgents(a.mindStatuses(rows))
	if !retired[child.Lineage.Agent] {
		t.Fatal("child was exempted")
	}
	report := measureUtility(rows, "api")
	if report.Inventor.Net == nil || !near(*report.Inventor.Net, -.23) {
		t.Fatalf("retirement erased loss: %+v", report.Inventor)
	}
	status := new(bytes.Buffer)
	if err := a.inventorCLI([]string{"status"}, status); err != nil || !strings.Contains(status.String(), `"protected_from_fitness": true`) {
		t.Fatalf("status=%s err=%v", status, err)
	}
}

func TestInventorQueuesOnlyNewScopedDecisions(t *testing.T) {
	a, c := fixtureInventor(t)
	c.Background = true
	writeInventorFixture(t, c)
	starts := 0
	a.spawnInventor = func(dir string) (int, error) {
		starts++
		if dir != a.state {
			t.Fatal(dir)
		}
		return os.Getpid(), nil
	}
	outside := fixtureEvidence(c.Incumbent, "outside")
	outside.Session = "elsewhere"
	if err := a.recordDecision(io.Discard, outside); err != nil {
		t.Fatal(err)
	}
	e := fixtureEvidence(c.Incumbent, "eligible")
	if err := a.recordDecision(io.Discard, e); err != nil {
		t.Fatal(err)
	}
	if err := a.recordDecision(io.Discard, e); err == nil {
		t.Fatal("a replay was recorded again")
	}
	if err := a.recordDecision(io.Discard, fixtureEvidence(c.Incumbent, "while-busy")); err != nil {
		t.Fatal(err)
	}
	if starts != 1 {
		t.Fatalf("queued %d workers", starts)
	}
}

func TestInventorProtectionHasNoAgentFilenameExemption(t *testing.T) {
	a, _ := fixtureInventor(t)
	writeAgentFile(t, os.Getenv("SUBCONSCIOUS_AGENTS"), "inventor.md", tuneOriginal)
	if err := a.ledger(map[string]any{"event": "retired", "agent": "inventor", "selected_by": "value"}); err != nil {
		t.Fatal(err)
	}
	rows, err := a.readLedger()
	if err != nil {
		t.Fatal(err)
	}
	if !a.mindStatuses(rows)["inventor"].isRetired() {
		t.Fatal("ordinary agent named inventor was exempted")
	}
	var out bytes.Buffer
	if err := a.inventorCLI([]string{"status"}, &out); err != nil || !strings.Contains(out.String(), `"protected_from_fitness": true`) ||
		!strings.Contains(out.String(), `"status": "ready"`) {
		t.Fatalf("ordinary retirement changed protection: %s %v", &out, err)
	}
}

func TestBadLedgerStopsInventorBeforeCalling(t *testing.T) {
	a, c := fixtureInventor(t)
	seedInventor(t, a, c)
	file, err := os.OpenFile(filepath.Join(a.state, "ledger.jsonl"), os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(file, "{partial JSON\n"); err != nil {
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	a.inventorCommand = func(string, string, float64) (authorResult, error) {
		t.Fatal("issued a call without complete budget history")
		return authorResult{}, nil
	}
	if err := a.runInventor(io.Discard, false); err == nil || !strings.Contains(err.Error(), "unreadable event") {
		t.Fatalf("run returned %v", err)
	}
}

func TestInventorCLIRequiresExactSingleReportedModel(t *testing.T) {
	for _, identity := range []string{"exact", "dated", "auxiliary"} {
		t.Run(identity, func(t *testing.T) {
			a, c := fixtureInventor(t)
			seedInventor(t, a, c)
			dir := t.TempDir()
			usage := map[string]float64{"inputTokens": 1, "cacheReadInputTokens": 0, "cacheCreationInputTokens": 0, "outputTokens": 1, "costUSD": .001}
			models := map[string]any{c.Model: usage}
			if identity == "dated" {
				models = map[string]any{c.Model + "-20261201": usage}
			}
			if identity == "auxiliary" {
				models["auxiliary"] = usage
			}
			answer := filepath.Join(dir, "response.json")
			if err := writeJSON(answer, map[string]any{"type": "result", "subtype": "success", "result": `{"action":"none","lens":"","proposal":""}`, "modelUsage": models}); err != nil {
				t.Fatal(err)
			}
			t.Setenv("INVENTOR_RESPONSE", answer)
			if err := os.WriteFile(filepath.Join(dir, "claude"), []byte("#!/bin/sh\n/bin/cat \"$INVENTOR_RESPONSE\"\n"), 0700); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PATH", dir)
			var out, stderr bytes.Buffer
			if code := a.run([]string{"inventor", "run"}, nil, &out, &stderr); code != 0 {
				t.Fatalf("inventor exited %d: %s", code, &stderr)
			}
			output := out.String()
			if identity == "exact" {
				if !strings.Contains(output, "discovery recommended no change") {
					t.Fatalf("exact model rejected: %s", output)
				}
			} else if !strings.Contains(output, "wrong_or_unknown_model") {
				t.Fatalf("isolated identity was relaxed: %s", output)
			}
		})
	}
}

func TestInventorNeedsAnAPIPriceBeforeCalling(t *testing.T) {
	a, c := fixtureInventor(t)
	seedInventor(t, a, c)
	book, err := readPrices()
	if err != nil {
		t.Fatal(err)
	}
	book.Rates[0].Basis = "quota_estimate"
	if err := writeJSON(os.Getenv("SUBCONSCIOUS_PRICE_CARD"), book); err != nil {
		t.Fatal(err)
	}
	calls := inventorStub(t, &a)
	var out, status bytes.Buffer
	if err := a.runInventor(&out, false); err != nil {
		t.Fatal(err)
	}
	if err := a.inventorCLI([]string{"status"}, &status); err != nil {
		t.Fatal(err)
	}
	if *calls != 0 || !strings.Contains(out.String(), `"status": "paused"`) || !strings.Contains(status.String(), `"status": "paused_price"`) {
		t.Fatalf("calls=%d run=%s status=%s", *calls, &out, &status)
	}
}

func TestInventorConcurrencyGuard(t *testing.T) {
	a, c := fixtureInventor(t)
	seedInventor(t, a, c)
	started, release := make(chan struct{}), make(chan struct{})
	finished := make(chan error, 1)
	a.inventorCommand = func(model, prompt string, _ float64) (authorResult, error) {
		close(started)
		<-release
		return authorResult{Text: `{"action":"none","lens":"","proposal":""}`, Model: model, Models: claudeUsed{model: {CostUSD: usdPtr(.01)}}}, nil
	}
	go func() { finished <- a.runInventor(io.Discard, false) }()
	select {
	case <-started:
	case err := <-finished:
		t.Fatalf("first run did not call: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("first run did not start")
	}
	var out bytes.Buffer
	err := a.runInventor(&out, false)
	close(release)
	if firstErr := <-finished; firstErr != nil {
		t.Fatal(firstErr)
	}
	if err != nil || !strings.Contains(out.String(), `"status": "busy"`) {
		t.Fatalf("second run=%q err=%v", &out, err)
	}
}
