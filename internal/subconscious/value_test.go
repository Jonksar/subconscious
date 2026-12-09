package subconscious

import (
	"bytes"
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
	start time.Time
}

func (t *transcript) step(model string, tools ...map[string]any) *transcript {
	if t.start.IsZero() {
		t.start = valueT0
	}
	content := []map[string]any{{"type": "text", "text": "working"}}
	var results []map[string]any
	for _, input := range tools {
		name := "Bash"
		if _, ok := input["new_string"]; ok {
			name = "Edit"
		} else if _, ok := input["content"]; ok {
			name = "Write"
		}
		id := fmt.Sprintf("tool-%d-%d", t.n, len(content))
		content = append(content, map[string]any{"type": "tool_use", "id": id, "name": name, "input": input})
		results = append(results, map[string]any{"type": "tool_result", "tool_use_id": id, "content": "success"})
	}
	line, _ := json.Marshal(map[string]any{
		"type": "assistant", "timestamp": t.start.Add(time.Duration(t.n) * time.Minute),
		"message": map[string]any{"id": fmt.Sprint("msg-", t.n), "model": model, "content": content,
			"usage": map[string]any{"input_tokens": 0, "output_tokens": 0, "service_tier": "standard", "cache_creation_input_tokens": 800_000,
				"cache_creation": map[string]any{"ephemeral_5m_input_tokens": 800_000}}},
	})
	t.n++
	t.lines = append(t.lines, string(line))
	if len(results) > 0 {
		line, _ = json.Marshal(map[string]any{"type": "user", "message": map[string]any{"role": "user", "content": results}})
		t.lines = append(t.lines, string(line))
	}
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

func transcriptValue(t *testing.T, tr transcript, more ...transcript) valueReport {
	t.Helper()
	a := app{state: t.TempDir()}
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, "p"), 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "p", "session.jsonl")
	if err := os.WriteFile(path, []byte(tr.text()), 0o600); err != nil {
		t.Fatal(err)
	}
	for i, other := range more {
		otherPath := filepath.Join(root, "p", fmt.Sprintf("session-%d.jsonl", i))
		if err := os.WriteFile(otherPath, []byte(other.text()), 0o600); err != nil {
			t.Fatal(err)
		}
		old := valueT0.Add(-30 * 24 * time.Hour)
		if err := os.Chtimes(otherPath, old, old); err != nil {
			t.Fatal(err)
		}
	}
	card := filepath.Join(t.TempDir(), "rates.json")
	if err := writeJSON(card, valueBook); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SUBCONSCIOUS_TRANSCRIPTS", root)
	t.Setenv("SUBCONSCIOUS_PRICE_CARD", card)
	checkinRows(t, filepath.Join(a.state, "ledger.jsonl"),
		map[string]any{"event": "started", "job": "note", "agent": "rule", "stimulus": "prompt", "at": valueT0.Unix() - 30, "transcript": path},
		map[string]any{"event": "finished", "job": "note", "note": strings.Repeat("n", 40), "priced_calls": []map[string]any{{"usd": .001, "rate": valueBook.Rates[0]}}},
		map[string]any{"event": "delivered", "job": "note", "at": valueT0.Unix() - 30},
		map[string]any{"event": "utility_attempt_finished", "job": "note", "phase": "judge", "priced_calls": []map[string]any{{"usd": .001, "rate": valueBook.Rates[0]}}})
	var report valueReport
	if _, err := a.learn(valueT0.Add(time.Hour), true); err != nil {
		t.Fatal(err)
	}
	if err := readJSON(filepath.Join(a.state, "value.json"), &report); err != nil {
		t.Fatal(err)
	}
	return report
}

func TestValuePricesCompletedMainAgentWork(t *testing.T) {
	for _, tc := range []struct {
		name   string
		modify func(*transcript)
		class  string
	}{
		{"successful reversal", func(tr *transcript) {}, "undone"},
		{"ordinary edit", func(tr *transcript) {
			tr.lines[4] = strings.Replace(tr.lines[4], `"new_string":"x"`, `"new_string":"z"`, 1)
		}, ""},
		{"Write has unknown previous contents", func(tr *transcript) {
			tr.lines[1] = strings.Replace(tr.lines[1], `"file_path":"contract","new_string":"y","old_string":"x"`, `"file_path":"contract","content":"y"`, 1)
			tr.lines[1] = strings.Replace(tr.lines[1], `"name":"Edit"`, `"name":"Write"`, 1)
			tr.lines[4] = strings.Replace(tr.lines[4], `"new_string":"x"`, `"new_string":""`, 1)
		}, ""},
		{"failed first edit", func(tr *transcript) {
			tr.lines[2] = strings.Replace(tr.lines[2], `"type":"tool_result"`, `"is_error":true,"type":"tool_result"`, 1)
		}, ""},
		{"failed reversal", func(tr *transcript) {
			tr.lines[5] = strings.Replace(tr.lines[5], `"type":"tool_result"`, `"is_error":true,"type":"tool_result"`, 1)
		}, ""},
		{"missing first result", func(tr *transcript) { tr.lines[2] = "" }, ""},
		{"missing reversal result", func(tr *transcript) { tr.lines[5] = "" }, ""},
		{"unknown result", func(tr *transcript) {
			tr.lines[5] = strings.Replace(tr.lines[5], `"tool_use_id":"tool-2-1"`, `"tool_use_id":"unknown"`, 1)
		}, ""},
		{"missing tool name", func(tr *transcript) {
			tr.lines[1] = strings.Replace(tr.lines[1], `"name":"Edit",`, "", 1)
		}, ""},
		{"unknown tool name", func(tr *transcript) {
			tr.lines[1] = strings.Replace(tr.lines[1], `"name":"Edit"`, `"name":"Other"`, 1)
		}, ""},
		{"missing tool id", func(tr *transcript) {
			tr.lines[1] = strings.Replace(tr.lines[1], `"id":"tool-0-1",`, "", 1)
		}, ""},
		{"missing result id", func(tr *transcript) {
			tr.lines[2] = strings.Replace(tr.lines[2], `"tool_use_id":"tool-0-1",`, "", 1)
		}, ""},
		{"duplicate messages and results", func(tr *transcript) {
			tr.lines = append(tr.lines, tr.lines[1], tr.lines[2], tr.lines[4], tr.lines[5])
		}, "undone"},
		{"result after next assistant", func(tr *transcript) {
			tr.lines[2], tr.lines[3] = tr.lines[3], tr.lines[2]
		}, "undone"},
		{"result before request", func(tr *transcript) {
			tr.lines[1], tr.lines[2] = tr.lines[2], tr.lines[1]
		}, ""},
		{"sidechain request", func(tr *transcript) {
			tr.lines[1] = strings.Replace(tr.lines[1], `"type":"assistant"`, `"type":"assistant","isSidechain":true`, 1)
		}, ""},
		{"sidechain result", func(tr *transcript) {
			tr.lines[2] = strings.Replace(tr.lines[2], `"type":"user"`, `"type":"user","isSidechain":true`, 1)
		}, ""},
		{"sidechain failed result does not consume main request", func(tr *transcript) {
			side := strings.Replace(tr.lines[2], `"type":"user"`, `"type":"user","isSidechain":true`, 1)
			side = strings.Replace(side, `"type":"tool_result"`, `"type":"tool_result","is_error":true`, 1)
			tr.lines = append(tr.lines[:2], append([]string{side}, tr.lines[2:]...)...)
		}, "undone"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var tr transcript
			tr.human("draft the clause").step("m", write("contract", "x", "y")).step("m").step("m", write("contract", "y", "x"))
			tc.modify(&tr)
			report := transcriptValue(t, tr)
			if tc.class == "" {
				if len(report.Discards) != 0 {
					t.Fatalf("incomplete work flagged: %+v", report.Discards)
				}
			} else if d := report.Discards[tc.class]; d == nil || d.N != 1 || d.Mean == nil || *d.Mean != 3 {
				t.Fatalf("discarded work = %+v, want one %s of $3", d, tc.class)
			}
			steps := 3
			if tc.name == "sidechain request" {
				steps--
			}
			if report.PricedSessions != 1 || report.SessionUSD.Mean == nil || *report.SessionUSD.Mean != float64(steps) {
				t.Fatalf("session spend = %+v over %d priced sessions", report.SessionUSD, report.PricedSessions)
			}
			wantAttention := 10 * (1.25 + float64(steps-1)*.1) / 1e6
			if len(report.Rules) != 1 || report.Rules[0].Attention == nil || math.Abs(*report.Rules[0].Attention-wantAttention) > 1e-12 {
				t.Fatalf("attention changed with tool outcomes: %+v", report.Rules)
			}
		})
	}
}

