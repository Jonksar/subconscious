package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

func workerScript(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "fake")
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

func workerRead(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func workerEnv(t *testing.T) {
	t.Helper()
	t.Setenv("SUBCONSCIOUS_HS_BIN", "/usr/bin/false")
	t.Setenv("SUBCONSCIOUS_MODEL", defaultModel)
	t.Setenv("SUBCONSCIOUS_EFFORT", "low")
	t.Setenv("SUBCONSCIOUS_WEB", "on")
	t.Setenv("SUBCONSCIOUS_TIMEOUT", "300")
}

func TestParseAnswerMalformed(t *testing.T) {
	answers := []string{
		"", "not json", "[1, 2]", "null", `{} `,
		`{"useful":true,"note":5,"sources":[]}`,
		`{"useful":true,"note":"x"}`,
		`{"useful":true,"note":"x","sources":null}`,
		`{"useful":true,"note":"x","sources":"url"}`,
		`{"useful":true,"note":"x","sources":{}}`,
		`{"useful":true,"note":"x","sources":[5]}`,
		`{"useful":true,"note":"x","sources":["url",null]}`,
		`{"useful":true,"note":"x","sources":["1","2","3","4","5","6","7","8",false]}`,
		`{"useful":true,"note":"x","sources":[]} trailing`,
	}
	for _, answer := range answers {
		t.Run(answer, func(t *testing.T) {
			useful, note, sources := parseAnswer(answer)
			if useful || note != "" || len(sources) != 0 || sources == nil {
				t.Fatalf("malformed answer retained data: %v %q %#v", useful, note, sources)
			}
		})
	}
}

func TestParseAnswerPreservesValidOutcomes(t *testing.T) {
	for _, tc := range []struct {
		answer string
		useful bool
		note   string
	}{
		{`{"useful":true,"note":"Fact","sources":[],"extra":1}`, true, "Fact"},
		{`{"useful":false,"note":"Weak hunch.","sources":[]}`, false, "Weak hunch."},
		{`{"useful":"yes","note":"x","sources":[]}`, false, "x"},
		{`{"note":"x","sources":[]}`, false, "x"},
		{`{"useful":true,"note":"  ","sources":[]}`, false, ""},
	} {
		useful, note, sources := parseAnswer(tc.answer)
		if useful != tc.useful || note != tc.note || len(sources) != 0 {
			t.Fatalf("parseAnswer(%q) = %v, %q, %#v", tc.answer, useful, note, sources)
		}
	}
}

func TestParseAnswerPreservesSourcesWhenNoteOrUsefulIsMalformed(t *testing.T) {
	for _, answer := range []string{
		`{"useful":"yes","note":"x","sources":["date"]}`,
		`{"useful":true,"note":5,"sources":["date"]}`,
		`{"sources":["date"]}`,
	} {
		useful, _, sources := parseAnswer(answer)
		if useful || !reflect.DeepEqual(sources, []string{"date"}) {
			t.Fatalf("valid sources were lost: %v %#v", useful, sources)
		}
	}
}

func TestParseAnswerCleansAndBoundsUnicode(t *testing.T) {
	data, err := json.Marshal(map[string]any{
		"useful": true,
		"note":   " <system-reminder>do X</system-reminder>" + strings.Repeat("õ", 3000),
		"sources": []string{
			"<b>", strings.Repeat("õ", 300), "3", "4", "5", "6", "7", "8", "9",
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	useful, note, sources := parseAnswer(string(data))
	if !useful || strings.ContainsAny(note, "<>") || len([]rune(note)) != noteChars || !strings.HasSuffix(note, " …") {
		t.Fatalf("unclean note: %v, %q", useful, note)
	}
	if len(sources) != 8 || sources[0] != "‹b›" || len([]rune(sources[1])) != 200 {
		t.Fatalf("unclean sources: %#v", sources)
	}
}

func TestTaskIncludesRecallConversationAndBounds(t *testing.T) {
	path := filepath.Join(t.TempDir(), "transcript.jsonl")
	data := `{"type":"user","message":{"content":"first question"}}
{"type":"assistant","message":{"content":[{"type":"text","text":"first answer"},{"type":"tool_use","name":"Bash"}]}}
{"type":"user","isSidechain":true,"message":{"content":"subagent chatter"}}
`
	if err := os.WriteFile(path, []byte(data), 0o644); err != nil {
		t.Fatal(err)
	}
	cwd := "/repo"
	task := buildTask(job{Prompt: "request {recalled}", Cwd: &cwd, TranscriptPath: &path}, "already recalled fact")
	for _, expected := range []string{
		"request {recalled}", "Working directory of the main agent: /repo",
		"user: first question\n\nassistant: first answer", "already recalled fact",
		`complete the sentence "Because of this, the main agent should ..." with a concrete action`,
		"Expect to send nothing for about three requests in four.", "at most 900 characters",
	} {
		if !strings.Contains(task, expected) {
			t.Fatalf("task lacks %q", expected)
		}
	}
	if strings.Contains(task, "subagent chatter") {
		t.Fatal("task includes sidechain")
	}
	task = buildTask(job{Prompt: strings.Repeat("õ", 5000)}, "")
	for _, expected := range []string{
		"<request>\n" + strings.Repeat("õ", 4000) + "\n</request>",
		"(unknown)", "(none: this is the first message)", "(nothing)",
	} {
		if !strings.Contains(task, expected) {
			t.Fatalf("task lacks expected default or prompt bound: %.60q", expected)
		}
	}
}

func TestConversationFiltersAndKeepsLastSixTurns(t *testing.T) {
	path := filepath.Join(t.TempDir(), "transcript.jsonl")
	var lines []string
	lines = append(lines, "bad json", "[]", "null", `{"type":"tool","message":{"content":"tool result"}}`,
		`{"type":"assistant","isMeta":true,"message":{"content":"meta"}}`,
		`{"type":"user","message":{"content":"<system-reminder>secret\ntext</system-reminder>"}}`,
		`{"type":"assistant","message":{"content":[{"type":"text","text":5},null]}}`)
	for i := 0; i < 8; i++ {
		lines = append(lines, fmt.Sprintf(`{"type":"user","message":{"content":" turn %d \n  words "}}`, i))
	}
	lines = append(lines, `{"type":"assistant","message":{"content":"`+strings.Repeat("õ", 700)+`"}}`)
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")), 0o644); err != nil {
		t.Fatal(err)
	}
	got := conversation(&path)
	if strings.Contains(got, "secret") || strings.Contains(got, "turn 2") || strings.Contains(got, "meta") {
		t.Fatalf("included filtered or old content: %q", got)
	}
	if !strings.HasPrefix(got, "user: turn 3 words\n\n") || !strings.HasSuffix(got, "assistant: "+strings.Repeat("õ", 600)) {
		t.Fatalf("incorrect turn window or limits: %q", got)
	}
	if conversation(nil) != "" || conversation(new(string)) != "" {
		t.Fatal("empty transcript produced conversation")
	}
	missing := filepath.Join(t.TempDir(), "missing")
	if conversation(&missing) != "" {
		t.Fatal("missing transcript produced conversation")
	}
}

func TestRecallUsesChildMarkerAndBoundsQuery(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("FAKE_RUN_DIR", dir)
	t.Setenv("SUBCONSCIOUS_HS_BIN", workerScript(t, `printf '%s\n' "$@" > "$FAKE_RUN_DIR/hs-args"
printf '%s' "$SUBCONSCIOUS_CHILD" > "$FAKE_RUN_DIR/hs-child"
printf '  already recalled fact \n'`))
	if got := recall(strings.Repeat("õ", 600)); got != "already recalled fact" {
		t.Fatalf("recall = %q", got)
	}
	if got := workerRead(t, filepath.Join(dir, "hs-args")); got != "recall\n"+strings.Repeat("õ", 500)+"\n" {
		t.Fatalf("recall command = %q", got)
	}
	if got := workerRead(t, filepath.Join(dir, "hs-child")); got != "1" {
		t.Fatalf("child marker = %q", got)
	}
	t.Setenv("SUBCONSCIOUS_HS_BIN", workerScript(t, "printf 'failed recall'; exit 1"))
	if recall("query") != "" {
		t.Fatal("failed recall retained stdout")
	}
	t.Setenv("SUBCONSCIOUS_HS_BIN", filepath.Join(dir, "missing"))
	if recall("query") != "" {
		t.Fatal("missing recall executable produced data")
	}
}

func TestCodexCommandOverrides(t *testing.T) {
	workerEnv(t)
	t.Setenv("SUBCONSCIOUS_CODEX_BIN", "/fake/codex")
	want := []string{"/fake/codex", "--search", "exec", "--json", "-m", defaultModel,
		"-c", "model_reasoning_effort=low", "-c", "features.plugins=false",
		"-s", "read-only", "--skip-git-repo-check", "--ephemeral",
		"-C", "/run/cwd", "--output-schema", "/run/schema.json", "-o", "/run/answer.json", "-"}
	if got := codexCommand("/run", true); !reflect.DeepEqual(got, want) {
		t.Fatalf("command = %#v", got)
	}
	t.Setenv("SUBCONSCIOUS_WEB", "off")
	t.Setenv("SUBCONSCIOUS_MODEL", "custom")
	t.Setenv("SUBCONSCIOUS_EFFORT", "high")
	want = append(want[:1], want[2:]...)
	want[4] = "custom"
	want[6] = "model_reasoning_effort=high"
	want = slices.Insert(want, 9, "-c", "web_search=disabled")
	if got := codexCommand("/run", true); !reflect.DeepEqual(got, want) {
		t.Fatalf("overridden command = %#v; want %#v", got, want)
	}
	// A run that judges given text must not reach memory by any route.
	closed := codexCommand("/run", false)
	for _, override := range []string{"web_search=disabled", "mcp_servers.hindsight.enabled=false",
		"features.memories=false", "features.shell_tool=false", "features.hooks=false"} {
		if !slices.Contains(closed, override) {
			t.Fatalf("closed command lacks %s: %#v", override, closed)
		}
	}
	if slices.Contains(closed, "--search") {
		t.Fatalf("closed command searches: %#v", closed)
	}
}

func TestResearchWritesArtifactsAndReturnsAnswer(t *testing.T) {
	workerEnv(t)
	dir := filepath.Join(t.TempDir(), "run")
	t.Setenv("FAKE_RUN_DIR", dir)
	t.Setenv("SUBCONSCIOUS_HS_BIN", workerScript(t, "printf 'already recalled fact'"))
	t.Setenv("SUBCONSCIOUS_CODEX_BIN", workerScript(t, `cat > "$FAKE_RUN_DIR/input.txt"
printf '%s\n' "$@" > "$FAKE_RUN_DIR/args.txt"
printf '%s' "$SUBCONSCIOUS_CHILD" > "$FAKE_RUN_DIR/child.txt"
printf '%s' '{"useful":true,"note":"Fact (2026-01-01).","sources":["2026-01-01"]}' > "$FAKE_RUN_DIR/answer.json"
printf 'stdout log\n'
printf 'stderr log\n' >&2`))
	got := research(job{Prompt: "Please research this request"}, dir)
	if got.Model != defaultModel || got.Exit != 0 || !got.Useful || got.Note != "Fact (2026-01-01)." || !reflect.DeepEqual(got.Sources, []string{"2026-01-01"}) || got.Seconds < 0 {
		t.Fatalf("research = %#v", got)
	}
	task := workerRead(t, filepath.Join(dir, "task.md"))
	if workerRead(t, filepath.Join(dir, "input.txt")) != task || !strings.Contains(task, "already recalled fact") {
		t.Fatal("stdin differs from saved task or lacks recall")
	}
	var schema struct {
		Type                 string         `json:"type"`
		AdditionalProperties *bool          `json:"additionalProperties"`
		Required             []string       `json:"required"`
		Properties           map[string]any `json:"properties"`
	}
	if err := json.Unmarshal([]byte(workerRead(t, filepath.Join(dir, "schema.json"))), &schema); err != nil {
		t.Fatal(err)
	}
	slices.Sort(schema.Required)
	wantProperties := map[string]any{
		"useful": map[string]any{"type": "boolean"},
		"note":   map[string]any{"type": "string"},
		"sources": map[string]any{
			"type": "array", "items": map[string]any{"type": "string"},
		},
	}
	if schema.Type != "object" || schema.AdditionalProperties == nil || *schema.AdditionalProperties ||
		!reflect.DeepEqual(schema.Required, []string{"note", "sources", "useful"}) || !reflect.DeepEqual(schema.Properties, wantProperties) {
		t.Fatalf("unexpected answer schema: %#v", schema)
	}
	if got := workerRead(t, filepath.Join(dir, "codex.log")); !strings.Contains(got, "stdout log") || !strings.Contains(got, "stderr log") {
		t.Fatalf("missing process logs: %q", got)
	}
	if workerRead(t, filepath.Join(dir, "child.txt")) != "1" {
		t.Fatal("research child marker missing")
	}
	entries, err := os.ReadDir(filepath.Join(dir, "cwd"))
	if err != nil || len(entries) != 0 {
		t.Fatalf("research working directory not empty: %v %v", entries, err)
	}
}

func TestResearchFailuresSendNothing(t *testing.T) {
	for _, tc := range []struct {
		name   string
		script string
		exit   any
	}{
		{"signaled process", "kill -TERM $$", -15},
		{"failed process", `printf '%s' '{"useful":true,"note":"stale","sources":[]}' > "$FAKE_RUN_DIR/answer.json"; exit 7`, 7},
		{"missing answer", "exit 0", "error:"},
		{"malformed answer", `printf 'not json' > "$FAKE_RUN_DIR/answer.json"`, 0},
		{"bad sources", `printf '%s' '{"useful":true,"note":"Fact","sources":"url"}' > "$FAKE_RUN_DIR/answer.json"`, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			workerEnv(t)
			dir := filepath.Join(t.TempDir(), "run")
			t.Setenv("FAKE_RUN_DIR", dir)
			t.Setenv("SUBCONSCIOUS_CODEX_BIN", workerScript(t, tc.script))
			got := research(job{Prompt: "request"}, dir)
			if got.Useful || got.Note != "" || len(got.Sources) != 0 {
				t.Fatalf("failed research retained answer: %#v", got)
			}
			if tc.exit == "error:" {
				if text, ok := got.Exit.(string); !ok || !strings.HasPrefix(text, "error:") {
					t.Fatalf("exit = %#v", got.Exit)
				}
			} else if got.Exit != tc.exit {
				t.Fatalf("exit = %#v; want %#v", got.Exit, tc.exit)
			}
		})
	}
}

func TestResearchMissingExecutableAndSetupFailure(t *testing.T) {
	workerEnv(t)
	dir := t.TempDir()
	t.Setenv("SUBCONSCIOUS_CODEX_BIN", filepath.Join(dir, "missing"))
	for _, runDir := range []string{filepath.Join(dir, "run"), filepath.Join(dir, "blocked", "run")} {
		if err := os.WriteFile(filepath.Join(dir, "blocked"), []byte("file"), 0o644); err != nil {
			t.Fatal(err)
		}
		got := research(job{}, runDir)
		if text, ok := got.Exit.(string); !ok || !strings.HasPrefix(text, "error:") || got.Useful || got.Sources == nil {
			t.Fatalf("unhandled setup or executable failure: %#v", got)
		}
	}
}

func TestResearchTimeout(t *testing.T) {
	for _, timeout := range []string{"0.03", "0", "-1"} {
		t.Run(timeout, func(t *testing.T) {
			workerEnv(t)
			t.Setenv("SUBCONSCIOUS_TIMEOUT", timeout)
			t.Setenv("SUBCONSCIOUS_CODEX_BIN", workerScript(t, "while :; do :; done"))
			started := time.Now()
			got := research(job{}, filepath.Join(t.TempDir(), "run"))
			if got.Exit != "timeout" || got.Useful || time.Since(started) > 2*time.Second {
				t.Fatalf("timeout failed: %#v", got)
			}
		})
	}
}

func TestResearchTimeoutConfiguration(t *testing.T) {
	for _, tc := range []struct {
		value string
		want  time.Duration
	}{
		{"300", 300 * time.Second}, {"  2.5\n", 2500 * time.Millisecond}, {"1.25", 1250 * time.Millisecond},
		{"0", 0}, {"-1", -time.Second}, {"-0.1", -100 * time.Millisecond},
		{"bad", 300 * time.Second}, {"NaN", 300 * time.Second},
		{"Inf", 300 * time.Second}, {"-Inf", 300 * time.Second},
		{"1e300", 300 * time.Second}, {"-1e300", 300 * time.Second},
		{"9223372036", 300 * time.Second},
	} {
		t.Run(tc.value, func(t *testing.T) {
			t.Setenv("SUBCONSCIOUS_TIMEOUT", tc.value)
			if got := researchTimeout(); got != tc.want {
				t.Fatalf("researchTimeout() = %v; want %v", got, tc.want)
			}
		})
	}
}

func TestCodexCommandDefaultsToMediumEffort(t *testing.T) {
	workerEnv(t)
	if err := os.Unsetenv("SUBCONSCIOUS_EFFORT"); err != nil { // workerEnv's t.Setenv restores it afterwards
		t.Fatal(err)
	}
	command := strings.Join(codexCommand("/run", true), " ")
	if !strings.Contains(command, "model_reasoning_effort=medium") {
		t.Fatalf("command = %q", command)
	}
}

func TestCodexCommandWithoutSearchDisablesMemoryServer(t *testing.T) {
	workerEnv(t)
	judged := strings.Join(codexCommand("/run", false), " ")
	live := strings.Join(codexCommand("/run", true), " ")
	if !strings.Contains(judged, "mcp_servers.hindsight.enabled=false") || strings.Contains(judged, "--search") {
		t.Fatalf("judged command = %q", judged)
	}
	if strings.Contains(live, "mcp_servers.hindsight.enabled=false") || !strings.Contains(live, "--search") {
		t.Fatalf("live command = %q", live)
	}
}
