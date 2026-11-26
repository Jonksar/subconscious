package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func TestWorkerFinishesJobAndRespectsLockOwnership(t *testing.T) {
	const useful = `{"useful":true,"note":"Fact (2026-01-01).","sources":["2026-01-01"]}`
	for _, tc := range []struct {
		name      string
		answer    string
		usageLog  string
		replaced  bool
		badJob    bool
		badNotes  bool
		wantNote  string
		wantError bool
		deliver   bool
	}{
		{name: "useful", answer: useful, wantNote: "Fact (2026-01-01).", deliver: true, usageLog: `{"type":"turn.completed","usage":{"input_tokens":100,"cached_input_tokens":50,"output_tokens":7}}
warning from stderr
{"type":"turn.completed","usage":{"input_tokens":210,"cached_input_tokens":0,"output_tokens":9,"reasoning_output_tokens":0}}
{"type":"thread.finished"}`},
		{name: "long note", answer: `{"useful":true,"note":"` + strings.Repeat("õ", 1600) + `","sources":[]}`, wantNote: strings.Repeat("õ", 1498) + " …", deliver: true},
		{name: "weak hunch", answer: `{"useful":false,"note":"Weak hunch.","sources":[]}`, wantNote: "Weak hunch."},
		{name: "malformed answer", answer: `{"useful":true,"note":"Fact","sources":19}`},
		{name: "lock replaced", answer: useful, replaced: true, wantNote: "Fact (2026-01-01).", deliver: true},
		{name: "corrupt job", answer: useful, badJob: true, wantError: true},
		{name: "note publication fails", answer: useful, badNotes: true, wantNote: "Fact (2026-01-01).", wantError: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := app{state: t.TempDir()}
			workerEnv(t)
			t.Setenv("SUBCONSCIOUS_CODEX_BIN", workerScript(t, `while [ "$1" != "-o" ]; do shift; done
cat > "$2" <<'ANSWER'
`+tc.answer+`
ANSWER
cat <<'LOG'
`+tc.usageLog+`
LOG
`))
			t.Setenv("SUBCONSCIOUS_HS_BIN", workerScript(t, "exit 1"))
			runDir := filepath.Join(a.state, "runs", "j9")
			if err := os.MkdirAll(runDir, 0700); err != nil {
				t.Fatal(err)
			}
			var fixture any = job{ID: "j9", Session: "s1", Prompt: "Please add retry handling to the invoice export job."}
			if tc.badJob {
				fixture = map[string]any{"id": "j9", "session": "s1", "prompt": 42}
			}
			if err := writeJSON(filepath.Join(runDir, "job.json"), fixture); err != nil {
				t.Fatal(err)
			}
			pid := os.Getpid()
			if tc.replaced {
				pid++
			}
			lock := hookWriteLock(t, a.state, "s1", pid, 0)
			if tc.badNotes {
				if err := os.WriteFile(filepath.Join(a.state, "notes"), nil, 0600); err != nil {
					t.Fatal(err)
				}
			}
			var out, stderr bytes.Buffer
			if code := a.run([]string{"worker", runDir}, strings.NewReader(""), &out, &stderr); code != 0 {
				t.Fatalf("worker exit %d: %s", code, &stderr)
			}
			rows := hookEvents(t, a.state, "finished")
			if len(rows) != 1 || rows[0]["job"] != "j9" || rows[0]["session"] != "s1" || rows[0]["note"] != tc.wantNote {
				t.Fatalf("finished rows: %v", rows)
			}
			for key, want := range map[string]float64{"input_tokens": 210, "cached_input_tokens": 0, "output_tokens": 9} {
				value, present := rows[0][key]
				if tc.usageLog == "" && present || tc.usageLog != "" && value != want {
					t.Errorf("unexpected usage in finished row: %v", rows[0])
				}
			}
			exit, wasError := rows[0]["exit"].(string)
			if wasError != tc.wantError || (wasError && !strings.HasPrefix(exit, "error: ")) {
				t.Fatalf("exit = %v, want error %v", rows[0]["exit"], tc.wantError)
			}
			_, err := os.Stat(lock)
			if (tc.replaced && err != nil) || (!tc.replaced && !errors.Is(err, os.ErrNotExist)) {
				t.Fatalf("worker lock stat = %v, want kept %v", err, tc.replaced)
			}
			output := hookRun(t, a, []string{"hook", "tool"}, map[string]any{"session_id": "s1"})
			if tc.deliver {
				if !strings.Contains(output, tc.wantNote) {
					t.Fatalf("useful outcome wasn't delivered: %q", output)
				}
			} else if output != "" {
				t.Fatalf("unexpected delivery: %q", output)
			}
		})
	}
}