func TestValueUsesOnlyMainHumanCorrections(t *testing.T) {
	for _, tc := range []struct {
		name      string
		modify    func(*transcript)
		corrected bool
	}{
		{"main human correction", func(tr *transcript) { tr.human("no, that's wrong") }, true},
		{"main human text block correction", func(tr *transcript) {
			tr.lines = append(tr.lines, `{"type":"user","message":{"content":[{"type":"text","text":"no, that's wrong"}]}}`)
		}, true},
		{"sidechain correction", func(tr *transcript) {
			tr.lines = append(tr.lines, `{"type":"user","isSidechain":true,"message":{"content":"no, that's wrong"}}`)
		}, false},
		{"sidechain user leaves main turn intact", func(tr *transcript) {
			tr.lines = append(tr.lines, `{"type":"user","isSidechain":true,"message":{"content":"continue"}}`)
			tr.human("no, that's wrong")
		}, true},
		{"tool result before correction text", func(tr *transcript) {
			tr.lines = append(tr.lines, `{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"unknown"},{"type":"text","text":"no, that's wrong"}]}}`)
		}, false},
		{"tool result after correction text", func(tr *transcript) {
			tr.lines = append(tr.lines, `{"type":"user","message":{"content":[{"type":"text","text":"no, that's wrong"},{"type":"tool_result","tool_use_id":"unknown"}]}}`)
		}, false},
		{"unpriced child with reused main message id", func(tr *transcript) {
			child := strings.Replace(tr.lines[1], `"model":"m"`, `"model":"unknown-model"`, 1)
			child = strings.Replace(child, `"type":"assistant"`, `"type":"assistant","isSidechain":true`, 1)
			tr.lines = append(tr.lines[:1], append([]string{child}, tr.lines[1:]...)...)
		}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var tr transcript
			tr.human("draft").step("m").step("m")
			tc.modify(&tr)
			tr.step("m")
			report := transcriptValue(t, tr)
			if tc.corrected {
				if d := report.Discards["corrected"]; d == nil || d.N != 1 || d.Mean == nil || *d.Mean != 2 {
					t.Fatalf("corrected work = %+v, want $2", d)
				}
			} else if len(report.Discards) != 0 {
				t.Fatalf("nonhuman response discarded main work: %+v", report.Discards)
			}
			if report.PricedSessions != 1 || report.SessionUSD.Mean == nil || *report.SessionUSD.Mean != 3 || len(report.Rules) != 1 || report.Rules[0].Attention == nil || math.Abs(*report.Rules[0].Attention-.0000145) > 1e-12 {
				t.Fatalf("main spend = %+v, attention = %+v", report.SessionUSD, report.Rules)
			}
		})
	}
}

func TestValueKeepsUnpricedMainWorkUnknown(t *testing.T) {
	var tr transcript
	tr.step("m", write("memo", "x", "y")).step("unknown-model", write("memo", "y", "x"))
	report := transcriptValue(t, tr)
	if report.PricedSessions != 0 || report.SessionUSD.Mean != nil || len(report.Discards) != 0 || len(report.Rules) != 1 || report.Rules[0].Attention != nil {
		t.Fatalf("unpriced main work was valued: %+v", report)
	}
}

func TestValueSkipsHostSyntheticMessages(t *testing.T) {
	var tr transcript
	tr.step("m")
	line, _ := json.Marshal(map[string]any{
		"type": "assistant", "timestamp": valueT0.Add(30 * time.Second),
		"message": map[string]any{"id": "synthetic-1", "model": "<synthetic>", "content": []map[string]any{{"type": "text", "text": "limit reached"}},
			"usage": map[string]any{"input_tokens": 0, "output_tokens": 0, "service_tier": nil, "inference_geo": nil}},
	})
	tr.lines = append(tr.lines, string(line))
	tr.step("m")
	report := transcriptValue(t, tr)
	if report.PricedSessions != 1 || report.SessionUSD.Mean == nil || *report.SessionUSD.Mean != 2 {
		t.Fatalf("a host message without a model call changed session pricing: %+v", report.SessionUSD)
	}
}

