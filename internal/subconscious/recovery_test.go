package subconscious

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

func recoveryCLI(t *testing.T, a app, args ...string) []byte {
	t.Helper()
	var out, stderr bytes.Buffer
	if code := a.run(args, nil, &out, &stderr); code != 0 {
		t.Fatalf("%v exited %d: %s", args, code, &stderr)
	}
	return out.Bytes()
}

func TestUtilityResolveCLIReconcilesUnfinishedAttempts(t *testing.T) {
	for _, family := range []string{"inventor_call", "utility_attempt"} {
		for _, amount := range []float64{0, .02, .04} {
			t.Run(fmt.Sprintf("%s/%.2f", family, amount), func(t *testing.T) {
				a, c := fixtureInventor(t)
				version := agentVersion{Agent: "cache", ID: "cache-version"}
				start := map[string]any{"event": family + "_started", "at": time.Now().Add(-time.Hour).Unix(),
					"attempt_id": "stopped-attempt", "job": "", "phase": "tune", "agent": "cache", "agent_version": version,
					"cohort": "cache", "reserved_usd": c.CallCap, "billing_basis": "api"}
				checkinRows(t, filepath.Join(a.state, "ledger.jsonl"), start)
				var before utilityReport
				if err := json.Unmarshal(recoveryCLI(t, a, "utility", "show"), &before); err != nil {
					t.Fatal(err)
				}
				if before.Population.Net != nil || before.Population.UnknownCalls != 1 || len(before.Unresolved) != 1 || before.Unresolved[0] != "stopped-attempt" {
					t.Fatalf("unfinished cost lost: %+v", before)
				}
				file := filepath.Join(t.TempDir(), "resolution.json")
				if err := writeJSON(file, attemptResolution{1, "stopped-attempt", "api", &amount, "verified-provider-statement", true}); err != nil {
					t.Fatal(err)
				}
				recoveryCLI(t, a, "utility", "resolve", file)
				var report utilityReport
				if err := json.Unmarshal(recoveryCLI(t, a, "utility", "replay"), &report); err != nil {
					t.Fatal(err)
				}
				if report.Population.Calls != 1 || report.Population.UnknownCalls != 0 || !near(report.Population.PricedUSD, amount) ||
					!near(report.Population.KnownNet, -amount) || len(report.Unresolved) != 0 {
					t.Fatalf("resolved cost = %+v", report.Population)
				}
				if family == "inventor_call" {
					var status struct {
						Status     string   `json:"status"`
						Spent      float64  `json:"reserved_or_spent_usd"`
						Unresolved []string `json:"unresolved_attempts"`
					}
					if err := json.Unmarshal(recoveryCLI(t, a, "inventor", "status"), &status); err != nil {
						t.Fatal(err)
					}
					want := "ready"
					if amount > c.CallCap {
						want = "paused_unresolved_cost"
					}
					if status.Status != want || !near(status.Spent, amount) || len(status.Unresolved) != 0 || !near(report.Inventor.OwnCost, amount) {
						t.Fatalf("reservation not reconciled: %+v, own %+v", status, report.Inventor)
					}
				} else if !near(report.Versions[version.ID].PricedUSD, amount) || report.Inventor.OwnCost != 0 {
					t.Fatalf("wrong utility attribution: %+v", report)
				}
				var other utilityReport
				if err := json.Unmarshal(recoveryCLI(t, a, "utility", "show", "quota_estimate"), &other); err != nil {
					t.Fatal(err)
				}
				if other.Population.UnknownCalls != 1 || other.Population.Net != nil || other.Population.PricedUSD != 0 {
					t.Fatalf("resolution crossed basis: %+v", other.Population)
				}
				var out, stderr bytes.Buffer
				if code := a.run([]string{"utility", "resolve", file}, nil, &out, &stderr); code == 0 {
					t.Fatal("resolved attempt accepted again")
				}
				checkinRows(t, filepath.Join(a.state, "ledger.jsonl"), map[string]any{"event": family + "_finished", "attempt_id": "stopped-attempt",
					"agent_version": version, "cohort": "cache", "priced_calls": []pricedCall{{USD: usdPtr(.99), Rate: &priceRate{Basis: "api"}}}})
				if err := json.Unmarshal(recoveryCLI(t, a, "utility", "show"), &report); err != nil {
					t.Fatal(err)
				}
				if report.Population.Calls != 1 || !near(report.Population.PricedUSD, amount) {
					t.Fatalf("late finish replaced resolution: %+v", report.Population)
				}
			})
		}
	}
}

func TestUtilityResolveCLIRejectsUnverifiedOrUnsafeResolution(t *testing.T) {
	for _, scenario := range []string{"missing amount", "null amount", "negative amount", "wrong basis", "no evidence", "not stopped", "missing start", "ambiguous start", "finished", "unknown field", "active inventor", "inventor basis"} {
		t.Run(scenario, func(t *testing.T) {
			a, _ := fixtureInventor(t)
			input := map[string]any{"schema": 1, "attempt_id": "attempt", "basis": "api", "usd": .02, "evidence_ref": "provider-statement", "worker_stopped": true}
			start := map[string]any{"event": "utility_attempt_started", "attempt_id": "attempt", "billing_basis": "api"}
			switch scenario {
			case "missing amount":
				delete(input, "usd")
			case "null amount":
				input["usd"] = nil
			case "negative amount":
				input["usd"] = -1
			case "wrong basis":
				input["basis"] = "other"
			case "no evidence":
				input["evidence_ref"] = " "
			case "not stopped":
				delete(input, "worker_stopped")
			case "unknown field":
				input["usage"] = map[string]int{"input": 0}
			case "active inventor", "inventor basis":
				start["event"] = "inventor_call_started"
			}
			if scenario == "inventor basis" {
				input["basis"] = "quota_estimate"
			}
			ledger := filepath.Join(a.state, "ledger.jsonl")
			if scenario != "missing start" {
				checkinRows(t, ledger, start)
			}
			if scenario == "ambiguous start" {
				checkinRows(t, ledger, start)
			}
			if scenario == "finished" {
				checkinRows(t, ledger, map[string]any{"event": "utility_attempt_finished", "attempt_id": "attempt"})
			}
			if scenario == "active inventor" {
				guard, err := os.OpenFile(filepath.Join(a.state, ".inventor-worker"), os.O_CREATE|os.O_RDWR, 0600)
				if err != nil {
					t.Fatal(err)
				}
				defer guard.Close()
				if err := syscall.Flock(int(guard.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
					t.Fatal(err)
				}
			}
			file := filepath.Join(t.TempDir(), "resolution.json")
			if err := writeJSON(file, input); err != nil {
				t.Fatal(err)
			}
			var out, stderr bytes.Buffer
			if code := a.run([]string{"utility", "resolve", file}, nil, &out, &stderr); code == 0 {
				t.Fatal("unsafe resolution accepted")
			}
			var report utilityReport
			if err := json.Unmarshal(recoveryCLI(t, a, "utility", "show"), &report); err != nil {
				t.Fatal(err)
			}
			if report.Population.PricedUSD != 0 || (scenario != "missing start" && report.Population.UnknownCalls != 1) {
				t.Fatalf("rejected resolution changed cost: %+v", report.Population)
			}
		})
	}
}
