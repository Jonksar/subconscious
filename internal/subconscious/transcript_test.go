package subconscious

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// stepLine is one hand-written host line for a model call that costs exactly
// $1 at valueBook when the model is "m".
func stepLine(id, model string, at time.Time, extra map[string]any) string {
	row := map[string]any{
		"type": "assistant", "timestamp": at, "cwd": "/work", "gitBranch": "feat/x",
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
	steps, _, err := readSteps(root, time.Time{}, time.Time{})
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
	if models := modelTable(steps); len(models) != 1 || models[0] != (modelSpend{Model: "m", Steps: 2, Priced: 2, UnknownShare: 0, USD: 2}) {
		t.Fatalf("models = %+v", models)
	}
}

func TestReadStepsKeepsUnpricedModelsUnknown(t *testing.T) {
	root := stepsRoot(t, []string{stepLine("main-1", "m", valueT0, nil)}, []string{subagentLine("sub-1", "unpriced", valueT0.Add(time.Minute))})
	steps, _, err := readSteps(root, time.Time{}, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	if len(steps) != 2 || steps[1].model != "unpriced" || steps[1].cost.known || steps[1].cost.usd != 0 {
		t.Fatalf("steps = %+v, want the unpriced step unknown", steps)
	}
	want := []modelSpend{{Model: "m", Steps: 1, Priced: 1, UnknownShare: 0, USD: 1}, {Model: "unpriced", Steps: 1, Priced: 0, UnknownShare: 1, USD: 0}}
	if models := modelTable(steps); len(models) != 2 || models[0] != want[0] || models[1] != want[1] {
		t.Fatalf("models = %+v, want %+v", models, want)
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
	steps, _, err := readSteps(root, time.Time{}, time.Time{})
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
	steps, _, err := readSteps(root, time.Time{}, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	if len(steps) != 3 || !steps[1].boundary || steps[1].cost != (apiCost{}) || !steps[1].at.Equal(valueT0.Add(time.Minute)) || steps[1].session != "s1" {
		t.Fatalf("steps = %+v, want a cost-free boundary between two calls", steps)
	}
	if steps[0].boundary || steps[2].boundary {
		t.Fatalf("calls marked as boundaries: %+v", steps)
	}
	if models := modelTable(steps); len(models) != 1 || models[0].Steps != 2 || models[0].USD != 2 {
		t.Fatalf("boundary counted as a step: %+v", models)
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
	steps, _, err := readSteps(root, valueT0, valueT0.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if ids := strings.Join(stepIDs(steps), ","); ids != "first,sub-inside" {
		t.Fatalf("steps = %s, want first,sub-inside", ids)
	}
}

func writeLines(t *testing.T, root, rel string, lines ...string) string {
	t.Helper()
	path := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestReadStepsReadsWorkflowSubagentsAtAnyDepth(t *testing.T) {
	root := stepsRoot(t, []string{stepLine("main-1", "m", valueT0, nil)}, nil)
	workflow := stepLine("wf-1", "m", valueT0.Add(time.Minute), map[string]any{"isSidechain": true, "agentId": "y"})
	writeLines(t, root, "p/s1/subagents/workflows/wf_1/agent-y.jsonl", workflow)
	writeLines(t, root, "p/s1/subagents/workflows/wf_1/journal.jsonl", stepLine("journal-1", "m", valueT0.Add(2*time.Minute), nil))
	steps, coverage, err := readSteps(root, time.Time{}, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	if ids := strings.Join(stepIDs(steps), ","); ids != "main-1,wf-1" {
		t.Fatalf("steps = %s, want main-1,wf-1", ids)
	}
	if wf := steps[1]; wf.session != "s1" || wf.transcript != filepath.Join(root, "p", "s1.jsonl") || wf.agentID != "y" || !wf.cost.known {
		t.Fatalf("workflow step = %+v, want a priced step of session s1", wf)
	}
	if coverage.MainFiles != 1 || coverage.SubagentFiles != 1 {
		t.Fatalf("coverage = %+v, want one main and one subagent file", coverage)
	}
}

// advisorUsage is a call whose usage has two "message" iterations on the
// step's model and one advisor iteration on another model.
func advisorUsage(lastOutput int) map[string]any {
	return map[string]any{
		"input_tokens": 4, "output_tokens": 969, "cache_read_input_tokens": 328972, "cache_creation_input_tokens": 4628,
		"cache_creation": map[string]any{"ephemeral_5m_input_tokens": 872, "ephemeral_1h_input_tokens": 3756}, "service_tier": "standard",
		"iterations": []map[string]any{
			{"type": "message", "input_tokens": 2, "output_tokens": 308, "cache_read_input_tokens": 162608, "cache_creation_input_tokens": 3756,
				"cache_creation": map[string]any{"ephemeral_5m_input_tokens": 0, "ephemeral_1h_input_tokens": 3756}},
			{"type": "advisor_message", "model": "advisor", "input_tokens": 170316, "output_tokens": 2844, "cache_read_input_tokens": 0, "cache_creation_input_tokens": 0},
			{"type": "message", "input_tokens": 2, "output_tokens": lastOutput, "cache_read_input_tokens": 166364, "cache_creation_input_tokens": 872,
				"cache_creation": map[string]any{"ephemeral_5m_input_tokens": 872, "ephemeral_1h_input_tokens": 0}},
		},
	}
}

var advisorBook = priceBook{Schema: 1, Rates: append(slices.Clone(valueBook.Rates),
	priceRate{Model: "advisor", Version: "v1", Effective: "2026-01-01", Basis: "api", Input: 3, CacheRead: .3, CacheWrite: 3.75, CacheWrite1h: usdPtr(6), Output: 15})}

func TestPriceStepPricesEachIterationAtItsOwnModel(t *testing.T) {
	raw, _ := json.Marshal(advisorUsage(661))
	cost, read, write, parts := priceStep("m", valueT0, raw, advisorBook)
	first := (2 + 162608*.1 + 3756*2 + 308*5.0) / 1e6
	last := (2 + 166364*.1 + 872*1.25 + 661*5.0) / 1e6
	advisor := (170316*3 + 2844*15.0) / 1e6
	if !cost.known || !near(cost.usd, first+last+advisor) {
		t.Fatalf("cost = %+v, want %v", cost, first+last+advisor)
	}
	if !read.known || !near(read.usd, .1/1e6) || write.known {
		t.Fatalf("attention rates = %+v %+v, want the main model's read rate and no single write rate", read, write)
	}
	want := []stepPart{{"m", apiCost{first, true}}, {"advisor", apiCost{advisor, true}}, {"m", apiCost{last, true}}}
	if len(parts) != 3 {
		t.Fatalf("parts = %+v", parts)
	}
	for i := range want {
		if parts[i].model != want[i].model || parts[i].cost.known != want[i].cost.known || !near(parts[i].cost.usd, want[i].cost.usd) {
			t.Fatalf("part %d = %+v, want %+v", i, parts[i], want[i])
		}
	}

	if cost, _, _, parts := priceStep("m", valueT0, raw, valueBook); cost.known || cost.usd != 0 || len(parts) != 3 || parts[1].cost.known || !parts[0].cost.known {
		t.Fatalf("unpriced advisor: cost = %+v parts = %+v, want unknown with only the advisor part unknown", cost, parts)
	}
	// The host's top-level cache split covers only the first call of a step.
	// The per-call entries still add up to the totals, so the step is priced
	// from them and costs the same.
	hostShape := advisorUsage(661)
	hostShape["cache_creation"] = map[string]any{"ephemeral_5m_input_tokens": 0, "ephemeral_1h_input_tokens": 3756}
	rawHost, _ := json.Marshal(hostShape)
	if got, read, write, parts := priceStep("m", valueT0, rawHost, advisorBook); !got.known || !near(got.usd, first+last+advisor) ||
		!read.known || !near(read.usd, .1/1e6) || write.known || len(parts) != 3 || !parts[2].cost.known {
		t.Fatalf("first-call-only split: cost = %+v read = %+v write = %+v parts = %+v, want %v", got, read, write, parts, first+last+advisor)
	}
	// Without per-call entries that account for the cache writes, it stays unknown.
	delete(hostShape, "iterations")
	rawBare, _ := json.Marshal(hostShape)
	if got, _, _, _ := priceStep("m", valueT0, rawBare, advisorBook); got.known {
		t.Fatalf("a cache split that does not add up was priced without per-call entries: %+v", got)
	}
	mismatch, _ := json.Marshal(advisorUsage(660))
	if cost, _, _, _ := priceStep("m", valueT0, mismatch, advisorBook); cost.known {
		t.Fatalf("iterations that do not sum to the usage were priced: %+v", cost)
	}
}

func TestReadStepsUnidentifiedAdvisorRemainsUnknown(t *testing.T) {
	usage := advisorUsage(661)
	iterations := usage["iterations"].([]map[string]any)
	delete(iterations[1], "model")
	line := stepLine("advisor-without-model", "m", valueT0, map[string]any{"message": map[string]any{
		"id": "advisor-without-model", "model": "m", "usage": usage}})
	root := stepsRoot(t, []string{line}, nil)
	steps, _, err := readSteps(root, time.Time{}, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	if len(steps) != 1 || steps[0].cost.known {
		t.Fatalf("unidentified advisor was priced: %+v", steps)
	}
	byModel := map[string]modelSpend{}
	for _, row := range modelTable(steps) {
		byModel[row.Model] = row
	}
	parent, unknown := byModel["m"], byModel[""]
	if len(byModel) != 2 || parent.Priced != 1 || !near(parent.USD, .0463482) || unknown.Steps != 1 || unknown.Priced != 0 || unknown.UnknownShare != 1 {
		t.Fatalf("model spend attributed unidentified advisor to parent: %+v", byModel)
	}
}

func TestPriceStepPricesMixedCacheWritesExactly(t *testing.T) {
	raw, _ := json.Marshal(map[string]any{"input_tokens": 4, "output_tokens": 969, "cache_read_input_tokens": 328972, "cache_creation_input_tokens": 4628,
		"cache_creation": map[string]any{"ephemeral_5m_input_tokens": 872, "ephemeral_1h_input_tokens": 3756}})
	cost, _, _, parts := priceStep("m", valueT0, raw, valueBook)
	want := (4 + 328972*.1 + 872*1.25 + 3756*2 + 969*5.0) / 1e6
	if !cost.known || !near(cost.usd, want) || len(parts) != 1 || parts[0].model != "m" {
		t.Fatalf("cost = %+v parts = %+v, want %v", cost, parts, want)
	}
}

func TestModelTableAttributesAdvisorSpend(t *testing.T) {
	message := map[string]any{"id": "main-1", "model": "m", "content": "working", "usage": advisorUsage(661)}
	root := stepsRoot(t, []string{stepLine("main-1", "m", valueT0, map[string]any{"message": message})}, nil)
	if err := writeJSON(os.Getenv("SUBCONSCIOUS_PRICE_CARD"), advisorBook); err != nil {
		t.Fatal(err)
	}
	steps, coverage, err := readSteps(root, time.Time{}, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	models := modelTable(steps)
	if len(models) != 2 || models[0].Model != "advisor" || models[0].Steps != 1 || models[0].Priced != 1 ||
		!near(models[0].USD, (170316*3+2844*15.0)/1e6) || models[1].Model != "m" || models[1].Steps != 1 || models[1].Priced != 1 {
		t.Fatalf("models = %+v, want advisor spend under its own model", models)
	}
	if coverage.Steps != 1 || coverage.MainFiles != 1 {
		t.Fatalf("coverage = %+v", coverage)
	}
}

func TestReadStepsAccountsForEveryAssistantLine(t *testing.T) {
	root := stepsRoot(t, []string{
		stepLine("kept", "m", valueT0, nil),
		stepLine("side", "m", valueT0, map[string]any{"isSidechain": true}),
		stepLine("meta", "m", valueT0, map[string]any{"isMeta": true}),
		stepLine("synthetic", "<synthetic>", valueT0, nil),
		stepLine("", "m", valueT0, nil),
		stepLine("kept", "m", valueT0, nil),
		stepLine("untimed", "m", time.Time{}, nil),
		stepLine("late", "m", valueT0.Add(2*time.Hour), nil),
		stepLine("no-usage", "m", valueT0, map[string]any{"message": map[string]any{"id": "no-usage", "model": "m", "content": "working"}}),
		"{not json",
		`{"type":"user","message":{"content":"hello"}}`,
	}, []string{subagentLine("sub", "m", valueT0.Add(time.Minute))})
	unreadable := writeLines(t, root, "p/s1/subagents/agent-locked.jsonl", subagentLine("locked", "m", valueT0))
	if err := os.Chmod(unreadable, 0); err != nil {
		t.Fatal(err)
	}
	steps, c, err := readSteps(root, valueT0, valueT0.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if ids := strings.Join(stepIDs(steps), ","); ids != "kept,no-usage,sub" {
		t.Fatalf("steps = %s", ids)
	}
	if steps[1].cost.known {
		t.Fatalf("a step without usage was priced: %+v", steps[1])
	}
	want := skipCounts{Synthetic: 1, Meta: 1, RepeatedID: 1, Sidechain: 1, NoID: 1, NoTimestamp: 1, OutsideWindow: 1}
	if c.Skipped != want || c.NoUsage != 1 || c.BadLines != 1 || c.Steps != 3 || c.MainFiles != 1 || c.SubagentFiles != 2 ||
		len(c.Unreadable) != 1 || c.Unreadable[0] != unreadable {
		t.Fatalf("coverage = %+v", c)
	}
	if c.AssistantLines != c.Steps+c.Skipped.total() {
		t.Fatalf("assistant lines %d != steps %d + skipped %d", c.AssistantLines, c.Steps, c.Skipped.total())
	}
}

// A forked session's file opens with a copy of its parent's lines. They are
// the parent's steps and are counted once, in the parent's file.
func TestReadStepsCountsAForksCopiedHistoryOnce(t *testing.T) {
	at := valueT0.Add(time.Minute)
	own := map[string]any{"sessionId": "s1"}
	parent := []string{stepLine("m1", "m", at, own), stepLine("m2", "m", at.Add(time.Minute), own)}
	root := stepsRoot(t, parent, nil)
	fork := append(slices.Clone(parent), stepLine("m3", "m", at.Add(2*time.Minute), map[string]any{"sessionId": "fork"}))
	if err := os.WriteFile(filepath.Join(root, "p", "fork.jsonl"), []byte(strings.Join(fork, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	steps, coverage, err := readSteps(root, valueT0, valueT0.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	bySession := map[string]int{}
	for _, st := range steps {
		bySession[st.session]++
	}
	if len(steps) != 3 || bySession["s1"] != 2 || bySession["fork"] != 1 || coverage.Skipped.Copied != 2 {
		t.Fatalf("steps by session = %v, copied %d", bySession, coverage.Skipped.Copied)
	}
	if coverage.AssistantLines != len(steps)+coverage.Skipped.total() {
		t.Fatalf("%d lines are not %d steps + %d skipped", coverage.AssistantLines, len(steps), coverage.Skipped.total())
	}
	// With the parent's file gone, the copy is the only record and counts.
	if err := os.Remove(filepath.Join(root, "p", "s1.jsonl")); err != nil {
		t.Fatal(err)
	}
	if steps, _, _ := readSteps(root, valueT0, valueT0.Add(time.Hour)); len(steps) != 3 {
		t.Fatalf("%d steps once the parent's file is gone, want 3", len(steps))
	}
}
