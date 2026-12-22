package subconscious

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// Codex answers every call it can. When it cannot, because the plan is out of
// quota or the CLI fails, the same task goes to Claude.
const (
	defaultFallbackModel = "claude-sonnet-5-6"
	codexOutageFile      = "codex-outage.json"
	// Calls inside this window skip Codex; the first one after it tries again.
	codexOutageSeconds = 600
	// Less time than this is not worth starting a second model for.
	minFallbackTime = 20 * time.Second
)

var (
	errCodexLimited = errors.New("codex usage limit")
	errCodexStart   = errors.New("codex did not start")
	errCodexSkipped = errors.New("codex skipped after a recent failure")
	errClaudeStart  = errors.New("claude did not start")
)

// fallbackModel is the Claude model that stands in for Codex, or "" when off.
func fallbackModel() string {
	model := strings.TrimSpace(envOr("SUBCONSCIOUS_FALLBACK_MODEL", defaultFallbackModel))
	if model == "off" {
		return ""
	}
	return model
}

// modelCall says which model gave the answer and what each attempt used.
type modelCall struct {
	Model    string
	Fallback string // why Claude was asked; empty when Codex handled the call
	Bills    []pricedCall
	Usage    map[string]json.RawMessage
}

// runModel runs a task on Codex and falls back to Claude within the same time limit.
func runModel(state, runDir, task, schema string, allowSearch bool, cwd string, option codexOptions) ([]byte, modelCall, error) {
	if option.timeout == 0 {
		option.timeout = researchTimeout()
	}
	started := time.Now()
	book, _ := readPrices()
	call := modelCall{Model: researchModel()}
	fallback := fallbackModel()
	option.failFast = fallback != ""
	var codexErr error
	var out, retrying bool
	if fallback != "" {
		out, retrying = codexOut(state)
	}
	if out {
		call.Fallback, codexErr = errCodexSkipped.Error(), errCodexSkipped
	} else {
		var answer []byte
		answer, codexErr = runCodex(runDir, task, schema, allowSearch, cwd, option)
		path := filepath.Join(runDir, "codex.log")
		call.Usage = lastUsage(path)
		seen := readCodexLog(path)
		worked := call.Usage != nil || seen.worked
		limited := seen.limited || errors.Is(codexErr, errCodexLimited)
		if retrying && (codexErr == nil || worked && !limited) {
			_ = os.Remove(filepath.Join(state, codexOutageFile))
		}
		call.Bills = []pricedCall{codexBill(path, call.Model, call.Usage, book, started)}
		if codexErr == nil || fallback == "" {
			return answer, call, codexErr
		}
		call.Fallback = fallbackReason(codexErr)
		if errors.Is(codexErr, errCodexLimited) {
			noteCodexOut(state)
		}
		if call.Fallback != "" && !worked && (errors.Is(codexErr, errCodexLimited) || !seen.started) {
			call.Bills = nil // failed before any tokens were used
		}
	}
	left := option.timeout - time.Since(started)
	if call.Fallback == "" || left < minFallbackTime {
		call.Fallback = ""
		return nil, call, codexErr
	}
	at := time.Now()
	answer, used, err := runClaude(runDir, task, schema, fallback, allowSearch, cwd, left)
	call.Model = fallback
	if !errors.Is(err, errClaudeStart) {
		call.Bills = append(call.Bills, used.bills(at, fallback)...)
	}
	call.Usage = used.usage()
	return answer, call, err
}

// fallbackReason is empty for failures a second model would not fix: a timeout
// has spent the time, and a signal means someone stopped the run.
func fallbackReason(err error) string {
	var exit *exec.ExitError
	switch {
	case errors.Is(err, errCodexLimited):
		return errCodexLimited.Error()
	case errors.As(err, &exit) && exit.ExitCode() > 0:
		return fmt.Sprintf("codex exit %d", exit.ExitCode())
	case errors.Is(err, errCodexStart):
		return errCodexStart.Error()
	}
	return ""
}

