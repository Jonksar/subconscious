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
	probationVerdicts = 20
	verdictWindow     = 30
	retiredFile       = "retired.json"
	retiredReadyFile  = ".retired-cache-ready"
)

type mindStatus struct {
	used, settled             int
	retired                   bool
	retireUsed, retireSettled int
	retireChecked             bool
	// Set by utility selection: kept protects from used-rate retirement.
	kept, byUtility bool
	scored          int
	net             float64
}

func (s mindStatus) isRetired() bool { return s.retired || s.retireSettled > 0 }

func (s mindStatus) String() string {
	switch {
	case s.isRetired() && s.byUtility:
		return fmt.Sprintf("retired on utility %s over %d decisions", signedUSD(s.net), s.scored)
	case s.isRetired():
		return fmt.Sprintf("retired %d/%d used", s.used, s.settled)
	case s.kept:
		return fmt.Sprintf("persists on utility %s over %d decisions", signedUSD(s.net), s.scored)
	case s.settled < probationVerdicts:
		return fmt.Sprintf("probation %d/%d", s.settled, probationVerdicts)
	default:
		return fmt.Sprintf("persists %d/%d used", s.used, s.settled)
	}
}

func settledVerdict(row ledgerRow) bool {
	return row.Verdict == "used" || (row.Verdict == "ignored" && row.Cause != "late")
}

func mindStatuses(rows []ledgerRow) map[string]mindStatus {
	statuses := ledgerMindStatuses(rows)
	var calls map[string]utilityCall
	for name, status := range statuses {
		if !status.kept {
			continue
		}
		if calls == nil {
			calls = utilityCalls(rows)
		}
		if call, ok := calls[name]; ok && call.Keep {
			status.scored, status.net = call.Scored, call.Net
		} else {
			status.kept, status.byUtility = false, false
			if status.retireChecked && status.settled >= probationVerdicts && status.used*5 < status.settled {
				status.retireUsed, status.retireSettled = status.used, status.settled
			}
		}
		statuses[name] = status
	}
	return statuses
}

func ledgerMindStatuses(rows []ledgerRow) map[string]mindStatus {
	statuses := map[string]mindStatus{}
	windows := map[string][]bool{}
	merged := map[string]bool{}
	for _, row := range rows {
		if row.Event == "merged" {
			merged[row.Job] = true
		}
	}
	for _, row := range rows {
		name := row.Agent
		switch row.Event {
		case "retired", "utility_kept":
			status := statuses[name]
			status.retired = row.Event == "retired"
			status.kept = row.Event == "utility_kept"
			status.byUtility = row.SelectedBy == "utility"
			if status.byUtility && row.NetUSD != nil {
				status.scored, status.net = row.Scored, *row.NetUSD
			}
			status.retireUsed, status.retireSettled = 0, 0
			statuses[name] = status
		case "revived":
			delete(statuses, name)
			delete(windows, name)
		case "reviewed":
			if merged[row.Job] {
				continue
			}
			status := statuses[name]
			if settledVerdict(row) {
				window := windows[name]
				if len(window) == verdictWindow {
					if window[0] {
						status.used--
					}
					window = window[1:]
				}
				window = append(window, row.Verdict == "used")
				windows[name] = window
				status.settled = len(window)
				if row.Verdict == "used" {
					status.used++
				}
			}
			status.retireChecked = status.retireChecked || row.RetireCheck && status.settled >= probationVerdicts
			if row.RetireCheck && !status.retired && !status.kept && status.retireSettled == 0 && status.settled >= probationVerdicts && status.used*5 < status.settled {
				status.retireUsed, status.retireSettled = status.used, status.settled
			}
			statuses[name] = status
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
	rows, err := a.syncUtilitySelection(rows)
	if err != nil {
		return nil, err
	}
	statuses := mindStatuses(rows)
	retired := retiredAgents(statuses)
	for name, status := range statuses {
		if status.retired || status.retireSettled == 0 {
			continue
		}
		if err := writeJSONAtomic(filepath.Join(a.state, retiredReadyFile), false); err != nil {
			return nil, err
		}
		if err := a.ledger(map[string]any{
			"event": "retired", "agent": name, "used": status.retireUsed, "settled": status.retireSettled,
		}); err != nil {
			return nil, err
		}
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
