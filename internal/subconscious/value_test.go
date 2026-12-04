package subconscious

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

var (
	valueBook = priceBook{Schema: 1, Rates: []priceRate{{Model: "m", Version: "v1", Effective: "2026-01-01", Basis: "api", Input: 1, CacheRead: .1, CacheWrite: 1.25, CacheWrite1h: usdPtr(2), Output: 5}}}
	valueT0   = time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
)

// transcript builds a host transcript in which every main-agent step costs
// exactly $1 at valueBook and steps are one minute apart.
type transcript struct {
	lines []string
	n     int
}

func (t *transcript) step(model string, tools ...map[string]any) *transcript {
	content := []map[string]any{{"type": "text", "text": "working"}}
	for _, input := range tools {
		content = append(content, map[string]any{"type": "tool_use", "id": fmt.Sprint("tool-", t.n, len(content)), "input": input})
	}
	line, _ := json.Marshal(map[string]any{
		"type": "assistant", "timestamp": valueT0.Add(time.Duration(t.n) * time.Minute),
		"message": map[string]any{"id": fmt.Sprint("msg-", t.n), "model": model, "content": content,
			"usage": map[string]any{"input_tokens": 1_000_000, "output_tokens": 0, "service_tier": "standard"}},
	})
	t.n++
	t.lines = append(t.lines, string(line))
	return t
}

func (t *transcript) human(text string) *transcript {
	line, _ := json.Marshal(map[string]any{"type": "user", "message": map[string]any{"role": "user", "content": text}})
	t.lines = append(t.lines, string(line))
	return t
}

func (t *transcript) text() string { return strings.Join(t.lines, "\n") + "\n" }

func write(target, old, new string) map[string]any {
	return map[string]any{"file_path": target, "old_string": old, "new_string": new}
}

func TestScanSessionPricesDiscardedWork(t *testing.T) {
	for _, tc := range []struct {
		name  string
		build func(*transcript)
		class string
		usd   float64
	}{
		{"a write exactly reversed later", func(t *transcript) {
			t.human("draft the clause").step("m", write("contract", "x", "y")).step("m").step("m", write("contract", "y", "x"))
		}, "undone", 3},
		{"the user rejects the turn", func(t *transcript) {
			t.human("summarise it").step("m").step("m").human("no, that's the wrong one").step("m")
		}, "corrected", 2},
		{"ordinary work", func(t *transcript) {
			t.human("draft").step("m", write("memo", "x", "y")).step("m", write("memo", "y", "z")).human("good, now the next part").step("m", map[string]any{"command": "anything"})
		}, "", 0},
		{"one message written as two lines is one step", func(t *transcript) {
			t.human("go").step("m", write("memo", "x", "y"))
			t.lines = append(t.lines, t.lines[1])
			t.step("m", write("memo", "y", "x"))
		}, "undone", 2},
		{"an unpriced step leaves the cost unknown", func(t *transcript) {
			t.human("go").step("m", write("memo", "x", "y")).step("unknown-model", write("memo", "y", "x"))
		}, "undone", math.NaN()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var tr transcript
			tc.build(&tr)
			s, err := scanSession(strings.NewReader(tr.text()), valueBook)
			if err != nil {
				t.Fatal(err)
			}
			if tc.class == "" {
				if len(s.discards) != 0 {
					t.Fatalf("ordinary work flagged: %+v", s.discards)
				}
				return
			}
			if len(s.discards) != 1 || s.discards[0].Class != tc.class || (s.discards[0].USD != tc.usd && !(math.IsNaN(tc.usd) && math.IsNaN(s.discards[0].USD))) {
				t.Fatalf("discards = %+v, want one %s of $%v", s.discards, tc.class, tc.usd)
			}
		})
	}
}

