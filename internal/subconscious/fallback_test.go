package subconscious

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// No test may reach the developer's own Claude login by failing a fake Codex.
func TestMain(m *testing.M) {
	os.Setenv("SUBCONSCIOUS_FALLBACK_MODEL", "off")
	// Running the suite inside a Claude app must not change what it tests.
	os.Unsetenv("CLAUDE_CODE_PROVIDER_MANAGED_BY_HOST")
	os.Unsetenv("SUBCONSCIOUS_CLAUDE_BIN")
	os.Exit(m.Run())
}

const (
	warningEvent  = `{"type":"item.completed","item":{"type":"error","message":"unknown configuration key"}}`
	limitEvent    = `{"type":"error","message":"You have hit your usage limit."}`
	throttleEvent = `{"type":"error","message":"Reconnecting... 1/5 (exceeded retry limit, last status: 429 Too Many Requests)"}`
	claudeSuccess = `{"type":"result","subtype":"success","is_error":false,"result":"{}","structured_output":{"woke":true,"repeats":false,"useful":true,"kind":"premise","claim":"Claude fact.","action":"check it.","sources":["s"]},"modelUsage":{"claude-sonnet-5-6":{"inputTokens":10,"outputTokens":20,"cacheReadInputTokens":1000,"cacheCreationInputTokens":300,"cacheCreationEphemeral1hInputTokens":100,"webSearchRequests":5,"costUSD":0.05122}}}`
)

// fallbackEnv installs a fake Codex and a fake Claude that records how it was called.
func fallbackEnv(t *testing.T, codex, response string) (state, runDir, seen string) {
	t.Helper()
	workerEnv(t)
	t.Setenv("SUBCONSCIOUS_FALLBACK_MODEL", defaultFallbackModel)
	t.Setenv("CLAUDE_CONFIG_DIR", t.TempDir())
	t.Setenv("SUBCONSCIOUS_PRICE_CARD", "")
	state, seen = t.TempDir(), t.TempDir()
	runDir = filepath.Join(state, "runs", "job")
	t.Setenv("SEEN", seen)
	t.Setenv("FAKE_RUN_DIR", runDir)
	reply := filepath.Join(seen, "reply")
	if err := os.WriteFile(reply, []byte(response), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SUBCONSCIOUS_CODEX_BIN", workerScript(t, "echo call >> \"$SEEN/codex\"\n"+codex))
	t.Setenv("SUBCONSCIOUS_CLAUDE_BIN", workerScript(t, `echo call >> "$SEEN/claude"
cat > "$SEEN/task"
printf '%s\n' "$@" > "$SEEN/args"
env > "$SEEN/env"
pwd > "$SEEN/cwd"
cat "$FAKE_RUN_DIR/claude-mcp.json" > "$SEEN/mcp" 2>/dev/null
cat "$SEEN/reply"`))
	return state, runDir, seen
}

func calls(t *testing.T, path string) int {
	t.Helper()
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return 0
	}
	if err != nil {
		t.Fatal(err)
	}
	return strings.Count(string(data), "call")
}

