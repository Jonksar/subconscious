package subconscious

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"unicode"
	"unicode/utf8"
)

type sessionState struct {
	Turns    map[string]int  `json:"turns_by_agent"`
	Words    map[string]bool `json:"words"`
	LastStep float64         `json:"last_step,omitempty"`
}

// unknownStep is stored when a hook keeps its counters without checking the queue
// for expiry, so the file's modification time is not read as activity.
const unknownStep = -1

// quiet reports whether the session has been idle long enough to give up on the
// follow-ups queued in it. Prompt and tool hooks of the main agent write the
// activity file unless a read fails, so a session without one, or whose last step
// is unknown, counts as last active at its newest delivery.
func (s sessionState) quiet(now float64, queued []followup) bool {
	last := s.LastStep
	if last <= 0 {
		for _, f := range queued {
			last = max(last, f.Delivered)
		}
	}
	return last > 0 && now-last > followupIdle.Seconds()
}

type followup struct {
	Job       string  `json:"job"`
	Agent     string  `json:"agent"`
	Delivered float64 `json:"delivered"`
	TurnsLeft int     `json:"turns_left"`
	Tries     int     `json:"tries"`
}

func (a app) sessionPath(session string) string {
	return filepath.Join(a.state, "sessions", session+".json")
}

func (a app) readSession(session string) (sessionState, error) {
	state := sessionState{Words: map[string]bool{}}
	err := readJSONOptional(a.sessionPath(session), &state)
	if err == nil && state.LastStep == 0 {
		if info, statErr := os.Stat(a.sessionPath(session)); statErr == nil {
			state.LastStep = seconds(info.ModTime())
		}
	}
	if state.Words == nil {
		state.Words = map[string]bool{}
	}
	if state.Turns == nil {
		state.Turns = map[string]int{}
	}
	return state, err
}

func (a app) writeSession(session string, state sessionState) error {
	path := a.sessionPath(session)
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	return writeJSONAtomic(path, state)
}

func containsWord(text, word string) bool {
	boundary := func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) }
	for start := 0; start < len(text); {
		i := strings.Index(text[start:], word)
		if i < 0 {
			break
		}
		i += start
		left, _ := utf8.DecodeLastRuneInString(text[:i])
		right, _ := utf8.DecodeRuneInString(text[i+len(word):])
		if boundary(left) && boundary(right) {
			return true
		}
		start = i + 1
	}
	return false
}

func toolText(event hookEvent) string {
	var text strings.Builder
	remaining := 20000
	hasPart := false
	add := func(part string) {
		if remaining <= 0 {
			return
		}
		if hasPart {
			text.WriteByte(' ')
			remaining--
		}
		hasPart = true
		part = cut(part, remaining)
		text.WriteString(part)
		remaining -= utf8.RuneCountInString(part)
	}
	for _, raw := range []json.RawMessage{event.ToolName, event.ToolInput, event.ToolResponse} {
		if remaining <= 0 {
			break
		}
		if len(raw) == 0 {
			continue
		}
		if json.Valid(raw) {
			decoder := json.NewDecoder(bytes.NewReader(raw))
			decoder.UseNumber()
			var collect func()
			collect = func() {
				token, _ := decoder.Token()
				switch token := token.(type) {
				case json.Delim:
					for remaining > 0 && decoder.More() {
						if token == '{' {
							_, _ = decoder.Token() // Skip object keys.
						}
						collect()
					}
					if remaining > 0 {
						_, _ = decoder.Token()
					}
				case string:
					add(token)
				}
			}
			collect()
		} else {
			add(strings.NewReplacer(`\n`, " ", `\t`, " ", `\r`, " ", `\"`, " ").Replace(string(raw)))
		}
	}
	return strings.ToLower(text.String())
}
