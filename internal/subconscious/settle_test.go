package subconscious

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
)

// Settlement fixtures: hand-written ledger rows and transcripts. Every step is
// priced at valueBook's input rate of $1 per million tokens, so a step's
// input_tokens is its cost in micro-dollars.

const (
	settleT = 1_800_000_000.0
	day     = 86400.0
	week    = 7 * day
)

var (
	taskA = taskOfBranch("", "/r", "feat/a", "main").id()
	taskB = taskOfBranch("", "/r", "feat/b", "main").id()
	taskC = taskOfBranch("", "/r", "feat/c", "main").id()
)

type settleFixture struct {
	t     *testing.T
	a     app
	root  string
	clock float64
	files map[string][]string
}

func newSettleFixture(t *testing.T) *settleFixture {
	t.Helper()
	f := &settleFixture{t: t, a: app{state: t.TempDir()}, root: t.TempDir(), clock: settleT + 9*day, files: map[string][]string{}}
	f.a.now = func() float64 { return f.clock }
	card := filepath.Join(t.TempDir(), "rates.json")
	if err := writeJSON(card, valueBook); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SUBCONSCIOUS_TRANSCRIPTS", f.root)
	t.Setenv("SUBCONSCIOUS_PRICE_CARD", card)
	t.Setenv("SUBCONSCIOUS_WORKSPACE_GROUP", "")
	return f
}

func (f *settleFixture) rows(rows ...map[string]any) {
	f.t.Helper()
	checkinRows(f.t, filepath.Join(f.a.state, "ledger.jsonl"), rows...)
}

// step adds one main-agent step; agent names a subagent of the session.
func (f *settleFixture) step(session, agent, id string, at float64, branch string, usd float64, model string) {
	f.toolStep(session, agent, id, at, branch, usd, model, "")
}

// toolStep is a step whose message holds a tool_use block with id toolID,
// written on a second line under the same message id, as the host does.
func (f *settleFixture) toolStep(session, agent, id string, at float64, branch string, usd float64, model, toolID string) {
	path := filepath.Join(f.root, "p", session+".jsonl")
	if agent != "" {
		path = filepath.Join(f.root, "p", session, "subagents", "agent-"+agent+".jsonl")
	}
	line, _ := json.Marshal(map[string]any{
		"type": "assistant", "timestamp": time.Unix(0, int64(at*1e9)).UTC(), "sessionId": session,
		"cwd": "/r/wt-" + strings.TrimPrefix(branch, "feat/"), "gitBranch": branch, "isSidechain": agent != "", "agentId": agent,
		"message": map[string]any{"id": id, "model": model, "content": []any{},
			"usage": map[string]any{"input_tokens": int64(math.Round(usd * 1e6)), "output_tokens": 0}},
	})
	f.files[path] = append(f.files[path], string(line))
	if toolID != "" {
		line, _ = json.Marshal(map[string]any{
			"type": "assistant", "timestamp": time.Unix(0, int64(at*1e9)).UTC(), "sessionId": session,
			"cwd": "/r/wt-" + strings.TrimPrefix(branch, "feat/"), "gitBranch": branch, "isSidechain": agent != "", "agentId": agent,
			"message": map[string]any{"id": id, "model": model, "content": []any{map[string]any{"type": "tool_use", "id": toolID, "name": "Bash", "input": map[string]any{}}},
				"usage": map[string]any{"input_tokens": int64(math.Round(usd * 1e6)), "output_tokens": 0}},
		})
		f.files[path] = append(f.files[path], string(line))
	}
}

func (f *settleFixture) flush() {
	f.t.Helper()
	for path, lines := range f.files {
		contractFile(f.t, path, strings.Join(lines, "\n")+"\n")
	}
}

func (f *settleFixture) settle(dryRun bool, runner commandRunner) (settleRun, string) {
	f.t.Helper()
	f.flush()
	var out bytes.Buffer
	run, err := f.a.settle(settleOptions{dryRun: dryRun, runner: runner}, &out)
	if err != nil {
		f.t.Fatal(err)
	}
	return run, out.String()
}

func bill(usd float64) []map[string]any {
	return []map[string]any{{"usd": usd, "rate": valueBook.Rates[0]}}
}

func taskStarted(id, branch string, at float64, session string) map[string]any {
	return map[string]any{"event": "task_started", "task": id, "kind": "branch", "workspace": "/r", "repo": "/r",
		"branch": branch, "base": "main", "head": "h0", "session": session, "at": at}
}

func taskSeen(id, session string, segment int, at float64) map[string]any {
	return map[string]any{"event": "task_seen", "task": id, "session": session, "segment": segment, "at": at}
}

func segmentStarted(session string, segment int, at float64) map[string]any {
	return map[string]any{"event": "segment_started", "session": session, "segment": segment, "cause": "startup", "at": at}
}

func eligible(cluster, agent, stimulus string, withheld bool, at float64) map[string]any {
	return map[string]any{"event": "rule_eligible", "cluster": cluster, "agent": agent, "stimulus": stimulus, "task": taskA,
		"period": 1, "arm": withheld, "withhold_p": 0.3, "draw": 0.5, "level": "full", "watched": true, "cohort": []string{taskA}, "at": at}
}

func started(job, agent, stimulus, word, group string, at float64) map[string]any {
	row := map[string]any{"event": "started", "job": job, "session": "s1", "agent": agent, "stimulus": stimulus, "group": group, "at": at}
	if word != "" {
		row["word"] = word
	}
	return row
}

func attempt(phase, job, id string, at, usd float64) []map[string]any {
	return []map[string]any{
		{"event": "utility_attempt_started", "phase": phase, "job": job, "attempt_id": id, "at": at},
		{"event": "utility_attempt_finished", "phase": phase, "job": job, "attempt_id": id, "priced_calls": bill(usd), "at": at + 10},
	}
}

// restPullRequests answers checkAcceptance's GitHub REST calls from pull
// requests written in the fixtures' shape (createdAt, mergedAt, headRefOid,
// commits): the list call gets each pull request numbered from 1, and a
// commits call gets that pull request's commits.
func restPullRequests(call, metadata string) []byte {
	var prs []struct {
		CreatedAt  string          `json:"createdAt"`
		MergedAt   json.RawMessage `json:"mergedAt"`
		HeadRefOID string          `json:"headRefOid"`
		Commits    []struct {
			OID    string         `json:"oid"`
			Author map[string]any `json:"author"`
		} `json:"commits"`
	}
	if json.Unmarshal([]byte(metadata), &prs) != nil {
		return []byte(metadata)
	}
	answer := []map[string]any{}
	for i, pr := range prs {
		if strings.Contains(call, fmt.Sprintf("/pulls/%d/commits ", i+1)) {
			for _, commit := range pr.Commits {
				answer = append(answer, map[string]any{"sha": commit.OID, "commit": map[string]any{"author": commit.Author}})
			}
		} else if !strings.Contains(call, "/commits ") {
			answer = append(answer, map[string]any{"number": i + 1, "created_at": pr.CreatedAt, "merged_at": pr.MergedAt, "head": map[string]any{"sha": pr.HeadRefOID}})
		}
	}
	raw, _ := json.Marshal(answer)
	return raw
}

// fakeRunner answers git and gh: feat/a was merged at T+3 days, nothing else.
type fakeRunner struct{ calls []string }

func (r *fakeRunner) run(dir string, timeout time.Duration, name string, args ...string) ([]byte, int, error) {
	call := name + " " + strings.Join(args, " ")
	r.calls = append(r.calls, call)
	switch {
	case strings.Contains(call, "remote.origin.url"):
		return []byte("git@github.com:o/r.git\n"), 0, nil
	case strings.Contains(call, " head=o:feat/a "):
		return restPullRequests(call, fmt.Sprintf(`[{"createdAt":%q,"mergedAt":%q,"headRefOid":"h0","commits":[{"oid":"h0"}]}]`,
			time.Unix(int64(settleT), 0).UTC().Format(time.RFC3339), time.Unix(int64(settleT+3*day), 0).UTC().Format(time.RFC3339))), 0, nil
	case strings.HasPrefix(call, "gh "):
		return restPullRequests(call, fmt.Sprintf(`[{"createdAt":%q,"mergedAt":null,"headRefOid":"h0","commits":[{"oid":"h0"}]}]`,
			time.Unix(int64(settleT), 0).UTC().Format(time.RFC3339))), 0, nil
	}
	return nil, -1, fmt.Errorf("unexpected %s", call)
}

