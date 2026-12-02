package subconscious

import (
	"errors"
	"math"
	"os"
	"path/filepath"
	"sync"
)

const (
	intervalsFile        = "intervals.json"
	pendingIntervalsFile = "intervals.pending.json"
)

type intervals map[string]int

func defaultInterval() int { return min(1000, max(25, envInt("SUBCONSCIOUS_EVERY", 50))) }

func (values intervals) current(name string, starting int) int {
	if value, ok := values[name]; ok {
		return min(1000, max(25, value))
	}
	return min(1000, max(25, starting))
}

type intervalUpdate struct {
	Job      string `json:"job"`
	Agent    string `json:"agent"`
	Interval int    `json:"interval"`
}

func (a app) intervalSnapshot() (intervals, error) {
	lock, err := a.lockState()
	if err != nil {
		return nil, err
	}
	defer lock.Close()
	return a.readIntervals(a.readLedger)
}

// The state lock protects both files. A pending update can be recovered
// after its ledger row is appended but before intervals.json is replaced.
func (a app) readIntervals(readLedger func() ([]ledgerRow, error)) (intervals, error) {
	values, update, err := a.readIntervalFiles()
	if err != nil || update == nil {
		return values, err
	}
	rows, err := readLedger()
	if err != nil {
		return nil, err
	}
	if update.recorded(rows) {
		return values, a.publishInterval(values, *update)
	}
	return values, os.Remove(filepath.Join(a.state, pendingIntervalsFile))
}

func (a app) readIntervalFiles() (intervals, *intervalUpdate, error) {
	values := intervals{}
	if err := readJSONOptional(filepath.Join(a.state, intervalsFile), &values); err != nil {
		return nil, nil, err
	}
	if values == nil {
		values = intervals{}
	}
	pending := filepath.Join(a.state, pendingIntervalsFile)
	var update intervalUpdate
	if err := readJSON(pending, &update); errors.Is(err, os.ErrNotExist) {
		return values, nil, nil
	} else if err != nil {
		return nil, nil, err
	}
	return values, &update, nil
}

func (update intervalUpdate) recorded(rows []ledgerRow) bool {
	for _, row := range rows {
		if row.Job == update.Job && row.Agent == update.Agent && row.Interval == update.Interval && row.Interval > 0 {
			return true
		}
	}
	return false
}

func (a app) publishInterval(values intervals, update intervalUpdate) error {
	values[update.Agent] = update.Interval
	if err := writeJSONAtomic(filepath.Join(a.state, intervalsFile), values); err != nil {
		return err
	}
	return os.Remove(filepath.Join(a.state, pendingIntervalsFile))
}

// The caller holds the state lock through the terminal row and interval update.
func (a app) ledgerInterval(row map[string]any, name, jobID string, wider bool) error {
	readLedger := sync.OnceValues(a.readLedger)
	values, err := a.readIntervals(readLedger)
	if err != nil {
		return err
	}
	rows, err := readLedger()
	if err != nil {
		return err
	}
	for _, prior := range rows {
		if prior.Job == jobID && prior.Interval > 0 {
			if prior.Event == row["event"] {
				return nil
			}
			return a.ledger(row)
		}
	}
	current := values.current(name, defaultInterval())
	next := math.Floor(float64(current) * 0.75)
	if wider {
		next = math.Ceil(float64(current) * 1.5)
	}
	update := intervalUpdate{Job: jobID, Agent: name, Interval: int(min(1000, max(25, next)))}
	if err := writeJSONAtomic(filepath.Join(a.state, pendingIntervalsFile), update); err != nil {
		return err
	}
	row["interval"] = update.Interval
	if err := a.ledger(row); err != nil {
		return err
	}
	return a.publishInterval(values, update)
}
