package subconscious

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
)

func testAgentsDir(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "agents")
	t.Setenv("SUBCONSCIOUS_AGENTS", dir)
	return dir
}

func writeAgentFile(t *testing.T, dir, file, body string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, file), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestAgentsListsActiveFilesInNameOrder(t *testing.T) {
	for _, tc := range []struct {
		name  string
		files []string
		want  []string
	}{
		{name: "missing directory"},
		{name: "empty directory"},
		{name: "one custom", files: []string{"history.md"}, want: []string{"history"}},
		{name: "research override", files: []string{"research.md"}, want: []string{"research"}},
		{name: "invalid", files: []string{"ReadMe.md", "under_score.md", "two.words.md",
			strings.Repeat("a", 33) + ".md", "valid.txt", ".md", "empty.md", "dir.md/"}},
		{name: "cap and sort by name", files: []string{"z.md", "research.md", "b.md", "a-2.md", "a.md", "c.md", "d.md", "e.md", "f.md"},
			want: []string{"a", "a-2", "b", "c", "d", "e", "f", "research"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := testAgentsDir(t)
			if tc.name == "empty directory" {
				if err := os.MkdirAll(dir, 0o700); err != nil {
					t.Fatal(err)
				}
			}
			for _, file := range tc.files {
				switch file {
				case "dir.md/":
					if err := os.MkdirAll(filepath.Join(dir, file), 0o700); err != nil {
						t.Fatal(err)
					}
				case "empty.md":
					writeAgentFile(t, dir, file, " \n\t")
				default:
					writeAgentFile(t, dir, file, "Read the project history.")
				}
			}
			want := []string{"existing-work\tbuilt-in\tnot yet valued", "premise\tbuilt-in\tnot yet valued", "known-failure\tbuilt-in\tnot yet valued", "external-fact\tbuilt-in\tnot yet valued"}
			if len(tc.want) != 0 {
				want = nil
				for _, name := range tc.want {
					want = append(want, name+"\t"+filepath.Join(dir, name+".md")+"\tnot yet valued")
				}
			}
			got := hookRun(t, app{state: t.TempDir()}, []string{"agents"}, nil)
			if !slices.Equal(strings.Split(strings.TrimSuffix(got, "\n"), "\n"), want) {
				t.Fatalf("agents = %q, want %q", got, want)
			}
		})
	}
}

func TestAgentsInitUsesDefaultDirectoryAndRefusesOverwrite(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("SUBCONSCIOUS_AGENTS", "")
	if err := os.Unsetenv("SUBCONSCIOUS_AGENTS"); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(home, ".config", "subconscious", "agents")
	names := []string{"existing-work", "premise", "known-failure", "external-fact"}
	output := hookRun(t, app{}, []string{"agents", "init"}, nil)
	for _, name := range names {
		path := filepath.Join(dir, name+".md")
		body := workerRead(t, path)
		if !strings.HasPrefix(body, "---\nwords:") || !strings.Contains(body, "Hindsight") || !strings.Contains(body, "web") {
			t.Fatalf("%s does not contain front matter and built-in directions: %q", name, body)
		}
		if !strings.Contains(output, path) {
			t.Fatalf("init did not report %s: %q", path, output)
		}
	}
	want := "existing-work\t" + filepath.Join(dir, "existing-work.md") + "\tnot yet valued\n" +
		"external-fact\t" + filepath.Join(dir, "external-fact.md") + "\tnot yet valued\n" +
		"known-failure\t" + filepath.Join(dir, "known-failure.md") + "\tnot yet valued\n" +
		"premise\t" + filepath.Join(dir, "premise.md") + "\tnot yet valued\n"
	if got := hookRun(t, app{state: t.TempDir()}, []string{"agents"}, nil); got != want {
		t.Fatalf("agents after init = %q, want %q", got, want)
	}
	const custom = "Read the changelog."
	writeAgentFile(t, dir, "existing-work.md", custom)
	if err := os.Remove(filepath.Join(dir, "premise.md")); err != nil {
		t.Fatal(err)
	}
	var out, stderr bytes.Buffer
	if code := (app{}).run([]string{"agents", "init"}, nil, &out, &stderr); code == 0 || stderr.Len() == 0 {
		t.Fatalf("second init exited %d, stderr %q", code, &stderr)
	}
	if body := workerRead(t, filepath.Join(dir, "existing-work.md")); body != custom {
		t.Fatalf("second init overwrote existing-work.md: %q", body)
	}
	if got := out.String(); got != filepath.Join(dir, "premise.md")+"\n" {
		t.Fatalf("second init successful writes = %q", got)
	}
}

func TestAgentsPathIsIndependentOfCwd(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	for _, tc := range []struct {
		value string
		want  string
	}{
		{"", filepath.Join(home, ".config", "subconscious", "agents")},
		{home, home},
		{"~", home},
		{"~/custom-agents", filepath.Join(home, "custom-agents")},
		{"custom-agents", ""},
	} {
		t.Run(tc.value, func(t *testing.T) {
			t.Setenv("SUBCONSCIOUS_AGENTS", tc.value)
			for range 2 {
				t.Chdir(t.TempDir())
				got, err := agentsPath()
				if got != tc.want || (err != nil) != (tc.want == "") {
					t.Fatalf("agentsPath() = %q, %v; want %q", got, err, tc.want)
				}
			}
		})
	}
}