// valueFixture is a ledger with two rules. "good" delivers a note on half its
// wakes and every note is used. "bad" rarely delivers, its notes are ignored,
// and two of its notes expired just before the user rejected the work.
func valueFixture(t *testing.T, research any) app {
	t.Helper()
	root, a := t.TempDir(), app{state: t.TempDir()}
	if err := os.Mkdir(filepath.Join(root, "p"), 0o755); err != nil {
		t.Fatal(err)
	}
	card := filepath.Join(t.TempDir(), "rates.json")
	if err := writeJSON(card, valueBook); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SUBCONSCIOUS_TRANSCRIPTS", root)
	t.Setenv("SUBCONSCIOUS_PRICE_CARD", card)
	session := func(name string, rejected bool) string {
		var tr transcript
		tr.human("do the task").step("m").step("m").step("m")
		if rejected {
			tr.human("no, that's wrong")
		}
		tr.step("m")
		path := filepath.Join(root, "p", name+".jsonl")
		if err := os.WriteFile(path, []byte(tr.text()), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	ledger, at := filepath.Join(a.state, "ledger.jsonl"), float64(valueT0.Unix())
	calls := func(usd any) []map[string]any { return []map[string]any{{"usd": usd, "rate": nil}} }
	wake := func(agent string, i int, usd any, transcript string, more ...map[string]any) {
		job := fmt.Sprint(agent, i)
		rows := []map[string]any{
			{"event": "started", "job": job, "agent": agent, "stimulus": "prompt", "at": at, "transcript": transcript},
			{"event": "finished", "job": job, "note": strings.Repeat("n", 40), "priced_calls": calls(usd)}}
		for _, row := range more {
			row["job"], row["at"] = job, at+30 // the note lands between the first and second step
			rows = append(rows, row)
		}
		checkinRows(t, ledger, rows...)
	}
	for i := range 20 {
		path := filepath.Join(root, "p", fmt.Sprintf("used%d.jsonl", i%2))
		if i < 2 {
			path = session(fmt.Sprint("used", i), false)
		}
		if i < 10 {
			wake("good", i, .001, path, map[string]any{"event": "delivered"}, map[string]any{"event": "reviewed", "verdict": "used"},
				map[string]any{"event": "utility_attempt_finished", "phase": "judge", "priced_calls": calls(.001)})
		} else {
			wake("good", i, .001, "")
		}
		switch {
		case i < 2:
			wake("bad", i, research, session(fmt.Sprint("missed", i), true), map[string]any{"event": "expired"})
		case i < 4:
			wake("bad", i, research, path, map[string]any{"event": "delivered"}, map[string]any{"event": "reviewed", "verdict": "ignored", "cause": "off-topic"})
		default:
			wake("bad", i, research, "")
		}
	}
	return a
}

func TestValueKeepsAndRetiresRulesFromLogsAlone(t *testing.T) {
	report, err := valueFixture(t, 1.0).measureValue(7, valueT0.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	// A missed note is followed by two rejected steps ($2); a used note by none.
	if g := report.NoteValue; g.Mean == nil || *g.Mean != 2 || *g.Lo != 2 || *g.Hi != 2 || len(report.Unknown) != 0 {
		t.Fatalf("used-note value = %+v, unknown = %v", g, report.Unknown)
	}
	if c := report.Discards["corrected"]; c == nil || c.N != 2 || *c.Mean != 3 || report.PricedSessions != 4 {
		t.Fatalf("discarded work = %+v over %d priced sessions", c, report.PricedSessions)
	}
	calls := map[string]string{}
	for _, r := range report.Rules {
		calls[r.Agent] = r.Call
		if r.Utility == nil || r.BreakEven == nil || !(r.Utility[0] <= r.Utility[1] && r.Utility[1] <= r.Utility[2]) {
			t.Fatalf("rule %s has no ordered utility interval: %+v", r.Agent, r)
		}
	}
	if calls["good"] != "keep" || calls["bad"] != "retire" {
		t.Fatalf("calls = %v", calls)
	}
	for _, r := range report.Rules {
		if r.Need != 0 {
			t.Fatalf("decided rule %s still asks for learning: %v", r.Agent, r.Need)
		}
	}
}

func TestValueLeavesUnpricedRulesUndecided(t *testing.T) {
	report, err := valueFixture(t, nil).measureValue(7, valueT0.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range report.Rules {
		if r.Agent == "bad" && (r.Utility != nil || r.Research != nil || r.Call != "explore" || r.Need != 1) {
			t.Fatalf("an unpriced rule was valued: %+v", r)
		}
	}
	if !slices_contains(report.Unknown, "research cost") {
		t.Fatalf("unknown = %v", report.Unknown)
	}
}

func TestValueLeavesUnknownAttentionUnpriced(t *testing.T) {
	for _, tc := range []struct {
		name       string
		models     []string
		missing    bool
		deliveryAt float64
	}{
		{"missing transcript", []string{"m", "m"}, true, 30},
		{"missing delivery timestamp", []string{"m", "m"}, false, 0},
		{"delivery after final step", []string{"m", "m"}, false, 120},
		{"unpriced write", []string{"m", "unknown-model"}, false, 30},
		{"unpriced later read", []string{"m", "m", "unknown-model"}, false, 30},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := valueFixture(t, 1.0)
			var tr transcript
			for _, model := range tc.models {
				tr.step(model)
			}
			path := filepath.Join(os.Getenv("SUBCONSCIOUS_TRANSCRIPTS"), "p", "unpriced.jsonl")
			if err := os.WriteFile(path, []byte(tr.text()), 0o600); err != nil {
				t.Fatal(err)
			}
			if tc.missing {
				path = filepath.Join(t.TempDir(), "missing.jsonl")
			}
			at := float64(valueT0.Unix())
			deliveryAt := at + tc.deliveryAt
			if tc.deliveryAt == 0 {
				deliveryAt = 0
			}
			checkinRows(t, filepath.Join(a.state, "ledger.jsonl"),
				map[string]any{"event": "started", "job": "unpriced", "agent": "good", "stimulus": "prompt", "at": at, "transcript": path},
				map[string]any{"event": "finished", "job": "unpriced", "note": "a useful note", "priced_calls": []map[string]any{{"usd": .001}}},
				map[string]any{"event": "delivered", "job": "unpriced", "at": deliveryAt})
			if _, err := a.learn(valueT0.Add(time.Hour), true); err != nil {
				t.Fatal(err)
			}
			var report valueReport
			if err := readJSON(filepath.Join(a.state, "value.json"), &report); err != nil {
				t.Fatal(err)
			}
			found := false
			for _, r := range report.Rules {
				if r.Agent == "bad" && r.Attention == nil {
					t.Fatal("priced rule attention was lost")
				}
				if r.Agent == "good" {
					found = true
					if r.Attention != nil || r.Utility != nil || r.Call != "explore" {
						t.Fatalf("unknown attention was valued: %+v", r)
					}
				}
			}
			if !found || a.policy()["good/prompt"].Wake != 1 || !slices_contains(report.Unknown, "attention cost") {
				t.Fatalf("unpriced rule policy = %+v", a.policy())
			}
		})
	}
}

func TestValueBoundsNegativeReturnsAndThrottlesExploration(t *testing.T) {
	for _, negativeValue := range []bool{false, true} {
		t.Run(fmt.Sprint("negative_value=", negativeValue), func(t *testing.T) {
			a := valueFixture(t, .001)
			if negativeValue {
				for _, name := range []string{"used0", "used1", "missed0", "missed1"} {
					var tr transcript
					tr.human("do the task").step("m").step("m").step("m")
					if strings.HasPrefix(name, "used") {
						tr.human("no, that's wrong")
					}
					tr.step("m")
					if err := os.WriteFile(filepath.Join(os.Getenv("SUBCONSCIOUS_TRANSCRIPTS"), "p", name+".jsonl"), []byte(tr.text()), 0o600); err != nil {
						t.Fatal(err)
					}
				}
			}
			at := float64(valueT0.Unix())
			checkinRows(t, filepath.Join(a.state, "ledger.jsonl"),
				map[string]any{"event": "started", "job": "young", "agent": "young", "stimulus": "prompt", "at": at, "transcript": filepath.Join(os.Getenv("SUBCONSCIOUS_TRANSCRIPTS"), "p", "used0.jsonl")},
				map[string]any{"event": "finished", "job": "young", "note": strings.Repeat("n", 40), "priced_calls": []map[string]any{{"usd": .001}}},
				map[string]any{"event": "delivered", "job": "young", "at": at + 30},
				map[string]any{"event": "utility_attempt_finished", "job": "young", "phase": "judge", "priced_calls": []map[string]any{{"usd": 100}}})
			report, err := a.learn(valueT0.Add(time.Hour), true)
			if err != nil || report.NoteValue.Lo == nil {
				t.Fatalf("learn = %+v, %v", report, err)
			}
			for _, r := range report.Rules {
				if r.Utility == nil {
					t.Fatalf("rule has no utility: %+v", r)
				}
				lo, hi := math.Inf(1), math.Inf(-1)
				for _, pNote := range []float64{r.PNote[0], r.PNote[2]} {
					for _, pUsed := range []float64{r.PUsed[0], r.PUsed[2]} {
						for _, g := range []float64{*report.NoteValue.Lo, *report.NoteValue.Hi} {
							u := pNote*(pUsed*g-*r.Attention-*report.Judging) - *r.Research
							lo, hi = min(lo, u), max(hi, u)
						}
					}
				}
				if math.Abs(r.Utility[0]-lo) > 1e-12 || math.Abs(r.Utility[2]-hi) > 1e-12 || r.Utility[1] < lo || r.Utility[1] > hi {
					t.Fatalf("rule %s utility = %v, want bounds [%v, %v]", r.Agent, *r.Utility, lo, hi)
				}
			}
			if p := a.policy()["young/prompt"]; p.Wake != wakeFloor {
				t.Fatalf("negative-return exploration policy = %+v", p)
			}
		})
	}
}

func TestValueJudgingChargesAllAttemptsPerNote(t *testing.T) {
	a := valueFixture(t, 1.0)
	ledger := filepath.Join(a.state, "ledger.jsonl")
	at := float64(valueT0.Unix())
	checkinRows(t, ledger,
		map[string]any{"event": "utility_attempt_started", "job": "good0", "phase": "judge", "attempt_id": "retry"},
		map[string]any{"event": "utility_attempt_finished", "job": "good0", "phase": "judge", "attempt_id": "retry", "priced_calls": []map[string]any{{"usd": .02}}},
		map[string]any{"event": "utility_attempt_finished", "job": "good0", "phase": "judge", "attempt_id": "retry", "priced_calls": []map[string]any{{"usd": .02}}},
		map[string]any{"event": "utility_attempt_started", "job": "good0", "phase": "judge", "attempt_id": "manual"},
		map[string]any{"event": "utility_attempt_finished", "job": "good0", "phase": "judge", "attempt_id": "manual", "priced_calls": []map[string]any{{"usd": .03}}},
		map[string]any{"event": "started", "job": "held", "agent": "good", "stimulus": "prompt", "at": at},
		map[string]any{"event": "finished", "job": "held", "note": "withheld note", "priced_calls": []map[string]any{{"usd": .001}}},
		map[string]any{"event": "withheld", "job": "held", "at": at + 30, "withhold_p": .5},
		map[string]any{"event": "utility_attempt_finished", "job": "held", "phase": "judge", "attempt_id": "failed", "priced_calls": []map[string]any{{"usd": .04}}},
		map[string]any{"event": "utility_attempt_finished", "job": "held", "phase": "judge", "attempt_id": "success", "priced_calls": []map[string]any{{"usd": .01}}},
		map[string]any{"event": "started", "job": "unjudged", "agent": "good", "stimulus": "prompt", "at": at},
		map[string]any{"event": "withheld", "job": "unjudged", "at": at + 30, "withhold_p": .5})
	if _, err := a.learn(valueT0.Add(time.Hour), true); err != nil {
		t.Fatal(err)
	}
	var report valueReport
	if err := readJSON(filepath.Join(a.state, "value.json"), &report); err != nil {
		t.Fatal(err)
	}
	if report.Judging == nil || math.Abs(*report.Judging-.01) > 1e-12 {
		t.Fatalf("judging per note = %v, want $0.01", report.Judging)
	}
	for _, r := range report.Rules {
		if r.Attention == nil || math.Abs(*r.Attention-.0000145) > 1e-12 || r.Utility == nil {
			t.Fatalf("priced rule = %+v", r)
		}
		want := r.PNote[1]*(r.PUsed[1]*2-.0000145-.01) - *r.Research
		if math.Abs(r.Utility[1]-want) > 1e-12 {
			t.Fatalf("%s utility = %v, want %v", r.Agent, r.Utility[1], want)
		}
	}
}

func TestValueJudgingKeepsIncompleteAttemptCostsUnknown(t *testing.T) {
	for _, tc := range []struct {
		name, job, event string
		calls            []map[string]any
	}{
		{"unpriced retry", "good0", "utility_attempt_finished", []map[string]any{{"usd": .02}, {"usd": nil}}},
		{"missing retry bill", "good0", "utility_attempt_finished", nil},
		{"unfinished retry", "good0", "utility_attempt_started", nil},
		{"unpriced withheld job", "held", "utility_attempt_finished", []map[string]any{{"usd": nil}}},
		{"unfinished withheld job", "held", "utility_attempt_started", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := valueFixture(t, 1.0)
			at := float64(valueT0.Unix())
			checkinRows(t, filepath.Join(a.state, "ledger.jsonl"),
				map[string]any{"event": "started", "job": "held", "agent": "good", "stimulus": "prompt", "at": at},
				map[string]any{"event": "withheld", "job": "held", "at": at + 30, "withhold_p": .5},
				map[string]any{"event": tc.event, "job": tc.job, "phase": "judge", "attempt_id": "unknown", "priced_calls": tc.calls})
			if _, err := a.learn(valueT0.Add(time.Hour), true); err != nil {
				t.Fatal(err)
			}
			var report valueReport
			if err := readJSON(filepath.Join(a.state, "value.json"), &report); err != nil {
				t.Fatal(err)
			}
			if report.Judging != nil || !slices_contains(report.Unknown, "judging cost") {
				t.Fatalf("judging = %v, unknown = %v", report.Judging, report.Unknown)
			}
			for _, r := range report.Rules {
				if r.Utility != nil || r.BreakEven != nil || r.Call != "explore" {
					t.Fatalf("incomplete judging cost was valued: %+v", r)
				}
			}
		})
	}
}

func slices_contains(list []string, part string) bool {
	return strings.Contains(strings.Join(list, "\n"), part)
}

// Tests deliver every note unless they say otherwise, and never scan the real transcripts.
func init() {
	os.Setenv("SUBCONSCIOUS_WITHHOLD", "0")
	os.Setenv("SUBCONSCIOUS_VARY", "0")
	if _, set := os.LookupEnv("SUBCONSCIOUS_PRICE_CARD"); !set {
		os.Setenv("SUBCONSCIOUS_PRICE_CARD", "") // never the developer's own card
	}
	os.Setenv("SUBCONSCIOUS_TRANSCRIPTS", filepath.Join(os.TempDir(), "subconscious-no-transcripts"))
}

func TestLearnPublishesPolicyAndHistory(t *testing.T) {
	a := valueFixture(t, 1.0)
	report, err := a.learn(valueT0.Add(time.Hour), false)
	if err != nil || report.UtilityPerWake == nil {
		t.Fatalf("learn = %+v, %v", report, err)
	}
	rules := a.policy()
	if good, bad := rules["good/prompt"], rules["bad/prompt"]; good.Wake != 1 || bad.Wake != wakeFloor || good.Need != 0 {
		t.Fatalf("policy = %+v", rules)
	}
	woke := 0
	for i := range 1000 {
		if !a.wakes("good", "prompt", fmt.Sprint(i)) {
			t.Fatal("a kept rule was not woken")
		}
		if a.wakes("bad", "prompt", fmt.Sprint(i)) {
			woke++
		}
	}
	if woke < 20 || woke > 90 || !a.wakes("new", "prompt", "x") {
		t.Fatalf("a retired rule woke %d of 1000 times, want about %v", woke, wakeFloor*1000)
	}
	// A fresh report is not measured again; a forced one appends to the history.
	if again, err := a.learn(time.Now(), false); err != nil || again.Rules != nil {
		t.Fatalf("a fresh report was measured again: %v", err)
	}
	if _, err := a.learn(valueT0.Add(time.Hour), true); err != nil {
		t.Fatal(err)
	}
	history, err := os.ReadFile(filepath.Join(a.state, "value-history.jsonl"))
	if err != nil || strings.Count(string(history), "\n") != 2 {
		t.Fatalf("history = %q, %v", history, err)
	}
}

func staleLearningReport(t *testing.T, a app) time.Time {
	t.Helper()
	t.Setenv("SUBCONSCIOUS_VARY", "0")
	t.Setenv("SUBCONSCIOUS_PRICE_CARD", "")
	t.Setenv("SUBCONSCIOUS_TRANSCRIPTS", t.TempDir())
	old := time.Now().Add(-learnEvery - time.Hour)
	path := filepath.Join(a.state, "value.json")
	if err := writeJSON(path, valueReport{Generated: old}); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, old, old); err != nil {
		t.Fatal(err)
	}
	return old
}