// ruleFixture: one cluster C in session s1 opened by task A at T+10. Three rules
// become eligible at T+100: research/prompt and third/turns delivered,
// other/word:x withheld. Task B starts late, at T+2 days.
func ruleFixture(t *testing.T) (*settleFixture, string) { return ruleFixtureWith(t, true) }

// ruleFixtureWith leaves out j1's judging when judged is false.
func ruleFixtureWith(t *testing.T, judged bool) (*settleFixture, string) {
	f := newSettleFixture(t)
	c := clusterID("s1", 1, settleT+10)
	f.rows(segmentStarted("s1", 1, settleT), taskStarted(taskA, "feat/a", settleT+10, "s1"), taskSeen(taskA, "s1", 1, settleT+10),
		map[string]any{"event": "cluster_started", "cluster": c, "session": "s1", "segment": 1, "period": 1, "holdout": false,
			"tasks": []string{taskA}, "workspace": "/r", "at": settleT + 10},
		map[string]any{"event": "task_admitted", "cluster": c, "task": taskA, "group": "open", "at": settleT + 10},
		eligible(c, "research", "prompt", false, settleT+100), eligible(c, "other", "word:x", true, settleT+100),
		eligible(c, "third", "turns", false, settleT+100),
		started("j1", "research", "prompt", "", "g1", settleT+100),
		map[string]any{"event": "finished", "job": "j1", "note": "n", "priced_calls": bill(.10), "at": settleT + 110})
	f.rows(attempt("binding", "j1", "b1", settleT+120, .04)...)
	if judged {
		f.rows(attempt("judge", "j1", "k1", settleT+3600, .02)...)
	}
	f.rows(started("j2", "research", "prompt", "", "g2", settleT+150), started("j3", "other", "word", "x", "g2", settleT+150),
		started("j4", "third", "turns", "", "g2", settleT+150),
		map[string]any{"event": "finished", "job": "j2", "note": "n", "priced_calls": bill(.05), "at": settleT + 155},
		map[string]any{"event": "finished", "job": "j3", "note": "n", "priced_calls": bill(.08), "at": settleT + 155},
		map[string]any{"event": "finished", "job": "j4", "note": "n", "priced_calls": bill(.04), "at": settleT + 155},
		map[string]any{"event": "withheld", "job": "j3", "at": settleT + 160})
	f.rows(attempt("binding", "j2", "b2", settleT+170, .06)...)
	f.rows(taskStarted(taskB, "feat/b", settleT+2*day, "s1"), taskSeen(taskB, "s1", 1, settleT+2*day),
		map[string]any{"event": "task_admitted", "cluster": c, "task": taskB, "group": "late", "at": settleT + 2*day})
	f.step("s1", "", "m0", settleT+5, "main", .50, "m") // before the cluster starts
	f.step("s1", "", "m1", settleT+20, "feat/a", 1, "m")
	f.step("s1", "", "m2", settleT+200, "feat/a", 2, "m")
	f.step("s1", "", "m3", settleT+2*day+60, "feat/b", .25, "m")
	f.step("s1", "", "m4", settleT+4*day, "feat/a", .75, "m") // fix-up after the merge at T+3 days
	f.step("s1", "", "m5", settleT+week+50, "feat/a", 3, "m") // after the system window, inside the rule windows
	return f, c
}

func outcomesBy(rows []map[string]any) map[string]map[string]any {
	result := map[string]map[string]any{}
	for _, row := range rows {
		if row["event"] == "outcome_settled" {
			agent, _ := row["agent"].(string)
			result[row["kind"].(string)+" "+agent] = row
		}
	}
	return result
}

func settleNear(t *testing.T, what string, got any, want float64) {
	t.Helper()
	v, ok := got.(float64)
	if !ok || math.Abs(v-want) > 1e-9 {
		t.Errorf("%s = %v, want %.2f", what, got, want)
	}
}

func TestSettleCompleteSystemAndRuleWindows(t *testing.T) {
	f, c := ruleFixture(t)
	runner := &fakeRunner{}
	run, _ := f.settle(false, runner)
	got := outcomesBy(run.rows)
	if len(run.rows) != 10 || len(got) != 8 {
		t.Fatalf("rows = %d, outcomes = %d: %v", len(run.rows), len(got), run.rows)
	}
	sys := got["system_cost "]
	// System window [T+10, T+7d+10): m1 1.00 + m2 2.00 + m3 0.25 + m4 0.75 = 4.00; m0 is
	// before the start, m5 after the end. The cohort (A) is 4.00 - 0.25 = 3.75. B started
	// late, so later_tasks = 1. Spend: research .10+.05+.08+.04, binding .04+.06, judging .02 = .39.
	if sys["status"] != statusComplete || sys["cluster"] != c {
		t.Fatalf("system = %v", sys)
	}
	settleNear(t, "system usd", sys["usd"], 4.00)
	settleNear(t, "system cohort", sys["cohort_usd"], 3.75)
	settleNear(t, "system spend", sys["spend_usd"], .39)
	settleNear(t, "system later", sys["later_tasks"], 1)
	// Rule window [T+100, T+7d+100): m2 2 + m3 .25 + m4 .75 + m5 3 = 6.00; cohort 5.75;
	// before eligibility m1 = 1.00.
	for _, agent := range []string{"research", "other", "third"} {
		rule := got["rule_cost "+agent]
		settleNear(t, agent+" usd", rule["usd"], 6.00)
		settleNear(t, agent+" cohort", rule["cohort_usd"], 5.75)
		settleNear(t, agent+" pre", rule["pre_usd"], 1.00)
		settleNear(t, agent+" watching", rule["watching_usd"], 0)
		settleNear(t, agent+" later", rule["later_tasks"], 1)
	}
	// research/prompt, delivered: research .10 + .05, binding g1 .04 alone and half of g2's .06
	// (g2 handled research and third; other's note was withheld) = .22; judging .02 is learning.
	settleNear(t, "research operating", got["rule_cost research"]["operating_usd"], .22)
	settleNear(t, "research learning", got["rule_cost research"]["learning_usd"], .02)
	// third/turns, delivered: research .04 + half of .06 = .07; no judging: a known 0.
	settleNear(t, "third operating", got["rule_cost third"]["operating_usd"], .07)
	settleNear(t, "third learning", got["rule_cost third"]["learning_usd"], 0)
	// other/word:x, withheld: its research .08 is learning, operating is evaluation only (0).
	settleNear(t, "other operating", got["rule_cost other"]["operating_usd"], 0)
	settleNear(t, "other learning", got["rule_cost other"]["learning_usd"], .08)
	if got["rule_cost other"]["arm"] != armWithheld || got["rule_cost research"]["arm"] != armDelivered {
		t.Errorf("arms = %v, %v", got["rule_cost other"]["arm"], got["rule_cost research"]["arm"])
	}
	// A was merged at T+3 days, inside every window; the steps after it still count above.
	for _, kind := range []string{"system_acceptance ", "rule_acceptance research", "rule_acceptance other"} {
		if row := got[kind]; row["accepted"] != 1 || row["tasks"] != 1 || row["missing_tasks"] != 0 || row["status"] != statusComplete {
			t.Errorf("%s = %v", kind, row)
		}
	}
	checks := run.rows[:2]
	if checks[0]["task"] != taskA || checks[0]["accepted"] != true || checks[0]["source"] != "gh" ||
		checks[0]["covered_from"] != settleT+10 || checks[0]["accepted_at"] != settleT+3*day ||
		checks[1]["task"] != taskB || checks[1]["accepted"] != false || checks[1]["covered_to"] != settleT+9*day {
		t.Fatalf("acceptance = %v", checks)
	}
	for _, call := range runner.calls {
		if strings.Contains(call, "fetch") {
			t.Fatalf("ran %s", call)
		}
	}
	if _, err := f.a.readLedgerStrict(); err != nil {
		t.Fatalf("strict ledger read after settlement: %v", err)
	}
}

