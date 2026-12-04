package subconscious

// Wrong-path detection over Claude Code transcripts. This prices the work a
// main agent throws away (undone edits, re-edits after a failed check, work
// the user corrects) from the transcript's own per-message usage. Repair cost
// and its frequency are learned from data; nothing here is a constant ratio.
// The scan never calls a model and stores only classes, dollars, counts and
// hashed session IDs.

import (
	"bufio"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"math/rand"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
)

var (
	checkCommand   = regexp.MustCompile(`\b(go (test|vet|build)|make (test|check|lint|build)|(npm|pnpm|yarn) (test|run (test|lint|build|typecheck))|vitest|pytest|cargo (test|build|check)|tsc\b)`)
	revertCommand  = regexp.MustCompile(`\bgit\s+(revert|reset\s+--hard|checkout\s+--\s|restore\s)`)
	correctionText = regexp.MustCompile(`(?i)(^\s*(no|nope)\b[ ,.!]|that'?s (wrong|not (it|right|what))|not what i (asked|meant|wanted)|you (broke|missed|forgot)|\b(revert|undo) (that|this|it)\b|wrong (file|approach|assumption|direction)|still (broken|failing|wrong)|(doesn'?t|does not|didn'?t) work)`)
)

const outcomeSchema = 1

type transcriptStep struct {
	cost  *float64
	edits []transcriptEdit
}

type transcriptEdit struct{ file, old, new string }

type wrongSpan struct {
	Session string  `json:"session"` // sha256 prefix, never the raw ID
	Class   string  `json:"class"`
	Steps   int     `json:"steps"`
	USD     float64 `json:"usd"`
}

type transcriptScan struct {
	steps      []transcriptStep
	spans      []wrongSpan // cost filled after the scan
	spanRanges [][2]int
	unpriced   int
}

type classStats struct {
	Spans    int         `json:"spans"`
	Priced   int         `json:"priced_spans"`
	TotalUSD float64     `json:"total_usd"`
	Median   *float64    `json:"median_usd"`
	P90      *float64    `json:"p90_usd"`
	Mean     *float64    `json:"mean_usd"`
	MeanCI90 *[2]float64 `json:"mean_usd_ci90"`
	Note     string      `json:"note,omitempty"`
}

type outcomeReport struct {
	Schema           int                    `json:"schema"`
	Generated        time.Time              `json:"generated"`
	WindowDays       int                    `json:"window_days"`
	Sessions         int                    `json:"sessions_scanned"`
	PricedSessions   int                    `json:"sessions_fully_priced"`
	UnpricedMessages int                    `json:"unpriced_messages"`
	SessionCost      classStats             `json:"session_cost"`
	Classes          map[string]*classStats `json:"wrong_path_classes"`
	WrongPathShare   *float64               `json:"wrong_path_share"`
	SpansPerSession  *float64               `json:"spans_per_session"`
	Spans            []wrongSpan            `json:"spans"`
}

type transcriptUsage struct {
	Input         int64 `json:"input_tokens"`
	CacheRead     int64 `json:"cache_read_input_tokens"`
	CacheCreation int64 `json:"cache_creation_input_tokens"`
	Split         *struct {
		W5  int64 `json:"ephemeral_5m_input_tokens"`
		W60 int64 `json:"ephemeral_1h_input_tokens"`
	} `json:"cache_creation"`
	Output int64  `json:"output_tokens"`
	Tier   string `json:"service_tier"`
	Geo    string `json:"inference_geo"`
	Speed  string `json:"speed"`
}

type transcriptLine struct {
	Type      string    `json:"type"`
	Timestamp time.Time `json:"timestamp"`
	IsMeta    bool      `json:"isMeta"`
	Message   struct {
		ID      string           `json:"id"`
		Model   string           `json:"model"`
		Content json.RawMessage  `json:"content"`
		Usage   *transcriptUsage `json:"usage"`
	} `json:"message"`
}

type contentBlock struct {
	Type      string          `json:"type"`
	ID        string          `json:"id"`
	Name      string          `json:"name"`
	Input     json.RawMessage `json:"input"`
	ToolUseID string          `json:"tool_use_id"`
	IsError   *bool           `json:"is_error"`
	Text      string          `json:"text"`
}

// priceTranscriptUsage prices one assistant message, or returns nil when any
// part of its price cannot be established.
func priceTranscriptUsage(model string, at time.Time, u *transcriptUsage, book priceBook) *float64 {
	if u == nil {
		return nil
	}
	if u.Input == 0 && u.CacheRead == 0 && u.CacheCreation == 0 && u.Output == 0 {
		zero := 0.0 // local synthetic messages bill nothing
		return &zero
	}
	if (u.Tier != "" && u.Tier != "standard") || (u.Geo != "" && u.Geo != "global" && u.Geo != "not_available") || (u.Speed != "" && u.Speed != "standard") {
		return nil
	}
	w5, w60 := int64(0), int64(0)
	if u.CacheCreation > 0 {
		if u.Split == nil || u.Split.W5+u.Split.W60 != u.CacheCreation {
			return nil
		}
		w5, w60 = u.Split.W5, u.Split.W60
	}
	usd, _, err := priceAPICall(replayCall{Model: model, At: at, Input: &u.Input, Read: &u.CacheRead, Write5: &w5, Write60: &w60, Output: &u.Output}, book)
	if err != nil {
		return nil
	}
	return &usd
}