func assertLearningReport(t *testing.T, a app, old time.Time, wakes int) time.Time {
	t.Helper()
	var report valueReport
	if err := readJSON(filepath.Join(a.state, "value.json"), &report); err != nil || !report.Generated.After(old) ||
		len(report.Rules) != 1 || report.Rules[0].Wakes != wakes {
		t.Fatalf("value report = %+v, error %v", report, err)
	}
	var rules map[string]rulePolicy
	if err := readJSON(filepath.Join(a.state, "rules.json"), &rules); err != nil || len(rules) != 1 {
		t.Fatalf("published rules = %+v, error %v", rules, err)
	}
	history := workerRead(t, filepath.Join(a.state, "value-history.jsonl"))
	var point valueReport
	if err := json.Unmarshal([]byte(history), &point); err != nil || strings.Count(history, "\n") != 1 || !point.Generated.Equal(report.Generated) {
		t.Fatalf("value history = %q", history)
	}
	return report.Generated
}

func TestWorkerRefreshesValueWithoutFollowups(t *testing.T) {
	for _, tc := range []struct {
		name, script string
		useful       bool
		exit         any
	}{
		{"silent research", `while [ "$1" != "-o" ]; do shift; done
printf '%s' '{"repeats":false,"useful":false,"kind":"","claim":"","action":"","sources":[]}' > "$2"`, false, float64(0)},
		{"failed research", "exit 7", false, float64(7)},
		{"followups disabled", `while [ "$1" != "-o" ]; do shift; done
printf '%s' '{"repeats":false,"useful":true,"kind":"premise","claim":"A current fact.","action":"check it","sources":[]}' > "$2"`, true, float64(0)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHookHarness(t)
			workerEnv(t)
			t.Setenv("SUBCONSCIOUS_FOLLOWUP", "0")
			t.Setenv("SUBCONSCIOUS_CODEX_BIN", workerScript(t, tc.script))
			old := staleLearningReport(t, h.a)
			var generated time.Time
			for i := range 3 {
				if i == 2 {
					t.Setenv("SUBCONSCIOUS_PRICE_CARD", filepath.Join(t.TempDir(), "missing-prices.json"))
					if err := os.Chtimes(filepath.Join(h.a.state, "value.json"), old, old); err != nil {
						t.Fatal(err)
					}
				}
				id := fmt.Sprint("job", i)
				runDir := filepath.Join(h.a.state, "runs", id)
				if err := os.MkdirAll(runDir, 0700); err != nil {
					t.Fatal(err)
				}
				if err := writeJSON(filepath.Join(runDir, "job.json"), job{ID: id, Session: "session", Agent: "research", Stimulus: "prompt", Prompt: "Check the premise."}); err != nil {
					t.Fatal(err)
				}
				checkinRows(t, filepath.Join(h.a.state, "ledger.jsonl"), map[string]any{
					"at": nowSeconds(), "event": "started", "job": id, "session": "session", "agent": "research", "stimulus": "prompt",
				})
				slot := hookWriteLock(t, h.a.state, "session", os.Getpid(), 0)
				hookRun(t, h.a, []string{"worker", runDir}, nil)
				rows := hookEvents(t, h.a.state, "finished")
				if len(rows) != i+1 || rows[i]["exit"] != tc.exit || rows[i]["useful"] != tc.useful {
					t.Fatalf("research outcome = %v", rows)
				}
				if _, err := os.Stat(slot); !os.IsNotExist(err) {
					t.Fatalf("research slot retained: %v", err)
				}
				at := assertLearningReport(t, h.a, old, 1)
				if i > 0 && !at.Equal(generated) {
					t.Fatal("fresh or failed measurement replaced the report")
				}
				generated = at
			}
		})
	}
}