func TestSettleOutcomesFeedTheModel(t *testing.T) {
	f, _ := ruleFixture(t)
	f.settle(false, &fakeRunner{})
	rows, err := f.a.settleLedger()
	if err != nil {
		t.Fatal(err)
	}
	outcomes := settledOutcomes(rows)
	if len(outcomes) != 4 {
		t.Fatalf("outcomes = %+v", outcomes)
	}
	sys := outcomes[0]
	if !sys.system() || sys.Status != statusComplete || math.Abs(sys.USD-4) > 1e-9 || !sys.Spend.known ||
		math.Abs(sys.Spend.usd-.39) > 1e-9 || sys.Accepted != 1 || sys.Tasks != 1 {
		t.Fatalf("system = %+v", sys)
	}
	arms := map[string]string{}
	for _, o := range outcomes[1:] {
		arms[o.rule()] = o.Arm
		if !o.Operating.known || o.USD != 6 && math.Abs(o.USD-6) > 1e-9 {
			t.Errorf("rule = %+v", o)
		}
	}
	if arms["other/word:x"] != armWithheld || arms["research/prompt"] != armDelivered {
		t.Fatalf("arms = %v", arms)
	}
	if _, err := newModelDesign(outcomes); err != nil {
		t.Fatal(err)
	}
}

func TestSettleUnpricedStepMakesOutcomeMissing(t *testing.T) {
	f, _ := ruleFixture(t)
	f.files = map[string][]string{}
	f.step("s1", "", "m1", settleT+20, "feat/a", 1, "m")
	f.step("s1", "", "m3", settleT+2*day+60, "feat/b", .25, "unpriced-model")
	run, _ := f.settle(true, &fakeRunner{})
	got := outcomesBy(run.rows)
	for _, kind := range []string{"system_cost ", "rule_cost research", "rule_cost other"} {
		row := got[kind]
		if row["status"] != statusMissing || row["reason"] != "unpriced step m3" {
			t.Errorf("%s = %v", kind, row)
		}
		if _, ok := row["usd"]; ok {
			t.Errorf("%s carries usd %v", kind, row["usd"])
		}
	}
	// The rule's pre-eligibility cost (m1 alone) is still known.
	settleNear(t, "pre", got["rule_cost research"]["pre_usd"], 1)
	if got["system_acceptance "]["status"] != statusComplete {
		t.Errorf("acceptance = %v", got["system_acceptance "])
	}
}

func TestSettleUnattributedStepCountsInTheClusterNotTheCohort(t *testing.T) {
	f, _ := ruleFixture(t)
	f.step("s1", "", "m9", settleT+300, "feat/unknown", .10, "m")
	run, _ := f.settle(true, &fakeRunner{})
	row := outcomesBy(run.rows)["system_cost "]
	if row["status"] != statusComplete || row["cohort_usd"] != nil || row["later_tasks"] != nil {
		t.Fatalf("system = %v, want a known cost with unknown cohort cost and later tasks", row)
	}
	settleNear(t, "usd", row["usd"], 4.10)
}

func TestSettleSubagentStepCountsUnderItsOwnTask(t *testing.T) {
	f, c := ruleFixture(t)
	f.rows(taskStarted(taskC, "feat/c", settleT+250, "s1"), taskSeen(taskC, "s1", 1, settleT+250),
		map[string]any{"event": "task_admitted", "cluster": c, "task": taskC, "group": "started", "at": settleT + 250})
	f.step("s1", "ag1", "sub1", settleT+300, "feat/c", .50, "m")
	run, _ := f.settle(true, &fakeRunner{})
	sys := outcomesBy(run.rows)["system_cost "]
	// 4.00 + the subagent's 0.50; the cohort (A) is unchanged at 3.75; B and C started later.
	settleNear(t, "usd", sys["usd"], 4.50)
	settleNear(t, "cohort", sys["cohort_usd"], 3.75)
	settleNear(t, "later", sys["later_tasks"], 2)
	rows, _ := f.a.settleLedger()
	in, err := f.a.settleInput(rows, f.clock)
	if err != nil {
		t.Fatal(err)
	}
	x := newSettleIndex(in)
	for i, st := range x.in.steps {
		if st.id == "sub1" && (x.stepTask[i].task != taskC || x.clusterAt(st.session, seconds(st.at)) != c) {
			t.Fatalf("subagent step task %q cluster %q", x.stepTask[i].task, x.clusterAt(st.session, seconds(st.at)))
		}
	}
}

func TestSettleCollisionCensorsBothClusters(t *testing.T) {
	f := newSettleFixture(t)
	f.clock = settleT + day + 100
	c1, c2 := clusterID("s1", 1, settleT+10), clusterID("s2", 1, settleT+30)
	f.rows(segmentStarted("s1", 1, settleT), taskStarted(taskA, "feat/a", settleT+10, "s1"), taskSeen(taskA, "s1", 1, settleT+10),
		segmentStarted("s2", 1, settleT+20), taskStarted(taskB, "feat/b", settleT+30, "s2"), taskSeen(taskB, "s2", 1, settleT+30),
		taskSeen(taskA, "s2", 1, settleT+day))
	f.step("s1", "", "a1", settleT+50, "feat/a", 1, "m")
	f.step("s1", "", "a2", settleT+2*day, "feat/a", 5, "m") // after the collision
	f.step("s2", "", "b1", settleT+60, "feat/b", 2, "m")
	f.step("s2", "", "b2", settleT+day+10, "feat/a", 7, "m") // after the collision
	run, _ := f.settle(false, &fakeRunner{})
	var costs []map[string]any
	for _, row := range run.rows {
		if row["kind"] == "system_cost" {
			costs = append(costs, row)
		}
		if row["kind"] == "system_acceptance" && (row["status"] != statusMissing || row["missing_tasks"] != 1) {
			t.Errorf("an unaccepted task of a truncated window is missing: %v", row)
		}
	}
	// Both are cut at T+1 day: C1 has a1 = 1.00, C2 has b1 = 2.00.
	want := map[string]float64{c1: 1, c2: 2}
	if len(costs) != 2 {
		t.Fatalf("costs = %v", costs)
	}
	for _, row := range costs {
		w := row["window"].([]float64)
		if row["status"] != statusCensored || w[1] != settleT+day {
			t.Errorf("row = %v", row)
		}
		settleNear(t, "usd", row["usd"], want[row["cluster"].(string)])
	}
}

func TestSettleTwiceWritesNothingAndDryRunWritesNothing(t *testing.T) {
	f, _ := ruleFixture(t)
	f.flush()
	ledger := filepath.Join(f.a.state, "ledger.jsonl")
	before, _ := os.ReadFile(ledger)
	_, first := f.settle(true, &fakeRunner{})
	_, second := f.settle(true, &fakeRunner{})
	if first == "" || first != second {
		t.Fatalf("dry runs differ:\n%s\n%s", first, second)
	}
	if after, _ := os.ReadFile(ledger); !bytes.Equal(before, after) {
		t.Fatal("--dry-run wrote to the ledger")
	}
	run, _ := f.settle(false, &fakeRunner{})
	written, _ := os.ReadFile(ledger)
	if len(run.rows) != 10 {
		t.Fatalf("rows = %d", len(run.rows))
	}
	// The written outcomes are the dry run's outcome lines, byte for byte.
	for _, line := range strings.Split(strings.TrimSpace(first), "\n") {
		if strings.Contains(line, "outcome_settled") && !bytes.Contains(written, []byte(line)) {
			t.Fatalf("written outcome differs from the dry run: %s", line)
		}
	}
	runner := &fakeRunner{}
	again, out := f.settle(false, runner)
	if len(again.rows) != 0 || out != "" || len(runner.calls) != 0 {
		t.Fatalf("second settlement wrote %v, ran %v", again.rows, runner.calls)
	}
	if after, _ := os.ReadFile(ledger); !bytes.Equal(written, after) {
		t.Fatal("second settlement changed the ledger")
	}
}