func TestUsageLimitMovesResearchToClaudeAndSkipsCodexNextTime(t *testing.T) {
	// The real CLI keeps reconnecting until the timeout, so this one hangs too.
	state, runDir, seen := fallbackEnv(t, "echo '"+throttleEvent+"'\nexec sleep 60", claudeSuccess)
	started := time.Now()
	got := research(job{Prompt: "request", When: "always", state: state}, runDir)
	if elapsed := time.Since(started); elapsed < codexThrottleWait || elapsed > 20*time.Second {
		t.Fatalf("fallback waited %v for a limited Codex", elapsed)
	}
	if !got.Useful || got.Claim != "Claude fact." || got.Model != defaultFallbackModel || got.Exit != 0 || got.Fallback != "codex usage limit" {
		t.Fatalf("outcome = %#v", got)
	}
	if len(got.call.Bills) != 1 || got.call.Bills[0].Model != defaultFallbackModel || got.call.Bills[0].Usage.CacheRead != 1000 {
		t.Fatalf("a refused Codex call was billed, or Claude was not: %#v", got.call.Bills)
	}
	if string(got.call.Usage["input_tokens"]) != "1310" || string(got.call.Usage["cached_input_tokens"]) != "1000" {
		t.Fatalf("usage = %s", got.call.Usage)
	}
	if again := research(job{Prompt: "request", When: "always", state: state}, runDir); !again.Useful || again.Fallback != "codex skipped after a recent failure" {
		t.Fatalf("second outcome = %#v", again)
	}
	if codex, claude := calls(t, filepath.Join(seen, "codex")), calls(t, filepath.Join(seen, "claude")); codex != 1 || claude != 2 {
		t.Fatalf("codex ran %d times and claude %d; want 1 and 2", codex, claude)
	}
	// Once the window has passed, Codex gets the next call again.
	if err := writeJSON(filepath.Join(state, codexOutageFile), codexOutage{nowSeconds() - 1}); err != nil {
		t.Fatal(err)
	}
	research(job{Prompt: "request", When: "always", state: state}, runDir)
	if codex := calls(t, filepath.Join(seen, "codex")); codex != 2 {
		t.Fatalf("codex was not retried after the outage window: %d calls", codex)
	}
}

func TestFallbackOnlyForCodexFailures(t *testing.T) {
	good := `printf '%s' '{"repeats":false,"useful":true,"kind":"premise","claim":"Codex fact.","action":"check it.","sources":[]}' > "$FAKE_RUN_DIR/answer.json"`
	for _, tc := range []struct {
		name, codex, model, claim, reason string
		claude                            int
	}{
		{"codex answers", good, defaultFallbackModel, "Codex fact.", "", 0},
		{"tool output quoting the limit", `echo '{"type":"item.completed","item":{"text":"error: 429 Too Many Requests"}}'` + "\nsleep 1\n" + good, defaultFallbackModel, "Codex fact.", "", 0},
		{"plan limit exit", `echo '{"type":"turn.failed","error":{"message":"You’ve hit your usage limit."}}'; exit 1`, defaultFallbackModel, "Claude fact.", "codex usage limit", 1},
		{"plan limit while hanging", "echo '" + limitEvent + "'\nexec sleep 60", defaultFallbackModel, "Claude fact.", "codex usage limit", 1},
		{"throttle that clears", "echo '" + throttleEvent + "'\nsleep 1\necho '{\"type\":\"item.started\"}'\nsleep 6\n" + good, defaultFallbackModel, "Codex fact.", "", 0},
		{"stopped while limited", "echo '" + throttleEvent + "'; kill -TERM $$", defaultFallbackModel, "", "", 0},
		{"no answer file", "exit 0", defaultFallbackModel, "", "", 0},
		{"other failure", "exit 7", defaultFallbackModel, "Claude fact.", "codex exit 7", 1},
		{"stopped", "kill -TERM $$", defaultFallbackModel, "", "", 0},
		{"malformed answer", `printf 'not json' > "$FAKE_RUN_DIR/answer.json"`, defaultFallbackModel, "", "", 0},
		{"turned off", "exit 7", "off", "", "", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			state, runDir, seen := fallbackEnv(t, tc.codex, claudeSuccess)
			t.Setenv("SUBCONSCIOUS_FALLBACK_MODEL", tc.model)
			got := research(job{Prompt: "request", state: state}, runDir)
			if got.Claim != tc.claim || got.Fallback != tc.reason || calls(t, filepath.Join(seen, "claude")) != tc.claude {
				t.Fatalf("outcome = %#v", got)
			}
			if _, err := os.Stat(filepath.Join(state, codexOutageFile)); (err == nil) != (tc.reason == "codex usage limit") {
				t.Fatalf("outage recorded = %v", err == nil)
			}
		})
	}
}