func TestFollowupEarlyExitsRefreshValueAndKeepRetry(t *testing.T) {
	for _, age := range []time.Duration{time.Minute, 3 * time.Hour} {
		t.Run(age.String(), func(t *testing.T) {
			h := newHookHarness(t)
			workerEnv(t)
			t.Setenv("SUBCONSCIOUS_CODEX_BIN", workerScript(t, "exit 7"))
			old := staleLearningReport(t, h.a)
			at := time.Now().Add(-age).Truncate(time.Second)
			transcript := filepath.Join(t.TempDir(), "transcript.jsonl")
			checkinTranscript(t, transcript, at.Add(time.Second), "one", "Continued work.")
			checkinDelivered(t, h.a, "job", at, transcript)
			runDir := filepath.Join(h.a.state, "runs", "job")
			if err := os.MkdirAll(runDir, 0700); err != nil {
				t.Fatal(err)
			}
			var generated time.Time
			for tries := range 2 {
				work := followupWork{followup{Job: "job", Agent: "research", Delivered: float64(at.Unix()), Tries: tries}, "session"}
				if err := writeJSON(filepath.Join(runDir, "followup.json"), work); err != nil {
					t.Fatal(err)
				}
				hookRun(t, h.a, []string{"followup", runDir}, nil)
				var pending []followup
				err := readJSONOptional(filepath.Join(h.a.state, "followups", "session.json"), &pending)
				if err != nil || (tries == 0 && (len(pending) != 1 || pending[0].Tries != 1)) || (tries == 1 && len(pending) != 0) {
					t.Fatalf("retry queue = %+v, error %v", pending, err)
				}
				refreshed := assertLearningReport(t, h.a, old, 1)
				if tries > 0 && !refreshed.Equal(generated) {
					t.Fatal("retry regenerated a fresh report")
				}
				generated = refreshed
			}
			if rows := hookEvents(t, h.a.state, "reviewed"); len(rows) != 0 {
				t.Fatalf("failed checkin saved a verdict: %v", rows)
			}
		})
	}
}

