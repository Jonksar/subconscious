package subconscious

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestBareClaudeTokenCommand(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell script fixture")
	}
	script := func(body string) string {
		path := filepath.Join(t.TempDir(), "token")
		if err := os.WriteFile(path, []byte("#!/bin/sh\n"+body+"\n"), 0700); err != nil {
			t.Fatal(err)
		}
		return path
	}
	t.Setenv(tokenCommandEnv, "")
	if token, err := bareClaudeToken(context.Background()); token != "" || err != nil {
		t.Fatalf("unset = %q, %v", token, err)
	}
	t.Setenv(tokenCommandEnv, script("echo test-token-123"))
	if token, err := bareClaudeToken(context.Background()); token != "test-token-123" || err != nil {
		t.Fatalf("token = %q, %v", token, err)
	}
	for name, value := range map[string]string{
		"relative": "token",
		"failing":  script("exit 3"),
		"empty":    script("true"),
		"two":      script("echo a b"),
		"nul":      script("printf 'a\\000b'"),
	} {
		t.Setenv(tokenCommandEnv, value)
		token, err := bareClaudeToken(context.Background())
		if err == nil || token != "" || strings.Contains(err.Error(), "test-token") {
			t.Errorf("%s: token %q, err %v", name, token, err)
		}
	}
}

func TestInventorTokenFailureDoesNotTripBudget(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell script fixture")
	}
	for _, tc := range []struct {
		stage string
		kind  string
		spent float64
	}{
		{"discovery", "failing", 0},
		{"writing", "failing", .001},
		{"evaluation", "failing", .002},
		{"discovery", "relative", 0},
		{"discovery", "missing", 0},
		{"discovery", "empty", 0},
		{"discovery", "malformed", 0},
		{"discovery", "nul", 0},
	} {
		t.Run(tc.stage+"/"+tc.kind, func(t *testing.T) {
			a, c := fixtureInventor(t)
			seedInventor(t, a, c)
			dir := t.TempDir()
			writeScript := func(name, body string) string {
				t.Helper()
				path := filepath.Join(dir, name)
				if err := os.WriteFile(path, []byte("#!/bin/sh\n"+body+"\n"), 0700); err != nil {
					t.Fatal(err)
				}
				return path
			}
			t.Setenv("TOKEN_STAGE_FILE", filepath.Join(dir, "stage"))
			t.Setenv("TOKEN_FAIL_STAGE", tc.stage)
			t.Setenv("CLAUDE_RESPONSE_DIR", dir)
			t.Setenv("PATH", dir)
			goodToken := writeScript("token", `stage=discovery
[ ! -f "$TOKEN_STAGE_FILE" ] || IFS= read -r stage < "$TOKEN_STAGE_FILE"
if [ "$stage" = "$TOKEN_FAIL_STAGE" ]; then
  printf '%s' secret-token-do-not-persist
  printf '%s' secret-token-do-not-persist >&2
  exit 3
fi
printf '%s' test-token-123`)
			command := goodToken
			switch tc.kind {
			case "relative":
				command = "relative-token"
			case "missing":
				command = filepath.Join(dir, "missing-token")
			case "empty":
				command = writeScript("empty-token", "exit 0")
			case "malformed":
				command = writeScript("malformed-token", "printf 'secret-token-do-not-persist second-token'")
			case "nul":
				command = writeScript("nul-token", "printf 'secret-token-do-not-persist\\000suffix'")
			}
			t.Setenv(tokenCommandEnv, command)
			for stage, answer := range map[string]string{
				"discovery":  `{"action":"new","lens":"local","proposal":"Check documented expiry."}`,
				"writing":    candidateMarkdown,
				"evaluation": goodTriggers,
			} {
				if err := writeJSON(filepath.Join(dir, stage+".json"), map[string]any{
					"type": "result", "subtype": "success", "result": answer,
					"modelUsage": map[string]any{c.Model: map[string]float64{"inputTokens": 1, "cacheReadInputTokens": 0, "cacheCreationInputTokens": 0, "outputTokens": 1, "costUSD": .001}},
				}); err != nil {
					t.Fatal(err)
				}
			}
			writeScript("claude", `[ "$ANTHROPIC_AUTH_TOKEN" = test-token-123 ] || exit 4
IFS= read -r prompt
case "$prompt" in
  'You propose '*) stage=discovery; next=writing ;;
  'Write one '*) stage=writing; next=evaluation ;;
  'Replay '*) stage=evaluation; next=done ;;
  *) exit 5 ;;
esac
printf '%s\n' "$next" > "$TOKEN_STAGE_FILE"
/bin/cat "$CLAUDE_RESPONSE_DIR/$stage.json"`)
			cli := func(args ...string) []byte {
				t.Helper()
				var out, stderr bytes.Buffer
				if code := a.run(args, nil, &out, &stderr); code != 0 {
					t.Fatalf("%v exited %d: %s", args, code, &stderr)
				}
				return out.Bytes()
			}
			var trial struct{ Status, Reason string }
			if err := json.Unmarshal(cli("inventor", "run"), &trial); err != nil {
				t.Fatal(err)
			}
			if trial.Status != "stopped" || !strings.Contains(trial.Reason, tokenCommandEnv) || strings.Contains(trial.Reason, "secret-token") {
				t.Fatalf("credential failure = %+v", trial)
			}
			var status struct {
				Status string
				Spent  float64 `json:"reserved_or_spent_usd"`
			}
			if err := json.Unmarshal(cli("inventor", "status"), &status); err != nil {
				t.Fatal(err)
			}
			wantStatus := "ready"
			if tc.spent > 0 {
				wantStatus = "paused_cooldown"
			}
			if status.Status != wantStatus || !near(status.Spent, tc.spent) {
				t.Fatalf("after failure: %+v, want %s and %g spend", status, wantStatus, tc.spent)
			}
			var utility utilityReport
			if err := json.Unmarshal(cli("utility", "show"), &utility); err != nil {
				t.Fatal(err)
			}
			if utility.Inventor.UnknownOwnCalls != 0 || !near(utility.Inventor.OwnCost, tc.spent) || len(utility.Unresolved) != 0 {
				t.Fatalf("after failure utility = %+v, unresolved %v", utility.Inventor, utility.Unresolved)
			}
			ledgerPath := filepath.Join(a.state, "ledger.jsonl")
			data, err := os.ReadFile(ledgerPath)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(data), "secret-token") || strings.Contains(string(data), "test-token-123") {
				t.Fatal("credential leaked into ledger")
			}
			var aged bytes.Buffer
			for _, line := range bytes.Split(bytes.TrimSpace(data), []byte("\n")) {
				var row map[string]any
				if err := json.Unmarshal(line, &row); err != nil {
					t.Fatal(err)
				}
				row["at"] = time.Now().Add(-2 * time.Minute).Unix()
				if err := json.NewEncoder(&aged).Encode(row); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.WriteFile(ledgerPath, aged.Bytes(), 0600); err != nil {
				t.Fatal(err)
			}
			t.Setenv(tokenCommandEnv, goodToken)
			t.Setenv("TOKEN_FAIL_STAGE", "")
			if err := a.recordDecision(io.Discard, fixtureEvidence(c.Incumbent, fmt.Sprintf("retry-%s-%s", tc.stage, tc.kind))); err != nil {
				t.Fatal(err)
			}
			var recovered struct {
				Trial struct{ Status string }
			}
			if err := json.Unmarshal(cli("inventor", "run"), &recovered); err != nil {
				t.Fatal(err)
			}
			if recovered.Trial.Status != "passed" {
				t.Fatalf("corrected credential did not recover: %+v", recovered)
			}
		})
	}
}
