package subconscious

// Value of a rule, estimated from logs alone. A rule is one sub-mind under one
// stimulus. Its utility per wake follows ACT-R's production utility U = P·G − C:
//
//	U = pNote · (pUsed·G − attention − judging) − research
//
// pNote, pUsed and every cost are measured per rule. G, the worth of one used
// note, starts as discarded main-agent work after a missed note minus the same
// after a used note. With enough random withholding, discarded work after
// withheld minus delivered notes replaces pUsed·G. Nothing is re-run and no model
// is called. Unknown prices stay unknown. The scan reads the host's transcripts
// by shape (messages, tool calls, results), so no task domain is assumed.

import (
	"bufio"
	"cmp"
	"crypto/sha256"
	"encoding/binary"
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

	"gonum.org/v1/gonum/stat"
	"gonum.org/v1/gonum/stat/distuv"
)

const (
	creditWindow  = 30 * time.Minute // a discard is credited to notes that arrived this long before it
	minExperience = 20               // wakes before a rule may be retired (XCS theta_del)
	priorStrength = 4.0              // pseudo-observations shrinking a rule's rates to the population's
	interval90    = 0.05             // tail mass on each side of every reported interval
)

var correctionText = regexp.MustCompile(`(?i)(^\s*(no|nope)\b[ ,.!]|that'?s (wrong|not (it|right|what))|not what i (asked|meant|wanted)|you (broke|missed|forgot)|\b(revert|undo) (that|this|it)\b|wrong (approach|assumption|direction|one)|still (broken|failing|wrong)|(doesn'?t|does not|didn'?t) work)`)

type apiCost struct {
	usd   float64
	known bool
}

func sumCosts(costs ...apiCost) apiCost {
	total := apiCost{known: true}
	for _, cost := range costs {
		if !cost.known || !(cost.usd >= 0) || math.IsInf(cost.usd, 0) {
			return apiCost{}
		}
		total.usd += cost.usd
	}
	if math.IsInf(total.usd, 0) {
		return apiCost{}
	}
	return total
}

func (c apiCost) scale(n float64) apiCost {
	return sumCosts(apiCost{usd: c.usd * n, known: c.known})
}

func (c apiCost) pointer() *float64 {
	if !c.known {
		return nil
	}
	return &c.usd
}

func meanCost(costs []apiCost) apiCost {
	if len(costs) == 0 {
		return apiCost{}
	}
	return sumCosts(costs...).scale(1 / float64(len(costs)))
}

// A step is one main-agent message; a discard is a run of steps whose result
// was thrown away: corrected by the user, or undone by the agent itself.
type step struct {
	at          time.Time
	cost        apiCost
	read, write apiCost // main-model USD per token, for attention cost
	writes      []change
}

type change struct{ target, old, new string }

type discard struct {
	Class    string `json:"class"`
	from, to int
}

type session struct {
	steps    []step
	discards []discard
}

type contentBlock struct {
	Type      string          `json:"type"`
	ID        string          `json:"id"`
	Name      string          `json:"name"`
	Input     json.RawMessage `json:"input"`
	Text      string          `json:"text"`
	ToolUseID string          `json:"tool_use_id"`
	IsError   bool            `json:"is_error"`
}

// tokenCounts is the token usage of one billed model call.
type tokenCounts struct {
	Input   *int64 `json:"input_tokens"`
	Read    int64  `json:"cache_read_input_tokens"`
	Created *int64 `json:"cache_creation_input_tokens"`
	Split   *struct {
		W5  int64 `json:"ephemeral_5m_input_tokens"`
		W60 int64 `json:"ephemeral_1h_input_tokens"`
	} `json:"cache_creation"`
	Output *int64 `json:"output_tokens"`
	Tier   string `json:"service_tier"`
	Geo    string `json:"inference_geo"`
	Speed  string `json:"speed"`
}

// usageIteration is one billed call inside a step: a "message" iteration on
// the step's model, or an "advisor_message" on its own model.
type usageIteration struct {
	tokenCounts
	Type  string `json:"type"`
	Model string `json:"model"`
}

// stepPart is the share of a step billed to one model.
type stepPart struct {
	model string
	cost  apiCost
}