func TestLearnHonorsActiveClaimAndReleasesItOnFailure(t *testing.T) {
	a := valueFixture(t, 1.0)
	measure := func() valueReport {
		t.Helper()
		var report valueReport
		if err := json.Unmarshal([]byte(hookRun(t, a, []string{"value"}, nil)), &report); err != nil {
			t.Fatal(err)
		}
		return report
	}
	path := filepath.Join(a.state, "value.running")
	claim, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { claim.Close() })
	if locked, err := tryLockExclusive(claim); err != nil || !locked {
		t.Fatalf("claim = %v, %v", locked, err)
	}
	old := time.Now().Add(-2 * time.Hour)
	if err := os.Chtimes(path, old, old); err != nil {
		t.Fatal(err)
	}
	if report := measure(); !report.Generated.IsZero() {
		t.Fatalf("active claim measured again: %+v", report)
	}
	if _, err := os.Stat(filepath.Join(a.state, "value-history.jsonl")); !os.IsNotExist(err) {
		t.Fatalf("active claim published history: %v", err)
	}
	if err := claim.Close(); err != nil {
		t.Fatal(err)
	}
	card := os.Getenv("SUBCONSCIOUS_PRICE_CARD")
	if err := os.WriteFile(card, []byte("invalid"), 0o600); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr strings.Builder
	if code := a.run([]string{"value"}, strings.NewReader(""), &stdout, &stderr); code == 0 {
		t.Fatal("invalid prices did not fail measurement")
	}
	if err := writeJSON(card, valueBook); err != nil {
		t.Fatal(err)
	}
	if report := measure(); report.Generated.IsZero() {
		t.Fatalf("released claim did not measure: %+v", report)
	}
	history, err := os.ReadFile(filepath.Join(a.state, "value-history.jsonl"))
	if err != nil || strings.Count(string(history), "\n") != 1 {
		t.Fatalf("history = %q, %v", history, err)
	}
}

