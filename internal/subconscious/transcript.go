package subconscious

import (
	"bytes"
	"encoding/json"
	"os"
	"slices"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"
)

type transcriptAssistant struct {
	Type        string    `json:"type"`
	IsSidechain bool      `json:"isSidechain"`
	Timestamp   time.Time `json:"timestamp"`
	Message     struct {
		ID      string          `json:"id"`
		Content json.RawMessage `json:"content"`
	} `json:"message"`
}

func (r transcriptAssistant) mainAssistant() bool {
	return r.Type == "assistant" && !r.IsSidechain
}

func (r transcriptAssistant) text() string {
	var blocks []struct {
		Type  string          `json:"type"`
		Text  string          `json:"text"`
		Name  string          `json:"name"`
		Input json.RawMessage `json:"input"`
	}
	if json.Unmarshal(r.Message.Content, &blocks) != nil {
		var text string
		_ = json.Unmarshal(r.Message.Content, &text)
		return text
	}
	var text []string
	for _, block := range blocks {
		switch block.Type {
		case "text":
			if block.Text != "" {
				text = append(text, block.Text)
			}
		case "tool_use":
			text = append(text, block.Name+" "+cut(string(block.Input), 300))
		}
	}
	return strings.Join(text, "\n")
}

func recentWork(path *string) string {
	if path == nil || *path == "" {
		return ""
	}
	file, err := os.OpenFile(*path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return ""
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return ""
	}

	seen := map[string]bool{}
	var parts []string
	remaining, messages := 6000, 0
	reverseLines(file, info.Size(), func(line []byte) bool {
		var row transcriptAssistant
		if json.Unmarshal(line, &row) != nil || !row.mainAssistant() {
			return true
		}
		id := row.Message.ID
		if id == "" || !seen[id] {
			if messages == 15 {
				return false
			}
			messages++
			seen[id] = true
		}
		if text := row.text(); text != "" {
			if n := utf8.RuneCountInString(text); n > remaining {
				text = text[len(cut(text, n-remaining)):]
			}
			parts = append(parts, text)
			remaining -= utf8.RuneCountInString(text) + 1
		}
		return remaining > 0
	})
	slices.Reverse(parts)
	return strings.Join(parts, "\n")
}

// Read back from the end so a wake need not scan the full transcript.
func reverseLines(file *os.File, end int64, yield func([]byte) bool) {
	buf := make([]byte, 32*1024)
	var fragments [][]byte
	for end > 0 {
		start := max(0, end-int64(len(buf)))
		chunk := buf[:end-start]
		if _, err := file.ReadAt(chunk, start); err != nil {
			return
		}
		for {
			i := bytes.LastIndexByte(chunk, '\n')
			if i < 0 {
				fragments = append(fragments, bytes.Clone(chunk))
				break
			}
			line := chunk[i+1:]
			if len(fragments) != 0 {
				fragments = append(fragments, line)
				slices.Reverse(fragments)
				line = bytes.Join(fragments, nil)
				fragments = nil
			}
			if !yield(line) {
				return
			}
			chunk = chunk[:i]
		}
		end = start
	}
	slices.Reverse(fragments)
	yield(bytes.Join(fragments, nil))
}
