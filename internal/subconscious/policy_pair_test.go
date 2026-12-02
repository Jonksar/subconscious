package subconscious

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func policyPairFixture(t *testing.T, actual policyAction) (app, string, policyPairEvidence) {
	t.Helper()
	a := app{state: t.TempDir()}
	incumbent := actual
	if actual == actionUnavailable {
		incumbent = actionRun
	}
	source := policyObservation{
		Schema: 1, ID: strings.Repeat("a", 32), Session: strings.Repeat("b", 32), PolicyVersion: shadowPolicyVersion,
		Features:  policyFeatures{Origin: "term", Phase: "prompt", Scope: "accounting", Prior: "unknown", Context: "unknown", Capacity: "ready", Version: strings.Repeat("c", 64)},
		Incumbent: incumbent, Actual: actual, Proposed: incumbent,
		Feasible:     []policyAction{actionRun, actionSkip},
		Behavior:     map[policyAction]float64{actual: 1},
		Distribution: map[policyAction]float64{incumbent: 1},
	}
	if actual == actionUnavailable {
		source.Features.Capacity = "busy"
		source.Proposed = actionUnavailable
		source.Feasible = []policyAction{}
		source.Behavior = nil
		source.Distribution = nil
	}
	sourcePath := filepath.Join(a.state, shadowLogFile)
	if err := writeJSON(sourcePath, source); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(sourcePath, 0600); err != nil {
		t.Fatal(err)
	}
	outcome := policyPairOutcome{Outcome: "correct", Verified: true, Basis: "api", Acceptance: "acceptance-1", Horizon: "horizon-1", Evidence: "replay-1", USD: usdPtr(.2), AllSpend: true}
	evidence := policyPairEvidence{Schema: 1, Decision: source.ID, Run: outcome, Skip: outcome}
	evidence.Skip.USD = usdPtr(0)
	path := filepath.Join(t.TempDir(), "pair.json")
	if err := writeJSON(path, evidence); err != nil {
		t.Fatal(err)
	}
	return a, path, evidence
}

func runPolicyPair(t *testing.T, a app, path string) (int, string, string) {
	t.Helper()
	var out, stderr bytes.Buffer
	status := a.run([]string{"policy", "pair", path}, strings.NewReader(""), &out, &stderr)
	return status, out.String(), stderr.String()
}

func TestPolicyPairPromotesOnceAndPreservesSource(t *testing.T) {
	a, path, evidence := policyPairFixture(t, actionRun)
	sourcePath := filepath.Join(a.state, shadowLogFile)
	before := workerRead(t, sourcePath)
	status, output, stderr := runPolicyPair(t, a, path)
	if status != 0 {
		t.Fatalf("pair failed: %s", stderr)
	}
	receiptPath := filepath.Join(a.state, "policy-pairs", evidence.Decision+".json")
	receipt := workerRead(t, receiptPath)
	var result policyPairReceipt
	if err := decodeStrict([]byte(output), &result); err != nil {
		t.Fatal(err)
	}
	if result.Source.ID != evidence.Decision || result.Source.Actual != actionRun || result.Source.Features.Version != strings.Repeat("c", 64) || result.Evidence.Skip.USD == nil || *result.Evidence.Skip.USD != 0 {
		t.Fatalf("receipt lost source or explicit zero: %+v", result)
	}
	past := time.Unix(1, 0)
	if err := os.Chtimes(receiptPath, past, past); err != nil {
		t.Fatal(err)
	}
	status, retry, stderr := runPolicyPair(t, a, path)
	if status != 0 || output != retry || workerRead(t, receiptPath) != receipt {
		t.Fatalf("exact retry changed receipt: status %d, %s", status, stderr)
	}
	info, err := os.Stat(receiptPath)
	if err != nil || !info.ModTime().Equal(past) {
		t.Fatalf("exact retry rewrote receipt: %v, %v", info, err)
	}
	if workerRead(t, sourcePath) != before {
		t.Fatal("promotion changed shadow source")
	}
	if _, err := os.Stat(filepath.Join(a.state, "ledger.jsonl")); !os.IsNotExist(err) {
		t.Fatalf("promotion changed production ledger: %v", err)
	}
	evidence.Run.USD = usdPtr(.3)
	if err := writeJSON(path, evidence); err != nil {
		t.Fatal(err)
	}
	if status, _, _ := runPolicyPair(t, a, path); status == 0 {
		t.Fatal("conflicting retry succeeded")
	}
	if workerRead(t, receiptPath) != receipt {
		t.Fatal("conflicting retry changed receipt")
	}
}