func TestFallbackLeavesTimeoutsAlone(t *testing.T) {
	state, runDir, seen := fallbackEnv(t, "exec sleep 60", claudeSuccess)
	t.Setenv("SUBCONSCIOUS_TIMEOUT", "0.2")
	if got := research(job{state: state}, runDir); got.Exit != "timeout" || got.Fallback != "" || got.Model != defaultModel || calls(t, filepath.Join(seen, "claude")) != 0 {
		t.Fatalf("outcome = %#v", got)
	}
}

func TestFallbackReasons(t *testing.T) {
	for _, tc := range []struct {
		err  error
		want string
	}{
		{errCodexLimited, "codex usage limit"},
		{fmt.Errorf("%w: missing", errCodexStart), "codex did not start"},
		{context.DeadlineExceeded, ""},
		{context.Canceled, ""},
		{os.ErrNotExist, ""},
	} {
		if got := fallbackReason(tc.err); got != tc.want {
			t.Errorf("fallbackReason(%v) = %q, want %q", tc.err, got, tc.want)
		}
	}
}

func TestLimitAfterWorkStaysUnpriced(t *testing.T) {
	state, runDir, _ := fallbackEnv(t, `echo '{"type":"item.completed","item":{}}'`+"\necho '"+limitEvent+"'; exit 1", claudeSuccess)
	got := research(job{state: state}, runDir)
	if !got.Useful || len(got.call.Bills) != 2 || got.call.Bills[0].Usage != nil || got.call.Bills[0].Requested != defaultModel {
		t.Fatalf("spent Codex tokens went missing: %#v", got.call.Bills)
	}
}

func TestOnlyCodexCallsThatMayHaveUsedTokensAreBilled(t *testing.T) {
	for name, tc := range map[string]struct {
		codex string
		bills int
	}{
		"exits before a turn":        {"echo 'Error loading config.toml'; exit 1", 1},
		"warns, then exits":          {"echo '" + warningEvent + "'; exit 1", 1},
		"warns, then hits the limit": {"echo '" + warningEvent + "'\necho '" + limitEvent + "'; exit 1", 1},
		"warns while throttled":      {"echo '" + throttleEvent + "'\necho '" + warningEvent + "'\nexec sleep 60", 1},
		"exits during a turn":        {`echo '{"type":"turn.started"}'; exit 1`, 2},
	} {
		t.Run(name, func(t *testing.T) {
			state, runDir, _ := fallbackEnv(t, tc.codex, claudeSuccess)
			t.Setenv("SUBCONSCIOUS_TIMEOUT", "40")
			got := research(job{state: state}, runDir)
			if !got.Useful || len(got.call.Bills) != tc.bills || got.call.Bills[tc.bills-1].Model != defaultFallbackModel {
				t.Fatalf("outcome = %#v", got)
			}
		})
	}
}

func TestBindingFallsBackWithoutCodex(t *testing.T) {
	state, runDir, _ := fallbackEnv(t, "exit 3", claudeSuccess)
	_, call, err := runModel(state, runDir, "bind", bindingSchema, false, "", codexOptions{noTools: true})
	if err != nil || call.Model != defaultFallbackModel || call.Fallback != "codex did not start" {
		t.Fatalf("call = %#v (%v)", call, err)
	}
	if len(call.Bills) != 1 || call.Bills[0].Model != defaultFallbackModel {
		t.Fatalf("a Codex that never started was billed, or Claude was not: %#v", call.Bills)
	}
}

func TestMissingCodexFallsBack(t *testing.T) {
	state, runDir, _ := fallbackEnv(t, "", claudeSuccess)
	t.Setenv("SUBCONSCIOUS_CODEX_BIN", filepath.Join(t.TempDir(), "missing"))
	got := research(job{state: state}, runDir)
	if !got.Useful || got.Fallback != "codex did not start" {
		t.Fatalf("outcome = %#v", got)
	}
	if len(got.call.Bills) != 1 || got.call.Bills[0].Model != defaultFallbackModel {
		t.Fatalf("a Codex that never started was billed, or Claude was not: %#v", got.call.Bills)
	}
}