// priceStep prices one message from its own usage, or returns unknown when any
// part of the price cannot be established. When the usage lists iterations,
// the cost is the sum over them, each at its own model; the "message"
// iterations must add up to the top-level usage. read and write stay the
// step's own model's rates, from the top-level usage.
func priceStep(model string, at time.Time, raw json.RawMessage, book priceBook) (apiCost, apiCost, apiCost, []stepPart) {
	var u struct {
		tokenCounts
		Iterations []usageIteration `json:"iterations"`
	}
	if len(raw) == 0 || json.Unmarshal(raw, &u) != nil {
		return apiCost{}, apiCost{}, apiCost{}, []stepPart{{model: model}}
	}
	cost, read, write := priceTokens(model, at, u.tokenCounts, book)
	if len(u.Iterations) == 0 {
		return cost, read, write, []stepPart{{model: model, cost: cost}}
	}
	parts := make([]stepPart, len(u.Iterations))
	var input, output, cacheRead, created int64
	for i, it := range u.Iterations {
		parts[i].model = cmp.Or(it.Model, model)
		if it.Type == "message" {
			if it.Input == nil || it.Output == nil || it.Created == nil {
				cost = apiCost{}
				continue
			}
			input, output, cacheRead, created = input+*it.Input, output+*it.Output, cacheRead+it.Read, created+*it.Created
		}
	}
	if u.Input == nil || u.Output == nil || input != *u.Input || output != *u.Output || cacheRead != u.Read || u.Created == nil || created != *u.Created {
		cost = apiCost{} // the iterations do not account for the usage: never guess
	}
	if !cost.known {
		return apiCost{}, read, write, parts
	}
	total := sumCosts()
	for i, it := range u.Iterations {
		parts[i].cost, _, _ = priceTokens(parts[i].model, at, it.tokenCounts, book)
		total = sumCosts(total, parts[i].cost)
	}
	return total, read, write, parts
}

// priceTokens prices one billed call at model, or returns unknown.
func priceTokens(model string, at time.Time, u tokenCounts, book priceBook) (apiCost, apiCost, apiCost) {
	if u.Input == nil || u.Output == nil {
		return apiCost{}, apiCost{}, apiCost{}
	}
	standard := func(v string, ok ...string) bool { return v == "" || slices.Contains(ok, v) }
	var created, w5, w60 int64
	if u.Created != nil {
		created = *u.Created
	}
	if u.Split != nil {
		w5, w60 = u.Split.W5, u.Split.W60
	}
	if !standard(u.Tier, "standard") || !standard(u.Geo, "global", "not_available") || !standard(u.Speed, "standard") || w5+w60 != created {
		return apiCost{}, apiCost{}, apiCost{}
	}
	usd, rate, err := priceAPICall(replayCall{Model: model, At: at, Input: u.Input, Read: &u.Read, Write5: &w5, Write60: &w60, Output: u.Output}, book)
	if err != nil {
		return apiCost{}, apiCost{}, apiCost{}
	}
	write := apiCost{}
	switch {
	case w5 > 0 && w60 == 0:
		write = apiCost{usd: rate.CacheWrite / 1e6, known: true}
	case w60 > 0 && w5 == 0:
		write = apiCost{usd: *rate.CacheWrite1h / 1e6, known: true}
	case u.Created != nil && *u.Created == 0:
		write = apiCost{usd: rate.Input / 1e6, known: true}
	}
	return apiCost{usd: usd, known: true}, apiCost{usd: rate.CacheRead / 1e6, known: true}, write
}