func TestPolicyPairRejectsIncompleteOrUnmatchedEvidence(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*policyPairEvidence)
	}{
		{"unknown outcome", func(e *policyPairEvidence) { e.Run.Outcome = "unknown" }},
		{"rejected outcome", func(e *policyPairEvidence) { e.Skip.Outcome = "rejected" }},
		{"unverified", func(e *policyPairEvidence) { e.Run.Verified = false }},
		{"missing price", func(e *policyPairEvidence) { e.Skip.USD = nil }},
		{"negative price", func(e *policyPairEvidence) { e.Run.USD = usdPtr(-1) }},
		{"unknown spend", func(e *policyPairEvidence) { e.Run.AllSpend = false }},
		{"mismatched basis", func(e *policyPairEvidence) { e.Skip.Basis = "quota_estimate" }},
		{"mismatched acceptance", func(e *policyPairEvidence) { e.Skip.Acceptance = "other" }},
		{"mismatched horizon", func(e *policyPairEvidence) { e.Skip.Horizon = "other" }},
		{"mismatched evidence", func(e *policyPairEvidence) { e.Skip.Evidence = "other" }},
		{"private text", func(e *policyPairEvidence) { e.Run.Evidence = "private transcript text" }},
		{"missing observation", func(e *policyPairEvidence) { e.Decision = "missing" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, path, evidence := policyPairFixture(t, actionSkip)
			tc.change(&evidence)
			if err := writeJSON(path, evidence); err != nil {
				t.Fatal(err)
			}
			if status, _, _ := runPolicyPair(t, a, path); status == 0 {
				t.Fatal("invalid pair succeeded")
			}
			if _, err := os.Stat(filepath.Join(a.state, "policy-pairs")); !os.IsNotExist(err) {
				t.Fatalf("invalid pair persisted a receipt: %v", err)
			}
		})
	}
}

func TestPolicyPairDoesNotFollowReceiptDirectorySymlink(t *testing.T) {
	a, path, evidence := policyPairFixture(t, actionRun)
	destination := t.TempDir()
	if err := os.Symlink(destination, filepath.Join(a.state, "policy-pairs")); err != nil {
		t.Fatal(err)
	}
	if status, _, _ := runPolicyPair(t, a, path); status == 0 {
		t.Fatal("paired evidence wrote to a redirected directory")
	}
	if _, err := os.Stat(filepath.Join(destination, evidence.Decision+".json")); !os.IsNotExist(err) {
		t.Fatalf("receipt destination was changed: %v", err)
	}
}

func TestPolicyPairRejectsUnavailableAndStrictInput(t *testing.T) {
	for _, mode := range []string{"unavailable", "missing source file", "duplicate observation", "oversized source", "unknown field", "missing input", "oversized input"} {
		t.Run(mode, func(t *testing.T) {
			actual := actionRun
			if mode == "unavailable" {
				actual = actionUnavailable
			}
			a, path, _ := policyPairFixture(t, actual)
			switch mode {
			case "missing source file":
				if err := os.Remove(filepath.Join(a.state, shadowLogFile)); err != nil {
					t.Fatal(err)
				}
			case "duplicate observation", "oversized source":
				sourcePath := filepath.Join(a.state, shadowLogFile)
				body := workerRead(t, sourcePath)
				if mode == "duplicate observation" {
					body += body
				} else {
					body += strings.Repeat(" ", shadowLogLimit)
				}
				if err := os.WriteFile(sourcePath, []byte(body), 0600); err != nil {
					t.Fatal(err)
				}
			case "missing input":
				path += ".missing"
			case "unknown field", "oversized input":
				body := strings.TrimSpace(workerRead(t, path))
				if mode == "unknown field" {
					body = `{"private_transcript":"text",` + body[1:]
				} else {
					body += strings.Repeat(" ", 256*1024)
				}
				if err := os.WriteFile(path, []byte(body), 0600); err != nil {
					t.Fatal(err)
				}
			}
			if status, _, _ := runPolicyPair(t, a, path); status == 0 {
				t.Fatal("invalid pair succeeded")
			}
			if _, err := os.Stat(filepath.Join(a.state, "policy-pairs")); !os.IsNotExist(err) {
				t.Fatalf("invalid pair persisted a receipt: %v", err)
			}
		})
	}
}