type codexOutage struct {
	Until float64 `json:"until"`
}

func codexOut(state string) (out, retrying bool) {
	if state == "" {
		return false, false
	}
	lock, err := (app{state: state}).lockExistingState()
	if err != nil {
		return false, false
	}
	defer lock.Close()
	var outage codexOutage
	if readJSON(filepath.Join(state, codexOutageFile), &outage) != nil {
		return false, false
	}
	now := nowSeconds()
	if now < outage.Until && outage.Until <= now+codexOutageSeconds {
		return true, false
	}
	noteCodexOut(state)
	return false, true
}

func noteCodexOut(state string) {
	if state != "" {
		// Failing to save costs the next call a few seconds, not its answer.
		_ = writeJSONAtomic(filepath.Join(state, codexOutageFile), codexOutage{nowSeconds() + codexOutageSeconds})
	}
}

// codexLog is what Codex's own events, never tool output, say about a call.
type codexLog struct {
	limited   bool // the plan is out of quota
	throttled bool // the last event is a 429 that Codex is still retrying
	started   bool // a turn began, so tokens may have been used
	worked    bool // the model did something, so tokens were used
}

func readCodexLog(path string) (seen codexLog) {
	file, err := os.Open(path)
	if err != nil {
		return seen
	}
	defer file.Close()
	reader := bufio.NewReaderSize(file, 64*1024)
	for skip := false; ; {
		line, err := reader.ReadSlice('\n')
		if errors.Is(err, bufio.ErrBufferFull) {
			skip = true // an oversized line is tool output
			continue
		}
		if err != nil {
			return seen
		}
		if skip {
			skip, seen.worked, seen.throttled = false, true, false
			continue
		}
		var event struct {
			Type    string `json:"type"`
			Message string `json:"message"`
			Item    struct {
				Type string `json:"type"`
			} `json:"item"`
			Error struct {
				Message string `json:"message"`
			} `json:"error"`
		}
		if json.Unmarshal(line, &event) != nil || event.Type == "" {
			continue
		}
		item := strings.HasPrefix(event.Type, "item.")
		if item && event.Item.Type == "error" {
			continue // a Codex warning, not model work
		}
		seen.throttled = false
		seen.started = seen.started || event.Type == "turn.started"
		seen.worked = seen.worked || item
		if event.Type != "error" && event.Type != "turn.failed" {
			continue
		}
		message := strings.ToLower(event.Message + " " + event.Error.Message)
		seen.limited = seen.limited || strings.Contains(message, "usage limit")
		seen.throttled = strings.Contains(message, "429 too many requests")
	}
}

// A 429 may be a short throttle that Codex's next retry gets past.
const codexThrottleWait = 5 * time.Second

// watchCodexLimit stops a Codex call that reports the usage limit, or a 429
// with nothing after it for a few seconds. Codex would retry until the timeout.
func watchCodexLimit(ctx context.Context, path string, stop context.CancelCauseFunc) {
	tick := time.NewTicker(500 * time.Millisecond)
	defer tick.Stop()
	var size int64
	var seen codexLog
	changed := time.Now()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			if info, err := os.Stat(path); err == nil && info.Size() != size {
				size, changed, seen = info.Size(), time.Now(), readCodexLog(path)
			}
			if seen.limited || seen.throttled && time.Since(changed) >= codexThrottleWait {
				stop(errCodexLimited)
				return
			}
		}
	}
}

type claudeUsage struct {
	Input      *int64   `json:"inputTokens"`
	CacheRead  *int64   `json:"cacheReadInputTokens"`
	CacheWrite *int64   `json:"cacheCreationInputTokens"`
	Output     *int64   `json:"outputTokens"`
	CostUSD    *float64 `json:"costUSD"`
	CostBasis  string   `json:"costBasis"`
}

func (u claudeUsage) tokens() *tokenUsage {
	if u.Input == nil || u.CacheRead == nil || u.CacheWrite == nil || u.Output == nil ||
		min(*u.Input, *u.CacheRead, *u.CacheWrite, *u.Output) < 0 {
		return nil
	}
	return &tokenUsage{*u.Input, *u.CacheRead, *u.CacheWrite, *u.Output}
}