func TestResearchCLIHonorsCwd(t *testing.T) {
	a := app{state: t.TempDir()}
	workerEnv(t)
	t.Setenv("SUBCONSCIOUS_CODEX_BIN", workerScript(t, `while [ "$1" != "-o" ]; do shift; done
cat >/dev/null
printf '%s' '{"useful":true,"note":"A fact.","sources":[]}' > "$2"`))
	t.Setenv("SUBCONSCIOUS_HS_BIN", workerScript(t, "exit 1"))
	var out, stderr bytes.Buffer
	args := []string{"research", "Research this request.", "--cwd", "/some/main-agent/repo"}
	if code := a.run(args, strings.NewReader(""), &out, &stderr); code != 0 ||
		!strings.Contains(out.String(), `"note": "A fact."`) {
		t.Fatalf("research returned %d, stdout %q, stderr %q", code, &out, &stderr)
	}
	tasks, err := filepath.Glob(filepath.Join(a.state, "runs", "*-manual", "task.md"))
	if err != nil || len(tasks) != 1 || !strings.Contains(workerRead(t, tasks[0]), "Working directory of the main agent: /some/main-agent/repo") {
		t.Fatalf("unexpected research task: %v, %v", tasks, err)
	}
}

func TestConcurrentResearchCLIUsesSeparateArtifacts(t *testing.T) {
	a := app{state: t.TempDir()}
	workerEnv(t)
	t.Setenv("SUBCONSCIOUS_CODEX_BIN", workerScript(t, `while [ "$1" != "-o" ]; do shift; done
cat
printf '{"useful":true,"note":"%s","sources":[]}' "${2%/*}" > "$2"`))
	const count = 8
	results := make(chan string, count)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for range count {
		wg.Go(func() {
			<-start
			var out, stderr bytes.Buffer
			if code := a.run([]string{"research", "Research this request."}, strings.NewReader(""), &out, &stderr); code != 0 {
				t.Errorf("research exit %d: %s", code, &stderr)
				return
			}
			var result outcome
			if err := json.Unmarshal(out.Bytes(), &result); err != nil || !result.Useful {
				t.Errorf("research result %q: %v", &out, err)
				return
			}
			results <- result.Note
		})
	}
	close(start)
	wg.Wait()
	close(results)
	dirs := map[string]bool{}
	for dir := range results {
		dirs[dir] = true
		for _, name := range []string{"schema.json", "task.md", "codex.log", "answer.json"} {
			if _, err := os.Stat(filepath.Join(dir, name)); err != nil {
				t.Errorf("missing artifact %s: %v", name, err)
			}
		}
		if workerRead(t, filepath.Join(dir, "task.md")) != workerRead(t, filepath.Join(dir, "codex.log")) {
			t.Error("task and researcher input differ")
		}
	}
	if len(dirs) != count {
		t.Fatalf("concurrent research used %d run directories; want %d", len(dirs), count)
	}
}

func TestWorkerPreservesUnicodeTranscriptLines(t *testing.T) {
	a := app{state: t.TempDir()}
	workerEnv(t)
	t.Setenv("SUBCONSCIOUS_CODEX_BIN", workerScript(t, `while [ "$1" != "-o" ]; do shift; done
cat >/dev/null
printf '%s' '{"useful":false,"note":"","sources":[]}' > "$2"`))
	path := filepath.Join(a.state, "transcript.jsonl")
	transcript := `{"type":"user","message":{"content":"before` + "\u0085" + "between\u2028after\u2029end" + `"}}` + "\r\n" +
		`{"type":"assistant","message":{"content":"following turn"}}` + "\n"
	if err := os.WriteFile(path, []byte(transcript), 0o600); err != nil {
		t.Fatal(err)
	}
	runDir := filepath.Join(a.state, "runs", "unicode")
	if err := os.MkdirAll(runDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := writeJSON(filepath.Join(runDir, "job.json"), job{ID: "unicode", Session: "s1", Prompt: "Research this request.", TranscriptPath: &path}); err != nil {
		t.Fatal(err)
	}
	var out, stderr bytes.Buffer
	if code := a.run([]string{"worker", runDir}, strings.NewReader(""), &out, &stderr); code != 0 {
		t.Fatalf("worker exit %d: %s", code, &stderr)
	}
	if task := workerRead(t, filepath.Join(runDir, "task.md")); !strings.Contains(task, "user: before between after end\n\nassistant: following turn") {
		t.Fatalf("task lost transcript content: %q", task)
	}
}

func TestMalformedHookInputIsSilentAndSuccessful(t *testing.T) {
	a := app{state: t.TempDir()}
	for _, name := range []string{"prompt", "tool"} {
		for _, input := range []string{"{", "[]", "null", `{"session_id":true}`, "{} {}"} {
			var out, stderr bytes.Buffer
			code := a.run([]string{"hook", name}, strings.NewReader(input), &out, &stderr)
			if code != 0 || out.Len() != 0 || stderr.Len() != 0 {
				t.Fatalf("%s hook on %q: exit %d, stdout %q, stderr %q", name, input, code, &out, &stderr)
			}
		}
	}
}

func TestConcurrentStartsRespectParallelCap(t *testing.T) {
	h := newHookHarness(t)
	t.Setenv("SUBCONSCIOUS_MAX_PARALLEL", "2")
	h.a.spawn = func(string) (int, error) { return os.Getpid(), nil }
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := range 12 {
		wg.Go(func() {
			<-start
			input := fmt.Sprintf(`{"session_id":"parallel-%d","prompt":"Please check how other queues handle retrying failed invoice exports"}`, i)
			h.a.run([]string{"hook", "prompt"}, strings.NewReader(input), io.Discard, io.Discard)
		})
	}
	close(start)
	wg.Wait()
	if got := len(hookEvents(t, h.a.state, "started")); got != 2 {
		t.Fatalf("started %d jobs with a cap of 2", got)
	}
}
