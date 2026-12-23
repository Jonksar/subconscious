package subconscious

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

// Assignment periods and the learning switch. experiment.json holds the period
// in force; it changes only under the state lock, through a contract publication
// with its ledger row, so the hook never reads the ledger to know it.

type experimentSettings struct {
	HoldoutP       float64 `json:"holdout_p"`
	WithholdP      float64 `json:"withhold_p"` // one value for every rule in stage 1
	AdmissionHours float64 `json:"admission_hours"`
	HorizonDays    float64 `json:"horizon_days"`
	PeriodDays     float64 `json:"period_days"`
}

var defaultExperimentSettings = experimentSettings{HoldoutP: 0.10, WithholdP: 0.30, AdmissionHours: 24, HorizonDays: 7, PeriodDays: 7}

type experiment struct {
	Watch    map[string]float64 `json:"watch,omitempty"`
	Period   int                `json:"period"`
	Started  float64            `json:"started"`
	Seed     string             `json:"seed"` // hex, 32 random bytes
	Series   int                `json:"series"`
	Learning bool               `json:"learning"`
	Switched float64            `json:"switched,omitempty"` // when learning last changed; clusters older than this draw nothing
	Settings experimentSettings `json:"settings"`
}

func (e experiment) seed() []byte {
	seed, _ := hex.DecodeString(e.Seed)
	return seed
}

func (e experiment) over(now float64) bool {
	return e.Period > 0 && now >= e.Started+e.Settings.PeriodDays*24*time.Hour.Seconds()
}

const (
	experimentFile = "experiment.json"
	// experimentOverride replaces the settings for live checks and tests only. It
	// is never written by subconscious and should not exist in normal use.
	experimentOverride = "experiment.override.json"
	periodLock         = ".period"
)

// learningOff reports the switch. SUBCONSCIOUS_WITHHOLD=0 is read as
// SUBCONSCIOUS_LEARNING=0 for one release, silently.
func learningOff() bool {
	return os.Getenv("SUBCONSCIOUS_LEARNING") == "0" || os.Getenv("SUBCONSCIOUS_WITHHOLD") == "0"
}

func (a app) learningEnabled() bool {
	if learningOff() {
		return false
	}
	e, err := a.readExperiment()
	return err == nil && (e.Period == 0 || e.Learning)
}

// readExperiment reads experiment.json with the override applied. A missing
// file is the zero experiment (period 0).
func (a app) readExperiment() (experiment, error) {
	var e experiment
	if err := readJSON(filepath.Join(a.state, experimentFile), &e); err != nil && !errors.Is(err, os.ErrNotExist) {
		return e, err
	}
	if e.Settings == (experimentSettings{}) {
		e.Settings = defaultExperimentSettings
	}
	var override struct {
		Settings map[string]float64 `json:"settings"`
	}
	if readJSON(filepath.Join(a.state, experimentOverride), &override) == nil {
		fields := map[string]*float64{"holdout_p": &e.Settings.HoldoutP, "withhold_p": &e.Settings.WithholdP,
			"admission_hours": &e.Settings.AdmissionHours, "horizon_days": &e.Settings.HorizonDays, "period_days": &e.Settings.PeriodDays}
		for name, value := range override.Settings {
			if field := fields[name]; field != nil {
				*field = value
			}
		}
	}
	return e, nil
}

