package subconscious

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"text/tabwriter"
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
	file, err := os.OpenFile(*path, readOnlyFlags, 0)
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

type transcriptLine struct {
	Type        string    `json:"type"`
	Subtype     string    `json:"subtype"`
	Timestamp   time.Time `json:"timestamp"`
	IsMeta      bool      `json:"isMeta"`
	IsSidechain bool      `json:"isSidechain"`
	SessionID   string    `json:"sessionId"`
	AgentID     string    `json:"agentId"`
	Cwd         string    `json:"cwd"`
	GitBranch   string    `json:"gitBranch"`
	Message     struct {
		ID      string          `json:"id"`
		Model   string          `json:"model"`
		Content json.RawMessage `json:"content"`
		Usage   json.RawMessage `json:"usage"`
	} `json:"message"`
}

// call reports whether the line is a model call the host made. The host writes
// "<synthetic>" messages itself (limit notices, errors); no call was made.
func (l transcriptLine) call() bool {
	return l.Type == "assistant" && l.Message.ID != "" && l.Message.Model != "<synthetic>" && !l.IsMeta
}

// mainStep is one main-agent step: a model call by the main thread or by a
// subagent it delegated to, or a compaction boundary, which carries no cost.
type mainStep struct {
	session     string // the parent session, also for subagent steps
	transcript  string // the parent session's main transcript
	agentID     string // empty for the main thread
	id          string // message.id; empty for a boundary
	cwd, branch string
	at          time.Time
	model       string
	cost        apiCost
	read, write apiCost // main-model USD per token, as priceStep returns them
	boundary    bool
}

func transcriptRoot() string {
	if root := os.Getenv("SUBCONSCIOUS_TRANSCRIPTS"); root != "" {
		return root
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".claude", "projects")
}

// readSteps returns every priced main-agent step under root with a time in
// [from, to), main thread and subagents alike. A zero bound is open; with any
// bound set, a step without a time is left out.
func readSteps(root string, from, to time.Time) ([]mainStep, error) {
	book, err := readPrices()
	if err != nil {
		return nil, err
	}
	return readStepsWith(root, from, to, book)
}

func readStepsWith(root string, from, to time.Time, book priceBook) ([]mainStep, error) {
	mains, err := filepath.Glob(filepath.Join(root, "*", "*.jsonl"))
	if err != nil {
		return nil, err
	}
	subagents, err := filepath.Glob(filepath.Join(root, "*", "*", "subagents", "agent-*.jsonl"))
	if err != nil {
		return nil, err
	}
	// A message ID is counted once per session, across its main and subagent
	// files. Main files go first, so a repeat in a subagent file is dropped.
	seen := map[string]map[string]bool{}
	seenIn := func(transcript string) map[string]bool {
		if seen[transcript] == nil {
			seen[transcript] = map[string]bool{}
		}
		return seen[transcript]
	}
	var steps []mainStep
	for _, path := range mains {
		session := strings.TrimSuffix(filepath.Base(path), ".jsonl")
		steps = readStepFile(path, path, session, false, from, to, book, seenIn(path), steps)
	}
	for _, path := range subagents {
		dir := filepath.Dir(filepath.Dir(path)) // <project>/<session>
		transcript := dir + ".jsonl"
		steps = readStepFile(path, transcript, filepath.Base(dir), true, from, to, book, seenIn(transcript), steps)
	}
	slices.SortStableFunc(steps, func(x, y mainStep) int { return x.at.Compare(y.at) })
	return steps, nil
}

// readStepFile appends one transcript's steps. A main transcript's sidechain
// lines are skipped: subagent steps are read from their own files.
func readStepFile(path, transcript, session string, subagent bool, from, to time.Time, book priceBook, seen map[string]bool, steps []mainStep) []mainStep {
	file, err := os.Open(path)
	if err != nil {
		return steps
	}
	defer file.Close()
	reader := bufio.NewReaderSize(file, 1<<20)
	inWindow := func(at time.Time) bool {
		if from.IsZero() && to.IsZero() {
			return true
		}
		return !at.IsZero() && (from.IsZero() || !at.Before(from)) && (to.IsZero() || at.Before(to))
	}
	for {
		line, err := reader.ReadBytes('\n')
		var l transcriptLine
		if len(line) > 0 && json.Unmarshal(line, &l) == nil && (subagent || !l.IsSidechain) {
			st := mainStep{session: session, transcript: transcript, cwd: l.Cwd, branch: l.GitBranch, at: l.Timestamp}
			if subagent {
				st.agentID = l.AgentID
			}
			switch {
			case l.Type == "system" && l.Subtype == "compact_boundary":
				st.boundary = true
			case l.call() && !seen[l.Message.ID]: // the host writes one line per content block
				seen[l.Message.ID] = true
				st.id, st.model = l.Message.ID, l.Message.Model
				st.cost, st.read, st.write = priceStep(l.Message.Model, l.Timestamp, l.Message.Usage, book)
			default:
				st.at = time.Time{}
			}
			if (st.boundary || st.id != "") && inWindow(st.at) {
				steps = append(steps, st)
			}
		}
		if err != nil {
			return steps
		}
	}
}

// modelSpend is one row of the value report's per-model table.
type modelSpend struct {
	Model        string  `json:"model"`
	Steps        int     `json:"steps"`
	Priced       int     `json:"priced_steps"`
	UnknownShare float64 `json:"unknown_share"`
	USD          float64 `json:"priced_usd"`
}

func modelTable(steps []mainStep) []modelSpend {
	byModel := map[string]*modelSpend{}
	for _, st := range steps {
		if st.boundary {
			continue
		}
		row := byModel[st.model]
		if row == nil {
			row = &modelSpend{Model: st.model}
			byModel[st.model] = row
		}
		row.Steps++
		if st.cost.known {
			row.Priced++
			row.USD += st.cost.usd
		}
	}
	rows := make([]modelSpend, 0, len(byModel))
	for _, row := range byModel {
		row.UnknownShare = float64(row.Steps-row.Priced) / float64(row.Steps)
		rows = append(rows, *row)
	}
	slices.SortFunc(rows, func(x, y modelSpend) int { return strings.Compare(x.Model, y.Model) })
	return rows
}

func printModelTable(w io.Writer, rows []modelSpend) {
	table := tabwriter.NewWriter(w, 0, 0, 2, ' ', tabwriter.AlignRight)
	fmt.Fprintln(table, "MODEL\tSTEPS\tPRICED\tUNKNOWN\tUSD\t")
	for _, row := range rows {
		fmt.Fprintf(table, "%s\t%d\t%d\t%.0f%%\t%.2f\t\n", row.Model, row.Steps, row.Priced, 100*row.UnknownShare, row.USD)
	}
	table.Flush()
}