func TestWithholdingUsesSeparateTriggerWordRules(t *testing.T) {
	t.Setenv("SUBCONSCIOUS_WITHHOLD", "0.5")
	h := newHookHarness(t)
	a := h.a
	if err := writeJSON(filepath.Join(a.state, "rules.json"), map[string]rulePolicy{
		"mind/word:decided":  {Need: 0, Wake: 1},
		"mind/word:learning": {Need: 1, Wake: 1},
	}); err != nil {
		t.Fatal(err)
	}
	plant := func(job, word string) {
		t.Helper()
		path := hookPlant(t, a.state, "s1", job, 0)
		var note noteRecord
		if err := readJSON(path, &note); err != nil {
			t.Fatal(err)
		}
		note.Agent, note.Stimulus, note.Word = "mind", "word", word
		if err := writeJSON(path, note); err != nil {
			t.Fatal(err)
		}
	}
	plant("j1", "learning")
	if output := hookRun(t, a, []string{"hook", "tool"}, hookTestEvent("s1")); output != "" {
		t.Fatalf("learning word reached the agent: %q", output)
	}
	plant("j2", "decided")
	if output := hookRun(t, a, []string{"hook", "tool"}, hookTestEvent("s1")); output == "" {
		t.Fatal("decided word was withheld")
	}
	if rows := hookEvents(t, a.state, "delivered"); len(rows) != 1 || rows[0]["withhold_p"] != float64(0) {
		t.Fatalf("decided word deliveries = %v", rows)
	}
	if rows := hookEvents(t, a.state, "withheld"); len(rows) != 1 || rows[0]["withhold_p"] != .5 {
		t.Fatalf("learning word withholds = %v", rows)
	}
	if p := a.withholdRate(noteRecord{Agent: "mind", Stimulus: "word", Word: "new"}); p != .5 {
		t.Fatalf("new word inherited another word's policy: %v", p)
	}
}

