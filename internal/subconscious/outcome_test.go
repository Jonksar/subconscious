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

var outcomeBook = priceBook{Schema: 1, Rates: []priceRate{{Model: "m", Version: "v1", Effective: "2026-01-01", Basis: "api", Input: 1, CacheRead: .1, CacheWrite: 1.25, CacheWrite1h: usdPtr(2), Output: 5}}}

// transcript builds a Claude Code transcript where every assistant message
// costs exactly $1 at outcomeBook (one million uncached input tokens).
type transcript struct {
	lines []string
	n     int
}

func (t *transcript) assistant(model string, tools ...map[string]any) *transcript {
	t.n++
	content := []map[string]any{{"type": "text", "text": "thinking"}}
	for i, tool := range tools {
		block := map[string]any{"type": "tool_use", "id": fmt.Sprintf("tool-%d-%d", t.n, i)}
		for k, v := range tool {
			block[k] = v
		}
		content = append(content, block)
	}
	line, _ := json.Marshal(map[string]any{
		"type": "assistant", "timestamp": "2026-12-01T10:00:00Z",
		"message": map[string]any{"id": fmt.Sprintf("msg-%d", t.n), "model": model, "content": content,
			"usage": map[string]any{"input_tokens": 1_000_000, "cache_read_input_tokens": 0, "cache_creation_input_tokens": 0, "output_tokens": 0, "service_tier": "standard"}},
	})
	t.lines = append(t.lines, string(line))
	return t
}

func (t *transcript) human(text string) *transcript {
	line, _ := json.Marshal(map[string]any{"type": "user", "message": map[string]any{"role": "user", "content": text}})
	t.lines = append(t.lines, string(line))
	return t
}

func (t *transcript) result(tool string, failed bool) *transcript {
	line, _ := json.Marshal(map[string]any{"type": "user", "message": map[string]any{"role": "user",
		"content": []map[string]any{{"type": "tool_result", "tool_use_id": tool, "is_error": failed}}}})
	t.lines = append(t.lines, string(line))
	return t
}

func edit(file, old, new string) map[string]any {
	return map[string]any{"name": "Edit", "input": map[string]any{"file_path": file, "old_string": old, "new_string": new}}
}

func bash(command string) map[string]any {
	return map[string]any{"name": "Bash", "input": map[string]any{"command": command}}
}

func (t *transcript) scan(tb testing.TB) transcriptScan {
	tb.Helper()
	s, err := scanTranscript(strings.NewReader(strings.Join(t.lines, "\n")+"\n"), "session", outcomeBook)
	if err != nil {
		tb.Fatal(err)
	}
	return s
}

func TestScanTranscriptPricesWrongPathSpans(t *testing.T) {
	for _, tc := range []struct {
		name  string
		build func(*transcript)
		class string
		usd   float64
		total float64
	}{
		{"exact undo of an earlier edit", func(t *transcript) {
			t.human("add the field").assistant("m", edit("a.go", "x", "y")).assistant("m").assistant("m", edit("a.go", "y", "x"))
		}, "undone_edit", 3, 3},
		{"re-edit after a failed check", func(t *transcript) {
			t.human("fix it").assistant("m", edit("a.go", "x", "y")).assistant("m", bash("go test ./...")).
				result("tool-2-0", true).assistant("m", edit("a.go", "y", "z"))
		}, "fix_after_failed_check", 3, 3},
		{"user correction", func(t *transcript) {
			t.human("rename it").assistant("m").assistant("m").human("no, that's the wrong file").assistant("m")
		}, "user_correction", 2, 3},
		{"git revert", func(t *transcript) {
			t.human("try it").assistant("m").assistant("m", edit("a.go", "x", "y")).assistant("m", bash("git checkout -- a.go"))
		}, "git_revert", 2, 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var tr transcript
			tc.build(&tr)
			s := tr.scan(t)
			if len(s.spans) != 1 || s.spans[0].Class != tc.class || s.spans[0].USD != tc.usd {
				t.Fatalf("spans = %+v, want one %s span of $%v", s.spans, tc.class, tc.usd)
			}
			if total, ok := s.cost(); !ok || total != tc.total {
				t.Fatalf("session cost = %v %v, want %v", total, ok, tc.total)
			}
		})
	}
}

