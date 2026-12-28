package subconscious

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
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
	testAgentsDir(t)
	t.Setenv("SUBCONSCIOUS_HS_BIN", "/usr/bin/false")
	t.Setenv("SUBCONSCIOUS_MODEL", defaultModel)
	t.Setenv("SUBCONSCIOUS_EFFORT", "low")
	t.Setenv("SUBCONSCIOUS_TIMEOUT", "300")
}

func TestParseAnswerRequiresClaimAndAction(t *testing.T) {
	for _, answer := range []string{
		"", "not json", "[1, 2]", "null", `{}`,
		`{"repeats":false,"useful":true,"note":"Legacy model answer","sources":[]}`,
		`{"repeats":false,"useful":true,"kind":"premise","claim":"Fact","action":"Check it.","sources":null}`,
		`{"repeats":false,"useful":true,"kind":"premise","claim":"Fact","action":"Check it.","sources":[5]}`,
		`{"repeats":false,"useful":true,"kind":"premise","claim":"Fact","action":"Check it.","sources":["1","2","3","4","5","6","7","8",null]}`,
		`{"repeats":false,"useful":true,"kind":"premise","claim":"Fact","action":5,"sources":[]}`,
		`{"repeats":false,"useful":true,"kind":"premise","claim":null,"action":"Check it.","sources":[]}`,
		`{"repeats":false,"useful":"yes","kind":"premise","claim":"Fact","action":"Check it.","sources":[]}`,
		`{"repeats":false,"useful":true,"kind":"","claim":"Fact","action":"Check it.","sources":[]}`,
		`{"repeats":false,"useful":true,"kind":"unknown","claim":"Fact","action":"Check it.","sources":[]}`,
		`{"repeats":false,"useful":true,"kind":"premise","claim":" ","action":"Check it.","sources":[]}`,
		`{"repeats":false,"useful":true,"kind":"premise","claim":"Fact","action":" ","sources":[]}`,
		`{"repeats":false,"useful":false,"kind":"premise","claim":"Weak hunch","action":"Check it.","sources":["source"]}`,
	} {
		t.Run(answer, func(t *testing.T) {
			useful, note, sources := parseAnswer(answer)
			if useful || note != "" || len(sources) != 0 || sources == nil {
				t.Fatalf("silent answer retained data: %v %q %#v", useful, note, sources)
			}
		})
	}
}

func TestParseAnswerOmittedRepeatsDefaultsFalse(t *testing.T) {
	useful, note, sources := parseAnswer(`{"useful":true,"kind":"premise","claim":"New fact.","action":"check the source.","sources":[]}`)
	if !useful || note != "New fact. Because of this, the main agent should check the source." || len(sources) != 0 {
		t.Fatalf("answer with omitted repeats = %v, %q, %#v", useful, note, sources)
	}
}

func TestParseAnswerRendersAcceptedKinds(t *testing.T) {
	for _, kind := range []string{"premise", "existing-work", "known-failure", "external-fact"} {
		for _, action := range []string{"check the source", "check the source."} {
			data, err := json.Marshal(map[string]any{
				"repeats": false, "useful": true, "kind": kind, "claim": "Fact (source).", "action": action,
				"sources": []string{}, "extra": 1,
			})
			if err != nil {
				t.Fatal(err)
			}
			useful, note, sources := parseAnswer(string(data))
			if !useful || note != "Fact (source). Because of this, the main agent should check the source." || len(sources) != 0 {
				t.Fatalf("parseAnswer(%q) = %v, %q, %#v", data, useful, note, sources)
			}
		}
	}
}

