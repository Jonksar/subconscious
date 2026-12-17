package subconscious

import (
	"cmp"
	"encoding/json"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"unicode/utf8"
)

// Keep private excerpts out of the polling payload. Only the Notes tab asks
// for these fields, never session IDs, transcript paths or entire ledger rows.
type dashboardNote struct {
	At         float64  `json:"at"`
	Mind       string   `json:"mind"`
	Project    string   `json:"project"`
	Prompt     string   `json:"prompt,omitempty"`
	Stimulus   string   `json:"stimulus,omitempty"`
	Word       string   `json:"word,omitempty"`
	Steps      int      `json:"steps,omitempty"`
	When       string   `json:"when,omitempty"`
	Note       string   `json:"note"`
	Sources    []string `json:"sources,omitempty"`
	Model      string   `json:"model,omitempty"`
	Delivery   string   `json:"delivery"`
	Via        string   `json:"via,omitempty"`
	Verdict    string   `json:"verdict,omitempty"`
	Effect     string   `json:"effect,omitempty"`
	Historical bool     `json:"historical,omitempty"`
	Reason     string   `json:"reason,omitempty"`
	Cause      string   `json:"cause,omitempty"`
	Evidence   string   `json:"evidence,omitempty"`
}

type noteEffectsSummary struct {
	Delivered    int                      `json:"delivered"`
	Characters   int                      `json:"characters"`
	MissingText  int                      `json:"missing_text"`
	Used         int                      `json:"used"`
	Assessed     int                      `json:"assessed"`
	Signals      map[string]int           `json:"signals"`
	Historical   int                      `json:"historical"`
	HistoryError bool                     `json:"history_error,omitempty"`
	Costs        map[string]effectDollars `json:"costs"`
	PriceError   bool                     `json:"price_error,omitempty"`
}

func (j dashboardJob) deliveredNote() bool {
	return j.Delivered != nil && j.Finished != nil && j.Finished.Useful && strings.TrimSpace(j.Finished.Note) != ""
}

const historicalEffectsFile = "dashboard-effects.json"

type historicalEffects map[string]string

func (a app) loadHistoricalEffects() (historicalEffects, error) {
	var history historicalEffects
	if err := readJSONOptional(filepath.Join(a.state, historicalEffectsFile), &history); err != nil {
		return nil, err
	}
	return history, nil
}

func (j dashboardJob) reviewedEffect(history historicalEffects) (string, bool) {
	if !j.deliveredNote() || !j.judged() || j.Review.Verdict != "used" || strings.TrimSpace(j.Review.Evidence) == "" {
		return "", false
	}
	r := j.Review
	effect := r.Effect
	if effect == "" && len(history) > 0 {
		// A changed note or review must not inherit a prior assessment.
		effect = history[contentID([]string{r.Job, j.Finished.Note, r.Evidence, r.Reason})]
	}
	if !slices.Contains(noteEffects[:], effect) {
		return "", false
	}
	return effect, r.Effect == ""
}

func (a app) summarizeNoteEffects(jobs []dashboardJob) noteEffectsSummary {
	history, err := a.loadHistoricalEffects()
	refs, priceErr := a.loadEffectPrices()
	s := noteEffectsSummary{Signals: map[string]int{}, HistoryError: err != nil, Costs: map[string]effectDollars{}, PriceError: priceErr != nil}
	calls, benchmarks := effectIndex{}, effectIndex{}
	for _, j := range jobs {
		if j.Delivered == nil {
			continue
		}
		s.Delivered++
		if j.deliveredNote() {
			s.Characters += utf8.RuneCountInString(j.Finished.Note)
		} else {
			s.MissingText++
		}
		if j.judged() && j.Review.Verdict == "used" {
			s.Used++
		}
		// An explicit none is an assessment.
		if effect, historical := j.reviewedEffect(history); effect != "" {
			if historical {
				s.Historical++
			}
			s.Assessed++
			s.Signals[effect]++
			if effect == "none" {
				continue
			}
			benefit := effect == "research" || effect == "rework"
			var ref effectReference
			if len(refs) > 0 && (benefit || j.Review.QuoteCost == nil) {
				ref = refs[j.priceKey(effect)]
			}
			calls.add(effect, cmp.Or(j.Review.QuoteCost, ref.Quote))
			if benefit {
				benchmarks.add(effect, ref.Benchmark)
			}
		}
	}
	for _, id := range slices.Sorted(maps.Keys(calls)) {
		c := calls[id]
		if c.effect == "" {
			continue
		}
		row := s.Costs[c.effect]
		row.Calls++
		row.USD += c.usd
		s.Costs[c.effect] = row
	}
	for _, id := range slices.Sorted(maps.Keys(benchmarks)) {
		b := benchmarks[id]
		if b.effect == "" {
			continue
		}
		row := s.Costs[b.effect]
		row.Benchmarks++
		row.BenchmarkUSD += b.usd
		s.Costs[b.effect] = row
	}
	return s
}

func dashboardNotes(rows []ledgerRow, history historicalEffects) []dashboardNote {
	withheld := map[string]bool{}
	for i := range rows {
		if rows[i].Event == "withheld" && rows[i].Job != "" {
			withheld[rows[i].Job] = true
		}
	}
	notes := []dashboardNote{}
	jobs, _, _, _ := dashboardJobs(rows)
	for _, j := range jobs {
		f := j.Finished
		if f == nil || !f.Useful || strings.TrimSpace(f.Note) == "" {
			continue
		}
		n := dashboardNote{At: f.At, Mind: j.Name, Project: j.Project, Note: f.Note, Model: f.Model, Delivery: "unknown"}
		if len(f.Sources) > 0 && json.Unmarshal(f.Sources, &n.Sources) != nil {
			n.Sources = nil
		}
		if s := j.Start; s != nil {
			n.Prompt, n.Stimulus, n.Word, n.Steps, n.When = s.Prompt, j.stimulus(), s.Word, s.Steps, s.When
		}
		switch {
		case j.Delivered != nil:
			n.Delivery, n.Via = "delivered", j.Delivered.Via
		case j.Merged != nil:
			n.Delivery = "merged"
		case withheld[f.Job]:
			n.Delivery = "withheld"
		case j.Expired != nil:
			n.Delivery = "expired"
		}
		if j.judged() {
			r := j.Review
			n.Verdict, n.Reason, n.Cause, n.Evidence = r.Verdict, r.Reason, r.Cause, r.Evidence
			effect, historical := j.reviewedEffect(history)
			n.Historical = historical
			if effect != "none" {
				n.Effect = effect
			}
		}
		notes = append(notes, n)
	}
	slices.SortStableFunc(notes, func(a, b dashboardNote) int { return cmp.Compare(b.At, a.At) })
	return notes
}