func scanTranscript(r io.Reader, session string, book priceBook) (transcriptScan, error) {
	var s transcriptScan
	reader := bufio.NewReaderSize(r, 1<<20)
	stepOf := map[string]int{}   // message ID -> step
	toolStep := map[string]int{} // tool_use ID -> step
	checks := map[string]bool{}  // tool_use IDs of check commands
	var failures []int           // steps whose check failed
	lastHuman := 0
	add := func(class string, from, to int) {
		if from < 0 || to < from {
			return
		}
		s.spans = append(s.spans, wrongSpan{Session: session, Class: class, Steps: to - from + 1})
		s.spanRanges = append(s.spanRanges, [2]int{from, to})
	}
	for {
		line, err := reader.ReadBytes('\n')
		if len(line) > 0 {
			var l transcriptLine
			if json.Unmarshal(line, &l) == nil {
				var blocks []contentBlock
				text := ""
				if json.Unmarshal(l.Message.Content, &blocks) != nil {
					_ = json.Unmarshal(l.Message.Content, &text)
				}
				switch l.Type {
				case "assistant":
					if l.Message.ID == "" {
						break
					}
					step, seen := stepOf[l.Message.ID]
					if !seen {
						step = len(s.steps)
						stepOf[l.Message.ID] = step
						cost := priceTranscriptUsage(l.Message.Model, l.Timestamp, l.Message.Usage, book)
						if cost == nil {
							s.unpriced++
						}
						s.steps = append(s.steps, transcriptStep{cost: cost})
					}
					for _, b := range blocks {
						if b.Type != "tool_use" {
							continue
						}
						toolStep[b.ID] = step
						var in struct {
							File    string `json:"file_path"`
							Old     string `json:"old_string"`
							New     string `json:"new_string"`
							Command string `json:"command"`
						}
						_ = json.Unmarshal(b.Input, &in)
						switch b.Name {
						case "Edit":
							e := transcriptEdit{in.File, in.Old, in.New}
							// An exact undo of an earlier edit in this session.
							for i := step; i >= 0; i-- {
								if j := slices.IndexFunc(s.steps[i].edits, func(p transcriptEdit) bool {
									return p.file == e.file && p.new != "" && p.new == e.old && p.old == e.new
								}); j >= 0 {
									add("undone_edit", i, step)
									break
								}
							}
							// A re-edit after a failed check of a file edited before that check.
							for _, f := range failures {
								for i := lastHuman; i < f; i++ {
									if slices.ContainsFunc(s.steps[i].edits, func(p transcriptEdit) bool { return p.file == e.file }) {
										add("fix_after_failed_check", i, step)
										failures = slices.DeleteFunc(failures, func(x int) bool { return x == f })
										break
									}
								}
							}
							s.steps[step].edits = append(s.steps[step].edits, e)
						case "Write":
							s.steps[step].edits = append(s.steps[step].edits, transcriptEdit{file: in.File})
						case "Bash":
							if checkCommand.MatchString(in.Command) {
								checks[b.ID] = true
							}
							// A revert counts only when it discards a file this turn edited.
							if revertCommand.MatchString(in.Command) {
								for i := lastHuman; i <= step; i++ {
									if slices.ContainsFunc(s.steps[i].edits, func(p transcriptEdit) bool {
										return p.file != "" && strings.Contains(in.Command, filepath.Base(p.file))
									}) {
										add("git_revert", i, step)
										break
									}
								}
							}
						}
					}
				case "user":
					human := !l.IsMeta && text != ""
					for _, b := range blocks {
						switch b.Type {
						case "tool_result":
							human = false
							if checks[b.ToolUseID] && b.IsError != nil && *b.IsError {
								failures = append(failures, toolStep[b.ToolUseID])
							}
						case "text":
							if !l.IsMeta && text == "" {
								text, human = b.Text, true
							}
						}
					}
					if human && !strings.HasPrefix(strings.TrimSpace(text), "<") {
						if len(s.steps) > lastHuman && correctionText.MatchString(text) {
							add("user_correction", lastHuman, len(s.steps)-1)
						}
						lastHuman = len(s.steps)
						failures = nil
					}
				}
			}
		}
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return s, err
		}
	}
	for i, r := range s.spanRanges {
		total, known := 0.0, true
		for _, step := range s.steps[r[0] : r[1]+1] {
			if step.cost == nil {
				known = false
				break
			}
			total += *step.cost
		}
		if known {
			s.spans[i].USD = total
		} else {
			s.spans[i].USD = math.NaN()
		}
	}
	return s, nil
}

func (s transcriptScan) cost() (float64, bool) {
	total := 0.0
	for _, step := range s.steps {
		if step.cost == nil {
			return 0, false
		}
		total += *step.cost
	}
	return total, true
}