type claudeUsed map[string]claudeUsage

const claudeCostVersion = "claude-code-costUSD"

func (used claudeUsed) bills(at time.Time, requested string) []pricedCall {
	if len(used) == 0 {
		return []pricedCall{{Requested: requested, Identity: "rejected", PricedAt: at}}
	}
	var bills []pricedCall
	for model, u := range used {
		bill := pricedCall{Model: model, Requested: requested, Identity: "rejected", PricedAt: at, Usage: u.tokens()}
		// A cost with an unknown basis has been seen at twice the list price.
		if u.CostUSD != nil && money(*u.CostUSD) && u.CostBasis != "unknown" {
			bill.Identity, bill.USD = "reported", u.CostUSD
			bill.Rate = &priceRate{Model: model, Version: claudeCostVersion, Basis: "api"}
		}
		bills = append(bills, bill)
	}
	slices.SortFunc(bills, func(a, b pricedCall) int { return strings.Compare(a.Model, b.Model) })
	return bills
}

// usage reports the tokens under the names Codex uses, where input includes the cache.
func (used claudeUsed) usage() map[string]json.RawMessage {
	var input, cached, output int64
	for _, u := range used {
		t := u.tokens()
		if t == nil {
			return nil
		}
		input += t.Input + t.CacheRead + t.CacheWrite
		cached += t.CacheRead
		output += t.Output
	}
	if len(used) == 0 {
		return nil
	}
	number := func(n int64) json.RawMessage { return json.RawMessage(fmt.Sprint(n)) }
	return map[string]json.RawMessage{"input_tokens": number(input), "cached_input_tokens": number(cached), "output_tokens": number(output)}
}

// claudeEnv drops the login and session settings of the Claude app that started
// the hook. They belong to that session; the child uses the user's own login.
func claudeEnv(environ []string) []string {
	hosted := slices.Contains(environ, "CLAUDE_CODE_PROVIDER_MANAGED_BY_HOST=1")
	env := slices.DeleteFunc(slices.Clone(environ), func(entry string) bool {
		name, _, _ := strings.Cut(entry, "=")
		return name == "CLAUDECODE" || hosted && name != "CLAUDE_CONFIG_DIR" &&
			(strings.HasPrefix(name, "CLAUDE_") || strings.HasPrefix(name, "ANTHROPIC_"))
	})
	return append(env, "SUBCONSCIOUS=off", childEnv+"=1", "CLAUDE_CODE_DISABLE_AUTO_MEMORY=1")
}

// claudeMCP returns a config holding only the user's hindsight server, if Claude has one.
func claudeMCP() []byte {
	empty := []byte(`{"mcpServers":{}}`)
	dir := os.Getenv("CLAUDE_CONFIG_DIR")
	if dir == "" {
		var err error
		if dir, err = os.UserHomeDir(); err != nil {
			return empty
		}
	}
	var config struct {
		Servers map[string]json.RawMessage `json:"mcpServers"`
	}
	if readJSON(filepath.Join(dir, ".claude.json"), &config) != nil || config.Servers["hindsight"] == nil {
		return empty
	}
	data, err := json.Marshal(map[string]any{"mcpServers": map[string]json.RawMessage{"hindsight": config.Servers["hindsight"]}})
	if err != nil {
		return empty
	}
	return data
}

// claudeBin runs every Claude call, so a wrapper here can send them all through one gateway.
func claudeBin() string {
	return envOr("SUBCONSCIOUS_CLAUDE_BIN", "claude")
}

// claudeLimits saves the turns a refused call would cost.
const claudeLimits = "Your access is limited, and refused calls waste your time. " +
	"Files can be read only inside the current directory. Bash runs only single, plain read-only commands such as `git log`: " +
	"no `cd`, loops, variables or substitutions. Pages cannot be fetched, only searched. " +
	"Look beyond the current directory with the hindsight recall tool, if you have it."