func TestValueRequiresExplicitMainUsageAndAPIRate(t *testing.T) {
	for _, tc := range []struct {
		name, model, usage string
		known              bool
	}{
		{"missing usage", "m", "", false},
		{"null usage", "m", `null`, false},
		{"empty usage", "m", `{}`, false},
		{"invalid usage shape", "m", `"unknown"`, false},
		{"missing input", "m", `{"output_tokens":0}`, false},
		{"missing output", "m", `{"input_tokens":0}`, false},
		{"null input", "m", `{"input_tokens":null,"output_tokens":0}`, false},
		{"null output", "m", `{"input_tokens":0,"output_tokens":null}`, false},
		{"both null", "m", `{"input_tokens":null,"output_tokens":null}`, false},
		{"explicit API zero", "m", `{"input_tokens":0,"output_tokens":0}`, true},
		{"unknown model zero", "unknown-model", `{"input_tokens":0,"output_tokens":0}`, false},
		{"missing model zero", "", `{"input_tokens":0,"output_tokens":0}`, false},
		{"nonstandard tier zero", "m", `{"input_tokens":0,"output_tokens":0,"service_tier":"priority"}`, false},
		{"nonstandard geography zero", "m", `{"input_tokens":0,"output_tokens":0,"inference_geo":"us"}`, false},
		{"nonstandard speed zero", "m", `{"input_tokens":0,"output_tokens":0,"speed":"fast"}`, false},
		{"negative optional cache count", "m", `{"input_tokens":0,"output_tokens":0,"cache_read_input_tokens":-1}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var tr transcript
			tr.step("m").step(tc.model).human("no, that's wrong")
			var line map[string]any
			if err := json.Unmarshal([]byte(tr.lines[1]), &line); err != nil {
				t.Fatal(err)
			}
			message := line["message"].(map[string]any)
			delete(message, "usage")
			if tc.usage != "" {
				message["usage"] = json.RawMessage(tc.usage)
			}
			encoded, err := json.Marshal(line)
			if err != nil {
				t.Fatal(err)
			}
			tr.lines[1] = string(encoded)
			report := transcriptValue(t, tr)
			if len(report.Rules) != 1 {
				t.Fatalf("rules = %+v", report.Rules)
			}
			rule := report.Rules[0]
			if tc.known {
				if report.PricedSessions != 1 || report.SessionUSD.Mean == nil || *report.SessionUSD.Mean != 1 || report.DiscardedShare == nil || *report.DiscardedShare != 1 || rule.Attention == nil || math.Abs(*rule.Attention-.0000135) > 1e-12 {
					t.Fatalf("explicit API zero lost priced work: %+v, rule %+v", report, rule)
				}
			} else if report.PricedSessions != 0 || report.SessionUSD.Mean != nil || len(report.Discards) != 0 || report.DiscardedShare != nil || rule.Attention != nil || rule.BreakEven != nil || rule.Utility != nil || rule.Call != "explore" || rule.Need != 1 || rule.Wake != 1 {
				t.Fatalf("missing metering or API rate was priced: %+v, rule %+v", report, rule)
			}
		})
	}
}

func TestValueReportsOnlySpendInsideTheWindow(t *testing.T) {
	var resumed transcript
	resumed.start = valueT0.Add(-8 * 24 * time.Hour)
	resumed.step("m", write("memo", "x", "y")).step("unknown-model")
	resumed.start = valueT0
	resumed.step("m").step("m", write("memo", "y", "x")).human("no, that's wrong").step("m")
	resumed.start = valueT0.Add(2 * time.Hour)
	resumed.step("unknown-model")
	var old, future, staleFile transcript
	old.start = valueT0.Add(-8 * 24 * time.Hour)
	old.step("m").human("no, that's wrong")
	future.start = valueT0.Add(2 * time.Hour)
	future.step("m").human("no, that's wrong")
	staleFile.step("m")
	report := transcriptValue(t, resumed, old, future, staleFile)
	if report.Sessions != 2 || report.PricedSessions != 2 || report.SessionUSD.N != 2 || report.SessionUSD.Mean == nil || *report.SessionUSD.Mean != 2 {
		t.Fatalf("window session spend = %+v over %d sessions (%d priced)", report.SessionUSD, report.Sessions, report.PricedSessions)
	}
	for _, class := range []string{"undone", "corrected"} {
		if d := report.Discards[class]; d == nil || d.N != 1 || d.Mean == nil || *d.Mean != 2 {
			t.Fatalf("window %s spend = %+v, want one discard of $2", class, d)
		}
	}
	if report.DiscardedShare == nil || *report.DiscardedShare != .5 {
		t.Fatalf("window discarded share = %v, want 0.5", report.DiscardedShare)
	}
}

func TestValueIncludesBothWindowBoundaries(t *testing.T) {
	var tr transcript
	tr.start = valueT0.Add(time.Hour - 7*24*time.Hour)
	tr.step("m")
	tr.start = valueT0.Add(59 * time.Minute)
	tr.step("m")
	tr.start = valueT0.Add(time.Hour)
	tr.step("unknown-model")
	report := transcriptValue(t, tr)
	if report.Sessions != 1 || report.PricedSessions != 1 || report.SessionUSD.Mean == nil || *report.SessionUSD.Mean != 2 {
		t.Fatalf("inclusive window spend = %+v over %d sessions (%d priced)", report.SessionUSD, report.Sessions, report.PricedSessions)
	}
}

func TestValueExcludesFutureReversalsFromCurrentDiscards(t *testing.T) {
	var tr transcript
	tr.step("m", write("memo", "x", "y"))
	tr.start = valueT0.Add(2 * time.Hour)
	tr.step("m", write("memo", "y", "x"))
	report := transcriptValue(t, tr)
	if report.Sessions != 1 || report.PricedSessions != 1 || report.SessionUSD.Mean == nil || *report.SessionUSD.Mean != 1 || len(report.Discards) != 0 || report.DiscardedShare == nil || *report.DiscardedShare != 0 {
		t.Fatalf("future reversal changed current spend: %+v", report)
	}
}

func TestValueLeavesWindowCoverageUnknownForMissingTimestamps(t *testing.T) {
	for _, model := range []string{"m", "unknown-model"} {
		t.Run(model, func(t *testing.T) {
			var tr transcript
			tr.step("m").step(model).human("no, that's wrong")
			tr.lines[1] = strings.Replace(tr.lines[1], `"timestamp":"2026-12-01T10:01:00Z"`, `"timestamp":null`, 1)
			report := transcriptValue(t, tr)
			if report.Sessions != 1 || report.PricedSessions != 0 || report.SessionUSD.Mean != nil || len(report.Discards) != 0 || report.DiscardedShare != nil {
				t.Fatalf("unassignable message cost was treated as known: %+v", report)
			}
		})
	}
}

func TestValueLeavesNoteAttributionUnknownForInvalidTimestampCoverage(t *testing.T) {
	for _, tc := range []struct {
		name, model, timestamp string
	}{
		{"missing", "unknown-model", ""},
		{"null", "unknown-model", `"timestamp":null,`},
		{"zero", "unknown-model", `"timestamp":"0001-01-01T00:00:00Z",`},
		{"out of order", "m", `"timestamp":"2026-12-01T09:59:00Z",`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := valueFixture(t, 1.0)
			var tr transcript
			tr.step("m").step(tc.model).step("m").human("no, that's wrong")
			tr.lines[1] = strings.Replace(tr.lines[1], `"timestamp":"2026-12-01T10:01:00Z",`, tc.timestamp, 1)
			path := filepath.Join(os.Getenv("SUBCONSCIOUS_TRANSCRIPTS"), "p", "invalid.jsonl")
			if err := os.WriteFile(path, []byte(tr.text()), 0o600); err != nil {
				t.Fatal(err)
			}
			at := float64(valueT0.Unix())
			wake := func(job, event string) {
				rows := []map[string]any{
					{"event": "started", "job": job, "agent": "good", "stimulus": "prompt", "at": at, "transcript": path},
					{"event": "finished", "job": job, "note": strings.Repeat("n", 40), "priced_calls": []map[string]any{{"usd": .001, "rate": valueBook.Rates[0]}}},
					{"event": event, "job": job, "at": at + 30, "withhold_p": .5},
					{"event": "utility_attempt_finished", "job": job, "phase": "judge", "priced_calls": []map[string]any{{"usd": .001, "rate": valueBook.Rates[0]}}},
				}
				if event == "delivered" {
					rows = append(rows, map[string]any{"event": "reviewed", "job": job, "verdict": "used"})
				}
				checkinRows(t, filepath.Join(a.state, "ledger.jsonl"), rows...)
			}
			for i := range 20 {
				wake(fmt.Sprint("invalid-delivered-", i), "delivered")
				wake(fmt.Sprint("invalid-withheld-", i), "withheld")
			}
			wake("invalid-expired", "expired")
			if _, err := a.learn(valueT0.Add(time.Hour), true); err != nil {
				t.Fatal(err)
			}
			var report valueReport
			if err := readJSON(filepath.Join(a.state, "value.json"), &report); err != nil {
				t.Fatal(err)
			}
			if report.Basis != "observational: missed minus used, per used note" || report.AfterMissed.N != 2 || report.AfterUsed.N != 10 || report.NoteValue.Mean == nil || *report.NoteValue.Mean != 2 {
				t.Fatalf("invalid coverage supplied benefit observations: %+v", report)
			}
			if len(report.Rules) != 2 || !slices_contains(report.Unknown, "attention cost") {
				t.Fatalf("invalid coverage report = %+v", report)
			}
			for _, r := range report.Rules {
				if r.Agent == "good" && (r.Attention != nil || r.Utility != nil || r.BreakEven != nil || r.Call != "explore" || r.Need != 1 || a.policy()["good/prompt"].Wake != 1) {
					t.Fatalf("incomplete attribution selected a rule: %+v", r)
				}
				if r.Agent == "bad" && (r.Attention == nil || r.Utility == nil || r.BreakEven == nil || r.Call != "retire" || a.policy()["bad/prompt"].Wake != wakeFloor) {
					t.Fatalf("unrelated priced rule changed: %+v", r)
				}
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
	calls := func(usd any) []map[string]any { return []map[string]any{{"usd": usd, "rate": valueBook.Rates[0]}} }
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
			wake("bad", i, research, path, map[string]any{"event": "delivered"}, map[string]any{"event": "reviewed", "verdict": "ignored", "cause": "off-topic"},
				map[string]any{"event": "utility_attempt_finished", "phase": "judge", "priced_calls": calls(.001)})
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

func TestValueKeepsMixedResearchCostsUnknownForOnlyTheirRule(t *testing.T) {
	for _, tc := range []struct {
		name     string
		finished bool
		calls    []map[string]any
	}{
		{"partially priced run", true, []map[string]any{{"usd": .001, "rate": valueBook.Rates[0]}, {"usd": nil, "rate": valueBook.Rates[0]}}},
		{"quota research", true, []map[string]any{{"usd": 100, "rate": priceRate{Basis: "quota_estimate"}}}},
		{"missing frozen research rate", true, []map[string]any{{"usd": 100}}},
		{"missing research bill", true, nil},
		{"negative research bill", true, []map[string]any{{"usd": -.001, "rate": valueBook.Rates[0]}}},
		{"overflowing research bills", true, []map[string]any{{"usd": 1e308, "rate": valueBook.Rates[0]}, {"usd": 1e308, "rate": valueBook.Rates[0]}}},
		{"unfinished research run", false, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := valueFixture(t, 1.0)
			ledger := filepath.Join(a.state, "ledger.jsonl")
			checkinRows(t, ledger, map[string]any{"event": "started", "job": "unknown-research", "agent": "good", "stimulus": "prompt", "at": valueT0.Unix()})
			if tc.finished {
				checkinRows(t, ledger,
					map[string]any{"event": "finished", "job": "unknown-research", "priced_calls": tc.calls},
					map[string]any{"event": "finished", "job": "unknown-research", "priced_calls": []map[string]any{{"usd": .002, "rate": valueBook.Rates[0]}}})
			}
			if _, err := a.learn(valueT0.Add(time.Hour), true); err != nil {
				t.Fatal(err)
			}
			var report valueReport
			if err := readJSON(filepath.Join(a.state, "value.json"), &report); err != nil {
				t.Fatal(err)
			}
			if len(report.Rules) != 2 || !slices_contains(report.Unknown, "research cost") {
				t.Fatalf("research report = %+v", report)
			}
			if report.NoteValue.Mean == nil || *report.NoteValue.Mean != 2 {
				t.Fatalf("API-priced note value = %+v, want $2", report.NoteValue)
			}
			for _, r := range report.Rules {
				if r.Agent == "good" && (r.Research != nil || r.Utility != nil || r.BreakEven != nil || r.Call != "explore" || r.Need != 1 || a.policy()["good/prompt"].Wake != 1) {
					t.Fatalf("incomplete research cost was valued: %+v", r)
				}
				if r.Agent == "bad" && (r.Research == nil || *r.Research != 1 || r.Utility == nil || r.BreakEven == nil || r.Call != "retire" || a.policy()["bad/prompt"].Wake != wakeFloor) {
					t.Fatalf("unrelated priced rule was disabled: %+v", r)
				}
			}
		})
	}
}

func TestValueChargesResearchAttemptsPerWake(t *testing.T) {
	a := valueFixture(t, 1.0)
	checkinRows(t, filepath.Join(a.state, "ledger.jsonl"),
		map[string]any{"event": "finished", "job": "good0", "note": strings.Repeat("n", 40), "priced_calls": []map[string]any{{"usd": .02, "rate": valueBook.Rates[0]}}},
		map[string]any{"event": "finished", "job": "good0", "note": strings.Repeat("n", 40), "priced_calls": []map[string]any{{"usd": .03, "rate": valueBook.Rates[0]}}})
	if _, err := a.learn(valueT0.Add(time.Hour), true); err != nil {
		t.Fatal(err)
	}
	var report valueReport
	if err := readJSON(filepath.Join(a.state, "value.json"), &report); err != nil {
		t.Fatal(err)
	}
	if len(report.Rules) != 2 || len(report.Unknown) != 0 {
		t.Fatalf("research report = %+v", report)
	}
	for _, r := range report.Rules {
		research, call, wake := 1.0, "retire", wakeFloor
		if r.Agent == "good" {
			research, call, wake = .001+.05/20, "keep", 1
		}
		if r.Research == nil || math.Abs(*r.Research-research) > 1e-12 || r.Attention == nil || math.Abs(*r.Attention-.0000145) > 1e-12 || r.Judging == nil || r.Utility == nil || r.BreakEven == nil {
			t.Fatalf("research attempts for %s = %+v, want %v", r.Agent, r, research)
		}
		utility := r.PNote[1]*(r.PUsed[1]*2-*r.Attention-*r.Judging) - research
		breakEven := (research/r.PNote[1] + *r.Attention + *r.Judging) / r.PUsed[1]
		if math.Abs(r.Utility[1]-utility) > 1e-12 || math.Abs(*r.BreakEven-breakEven) > 1e-12 || r.Call != call || a.policy()[r.Agent+"/prompt"].Wake != wake {
			t.Fatalf("research selection for %s = %+v", r.Agent, r)
		}
	}
}

func TestValueUsesObservedCacheDurationForAttention(t *testing.T) {
	for _, tc := range []struct {
		name      string
		usage     string
		later     bool
		missing1h bool
		known     bool
		spend     float64
		attention float64
	}{
		{"five minute", `{"input_tokens":1000000,"output_tokens":0,"cache_creation_input_tokens":1000000,"cache_creation":{"ephemeral_5m_input_tokens":1000000}}`, false, false, true, 4.25, 10 * (1.25 + .1) / 1e6},
		{"one hour", `{"input_tokens":1000000,"output_tokens":0,"cache_creation_input_tokens":1000000,"cache_creation":{"ephemeral_1h_input_tokens":1000000}}`, false, false, true, 5, 10 * (2 + .1) / 1e6},
		{"mixed duration", `{"input_tokens":1000000,"output_tokens":0,"cache_creation_input_tokens":1000000,"cache_creation":{"ephemeral_5m_input_tokens":500000,"ephemeral_1h_input_tokens":500000}}`, false, false, false, 4.625, 0},
		{"missing one hour rate", `{"input_tokens":1000000,"output_tokens":0,"cache_creation_input_tokens":1000000,"cache_creation":{"ephemeral_1h_input_tokens":1000000}}`, false, true, false, 0, 0},
		{"absent cache writes", `{"input_tokens":1000000,"output_tokens":0}`, false, false, false, 3, 0},
		{"null cache writes", `{"input_tokens":1000000,"output_tokens":0,"cache_creation_input_tokens":null,"cache_creation":null}`, false, false, false, 3, 0},
		{"split-only zero cache writes", `{"input_tokens":1000000,"output_tokens":0,"cache_creation":{"ephemeral_5m_input_tokens":0,"ephemeral_1h_input_tokens":0}}`, false, false, false, 3, 0},
		{"explicit zero cache writes", `{"input_tokens":1000000,"output_tokens":0,"cache_creation_input_tokens":0,"cache_creation":{"ephemeral_5m_input_tokens":0,"ephemeral_1h_input_tokens":0}}`, false, false, true, 3, 10 * (1 + .1) / 1e6},
		{"explicit zero cache writes without split", `{"input_tokens":1000000,"output_tokens":0,"cache_creation_input_tokens":0}`, false, false, true, 3, 10 * (1 + .1) / 1e6},
		{"missing mandatory usage", `{}`, false, false, false, 0, 0},
		{"later mixed duration only reads note", `{"input_tokens":1000000,"output_tokens":0,"cache_creation_input_tokens":1000000,"cache_creation":{"ephemeral_5m_input_tokens":500000,"ephemeral_1h_input_tokens":500000}}`, true, false, true, 4.625, 10 * (1.25 + .1) / 1e6},
		{"later absent cache writes only reads note", `{"input_tokens":1000000,"output_tokens":0}`, true, false, true, 3, 10 * (1.25 + .1) / 1e6},
		{"later null cache writes only reads note", `{"input_tokens":1000000,"output_tokens":0,"cache_creation_input_tokens":null,"cache_creation":null}`, true, false, true, 3, 10 * (1.25 + .1) / 1e6},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := valueFixture(t, 1.0)
			rate := valueBook.Rates[0]
			rate.Model = "cache"
			if tc.missing1h {
				rate.CacheWrite1h = nil
			}
			book := priceBook{Schema: 1, Rates: append(append([]priceRate{}, valueBook.Rates...), rate)}
			if err := writeJSON(os.Getenv("SUBCONSCIOUS_PRICE_CARD"), book); err != nil {
				t.Fatal(err)
			}
			var tr transcript
			tr.step("m").step("m").step("m")
			i := 1
			if tc.later {
				i = 2
			}
			var line map[string]any
			if err := json.Unmarshal([]byte(tr.lines[i]), &line); err != nil {
				t.Fatal(err)
			}
			message := line["message"].(map[string]any)
			message["model"], message["usage"] = "cache", json.RawMessage(tc.usage)
			encoded, err := json.Marshal(line)
			if err != nil {
				t.Fatal(err)
			}
			tr.lines[i] = string(encoded)
			path := filepath.Join(os.Getenv("SUBCONSCIOUS_TRANSCRIPTS"), "p", "cache.jsonl")
			if err := os.WriteFile(path, []byte(tr.text()), 0o600); err != nil {
				t.Fatal(err)
			}
			for i := range 20 {
				for _, event := range []string{"delivered", "withheld"} {
					job := fmt.Sprint(event, i)
					rows := []map[string]any{
						{"event": "started", "job": job, "agent": "cache", "stimulus": "prompt", "at": valueT0.Unix(), "transcript": path},
						{"event": "finished", "job": job, "note": strings.Repeat("n", 40), "priced_calls": []map[string]any{{"usd": .001, "rate": valueBook.Rates[0]}}},
						{"event": event, "job": job, "at": valueT0.Unix() + 30, "withhold_p": .5},
						{"event": "utility_attempt_finished", "job": job, "phase": "judge", "priced_calls": []map[string]any{{"usd": .001, "rate": valueBook.Rates[0]}}},
					}
					if event == "delivered" {
						rows = append(rows, map[string]any{"event": "reviewed", "job": job, "verdict": "used"})
					}
					checkinRows(t, filepath.Join(a.state, "ledger.jsonl"), rows...)
				}
			}
			if _, err := a.learn(valueT0.Add(time.Hour), true); err != nil {
				t.Fatal(err)
			}
			var report valueReport
			if err := readJSON(filepath.Join(a.state, "value.json"), &report); err != nil {
				t.Fatal(err)
			}
			priced, spend := 5, (16+tc.spend)/5
			if tc.missing1h || tc.usage == `{}` {
				priced, spend = 4, 4
			}
			if report.Sessions != 5 || report.PricedSessions != priced || report.SessionUSD.Mean == nil || math.Abs(*report.SessionUSD.Mean-spend) > 1e-12 {
				t.Fatalf("duration changed main spend coverage: %+v", report)
			}
			if len(report.Rules) != 3 {
				t.Fatalf("rules = %+v", report.Rules)
			}
			for _, r := range report.Rules {
				if r.Agent != "cache" {
					continue
				}
				if tc.known {
					// No discard follows any note here, so G is unknown and the
					// rule stays undecided even though its attention is priced.
					if r.Attention == nil || math.Abs(*r.Attention-tc.attention) > 1e-12 || r.Utility != nil || r.BreakEven == nil || r.Call != "explore" || r.Need != 1 {
						t.Fatalf("observed duration attention = %+v, want %v", r, tc.attention)
					}
				} else if r.Attention != nil || r.Utility != nil || r.BreakEven != nil || r.Call != "explore" || r.Need != 1 || a.policy()["cache/prompt"].Wake != 1 {
					t.Fatalf("unknown duration selected a rule: %+v", r)
				}
			}
			if slices_contains(report.Unknown, "attention cost") == tc.known {
				t.Fatalf("attention coverage = %v", report.Unknown)
			}
			if tc.known {
				if report.Basis != "randomised: withheld minus delivered, per delivered note" || report.AfterMissed.N != 20 || report.AfterUsed.N != 20 {
					t.Fatalf("priced duration lost delivered/withheld observations: %+v", report)
				}
			} else if report.Basis != "observational: missed minus used, per used note" || report.AfterMissed.N != 2 || report.AfterUsed.N != 10 {
				t.Fatalf("unknown duration supplied delivered/withheld observations: %+v", report)
			}
		})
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
				map[string]any{"event": "finished", "job": "unpriced", "note": "a useful note", "priced_calls": []map[string]any{{"usd": .001, "rate": valueBook.Rates[0]}}},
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
				map[string]any{"event": "finished", "job": "young", "note": strings.Repeat("n", 40), "priced_calls": []map[string]any{{"usd": .001, "rate": valueBook.Rates[0]}}},
				map[string]any{"event": "delivered", "job": "young", "at": at + 30},
				map[string]any{"event": "utility_attempt_finished", "job": "young", "phase": "judge", "priced_calls": []map[string]any{{"usd": 100, "rate": valueBook.Rates[0]}}})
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
							u := pNote*(pUsed*g-*r.Attention-*r.Judging) - *r.Research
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

func TestValuePricesEachRulesJudgingSeparately(t *testing.T) {
	a := valueFixture(t, .001)
	at := float64(valueT0.Unix())
	for i := range 20 {
		job := fmt.Sprint("expensive", i)
		checkinRows(t, filepath.Join(a.state, "ledger.jsonl"),
			map[string]any{"event": "started", "job": job, "agent": "expensive", "stimulus": "prompt", "at": at, "transcript": filepath.Join(os.Getenv("SUBCONSCIOUS_TRANSCRIPTS"), "p", "used0.jsonl")},
			map[string]any{"event": "finished", "job": job, "note": strings.Repeat("n", 40), "priced_calls": []map[string]any{{"usd": .001, "rate": valueBook.Rates[0]}}},
			map[string]any{"event": "delivered", "job": job, "at": at + 30},
			map[string]any{"event": "reviewed", "job": job, "verdict": "used"},
			map[string]any{"event": "utility_attempt_finished", "job": job, "phase": "judge", "attempt_id": "judge", "priced_calls": []map[string]any{{"usd": 100, "rate": valueBook.Rates[0]}}})
	}
	if _, err := a.learn(valueT0.Add(time.Hour), true); err != nil {
		t.Fatal(err)
	}
	var report valueReport
	if err := readJSON(filepath.Join(a.state, "value.json"), &report); err != nil {
		t.Fatal(err)
	}
	found := 0
	for _, r := range report.Rules {
		cost, call, wake := .001, "keep", 1.0
		switch r.Agent {
		case "good":
		case "expensive":
			cost, call, wake = 100, "retire", wakeFloor
		default:
			continue
		}
		found++
		if r.Judging == nil || math.Abs(*r.Judging-cost) > 1e-12 || r.Utility == nil || r.BreakEven == nil {
			t.Fatalf("%s judging or utility = %+v", r.Agent, r)
		}
		utility := r.PNote[1]*(r.PUsed[1]*2-*r.Attention-cost) - *r.Research
		breakEven := (*r.Research/r.PNote[1] + *r.Attention + cost) / r.PUsed[1]
		if math.Abs(r.Utility[1]-utility) > 1e-12 || math.Abs(*r.BreakEven-breakEven) > 1e-12 || r.Call != call || a.policy()[r.Agent+"/prompt"].Wake != wake {
			t.Fatalf("%s selection = %+v, want utility %v, break-even %v, call %s, wake %v", r.Agent, r, utility, breakEven, call, wake)
		}
	}
	if found != 2 {
		t.Fatalf("priced sibling rules = %d, want 2", found)
	}
}

func TestValueJudgingChargesAllAttemptsPerNote(t *testing.T) {
	a := valueFixture(t, 1.0)
	ledger := filepath.Join(a.state, "ledger.jsonl")
	at := float64(valueT0.Unix())
	checkinRows(t, ledger,
		map[string]any{"event": "utility_attempt_started", "job": "good0", "phase": "judge", "attempt_id": "retry"},
		map[string]any{"event": "utility_attempt_finished", "job": "good0", "phase": "judge", "attempt_id": "retry", "priced_calls": []map[string]any{{"usd": .02, "rate": valueBook.Rates[0]}}},
		map[string]any{"event": "utility_attempt_finished", "job": "good0", "phase": "judge", "attempt_id": "retry", "priced_calls": []map[string]any{{"usd": .02, "rate": valueBook.Rates[0]}}},
		map[string]any{"event": "utility_attempt_started", "job": "good0", "phase": "judge", "attempt_id": "manual"},
		map[string]any{"event": "utility_attempt_finished", "job": "good0", "phase": "judge", "attempt_id": "manual", "priced_calls": []map[string]any{{"usd": .03, "rate": valueBook.Rates[0]}}},
		map[string]any{"event": "started", "job": "held", "agent": "good", "stimulus": "prompt", "at": at},
		map[string]any{"event": "finished", "job": "held", "note": "withheld note", "priced_calls": []map[string]any{{"usd": .001, "rate": valueBook.Rates[0]}}},
		map[string]any{"event": "withheld", "job": "held", "at": at + 30, "withhold_p": .5},
		map[string]any{"event": "utility_attempt_started", "job": "held", "phase": "judge", "attempt_id": "retry"},
		map[string]any{"event": "utility_attempt_finished", "job": "held", "phase": "judge", "attempt_id": "retry", "priced_calls": []map[string]any{{"usd": .04, "rate": valueBook.Rates[0]}}},
		map[string]any{"event": "utility_attempt_finished", "job": "held", "phase": "judge", "attempt_id": "retry", "priced_calls": []map[string]any{{"usd": .04, "rate": valueBook.Rates[0]}}},
		map[string]any{"event": "utility_attempt_started", "job": "held", "phase": "judge", "attempt_id": "manual"},
		map[string]any{"event": "utility_attempt_finished", "job": "held", "phase": "judge", "attempt_id": "manual", "priced_calls": []map[string]any{{"usd": .01, "rate": valueBook.Rates[0]}}},
		map[string]any{"event": "started", "job": "unjudged", "agent": "good", "stimulus": "prompt", "at": at},
		map[string]any{"event": "finished", "job": "unjudged", "priced_calls": []map[string]any{{"usd": .001, "rate": valueBook.Rates[0]}}},
		map[string]any{"event": "withheld", "job": "unjudged", "at": at + 30, "withhold_p": .5})
	if _, err := a.learn(valueT0.Add(time.Hour), true); err != nil {
		t.Fatal(err)
	}
	var report valueReport
	if err := readJSON(filepath.Join(a.state, "value.json"), &report); err != nil {
		t.Fatal(err)
	}
	for _, r := range report.Rules {
		judging := .001
		if r.Agent == "good" {
			judging = .01
		}
		if r.Attention == nil || math.Abs(*r.Attention-.0000145) > 1e-12 || r.Judging == nil || math.Abs(*r.Judging-judging) > 1e-12 || r.Utility == nil {
			t.Fatalf("priced rule = %+v", r)
		}
		want := r.PNote[1]*(r.PUsed[1]*2-.0000145-judging) - *r.Research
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
		{"unpriced retry", "good0", "utility_attempt_finished", []map[string]any{{"usd": .02, "rate": valueBook.Rates[0]}, {"usd": nil, "rate": valueBook.Rates[0]}}},
		{"quota judging", "good0", "utility_attempt_finished", []map[string]any{{"usd": 100, "rate": priceRate{Basis: "quota_estimate"}}}},
		{"missing frozen judging rate", "good0", "utility_attempt_finished", []map[string]any{{"usd": 100}}},
		{"missing retry bill", "good0", "utility_attempt_finished", nil},
		{"unfinished retry", "good0", "utility_attempt_started", nil},
		{"unpriced withheld job", "held", "utility_attempt_finished", []map[string]any{{"usd": nil, "rate": valueBook.Rates[0]}}},
		{"unfinished withheld job", "held", "utility_attempt_started", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := valueFixture(t, 1.0)
			at := float64(valueT0.Unix())
			checkinRows(t, filepath.Join(a.state, "ledger.jsonl"),
				map[string]any{"event": "started", "job": "held", "agent": "good", "stimulus": "prompt", "at": at},
				map[string]any{"event": "finished", "job": "held", "priced_calls": []map[string]any{{"usd": .001, "rate": valueBook.Rates[0]}}},
				map[string]any{"event": "withheld", "job": "held", "at": at + 30, "withhold_p": .5},
				map[string]any{"event": tc.event, "job": tc.job, "phase": "judge", "attempt_id": "unknown", "priced_calls": tc.calls})
			if _, err := a.learn(valueT0.Add(time.Hour), true); err != nil {
				t.Fatal(err)
			}
			var report valueReport
			if err := readJSON(filepath.Join(a.state, "value.json"), &report); err != nil {
				t.Fatal(err)
			}
			if !slices_contains(report.Unknown, "judging cost") {
				t.Fatalf("unknown = %v", report.Unknown)
			}
			if report.NoteValue.Mean == nil || *report.NoteValue.Mean != 2 {
				t.Fatalf("API-priced note value = %+v, want $2", report.NoteValue)
			}
			for _, r := range report.Rules {
				if r.Agent == "good" && (r.Judging != nil || r.Utility != nil || r.BreakEven != nil || r.Call != "explore" || r.Need != 1 || a.policy()["good/prompt"].Wake != 1) {
					t.Fatalf("incomplete judging cost was valued: %+v", r)
				}
				if r.Agent == "bad" && (r.Judging == nil || math.Abs(*r.Judging-.001) > 1e-12 || r.Utility == nil || r.BreakEven == nil || r.Call != "retire" || a.policy()["bad/prompt"].Wake != wakeFloor) {
					t.Fatalf("unrelated priced rule was disabled: %+v", r)
				}
			}
		})
	}
}

func TestValueChargesBindingToItsOwnerAcrossNoteStates(t *testing.T) {
	for _, state := range []string{"delivered", "withheld", "expired", "merged"} {
		t.Run(state, func(t *testing.T) {
			a := valueFixture(t, 1.0)
			if _, err := a.learn(valueT0.Add(time.Hour), true); err != nil {
				t.Fatal(err)
			}
			var before valueReport
			if err := readJSON(filepath.Join(a.state, "value.json"), &before); err != nil {
				t.Fatal(err)
			}
			for _, r := range before.Rules {
				if r.Agent == "good" && (r.Call != "keep" || a.policy()["good/prompt"].Wake != 1) {
					t.Fatalf("owner rule before binding = %+v", r)
				}
			}
			at := float64(valueT0.Unix())
			checkinRows(t, filepath.Join(a.state, "ledger.jsonl"),
				map[string]any{"event": "started", "job": "owner", "agent": "good", "stimulus": "prompt", "at": at, "group": "batch", "transcript": filepath.Join(os.Getenv("SUBCONSCIOUS_TRANSCRIPTS"), "p", "used0.jsonl")},
				map[string]any{"event": "finished", "job": "owner", "note": strings.Repeat("n", 40), "priced_calls": []map[string]any{{"usd": .001, "rate": valueBook.Rates[0]}}},
				map[string]any{"event": "started", "job": "sibling", "agent": "bad", "stimulus": "prompt", "at": at, "group": "batch"},
				map[string]any{"event": "finished", "job": "sibling", "note": "sibling note", "priced_calls": []map[string]any{{"usd": 1, "rate": valueBook.Rates[0]}}},
				map[string]any{"event": "utility_attempt_started", "job": "owner", "phase": "binding", "attempt_id": "failed"},
				map[string]any{"event": "utility_attempt_finished", "job": "owner", "phase": "binding", "attempt_id": "failed", "exit": 7, "priced_calls": []map[string]any{{"usd": 40, "rate": valueBook.Rates[0]}}},
				map[string]any{"event": "utility_attempt_finished", "job": "owner", "phase": "binding", "attempt_id": "failed", "exit": 7, "priced_calls": []map[string]any{{"usd": 40, "rate": valueBook.Rates[0]}}},
				map[string]any{"event": "bind-failed", "group": "batch"},
				map[string]any{"event": "utility_attempt_started", "job": "owner", "phase": "binding", "attempt_id": "retry"},
				map[string]any{"event": "utility_attempt_finished", "job": "owner", "phase": "binding", "attempt_id": "retry", "priced_calls": []map[string]any{{"usd": 60, "rate": valueBook.Rates[0]}}},
				map[string]any{"event": "utility_attempt_started", "job": "owner", "phase": "binding", "attempt_id": "retry"},
				map[string]any{"event": "utility_attempt_finished", "job": "owner", "phase": "binding", "attempt_id": "retry", "priced_calls": []map[string]any{{"usd": 60, "rate": valueBook.Rates[0]}}},
				map[string]any{"event": state, "job": "owner", "at": at + 30, "withhold_p": .5, "into": "sibling"})
			if _, err := a.learn(valueT0.Add(time.Hour), true); err != nil {
				t.Fatal(err)
			}
			var report valueReport
			if err := readJSON(filepath.Join(a.state, "value.json"), &report); err != nil {
				t.Fatal(err)
			}
			if len(report.Rules) != 2 || len(report.Unknown) != 0 {
				t.Fatalf("binding report = %+v", report)
			}
			for _, r := range report.Rules {
				research := 1.0
				if r.Agent == "good" {
					research = .001 + 100.0/21
				}
				if r.Research == nil || math.Abs(*r.Research-research) > 1e-12 || r.Attention == nil || r.Judging == nil || math.Abs(*r.Judging-.001) > 1e-12 || r.Utility == nil || r.BreakEven == nil || report.NoteValue.Mean == nil {
					t.Fatalf("binding attribution for %s = %+v, want research %v", r.Agent, r, research)
				}
				utility := r.PNote[1]*(r.PUsed[1]*(*report.NoteValue.Mean)-*r.Attention-*r.Judging) - research
				breakEven := (research/r.PNote[1] + *r.Attention + *r.Judging) / r.PUsed[1]
				if math.Abs(r.Utility[1]-utility) > 1e-12 || math.Abs(*r.BreakEven-breakEven) > 1e-12 || r.Call != "retire" || a.policy()[r.Agent+"/prompt"].Wake != wakeFloor {
					t.Fatalf("binding selection for %s = %+v, want utility %v and break-even %v", r.Agent, r, utility, breakEven)
				}
			}
		})
	}
}

func TestValueKeepsIncompleteBindingCostsUnknownForOnlyTheirOwner(t *testing.T) {
	for _, state := range []string{"delivered", "withheld", "expired", "merged"} {
		for _, tc := range []struct {
			name, event string
			calls       []map[string]any
		}{
			{"partially priced retry", "utility_attempt_finished", []map[string]any{{"usd": .02, "rate": valueBook.Rates[0]}, {"usd": nil, "rate": valueBook.Rates[0]}}},
			{"quota binding", "utility_attempt_finished", []map[string]any{{"usd": 100, "rate": priceRate{Basis: "quota_estimate"}}}},
			{"missing frozen binding rate", "utility_attempt_finished", []map[string]any{{"usd": 100}}},
			{"missing retry bill", "utility_attempt_finished", nil},
			{"unfinished retry", "utility_attempt_started", nil},
		} {
			t.Run(state+"/"+tc.name, func(t *testing.T) {
				a := valueFixture(t, 1.0)
				at := float64(valueT0.Unix())
				checkinRows(t, filepath.Join(a.state, "ledger.jsonl"),
					map[string]any{"event": "started", "job": "owner", "agent": "good", "stimulus": "prompt", "at": at, "group": "batch", "transcript": filepath.Join(os.Getenv("SUBCONSCIOUS_TRANSCRIPTS"), "p", "used0.jsonl")},
					map[string]any{"event": "finished", "job": "owner", "note": strings.Repeat("n", 40), "priced_calls": []map[string]any{{"usd": .001, "rate": valueBook.Rates[0]}}},
					map[string]any{"event": "started", "job": "sibling", "agent": "bad", "stimulus": "prompt", "at": at, "group": "batch"},
					map[string]any{"event": "finished", "job": "sibling", "priced_calls": []map[string]any{{"usd": 1, "rate": valueBook.Rates[0]}}},
					map[string]any{"event": "utility_attempt_finished", "job": "owner", "phase": "binding", "attempt_id": "priced", "priced_calls": []map[string]any{{"usd": .01, "rate": valueBook.Rates[0]}}},
					map[string]any{"event": "utility_attempt_started", "job": "owner", "phase": "binding", "attempt_id": "unknown"},
					map[string]any{"event": tc.event, "job": "owner", "phase": "binding", "attempt_id": "unknown", "priced_calls": tc.calls},
					map[string]any{"event": state, "job": "owner", "at": at + 30, "withhold_p": .5, "into": "sibling"})
				if _, err := a.learn(valueT0.Add(time.Hour), true); err != nil {
					t.Fatal(err)
				}
				var report valueReport
				if err := readJSON(filepath.Join(a.state, "value.json"), &report); err != nil {
					t.Fatal(err)
				}
				if len(report.Rules) != 2 || !slices_contains(report.Unknown, "research cost") {
					t.Fatalf("binding report = %+v", report)
				}
				wantGain := 2.0
				if state == "expired" {
					wantGain = 4.0 / 3
				}
				if report.NoteValue.Mean == nil || math.Abs(*report.NoteValue.Mean-wantGain) > 1e-12 {
					t.Fatalf("API-priced note value = %+v, want $%v", report.NoteValue, wantGain)
				}
				for _, r := range report.Rules {
					if r.Agent == "good" && (r.Research != nil || r.Utility != nil || r.BreakEven != nil || r.Call != "explore" || r.Need != 1 || a.policy()["good/prompt"].Wake != 1) {
						t.Fatalf("incomplete binding cost was valued: %+v", r)
					}
					if r.Agent == "bad" && (r.Research == nil || *r.Research != 1 || r.Utility == nil || r.BreakEven == nil || r.Call != "retire" || a.policy()["bad/prompt"].Wake != wakeFloor) {
						t.Fatalf("unrelated priced sibling was disabled: %+v", r)
					}
				}
			})
		}
	}
}

func slices_contains(list []string, part string) bool {
	return strings.Contains(strings.Join(list, "\n"), part)
}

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
	t.Setenv("SUBCONSCIOUS_WITHHOLD", "1")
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
	plant("hello", "new")
	if output := hookRun(t, a, []string{"hook", "tool"}, hookTestEvent("s1")); output != "" {
		t.Fatalf("unmeasured word reached the agent: %q", output)
	}
	if rows := hookEvents(t, a.state, "withheld"); len(rows) != 2 || rows[1]["withhold_p"] != .5 {
		t.Fatalf("new word inherited another word's policy: %v", rows)
	}
}

func TestHookWithholdingUsesPolicyAndStableJobHash(t *testing.T) {
	for _, tc := range []struct {
		name      string
		env       string
		need      float64
		known     bool
		p         float64
		held      bool
		heldWorld bool
	}{
		{"unmeasured", "1", 0, false, .5, true, true},
		{"learning", "1", .4, true, .2, true, false},
		{"decided", "1", 0, true, 0, false, false},
		{"zero", "0", 1, true, 0, false, false},
		{"unset", "", .4, true, .2, true, false},
		{"empty", "", .4, true, .2, true, false},
		{"numeric nonzero", "0.1", .4, true, .2, true, false},
		{"zero-like", "0.0", .4, true, .2, true, false},
		{"malformed", "no", .4, true, .2, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("SUBCONSCIOUS_WITHHOLD", tc.env)
			if tc.name == "unset" {
				if err := os.Unsetenv("SUBCONSCIOUS_WITHHOLD"); err != nil {
					t.Fatal(err)
				}
			}
			for range 3 {
				for _, job := range []string{"hello", "world"} {
					h := newHookHarness(t)
					policy := map[string]rulePolicy{}
					if tc.known {
						policy["research/"] = rulePolicy{Need: tc.need, Wake: 1}
					}
					if err := writeJSON(filepath.Join(h.a.state, "rules.json"), policy); err != nil {
						t.Fatal(err)
					}
					hookPlant(t, h.a.state, "s1", job, 0)
					output := hookRun(t, h.a, []string{"hook", "tool"}, hookTestEvent("s1"))
					held := tc.held
					if job == "world" {
						held = tc.heldWorld
					}
					event := "delivered"
					if held {
						event = "withheld"
					}
					if rows := hookEvents(t, h.a.state, event); len(rows) != 1 || rows[0]["withhold_p"] != tc.p || strings.Contains(output, hookNote) == held {
						t.Fatalf("job %q: output %q, %s rows %v", job, output, event, rows)
					}
					if pending, err := h.a.readFollowups("s1"); err != nil || len(pending) != 1 {
						t.Fatalf("job %q followups = %v, %v", job, pending, err)
					}
					if _, err := os.Stat(filepath.Join(h.a.state, "withheld.json")); !os.IsNotExist(err) {
						t.Fatalf("withholding created counter state: %v", err)
					}
				}
			}
		})
	}
}

func TestWithholdingRestoresNoteAfterTerminalPublicationFailure(t *testing.T) {
	t.Setenv("SUBCONSCIOUS_WITHHOLD", "1")
	h := newHookHarness(t)
	if err := writeJSON(filepath.Join(h.a.state, "rules.json"), map[string]rulePolicy{"research/": {Need: 1, Wake: 1}}); err != nil {
		t.Fatal(err)
	}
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
	t.Setenv("SUBCONSCIOUS_WITHHOLD", "1")
	h := newHookHarness(t)
	if err := writeJSON(filepath.Join(h.a.state, "rules.json"), map[string]rulePolicy{"research/": {Need: 1, Wake: 1}}); err != nil {
		t.Fatal(err)
	}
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
			rule := &ruleValue{Agent: name, Stimulus: stimulus, Wakes: minExperience, Call: call}
			switch call {
			case "keep":
				rule.Utility = &[3]float64{1, 2, 3}
			case "retire":
				rule.Utility = &[3]float64{-3, -2, -1}
			}
			report.Rules = append(report.Rules, rule)
		}
	}
	if err := os.MkdirAll(a.state, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := writeJSONAtomic(filepath.Join(a.state, "value.json"), report); err != nil {
		t.Fatal(err)
	}
}

func valueBillingRule(t *testing.T, phase string, calls any, started, finished time.Time, missingStart bool, log string, more ...map[string]any) *ruleValue {
	t.Helper()
	a := app{state: t.TempDir()}
	ledger := filepath.Join(a.state, "ledger.jsonl")
	checkinRows(t, ledger, map[string]any{"event": "started", "job": "job", "agent": "mind", "stimulus": "prompt", "at": started.Unix()})
	row := map[string]any{"event": "finished", "job": "job", "at": finished.Unix(), "priced_calls": calls}
	if phase == "research" {
		if calls == nil {
			row["model"], row["input_tokens"], row["cached_input_tokens"], row["output_tokens"] = "m", 2_000_000, 1_000_000, 1_000_000
		}
	} else {
		checkinRows(t, ledger, map[string]any{"event": "finished", "job": "job", "at": finished.Unix(), "priced_calls": []map[string]any{{"usd": .25, "rate": valueBook.Rates[0]}}})
		checkinRows(t, ledger, map[string]any{"event": "delivered", "job": "job", "at": finished.Unix()})
		if !missingStart {
			checkinRows(t, ledger, map[string]any{"event": "utility_attempt_started", "job": "job", "phase": phase, "attempt_id": "attempt", "at": started.Unix()})
		}
		row["event"], row["phase"], row["attempt_id"] = "utility_attempt_finished", phase, "attempt"
	}
	checkinRows(t, ledger, row)
	checkinRows(t, ledger, more...)
	if log != "" && phase != "judge" {
		path := filepath.Join(a.state, "runs", "job")
		if phase == "binding" {
			path = filepath.Join(path, "binding")
		}
		if err := os.MkdirAll(path, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(path, "codex.log"), []byte(log), 0600); err != nil {
			t.Fatal(err)
		}
	}
	var out, stderr bytes.Buffer
	if code := a.run([]string{"value", "3"}, nil, &out, &stderr); code != 0 {
		t.Fatalf("value exited %d: %s", code, &stderr)
	}
	var report valueReport
	if err := json.Unmarshal(out.Bytes(), &report); err != nil || len(report.Rules) != 1 {
		t.Fatalf("value report = %s, error = %v", &out, err)
	}
	return report.Rules[0]
}

func TestValueRepricingPreservesIdentityEvidence(t *testing.T) {
	t.Setenv("SUBCONSCIOUS_TRANSCRIPTS", t.TempDir())
	rate := valueBook.Rates[0]
	rate.AcceptRequested = true
	other := rate
	other.Model, other.Input, other.Output = "other", 10, 50
	card := filepath.Join(t.TempDir(), "prices.json")
	if err := writeJSON(card, priceBook{Schema: 1, Rates: []priceRate{rate, other}}); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SUBCONSCIOUS_PRICE_CARD", card)
	at := time.Now().Add(-time.Hour)
	usage := &tokenUsage{Input: 1_000_000, CacheRead: 1_000_000, Output: 1_000_000}
	const reported = `{"type":"turn.completed","model":"m","usage":{"input_tokens":1,"cached_input_tokens":0,"output_tokens":0}}`
	for _, tc := range []struct {
		name, model, identity, log string
		known                      bool
	}{
		{"reported", "m", "reported", "", true},
		{"unreported", "", "unreported", "", true},
		{"previously requested", "m", "requested", "", true},
		{"different model", "other", "different", "", false},
		{"nested different model", "m", "different", "", false},
		{"conflicting models", "", "rejected", "", false},
		{"failed scan", "", "rejected", "", false},
		{"legacy matching model", "m", "", "", true},
		{"legacy empty model", "", "", "", true},
		{"legacy different stored model", "other", "", "", false},
		{"legacy stored conflict with clean log", "other", "", reported, false},
		{"rejected with clean log", "m", "rejected", reported, false},
		{"different with clean log", "m", "different", reported, false},
		{"reported with contrary log", "m", "reported", reported + "\n" + `{"model":"other"}`, false},
		{"requested with contrary log", "m", "requested", reported + "\n" + `{"model":"other"}`, false},
		{"unreported with incomplete log", "", "unreported", strings.Repeat("x", 256*1024), false},
		{"legacy verified log", "m", "", reported, true},
		{"legacy unreported log", "", "", `{"type":"turn.completed","usage":{}}`, true},
		{"legacy nested conflict", "m", "", reported + "\n" + `{"model":"other"}`, false},
		{"legacy serving conflict", "", "", reported + "\n" + strings.Replace(reported, `"m"`, `"other"`, 1), false},
		{"legacy incomplete scan", "", "", reported + "\n" + strings.Repeat("x", 256*1024), false},
	} {
		for _, phase := range []string{"research", "binding", "judge"} {
			t.Run(tc.name+"/"+phase, func(t *testing.T) {
				calls := []pricedCall{{Model: tc.model, Requested: "m", Identity: tc.identity, Usage: usage}}
				rule := valueBillingRule(t, phase, calls, at, at.Add(time.Minute), false, tc.log)
				cost, want := rule.Research, 6.1
				if phase == "binding" {
					want = 6.35
				} else if phase == "judge" {
					cost = rule.Judging
				}
				known := tc.known
				if phase == "judge" && tc.log != "" {
					known = tc.identity != "rejected" && tc.identity != "different" && tc.model != "other"
				}
				if (cost != nil) != known || cost != nil && !near(*cost, want) {
					t.Fatalf("%s cost = %v, want known=%v, USD=%g", phase, cost, known, want)
				}
			})
		}
	}
}

func TestValueRepricingUsesCallStartDate(t *testing.T) {
	t.Setenv("SUBCONSCIOUS_TRANSCRIPTS", t.TempDir())
	midnight := time.Now().UTC().Truncate(24 * time.Hour)
	started, finished := midnight.Add(-time.Minute), midnight.Add(time.Minute)
	rate := priceRate{Model: "m", Version: "old", Effective: started.Format(time.DateOnly), Basis: "api", Input: 1, CacheRead: .1, Output: 5, AcceptRequested: true}
	newRate := rate
	newRate.Version, newRate.Effective, newRate.Input, newRate.CacheRead, newRate.Output = "new", midnight.Format(time.DateOnly), 10, 1, 50
	usage := &tokenUsage{Input: 1_000_000, CacheRead: 1_000_000, Output: 1_000_000}
	for _, tc := range []struct {
		name                  string
		persisted, missing    bool
		consent, usage, dated bool
		rowOnly               bool
	}{
		{name: "legacy start", consent: true, usage: true, dated: true},
		{name: "persisted call time", persisted: true, consent: true, usage: true, dated: true},
		{name: "missing attempt start", missing: true, consent: true, usage: true, dated: true},
		{name: "persisted without attempt start", persisted: true, missing: true, consent: true, usage: true, dated: true},
		{name: "no consent at start", usage: true, dated: true},
		{name: "missing usage", consent: true, dated: true},
		{name: "no rate at start", consent: true, usage: true},
		{name: "row only start", consent: true, usage: true, dated: true, rowOnly: true},
		{name: "row only no consent", usage: true, dated: true, rowOnly: true},
		{name: "row only no dated rate", consent: true, usage: true, rowOnly: true},
	} {
		for _, phase := range []string{"research", "binding", "judge"} {
			if tc.rowOnly && phase != "research" || tc.missing && phase == "research" {
				continue
			}
			t.Run(tc.name+"/"+phase, func(t *testing.T) {
				old := rate
				old.AcceptRequested = tc.consent
				book := priceBook{Schema: 1, Rates: []priceRate{newRate}}
				if tc.dated {
					book.Rates = append(book.Rates, old)
				}
				card := filepath.Join(t.TempDir(), "prices.json")
				if err := writeJSON(card, book); err != nil {
					t.Fatal(err)
				}
				t.Setenv("SUBCONSCIOUS_PRICE_CARD", card)
				call := pricedCall{Requested: "m"}
				if tc.usage {
					call.Usage = usage
				}
				ledgerStart := started
				if tc.persisted {
					call.PricedAt, ledgerStart = started, midnight
				}
				var calls any = []pricedCall{call}
				log := ""
				if tc.rowOnly {
					calls = nil
					log = `{"type":"turn.completed","usage":{}}`
				}
				rule := valueBillingRule(t, phase, calls, ledgerStart, finished, tc.missing, log)
				cost, want := rule.Research, 6.1
				if phase == "binding" {
					want = 6.35
				} else if phase == "judge" {
					cost = rule.Judging
				}
				known := tc.consent && tc.usage && tc.dated
				if (cost != nil) != known || cost != nil && !near(*cost, want) {
					t.Fatalf("%s cost = %v, want known=%v, USD=%g", phase, cost, known, want)
				}
			})
		}
	}
}

func TestValueRowUsageRespectsIdentityEvidence(t *testing.T) {
	t.Setenv("SUBCONSCIOUS_TRANSCRIPTS", t.TempDir())
	rate := valueBook.Rates[0]
	rate.AcceptRequested = true
	other := rate
	other.Model = "other"
	card := filepath.Join(t.TempDir(), "prices.json")
	if err := writeJSON(card, priceBook{Schema: 1, Rates: []priceRate{rate, other}}); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SUBCONSCIOUS_PRICE_CARD", card)
	at := time.Now().Add(-time.Hour)
	const reported = `{"type":"turn.completed","model":"m","usage":{"input_tokens":1,"cached_input_tokens":0,"output_tokens":0}}`
	for _, tc := range []struct {
		name, log string
		known     bool
	}{
		{"reported requested", reported, true},
		{"verified unreported", `{"type":"turn.completed","usage":{}}`, true},
		{"missing log with consent", "", true},
		{"reported other with rate", strings.Replace(reported, `"m"`, `"other"`, 1), false},
		{"unverified model", `{"model":"m"}`, false},
		{"nested conflict", reported + "\n" + `{"payload":{"model":"other"}}`, false},
		{"conflicting serving models", reported + "\n" + strings.Replace(reported, `"m"`, `"other"`, 1), false},
		{"incomplete scan", reported + "\n" + strings.Repeat("x", 256*1024), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rule := valueBillingRule(t, "research", nil, at, at.Add(time.Minute), false, tc.log)
			if (rule.Research != nil) != tc.known || rule.Research != nil && !near(*rule.Research, 6.1) {
				t.Fatalf("row-only research = %v, want known=%v, USD=6.1", rule.Research, tc.known)
			}
		})
	}
}

func TestValueRepricingLegacyBindingAttemptsUseJobStart(t *testing.T) {
	t.Setenv("SUBCONSCIOUS_TRANSCRIPTS", t.TempDir())
	midnight := time.Now().UTC().Truncate(24 * time.Hour)
	started, finished := midnight.Add(-time.Minute), midnight.Add(time.Minute)
	rate := priceRate{Model: "m", Version: "old", Effective: started.Format(time.DateOnly), Basis: "api", Input: 1, CacheRead: .1, Output: 5, AcceptRequested: true}
	newRate := rate
	newRate.Version, newRate.Effective, newRate.Input, newRate.CacheRead, newRate.Output = "new", midnight.Format(time.DateOnly), 10, 1, 50
	card := filepath.Join(t.TempDir(), "prices.json")
	if err := writeJSON(card, priceBook{Schema: 1, Rates: []priceRate{rate, newRate}}); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SUBCONSCIOUS_PRICE_CARD", card)
	call := pricedCall{Requested: "m", Usage: &tokenUsage{Input: 1_000_000, CacheRead: 1_000_000, Output: 1_000_000}}
	for _, tc := range []struct {
		name, log string
		known     bool
	}{
		{"missing log", "", true},
		{"shared matching log", `{"type":"turn.completed","model":"m","usage":{}}`, true},
		{"shared contrary log", `{"type":"turn.completed","model":"other","usage":{}}`, false},
	} {
		for _, count := range []int{1, 2} {
			t.Run(fmt.Sprintf("%s/%d", tc.name, count), func(t *testing.T) {
				calls := []pricedCall{call}
				want := 12.45
				if count == 2 {
					calls, want = append(calls, call), 24.65
				}
				rule := valueBillingRule(t, "binding", calls, started, finished, true, tc.log,
					map[string]any{"event": "utility_attempt_finished", "job": "job", "phase": "binding", "attempt_id": "retry", "at": finished.Unix(), "priced_calls": calls})
				if (rule.Research != nil) != tc.known || rule.Research != nil && !near(*rule.Research, want) {
					t.Fatalf("binding research = %v, want known=%v, USD=%g", rule.Research, tc.known, want)
				}
			})
		}
	}
}

func TestValueRepricingRejectsUnreadableLog(t *testing.T) {
	t.Setenv("SUBCONSCIOUS_TRANSCRIPTS", t.TempDir())
	rate := valueBook.Rates[0]
	rate.AcceptRequested = true
	card := filepath.Join(t.TempDir(), "prices.json")
	if err := writeJSON(card, priceBook{Schema: 1, Rates: []priceRate{rate}}); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SUBCONSCIOUS_PRICE_CARD", card)
	a := app{state: t.TempDir()}
	if err := os.MkdirAll(filepath.Join(a.state, "runs", "job", "codex.log"), 0700); err != nil {
		t.Fatal(err)
	}
	checkinRows(t, filepath.Join(a.state, "ledger.jsonl"),
		map[string]any{"event": "started", "job": "job", "agent": "mind", "at": time.Now().Add(-time.Hour).Unix()},
		map[string]any{"event": "finished", "job": "job", "model": "m", "input_tokens": 2_000_000, "cached_input_tokens": 1_000_000, "output_tokens": 1_000_000})
	var out, stderr bytes.Buffer
	if code := a.run([]string{"value", "3"}, nil, &out, &stderr); code != 0 {
		t.Fatalf("value exited %d: %s", code, &stderr)
	}
	var report valueReport
	if err := json.Unmarshal(out.Bytes(), &report); err != nil || len(report.Rules) != 1 || report.Rules[0].Research != nil {
		t.Fatalf("unreadable log was valued: %s, error = %v", &out, err)
	}
}

func TestValueExplainsInsufficientSamplesBeforeAbsentOutcomes(t *testing.T) {
	for _, tc := range []struct{ missed, used int }{{0, 0}, {1, 1}, {1, 2}, {2, 1}} {
		t.Run(fmt.Sprintf("missed=%d/used=%d", tc.missed, tc.used), func(t *testing.T) {
			a := app{state: t.TempDir()}
			root := t.TempDir()
			if err := os.Mkdir(filepath.Join(root, "p"), 0o700); err != nil {
				t.Fatal(err)
			}
			t.Setenv("SUBCONSCIOUS_TRANSCRIPTS", root)
			card := filepath.Join(t.TempDir(), "rates.json")
			if err := writeJSON(card, valueBook); err != nil {
				t.Fatal(err)
			}
			t.Setenv("SUBCONSCIOUS_PRICE_CARD", card)
			tr := transcript{start: time.Now().Add(-time.Hour)}
			tr.human("do the task").step("m").step("m")
			path := filepath.Join(root, "p", "session.jsonl")
			if err := os.WriteFile(path, []byte(tr.text()), 0o600); err != nil {
				t.Fatal(err)
			}
			at := tr.start.Unix() + 30
			for i := range tc.missed + tc.used {
				job, event := fmt.Sprint(i), "expired"
				if i >= tc.missed {
					event = "delivered"
				}
				checkinRows(t, filepath.Join(a.state, "ledger.jsonl"),
					map[string]any{"event": "started", "job": job, "agent": "rule", "stimulus": "prompt", "at": at - 30, "transcript": path},
					map[string]any{"event": event, "job": job, "at": at})
				if event == "delivered" {
					checkinRows(t, filepath.Join(a.state, "ledger.jsonl"), map[string]any{"event": "reviewed", "job": job, "verdict": "used"})
				}
			}
			var report valueReport
			if err := json.Unmarshal([]byte(hookRun(t, a, []string{"value", "7"}, nil)), &report); err != nil {
				t.Fatal(err)
			}
			if g := report.NoteValue; g.Mean != nil || g.Lo != nil || g.Hi != nil || report.AfterMissed.N != tc.missed || report.AfterUsed.N != tc.used {
				t.Fatalf("note value = %+v (missed %+v, used %+v)", g, report.AfterMissed, report.AfterUsed)
			}
			if !slices_contains(report.Unknown, "used-note value: needs at least two missed and two used notes in priced sessions") || slices_contains(report.Unknown, "no discarded work followed any note") {
				t.Fatalf("unknown = %v", report.Unknown)
			}
		})
	}
}

// With no discarded work after any note, either arm, the data says nothing
// about what a note is worth. G must be unknown, not a certain $0 that turns
// every rule's utility negative and retires it.
func TestValueLeavesNoteValueUnknownWithoutOutcomeEvents(t *testing.T) {
	a := valueFixture(t, .001)
	for _, name := range []string{"missed0", "missed1"} { // the only discards in the fixture
		var tr transcript
		tr.human("do the task").step("m").step("m").step("m").step("m")
		if err := os.WriteFile(filepath.Join(os.Getenv("SUBCONSCIOUS_TRANSCRIPTS"), "p", name+".jsonl"), []byte(tr.text()), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	report, err := a.measureValue(7, valueT0.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if g := report.NoteValue; g.Mean != nil || g.Lo != nil || g.Hi != nil || report.AfterMissed.N != 2 || report.AfterUsed.N != 10 {
		t.Fatalf("note value = %+v (missed %+v, used %+v)", g, report.AfterMissed, report.AfterUsed)
	}
	if !slices_contains(report.Unknown, "no discarded work followed any note") {
		t.Fatalf("unknown = %v", report.Unknown)
	}
	for _, r := range report.Rules {
		if r.Utility != nil || r.Call != "explore" || r.Need != 1 {
			t.Fatalf("rule %s was decided without a note value: %+v", r.Agent, r)
		}
	}
}