// wrongCost is the cost of the union of wrong-path steps, so overlapping
// spans of different classes are counted once.
func (s transcriptScan) wrongCost() float64 {
	covered := map[int]bool{}
	total := 0.0
	for _, r := range s.spanRanges {
		for i := r[0]; i <= r[1]; i++ {
			if !covered[i] && s.steps[i].cost != nil {
				covered[i] = true
				total += *s.steps[i].cost
			}
		}
	}
	return total
}

func describe(values []float64) classStats {
	st := classStats{Priced: len(values)}
	if len(values) == 0 {
		return st
	}
	sorted := slices.Clone(values)
	slices.Sort(sorted)
	q := func(p float64) *float64 {
		v := sorted[int(math.Min(float64(len(sorted)-1), p*float64(len(sorted))))]
		return &v
	}
	st.Median, st.P90 = q(0.5), q(0.9)
	for _, v := range values {
		st.TotalUSD += v
	}
	mean := st.TotalUSD / float64(len(values))
	st.Mean = &mean
	if len(values) >= 2 {
		// Percentile bootstrap of the mean, seeded so reports are reproducible.
		rng := rand.New(rand.NewSource(1))
		means := make([]float64, 1000)
		for b := range means {
			sum := 0.0
			for range values {
				sum += values[rng.Intn(len(values))]
			}
			means[b] = sum / float64(len(values))
		}
		slices.Sort(means)
		st.MeanCI90 = &[2]float64{means[50], means[949]}
	}
	if len(values) < 10 {
		st.Note = "fewer than 10 priced spans"
	}
	return st
}

func transcriptRoot() string {
	if root := os.Getenv("SUBCONSCIOUS_TRANSCRIPTS"); root != "" {
		return root
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".claude", "projects")
}

func hashSession(path string) string {
	sum := sha256.Sum256([]byte(strings.TrimSuffix(filepath.Base(path), ".jsonl")))
	return hex.EncodeToString(sum[:6])
}

func (a app) measureOutcomes(days int, now time.Time) (outcomeReport, error) {
	report := outcomeReport{Schema: outcomeSchema, Generated: now.UTC(), WindowDays: days, Classes: map[string]*classStats{}}
	book, err := readPrices()
	if err != nil {
		return report, err
	}
	paths, err := filepath.Glob(filepath.Join(transcriptRoot(), "*", "*.jsonl"))
	if err != nil {
		return report, err
	}
	slices.Sort(paths)
	var sessionCosts []float64
	byClass := map[string][]float64{}
	totalCost, totalWrong, spans := 0.0, 0.0, 0
	for _, path := range paths {
		info, err := os.Stat(path)
		if err != nil || !info.Mode().IsRegular() || now.Sub(info.ModTime()) > time.Duration(days)*24*time.Hour {
			continue
		}
		file, err := os.Open(path)
		if err != nil {
			continue
		}
		s, err := scanTranscript(file, hashSession(path), book)
		file.Close()
		if err != nil || len(s.steps) == 0 {
			continue
		}
		report.Sessions++
		report.UnpricedMessages += s.unpriced
		for _, span := range s.spans {
			c := report.Classes[span.Class]
			if c == nil {
				c = &classStats{}
				report.Classes[span.Class] = c
			}
			c.Spans++
			if !math.IsNaN(span.USD) {
				byClass[span.Class] = append(byClass[span.Class], span.USD)
				report.Spans = append(report.Spans, span)
			}
		}
		if cost, ok := s.cost(); ok {
			report.PricedSessions++
			sessionCosts = append(sessionCosts, cost)
			totalCost += cost
			totalWrong += s.wrongCost()
			spans += len(s.spans)
		}
	}
	report.SessionCost = describe(sessionCosts)
	report.SessionCost.Spans = len(sessionCosts)
	for class, c := range report.Classes {
		described := describe(byClass[class])
		described.Spans = c.Spans
		*c = described
	}
	if totalCost > 0 {
		share := totalWrong / totalCost
		report.WrongPathShare = &share
	}
	if report.PricedSessions > 0 {
		rate := float64(spans) / float64(report.PricedSessions)
		report.SpansPerSession = &rate
	}
	return report, nil
}

func (a app) outcomesCLI(args []string, out io.Writer) error {
	days := 30
	if len(args) > 1 {
		return fmt.Errorf("usage: subconscious outcomes [DAYS]")
	}
	if len(args) == 1 {
		if _, err := fmt.Sscan(args[0], &days); err != nil || days < 1 || days > 365 {
			return fmt.Errorf("DAYS must be a whole number from 1 to 365")
		}
	}
	report, err := a.measureOutcomes(days, time.Now())
	if err != nil {
		return err
	}
	lock, err := a.lockState()
	if err != nil {
		return err
	}
	err = writeJSONAtomic(filepath.Join(a.state, "outcomes.json"), report)
	lock.Close()
	if err != nil {
		return err
	}
	report.Spans = nil // the cache keeps them; the console shows the summary
	return printJSON(out, report, "  ")
}