func claudeCommand(model, schema, mcpPath string, allowSearch bool) []string {
	command := []string{claudeBin(), "-p", "--model", model, "--effort", researchEffort(),
		"--output-format", "json", "--json-schema", schema, "--no-session-persistence",
		"--setting-sources", "", "--strict-mcp-config", "--mcp-config", mcpPath, "--disable-slash-commands",
		// Nobody can approve anything here: whatever is not allowed below, or
		// known to Claude Code as a read-only command, is refused.
		"--permission-mode", "dontAsk"}
	if !allowSearch {
		return append(command, "--tools", "")
	}
	// The file tools are not listed as allowed, which keeps them inside the
	// project. There is no WebFetch: with it, a hostile page or file could have
	// a secret sent out in a URL, or reach local services.
	return append(command, "--tools", "Read,Grep,Glob,Bash,WebSearch",
		"--allowedTools", "WebSearch,mcp__hindsight__recall",
		"--append-system-prompt", claudeLimits)
}

func runClaude(runDir, task, schema, model string, allowSearch bool, cwd string, limit time.Duration) ([]byte, claudeUsed, error) {
	if info, err := os.Stat(cwd); !allowSearch || err != nil || !info.IsDir() {
		cwd = filepath.Join(runDir, "cwd")
	}
	if err := os.MkdirAll(filepath.Join(runDir, "cwd"), 0o755); err != nil {
		return nil, nil, err
	}
	if err := os.WriteFile(filepath.Join(runDir, "task.md"), []byte(task), 0o644); err != nil {
		return nil, nil, err
	}
	mcp := []byte(`{"mcpServers":{}}`)
	if allowSearch {
		mcp = claudeMCP()
	}
	// The server entry can hold a credential, so it is private and short-lived.
	mcpPath := filepath.Join(runDir, "claude-mcp.json")
	if err := os.WriteFile(mcpPath, mcp, 0o600); err != nil {
		return nil, nil, err
	}
	defer os.Remove(mcpPath)
	if absolute, err := filepath.Abs(mcpPath); err == nil {
		mcpPath = absolute
	}
	ctx, cancel := context.WithTimeout(context.Background(), limit)
	defer cancel()
	command := claudeCommand(model, schema, mcpPath, allowSearch)
	cmd := exec.CommandContext(ctx, command[0], command[1:]...)
	hideWindow(cmd)
	cmd.Dir = cwd
	cmd.Env = claudeEnv(os.Environ())
	cmd.Stdin = strings.NewReader(task)
	cmd.WaitDelay = time.Second
	data, runErr := cmd.Output()
	_ = os.WriteFile(filepath.Join(runDir, "claude.json"), data, 0o600)
	if ctx.Err() != nil {
		return nil, nil, ctx.Err()
	}
	if cmd.Process == nil {
		return nil, nil, fmt.Errorf("%w: %w", errClaudeStart, runErr)
	}
	var response struct {
		Type    string          `json:"type"`
		Subtype string          `json:"subtype"`
		IsError bool            `json:"is_error"`
		Result  string          `json:"result"`
		Answer  json.RawMessage `json:"structured_output"`
		Models  claudeUsed      `json:"modelUsage"`
	}
	if json.Unmarshal(data, &response) != nil || response.Type != "result" {
		if runErr != nil {
			return nil, nil, fmt.Errorf("claude: %w", runErr)
		}
		return nil, nil, errors.New("claude: no result")
	}
	if runErr != nil || response.IsError || response.Subtype != "success" {
		return nil, response.Models, fmt.Errorf("claude: %s: %s", response.Subtype, cut(response.Result, 200))
	}
	if len(response.Answer) == 0 || bytes.Equal(response.Answer, []byte("null")) {
		return nil, response.Models, errors.New("claude: no structured answer")
	}
	return response.Answer, response.Models, os.WriteFile(filepath.Join(runDir, "answer.json"), response.Answer, 0o644)
}