func TestWithholdingUsesPolicyAndStableJobHash(t *testing.T) {
	a := app{state: t.TempDir()}
	if err := writeJSON(filepath.Join(a.state, "rules.json"), map[string]rulePolicy{"mind/prompt": {Need: .4, Wake: 1}}); err != nil {
		t.Fatal(err)
	}
	for _, ceiling := range []string{"0.5", "1", "invalid"} {
		t.Setenv("SUBCONSCIOUS_WITHHOLD", ceiling)
		for job, want := range map[string]bool{"hello": true, "world": false} {
			for range 100 {
				p, held := a.withhold(noteRecord{Agent: "mind", Stimulus: "prompt", Job: job})
				if p != .2 || held != want {
					t.Fatalf("ceiling %q, job %q: probability %v, withheld %v", ceiling, job, p, held)
				}
			}
		}
	}
	t.Setenv("SUBCONSCIOUS_WITHHOLD", "0")
	if p, held := a.withhold(noteRecord{Agent: "mind", Stimulus: "prompt", Job: "hello"}); p != 0 || held {
		t.Fatalf("disabled withholding = %v, %v", p, held)
	}
	if _, err := os.Stat(filepath.Join(a.state, "withheld.json")); !os.IsNotExist(err) {
		t.Fatalf("withholding created counter state: %v", err)
	}
}

