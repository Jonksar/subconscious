package subconscious

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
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
	} {
		t.Setenv(tokenCommandEnv, value)
		token, err := bareClaudeToken(context.Background())
		if err == nil || token != "" || strings.Contains(err.Error(), "test-token") {
			t.Errorf("%s: token %q, err %v", name, token, err)
		}
	}
}