func TestSettleMarksClusterFileSettled(t *testing.T) {
	f, c := ruleFixture(t)
	if err := f.a.writeState(f.a.clusterPath(c), cluster{ID: c, Closed: "complete"}); err != nil {
		t.Fatal(err)
	}
	f.settle(false, &fakeRunner{})
	var got cluster
	if err := readJSON(f.a.clusterPath(c), &got); err != nil || !got.Settled || got.SettleLogic != settleLogic {
		t.Fatalf("cluster = %+v, %v", got, err)
	}
}

func TestSettleWithoutRulesGivesSystemOutcomes(t *testing.T) {
	f := newSettleFixture(t)
	f.rows(segmentStarted("s1", 1, settleT), taskStarted(taskA, "feat/a", settleT+10, "s1"), taskSeen(taskA, "s1", 1, settleT+10))
	f.step("s1", "", "m1", settleT+20, "feat/a", 1.25, "m")
	run, _ := f.settle(true, &fakeRunner{})
	got := outcomesBy(run.rows)
	if len(got) != 2 {
		t.Fatalf("outcomes = %v", got)
	}
	settleNear(t, "usd", got["system_cost "]["usd"], 1.25)
	// No research ran: the spend is a known 0, not unknown.
	settleNear(t, "spend", got["system_cost "]["spend_usd"], 0)
	report, coverage, err := f.a.reconcileDaysCoverage(10)
	if err != nil {
		t.Fatal(err)
	}
	settleNear(t, "measured", report.Steps[bucketMeasured].USD, 1.25)
	if share := unmeasuredShare(coverage, report, nil); share == nil || *share != 0 {
		t.Fatalf("unmeasured spend share = %v, want 0", share)
	}
}

func TestReconcileBucketsSumToTotals(t *testing.T) {
	f, _ := ruleFixture(t)
	f.rows(segmentStarted("s1", 2, settleT+8*day),
		map[string]any{"event": "utility_attempt_started", "phase": "judge", "job": "j2", "attempt_id": "k9", "at": settleT + 200},
		map[string]any{"event": "utility_attempt_finished", "phase": "manual_research", "attempt_id": "x1", "priced_calls": bill(.01), "at": settleT + 300},
		map[string]any{"event": "inventor_call_finished", "phase": "succeeded", "attempt_id": "i1", "priced_calls": bill(.03), "at": settleT + 400})
	f.step("s1", "", "before", settleT-100, "feat/a", .10, "m")
	f.step("s1", "", "late", settleT+week+200, "feat/a", .40, "m")
	f.step("s1", "", "seg2", settleT+8*day+10, "feat/a", .30, "m")
	f.step("s9", "", "loose", settleT+300, "", .20, "m")
	f.flush()
	report, err := f.a.reconcileDays(10)
	if err != nil {
		t.Fatal(err)
	}
	// Steps: measured m1 1 + m2 2 + m3 .25 + m4 .75 + m5 3 = 7.00; outside m0 .50 + late .40;
	// unmeasured seg2 .30; no segment loose .20; before .10. Total 8.50 over 10 steps.
	want := map[string]float64{bucketMeasured: 7, bucketOutside: .90, bucketUnmeasured: .30, bucketNoSegment: .20, bucketBefore: .10}
	for bucket, usd := range want {
		if b := report.Steps[bucket]; b.Steps == 0 || math.Abs(b.USD-usd) > 1e-9 {
			t.Errorf("%s = %+v, want $%.2f", bucket, b, usd)
		}
	}
	if report.StepTotal.Steps != 10 || math.Abs(report.StepTotal.USD-8.5) > 1e-9 {
		t.Errorf("step total = %+v", report.StepTotal)
	}
	// Spend: operating research .10+.05+.04 and binding .04+.06 = .29; learning judging .02
	// and withheld research .08 = .10, plus one unfinished judge attempt of unknown cost;
	// no cluster: manual research .01 and inventor .03. Total priced .43.
	if b := report.Spend["operating"]; b == nil || math.Abs(b.USD-.29) > 1e-9 || b.UnknownCalls != 0 {
		t.Errorf("operating = %+v", b)
	}
	if b := report.Spend["learning"]; b == nil || math.Abs(b.USD-.10) > 1e-9 || b.UnknownCalls != 1 {
		t.Errorf("learning = %+v", b)
	}
	none := 0.0
	for bucket, b := range report.Spend {
		if strings.HasPrefix(bucket, "no cluster") {
			none += b.USD
		}
	}
	if math.Abs(none-.04) > 1e-9 || math.Abs(report.SpendTotal.USD-.43) > 1e-9 || report.SpendTotal.UnknownCalls != 1 {
		t.Errorf("no cluster $%.2f, total %+v", none, report.SpendTotal)
	}
	if report.Settled != 0 || len(report.Unsettled) != 1 {
		t.Errorf("settled %d, unsettled %v", report.Settled, report.Unsettled)
	}
	f.settle(false, &fakeRunner{})
	if report, err = f.a.reconcileDays(10); err != nil || report.Settled != 1 || len(report.Unsettled) != 0 {
		t.Fatalf("after settling: %+v, %v", report, err)
	}
}

func TestReconcileCountsUnfinishedResearchOnce(t *testing.T) {
	f, _ := ruleFixture(t)
	operating := started("unfinished-operating", "research", "prompt", "", "", settleT+300)
	learning := started("unfinished-learning", "other", "word", "x", "", settleT+300)
	outside := started("unfinished-outside", "research", "prompt", "", "", settleT+300)
	outside["session"] = "s9"
	afterWindow := started("unfinished-after", "research", "prompt", "", "", settleT+8*day)
	matched := started("matched", "research", "prompt", "", "", settleT+300)
	f.rows(operating, operating, learning, outside, afterWindow, matched, matched,
		map[string]any{"event": "finished", "job": "matched", "priced_calls": bill(.07), "at": settleT + 310},
		started("before-report", "research", "prompt", "", "", settleT-2*day),
		started("after-report", "research", "prompt", "", "", f.clock+1))
	f.flush()
	report, err := f.a.reconcileDays(10)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []struct {
		bucket  string
		calls   int
		unknown int
		usd     float64
	}{
		{"operating", 7, 1, .36},
		{"learning", 3, 1, .10},
		{"no cluster: research outside a cluster", 1, 1, 0},
		{"no cluster: research after the windows", 1, 1, 0},
	} {
		got := report.Spend[want.bucket]
		if got == nil || got.Calls != want.calls || got.UnknownCalls != want.unknown || !closeTo(got.USD, want.usd) {
			t.Errorf("%s = %+v, want %d rows, %d unknown, $%.2f", want.bucket, got, want.calls, want.unknown, want.usd)
		}
	}
	if report.SpendTotal.Calls != 12 || report.SpendTotal.UnknownCalls != 4 || !closeTo(report.SpendTotal.USD, .46) {
		t.Fatalf("spend total = %+v, want 12 rows, 4 unknown, $0.46", report.SpendTotal)
	}
}

func TestLedgerRowToleratesPlannedFieldTypes(t *testing.T) {
	var row ledgerRow
	if err := json.Unmarshal([]byte(`{"event":"rule_eligible","cohort":["a"],"cluster":"c","arm":true}`), &row); err != nil || row.Cluster != "c" ||
		len(row.CohortTasks) != 1 || row.Arm == nil || !*row.Arm {
		t.Fatalf("rule_eligible: %+v, %v", row, err)
	}
	row = ledgerRow{}
	if err := json.Unmarshal([]byte(`{"event":"outcome_settled","tasks":3,"cluster":"c","arm":"withheld"}`), &row); err != nil || row.Cluster != "c" ||
		row.TaskCount != 3 || row.Arm == nil || !*row.Arm {
		t.Fatalf("outcome_settled: %+v, %v", row, err)
	}
	if err := json.Unmarshal([]byte(`{"event":"inventor_run","cohort":"cache"}`), &row); err != nil || row.Cohort != "cache" {
		t.Fatalf("inventor cohort: %+v, %v", row, err)
	}
	if err := json.Unmarshal([]byte(`{"event":"started","tasks":3}`), &row); err == nil {
		t.Fatal("another event's mistyped field must stay an error")
	}
}