func TestWithholdingRestoresNoteAfterTerminalPublicationFailure(t *testing.T) {
	t.Setenv("SUBCONSCIOUS_WITHHOLD", "0.5")
	h := newHookHarness(t)
	path := hookPlant(t, h.a.state, "s1", "j1", 0)
	ledger := filepath.Join(h.a.state, "ledger.jsonl")
	if err := os.Mkdir(ledger, 0o700); err != nil {
		t.Fatal(err)
	}
	if output := hookRun(t, h.a, []string{"hook", "tool"}, hookTestEvent("s1")); output != "" {
		t.Fatalf("failed publication showed a note: %q", output)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("failed publication did not restore note: %v", err)
	}
	if pending, err := h.a.readFollowups("s1"); err != nil || len(pending) != 0 {
		t.Fatalf("failed publication queued followup: %v, %v", pending, err)
	}
	if err := os.Remove(ledger); err != nil {
		t.Fatal(err)
	}
	if output := hookRun(t, h.a, []string{"hook", "tool"}, hookTestEvent("s1")); output != "" {
		t.Fatalf("retry showed a withheld note: %q", output)
	}
	if rows := hookEvents(t, h.a.state, "withheld"); len(rows) != 1 || rows[0]["withhold_p"] != .5 {
		t.Fatalf("retry changed withholding probability: %v", rows)
	}
	if pending, err := h.a.readFollowups("s1"); err != nil || len(pending) != 1 {
		t.Fatalf("successful retry followups: %v, %v", pending, err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("successful retry retained note: %v", err)
	}
	if _, err := os.Stat(filepath.Join(h.a.state, "withheld.json")); !os.IsNotExist(err) {
		t.Fatalf("failed publication created counter state: %v", err)
	}
}

func TestHookWithholdsByNeedAndStillChecksIn(t *testing.T) {
	t.Setenv("SUBCONSCIOUS_WITHHOLD", "0.5") // the job ID "j1" draws below 0.1
	h := newHookHarness(t)
	hookPlant(t, h.a.state, "s1", "j1", 0)
	if output := hookRun(t, h.a, []string{"hook", "tool"}, hookTestEvent("s1")); output != "" {
		t.Fatalf("a withheld note reached the agent: %q", output)
	}
	rows := hookEvents(t, h.a.state, "withheld")
	if len(rows) != 1 || rows[0]["withhold_p"] != 0.5 || len(hookEvents(t, h.a.state, "delivered")) != 0 {
		t.Fatalf("withheld rows = %v", rows)
	}
	if pending, _ := h.a.readFollowups("s1"); len(pending) != 1 {
		t.Fatalf("a withheld note got no check-in: %v", pending)
	}
	// The verdict on a withheld note is a comparison point, never evidence about the sub-mind.
	if err := h.a.saveVerdict(ledgerRow{Job: "j1", Agent: "mind", Via: "withheld"}, "mind", "followup", verdict{Verdict: "used"}); err != nil {
		t.Fatal(err)
	}
	if len(hookEvents(t, h.a.state, "checked")) != 1 || len(hookEvents(t, h.a.state, "reviewed")) != 0 {
		t.Fatal("a withheld note's verdict was recorded as a review")
	}
	// A rule whose keep-or-retire call is made has no need for learning, so nothing is withheld.
	rule := "research/"
	if err := writeJSON(filepath.Join(h.a.state, "rules.json"), map[string]rulePolicy{rule: {Need: 0, Wake: 1}}); err != nil {
		t.Fatal(err)
	}
	agent, stimulus, _ := strings.Cut(rule, "/")
	if p := h.a.withholdRate(noteRecord{Agent: agent, Stimulus: stimulus}); p != 0 {
		t.Fatalf("a decided rule still withholds with probability %v", p)
	}
	if p := h.a.withholdRate(noteRecord{Agent: "new-mind", Stimulus: "prompt"}); p != 0.5 {
		t.Fatalf("a rule with no report withholds with probability %v, want the ceiling", p)
	}
}

func TestDashboardValueHistoryPreservesRuleCoverage(t *testing.T) {
	h := newHookHarness(t)
	mean := .01
	unknown := "research cost: rules without a priced research run have no utility"
	reports := []valueReport{
		{Generated: valueT0, Rules: []*ruleValue{{Agent: "unknown"}}, Unknown: []string{unknown}},
		{Generated: valueT0.Add(time.Hour), UtilityPerWake: &mean, Rules: []*ruleValue{{Agent: "valued", Utility: &[3]float64{0, mean, .02}}, {Agent: "unknown"}}, Unknown: []string{unknown}},
		{Generated: valueT0.Add(2 * time.Hour), UtilityPerWake: &mean, Rules: []*ruleValue{{Agent: "valued", Utility: &[3]float64{0, mean, .02}}}},
	}
	var history strings.Builder
	for _, report := range reports {
		line, err := json.Marshal(report)
		if err != nil {
			t.Fatal(err)
		}
		history.Write(line)
		history.WriteByte('\n')
	}
	if err := os.WriteFile(filepath.Join(h.a.state, "value-history.jsonl"), []byte(history.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := writeJSON(filepath.Join(h.a.state, "value.json"), reports[1]); err != nil {
		t.Fatal(err)
	}
	view := dashboardJSON(t, h.a, "").Value
	if view.Latest == nil || len(view.Latest.Rules) != 2 || len(view.History) != 3 {
		t.Fatalf("dashboard value = %+v", view)
	}
	for i, want := range [][2]int{{0, 1}, {1, 2}, {1, 1}} {
		point := view.History[i]
		if point.ValuedRules != want[0] || point.TotalRules != want[1] || !point.At.Equal(reports[i].Generated) {
			t.Fatalf("history point %d = %+v", i, point)
		}
		if i < 2 && (len(point.Unknown) != 1 || point.Unknown[0] != unknown) {
			t.Fatalf("history point %d lost unknown costs: %+v", i, point)
		}
		if (point.Utility == nil) != (i == 0) || (point.Utility != nil && *point.Utility != mean) {
			t.Fatalf("history point %d changed utility: %+v", i, point)
		}
	}
}

func valueCalls(t *testing.T, a app, calls map[string]string) {
	t.Helper()
	minds, err := a.loadMinds(nil, true)
	if err != nil {
		t.Fatal(err)
	}
	report := valueReport{Generated: time.Now().UTC()}
	for name, call := range calls {
		stimuli := []string{"prompt"}
		for _, mind := range minds {
			if mind.Name == name {
				stimuli = append(stimuli, "turns")
				for _, word := range mind.Words {
					stimuli = append(stimuli, ruleStimulus("word", word))
				}
			}
		}
		for _, stimulus := range stimuli {
			report.Rules = append(report.Rules, &ruleValue{Agent: name, Stimulus: stimulus, Wakes: minExperience, Call: call})
		}
	}
	if err := os.MkdirAll(a.state, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := writeJSONAtomic(filepath.Join(a.state, "value.json"), report); err != nil {
		t.Fatal(err)
	}
}