func scanSession(r io.Reader, book priceBook) (session, error) {
	var s session
	reader := bufio.NewReaderSize(r, 1<<20)
	stepOf := map[string]int{}
	type pendingChange struct {
		step   int
		change change
	}
	pending := map[string]*pendingChange{}
	turn := 0 // first step of the current human turn
	add := func(class string, from, to int) {
		s.discards = append(s.discards, discard{Class: class, from: from, to: to})
	}

	for {
		line, err := reader.ReadBytes('\n')
		var l transcriptLine
		if len(line) > 0 && json.Unmarshal(line, &l) == nil && !l.IsSidechain {
			var blocks []contentBlock
			text := ""
			if json.Unmarshal(l.Message.Content, &blocks) != nil {
				_ = json.Unmarshal(l.Message.Content, &text)
			}
			switch {
			case l.call():
				i, seen := stepOf[l.Message.ID]
				if !seen { // the host writes one line per content block
					i = len(s.steps)
					stepOf[l.Message.ID] = i
					cost, read, write, _ := priceStep(l.Message.Model, l.Timestamp, l.Message.Usage, book)
					s.steps = append(s.steps, step{at: l.Timestamp, cost: cost, read: read, write: write})
				}
				for _, b := range blocks {
					if b.Type != "tool_use" || b.Name != "Edit" || b.ID == "" {
						continue
					}
					if _, seen := pending[b.ID]; seen {
						continue
					}
					var in struct {
						Target string  `json:"file_path"`
						Old    *string `json:"old_string"`
						New    *string `json:"new_string"`
					}
					if json.Unmarshal(b.Input, &in) != nil || in.Target == "" || in.Old == nil || in.New == nil {
						continue
					}
					c := change{target: in.Target, old: *in.Old, new: *in.New}
					pending[b.ID] = &pendingChange{step: i, change: c}
				}
			case l.Type == "user":
				toolResult := false
				for _, b := range blocks {
					if b.Type == "text" && text == "" {
						text = b.Text
					}
					if b.Type != "tool_result" {
						continue
					}
					toolResult = true
					p := pending[b.ToolUseID]
					if p == nil {
						continue
					}
					pending[b.ToolUseID] = nil
					if b.IsError {
						continue
					}
					i, c := p.step, p.change
					for j := i; j >= 0 && c.old != ""; j-- { // exactly reverses an earlier write
						if slices.ContainsFunc(s.steps[j].writes, func(p change) bool {
							return p.target == c.target && p.new == c.old && p.old == c.new
						}) {
							add("undone", j, i)
							break
						}
					}
					s.steps[i].writes = append(s.steps[i].writes, c)
				}
				if !l.IsMeta && !toolResult && text != "" && !strings.HasPrefix(strings.TrimSpace(text), "<") {
					if len(s.steps) > turn && correctionText.MatchString(text) {
						add("corrected", turn, len(s.steps)-1)
					}
					turn = len(s.steps)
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
	return s, nil
}

// cost sums steps [from, to), counting each step once across calls that share
// seen. An unpriced step makes the sum unknown.
func (s session) cost(from, to int, seen map[int]bool) apiCost {
	total := sumCosts()
	for i := from; i < to; i++ {
		if seen == nil || !seen[i] {
			total = sumCosts(total, s.steps[i].cost)
		}
		if seen != nil {
			seen[i] = true
		}
	}
	return total
}

// after reports what followed a note delivered at t: the dollars of discarded
// work whose end falls inside the credit window, and the attention the note's
// tokens cost (initial input, then a cache read on every later step).
func (s session) after(t time.Time, tokens float64) (discarded, attention apiCost) {
	for i, st := range s.steps {
		if st.at.IsZero() || i > 0 && st.at.Before(s.steps[i-1].at) {
			return apiCost{}, apiCost{}
		}
	}
	i, _ := slices.BinarySearchFunc(s.steps, t, func(st step, t time.Time) int { return st.at.Compare(t) })
	if t.IsZero() || i == len(s.steps) {
		return apiCost{}, apiCost{}
	}
	attention = s.steps[i].write.scale(tokens)
	for _, st := range s.steps[i+1:] {
		attention = sumCosts(attention, st.read.scale(tokens))
	}
	if !attention.known {
		return apiCost{}, attention
	}
	discarded = sumCosts()
	seen := map[int]bool{}
	for _, d := range s.discards {
		if end := s.steps[d.to].at; d.to >= i && !end.After(t.Add(creditWindow)) {
			discarded = sumCosts(discarded, s.cost(max(d.from, i), d.to+1, seen))
		}
	}
	return discarded, attention
}

type estimate struct {
	N    int      `json:"n"`
	Mean *float64 `json:"mean"`
	Lo   *float64 `json:"lo"`
	Hi   *float64 `json:"hi"`
}

// meanOf is a mean with a seeded percentile-bootstrap interval.
func meanOf(x []float64, weights ...[]float64) estimate {
	e := estimate{N: len(x)}
	if len(x) == 0 {
		return e
	}
	w := make([]float64, len(x))
	for i := range w {
		w[i] = 1
		if len(weights) > 0 {
			w[i] = weights[0][i]
		}
	}
	m := stat.Mean(x, w)
	e.Mean = &m
	if len(x) > 1 {
		rng, means := rand.New(rand.NewSource(1)), make([]float64, 2000)
		for b := range means {
			total := 0.0
			for range x {
				i := rng.Intn(len(x))
				means[b], total = means[b]+w[i]*x[i], total+w[i]
			}
			means[b] /= total
		}
		slices.Sort(means)
		e.Lo, e.Hi = &means[int(interval90*2000)], &means[int((1-interval90)*2000)-1]
	}
	return e
}

// betaRate is a Beta posterior for k successes in n trials, shrunk toward prior.
func betaRate(k, n int, prior float64) [3]float64 {
	prior, k = min(max(prior, .01), .99), min(max(k, 0), n)
	b := distuv.Beta{Alpha: float64(k) + priorStrength*prior, Beta: float64(n-k) + priorStrength*(1-prior)}
	return [3]float64{b.Quantile(interval90), b.Mean(), b.Quantile(1 - interval90)}
}

type ruleValue struct {
	Agent     string      `json:"sub_mind"`
	Stimulus  string      `json:"stimulus"`
	Wakes     int         `json:"wakes"`
	Notes     int         `json:"notes"`
	Judged    int         `json:"judged"`
	Used      int         `json:"used"`
	PNote     [3]float64  `json:"p_note"`
	PUsed     [3]float64  `json:"p_used_given_note"`
	Research  *float64    `json:"research_usd_per_wake"`
	Attention *float64    `json:"attention_usd_per_note"`
	Judging   *float64    `json:"judging_usd_per_note"`
	BreakEven *float64    `json:"break_even_usd_per_used_note"`
	Utility   *[3]float64 `json:"utility_usd_per_wake"`
	Call      string      `json:"call"`              // keep, retire, explore
	Need      float64     `json:"need_for_learning"` // scales how many of this rule's notes are withheld
	Wake      float64     `json:"wake_share"`        // share of this rule's stimuli that wake it
	research  []apiCost
	attention []apiCost
	judging   []apiCost
}

type valueReport struct {
	Generated         time.Time            `json:"generated"`
	Days              int                  `json:"window_days"`
	CreditMinutes     float64              `json:"credit_window_minutes"`
	Sessions          int                  `json:"sessions_scanned"`
	PricedSessions    int                  `json:"sessions_fully_priced"`
	SessionUSD        estimate             `json:"session_usd"`
	Models            []modelSpend         `json:"models"`
	Coverage          stepCoverage         `json:"coverage"`
	Discards          map[string]*estimate `json:"discarded_work_usd"`
	DiscardedShare    *float64             `json:"discarded_share_of_spend"`
	Basis             string               `json:"note_value_basis"`
	AfterMissed       estimate             `json:"discarded_usd_without_note"`
	AfterUsed         estimate             `json:"discarded_usd_with_note"`
	NoteValue         estimate             `json:"note_value_usd"`
	FollowedWithheld  estimate             `json:"agent_did_it_anyway_when_withheld"`
	FollowedDelivered estimate             `json:"agent_did_it_when_delivered"`
	UtilityPerWake    *float64             `json:"utility_usd_per_wake"` // wake-weighted mean over valued rules
	Rules             []*ruleValue         `json:"rules"`
	Unknown           []string             `json:"unknown,omitempty"`
}

func repriceHistoricalCall(c pricedCall, book priceBook, at time.Time, log string) pricedCall {
	if c.USD == nil {
		if c.Identity == "rejected" || c.Identity == "different" || c.Model != "" && c.Model != c.Requested {
			return c
		}
		if log != "" {
			if _, err := os.Stat(log); err == nil {
				pricedAt := at
				if !c.PricedAt.IsZero() {
					pricedAt = c.PricedAt
				}
				proof := codexBill(log, c.Requested, nil, book, pricedAt)
				if proof.Identity == "rejected" || proof.Identity == "different" {
					return c
				}
			} else if !os.IsNotExist(err) {
				return c
			}
		}
	}
	return repriceCall(c, book, at)
}

func known(calls []pricedCall, book priceBook, at time.Time, log string) apiCost {
	if len(calls) == 0 {
		return apiCost{}
	}
	total := sumCosts()
	for _, c := range calls {
		c = repriceHistoricalCall(c, book, at, log)
		if c.USD == nil || c.Rate == nil || c.Rate.Basis != "api" {
			return apiCost{}
		}
		total = sumCosts(total, apiCost{usd: *c.USD, known: true})
	}
	return total
}

func (a app) measureValue(days int, now time.Time) (valueReport, error) {
	report := valueReport{Generated: now.UTC(), Days: days, CreditMinutes: creditWindow.Minutes(), Discards: map[string]*estimate{}}
	book, err := readPrices()
	if err != nil {
		return report, err
	}
	rows, err := a.readLedger()
	if err != nil {
		return report, err
	}
	// 1. Spend and discarded work in every recent session. Spend counts every
	// main-agent step, subagents included; discards and attention follow the
	// main thread, which is the one that reads a note.
	start := now.Add(-time.Duration(days) * 24 * time.Hour)
	inWindow, coverage, err := readStepsWith(transcriptRoot(), start, now.Add(time.Nanosecond), book)
	if err != nil {
		return report, err
	}
	report.Models, report.Coverage = modelTable(inWindow), coverage
	bySession := map[string][]mainStep{}
	for _, st := range inWindow {
		if !st.boundary {
			bySession[st.transcript] = append(bySession[st.transcript], st)
		}
	}
	paths := make([]string, 0, len(bySession))
	for path := range bySession {
		paths = append(paths, path)
	}
	slices.Sort(paths)
	sessions, byClass := map[string]session{}, map[string][]float64{}
	var sessionUSD []float64
	spend, discarded := sumCosts(), sumCosts()
	for _, path := range paths {
		total, fullyTimed := sumCosts(), !coverage.untimed[path] // an untimed step may fall in the window
		for _, st := range bySession[path] {
			total = sumCosts(total, st.cost)
		}
		report.Sessions++
		var s session
		if file, err := os.Open(path); err == nil {
			s, err = scanSession(file, book)
			file.Close()
			if err != nil { // a session read only in part is not priced
				s, fullyTimed = session{}, false
			}
		}
		if len(s.steps) > 0 {
			sessions[path] = s
		}
		window := session{}
		positions := make([]int, len(s.steps))
		for i, st := range s.steps {
			positions[i] = -1
			if st.at.IsZero() {
				fullyTimed = false
				continue
			}
			if st.at.Before(start) || st.at.After(now) {
				continue
			}
			positions[i] = len(window.steps)
			window.steps = append(window.steps, st)
		}
		for _, d := range s.discards {
			if end := s.steps[d.to].at; end.IsZero() || end.Before(start) || end.After(now) {
				continue
			}
			from, to := -1, 0
			for _, i := range positions[d.from : d.to+1] {
				if i >= 0 {
					if from < 0 {
						from = i
					}
					to = i + 1
				}
			}
			if from < 0 {
				continue
			}
			window.discards = append(window.discards, discard{Class: d.Class, from: from, to: to - 1})
			if cost := window.cost(from, to, nil); fullyTimed && cost.known {
				byClass[d.Class] = append(byClass[d.Class], cost.usd)
			}
		}
		if fullyTimed && total.known {
			sessionUSD = append(sessionUSD, total.usd)
			spend = sumCosts(spend, total)
			seen := map[int]bool{}
			for _, d := range window.discards {
				discarded = sumCosts(discarded, window.cost(d.from, d.to+1, seen))
			}
		}
	}
	report.PricedSessions, report.SessionUSD = len(sessionUSD), meanOf(sessionUSD)
	for class, usd := range byClass {
		e := meanOf(usd)
		report.Discards[class] = &e
	}
	if spend.known && discarded.known && spend.usd > 0 {
		share := discarded.usd / spend.usd
		report.DiscardedShare = &share
	}
	// 2. Join the ledger's notes to what followed them.
	type costAttempt struct {
		calls    []pricedCall
		finished bool
		at       time.Time
	}
	type job struct {
		rule       *ruleValue
		transcript string
		started    time.Time
		log        string
		research   []apiCost
		tokens     float64
		at         float64 // delivery, or expiry for a note that never arrived
		delivered  bool
		fate       string  // used, missed, ignored
		held       float64 // probability with which this note could have been withheld
		withheld   bool
		followed   *bool // did the agent end up doing what the note said
		judging    map[string]costAttempt
		binding    map[string]costAttempt
	}
	jobs, rules := map[string]*job{}, map[string]*ruleValue{}
	since := float64(now.Add(-time.Duration(days) * 24 * time.Hour).Unix())
	for index, row := range rows {
		j := jobs[row.Job]
		switch {
		case row.Event == "started" && row.At >= since:
			stimulus := ruleStimulus(row.Stimulus, row.Word)
			key := row.Agent + "\x00" + stimulus
			if rules[key] == nil {
				rules[key] = &ruleValue{Agent: row.Agent, Stimulus: stimulus}
			}
			rules[key].Wakes++
			j := &job{rule: rules[key], transcript: row.Transcript, started: dashboardTime(row.At)}
			if row.Job != "" && row.Job == safeSession(row.Job) {
				j.log = filepath.Join(a.state, "runs", row.Job, "codex.log")
			}
			jobs[row.Job] = j
		case j == nil:
		case row.Event == "finished":
			j.tokens = float64(len(row.Note)) / 4
			calls := row.Calls
			if len(calls) == 0 && row.InputTokens != nil && row.CachedTokens != nil && row.OutputTokens != nil &&
				*row.CachedTokens >= 0 && *row.InputTokens >= *row.CachedTokens && *row.OutputTokens >= 0 {
				// Runs logged before per-call bills carry their usage on the row.
				calls = []pricedCall{{Requested: row.Model, Usage: &tokenUsage{Input: *row.InputTokens - *row.CachedTokens,
					CacheRead: *row.CachedTokens, Output: *row.OutputTokens}}}
			}
			j.research = append(j.research, known(calls, book, j.started, j.log))
		case row.Event == "delivered" && !j.delivered: // a note delivered again is still one note
			j.rule.Notes++
			j.at, j.delivered, j.held = row.At, true, row.WithholdP
		case row.Event == "withheld":
			j.rule.Notes++
			j.at, j.withheld, j.held = row.At, true, row.WithholdP
		case row.Event == "checked" && row.Verdict != "unclear":
			followed := row.Verdict == "used"
			j.followed = &followed
		case row.Event == "expired":
			j.at, j.fate = row.At, "missed"
		case (row.Event == "utility_attempt_started" || row.Event == "utility_attempt_finished") && (row.Phase == "judge" || row.Phase == "binding"):
			attempts := &j.judging
			if row.Phase == "binding" {
				attempts = &j.binding
			}
			if *attempts == nil {
				*attempts = map[string]costAttempt{}
			}
			id := row.Attempt
			if id == "" {
				id = fmt.Sprintf("legacy:%d", index)
			}
			attempt := (*attempts)[id]
			if !attempt.finished {
				if row.Event == "utility_attempt_started" && row.At > 0 && attempt.at.IsZero() {
					attempt.at = dashboardTime(row.At)
				}
				attempt.calls, attempt.finished = row.Calls, row.Event == "utility_attempt_finished"
				if attempt.finished && attempt.at.IsZero() {
					attempt.at = j.started
				}
				(*attempts)[id] = attempt
			}
		case row.Event == "reviewed" && row.Verdict != "unclear":
			j.rule.Judged++
			j.fate = "ignored"
			followed := row.Verdict == "used"
			j.followed = &followed
			if row.Verdict == "used" {
				j.rule.Used++
				j.fate = "used"
			} else if row.Cause == "unseen" || row.Cause == "late" {
				j.fate = "missed"
			}
		}
	}
	var missed, used []float64
	var held, shown, followedHeld, followedShown [2][]float64 // values, inverse-probability weights
	add := func(group *[2][]float64, value, probability float64) {
		group[0], group[1] = append(group[0], value), append(group[1], 1/probability)
	}
	for _, j := range jobs {
		research := apiCost{}
		if len(j.research) > 0 {
			research = sumCosts(j.research...)
		}
		for _, attempt := range j.binding {
			cost := apiCost{}
			if attempt.finished {
				log := ""
				if j.log != "" {
					log = filepath.Join(filepath.Dir(j.log), "binding", "codex.log")
				}
				cost = known(attempt.calls, book, attempt.at, log)
			}
			research = sumCosts(research, cost)
		}
		j.rule.research = append(j.rule.research, research)
		if (j.delivered || j.withheld) && len(j.judging) > 0 {
			total := sumCosts()
			for _, attempt := range j.judging {
				cost := apiCost{}
				if attempt.finished {
					cost = known(attempt.calls, book, attempt.at, "")
				}
				total = sumCosts(total, cost)
			}
			j.rule.judging = append(j.rule.judging, total)
		}
		if j.followed != nil && j.held > 0 { // randomised: every note here had a known chance of either arm
			value := 0.0
			if *j.followed {
				value = 1
			}
			if j.withheld {
				add(&followedHeld, value, j.held)
			} else {
				add(&followedShown, value, 1-j.held)
			}
		}
		s, ok := sessions[j.transcript]
		if !ok || j.at == 0 {
			if j.delivered {
				j.rule.attention = append(j.rule.attention, apiCost{})
			}
			continue
		}
		discarded, attention := s.after(time.Unix(0, int64(j.at*1e9)), j.tokens)
		if j.delivered {
			j.rule.attention = append(j.rule.attention, attention)
		}
		if !discarded.known || !attention.known {
			continue
		}
		usd := discarded.usd
		switch {
		case j.withheld:
			add(&held, usd, j.held)
		case j.delivered && j.held > 0:
			add(&shown, usd, 1-j.held)
		}
		switch j.fate {
		case "missed":
			missed = append(missed, usd)
		case "used":
			used = append(used, usd)
		}
	}
	// 3. G: what a note is worth. With enough withheld notes it is the randomised
	// contrast withheld − delivered, per delivered note. Until then it is the
	// natural contrast missed − used, per used note, which can be biased.
	report.FollowedWithheld, report.FollowedDelivered = meanOf(followedHeld[0], followedHeld[1]), meanOf(followedShown[0], followedShown[1])
	before, after, perUsed := meanOf(missed), meanOf(used), true
	report.Basis = "observational: missed minus used, per used note"
	if len(held[0]) >= minExperience && len(shown[0]) >= minExperience {
		before, after, perUsed = meanOf(held[0], held[1]), meanOf(shown[0], shown[1]), false
		report.Basis = "randomised: withheld minus delivered, per delivered note"
	}
	report.AfterMissed, report.AfterUsed = before, after
	g := estimate{N: min(before.N, after.N)}
	if before.Lo != nil && after.Lo != nil {
		m, lo, hi := *before.Mean-*after.Mean, *before.Lo-*after.Hi, *before.Hi-*after.Lo
		g.Mean, g.Lo, g.Hi = &m, &lo, &hi
	} else {
		report.Unknown = append(report.Unknown, "used-note value: needs at least two missed and two used notes in priced sessions")
	}
	report.NoteValue = g
	// 4. Per-rule utility and the call.
	wakes, notes, judged, usedN := 0, 0, 0, 0
	for _, r := range rules {
		wakes, notes, judged, usedN = wakes+r.Wakes, notes+r.Notes, judged+r.Judged, usedN+r.Used
	}
	for _, r := range rules {
		r.PNote = betaRate(r.Notes, r.Wakes, float64(notes)/float64(max(wakes, 1)))
		r.PUsed = betaRate(r.Used, r.Judged, float64(usedN)/float64(max(judged, 1)))
		research, attention, judging := meanCost(r.research), meanCost(r.attention), meanCost(r.judging)
		r.Research, r.Attention, r.Judging = research.pointer(), attention.pointer(), judging.pointer()
		r.Call, r.Need = "explore", 1
		if breakEven := sumCosts(research.scale(1/r.PNote[1]), attention, judging).scale(1 / r.PUsed[1]); breakEven.known {
			perNote := sumCosts(attention, judging).usd
			r.BreakEven = breakEven.pointer()
			if g.Lo != nil {
				lo, mean, hi := *g.Lo, *g.Mean, *g.Hi
				if perUsed {
					lo = min(lo*r.PUsed[0], lo*r.PUsed[2])
					mean *= r.PUsed[1]
					hi = max(hi*r.PUsed[0], hi*r.PUsed[2])
				}
				lo, mean, hi = lo-perNote, mean-perNote, hi-perNote
				r.Utility = &[3]float64{
					min(r.PNote[0]*lo, r.PNote[2]*lo) - *r.Research,
					r.PNote[1]*mean - *r.Research,
					max(r.PNote[0]*hi, r.PNote[2]*hi) - *r.Research,
				}
				if r.Wakes >= minExperience && r.Utility[2] < 0 {
					r.Call = "retire"
				} else if r.Utility[0] > 0 {
					r.Call = "keep"
				}
				// Need for learning: 1 when zero sits in the middle of the utility
				// interval, 0 when the interval excludes zero and the call is made.
				middle, half := (r.Utility[0]+r.Utility[2])/2, (r.Utility[2]-r.Utility[0])/2
				r.Need = max(0, 1-math.Abs(middle)/max(half, 1e-12))
			}
		}
		report.Rules = append(report.Rules, r)
	}
	slices.SortFunc(report.Rules, func(x, y *ruleValue) int { return strings.Compare(x.Agent+x.Stimulus, y.Agent+y.Stimulus) })
	if slices.ContainsFunc(report.Rules, func(r *ruleValue) bool { return r.Research == nil }) {
		report.Unknown = append(report.Unknown, "research cost: rules need complete priced research runs and binding attempts")
	}
	if slices.ContainsFunc(report.Rules, func(r *ruleValue) bool { return r.Attention == nil }) {
		report.Unknown = append(report.Unknown, "attention cost: rules need complete priced delivery observations")
	}
	if slices.ContainsFunc(report.Rules, func(r *ruleValue) bool { return r.Judging == nil }) {
		report.Unknown = append(report.Unknown, "judging cost: rules need complete priced attempts for observed judge jobs")
	}
	return report, nil
}

// valueCLI prints the JSON report to out and the per-model spend table to table.
func (a app) valueCLI(args []string, out, table io.Writer) error {
	var days int
	if len(args) > 1 {
		return fmt.Errorf("usage: subconscious value [DAYS]")
	}
	if len(args) == 1 {
		if _, err := fmt.Sscan(args[0], &days); err != nil || days < 1 || days > 365 {
			return fmt.Errorf("DAYS must be a whole number from 1 to 365")
		}
	}
	if len(args) == 0 { // the standing report: measure, publish the policy, record history
		report, err := a.learn(time.Now(), true)
		if err != nil {
			return err
		}
		printModelTable(table, report.Models, report.Coverage)
		return printJSON(out, report, "  ")
	}
	report, err := a.measureValue(days, time.Now()) // any other window is read-only
	if err != nil {
		return err
	}
	printModelTable(table, report.Models, report.Coverage)
	return printJSON(out, report, "  ")
}

const withholdMax = 0.5

func (a app) withholdRate(note noteRecord) float64 {
	if os.Getenv("SUBCONSCIOUS_WITHHOLD") == "0" {
		return 0
	}
	limit := withholdMax
	rule := agentName(note.Agent) + "/" + ruleStimulus(note.Stimulus, note.Word)
	if p, known := a.policy()[rule]; known { // no report yet, or a new rule: the need is greatest
		limit *= p.Need
	}
	return limit
}

// withhold decides from the job ID alone, so a retried delivery decides the same way.
func (a app) withhold(note noteRecord) (float64, bool) {
	p := a.withholdRate(note)
	sum := sha256.Sum256([]byte(note.Job))
	return p, float64(binary.BigEndian.Uint32(sum[:4]))/(1<<32) < p
}

const (
	learnEvery = 6 * time.Hour // how often the detached worker refreshes the value report
	learnDays  = 7             // window of each refresh, short enough to show change
	wakeFloor  = 0.05          // a rule is never starved of the evidence it needs to recover
)

// rulePolicy is what the hook may read about a rule: how much of its work to
// spend on learning and how often to wake it at all.
type rulePolicy struct {
	Need float64 `json:"need_for_learning"`
	Wake float64 `json:"wake_share"`
}

func (a app) policy() map[string]rulePolicy {
	rules := map[string]rulePolicy{}
	_ = readJSON(filepath.Join(a.state, "rules.json"), &rules)
	return rules
}

// ruleStimulus names the trigger condition a rule is valued under: each trigger
// word is its own rule, so a word that does not pay can be dropped alone.
func ruleStimulus(stimulus, word string) string {
	if stimulus == "word" && word != "" {
		return "word:" + word
	}
	return stimulus
}

// wakes draws, from the wake's own ID, whether a rule runs this time. A rule
// with no policy yet always runs.
func (a app) wakes(agent, stimulus, id string) bool {
	rule, known := a.policy()[agent+"/"+stimulus]
	sum := sha256.Sum256([]byte("wake " + agent + id))
	return !known || float64(binary.BigEndian.Uint32(sum[:4]))/(1<<32) < rule.Wake
}

func (a app) refreshLearning() {
	now := time.Now()
	if report, err := a.learn(now, false); err == nil && !report.Generated.IsZero() && os.Getenv("SUBCONSCIOUS_VARY") != "0" {
		_ = a.vary(report, now)
	}
}

// learn closes the loop: it measures every rule, publishes the policy the hook
// follows, and appends the report to a history so change over time is visible.
// Unless forced it does nothing while the last report is fresh.
func (a app) learn(now time.Time, force bool) (valueReport, error) {
	latest, running := filepath.Join(a.state, "value.json"), filepath.Join(a.state, "value.running")
	if err := os.MkdirAll(a.state, 0o700); err != nil {
		return valueReport{}, err
	}
	claim, err := os.OpenFile(running, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return valueReport{}, err
	}
	defer claim.Close()
	if locked, err := tryLockExclusive(claim); err != nil || !locked {
		return valueReport{}, err
	}
	if info, err := os.Stat(latest); !force && err == nil && now.Sub(info.ModTime()) < learnEvery {
		return valueReport{}, nil
	}
	report, err := a.measureValue(learnDays, now)
	if err != nil {
		return report, err
	}
	rules, total, wakes := map[string]rulePolicy{}, 0.0, 0
	for _, r := range report.Rules {
		p := rulePolicy{Need: r.Need, Wake: 1}
		if u := r.Utility; u != nil {
			// Wake in proportion to how much of the utility interval lies above zero.
			if r.Call != "keep" && u[2] > u[0] {
				p.Wake = min(1, max(wakeFloor, u[2]/(u[2]-u[0])))
			}
			if r.Call == "retire" {
				p.Wake = wakeFloor
			}
			total, wakes = total+u[1]*float64(r.Wakes), wakes+r.Wakes
		}
		r.Wake = p.Wake
		rules[r.Agent+"/"+r.Stimulus] = p
	}
	if wakes > 0 {
		mean := total / float64(wakes)
		report.UtilityPerWake = &mean
	}
	lock, err := a.lockState()
	if err != nil {
		return report, err
	}
	defer lock.Close()
	line, _ := json.Marshal(report)
	history, err := os.OpenFile(filepath.Join(a.state, "value-history.jsonl"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err == nil {
		_, err = history.Write(append(line, '\n'))
		err = errors.Join(err, history.Close())
	}
	err = errors.Join(err, writeJSONAtomic(filepath.Join(a.state, "rules.json"), rules), writeJSONAtomic(latest, report))
	if rows, readErr := a.readLedger(); err == nil && readErr == nil {
		_, err = a.syncRetirements(rows) // the report's retire calls take effect now
	}
	return report, err
}

// dashboardValue is what the dashboard shows of the learning loop: the latest
// report and how the headline numbers moved across earlier reports.
type dashboardValue struct {
	Latest  *valueReport `json:"latest"`
	History []valuePoint `json:"history"`
}

type valuePoint struct {
	At          time.Time `json:"at"`
	Utility     *float64  `json:"utility_usd_per_wake"`
	NoteValue   estimate  `json:"note_value_usd"`
	Basis       string    `json:"note_value_basis"`
	ValuedRules int       `json:"valued_rules"`
	TotalRules  int       `json:"total_rules"`
	Unknown     []string  `json:"unknown,omitempty"`
}

func (a app) dashboardValue() dashboardValue {
	var view dashboardValue
	var latest valueReport
	if readJSON(filepath.Join(a.state, "value.json"), &latest) == nil {
		view.Latest = &latest
	}
	file, err := os.Open(filepath.Join(a.state, "value-history.jsonl"))
	if err != nil {
		return view
	}
	defer file.Close()
	lines := bufio.NewScanner(file)
	lines.Buffer(nil, 4<<20)
	for lines.Scan() {
		var r valueReport
		if json.Unmarshal(lines.Bytes(), &r) == nil {
			point := valuePoint{At: r.Generated, Utility: r.UtilityPerWake, NoteValue: r.NoteValue, Basis: r.Basis, TotalRules: len(r.Rules), Unknown: r.Unknown}
			for _, rule := range r.Rules {
				if rule.Utility != nil {
					point.ValuedRules++
				}
			}
			view.History = append(view.History, point)
		}
	}
	view.History = view.History[max(0, len(view.History)-200):]
	return view
}
