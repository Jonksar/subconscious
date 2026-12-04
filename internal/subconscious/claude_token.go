package subconscious

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// Bare Claude ignores the user's login, so isolated writer calls need an API
// credential. SUBCONSCIOUS_CLAUDE_TOKEN_COMMAND names an executable (absolute
// path, no arguments, no shell) that prints one. The token reaches only the
// child's environment; it is never written to the ledger, state or logs.
const tokenCommandEnv = "SUBCONSCIOUS_CLAUDE_TOKEN_COMMAND"

func bareClaudeToken(ctx context.Context) (string, error) {
	command := os.Getenv(tokenCommandEnv)
	if command == "" {
		return "", nil
	}
	if !filepath.IsAbs(command) {
		return "", fmt.Errorf("%s must be an absolute path", tokenCommandEnv)
	}
	cmd := exec.CommandContext(ctx, command)
	hideWindow(cmd)
	cmd.Env = append(os.Environ(), "SUBCONSCIOUS=off", childEnv+"=1")
	data, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("%s failed", tokenCommandEnv)
	}
	token := strings.TrimSpace(string(data))
	if token == "" || strings.ContainsAny(token, " \t\r\n\x00") || len(token) > 4096 {
		return "", fmt.Errorf("%s did not print one token", tokenCommandEnv)
	}
	return token, nil
}
