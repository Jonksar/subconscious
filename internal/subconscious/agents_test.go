package subconscious

import (
	"slices"
	"strings"
	"testing"
)

func TestParseAgentFile(t *testing.T) {
	for _, tc := range []struct {
		name, text, body, when string
		words                  []string
		invalid                bool
	}{
		{name: "plain body", text: "Read history.\n", body: "Read history.\n"},
		{name: "unterminated is plain", text: "---\nwords: x\nRead history.", body: "---\nwords: x\nRead history."},
		{name: "leading delimiter must be exact", text: " ---\nwords: x\n---\nBody.", body: " ---\nwords: x\n---\nBody."},
		{name: "closing delimiter must be exact", text: "---\nwords: x\n ---\nBody.", body: "---\nwords: x\n ---\nBody."},
		{name: "front matter", text: "---\nwords: DEADLOCK, , ÕÕ, Rate Limit\nwhen:  A queue is used.  \nignored: value\n---\nRead history.\n", body: "Read history.\n", words: []string{"deadlock", "õõ", "rate limit"}, when: "A queue is used."},
		{name: "crlf", text: "---\r\nwords: FLAKY\r\nwhen: Uses a test.\r\n---\r\nRead history.\r\n", body: "Read history.\r\n", words: []string{"flaky"}, when: "Uses a test."},
		{name: "empty words allowed", text: "---\nwords: , ,\nwhen:\n---\nBody.", body: "Body."},
		{name: "unknown keys ignored", text: "---\nunknown: key\n---\nBody.", body: "Body."},
		{name: "retired interval key ignored", text: "---\nevery: 10\n---\nBody.", body: "Body."},
		{name: "invalid retired interval key ignored", text: "---\nevery: invalid\n---\nBody.", body: "Body."},
		{name: "unicode bounds", text: "---\nwords: " + strings.Repeat("õ", 40) + "\nwhen: " + strings.Repeat("õ", 400) + "\n---\nBody.", body: "Body.", words: []string{strings.Repeat("õ", 40)}, when: strings.Repeat("õ", 400)},
		{name: "empty body", text: " \n\t", invalid: true},
		{name: "front matter empty body", text: "---\nwords: fine\n---\n \n", invalid: true},
		{name: "words missing colon", text: "---\nwords\n---\nBody.", invalid: true},
		{name: "when missing colon", text: "---\nwhen\n---\nBody.", invalid: true},
		{name: "invalid unicode word", text: "---\nwords: " + string([]byte{255, 255}) + "\n---\nBody.", invalid: true},
		{name: "short word", text: "---\nwords: a\n---\nBody.", invalid: true},
		{name: "long word", text: "---\nwords: " + strings.Repeat("õ", 41) + "\n---\nBody.", invalid: true},
		{name: "many words", text: "---\nwords: " + strings.Repeat("okay,", 20) + "okay\n---\nBody.", invalid: true},
		{name: "long when", text: "---\nwhen: " + strings.Repeat("õ", 401) + "\n---\nBody.", invalid: true},
		{name: "carriage return when", text: "---\nwhen: one\rtwo\n---\nBody.", invalid: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := parseAgentFile(tc.text)
			if (err != nil) != tc.invalid {
				t.Fatalf("parseAgentFile() error = %v, want invalid %v", err, tc.invalid)
			}
			if err == nil && (got.Instructions != tc.body || got.When != tc.when || !slices.Equal(got.Words, tc.words)) {
				t.Fatalf("parseAgentFile() = %#v, want body %q, when %q, words %v", got, tc.body, tc.when, tc.words)
			}
		})
	}
}

func TestValidateTunedAgentFile(t *testing.T) {
	for _, tc := range []struct {
		text string
		ok   bool
	}{
		{"---\nwords:\nwhen: Uses a queue.\n---\nRead history.", true},
		{"---\r\nwords: deadlock\r\nwhen: Uses a queue.\r\n---\r\nRead history.", true},
		{"Read history.", false},
		{"---\nwords: deadlock\nwhen: Uses a queue.\nRead history.", false},
		{"---\nwhen: Uses a queue.\n---\nRead history.", false},
		{"---\nwords: deadlock\n---\nRead history.", false},
		{"---\nwords: deadlock\nwhen:\n---\nRead history.", false},
		{"---\nwords: deadlock\nwhen: Uses a queue.\n---\n", false},
	} {
		if _, err := parseAgentText(tc.text, true); (err == nil) != tc.ok {
			t.Errorf("parseAgentText(%q, true) error = %v, want valid %v", tc.text, err, tc.ok)
		}
	}
}

func TestActiveAgentsSkipsInvalidFrontMatter(t *testing.T) {
	dir := testAgentsDir(t)
	writeAgentFile(t, dir, "bad.md", "---\nwords: x\n---\nBody.")
	writeAgentFile(t, dir, "good.md", "---\nwords: FLAKY, test\nwhen: A test fails.\n---\nRead the logs.")
	agents, err := loadAgents(nil, false)
	if err != nil || len(agents) != 1 || agents[0].Name != "good" || agents[0].Instructions != "Read the logs." || agents[0].When != "A test fails." || !slices.Equal(agents[0].Words, []string{"flaky", "test"}) {
		t.Fatalf("loadAgents() = %#v, %v", agents, err)
	}
}