func TestMissingClaudeKeepsOnlyTheCodexBill(t *testing.T) {
	state, runDir, _ := fallbackEnv(t, `echo '{"type":"turn.completed","usage":{"input_tokens":10,"cached_input_tokens":0,"output_tokens":5}}'
exit 3`, claudeSuccess)
	t.Setenv("SUBCONSCIOUS_CLAUDE_BIN", filepath.Join(t.TempDir(), "missing"))
	got := research(job{state: state}, runDir)
	if exit, ok := got.Exit.(string); !ok || !strings.HasPrefix(exit, "error: claude did not start") || got.Useful {
		t.Fatalf("outcome = %#v", got)
	}
	if len(got.call.Bills) != 1 || got.call.Bills[0].Requested != defaultModel || got.call.Bills[0].Usage == nil {
		t.Fatalf("a Claude that never started was billed, or Codex was not: %#v", got.call.Bills)
	}
}

func TestClaudeFailuresSendNothing(t *testing.T) {
	for name, response := range map[string]string{
		"empty":         "",
		"error result":  `{"type":"result","subtype":"success","is_error":true,"result":"Not logged in","modelUsage":{}}`,
		"no answer":     `{"type":"result","subtype":"success","is_error":false,"result":"text","modelUsage":{}}`,
		"null answer":   `{"type":"result","subtype":"success","structured_output":null,"modelUsage":{}}`,
		"hit max turns": `{"type":"result","subtype":"error_max_turns","is_error":true,"modelUsage":{}}`,
	} {
		t.Run(name, func(t *testing.T) {
			state, runDir, _ := fallbackEnv(t, "exit 7", response)
			got := research(job{state: state}, runDir)
			if exit, ok := got.Exit.(string); !ok || !strings.HasPrefix(exit, "error: claude: ") || got.Useful || got.Note != "" {
				t.Fatalf("outcome = %#v", got)
			}
		})
	}
}

