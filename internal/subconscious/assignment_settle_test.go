package subconscious

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// assignTranscriptStep appends one priced main-agent step (model m, $1 per
// million input tokens) to session's transcript under root.
func assignTranscriptStep(t *testing.T, root, session, id, cwd, branch string, at, usd float64) {
	t.Helper()
	path := filepath.Join(root, "p", session+".jsonl")
	line, err := json.Marshal(map[string]any{
		"type": "assistant", "timestamp": time.Unix(0, int64(at*1e9)).UTC(), "sessionId": session, "cwd": cwd, "gitBranch": branch,
		"message": map[string]any{"id": id, "model": "m", "content": []any{},
			"usage": map[string]any{"input_tokens": int64(usd * 1e6), "output_tokens": 0}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	file, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	if _, err := file.Write(append(line, '\n')); err != nil {
		t.Fatal(err)
	}
}

// The rows the hooks write are the rows settlement reads: a hook sequence with
// a measured cluster (one delivered and one withheld rule, research run by the
// worker with a fake research command) and a holdout cluster, settled after the
// window from the resulting ledger and hand-written transcripts.
func TestAssignmentHookRowsSettle(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("needs a shell script for the research command")
	}
	h, clock, cwdA := assignmentHarness(t, assignSettings(0.5, 0.5))
	workerEnv(t)
	t.Setenv("SUBCONSCIOUS_HS_BIN", "/usr/bin/false")
	t.Setenv("SUBCONSCIOUS_FOLLOWUP", "0") // no judging is pending at settlement
	t.Setenv("SUBCONSCIOUS_MODEL", "m")
	card := filepath.Join(t.TempDir(), "rates.json")
	if err := writeJSON(card, valueBook); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SUBCONSCIOUS_PRICE_CARD", card)
	root := t.TempDir()
	t.Setenv("SUBCONSCIOUS_TRANSCRIPTS", root)
	// Each research run reports 100,000 input tokens on model m: $0.10.
	t.Setenv("SUBCONSCIOUS_CODEX_BIN", workerScript(t, `while [ "$#" -gt 0 ]; do
  case "$1" in -o) output=$2; shift;; esac
  shift
done
cat >/dev/null
printf '%s\n' '{"type":"turn.completed","model":"m","usage":{"input_tokens":100000,"cached_input_tokens":0,"output_tokens":0}}'
printf '%s' '{"repeats":false,"useful":true,"kind":"premise","claim":"A fact (2026-01-01).","action":"check the source.","sources":[]}' > "$output"`))

	// Session names whose clusters draw measured and holdout under the fixed seed.
	seed, _ := hex.DecodeString(assignSeed)
	start := clock.at
	pick := func(holdout bool, at float64, not string) string {
		for i := 0; ; i++ {
			name := fmt.Sprintf("s%d", i)
			if got, _ := assign(seed, clusterID(name, 1, at), "holdout", 0.5); got == holdout && name != not {
				return name
			}
		}
	}
	measured := pick(false, start, "")
	held := pick(true, start+60, measured)
	id := clusterID(measured, 1, start)
	var withheld, delivered string
	for i := 0; withheld == "" || delivered == ""; i++ {
		name := fmt.Sprintf("mind%d", i)
		if arm, _ := assign(seed, id, name+"\x00prompt", 0.5); arm && withheld == "" {
			withheld = name
		} else if !arm && delivered == "" {
			delivered = name
		}
	}
	dir := os.Getenv("SUBCONSCIOUS_AGENTS")
	writeAgentFile(t, dir, withheld+".md", "Find a fact.")
	writeAgentFile(t, dir, delivered+".md", "Find a fact.")

	assignPrompt(t, h, measured, cwdA)
	if len(h.calls) != 2 {
		t.Fatalf("workers = %d", len(h.calls))
	}
	for _, runDir := range h.calls {
		hookRun(t, h.a, []string{"worker", runDir}, nil)
	}
	clock.advance(time.Minute)
	cwdB := clusterWorktree(t, contractRepo(t, "main"), "y", "feat/y")
	assignPrompt(t, h, held, cwdB)
	if len(h.calls) != 2 {
		t.Fatalf("the holdout started research: %d workers", len(h.calls))
	}
	clock.advance(time.Minute)
	output := hookRun(t, h.a, []string{"hook", "tool"}, contractEvent(measured, cwdA))
	if !strings.Contains(output, "A fact") || len(hookEvents(t, h.a.state, "withheld")) != 1 || len(hookEvents(t, h.a.state, "delivered")) != 1 {
		t.Fatalf("delivery = %q", output)
	}
	idB := hookEvents(t, h.a.state, "cluster_started")[1]["cluster"].(string)

	assignTranscriptStep(t, root, measured, "a1", cwdA, "feat/x", start+30, 1)
	assignTranscriptStep(t, root, held, "b1", cwdB, "feat/y", start+90, .5)
	assignTranscriptStep(t, root, measured, "a2", cwdA, "feat/x", start+200, 2)
	assignTranscriptStep(t, root, measured, "a3", cwdA, "feat/x", start+8*day, 4) // after both windows

	clock.at = start + 9*day
	var out bytes.Buffer
	run, err := h.a.settle(settleOptions{runner: &fakeRunner{}}, &out)
	if err != nil {
		t.Fatal(err)
	}
	if len(run.waiting) != 0 {
		t.Fatalf("settlement is waiting: %v", run.waiting)
	}
	horizon := 7 * day
	systems, rules := map[string]map[string]any{}, map[string]map[string]any{}
	for _, row := range run.rows {
		if row["event"] != "outcome_settled" {
			continue
		}
		switch row["kind"] {
		case "system_cost":
			systems[row["cluster"].(string)] = row
		case "rule_cost", "rule_acceptance":
			rules[row["kind"].(string)+" "+row["agent"].(string)] = row
		}
	}
	if len(systems) != 2 {
		t.Fatalf("system outcomes = %v", systems)
	}
	a, b := systems[id], systems[idB]
	if a["holdout"] != false || a["status"] != statusComplete || b["holdout"] != true || b["status"] != statusComplete {
		t.Fatalf("system outcomes: measured %v, holdout %v", a, b)
	}
	settleNear(t, "measured usd", a["usd"], 3)
	settleNear(t, "measured spend", a["spend_usd"], .20)
	settleNear(t, "holdout usd", b["usd"], .5)
	settleNear(t, "holdout spend", b["spend_usd"], 0)
	eligible := map[string]float64{}
	for _, row := range hookEvents(t, h.a.state, "rule_eligible") {
		eligible[row["agent"].(string)] = row["at"].(float64)
	}
	for agent, arm := range map[string]string{withheld: armWithheld, delivered: armDelivered} {
		cost, accept := rules["rule_cost "+agent], rules["rule_acceptance "+agent]
		window, _ := cost["window"].([]float64)
		if cost == nil || cost["arm"] != arm || cost["cluster"] != id || cost["status"] != statusComplete ||
			len(window) != 2 || window[0] != eligible[agent] || window[1] != eligible[agent]+horizon {
			t.Fatalf("rule_cost %s = %v", agent, cost)
		}
		settleNear(t, agent+" usd", cost["usd"], 3)
		settleNear(t, agent+" cohort usd", cost["cohort_usd"], 3) // the cohort is the one admitted task
		if accept == nil || accept["tasks"] != 1 {
			t.Fatalf("rule_acceptance %s = %v", agent, accept)
		}
	}
	settleNear(t, "withheld operating", rules["rule_cost "+withheld]["operating_usd"], 0)
	settleNear(t, "withheld learning", rules["rule_cost "+withheld]["learning_usd"], .10)
	settleNear(t, "delivered operating", rules["rule_cost "+delivered]["operating_usd"], .10)
	settleNear(t, "delivered learning", rules["rule_cost "+delivered]["learning_usd"], 0)

	rows, err := h.a.settleLedger()
	if err != nil {
		t.Fatal(err)
	}
	outcomes := settledOutcomes(rows)
	if len(outcomes) != 4 {
		t.Fatalf("settled outcomes = %+v", outcomes)
	}
	if _, err := newModelDesign(outcomes); err != nil {
		t.Fatalf("the estimator rejects the settled outcomes: %v", err)
	}
	if _, err := h.a.readLedgerStrict(); err != nil {
		t.Fatalf("strict ledger read after settlement: %v", err)
	}
}