func TestAgentsFollowsOnlyRegularFileSymlinks(t *testing.T) {
	dir := testAgentsDir(t)
	target := t.TempDir()
	writeAgentFile(t, target, "instructions.md", "Read linked project history.")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	for name, path := range map[string]string{
		"history.md": filepath.Join(target, "instructions.md"),
		"dir.md":     target,
		"broken.md":  filepath.Join(target, "missing"),
	} {
		if err := os.Symlink(path, filepath.Join(dir, name)); err != nil {
			t.Fatal(err)
		}
	}
	if got := hookRun(t, app{state: t.TempDir()}, []string{"agents"}, nil); got != "history\t"+filepath.Join(dir, "history.md")+"\tnot yet valued\n" {
		t.Fatalf("linked agents = %q", got)
	}
	agents, err := loadAgents(nil, false)
	if err != nil {
		t.Fatal(err)
	}
	if got := agents[0].Instructions; got != "Read linked project history." {
		t.Fatalf("linked instructions = %q", got)
	}
}

func TestInvalidAgentsDirectoryRejectsCLIResearch(t *testing.T) {
	t.Setenv("SUBCONSCIOUS_AGENTS", "relative-agents")
	for _, args := range [][]string{
		{"agents"},
		{"agents", "init"},
		{"research", "Research this request."},
		{"research", "Research this request.", "--agent", "history"},
	} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			a := app{state: t.TempDir()}
			var out, stderr bytes.Buffer
			code := a.run(args, nil, &out, &stderr)
			if code != 1 || out.Len() != 0 || stderr.String() != "SUBCONSCIOUS_AGENTS must be an absolute path\n" {
				t.Fatalf("exit %d, stdout %q, stderr %q", code, &out, &stderr)
			}
			if _, err := os.Stat(filepath.Join(a.state, "runs")); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("invalid configuration created research runs: %v", err)
			}
		})
	}
}

func TestInvalidAgentsDirectorySkipsHookResearch(t *testing.T) {
	h := newHookHarness(t)
	t.Setenv("SUBCONSCIOUS_AGENTS", "relative-agents")
	var out, stderr bytes.Buffer
	input, err := json.Marshal(hookTestEvent("s1"))
	if err != nil {
		t.Fatal(err)
	}
	code := h.a.run([]string{"hook", "prompt"}, bytes.NewReader(input), &out, &stderr)
	if code != 0 || out.Len() != 0 || stderr.Len() != 0 {
		t.Fatalf("hook exit %d, stdout %q, stderr %q", code, &out, &stderr)
	}
	if len(h.calls) != 0 || len(hookEvents(t, h.a.state, "started")) != 0 {
		t.Fatalf("invalid configuration started workers: %v", h.calls)
	}
	if _, err := os.Stat(filepath.Join(h.a.state, "runs")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("invalid configuration created research runs: %v", err)
	}
}

func TestWorkerNormalizesAgentInstructions(t *testing.T) {
	for _, tc := range []struct {
		input string
		want  string
	}{
		{"", taskWhere},
		{" \n\t", taskWhere},
		{"Read only the project history.", "Read only the project history."},
	} {
		t.Run(tc.input, func(t *testing.T) {
			a := app{state: t.TempDir()}
			workerEnv(t)
			t.Setenv("SUBCONSCIOUS_CODEX_BIN", workerScript(t, `while [ "$1" != "-o" ]; do shift; done
cat >/dev/null
printf '%s' '{"repeats":false,"useful":false,"kind":"","claim":"","action":"","sources":[]}' > "$2"`))
			runDir := filepath.Join(a.state, "runs", "instructions")
			if err := os.MkdirAll(runDir, 0o700); err != nil {
				t.Fatal(err)
			}
			j := job{ID: "instructions", Session: "s1", Prompt: "Research this request.", Instructions: tc.input}
			if err := writeJSON(filepath.Join(runDir, "job.json"), j); err != nil {
				t.Fatal(err)
			}
			if err := a.runWorker(runDir); err != nil {
				t.Fatal(err)
			}
			got := workerRead(t, filepath.Join(runDir, "task.md"))
			if strings.Count(got, tc.want+"\n\n") != 1 || (tc.want != taskWhere && strings.Contains(got, taskWhere)) {
				t.Fatalf("worker emitted unexpected task: %q", got)
			}
		})
	}
}

