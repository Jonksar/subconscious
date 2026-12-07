package subconscious

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// stepLine is one hand-written host line for a model call that costs exactly
// $1 at valueBook when the model is "m".
func stepLine(id, model string, at time.Time, extra map[string]any) string {
	row := map[string]any{
		"type": "assistant", "timestamp": at, "sessionId": "s1", "cwd": "/work", "gitBranch": "feat/x",
		"message": map[string]any{"id": id, "model": model, "content": []map[string]any{{"type": "text", "text": "working"}},
			"usage": map[string]any{"input_tokens": 0, "output_tokens": 0, "service_tier": "standard", "cache_creation_input_tokens": 800_000,
				"cache_creation": map[string]any{"ephemeral_5m_input_tokens": 800_000}}},
	}
	for k, v := range extra {
		row[k] = v
	}
	line, _ := json.Marshal(row)
	return string(line)
}

func subagentLine(id, model string, at time.Time) string {
	return stepLine(id, model, at, map[string]any{"isSidechain": true, "agentId": "x", "cwd": "/work/sub", "gitBranch": "feat/sub"})
}

// stepsRoot writes one session's main and subagent transcripts under a fresh
// root and points the price card at valueBook.
func stepsRoot(t *testing.T, main, subagent []string) string {
	t.Helper()
	root := t.TempDir()
	dir := filepath.Join(root, "p", "s1", "subagents")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "p", "s1.jsonl"), []byte(strings.Join(main, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if subagent != nil {
		if err := os.WriteFile(filepath.Join(dir, "agent-x.jsonl"), []byte(strings.Join(subagent, "\n")+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	card := filepath.Join(t.TempDir(), "rates.json")
	if err := writeJSON(card, valueBook); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SUBCONSCIOUS_TRANSCRIPTS", root)
	t.Setenv("SUBCONSCIOUS_PRICE_CARD", card)
	return root
}

func stepIDs(steps []mainStep) []string {
	var ids []string
	for _, st := range steps {
		ids = append(ids, st.id)
	}
	return ids
}

func TestReadStepsPricesSubagentStepsUnderParentSession(t *testing.T) {
	root := stepsRoot(t, []string{stepLine("main-1", "m", valueT0, nil)}, []string{subagentLine("sub-1", "m", valueT0.Add(time.Minute))})
	steps, err := readSteps(root, time.Time{}, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	if len(steps) != 2 {
		t.Fatalf("steps = %+v, want main and subagent", steps)
	}
	main, sub := steps[0], steps[1]
	transcript := filepath.Join(root, "p", "s1.jsonl")
	if main.id != "main-1" || main.agentID != "" || main.cwd != "/work" || main.branch != "feat/x" || main.model != "m" {
		t.Fatalf("main step = %+v", main)
	}
	if sub.id != "sub-1" || sub.agentID != "x" || sub.cwd != "/work/sub" || sub.branch != "feat/sub" {
		t.Fatalf("subagent step = %+v", sub)
	}
	for _, st := range steps {
		if st.session != "s1" || st.transcript != transcript || st.cost != (apiCost{usd: 1, known: true}) || !st.read.known || !st.write.known || st.boundary {
			t.Fatalf("step %s = %+v, want $1 in session s1", st.id, st)
		}
	}

	report, err := app{state: t.TempDir()}.measureValue(7, valueT0.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if report.Sessions != 1 || report.PricedSessions != 1 || report.SessionUSD.Mean == nil || *report.SessionUSD.Mean != 2 {
		t.Fatalf("session spend = %+v over %d/%d sessions, want $2 in one", report.SessionUSD, report.PricedSessions, report.Sessions)
	}
	if len(report.Models) != 1 || report.Models[0] != (modelSpend{Model: "m", Steps: 2, Priced: 2, UnknownShare: 0, USD: 2}) {
		t.Fatalf("models = %+v", report.Models)
	}
}

func TestReadStepsKeepsUnpricedModelsUnknown(t *testing.T) {
	root := stepsRoot(t, []string{stepLine("main-1", "m", valueT0, nil)}, []string{subagentLine("sub-1", "unpriced", valueT0.Add(time.Minute))})
	steps, err := readSteps(root, time.Time{}, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	if len(steps) != 2 || steps[1].model != "unpriced" || steps[1].cost.known || steps[1].cost.usd != 0 {
		t.Fatalf("steps = %+v, want the unpriced step unknown", steps)
	}

	report, err := app{state: t.TempDir()}.measureValue(7, valueT0.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if report.Sessions != 1 || report.PricedSessions != 0 || report.SessionUSD.Mean != nil {
		t.Fatalf("session with an unpriced step was priced: %+v over %d/%d", report.SessionUSD, report.PricedSessions, report.Sessions)
	}
	want := []modelSpend{{Model: "m", Steps: 1, Priced: 1, UnknownShare: 0, USD: 1}, {Model: "unpriced", Steps: 1, Priced: 0, UnknownShare: 1, USD: 0}}
	if len(report.Models) != 2 || report.Models[0] != want[0] || report.Models[1] != want[1] {
		t.Fatalf("models = %+v, want %+v", report.Models, want)
	}
}

func TestReadStepsSkipsSyntheticMetaAndRepeatedMessages(t *testing.T) {
	root := stepsRoot(t, []string{
		stepLine("main-1", "m", valueT0, nil),
		stepLine("synthetic", "<synthetic>", valueT0.Add(time.Minute), nil),
		stepLine("meta", "m", valueT0.Add(time.Minute), map[string]any{"isMeta": true}),
		stepLine("main-1", "m", valueT0.Add(2*time.Minute), nil),
	}, []string{
		subagentLine("sub-1", "m", valueT0.Add(3*time.Minute)),
		subagentLine("sub-1", "m", valueT0.Add(4*time.Minute)),
		subagentLine("main-1", "m", valueT0.Add(5*time.Minute)),
		subagentLine("sub-synthetic", "<synthetic>", valueT0.Add(6*time.Minute)),
	})
	steps, err := readSteps(root, time.Time{}, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	if ids := strings.Join(stepIDs(steps), ","); ids != "main-1,sub-1" {
		t.Fatalf("steps = %s, want main-1,sub-1", ids)
	}
}

func TestReadStepsReturnsCompactionBoundaries(t *testing.T) {
	boundary, _ := json.Marshal(map[string]any{"type": "system", "subtype": "compact_boundary", "timestamp": valueT0.Add(time.Minute),
		"sessionId": "s1", "cwd": "/work", "gitBranch": "feat/x", "content": "Conversation compacted"})
	root := stepsRoot(t, []string{stepLine("main-1", "m", valueT0, nil), string(boundary), stepLine("main-2", "m", valueT0.Add(2*time.Minute), nil)}, nil)
	steps, err := readSteps(root, time.Time{}, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	if len(steps) != 3 || !steps[1].boundary || steps[1].cost != (apiCost{}) || !steps[1].at.Equal(valueT0.Add(time.Minute)) || steps[1].session != "s1" {
		t.Fatalf("steps = %+v, want a cost-free boundary between two calls", steps)
	}
	if steps[0].boundary || steps[2].boundary {
		t.Fatalf("calls marked as boundaries: %+v", steps)
	}
	report, err := app{state: t.TempDir()}.measureValue(7, valueT0.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if report.PricedSessions != 1 || *report.SessionUSD.Mean != 2 || len(report.Models) != 1 || report.Models[0].Steps != 2 {
		t.Fatalf("boundary counted as a step: %+v %+v", report.SessionUSD, report.Models)
	}
}

func TestReadStepsReturnsOnlyStepsInsideWindow(t *testing.T) {
	root := stepsRoot(t, []string{
		stepLine("before", "m", valueT0.Add(-time.Nanosecond), nil),
		stepLine("first", "m", valueT0, nil),
		stepLine("end", "m", valueT0.Add(time.Hour), nil),
	}, []string{
		subagentLine("sub-inside", "m", valueT0.Add(time.Minute)),
		subagentLine("sub-after", "m", valueT0.Add(2*time.Hour)),
	})
	steps, err := readSteps(root, valueT0, valueT0.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if ids := strings.Join(stepIDs(steps), ","); ids != "first,sub-inside" {
		t.Fatalf("steps = %s, want first,sub-inside", ids)
	}
}

func TestValueCLIPrintsModelTable(t *testing.T) {
	stepsRoot(t, []string{stepLine("main-1", "m", time.Now().Add(-time.Hour), nil)}, []string{subagentLine("sub-1", "unpriced", time.Now().Add(-time.Minute))})
	var out, table bytes.Buffer
	if err := (app{state: t.TempDir()}).valueCLI([]string{"7"}, &out, &table); err != nil {
		t.Fatal(err)
	}
	var report valueReport
	if err := json.Unmarshal(out.Bytes(), &report); err != nil {
		t.Fatalf("stdout is not the JSON report: %v\n%s", err, out.String())
	}
	if len(report.Models) != 2 {
		t.Fatalf("models = %+v", report.Models)
	}
	text := table.String()
	for _, want := range []string{"MODEL", "STEPS", "PRICED", "UNKNOWN", "USD", "m", "unpriced", "100%", "1.00"} {
		if !strings.Contains(text, want) {
			t.Fatalf("table lacks %q:\n%s", want, text)
		}
	}
}