func TestHookStartsSettlementWithoutWaitingOrReadingLedger(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("needs a write-only file")
	}
	h := newHookHarness(t)
	var spawned []string
	previous := spawnSettle
	spawnSettle = func(a app, dir string) (int, error) {
		spawned = append(spawned, dir)
		return os.Getpid(), nil
	}
	t.Cleanup(func() { spawnSettle = previous })
	ledger := filepath.Join(h.a.state, "ledger.jsonl")
	contractFile(t, ledger, "")
	if err := os.Chmod(ledger, 0o200); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(ledger, 0o600) })
	if err := h.a.writeState(h.a.clusterPath("open"), cluster{ID: "open", AdmissionEnds: 4e9, WindowEnds: 4e9}); err != nil {
		t.Fatal(err)
	}
	hookRun(t, h.a, []string{"hook", "prompt"}, hookTestEvent("s1"))
	if len(spawned) != 0 {
		t.Fatalf("started settlement with no window ended: %v", spawned)
	}
	if err := h.a.writeState(h.a.clusterPath("done"), cluster{ID: "done", Closed: "complete"}); err != nil {
		t.Fatal(err)
	}
	stamp := filepath.Join(h.a.state, "running", ".settle-scan")
	_ = os.Remove(stamp)
	hookRun(t, h.a, []string{"hook", "prompt"}, hookTestEvent("s1"))
	if len(spawned) != 1 || spawned[0] != h.a.state {
		t.Fatalf("spawned = %v", spawned)
	}
	if pid, err := lockPID(filepath.Join(h.a.state, "running", settleLock)); err != nil || pid != os.Getpid() {
		t.Fatalf("settle lock pid %d, %v", pid, err)
	}
	// One at a time: a live settlement is not started again.
	_ = os.Remove(stamp)
	hookRun(t, h.a, []string{"hook", "tool"}, hookTestEvent("s1"))
	if len(spawned) != 1 {
		t.Fatalf("spawned again: %v", spawned)
	}
	for _, tc := range []struct {
		name   string
		logic  int
		launch bool
	}{
		{"missing", 0, true},
		{"legacy", 1, true},
		{"current", settleLogic, false},
		{"future", settleLogic + 1, false},
	} {
		_ = os.Remove(stamp)
		_ = os.Remove(filepath.Join(h.a.state, "running", settleLock))
		if err := h.a.writeState(h.a.clusterPath("done"), cluster{ID: "done", Closed: "complete", Settled: true, SettleLogic: tc.logic}); err != nil {
			t.Fatal(err)
		}
		want := len(spawned)
		if tc.launch {
			want++
		}
		hookRun(t, h.a, []string{"hook", "prompt"}, hookTestEvent("s1"))
		if len(spawned) != want {
			t.Fatalf("%s marker: spawned = %v, want %d launches", tc.name, spawned, want)
		}
	}
}

func TestHookRetriesLegacySettlementUntilPendingSpendFinishes(t *testing.T) {
	for _, logic := range []int{0, 1} {
		t.Run(fmt.Sprint(logic), func(t *testing.T) {
			f := newSettleFixture(t)
			c := clusterID("s1", 1, settleT+10)
			contextTask := taskOfBranch("s1", "", "", "").id()
			start := taskStarted(contextTask, "", settleT+10, "s1")
			start["kind"] = "context"
			f.rows(segmentStarted("s1", 1, settleT), start, taskSeen(contextTask, "s1", 1, settleT+10),
				started("pending", "research", "prompt", "", "", settleT+20),
				map[string]any{"event": "outcome_settled", "kind": "system_cost", "cluster": c, "logic": 1,
					"status": statusComplete, "usd": 99, "at": settleT + week + 10},
				map[string]any{"event": "outcome_settled", "kind": "system_acceptance", "cluster": c, "logic": 1,
					"status": statusComplete, "accepted": 0, "tasks": 1, "at": settleT + week + 10})
			f.step("s1", "", "m1", settleT+30, "", 1, "m")
			if err := f.a.writeState(f.a.clusterPath(c), cluster{ID: c, Closed: "complete", Settled: true, SettleLogic: logic}); err != nil {
				t.Fatal(err)
			}
			reservation := filepath.Join(f.a.state, "running", agentLock("s1", "research"))
			if err := f.a.writeState(reservation, runningLock{PID: os.Getpid(), Job: "pending"}); err != nil {
				t.Fatal(err)
			}
			ledger := filepath.Join(f.a.state, "ledger.jsonl")
			before, err := os.ReadFile(ledger)
			if err != nil {
				t.Fatal(err)
			}
			spawned := 0
			previous := spawnSettle
			spawnSettle = func(app, string) (int, error) {
				spawned++
				return os.Getpid(), nil
			}
			t.Cleanup(func() { spawnSettle = previous })
			hook := func(want int) {
				t.Helper()
				_ = os.Remove(filepath.Join(f.a.state, "running", ".settle-scan"))
				_ = os.Remove(filepath.Join(f.a.state, "running", settleLock))
				hookRun(t, f.a, []string{"hook", "tool"}, map[string]any{"session_id": "s1", "agent_id": "helper"})
				if spawned != want {
					t.Fatalf("settlement launches = %d, want %d", spawned, want)
				}
			}
			state := func(want int) {
				t.Helper()
				var got cluster
				if err := readJSON(f.a.clusterPath(c), &got); err != nil || !got.Settled || got.SettleLogic != want {
					t.Fatalf("persisted settlement = %+v, %v, want logic %d", got, err, want)
				}
			}
			f.settle(true, nil)
			state(logic)
			if after, err := os.ReadFile(ledger); err != nil || !bytes.Equal(after, before) {
				t.Fatalf("dry run changed the ledger: %v", err)
			}
			hook(1)
			run, _ := f.settle(false, nil)
			if len(run.waiting) != 1 || outcomesBy(run.rows)["system_cost "] != nil {
				t.Fatalf("pending spend was settled: %+v", run)
			}
			state(logic)
			rows, err := f.a.settleLedger()
			if err != nil {
				t.Fatal(err)
			}
			standing := 0
			for _, row := range rows {
				if row.Event == "outcome_settled" && row.Kind == "system_cost" {
					standing++
					if row.extra.Logic != 1 || row.extra.USD == nil || *row.extra.USD != 99 {
						t.Fatalf("pending spend replaced the prior cost: %s", row.raw)
					}
				}
			}
			if standing != 1 {
				t.Fatalf("standing cost outcomes = %d, want the prior row", standing)
			}
			hook(2)
			if err := os.Remove(reservation); err != nil {
				t.Fatal(err)
			}
			f.rows(map[string]any{"event": "finished", "job": "pending", "priced_calls": bill(.25), "at": settleT + 40})
			f.settle(true, nil)
			state(logic)
			run, _ = f.settle(false, nil)
			cost := outcomesBy(run.rows)["system_cost "]
			if cost["status"] != statusComplete || cost["logic"] != settleLogic {
				t.Fatalf("legacy cost did not migrate: %v", cost)
			}
			settleNear(t, "migrated context cost", cost["usd"], 1)
			settleNear(t, "migrated spend", cost["spend_usd"], .25)
			state(settleLogic)
			after, err := os.ReadFile(ledger)
			if err != nil || !bytes.HasPrefix(after, before) {
				t.Fatalf("migration rewrote the ledger: %v", err)
			}
			rows, err = f.a.settleLedger()
			if err != nil {
				t.Fatal(err)
			}
			standing = 0
			for _, row := range rows {
				if row.Event == "outcome_settled" {
					standing++
					if row.extra.Logic != settleLogic {
						t.Fatalf("legacy outcome still stands: %s", row.raw)
					}
				}
			}
			if standing != 2 {
				t.Fatalf("standing outcomes = %d, want both current system outcomes", standing)
			}
			hook(2)
			if again, _ := f.settle(false, nil); len(again.rows) != 0 {
				t.Fatalf("current settlement wrote again: %v", again.rows)
			}
		})
	}
}

