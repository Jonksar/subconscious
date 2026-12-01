package subconscious

import (
	"fmt"
	"io"
	"maps"
	"path/filepath"
	"slices"
)

const (
	probationVerdicts = 20
	verdictWindow     = 30
	retiredFile       = "retired.json"
)

type mindStatus struct {
	used, settled int
	retired       bool
}

func (s mindStatus) String() string {
	switch {
	case s.retired:
		return fmt.Sprintf("retired %d/%d used", s.used, s.settled)
	case s.settled < probationVerdicts:
		return fmt.Sprintf("probation %d/%d", s.settled, probationVerdicts)
	default:
		return fmt.Sprintf("persists %d/%d used", s.used, s.settled)
	}
}

func mindStatuses(rows []ledgerRow) map[string]mindStatus {
	statuses := map[string]mindStatus{}
	closed := map[string]bool{}
	for _, row := range slices.Backward(rows) {
		name := row.Agent
		if closed[name] {
			continue
		}
		switch row.Event {
		case "retired":
			status := statuses[name]
			status.retired = true
			statuses[name] = status
		case "revived":
			closed[name] = true
		case "reviewed":
			status := statuses[name]
			if status.settled < verdictWindow && (row.Verdict == "used" || (row.Verdict == "ignored" && row.Cause != "late")) {
				status.settled++
				if row.Verdict == "used" {
					status.used++
				}
				statuses[name] = status
			}
		}
	}
	return statuses
}

func retiredAgents(statuses map[string]mindStatus) map[string]bool {
	retired := map[string]bool{}
	for name, status := range statuses {
		if status.retired {
			retired[name] = true
		}
	}
	return retired
}

func (a app) readRetired() (map[string]bool, error) {
	var retired map[string]bool
	err := readJSONOptional(filepath.Join(a.state, retiredFile), &retired)
	return retired, err
}

// Repair a cache whose replacement failed after the ledger append.
// The caller holds the state lock.
func (a app) syncRetired(retired map[string]bool) error {
	if cached, err := a.readRetired(); err == nil && maps.Equal(cached, retired) {
		return nil
	}
	return writeJSONAtomic(filepath.Join(a.state, retiredFile), retired)
}

// The caller holds the state lock through the ledger append and cache replacement.
func (a app) changeRetirement(row map[string]any, retired map[string]bool) error {
	if err := a.ledger(row); err != nil {
		return err
	}
	return writeJSONAtomic(filepath.Join(a.state, retiredFile), retired)
}

func (a app) retireIfNeeded(name string) error {
	rows, err := a.readLedger()
	if err != nil {
		return err
	}
	statuses := mindStatuses(rows)
	status := statuses[name]
	retired := retiredAgents(statuses)
	if status.retired || status.settled < probationVerdicts || status.used*5 >= status.settled {
		return a.syncRetired(retired)
	}
	retired[name] = true
	return a.changeRetirement(map[string]any{
		"event": "retired", "agent": name, "used": status.used, "settled": status.settled,
	}, retired)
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
	retired := retiredAgents(mindStatuses(rows))
	minds, err := loadAgents(retired, true)
	if err != nil {
		return err
	}
	if !slices.ContainsFunc(minds, func(mind agent) bool { return mind.Name == name }) {
		return fmt.Errorf("unknown sub-mind %q", name)
	}
	if !retired[name] {
		if err := a.syncRetired(retired); err != nil {
			return err
		}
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