func newSeed() (string, error) {
	var seed [32]byte
	if _, err := rand.Read(seed[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(seed[:]), nil
}

// nextPeriod starts the period after e at now with a fresh seed.
func nextPeriod(e experiment, now float64) (experiment, map[string]any, error) {
	seed, err := newSeed()
	if err != nil {
		return e, nil, err
	}
	e.Watch = nil
	e.Period, e.Started, e.Seed = e.Period+1, now, seed
	if e.Series == 0 {
		e.Series = 1
	}
	return e, map[string]any{"event": "period_started", "period": e.Period, "seed": e.Seed, "series": e.Series,
		"settings": e.Settings, "at": now}, nil
}

// stored is e as experiment.json keeps it: the override never reaches the file.
func (a app) stored(e experiment) experiment {
	var file experiment
	if readJSON(filepath.Join(a.state, experimentFile), &file) == nil && file.Settings != (experimentSettings{}) {
		e.Settings = file.Settings
	} else {
		e.Settings = defaultExperimentSettings
	}
	return e
}

// publishExperiment writes experiment.json with its rows through one contract publication.
func (a app) publishExperiment(e experiment, rows []map[string]any) error {
	value, err := json.Marshal(a.stored(e))
	if err != nil {
		return err
	}
	return a.publishContract(contractPublication{Rows: rows, States: []stateWrite{{Path: experimentFile, Value: value}}})
}

// setHoldout starts a new period with holdout probability p. Clusters already
// started keep their draw and their recorded probability. The watch shares
// carry over when the period is cut short; one that ran its course updates them.
func (a app) setHoldout(p float64) (experiment, error) {
	if !(p >= 0.01 && p <= 0.5) { // half the clusters is the owner's ceiling
		return experiment{}, errors.New("the holdout probability must be from 0.01 to 0.5")
	}
	prior, err := a.readExperiment()
	if err != nil {
		return prior, err
	}
	watch := prior.Watch
	if now := a.clock(); prior.Learning && prior.over(now) {
		rows, err := a.settleLedger()
		if err != nil {
			return prior, err
		}
		watch = nextWatch(rows, prior, now)
	}
	lock, err := a.lockState()
	if err != nil {
		return experiment{}, err
	}
	defer lock.Close()
	if err := a.recoverContract(); err != nil {
		return experiment{}, err
	}
	if _, err := os.Stat(filepath.Join(a.state, experimentOverride)); !errors.Is(err, os.ErrNotExist) {
		return experiment{}, fmt.Errorf("remove %s first: it replaces the settings this command changes", experimentOverride)
	}
	e, err := a.readExperiment()
	if err != nil {
		return e, err
	}
	switch {
	case e.Period == 0 || !e.Learning || learningOff():
		return e, errors.New("no experiment is running: learning is off or no period has started")
	case e.Settings.HoldoutP == p:
		return e, fmt.Errorf("period %d already uses holdout probability %g", e.Period, p)
	case prior.Seed != e.Seed:
		return e, fmt.Errorf("period %d has just started: run the command again to replace it", e.Period)
	}
	e.Settings.HoldoutP = p
	e, row, err := nextPeriod(e, roundSeconds(a.clock()))
	if err != nil {
		return e, err
	}
	if len(watch) > 0 {
		e.Watch, row["watch"] = watch, watch
	}
	value, err := json.Marshal(e)
	if err != nil {
		return e, err
	}
	return e, a.publishContract(contractPublication{Rows: []map[string]any{row}, States: []stateWrite{{Path: experimentFile, Value: value}}})
}

// syncExperiment creates period 1 and follows the switch, adding the rows and
// experiment.json to the hook's publication. When the period is over it starts
// the detached period command without waiting. The caller holds the state lock
// and has recovered any pending publication.
func (a app) syncExperiment(store *fileClusters, now float64) (experiment, []map[string]any, error) {
	e, err := a.readExperiment()
	if err != nil {
		return e, nil, err
	}
	var rows []map[string]any
	off := learningOff()
	switch {
	case e.Period == 0:
		var row map[string]any
		if e, row, err = nextPeriod(e, now); err != nil {
			return e, nil, err
		}
		e.Learning, e.Switched = !off, now
		rows = append(rows, row)
		if off {
			rows = append(rows, map[string]any{"event": "learning_switched", "on": false, "at": now})
		}
	case e.Learning && off:
		e.Learning, e.Switched = false, now
		rows = append(rows, map[string]any{"event": "learning_switched", "on": false, "at": now})
	case !e.Learning && !off:
		var row map[string]any
		if e, row, err = nextPeriod(e, now); err != nil {
			return e, nil, err
		}
		e.Learning, e.Switched = true, now
		rows = append(rows, map[string]any{"event": "learning_switched", "on": true, "at": now}, row)
	}
	if len(rows) > 0 {
		store.dirty[filepath.Join(a.state, experimentFile)] = a.stored(e)
	}
	if e.over(now) {
		a.schedulePeriod()
	}
	return e, rows, nil
}

func (a app) schedulePeriod() {
	path := filepath.Join(a.state, "running", periodLock)
	if pid, err := lockPID(path); err == nil && pid > 0 && !processGone(pid) {
		return
	}
	_ = os.Remove(path)
	_, _ = a.startDetached("period", a.state, periodLock, a.spawnPeriod)
}

// runPeriod is the detached period command: under the lock it starts the next
// period when the current one is over.
func (a app) runPeriod() error {
	defer a.releaseSlot(periodLock)
	// Freeze an evidence snapshot outside the hook's state lock.
	prior, err := a.readExperiment()
	if err != nil {
		return err
	}
	var policy map[string]float64
	if prior.Learning && prior.over(a.clock()) {
		rows, err := a.settleLedger()
		if err != nil {
			return err
		}
		policy = nextWatch(rows, prior, a.clock())
	}
	lock, err := a.lockState()
	if err != nil {
		return err
	}
	defer lock.Close()
	if err := a.recoverContract(); err != nil {
		return err
	}
	e, err := a.readExperiment()
	if err != nil {
		return err
	}
	now := roundSeconds(a.clock())
	if !e.over(now) || prior.Seed != e.Seed || prior.Switched != e.Switched {
		return nil
	}
	e, row, err := nextPeriod(e, now)
	if err != nil {
		return err
	}
	if len(policy) > 0 {
		e.Watch = policy
		row["watch"] = policy
	}
	return a.publishExperiment(e, []map[string]any{row})
}

// assigning reports whether c takes part in the experiment now: learning on, the
// cluster started while it was on and after the last switch, and the context's
// segment measured.
func (e experiment) assigning(c cluster, ctx contextState) bool {
	return e.Learning && c.Measured && c.Closed == "" && c.Started >= e.Switched && ctx.Unmeasured == "" && ctx.Cluster == c.ID
}
