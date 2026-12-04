package subconscious

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func TestHookToolWordsDecodeJSON(t *testing.T) {
	h := newHookHarness(t)
	dir := os.Getenv("SUBCONSCIOUS_AGENTS")
	writeAgentFile(t, dir, "failures.md", "---\nwords: deadlock\n---\nCheck incidents.")
	writeAgentFile(t, dir, "apis.md", "---\nwords: deprecated\n---\nCheck API docs.")
	event := hookTestEvent("s")
	event["tool_name"] = "Bash"
	event["tool_input"] = map[string]string{"command": "echo hi\ndeadlock found"}
	event["tool_response"] = map[string]string{"stdout": "ok\ndeprecated api"}
	hookRun(t, h.a, []string{"hook", "tool"}, event)
	rows := hookEvents(t, h.a.state, "started")
	if len(rows) != 2 || rows[0]["word"] != "deprecated" || rows[1]["word"] != "deadlock" {
		t.Fatalf("JSON tool values started %v, want deprecated and deadlock", rows)
	}
}

func TestToolTextStringLeaves(t *testing.T) {
	for _, tc := range []struct {
		name, input, response, want string
	}{
		{
			name:     "document order without keys or nonstrings",
			input:    `{"deadlock":"First","a":["Second",{"key":"Third"},42,true,null],"z":"Fourth"}`,
			response: `{"out":"Fifth"}`,
			want:     "bash first second third fourth fifth",
		},
		{
			name:  "malformed fallback separates escaped boundaries",
			input: `{"stdout":"ok\ndeadlock\tdeprecated\rapi\"oomkilled`,
			want:  `bash {"stdout":"ok deadlock deprecated api oomkilled`,
		},
		{
			name:  "trailing malformed text uses fallback",
			input: `"first"\ndeadlock`,
			want:  `bash "first" deadlock`,
		},
		{
			name:     "fields without strings add no separator",
			input:    `{"deadlock":[123,true,null]}`,
			response: `"deprecated"`,
			want:     "bash deprecated",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := toolText(hookEvent{ToolName: json.RawMessage(`"Bash"`), ToolInput: json.RawMessage(tc.input), ToolResponse: json.RawMessage(tc.response)})
			if got != tc.want {
				t.Fatalf("toolText = %q, want %q", got, tc.want)
			}
		})
	}
	input, err := json.Marshal(map[string]string{"command": strings.Repeat("ø", 20000) + " deadlock"})
	if err != nil {
		t.Fatal(err)
	}
	got := toolText(hookEvent{ToolName: json.RawMessage(`"Bash"`), ToolInput: input})
	if utf8.RuneCountInString(got) != 20000 || containsWord(got, "deadlock") {
		t.Fatalf("toolText has %d characters, contains deadlock = %v", utf8.RuneCountInString(got), containsWord(got, "deadlock"))
	}
	input = append(input, []byte(" trailing")...)
	got = toolText(hookEvent{ToolName: json.RawMessage(`"Bash"`), ToolInput: input})
	if !strings.HasPrefix(got, `bash {"command":"`) || utf8.RuneCountInString(got) != 20000 {
		t.Fatalf("malformed JSON beyond cap did not use capped raw fallback: %.30q", got)
	}
}

