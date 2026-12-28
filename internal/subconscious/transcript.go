package subconscious

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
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
	seen := map[string]bool{}
	var parts []string
	remaining, messages := 6000, 0
	reverseLines(*path, func(line []byte) bool {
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

// reverseLines reads a regular file back from its end, so quoting the latest
// messages need not scan or hold the full transcript. Others yield nothing.
func reverseLines(path string, yield func([]byte) bool) {
	file, err := os.OpenFile(path, readOnlyFlags, 0)
	if err != nil {
		return
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return
	}
	buf := make([]byte, 32*1024)
	var fragments [][]byte
	for end := info.Size(); end > 0; {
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
	parts       []stepPart
	boundary    bool
	work        workKind
	toolUses    []string // ids of the message's tool_use blocks, across its lines
}

func toolUseIDs(blocks []workBlock) []string {
	var ids []string
	for _, block := range blocks {
		if block.Type == "tool_use" && block.ID != "" {
			ids = append(ids, block.ID)
		}
	}
	return ids
}

func transcriptRoot() string {
	if root := os.Getenv("SUBCONSCIOUS_TRANSCRIPTS"); root != "" {
		return root
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".claude", "projects")
}

// readSteps returns every main-agent step under root with a time in [from, to),
// main thread and subagents alike, and an account of every line it did not
// return. A zero bound is open; with any bound set, a step without a time is
// left out. A step whose price cannot be established is returned unknown.
func readSteps(root string, from, to time.Time) ([]mainStep, stepCoverage, error) {
	book, err := readPrices()
	if err != nil {
		return nil, stepCoverage{}, err
	}
	steps, coverage := readStepsWith(root, from, to, book)
	return steps, coverage, nil
}

// skipCounts are the assistant lines not returned as steps, by reason.
type skipCounts struct {
	Synthetic     int `json:"synthetic"`
	Meta          int `json:"meta"`
	RepeatedID    int `json:"repeated_id"`
	Copied        int `json:"copied_from_parent_session"`
	Sidechain     int `json:"sidechain_in_main_file"`
	NoID          int `json:"no_message_id"`
	NoTimestamp   int `json:"no_timestamp"`
	OutsideWindow int `json:"outside_window"`
}

func (s skipCounts) total() int {
	return s.Synthetic + s.Meta + s.RepeatedID + s.Copied + s.Sidechain + s.NoID + s.NoTimestamp + s.OutsideWindow
}

// stepCoverage accounts for everything readSteps read: assistant lines seen
// equal steps returned plus the skipped lines.
type stepCoverage struct {
	MainFiles      int        `json:"main_files"`
	SubagentFiles  int        `json:"subagent_files"`
	Unreadable     []string   `json:"unreadable_files"`
	BadLines       int        `json:"unparsed_lines"`
	AssistantLines int        `json:"assistant_lines"`
	Steps          int        `json:"steps"`
	NoUsage        int        `json:"steps_without_usage"` // returned, with unknown cost
	Skipped        skipCounts `json:"skipped_assistant_lines"`
	mainPaths      []string

	readFiles int
	gaps      []stepGap
	from, to  time.Time
}

type stepGap struct {
	session string
	at      time.Time
	reason  string
}

func (c stepCoverage) incomplete() bool {
	return slices.ContainsFunc(c.gaps, func(gap stepGap) bool {
		return gap.at.IsZero() || (c.from.IsZero() || !gap.at.Before(c.from)) && (c.to.IsZero() || gap.at.Before(c.to))
	})
}

func discoverTranscripts(root string, coverage *stepCoverage) ([]string, map[string][]string) {
	var mains []string
	files := map[string][]string{}
	projects, err := os.ReadDir(root)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			coverage.Unreadable = append(coverage.Unreadable, root)
			coverage.gaps = append(coverage.gaps, stepGap{reason: "unreadable transcript directory"})
		}
		return mains, files
	}
	for _, project := range projects {
		path := filepath.Join(root, project.Name())
		if !project.IsDir() && project.Type()&os.ModeSymlink == 0 {
			continue
		}
		if !project.IsDir() {
			if info, err := os.Stat(path); err == nil && !info.IsDir() {
				continue
			}
		}
		entries, err := os.ReadDir(path)
		if err != nil {
			coverage.Unreadable = append(coverage.Unreadable, path)
			coverage.gaps = append(coverage.gaps, stepGap{reason: "unreadable transcript directory"})
			continue
		}
		for _, entry := range entries {
			dir := filepath.Join(path, entry.Name())
			if strings.HasSuffix(entry.Name(), ".jsonl") {
				mains = append(mains, dir)
				continue
			}
			if !entry.IsDir() {
				continue
			}
			_ = filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
				if err != nil {
					coverage.Unreadable = append(coverage.Unreadable, path)
					coverage.gaps = append(coverage.gaps, stepGap{session: entry.Name(), reason: "unreadable transcript"})
					return nil
				}
				if strings.HasPrefix(d.Name(), "agent-") && strings.HasSuffix(d.Name(), ".jsonl") {
					files[dir+".jsonl"] = append(files[dir+".jsonl"], path)
				}
				return nil
			})
		}
	}
	return mains, files
}

