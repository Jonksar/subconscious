package subconscious

import (
	"cmp"
	"encoding/json"
	"slices"
	"strings"
	"unicode/utf8"
)

// Keep private excerpts out of the polling payload. Only the Notes tab asks
// for these fields, never session IDs, transcript paths or entire ledger rows.
type dashboardNote struct {
	At       float64  `json:"at"`
	Mind     string   `json:"mind"`
	Project  string   `json:"project"`
	Prompt   string   `json:"prompt,omitempty"`
	Stimulus string   `json:"stimulus,omitempty"`
	Word     string   `json:"word,omitempty"`
	Steps    int      `json:"steps,omitempty"`
	When     string   `json:"when,omitempty"`
	Note     string   `json:"note"`
	Sources  []string `json:"sources,omitempty"`
	Model    string   `json:"model,omitempty"`
	Delivery string   `json:"delivery"`
	Via      string   `json:"via,omitempty"`
	Verdict  string   `json:"verdict,omitempty"`
	Effect   string   `json:"effect,omitempty"`
	Reason   string   `json:"reason,omitempty"`
	Cause    string   `json:"cause,omitempty"`
	Evidence string   `json:"evidence,omitempty"`
}

type noteEffectsSummary struct {
	Delivered   int            `json:"delivered"`
	Characters  int            `json:"characters"`
	MissingText int            `json:"missing_text"`
	Used        int            `json:"used"`
	Assessed    int            `json:"assessed"`
	Signals     map[string]int `json:"signals"`
}

func (j dashboardJob) deliveredNote() bool {
	return j.Delivered != nil && j.Finished != nil && j.Finished.Useful && strings.TrimSpace(j.Finished.Note) != ""
}

func (j dashboardJob) reviewedEffect() string {
	if j.deliveredNote() && j.judged() && j.Review.Verdict == "used" && strings.TrimSpace(j.Review.Evidence) != "" && slices.Contains(noteEffects[:], j.Review.Effect) {
		return j.Review.Effect
	}
	return ""
}

func summarizeNoteEffects(jobs []dashboardJob) noteEffectsSummary {
	s := noteEffectsSummary{Signals: map[string]int{}}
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
		// An explicit none is an assessment. Older reviews without this field are not.
		if effect := j.reviewedEffect(); effect != "" {
			s.Assessed++
			s.Signals[effect]++
		}
	}
	return s
}

func dashboardNotes(rows []ledgerRow) []dashboardNote {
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
			if effect := j.reviewedEffect(); effect != "none" {
				n.Effect = effect
			}
		}
		notes = append(notes, n)
	}
	slices.SortStableFunc(notes, func(a, b dashboardNote) int { return cmp.Compare(b.At, a.At) })
	return notes
}