// attribution sets up one task A whose sighting row carries step (or none) at
// T+10, with steps around it, and returns each step's attributed task by id.
func attribution(t *testing.T, step string, steps func(f *settleFixture)) map[string]string {
	t.Helper()
	f := newSettleFixture(t)
	seen := taskSeen(taskA, "s1", 1, settleT+10)
	start := taskStarted(taskA, "feat/a", settleT+10, "s1")
	if step != "" {
		seen["step"], start["step"] = step, step
	}
	f.rows(segmentStarted("s1", 1, settleT), start, seen)
	steps(f)
	f.flush()
	rows, err := f.a.settleLedger()
	if err != nil {
		t.Fatal(err)
	}
	in, err := f.a.settleInput(rows, f.clock)
	if err != nil {
		t.Fatal(err)
	}
	x := newSettleIndex(in)
	got := map[string]string{}
	for i, st := range x.in.steps {
		got[st.id] = x.stepTask[i].task
	}
	return got
}

func TestSettleToolSightingAttributesItsTriggeringStep(t *testing.T) {
	// The tool hook writes its rows at T+10, after the step at T+8 that ran the tool.
	got := attribution(t, "tu1", func(f *settleFixture) {
		f.step("s1", "", "x0", settleT+5, "feat/a", 1, "m")
		f.toolStep("s1", "", "x1", settleT+8, "feat/a", 1, "m", "tu1")
		f.step("s1", "", "x2", settleT+30, "feat/a", 1, "m")
	})
	if got["x0"] != "" || got["x1"] != taskA || got["x2"] != taskA {
		t.Fatalf("attributed = %v", got)
	}
}

func TestSettlePromptSightingAttributesFollowingSteps(t *testing.T) {
	// A prompt hook precedes the steps: no step id, the first step at or after T+10 starts the task.
	got := attribution(t, "", func(f *settleFixture) {
		f.step("s1", "", "x0", settleT+5, "feat/a", 1, "m")
		f.step("s1", "", "x1", settleT+12, "feat/a", 1, "m")
		f.step("s1", "", "x2", settleT+20, "feat/a", 1, "m")
	})
	if got["x0"] != "" || got["x1"] != taskA || got["x2"] != taskA {
		t.Fatalf("attributed = %v", got)
	}
}

func TestSettleUnknownStepIDFallsBackByTime(t *testing.T) {
	got := attribution(t, "tu-not-in-transcript", func(f *settleFixture) {
		f.toolStep("s1", "", "x0", settleT+8, "feat/a", 1, "m", "tu-other")
		f.step("s1", "", "x1", settleT+12, "feat/a", 1, "m")
	})
	if got["x0"] != "" || got["x1"] != taskA {
		t.Fatalf("attributed = %v", got)
	}
}

func TestHookRecordsTheSightingStep(t *testing.T) {
	h := newHookHarness(t)
	cwd := contractWorktree(t, contractRepo(t, "main"), "feat/x")
	event := contractEvent("s1", cwd)
	event["tool_use_id"] = "toolu_1"
	hookRun(t, h.a, []string{"hook", "tool"}, event)
	for _, kind := range []string{"task_started", "task_seen"} {
		if rows := hookEvents(t, h.a.state, kind); len(rows) != 1 || rows[0]["step"] != "toolu_1" {
			t.Fatalf("%s = %v", kind, rows)
		}
	}
}

func TestSettleHoldsSpendOutcomesUntilJudged(t *testing.T) {
	t.Setenv("SUBCONSCIOUS_LEARNING", "")
	t.Setenv("SUBCONSCIOUS_WITHHOLD", "")
	f, _ := ruleFixtureWith(t, false)
	f.rows(map[string]any{"event": "delivered", "job": "j1", "agent": "research", "via": "prompt", "at": settleT + 130})
	if err := f.a.writeFollowups("s1", []followup{{Job: "j1", Agent: "research", Delivered: settleT + 130, TurnsLeft: 3}}); err != nil {
		t.Fatal(err)
	}
	if err := f.a.writeSession("s1", sessionState{LastStep: settleT + week + 50}); err != nil {
		t.Fatal(err)
	}
	// Quiet for a day, the session can't reach the follow-up's turn: nothing is held.
	if _, quiet := f.settle(true, &fakeRunner{}); strings.Contains(quiet, `"waiting"`) || !strings.Contains(quiet, `"kind":"system_cost"`) {
		t.Fatalf("a follow-up in a quiet session held the outcomes:\n%s", quiet)
	}
	if err := f.a.writeSession("s1", sessionState{LastStep: f.clock - 60}); err != nil {
		t.Fatal(err)
	}
	_, dry := f.settle(true, &fakeRunner{})
	if !strings.Contains(dry, `"waiting":"judging"`) {
		t.Fatalf("dry run does not list the held outcomes:\n%s", dry)
	}
	run, _ := f.settle(false, &fakeRunner{})
	got := outcomesBy(run.rows)
	for _, kind := range []string{"system_cost ", "rule_cost research", "rule_cost other", "rule_cost third"} {
		if _, ok := got[kind]; ok {
			t.Errorf("%s written while a follow-up is pending", kind)
		}
	}
	if _, ok := got["system_acceptance "]; !ok {
		t.Error("acceptance outcomes are not held")
	}
	// The judge runs and records its verdict: the held outcomes are written with its cost.
	f.rows(attempt("judge", "j1", "k1", settleT+10*day, .02)...)
	f.rows(map[string]any{"event": "reviewed", "job": "j1", "agent": "research", "verdict": "used", "at": settleT + 10*day + 20})
	run, _ = f.settle(false, &fakeRunner{})
	got = outcomesBy(run.rows)
	settleNear(t, "system spend", got["system_cost "]["spend_usd"], .39)
	settleNear(t, "research learning", got["rule_cost research"]["learning_usd"], .02)
	if len(got) != 4 {
		t.Fatalf("second run wrote %v", got)
	}
}

// recordingGH answers checkAcceptance's commands and records the gh calls.
type recordingGH struct {
	metadata    string
	author      string // what git reports for the recorded commit
	ancestor    bool
	failCommits bool
	gh          []string
}

func (r *recordingGH) run(_ string, _ time.Duration, name string, args ...string) ([]byte, int, error) {
	call := strings.Join(args, " ")
	switch {
	case name == "gh":
		r.gh = append(r.gh, call)
		if r.failCommits && strings.Contains(call, "/commits ") {
			return nil, 1, nil
		}
		return restPullRequests(call, r.metadata), 0, nil
	case strings.Contains(call, "remote.origin.url"):
		return []byte("git@github.com:o/r.git\n"), 0, nil
	case strings.Contains(call, "merge-base --is-ancestor") && r.ancestor:
		return nil, 0, nil
	case strings.HasSuffix(call, " h0") && strings.Contains(call, "show -s ") && r.author != "":
		return []byte(r.author + "\n"), 0, nil
	}
	return nil, 1, nil
}