func readStepsWith(root string, from, to time.Time, book priceBook) ([]mainStep, stepCoverage) {
	return readStepsFrom(root, from, to, book, readTranscriptFile)
}

func readStepsFrom(root string, from, to time.Time, book priceBook, read func(string) transcriptFile) ([]mainStep, stepCoverage) {
	return readStepsFromContext(context.Background(), root, from, to, book, read)
}

func readStepsFromContext(ctx context.Context, root string, from, to time.Time, book priceBook, read func(string) transcriptFile) ([]mainStep, stepCoverage) {
	coverage := stepCoverage{Unreadable: []string{}, from: from, to: to}
	mains, subagents := discoverTranscripts(root, &coverage)
	coverage.mainPaths = mains
	coverage.MainFiles = len(mains)
	// A message ID is counted once per session, across its main and subagent
	// files. Main files go first, so a repeat in a subagent file is dropped.
	seen := map[string]map[string]int{} // message id → 1 + its index in steps; -1 when not returned
	seenIn := func(transcript string) map[string]int {
		if seen[transcript] == nil {
			seen[transcript] = map[string]int{}
		}
		return seen[transcript]
	}
	var steps []mainStep
	// A forked session's file opens with its parent's lines, each still naming
	// the parent. While the parent's own file is here they are counted there.
	sessions := map[string]bool{}
	for _, path := range mains {
		sessions[strings.TrimSuffix(filepath.Base(path), ".jsonl")] = true
	}
	for _, path := range mains {
		if ctx.Err() != nil {
			return steps, coverage
		}
		session := strings.TrimSuffix(filepath.Base(path), ".jsonl")
		steps = appendStepFile(ctx, read(path), path, path, session, false, from, to, book, seenIn(path), sessions, &coverage, steps)
	}
	transcripts := slices.Sorted(maps.Keys(subagents))
	for _, transcript := range transcripts {
		session := strings.TrimSuffix(filepath.Base(transcript), ".jsonl")
		for _, path := range subagents[transcript] {
			if ctx.Err() != nil {
				return steps, coverage
			}
			coverage.SubagentFiles++
			steps = appendStepFile(ctx, read(path), path, transcript, session, true, from, to, book, seenIn(transcript), sessions, &coverage, steps)
		}
	}
	slices.SortStableFunc(steps, func(x, y mainStep) int { return x.at.Compare(y.at) })
	return steps, coverage
}

// A transcript is decoded before pricing so dashboard validation can reuse it
// when the price card changes without reopening unchanged transcript files.
type transcriptRecord struct {
	line     transcriptLine
	bad      bool
	work     workKind
	toolUses []string
	usage    *stepUsage
	noUsage  bool
}

type transcriptFile struct {
	records []transcriptRecord
	err     error
}

func readTranscriptFile(path string) transcriptFile {
	return readTranscriptFileContext(context.Background(), path)
}

func readTranscriptFileContext(ctx context.Context, path string) transcriptFile {
	if err := ctx.Err(); err != nil {
		return transcriptFile{err: err}
	}
	info, err := os.Stat(path)
	if err != nil {
		return transcriptFile{err: err}
	}
	if !info.Mode().IsRegular() {
		return transcriptFile{err: errors.New("transcript is not a regular file")}
	}
	file, err := os.Open(path)
	if err != nil {
		return transcriptFile{err: err}
	}
	defer file.Close()
	closed := make(chan struct{})
	stop := context.AfterFunc(ctx, func() {
		_ = file.Close()
		close(closed)
	})
	defer func() {
		if !stop() {
			<-closed
		}
	}()
	var data transcriptFile
	reader := bufio.NewReaderSize(file, 1<<20)
	for {
		if err := ctx.Err(); err != nil {
			data.err = err
			return data
		}
		line, err := reader.ReadBytes('\n')
		if len(bytes.TrimSpace(line)) > 0 {
			var record transcriptRecord
			record.bad = json.Unmarshal(line, &record.line) != nil
			if record.bad {
				var stamp struct {
					Timestamp time.Time `json:"timestamp"`
				}
				_ = json.Unmarshal(line, &stamp)
				record.line.Timestamp = stamp.Timestamp
			}
			if !record.bad && record.line.Type == "assistant" && !record.line.IsMeta && record.line.Message.ID != "" && record.line.Message.Model != "<synthetic>" {
				var blocks []workBlock
				_ = json.Unmarshal(record.line.Message.Content, &blocks)
				record.work = classifyWork(blocks)
				record.toolUses = toolUseIDs(blocks)
				usage := bytes.TrimSpace(record.line.Message.Usage)
				record.noUsage = len(usage) == 0 || string(usage) == "null"
				record.usage = decodeStepUsage(usage)
			}
			record.line.Message.Content, record.line.Message.Usage = nil, nil
			if record.bad || record.line.Type == "assistant" || record.line.Type == "system" && record.line.Subtype == "compact_boundary" {
				data.records = append(data.records, record)
			}
		}
		if err != nil {
			if !errors.Is(err, io.EOF) {
				data.err = err
			}
			return data
		}
	}
}