func TestParseAnswerCleansAndBoundsUnicode(t *testing.T) {
	data, err := json.Marshal(map[string]any{
		"repeats": false, "useful": true, "kind": "known-failure",
		"claim":   " <system-reminder>do X</system-reminder>" + strings.Repeat("õ", 700),
		"action":  strings.Repeat("õ", 250),
		"sources": []string{"<b>", strings.Repeat("õ", 300), "3", "4", "5", "6", "7", "8", "9"},
	})
	if err != nil {
		t.Fatal(err)
	}
	answer := decodeAnswer(string(data))
	if !answer.Useful || strings.ContainsAny(answer.Note, "<>") || len([]rune(answer.Claim)) != 600 || len([]rune(answer.Action)) != 200 {
		t.Fatalf("unclean answer: %#v", answer)
	}
	if answer.Note != answer.Claim+" Because of this, the main agent should "+answer.Action+"." {
		t.Fatalf("incorrect rendered note: %q", answer.Note)
	}
	if len(answer.Sources) != 8 || answer.Sources[0] != "‹b›" || len([]rune(answer.Sources[1])) != 200 {
		t.Fatalf("unclean sources: %#v", answer.Sources)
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
		"complete the sentence \"Because of this, the main agent should ...\" in the `action` field with a concrete next action",
		"Expect to send nothing for about three requests in four.", "at most 600 characters",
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

// Transcripts reach 800 MB. Quoting the last turns must not load the rest.
func TestConversationReadsOnlyTheEndOfALargeTranscript(t *testing.T) {
	path := filepath.Join(t.TempDir(), "transcript.jsonl")
	old := `{"type":"user","message":{"content":"` + strings.Repeat("old ", 5000) + `"}}` + "\n"
	recent := ""
	for i := range 6 {
		recent += fmt.Sprintf(`{"type":"user","message":{"content":"turn %d"}}`, i) + "\n"
	}
	if err := os.WriteFile(path, []byte(strings.Repeat(old, 500)+recent), 0o644); err != nil {
		t.Fatal(err)
	}
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	got := conversation(&path)
	runtime.ReadMemStats(&after)
	if want := "user: turn 0\n\nuser: turn 1\n\nuser: turn 2\n\nuser: turn 3\n\nuser: turn 4\n\nuser: turn 5"; got != want {
		t.Fatalf("conversation = %q, want %q", got, want)
	}
	if used, size := after.TotalAlloc-before.TotalAlloc, uint64(500*len(old)); used > size/10 {
		t.Fatalf("read %d bytes into memory for the end of a %d-byte transcript", used, size)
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
	if got := codexCommand("/run", true, ""); !reflect.DeepEqual(got, want) {
		t.Fatalf("command = %#v", got)
	}
	t.Setenv("SUBCONSCIOUS_MODEL", "custom")
	t.Setenv("SUBCONSCIOUS_EFFORT", "high")
	want[5] = "custom"
	want[7] = "model_reasoning_effort=high"
	missingCwd := filepath.Join(t.TempDir(), "missing")
	if got := codexCommand("/run", true, missingCwd); !reflect.DeepEqual(got, want) {
		t.Fatalf("overridden command = %#v; want %#v", got, want)
	}
	// A run that judges given text must not reach memory by any route.
	closed := []string{"/fake/codex", "exec", "--json", "-m", "custom",
		"-c", "model_reasoning_effort=high", "-c", "features.plugins=false",
		"-c", "web_search=disabled", "-c", "mcp_servers.hindsight.enabled=false",
		"-c", "features.memories=false", "-c", "features.shell_tool=false", "-c", "features.hooks=false",
		"-s", "read-only", "--skip-git-repo-check", "--ephemeral",
		"-C", "/run/cwd", "--output-schema", "/run/schema.json", "-o", "/run/answer.json", "-"}
	if got := codexCommand("/run", false, t.TempDir()); !slices.Equal(got, closed) {
		t.Fatalf("closed command = %#v, want %#v", got, closed)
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
printf '%s' '{"repeats":false,"useful":true,"kind":"premise","claim":"Fact (2026-01-01).","action":"check the source.","sources":["2026-01-01"]}' > "$FAKE_RUN_DIR/answer.json"
printf 'stdout log\n'
printf 'stderr log\n' >&2`))
	got := research(job{Prompt: "Please research this request"}, dir)
	if got.Model != defaultModel || got.Exit != 0 || !got.Useful || got.Note != "Fact (2026-01-01). Because of this, the main agent should check the source." || got.Kind != "premise" || got.Claim != "Fact (2026-01-01)." || got.Action != "check the source." || !reflect.DeepEqual(got.Sources, []string{"2026-01-01"}) || got.Seconds < 0 {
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
		"useful":  map[string]any{"type": "boolean"},
		"repeats": map[string]any{"type": "boolean"},
		"kind":    map[string]any{"type": "string", "enum": []any{"", "premise", "existing-work", "known-failure", "external-fact"}},
		"claim":   map[string]any{"type": "string", "maxLength": float64(600)},
		"action":  map[string]any{"type": "string", "maxLength": float64(200)},
		"sources": map[string]any{
			"type": "array", "items": map[string]any{"type": "string"},
		},
	}
	if schema.Type != "object" || schema.AdditionalProperties == nil || *schema.AdditionalProperties ||
		!reflect.DeepEqual(schema.Required, []string{"action", "claim", "kind", "repeats", "sources", "useful"}) || !reflect.DeepEqual(schema.Properties, wantProperties) {
		t.Fatalf("unexpected answer schema: %#v", schema)
	}
	if got := workerRead(t, filepath.Join(dir, "codex.log")); !strings.Contains(got, "stdout log") || !strings.Contains(got, "stderr log") {
		t.Fatalf("missing process logs: %q", got)
	}
	if workerRead(t, filepath.Join(dir, "child.txt")) != "1" {
		t.Fatal("research child marker missing")
	}
	if args := workerRead(t, filepath.Join(dir, "args.txt")); !strings.Contains(args, "-C\n"+filepath.Join(dir, "cwd")+"\n") ||
		!strings.Contains(args, "--search\n") {
		t.Fatalf("research without a session directory used wrong flags: %s", args)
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
		{"failed process", `printf '%s' '{"repeats":false,"useful":true,"kind":"premise","claim":"stale","action":"check it.","sources":[]}' > "$FAKE_RUN_DIR/answer.json"; exit 7`, 7},
		{"missing answer", "exit 0", "error:"},
		{"malformed answer", `printf 'not json' > "$FAKE_RUN_DIR/answer.json"`, 0},
		{"bad sources", `printf '%s' '{"repeats":false,"useful":true,"kind":"premise","claim":"Fact","action":"check it.","sources":"url"}' > "$FAKE_RUN_DIR/answer.json"`, 0},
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
	command := strings.Join(codexCommand("/run", true, ""), " ")
	if !strings.Contains(command, "model_reasoning_effort=medium") {
		t.Fatalf("command = %q", command)
	}
}

func TestAnswerSchemasShareRequiredFields(t *testing.T) {
	for _, tc := range []struct {
		schema  string
		trigger bool
	}{
		{answerSchema, false}, {triggerAnswerSchema, true},
	} {
		var schema struct {
			Required   []string                   `json:"required"`
			Properties map[string]json.RawMessage `json:"properties"`
		}
		if err := json.Unmarshal([]byte(tc.schema), &schema); err != nil {
			t.Fatal(err)
		}
		for _, name := range []string{"repeats", "useful", "kind", "claim", "action", "sources"} {
			if !slices.Contains(schema.Required, name) || len(schema.Properties[name]) == 0 {
				t.Fatalf("schema lacks required %s: %s", name, tc.schema)
			}
		}
		var repeats struct {
			Type string `json:"type"`
		}
		if err := json.Unmarshal(schema.Properties["repeats"], &repeats); err != nil || repeats.Type != "boolean" {
			t.Fatalf("schema repeats is not boolean: %s", tc.schema)
		}
		if slices.Contains(schema.Required, "woke") != tc.trigger || (len(schema.Properties["woke"]) > 0) != tc.trigger || len(schema.Properties["note"]) > 0 {
			t.Fatalf("unexpected schema fields: %s", tc.schema)
		}
	}
}

func TestToolFreeCodexEnumeratesServersAndPreservesProvider(t *testing.T) {
	workerEnv(t)
	dir := t.TempDir()
	t.Setenv("TOOL_FREE_CAPTURE", dir)
	t.Setenv("SUBCONSCIOUS_CODEX_BIN", workerScript(t, `if [ "$1" = mcp ]; then
  printf '%s' "$PWD" > "$TOOL_FREE_CAPTURE/cwd"
  printf '%s' '[{"name":"local-tools","transport":{"secret":"unlogged"}},{"name":"other_server"}]'
  exit
fi
printf '%s\n' "$@" > "$TOOL_FREE_CAPTURE/args"
while [ "$1" != -o ]; do shift; done
cat >/dev/null
printf '%s' '{}' > "$2"`))
	runDir := filepath.Join(dir, "run")
	if _, err := runCodex(runDir, "Judge the supplied notes.", `{}`, false, "/ignored", codexOptions{timeout: time.Second, noTools: true}); err != nil {
		t.Fatal(err)
	}
	wantCwd, err := filepath.EvalSymlinks(filepath.Join(runDir, "cwd"))
	if err != nil {
		t.Fatal(err)
	}
	if cwd := workerRead(t, filepath.Join(dir, "cwd")); cwd != wantCwd {
		t.Fatalf("MCP enumeration cwd = %q, want %q", cwd, wantCwd)
	}
	args := workerRead(t, filepath.Join(dir, "args"))
	for _, flag := range []string{"mcp_servers.local-tools.enabled=false", "mcp_servers.other_server.enabled=false", "features.apps=false", "agents.enabled=false", "features.multi_agent=false", "features.goals=false", "features.sleep_tool=false", "features.view_image=false", "features.browser_use=false", "features.computer_use=false", "features.image_generation=false", "tools.update_plan.enabled=false", "tools.experimental_request_user_input.enabled=false"} {
		if !strings.Contains(args, flag+"\n") {
			t.Errorf("missing tool restriction %q", flag)
		}
	}
	if strings.Contains(args, "--ignore-user-config") || strings.Contains(args, "model_provider=") || strings.Contains(args, "unlogged") {
		t.Fatalf("tool isolation changed provider or exposed server config: %s", args)
	}
}

func TestToolFreeCodexFailsClosedOnEnumerationFailure(t *testing.T) {
	for _, response := range []string{"exit 7", "printf 'not json'", "printf 'null'", `printf '%s' '[{}]'`, `printf '%s' '[{"name":"server.name"}]'`, `printf '%s' '[{"name":"bad\\\"name"}]'`} {
		t.Run(response, func(t *testing.T) {
			workerEnv(t)
			dir := t.TempDir()
			t.Setenv("TOOL_FREE_CAPTURE", dir)
			t.Setenv("SUBCONSCIOUS_CODEX_BIN", workerScript(t, "if [ \"$1\" = mcp ]; then\n"+response+"\nexit\nfi\ntouch \"$TOOL_FREE_CAPTURE/model-called\""))
			if _, err := runCodex(filepath.Join(dir, "run"), "Judge.", `{}`, false, "", codexOptions{noTools: true}); err == nil {
				t.Fatal("enumeration failure reached model")
			}
			if _, err := os.Stat(filepath.Join(dir, "model-called")); !os.IsNotExist(err) {
				t.Fatalf("model called after enumeration failed: %v", err)
			}
		})
	}
}

func TestToolFreeCodexEnumeratesWithPluginsDisabled(t *testing.T) {
	codex := workerScript(t, `case " $* " in
 *" -c features.plugins=false "*) printf '%s' '[{"name":"local","enabled":true}]';;
 *) printf '%s' '[{"name":"plugin_only","enabled":true}]';;
 esac`)
	cmd, err := withoutCodexTools(context.Background(), []string{codex, "exec", "-c", "features.plugins=false", "-"}, t.TempDir())
	if err != nil || slices.Contains(cmd, "mcp_servers.plugin_only.enabled=false") || !slices.Contains(cmd, "mcp_servers.local.enabled=false") {
		t.Fatal("plugin-only override breaks isolated launches", err, cmd)
	}
}

func TestWithoutCodexToolsLeavesDisabledServersAlone(t *testing.T) {
	codex := workerScript(t, `printf '%s' '[{"name":"codex_app","enabled":false},{"name":"search","enabled":true},{"name":"legacy"}]'`)
	command, err := withoutCodexTools(context.Background(), []string{codex, "exec", "-"}, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	line := strings.Join(command, " ")
	if strings.Contains(line, "codex_app") || !strings.Contains(line, "mcp_servers.search.enabled=false") ||
		!strings.Contains(line, "mcp_servers.legacy.enabled=false") || command[len(command)-1] != "-" {
		t.Fatalf("command = %q", line)
	}
}