// The acceptance check must spend none of GitHub's GraphQL quota, which every
// gh caller on the account shares: REST only, one list call per task, and a
// pull request's commits only when its head and local history do not settle it.
func TestAcceptanceCheckUsesOnlyGitHubREST(t *testing.T) {
	stamp := func(at float64) string { return time.Unix(int64(at), 0).UTC().Format(time.RFC3339) }
	pr := func(created float64, head, commit string) string {
		return fmt.Sprintf(`[{"createdAt":%q,"mergedAt":%q,"headRefOid":%q,"commits":[{"oid":%q}]}]`, stamp(created), stamp(settleT+day), head, commit)
	}
	// A rebase or an amend gives the commit a new hash and keeps its author.
	rewritten := func(at float64, email string) string {
		return fmt.Sprintf(`[{"createdAt":%q,"mergedAt":%q,"headRefOid":"final","commits":[{"oid":"other","author":{"date":%q,"email":%q}}]}]`,
			stamp(settleT+20), stamp(settleT+day), stamp(at), email)
	}
	author := fmt.Sprintf("%d a@example.com", int64(settleT+5))
	list := "api -X GET repos/o/r/pulls -f head=o:feat/a -f base=main -f state=all -f per_page=100"
	commits := "api -X GET repos/o/r/pulls/1/commits -f per_page=100"
	for _, tc := range []struct {
		name     string
		runner   recordingGH
		calls    []string
		accepted bool
		err      string
	}{
		{"head matches", recordingGH{metadata: pr(settleT+20, "h0", "other")}, []string{list}, true, ""},
		{"local history matches", recordingGH{metadata: pr(settleT+20, "final", "other"), ancestor: true}, []string{list}, true, ""},
		{"listed commit matches", recordingGH{metadata: pr(settleT+20, "final", "h0")}, []string{list, commits}, true, ""},
		{"older pull request with the commit", recordingGH{metadata: pr(settleT-day, "final", "h0"), ancestor: true}, []string{list, commits}, true, ""},
		{"nothing matches", recordingGH{metadata: pr(settleT+20, "final", "other")}, []string{list, commits}, false, "no pull request matches the task history"},
		{"rewritten commit matches", recordingGH{metadata: rewritten(settleT+5, "a@example.com"), author: author}, []string{list, commits}, true, ""},
		{"another author", recordingGH{metadata: rewritten(settleT+5, "b@example.com"), author: author}, []string{list, commits}, false, "no pull request matches the task history"},
		{"another commit by the author", recordingGH{metadata: rewritten(settleT+6, "a@example.com"), author: author}, []string{list, commits}, false, "no pull request matches the task history"},
		{"recorded commit gone", recordingGH{metadata: rewritten(settleT+5, "a@example.com")}, []string{list, commits}, false, "no pull request matches the task history"},
		{"no email on either side", recordingGH{metadata: rewritten(settleT+5, ""), author: fmt.Sprintf("%d ", int64(settleT+5))}, []string{list, commits}, false, "no pull request matches the task history"},
		{"commits unavailable", recordingGH{metadata: pr(settleT+20, "final", "h0"), failCommits: true}, []string{list, commits}, false, "pull request metadata unavailable"},
		{"no pull request", recordingGH{metadata: `[]`}, []string{list}, false, "no pull request matches the task history"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			result, err := checkAcceptance(&tc.runner, "/r", "feat/a", "main", "h0", settleT+10)
			if !slices.Equal(tc.runner.gh, tc.calls) {
				t.Fatalf("gh calls = %q, want %q", tc.runner.gh, tc.calls)
			}
			if tc.err != "" {
				if err == nil || err.Error() != tc.err {
					t.Fatalf("err = %v, want %q", err, tc.err)
				}
				return
			}
			if err != nil || result.accepted != tc.accepted || result.at == nil || *result.at != settleT+day {
				t.Fatalf("result = %+v, %v", result, err)
			}
		})
	}
}

// gitShowGH reads commits with real git and fakes everything else.
type gitShowGH struct{ recordingGH }

func (r *gitShowGH) run(dir string, timeout time.Duration, name string, args ...string) ([]byte, int, error) {
	if name == "git" && slices.Contains(args, "show") {
		return execRunner{}.run(dir, timeout, name, args...)
	}
	return r.recordingGH.run(dir, timeout, name, args...)
}

// A rewrite keeps a commit's author but not its committer, so only the author
// that git recorded may link a pull request's commit to the task.
func TestAcceptanceMatchesTheAuthorGitRecorded(t *testing.T) {
	authored, committed := int64(settleT+5), int64(settleT+9)
	repo := t.TempDir()
	git := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"--git-dir=" + repo}, args...)...)
		cmd.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=A", "GIT_AUTHOR_EMAIL=author@example.com", fmt.Sprintf("GIT_AUTHOR_DATE=%d +0200", authored),
			"GIT_COMMITTER_NAME=C", "GIT_COMMITTER_EMAIL=committer@example.com", fmt.Sprintf("GIT_COMMITTER_DATE=%d +0200", committed))
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("git %v: %v", args, err)
		}
		return strings.TrimSpace(string(out))
	}
	git("init", "--bare", "--quiet")
	head := git("commit-tree", git("hash-object", "-t", "tree", "-w", os.DevNull), "-m", "work")
	stamp := func(at int64) string { return time.Unix(at, 0).UTC().Format(time.RFC3339) }
	for _, tc := range []struct {
		name  string
		at    int64
		email string
		err   string
	}{
		{"author", authored, "author@example.com", ""},
		{"committer", committed, "committer@example.com", "no pull request matches the task history"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			runner := &gitShowGH{recordingGH{metadata: fmt.Sprintf(
				`[{"createdAt":%q,"mergedAt":%q,"headRefOid":"final","commits":[{"oid":"other","author":{"date":%q,"email":%q}}]}]`,
				stamp(int64(settleT+20)), stamp(int64(settleT+day)), stamp(tc.at), tc.email)}}
			result, err := checkAcceptance(runner, repo, "feat/a", "main", head, settleT+10)
			if tc.err != "" {
				if err == nil || err.Error() != tc.err {
					t.Fatalf("err = %v, want %q", err, tc.err)
				}
				return
			}
			if err != nil || !result.accepted {
				t.Fatalf("result = %+v, %v", result, err)
			}
		})
	}
}

// Logic 5 can match pull requests logic 4 could not. Only acceptance outcomes
// with unreported tasks are asked again: a cost settled under logic 4 stands,
// since its transcript may be gone.
func TestSettleReopensOnlyUnreportedAcceptance(t *testing.T) {
	for _, tc := range []struct {
		name    string
		missing int
		runner  commandRunner
		status  string // of the rewritten row; "" when the old row stands
	}{
		{"unreported, now matched", 1, &fakeRunner{}, statusComplete},
		{"unreported, still unmatched", 1, settlementMetadataRunner{metadata: "[]"}, statusMissing},
		{"reported", 0, &fakeRunner{}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newSettleFixture(t)
			c := clusterID("s1", 1, settleT+10)
			status := statusComplete
			if tc.missing > 0 {
				status = statusMissing
			}
			// No transcript: settling the cost again would lose it.
			f.rows(segmentStarted("s1", 1, settleT), taskStarted(taskA, "feat/a", settleT+10, "s1"), taskSeen(taskA, "s1", 1, settleT+10),
				eligible(c, "research", "prompt", false, settleT+100),
				map[string]any{"event": "outcome_settled", "kind": "system_cost", "cluster": c, "logic": 4,
					"status": statusComplete, "usd": 99, "at": settleT + week + 10},
				map[string]any{"event": "outcome_settled", "kind": "system_acceptance", "cluster": c, "logic": 4,
					"status": status, "accepted": 0, "tasks": 1, "missing_tasks": tc.missing, "at": settleT + week + 10},
				map[string]any{"event": "outcome_settled", "kind": "rule_cost", "cluster": c, "agent": "research", "stimulus": "prompt", "logic": 4,
					"status": statusComplete, "usd": 98, "at": settleT + week + 100},
				map[string]any{"event": "outcome_settled", "kind": "rule_acceptance", "cluster": c, "agent": "research", "stimulus": "prompt", "logic": 4,
					"status": status, "accepted": 0, "tasks": 1, "missing_tasks": tc.missing, "at": settleT + week + 100})
			if err := f.a.writeState(f.a.clusterPath(c), cluster{ID: c, Closed: "complete", Settled: true, SettleLogic: 4}); err != nil {
				t.Fatal(err)
			}
			run, _ := f.settle(false, tc.runner)
			got := outcomesBy(run.rows)
			if got["system_cost "] != nil || got["rule_cost research"] != nil {
				t.Fatalf("a settled cost was settled again: %v", got)
			}
			for _, kind := range []string{"system_acceptance ", "rule_acceptance research"} {
				row := got[kind]
				if tc.status == "" && row != nil || tc.status != "" && row["status"] != tc.status {
					t.Fatalf("%s = %v, want status %q", kind, row, tc.status)
				}
				if tc.status == statusComplete && row["accepted"] != 1 {
					t.Fatalf("%s = %v, want the merge counted", kind, row)
				}
			}
			var state cluster
			if err := readJSON(f.a.clusterPath(c), &state); err != nil || !state.Settled || state.SettleLogic != settleLogic {
				t.Fatalf("cluster state = %+v, %v", state, err)
			}
			if again, _ := f.settle(false, tc.runner); len(again.rows) != 0 {
				t.Fatalf("settled twice under one logic: %v", again.rows)
			}
		})
	}
}