func TestClaudeRunsReadOnlyWithoutTheHostSession(t *testing.T) {
	state, runDir, seen := fallbackEnv(t, "exit 7", claudeSuccess)
	config := os.Getenv("CLAUDE_CONFIG_DIR")
	if err := os.WriteFile(filepath.Join(config, ".claude.json"), []byte(`{"mcpServers":{"hindsight":{"type":"http","url":"http://memory.test"},"mail":{"type":"http","url":"http://mail.test"}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CLAUDE_CODE_PROVIDER_MANAGED_BY_HOST", "1")
	t.Setenv("ANTHROPIC_BASE_URL", "http://host.test")
	t.Setenv("CLAUDE_CODE_SESSION_ID", "host-session")
	project := t.TempDir()
	research(job{Prompt: "request", Cwd: &project, state: state}, runDir)
	args := strings.Split(workerRead(t, filepath.Join(seen, "args")), "\n")
	value := func(flag string) string {
		if i := slices.Index(args, flag); i >= 0 {
			return args[i+1]
		}
		return "missing " + flag
	}
	for flag, want := range map[string]string{"--model": defaultFallbackModel, "--effort": "low", "--permission-mode": "dontAsk",
		"--setting-sources": "", "--tools": "Read,Grep,Glob,Bash,WebSearch",
		"--allowedTools": "WebSearch,mcp__hindsight__recall", "--append-system-prompt": claudeLimits, "--json-schema": answerSchema} {
		if value(flag) != want {
			t.Errorf("%s = %q, want %q", flag, value(flag), want)
		}
	}
	if !slices.Contains(args, "--strict-mcp-config") {
		t.Error("the user's other MCP servers are reachable")
	}
	if mcp := workerRead(t, filepath.Join(seen, "mcp")); !strings.Contains(mcp, "memory.test") || strings.Contains(mcp, "mail.test") {
		t.Errorf("mcp config = %s", mcp)
	}
	if _, err := os.Stat(filepath.Join(runDir, "claude-mcp.json")); !os.IsNotExist(err) {
		t.Error("the MCP config outlived the call")
	}
	env := workerRead(t, filepath.Join(seen, "env"))
	for _, name := range []string{"ANTHROPIC_BASE_URL=", "CLAUDE_CODE_SESSION_ID=", "CLAUDE_CODE_PROVIDER_MANAGED_BY_HOST="} {
		if strings.Contains(env, name) {
			t.Errorf("host variable %s reached Claude", name)
		}
	}
	for _, entry := range []string{"SUBCONSCIOUS=off", childEnv + "=1", "CLAUDE_CONFIG_DIR=" + config} {
		if !strings.Contains(env, entry) {
			t.Errorf("Claude ran without %s", entry)
		}
	}
	if resolved, _ := filepath.EvalSymlinks(project); strings.TrimSpace(workerRead(t, filepath.Join(seen, "cwd"))) != resolved {
		t.Error("Claude did not run in the project")
	}
	if workerRead(t, filepath.Join(seen, "task")) != workerRead(t, filepath.Join(runDir, "task.md")) {
		t.Error("Claude got a different task")
	}
}

func TestClaudeEnvKeepsAnOrdinaryLogin(t *testing.T) {
	got := claudeEnv([]string{"PATH=/bin", "CLAUDECODE=1", "ANTHROPIC_API_KEY=key", "CLAUDE_CODE_USE_BEDROCK=1"})
	if slices.Contains(got, "CLAUDECODE=1") || !slices.Contains(got, "ANTHROPIC_API_KEY=key") || !slices.Contains(got, "CLAUDE_CODE_USE_BEDROCK=1") {
		t.Fatalf("env = %v", got)
	}
}

func TestWriterCallsUseTheSameClaude(t *testing.T) {
	_, _, seen := fallbackEnv(t, "", `{"type":"result","subtype":"success","result":"revised","modelUsage":{"claude-opus-5-5":{"inputTokens":1,"outputTokens":1,"cacheReadInputTokens":0,"cacheCreationInputTokens":0}}}`)
	t.Setenv("CLAUDE_CODE_PROVIDER_MANAGED_BY_HOST", "1")
	t.Setenv("ANTHROPIC_BASE_URL", "http://host.test")
	result, err := runClosedClaude("claude-opus-5-5", "prompt", 0, false, 1000, "")
	if err != nil || result.Text != "revised" {
		t.Fatalf("result = %#v (%v)", result, err)
	}
	if strings.Contains(workerRead(t, filepath.Join(seen, "env")), "ANTHROPIC_BASE_URL=") {
		t.Fatal("the host session's endpoint reached the writer")
	}
}

func TestClosedClaudeCallsHaveNoTools(t *testing.T) {
	state, runDir, seen := fallbackEnv(t, "exit 7", claudeSuccess)
	if err := os.WriteFile(filepath.Join(os.Getenv("CLAUDE_CONFIG_DIR"), ".claude.json"), []byte(`{"mcpServers":{"hindsight":{"type":"http"}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := runModel(state, runDir, "judge", judgeSchema, false, t.TempDir(), codexOptions{}); err != nil {
		t.Fatal(err)
	}
	args := workerRead(t, filepath.Join(seen, "args"))
	if !strings.Contains(args, "--tools\n\n") || strings.Contains(args, "--allowedTools") || strings.Contains(workerRead(t, filepath.Join(seen, "mcp")), "hindsight") {
		t.Fatalf("a judging call can reach tools: %s", args)
	}
	if !strings.HasSuffix(strings.TrimSpace(workerRead(t, filepath.Join(seen, "cwd"))), filepath.Join("job", "cwd")) {
		t.Fatal("a judging call ran in a project")
	}
}

func TestClaudeCostIsTheOneClaudeCodeReports(t *testing.T) {
	state, runDir, seen := fallbackEnv(t, "", claudeSuccess)
	t.Setenv("SUBCONSCIOUS_CODEX_BIN", filepath.Join(t.TempDir(), "missing"))
	_, call, err := runModel(state, runDir, "judge", judgeSchema, false, "", codexOptions{})
	if err != nil {
		t.Fatal(err)
	}
	const writerName = "claude-opus-5-5"
	if err := os.WriteFile(filepath.Join(seen, "reply"), []byte(strings.ReplaceAll(claudeSuccess, defaultFallbackModel, writerName)), 0o600); err != nil {
		t.Fatal(err)
	}
	writer, err := runClosedClaude(writerName, "prompt", 0, false, 1000, "")
	if err != nil {
		t.Fatal(err)
	}
	for name, bills := range map[string][]pricedCall{"fallback": call.Bills, "writer": writer.Models.bills(time.Now(), writerName)} {
		saved, err := json.Marshal(bills)
		if err != nil {
			t.Fatal(err)
		}
		var loaded []pricedCall
		if err := json.Unmarshal(saved, &loaded); err != nil {
			t.Fatal(err)
		}
		cost := known(loaded, priceBook{}, time.Now(), "")
		if len(loaded) != 1 || !cost.known || cost.usd != 0.05122 || loaded[0].Usage == nil || loaded[0].Usage.CacheWrite != 300 {
			t.Errorf("%s: cost = %#v from %s", name, cost, saved)
		}
		if usd, unknown := addBills(loaded, "api"); usd != 0.05122 || unknown != 0 {
			t.Errorf("%s: spend = %v with %d unknown", name, usd, unknown)
		}
	}
}

func TestClaudeCallWithoutACostStaysUnknown(t *testing.T) {
	hour := 4.0
	book := priceBook{Schema: 1, Rates: []priceRate{{Model: defaultFallbackModel, Version: "v", Effective: "2026-01-01", Basis: "api",
		Input: 2, CacheRead: 0.1, CacheWrite: 2.5, CacheWrite1h: &hour, Output: 10, AcceptRequested: true}}}
	tokens := `"inputTokens":10,"outputTokens":20,"cacheReadInputTokens":1000,"cacheCreationInputTokens":300`
	for name, usage := range map[string]string{
		"missing":  `{"` + defaultFallbackModel + `":{` + tokens + `}}`,
		"null":     `{"` + defaultFallbackModel + `":{` + tokens + `,"costUSD":null}}`,
		"negative": `{"` + defaultFallbackModel + `":{` + tokens + `,"costUSD":-1}}`,
		"no basis": `{"` + defaultFallbackModel + `":{` + tokens + `,"costUSD":0.05122,"costBasis":"unknown"}}`,
		"no usage": `{}`,
	} {
		var used claudeUsed
		if err := json.Unmarshal([]byte(usage), &used); err != nil {
			t.Fatal(err)
		}
		bills := used.bills(time.Now(), defaultFallbackModel)
		if len(bills) != 1 {
			t.Fatalf("%s: bills = %#v", name, bills)
		}
		if got := repriceHistoricalCall(bills[0], book, time.Now(), ""); got.USD != nil {
			t.Errorf("%s: priced at %v", name, *got.USD)
		}
		if name != "no usage" && (bills[0].Usage == nil || bills[0].Usage.CacheRead != 1000) {
			t.Errorf("%s: token counts were lost: %#v", name, bills[0])
		}
	}
}

func TestWorkerRecordsTheFallback(t *testing.T) {
	state, runDir, _ := fallbackEnv(t, "exit 7", claudeSuccess)
	if err := os.MkdirAll(runDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := writeJSON(filepath.Join(runDir, "job.json"), job{ID: "job", Session: "session", Agent: "premise", Prompt: "request", Instructions: "Look."}); err != nil {
		t.Fatal(err)
	}
	a := app{state: state}
	if err := a.runWorker(runDir); err != nil {
		t.Fatal(err)
	}
	rows, err := a.readLedgerStrict()
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(rows, func(r ledgerRow) bool { return r.Event == "finished" })
	if i < 0 || rows[i].Model != defaultFallbackModel || !rows[i].Useful ||
		rows[i].InputTokens == nil || *rows[i].InputTokens != 1310 ||
		len(rows[i].Calls) != 1 || rows[i].Calls[0].USD == nil || *rows[i].Calls[0].USD != 0.05122 {
		t.Fatalf("rows = %#v", rows)
	}
	var reasons []string
	for _, line := range strings.Split(strings.TrimSpace(workerRead(t, filepath.Join(state, "ledger.jsonl"))), "\n") {
		var row struct{ Event, Fallback string }
		if err := json.Unmarshal([]byte(line), &row); err != nil {
			t.Fatal(err)
		}
		if row.Event == "finished" {
			reasons = append(reasons, row.Fallback)
		}
	}
	if !slices.Equal(reasons, []string{"codex exit 7"}) {
		t.Fatalf("fallback reasons = %q", reasons)
	}
}

func TestOneCallRetriesCodexAfterTheOutage(t *testing.T) {
	state, runDir, seen := fallbackEnv(t, "echo '"+limitEvent+"'\nexec sleep 60", claudeSuccess)
	if err := writeJSON(filepath.Join(state, codexOutageFile), codexOutage{nowSeconds() - 1}); err != nil {
		t.Fatal(err)
	}
	var wait sync.WaitGroup
	for i := range 4 {
		wait.Add(1)
		go func() {
			defer wait.Done()
			if _, call, err := runModel(state, fmt.Sprintf("%s-%d", runDir, i), "judge", judgeSchema, false, "", codexOptions{}); err != nil || call.Model != defaultFallbackModel {
				t.Errorf("call = %#v (%v)", call, err)
			}
		}()
	}
	wait.Wait()
	if codex := calls(t, filepath.Join(seen, "codex")); codex != 1 {
		t.Fatalf("%d calls retried Codex, want 1", codex)
	}
}

func TestCodexIsBackWhenTheRetryIsNotLimited(t *testing.T) {
	for name, codex := range map[string]string{"answered": `printf '{}' > "$FAKE_RUN_DIR/answer.json"`, "failed after work": `echo '{"type":"item.completed","item":{}}'; exit 7`} {
		t.Run(name, func(t *testing.T) {
			state, runDir, seen := fallbackEnv(t, codex, claudeSuccess)
			record := filepath.Join(state, codexOutageFile)
			if err := writeJSON(record, codexOutage{nowSeconds() - 1}); err != nil {
				t.Fatal(err)
			}
			for range 2 {
				if _, _, err := runModel(state, runDir, "judge", judgeSchema, false, "", codexOptions{}); err != nil {
					t.Fatal(err)
				}
				if _, err := os.Stat(record); !os.IsNotExist(err) {
					t.Fatalf("the outage record outlived the retry: %v", err)
				}
			}
			if codex := calls(t, filepath.Join(seen, "codex")); codex != 2 {
				t.Fatalf("Codex ran %d times, want 2", codex)
			}
		})
	}
}

func TestRetryThatNeverReachedTheModelKeepsTheOutage(t *testing.T) {
	for name, tc := range map[string]struct {
		codex  string
		option codexOptions
	}{
		"tool listing fails": {"exit 3", codexOptions{noTools: true}},
		"exits at once":      {"exit 7", codexOptions{}},
		"only warns":         {"echo '" + warningEvent + "'; exit 7", codexOptions{}},
		"killed":             {"kill -9 $$", codexOptions{}},
		"times out":          {"exec sleep 60", codexOptions{timeout: time.Second}},
	} {
		t.Run(name, func(t *testing.T) {
			state, runDir, seen := fallbackEnv(t, tc.codex, claudeSuccess)
			if err := writeJSON(filepath.Join(state, codexOutageFile), codexOutage{nowSeconds() - 1}); err != nil {
				t.Fatal(err)
			}
			_, _, _ = runModel(state, runDir, "judge", judgeSchema, false, "", tc.option)
			if _, call, err := runModel(state, runDir, "judge", judgeSchema, false, "", codexOptions{}); err != nil || call.Model != defaultFallbackModel || call.Fallback != "codex skipped after a recent failure" {
				t.Fatalf("call = %#v (%v)", call, err)
			}
			if codex := calls(t, filepath.Join(seen, "codex")); codex != 1 {
				t.Fatalf("Codex ran %d times, want 1", codex)
			}
		})
	}
}
