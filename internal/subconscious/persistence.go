package subconscious

import (
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
)

const (
	retiredFile      = "retired.json"
	retiredReadyFile = ".retired-cache-ready"
)

// mindStatus is a sub-mind's standing: retired by a ledger event, otherwise the
// value report's calls on its rules (keep, explore, retire).
type mindStatus struct {
	retired   bool
	revivedAt float64
	call      string
	rules     int
}

func (s mindStatus) isRetired() bool { return s.retired }

func (s mindStatus) String() string {
	switch {
	case s.retired:
		return "retired"
	case s.rules == 0:
		return "not yet valued"
	default:
		return fmt.Sprintf("%s (%d rules valued)", s.call, s.rules)
	}
}

func (a app) mindStatuses(rows []ledgerRow) map[string]mindStatus {
	statuses := map[string]mindStatus{}
	for _, row := range rows {
		switch row.Event {
		case "retired":
			s := statuses[row.Agent]
			s.retired = true
			statuses[row.Agent] = s
		case "revived":
			statuses[row.Agent] = mindStatus{revivedAt: row.At}
		}
	}
	var report valueReport
	if readJSON(filepath.Join(a.state, "value.json"), &report) != nil {
		return statuses
	}
	minds, err := a.loadMinds(retiredAgents(statuses), true)
	if err != nil {
		return statuses
	}
	configured := map[string][]string{}
	for _, mind := range minds {
		configured[mind.Name] = []string{"prompt", "turns"}
		for _, word := range mind.Words {
			configured[mind.Name] = append(configured[mind.Name], ruleStimulus("word", word))
		}
	}
	retiring := map[string]map[string]bool{}
	for _, r := range report.Rules {
		if !slices.Contains(configured[r.Agent], r.Stimulus) {
			continue
		}
		s := statuses[r.Agent]
		if r.Utility != nil {
			s.rules++
		}
		if retiring[r.Agent] == nil {
			retiring[r.Agent] = map[string]bool{}
		}
		previous, seen := retiring[r.Agent][r.Stimulus]
		retiring[r.Agent][r.Stimulus] = (!seen || previous) && r.Call == "retire"
		if r.Call == "keep" {
			s.call = "keep"
		} else if s.call != "keep" {
			s.call = "explore"
		}
		statuses[r.Agent] = s
	}
	for name, stimuli := range configured {
		all := true
		for _, stimulus := range stimuli {
			all = all && retiring[name][stimulus]
		}
		s := statuses[name]
		if all && float64(report.Generated.Unix())-s.revivedAt >= learnDays*86400 {
			s.call = "retire"
			statuses[name] = s
		}
	}
	return statuses
}

func retiredAgents(statuses map[string]mindStatus) map[string]bool {
	retired := map[string]bool{}
	for name, status := range statuses {
		if status.isRetired() {
			retired[name] = true
		}
	}
	return retired
}

func (a app) readRetired() (map[string]bool, error) {
	marker := filepath.Join(a.state, retiredReadyFile)
	var ready bool
	err := readJSON(marker, &ready)
	required := err == nil
	if required && !ready {
		return nil, fmt.Errorf("%s: retirement cache publication is incomplete; run subconscious review", marker)
	}
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("%s: %w; run subconscious review", marker, err)
	}
	var retired map[string]bool
	path := filepath.Join(a.state, retiredFile)
	err = readJSON(path, &retired)
	if !required && errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("%s: %w; run subconscious review", path, err)
	}
	if retired == nil {
		return nil, fmt.Errorf("%s: expected retired names; run subconscious review", path)
	}
	return retired, nil
}

// The caller holds the state lock.
func (a app) syncRetired(retired map[string]bool) error {
	var cached map[string]bool
	if err := readJSON(filepath.Join(a.state, retiredFile), &cached); err == nil && cached != nil && maps.Equal(cached, retired) {
		var ready bool
		if readJSON(filepath.Join(a.state, retiredReadyFile), &ready) == nil && ready {
			return nil
		}
		return writeJSONAtomic(filepath.Join(a.state, retiredReadyFile), true)
	}
	if err := writeJSONAtomic(filepath.Join(a.state, retiredReadyFile), false); err != nil {
		return err
	}
	return a.publishRetired(retired)
}

func (a app) publishRetired(retired map[string]bool) error {
	if err := writeJSONAtomic(filepath.Join(a.state, retiredFile), retired); err != nil {
		return err
	}
	return writeJSONAtomic(filepath.Join(a.state, retiredReadyFile), true)
}

// The caller holds the state lock through the ledger append and cache replacement.
func (a app) changeRetirement(row map[string]any, retired map[string]bool) error {
	if err := writeJSONAtomic(filepath.Join(a.state, retiredReadyFile), false); err != nil {
		return err
	}
	if err := a.ledger(row); err != nil {
		return err
	}
	return a.publishRetired(retired)
}

func (a app) syncRetirements(rows []ledgerRow) (map[string]bool, error) {
	statuses := a.mindStatuses(rows)
	retired := retiredAgents(statuses)
	for name, status := range statuses {
		if status.retired || status.call != "retire" {
			continue
		}
		if err := writeJSONAtomic(filepath.Join(a.state, retiredReadyFile), false); err != nil {
			return nil, err
		}
		if err := a.ledger(map[string]any{"event": "retired", "agent": name, "selected_by": "value",
			"reason": "every configured rule has negative utility at its optimistic bound"}); err != nil {
			return nil, err
		}
		retired[name] = true
	}
	if err := a.syncRetired(retired); err != nil {
		return nil, err
	}
	return retired, nil
}

func (a app) revive(out io.Writer, name string) error {
	lock, err := a.lockState()
	if err != nil {
		return err
	}
	defer lock.Close()
	rows, err := a.readLedger()
	if err != nil {
		return err
	}
	retired, err := a.syncRetirements(rows)
	if err != nil {
		return err
	}
	minds, err := a.loadMinds(retired, true)
	if err != nil {
		return err
	}
	if !slices.ContainsFunc(minds, func(mind agent) bool { return mind.Name == name }) {
		return fmt.Errorf("unknown sub-mind %q", name)
	}
	if !retired[name] {
		return fmt.Errorf("sub-mind %q is not retired", name)
	}
	delete(retired, name)
	if err := a.changeRetirement(map[string]any{"event": "revived", "agent": name}, retired); err != nil {
		return err
	}
	_, err = fmt.Fprintf(out, "%s, %s\n", name, mindStatus{})
	return err
}

func retiredError(name string) error {
	return fmt.Errorf("sub-mind %q is retired. Run subconscious revive %s", name, name)
}

// settledVerdict is a verdict that says something about the note: used, or
// ignored for a reason other than arriving late.
func settledVerdict(row ledgerRow) bool {
	return row.Verdict == "used" || (row.Verdict == "ignored" && row.Cause != "late")
}