func TestHookWordUsesFirstUnseenMatch(t *testing.T) {
	for _, via := range []string{"tool", "prompt"} {
		t.Run(via, func(t *testing.T) {
			h := newHookHarness(t)
			writeAgentFile(t, os.Getenv("SUBCONSCIOUS_AGENTS"), "failures.md", "---\nwords: deadlock, oomkilled\n---\nCheck incidents.")
			event := hookTestEvent("s")
			event["prompt"], event["tool_response"] = "deadlock oomkilled", "deadlock oomkilled"
			for _, want := range []string{"deadlock", "oomkilled", ""} {
				before := len(h.calls)
				hookRun(t, h.a, []string{"hook", via}, event)
				if want == "" {
					if len(h.calls) != before {
						t.Fatalf("repeated words started another worker: %v", h.calls)
					}
					continue
				}
				rows := hookEvents(t, h.a.state, "started")
				if len(h.calls) != before+1 || rows[len(rows)-1]["word"] != want {
					t.Fatalf("started = %v, want new word %q", rows, want)
				}
				if err := os.Remove(filepath.Join(h.a.state, "running", agentLock("s", "failures"))); err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}

func TestWordBoundaries(t *testing.T) {
	for _, tc := range []struct {
		text, word string
		want       bool
	}{
		{"deadlocks, then deadlock.", "deadlock", true},
		{"nodeadlock 3deadlock deadlock2 deadlocké", "deadlock", false},
		{"(rate limit exceeded)", "rate limit exceeded", true},
		{"rate limit  exceeded", "rate limit exceeded", false},
		{"_deadlock_", "deadlock", true},
		{"deadlockdeadlock", "deadlock", false},
	} {
		t.Run(tc.text, func(t *testing.T) {
			if got := containsWord(tc.text, tc.word); got != tc.want {
				t.Fatalf("containsWord = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestHookWakeKeepsTriggeringContext(t *testing.T) {
	for _, tc := range []struct {
		name, via, stimulus, request string
		turns                        int
	}{
		{"prompt word", "prompt", "word", "is ioutil deprecated?", 1},
		{"tool word", "tool", "word", "Inspecting existing API usage.", 1},
		{"turns", "tool", "turns", "Inspecting existing API usage.", 50},
	} {
		t.Run(tc.name, func(t *testing.T) {
			workerEnv(t)
			h := newHookHarness(t)
			writeAgentFile(t, os.Getenv("SUBCONSCIOUS_AGENTS"), "apis.md", "---\nwords: deprecated\n---\nCheck API docs.")
			t.Setenv("SUBCONSCIOUS_CODEX_BIN", workerScript(t, `while [ "$1" != "-o" ]; do shift; done
printf '%s' '{"repeats":false,"useful":false,"kind":"","claim":"","action":"","sources":[]}' > "$2"`))
			transcript := filepath.Join(t.TempDir(), "transcript.jsonl")
			checkinRows(t, transcript, map[string]any{"type": "user", "message": map[string]any{"content": "Review the existing API usage."}})
			checkinTranscript(t, transcript, time.Now(), "one", "Inspecting existing API usage.")
			event := hookTestEvent("s")
			event["prompt"], event["transcript_path"] = "is ioutil deprecated?", transcript
			if tc.name == "tool word" {
				event["tool_response"] = "ioutil is deprecated"
			}
			for range tc.turns {
				hookRun(t, h.a, []string{"hook", tc.via}, event)
			}
			rows := hookEvents(t, h.a.state, "started")
			if len(rows) != 1 || rows[0]["stimulus"] != tc.stimulus {
				t.Fatalf("started = %v, want one %s wake", rows, tc.stimulus)
			}
			runDir := filepath.Join(h.a.state, "runs", rows[0]["job"].(string))
			hookRun(t, h.a, []string{"worker", runDir}, nil)
			task := workerRead(t, filepath.Join(runDir, "task.md"))
			request, conversation, ok := strings.Cut(task, "## Recent conversation, oldest first")
			if !ok || !strings.Contains(request, "<request>\n"+tc.request+"\n</request>") {
				t.Fatalf("research request lacks %q: %s", tc.request, request)
			}
			if !strings.Contains(conversation, "user: Review the existing API usage.") ||
				!strings.Contains(conversation, "assistant: Inspecting existing API usage.") {
				t.Fatalf("research lost conversation: %s", conversation)
			}
		})
	}
}

func TestHookWordUsesRecentWorkOncePerSession(t *testing.T) {
	h := newHookHarness(t)
	dir := os.Getenv("SUBCONSCIOUS_AGENTS")
	writeAgentFile(t, dir, "failures.md", "---\nwords: deadlock, oomkilled\nwhen: Look into prior failures.\n---\nCheck incidents.")
	writeAgentFile(t, dir, "apis.md", "---\nwords: rate limit exceeded\n---\nCheck API limits.")
	writeAgentFile(t, dir, "always.md", "Look for decisions.")
	transcript := filepath.Join(t.TempDir(), "transcript.jsonl")
	for i := 1; i <= 16; i++ {
		checkinTranscript(t, transcript, time.Now(), fmt.Sprint(i), fmt.Sprintf("message %02d", i))
	}
	checkinRows(t, transcript, map[string]any{"type": "assistant", "isSidechain": true, "message": map[string]any{"content": "EXCLUDE_SIDECHAIN"}})
	checkinTranscript(t, transcript, time.Now(), "16", []any{map[string]any{"type": "tool_use", "name": "Bash", "input": map[string]string{"command": strings.Repeat("x", 400)}}})
	event := hookTestEvent("s")
	event["transcript_path"], event["tool_response"] = transcript, map[string]string{"error": "DEADLOCK; rate limit exceeded"}
	hookRun(t, h.a, []string{"hook", "tool"}, event)
	rows := hookEvents(t, h.a.state, "started")
	if len(rows) != 2 || rows[0]["word"] != "rate limit exceeded" || rows[1]["word"] != "deadlock" || rows[1]["stimulus"] != "word" {
		t.Fatalf("started = %v", rows)
	}
	var j job
	if err := readJSON(filepath.Join(h.calls[1], "job.json"), &j); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(j.Prompt, "message 02\n") || !strings.Contains(j.Prompt, "message 16\nBash ") ||
		strings.Contains(j.Prompt, "EXCLUDE_SIDECHAIN") || strings.Contains(j.Prompt, strings.Repeat("x", 301)) {
		t.Fatalf("work excerpt = %q", j.Prompt)
	}
	task := buildTask(j, "")
	for _, want := range []string{`the main agent's work just mentioned "deadlock"`, "## What the main agent has been doing", "## When your research is worth doing"} {
		if !strings.Contains(task, want) {
			t.Errorf("task lacks %q", want)
		}
	}
	for _, name := range []string{"apis", "failures"} {
		if err := os.Remove(filepath.Join(h.a.state, "running", agentLock("s", name))); err != nil {
			t.Fatal(err)
		}
	}
	hookRun(t, h.a, []string{"hook", "tool"}, event)
	if len(h.calls) != 2 {
		t.Fatalf("repeated word woke more workers: %v", h.calls)
	}
	event["session_id"], event["prompt"] = "short", "Deadlock?"
	hookRun(t, h.a, []string{"hook", "prompt"}, event)
	rows = hookEvents(t, h.a.state, "started")
	if len(rows) != 3 || rows[2]["word"] != "deadlock" || rows[2]["stimulus"] != "word" {
		t.Fatalf("short prompt started %v", rows)
	}
	event["session_id"], event["prompt"] = "automated", "<event>deadlock</event>"
	hookRun(t, h.a, []string{"hook", "prompt"}, event)
	if len(h.calls) != 3 {
		t.Fatalf("tagged prompt woke a sub-mind: %v", h.calls)
	}
}

func TestPeriodicWakeAcrossPromptAndWordEvents(t *testing.T) {
	h := newHookHarness(t)
	t.Setenv("SUBCONSCIOUS_EVERY", "25")
	dir := os.Getenv("SUBCONSCIOUS_AGENTS")
	writeAgentFile(t, dir, "accounting-practice.md", "Check accounting decisions.")
	writeAgentFile(t, dir, "history.md", "---\nwords: deadlock\n---\nCheck earlier incidents.")
	event := hookTestEvent("s")
	if err := h.a.writeSession("s", sessionState{Turns: map[string]int{"accounting-practice": 24, "history": 24}}); err != nil {
		t.Fatal(err)
	}
	for _, prompt := range []string{"<task-notification>finished</task-notification>", "ok", "deadlock"} {
		event["prompt"] = prompt
		hookRun(t, h.a, []string{"hook", "prompt"}, event)
	}
	state, err := h.a.readSession("s")
	if err != nil || state.Turns["accounting-practice"] != 24 || state.Turns["history"] != 0 {
		t.Fatalf("after word wake: turns=%v err=%v", state.Turns, err)
	}
	t.Setenv("SUBCONSCIOUS_MAX_PARALLEL", "0")
	hookRun(t, h.a, []string{"hook", "tool"}, event)
	event["prompt"] = "Investigate the treatment of these outstanding entries please"
	hookRun(t, h.a, []string{"hook", "prompt"}, event)
	state, err = h.a.readSession("s")
	if err != nil || state.Turns["accounting-practice"] != 25 {
		t.Fatalf("after blocked wake: turns=%v err=%v", state.Turns, err)
	}
	t.Setenv("SUBCONSCIOUS_MAX_PARALLEL", "4")
	hookRun(t, h.a, []string{"hook", "tool"}, event)
	rows := hookEvents(t, h.a.state, "started")
	if len(rows) != 2 || rows[1]["agent"] != "accounting-practice" || rows[1]["stimulus"] != "turns" {
		t.Fatalf("started = %v", rows)
	}
}

func TestHookTurnCounterAndPromptReset(t *testing.T) {
	h := newHookHarness(t)
	t.Setenv("SUBCONSCIOUS_EVERY", "25")
	writeAgentFile(t, os.Getenv("SUBCONSCIOUS_AGENTS"), "history.md", "Check prior decisions.")
	event := hookTestEvent("s")
	transcript := filepath.Join(t.TempDir(), "transcript.jsonl")
	checkinTranscript(t, transcript, time.Now(), "one", "Decided to use SQLite.")
	event["transcript_path"] = transcript
	tool := func() { hookRun(t, h.a, []string{"hook", "tool"}, event) }
	tool()
	hookRun(t, h.a, []string{"hook", "prompt"}, event)
	if err := os.Remove(filepath.Join(h.a.state, "running", agentLock("s", "history"))); err != nil {
		t.Fatal(err)
	}
	for range 24 {
		tool()
	}
	if len(h.calls) != 1 {
		t.Fatalf("prompt did not reset turns: %v", h.calls)
	}
	tool()
	rows := hookEvents(t, h.a.state, "started")
	if len(rows) != 2 || rows[0]["stimulus"] != "prompt" || rows[1]["stimulus"] != "turns" {
		t.Fatalf("started = %v", rows)
	}
	var j job
	if err := readJSON(filepath.Join(h.calls[1], "job.json"), &j); err != nil {
		t.Fatal(err)
	}
	if j.Prompt != "Decided to use SQLite." || !strings.Contains(buildTask(j, ""), "worked through 25 steps") {
		t.Fatalf("turns job = %+v", j)
	}
}

func TestHookUsesEachSubMindInterval(t *testing.T) {
	h := newHookHarness(t)
	dir := os.Getenv("SUBCONSCIOUS_AGENTS")
	writeAgentFile(t, dir, "fast.md", "---\nevery: 10\n---\nRead failures.")
	writeAgentFile(t, dir, "default.md", "Read decisions.")
	writeAgentFile(t, dir, "learned.md", "Read docs.")
	if err := writeJSON(filepath.Join(h.a.state, "intervals.json"), map[string]int{"learned": 25}); err != nil {
		t.Fatal(err)
	}
	event := hookTestEvent("s")
	call := func(kind string) {
		before := len(h.calls)
		hookRun(t, h.a, []string{"hook", kind}, event)
		for _, path := range h.calls[before:] {
			var j job
			if err := readJSON(filepath.Join(path, "job.json"), &j); err != nil {
				t.Fatal(err)
			}
			if err := os.Remove(filepath.Join(h.a.state, "running", agentLock("s", j.Agent))); err != nil {
				t.Fatal(err)
			}
		}
	}
	for range 9 {
		call("tool")
	}
	event["prompt"] = "OK"
	call("prompt")
	wakes := map[int]string{25: "learned/25", 50: "default/50fast/50learned/25"}
	for i := 10; i <= 50; i++ {
		before := len(h.calls)
		call("tool")
		got := ""
		for _, path := range h.calls[before:] {
			var j job
			if err := readJSON(filepath.Join(path, "job.json"), &j); err != nil {
				t.Fatal(err)
			}
			got += fmt.Sprintf("%s/%d", j.Agent, j.Steps)
		}
		if got != wakes[i] {
			t.Fatalf("call %d woke %q, want %q", i, got, wakes[i])
		}
	}
}

func TestHookClampsTurnIntervals(t *testing.T) {
	for _, tc := range []struct {
		name, every string
		learned     *int
		want        int
	}{
		{name: "default", want: 50},
		{name: "configured interval", every: "65", want: 65},
		{name: "low configured interval", every: "10", want: 25},
		{name: "zero configured interval", every: "0", want: 25},
		{name: "negative configured interval", every: "-1", want: 25},
		{name: "high configured interval", every: "2000", want: 1000},
		{name: "low saved interval", learned: new(10), want: 25},
		{name: "zero saved interval", learned: new(0), want: 25},
		{name: "negative saved interval", learned: new(-1), want: 25},
		{name: "high saved interval", learned: new(2000), want: 1000},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHookHarness(t)
			t.Setenv("SUBCONSCIOUS_EVERY", tc.every)
			writeAgentFile(t, os.Getenv("SUBCONSCIOUS_AGENTS"), "history.md", "Check prior decisions.")
			if tc.learned != nil {
				if err := writeJSON(filepath.Join(h.a.state, "intervals.json"), map[string]int{"history": *tc.learned}); err != nil {
					t.Fatal(err)
				}
			}
			if err := h.a.writeSession("s", sessionState{Turns: map[string]int{"history": tc.want - 2}}); err != nil {
				t.Fatal(err)
			}
			hookRun(t, h.a, []string{"hook", "tool"}, hookTestEvent("s"))
			if len(h.calls) != 0 {
				t.Fatalf("woke before bounded interval: %v", h.calls)
			}
			hookRun(t, h.a, []string{"hook", "tool"}, hookTestEvent("s"))
			if len(h.calls) != 1 {
				t.Fatalf("started %v, want one wake at %d", h.calls, tc.want)
			}
			var j job
			if err := readJSON(filepath.Join(h.calls[0], "job.json"), &j); err != nil || j.Stimulus != "turns" || j.Steps != tc.want {
				t.Fatalf("bounded turns job = %+v, error %v, want %d steps", j, err, tc.want)
			}
		})
	}
}

func TestWorkerHonorsSubMindTrigger(t *testing.T) {
	for _, tc := range []struct {
		name, when, woke string
		wantNote         bool
	}{
		{"declines", "Research past failures.", `"woke":false,`, false},
		{"missing woke", "Research past failures.", "", true},
		{"researches", "Research past failures.", `"woke":true,`, true},
		{"no trigger", "", `"woke":false,`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			workerEnv(t)
			h := newHookHarness(t)
			t.Setenv("SUBCONSCIOUS_CODEX_BIN", workerScript(t, `while [ "$1" != "-o" ]; do shift; done
printf '%s' '{"repeats":false,"useful":true,`+tc.woke+`"kind":"premise","claim":"Found evidence.","action":"check the source.","sources":[]}' > "$2"`))
			runDir := filepath.Join(h.a.state, "runs", "job")
			if err := os.MkdirAll(runDir, 0700); err != nil {
				t.Fatal(err)
			}
			if err := writeJSON(filepath.Join(runDir, "job.json"), job{ID: "job", Session: "s", When: tc.when}); err != nil {
				t.Fatal(err)
			}
			hookRun(t, h.a, []string{"worker", runDir}, nil)
			_, err := os.Stat(filepath.Join(h.a.state, "notes", "s", "job.json"))
			rows := hookEvents(t, h.a.state, "finished")
			if (err == nil) != tc.wantNote || len(rows) != 1 || rows[0]["woke"] != (tc.name != "declines") {
				t.Fatalf("note error = %v, finished = %v", err, rows)
			}
		})
	}
}

func TestHookToolStimulusEligibility(t *testing.T) {
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, field, value, cwd, disabled, every, want string
	}{
		{name: "tool name", field: "tool_name", value: "DEADLOCK", want: "word"},
		{name: "tool input", field: "tool_input", value: "rate limit exceeded", want: "word"},
		{name: "tool response", field: "tool_response", value: "error: Deadlock.", want: "word"},
		{name: "beyond cut", field: "tool_response", value: strings.Repeat("ø", 20000) + " deadlock"},
		{name: "turns take precedence", field: "tool_name", value: "deadlock", every: "1", want: "turns"},
		{name: "zero interval clamps", every: "0"},
		{name: "negative interval clamps", every: "-1"},
		{name: "disabled", field: "tool_name", value: "deadlock", disabled: "off"},
		{name: "gate workspace", field: "tool_name", value: "deadlock", every: "1",
			cwd: filepath.Join(home, ".no-mistakes", "worktrees", "repo", "job")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHookHarness(t)
			t.Setenv("SUBCONSCIOUS", tc.disabled)
			t.Setenv("SUBCONSCIOUS_EVERY", tc.every)
			writeAgentFile(t, os.Getenv("SUBCONSCIOUS_AGENTS"), "history.md", "---\nwords: deadlock, rate limit exceeded\n---\nCheck earlier incidents.")
			event := hookTestEvent("s")
			event["cwd"] = tc.cwd
			if tc.field != "" {
				event[tc.field] = tc.value
			}
			if tc.name == "turns take precedence" {
				if err := h.a.writeSession("s", sessionState{Turns: map[string]int{"history": 24}}); err != nil {
					t.Fatal(err)
				}
			}
			if output := hookRun(t, h.a, []string{"hook", "tool"}, event); output != "" {
				t.Fatalf("unexpected hook output %q", output)
			}
			rows := hookEvents(t, h.a.state, "started")
			if tc.want == "" {
				if len(rows) != 0 {
					t.Fatalf("started = %v", rows)
				}
			} else if len(rows) != 1 || rows[0]["stimulus"] != tc.want {
				t.Fatalf("started = %v, want %s", rows, tc.want)
			}
		})
	}
}

func TestWorkerSkipsRecallAndLabelsNotesForWorkStimuli(t *testing.T) {
	for _, tc := range []struct{ stimulus, word, want string }{
		{"word", "deadlock", `background research after your work mentioned "deadlock"`},
		{"turns", "", "background research after 50 steps of work"},
	} {
		t.Run(tc.stimulus, func(t *testing.T) {
			workerEnv(t)
			h := newHookHarness(t)
			recallMarker := filepath.Join(t.TempDir(), "called")
			t.Setenv("RECALL_MARKER", recallMarker)
			t.Setenv("SUBCONSCIOUS_HS_BIN", workerScript(t, `touch "$RECALL_MARKER"`))
			t.Setenv("SUBCONSCIOUS_CODEX_BIN", workerScript(t, `while [ "$1" != "-o" ]; do shift; done
printf '%s' '{"repeats":false,"useful":true,"kind":"premise","claim":"A finding from research.","action":"check the source.","sources":[]}' > "$2"`))
			runDir := filepath.Join(h.a.state, "runs", "job")
			if err := os.MkdirAll(runDir, 0700); err != nil {
				t.Fatal(err)
			}
			j := job{ID: "job", Session: "s", Prompt: "Recent assistant work.", Stimulus: tc.stimulus, Word: tc.word, Steps: 50}
			if err := writeJSON(filepath.Join(runDir, "job.json"), j); err != nil {
				t.Fatal(err)
			}
			hookRun(t, h.a, []string{"worker", runDir}, nil)
			if _, err := os.Stat(recallMarker); !os.IsNotExist(err) {
				t.Fatalf("recall ran or its result was unavailable: %v", err)
			}
			var record noteRecord
			if err := readJSON(filepath.Join(h.a.state, "notes", "s", "job.json"), &record); err != nil {
				t.Fatal(err)
			}
			if record.Stimulus != tc.stimulus || record.Word != tc.word {
				t.Fatalf("note record = %+v", record)
			}
			text := hookToolText(t, hookRun(t, h.a, []string{"hook", "tool"}, map[string]string{"session_id": "s"}))
			if !strings.Contains(text, tc.want) || !strings.Contains(text, "A finding from research.") {
				t.Fatalf("note = %q", text)
			}
		})
	}
}