// A cluster that began before the first assignment was never put in an arm:
// settlement writes it no outcome, and one written earlier is not read.
func TestSettleGivesNoOutcomeToAClusterFromBeforeTheFirstAssignment(t *testing.T) {
	f := newSettleFixture(t)
	early := clusterID("s0", 1, settleT-3600)
	c := clusterID("s1", 1, settleT+10)
	f.rows(segmentStarted("s0", 1, settleT-3700), taskStarted(taskB, "feat/b", settleT-3600, "s0"), taskSeen(taskB, "s0", 1, settleT-3600),
		segmentStarted("s1", 1, settleT), taskStarted(taskA, "feat/a", settleT+10, "s1"), taskSeen(taskA, "s1", 1, settleT+10),
		map[string]any{"event": "cluster_started", "cluster": c, "session": "s1", "segment": 1, "period": 1, "holdout": false,
			"tasks": []string{taskA}, "workspace": "/r", "at": settleT + 10},
		map[string]any{"event": "task_admitted", "cluster": c, "task": taskA, "group": "open", "at": settleT + 10})
	f.step("s0", "", "e1", settleT-3500, "feat/b", 2, "m")
	f.step("s1", "", "m1", settleT+20, "feat/a", 1, "m")
	f.rows(map[string]any{"event": "started", "job": "early", "session": "s0", "agent": "research", "stimulus": "prompt", "at": settleT - 3400},
		map[string]any{"event": "finished", "job": "early", "priced_calls": bill(.20), "at": settleT - 3300},
		started("assigned", "research", "prompt", "", "", settleT+30),
		map[string]any{"event": "finished", "job": "assigned", "priced_calls": bill(.10), "at": settleT + 40})
	f.rows(attempt("binding", "early", "early-binding", settleT-3200, .03)...)
	f.rows(attempt("judge", "early", "early-judge", settleT-3100, .004)...)
	f.rows(attempt("binding", "assigned", "assigned-binding", settleT+50, .02)...)
	f.rows(attempt("judge", "assigned", "assigned-judge", settleT+70, .003)...)
	run, _ := f.settle(false, &fakeRunner{})
	for _, row := range run.rows {
		if row["event"] == "outcome_settled" && row["cluster"] != c {
			t.Fatalf("outcome for an unassigned cluster: %v", row)
		}
	}
	if got := outcomesBy(run.rows); got["system_cost "] == nil {
		t.Fatalf("no outcome for the assigned cluster: %v", run.rows)
	}
	report, coverage, err := f.a.reconcileDaysCoverage(10)
	if err != nil {
		t.Fatal(err)
	}
	settleNear(t, "outside", report.Steps[bucketOutside].USD, 2)
	settleNear(t, "measured", report.Steps[bucketMeasured].USD, 1)
	settleNear(t, "total", report.StepTotal.USD, 3)
	if share := unmeasuredShare(coverage, report, nil); share == nil || math.Abs(*share-2.0/3) > 1e-12 {
		t.Fatalf("unmeasured spend share = %v, want 2/3", share)
	}
	for bucket, usd := range map[string]float64{
		"no cluster: research after the windows": .20,
		"no cluster: binding after the windows":  .03,
		"no cluster: judge after the windows":    .004,
		"operating":                              .12, "learning": .003,
	} {
		if got := report.Spend[bucket]; got == nil || !closeTo(got.USD, usd) || got.UnknownCalls != 0 {
			t.Errorf("%s = %+v, want $%.3f with no unknown calls", bucket, got, usd)
		}
	}
	f.rows(map[string]any{"event": "outcome_settled", "kind": "system_cost", "cluster": early, "status": "complete", "holdout": false,
		"period": 0, "usd": 2.0, "spend_usd": 0.0, "window": []float64{settleT - 3600, settleT - 3600 + week}, "at": settleT + 8*day})
	rows, err := f.a.settleLedger()
	if err != nil {
		t.Fatal(err)
	}
	for _, o := range settledOutcomes(rows) {
		if o.Cluster != c {
			t.Fatalf("read an outcome of an unassigned cluster: %+v", o)
		}
	}
	// The dashboard's progress counts the same outcomes the estimate reads.
	ledger, err := f.a.readLedger()
	if err != nil {
		t.Fatal(err)
	}
	written := 0
	for _, row := range run.rows {
		if row["event"] == "outcome_settled" {
			written++
		}
	}
	if p := liveProgress(ledger); p.Total != written || p.Total == 0 {
		t.Fatalf("progress counts %d outcomes, the assigned cluster has %d: %+v", p.Total, written, p)
	}
}

func TestSettleRequiresAssignmentEvenAfterUnmatchedStart(t *testing.T) {
	for _, laterMatched := range []bool{false, true} {
		t.Run(fmt.Sprintf("later-matched=%t", laterMatched), func(t *testing.T) {
			f := newSettleFixture(t)
			early := clusterID("s0", 1, settleT-3600)
			post := clusterID("s1", 1, settleT+100)
			f.rows(segmentStarted("s0", 1, settleT-3700), taskStarted(taskB, "feat/b", settleT-3600, "s0"), taskSeen(taskB, "s0", 1, settleT-3600),
				map[string]any{"event": "cluster_started", "cluster": clusterID("resumed", 2, settleT+10), "session": "resumed", "segment": 2, "at": settleT + 10},
				segmentStarted("s1", 1, settleT+90), taskStarted(taskA, "feat/a", settleT+100, "s1"), taskSeen(taskA, "s1", 1, settleT+100))
			if laterMatched {
				f.rows(segmentStarted("s2", 1, settleT+190), taskStarted(taskC, "feat/c", settleT+200, "s2"), taskSeen(taskC, "s2", 1, settleT+200),
					map[string]any{"event": "cluster_started", "cluster": clusterID("s2", 1, settleT+200), "session": "s2", "segment": 1, "at": settleT + 200})
			}
			f.step("s0", "", "early", settleT-3500, "feat/b", 2, "m")
			f.step("s1", "", "post", settleT+110, "feat/a", 1, "m")
			f.rows(map[string]any{"event": "started", "job": "early", "session": "s0", "agent": "research", "stimulus": "prompt", "at": settleT - 3400},
				map[string]any{"event": "finished", "job": "early", "priced_calls": bill(.20), "at": settleT - 3300},
				started("post", "research", "prompt", "", "", settleT+120),
				map[string]any{"event": "finished", "job": "post", "priced_calls": bill(.10), "at": settleT + 130})
			run, _ := f.settle(false, &fakeRunner{})
			for _, row := range run.rows {
				if row["event"] == "outcome_settled" && (row["cluster"] == early || row["cluster"] == post) {
					t.Errorf("outcome without recorded assignment: %v", row)
				}
			}
			// A previous version settled this replay-only cluster despite its later start.
			f.rows(map[string]any{"event": "outcome_settled", "kind": "system_cost", "cluster": post,
				"status": statusCensored, "usd": 1, "window": []float64{settleT + 100, settleT + day}})
			ledger, err := f.a.readLedgerStrict()
			if err != nil {
				t.Fatal(err)
			}
			if p := liveProgress(ledger); p.Censored != 0 {
				t.Fatalf("dashboard counted unassigned truncation: %+v", p)
			}
			rows, err := f.a.settleLedger()
			if err != nil {
				t.Fatal(err)
			}
			for _, o := range settledOutcomes(rows) {
				if o.Cluster == post {
					t.Fatal("estimate counted unassigned truncation")
				}
			}
			report, coverage, err := f.a.reconcileDaysCoverage(10)
			if err != nil {
				t.Fatal(err)
			}
			settleNear(t, "outside", report.Steps[bucketOutside].USD, 3)
			settleNear(t, "total", report.StepTotal.USD, 3)
			if share := unmeasuredShare(coverage, report, nil); share == nil || *share != 1 {
				t.Fatalf("unmeasured spend share = %v, want 1", share)
			}
			if got := report.Spend["no cluster: research after the windows"]; got == nil || !closeTo(got.USD, .30) || got.UnknownCalls != 0 {
				t.Errorf("unmeasured research = %+v, want $0.30 with no unknown calls", got)
			}
			path := filepath.Join(f.a.state, "ledger.jsonl")
			before, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			again, _ := f.settle(false, &fakeRunner{})
			after, err := os.ReadFile(path)
			if err != nil || len(again.rows) != 0 || !bytes.Equal(before, after) {
				t.Fatalf("second settlement changed the ledger: rows=%v, error=%v", again.rows, err)
			}
		})
	}
}