func TestScanTranscriptIgnoresOrdinaryWork(t *testing.T) {
	var tr transcript
	tr.human("add it").assistant("m", edit("a.go", "x", "y")).assistant("m", bash("go test ./...")).
		result("tool-2-0", false).assistant("m", edit("a.go", "y", "z")).human("looks good, now docs").assistant("m", bash("git status")).
		assistant("m", bash("git fetch && git reset --hard origin/main"))
	if s := tr.scan(t); len(s.spans) != 0 {
		t.Fatalf("ordinary work flagged: %+v", s.spans)
	}
}

func TestScanTranscriptDedupesSplitMessages(t *testing.T) {
	var tr transcript
	tr.human("go").assistant("m")
	tr.lines = append(tr.lines, tr.lines[1]) // Claude Code writes one line per content block
	if total, ok := tr.scan(t).cost(); !ok || total != 1 {
		t.Fatalf("cost = %v %v, want one priced message", total, ok)
	}
}

func TestScanTranscriptLeavesUnknownPricesUnknown(t *testing.T) {
	var tr transcript
	tr.human("go").assistant("m", edit("a.go", "x", "y")).assistant("unknown-model", edit("a.go", "y", "x"))
	s := tr.scan(t)
	if _, ok := s.cost(); ok || s.unpriced != 1 {
		t.Fatalf("an unpriced message produced a session cost (unpriced=%d)", s.unpriced)
	}
	if len(s.spans) != 1 || !math.IsNaN(s.spans[0].USD) {
		t.Fatalf("span over an unpriced message = %+v, want unknown", s.spans)
	}
}

func TestOutcomesCLIStoresNoTranscriptText(t *testing.T) {
	root := t.TempDir()
	project := filepath.Join(root, "project")
	if err := os.Mkdir(project, 0o755); err != nil {
		t.Fatal(err)
	}
	var tr transcript
	tr.human("secret prompt text").assistant("m", edit("a.go", "secret-old", "secret-new")).assistant("m", edit("a.go", "secret-new", "secret-old"))
	if err := os.WriteFile(filepath.Join(project, "raw-session-id.jsonl"), []byte(strings.Join(tr.lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	card := filepath.Join(t.TempDir(), "rates.json")
	if err := writeJSON(card, outcomeBook); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SUBCONSCIOUS_TRANSCRIPTS", root)
	t.Setenv("SUBCONSCIOUS_PRICE_CARD", card)
	a := app{state: t.TempDir()}
	var out strings.Builder
	if err := a.outcomesCLI([]string{"7"}, &out); err != nil {
		t.Fatal(err)
	}
	stored, err := os.ReadFile(filepath.Join(a.state, "outcomes.json"))
	if err != nil {
		t.Fatal(err)
	}
	for _, leak := range []string{"secret", "raw-session-id", "a.go"} {
		if strings.Contains(string(stored)+out.String(), leak) {
			t.Fatalf("outcome report leaked %q", leak)
		}
	}
	var report outcomeReport
	if err := json.Unmarshal(stored, &report); err != nil {
		t.Fatal(err)
	}
	c := report.Classes["undone_edit"]
	if report.PricedSessions != 1 || c == nil || c.Spans != 1 || *c.Median != 2 || *report.WrongPathShare != 1 || *report.SpansPerSession != 1 {
		t.Fatalf("report = %+v, class = %+v", report, c)
	}
	if c.Note == "" {
		t.Fatal("a single span was not labelled as thin evidence")
	}
	if report.Generated.After(time.Now()) {
		t.Fatal("future report time")
	}
}