func TestWorkerFinishesJobAndRespectsLockOwnership(t *testing.T) {
	const useful = `{"repeats":false,"useful":true,"kind":"premise","claim":"Fact (2026-01-01).","action":"check the source.","sources":["2026-01-01"]}`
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
		{name: "useful", answer: useful, wantNote: "Fact (2026-01-01). Because of this, the main agent should check the source.", deliver: true, usageLog: `{"type":"turn.completed","usage":{"input_tokens":100,"cached_input_tokens":50,"output_tokens":7}}
warning from stderr
{"type":"turn.completed","usage":{"input_tokens":210,"cached_input_tokens":0,"output_tokens":9,"reasoning_output_tokens":0}}
{"type":"thread.finished"}`},
		{name: "long claim", answer: `{"repeats":false,"useful":true,"kind":"premise","claim":"` + strings.Repeat("õ", 1600) + `","action":"check the source.","sources":[]}`, wantNote: strings.Repeat("õ", 600) + " Because of this, the main agent should check the source.", deliver: true},
		{name: "repeated finding", answer: `{"repeats":true,"useful":true,"kind":"premise","claim":"Fact already in the request.","action":"check the source.","sources":[]}`},
		{name: "weak hunch", answer: `{"repeats":false,"useful":false,"kind":"","claim":"","action":"","sources":[]}`},
		{name: "malformed answer", answer: `{"repeats":false,"useful":true,"kind":"premise","claim":"Fact","action":"check it.","sources":19}`},
		{name: "lock replaced", answer: useful, replaced: true, wantNote: "Fact (2026-01-01). Because of this, the main agent should check the source.", deliver: true},
		{name: "corrupt job", answer: useful, badJob: true, wantError: true},
		{name: "note publication fails", answer: useful, badNotes: true, wantNote: "Fact (2026-01-01). Because of this, the main agent should check the source.", wantError: true},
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
			if tc.deliver {
				if rows[0]["kind"] != "premise" || rows[0]["action"] != "check the source." || rows[0]["claim"] == "" {
					t.Fatalf("finished row lost structured finding: %v", rows[0])
				}
				var note noteRecord
				if err := readJSON(filepath.Join(a.state, "notes", "s1", "j9.json"), &note); err != nil || note.Kind != "premise" || note.Action != "check the source." || note.Claim != rows[0]["claim"] {
					t.Fatalf("stored note lost structured finding: %#v, error %v", note, err)
				}
			}
			hookDeliveryPolicy(t, a, "research/")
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

func TestResearchCLISelectsAgentAndHonorsCwd(t *testing.T) {
	a := app{state: t.TempDir()}
	workerEnv(t)
	t.Setenv("SUBCONSCIOUS_CODEX_BIN", workerScript(t, `while [ "$1" != "-o" ]; do shift; done
cat >/dev/null
printf '%s' '{"repeats":false,"useful":true,"kind":"premise","claim":"A fact.","action":"check the source.","sources":[]}' > "$2"`))
	t.Setenv("SUBCONSCIOUS_HS_BIN", workerScript(t, "exit 1"))
	dir := testAgentsDir(t)
	writeAgentFile(t, dir, "history.md", "Read local history about {prompt}.")
	writeAgentFile(t, dir, "research.md", "Read current API documentation.")
	for _, tc := range []struct {
		flags      []string
		want, omit string
	}{
		{nil, "Read local history about {prompt}.", "Read current API documentation."},
		{[]string{"--agent", "research"}, "Read current API documentation.", "Read local history about {prompt}."},
	} {
		a.state = t.TempDir()
		var out, stderr bytes.Buffer
		args := append([]string{"research", "Research this request.", "--cwd", "/some/main-agent/repo"}, tc.flags...)
		if code := a.run(args, nil, &out, &stderr); code != 0 || !strings.Contains(out.String(), `"note": "A fact. Because of this, the main agent should check the source."`) {
			t.Fatalf("research returned %d, stdout %q, stderr %q", code, &out, &stderr)
		}
		tasks, err := filepath.Glob(filepath.Join(a.state, "runs", "*-manual", "task.md"))
		if err != nil || len(tasks) != 1 {
			t.Fatalf("unexpected research task: %v, %v", tasks, err)
		}
		task := workerRead(t, tasks[0])
		if !strings.Contains(task, "Working directory of the main agent: /some/main-agent/repo") ||
			!strings.Contains(task, tc.want) || strings.Contains(task, tc.omit) || strings.Contains(task, "1500 or less") ||
			!strings.Contains(task, "read project files") || !strings.Contains(task, "read-only commands") ||
			!strings.Contains(task, "public query terms") || strings.Contains(task, "Do not open local files") {
			t.Fatalf("unexpected research task: %s", task)
		}
	}
	var stderr bytes.Buffer
	if code := a.run([]string{"research", "Research this request.", "--agent", "unknown"}, nil, io.Discard, &stderr); code == 0 ||
		!strings.Contains(stderr.String(), "unknown") {
		t.Fatalf("unknown agent exited %d, stderr %q", code, &stderr)
	}
}

func TestConcurrentResearchCLIUsesSeparateArtifacts(t *testing.T) {
	a := app{state: t.TempDir()}
	workerEnv(t)
	t.Setenv("SUBCONSCIOUS_CODEX_BIN", workerScript(t, `while [ "$1" != "-o" ]; do shift; done
cat
printf '{"woke":true,"repeats":false,"useful":true,"kind":"premise","claim":"%s","action":"check the source.","sources":[]}' "${2%/*}" > "$2"`))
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
			results <- result.Claim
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
printf '%s' '{"repeats":false,"useful":false,"kind":"","claim":"","action":"","sources":[]}' > "$2"`))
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