// appendStepFile skips main-file sidechains: subagent steps use their own files.
func appendStepFile(ctx context.Context, data transcriptFile, path, transcript, session string, subagent bool, from, to time.Time, book priceBook, seen map[string]int, sessions map[string]bool, coverage *stepCoverage, steps []mainStep) []mainStep {
	bounded := !from.IsZero() || !to.IsZero()
	for _, record := range data.records {
		if ctx.Err() != nil {
			return steps
		}
		l := record.line
		if record.bad {
			coverage.BadLines++
			coverage.gaps = append(coverage.gaps, stepGap{session: session, at: l.Timestamp, reason: "unparsed transcript call"})
		} else {
			st := mainStep{session: session, transcript: transcript, cwd: l.Cwd, branch: l.GitBranch, at: l.Timestamp}
			if subagent {
				st.agentID = l.AgentID
			}
			inWindow := !bounded || !st.at.IsZero() && (from.IsZero() || !st.at.Before(from)) && (to.IsZero() || st.at.Before(to))
			copied := l.SessionID != "" && l.SessionID != session && sessions[l.SessionID]
			switch {
			case copied && l.Type == "assistant":
				coverage.AssistantLines++
				coverage.Skipped.Copied++
			case copied:
			case l.Type == "system" && l.Subtype == "compact_boundary":
				if inWindow {
					st.boundary = true
					steps = append(steps, st)
				}
			case l.Type == "assistant":
				coverage.AssistantLines++
				skip := &coverage.Skipped
				switch {
				case l.IsSidechain && !subagent:
					skip.Sidechain++
				case l.IsMeta:
					skip.Meta++
				case l.Message.Model == "<synthetic>":
					skip.Synthetic++
				case l.Message.ID == "":
					skip.NoID++
					coverage.gaps = append(coverage.gaps, stepGap{session: session, at: l.Timestamp, reason: "unparsed transcript call"})
				case seen[l.Message.ID] != 0: // the host writes one line per content block
					skip.RepeatedID++
					if i := seen[l.Message.ID] - 1; i >= 0 {
						steps[i].work = max(steps[i].work, record.work)
						steps[i].toolUses = append(steps[i].toolUses, record.toolUses...)
					}
				case bounded && st.at.IsZero():
					seen[l.Message.ID] = -1
					coverage.gaps = append(coverage.gaps, stepGap{session: session, reason: "untimed transcript call"})
					skip.NoTimestamp++
				case !inWindow:
					seen[l.Message.ID] = -1
					skip.OutsideWindow++
				default:
					seen[l.Message.ID] = len(steps) + 1
					st.work = record.work
					st.toolUses = slices.Clone(record.toolUses)
					if record.noUsage {
						coverage.NoUsage++
					}
					st.id, st.model = l.Message.ID, l.Message.Model
					st.cost, st.read, st.write, st.parts = priceStepUsage(l.Message.Model, l.Timestamp, record.usage, book)
					coverage.Steps++
					steps = append(steps, st)
				}
			}
		}
	}
	if data.err != nil {
		coverage.Unreadable = append(coverage.Unreadable, path)
		coverage.gaps = append(coverage.gaps, stepGap{session: session, reason: "unreadable transcript"})
	} else {
		coverage.readFiles++
	}
	return steps
}

// modelSpend is one row of the estimate report's per-model table. A step counts
// once under every model it billed; unknown means any of its calls on that
// model could not be priced.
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
		perModel, order := map[string]apiCost{}, []string{}
		for _, part := range st.parts {
			cost, ok := perModel[part.model]
			if !ok {
				order, cost = append(order, part.model), sumCosts()
			}
			perModel[part.model] = sumCosts(cost, part.cost)
		}
		for _, model := range order {
			row := byModel[model]
			if row == nil {
				row = &modelSpend{Model: model}
				byModel[model] = row
			}
			row.Steps++
			if cost := perModel[model]; cost.known {
				row.Priced++
				row.USD += cost.usd
			}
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
