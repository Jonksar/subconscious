package subconscious

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

const (
	shadowLogFile   = "accounting-shadow.jsonl"
	shadowLogLimit  = 512 * 1024
	shadowTextLimit = 20000
)

type policyObservation struct {
	Schema            int                      `json:"schema"`
	ID                string                   `json:"decision_id"`
	Session           string                   `json:"session"`
	Job               string                   `json:"job_id,omitempty"`
	Features          policyFeatures           `json:"features"`
	PolicyVersion     string                   `json:"policy_version"`
	Incumbent         policyAction             `json:"incumbent"`
	Actual            policyAction             `json:"actual"`
	Proposed          policyAction             `json:"proposed"`
	Feasible          []policyAction           `json:"feasible"`
	Behavior          map[policyAction]float64 `json:"behavior,omitempty"`
	Distribution      map[policyAction]float64 `json:"distribution,omitempty"`
	UnavailableReason string                   `json:"unavailable_reason,omitempty"`
}

func accountingShadowEnabled() bool {
	return os.Getenv("SUBCONSCIOUS_ACCOUNTING_SHADOW") == "1"
}

func accountingOpportunity(mind agent, state *sessionState, text string, tool bool, wake string) *policyObservation {
	matched, seen, unseen := false, false, false
	for _, term := range mind.Words {
		if containsWord(text, term) {
			matched = true
			if state.Words[mind.Name+"/"+term] {
				seen = true
			} else {
				unseen = true
			}
		}
	}
	if wake == "" && !matched {
		return nil
	}
	origin := wake
	if origin == "" || origin == "word" {
		origin = "term"
	}
	phase, prior := "prompt", "unknown"
	if tool {
		phase = "tool"
	}
	if seen {
		prior = "seen"
	}
	incumbent := actionSkip
	if wake != "" || unseen {
		incumbent = actionRun
	}
	return &policyObservation{
		Schema: 1, PolicyVersion: shadowPolicyVersion, Incumbent: incumbent,
		Features: policyFeatures{Origin: origin, Phase: phase, Scope: policyScope(text), Prior: prior,
			Context: "unknown", Version: mind.version().ID},
	}
}

func shadowID() (string, error) {
	var id [16]byte
	_, err := rand.Read(id[:])
	return hex.EncodeToString(id[:]), err
}

func (a app) shadowCapacity(session, agent string, limit int, known map[string]bool) string {
	if known != nil {
		if len(known) >= limit || known[agentLock(session, agent)] {
			return "busy"
		}
		return "ready"
	}
	if limit <= 0 {
		return "busy"
	}
	dir, err := os.Open(filepath.Join(a.state, "running"))
	if errors.Is(err, os.ErrNotExist) {
		return "ready"
	}
	if err != nil {
		return "busy"
	}
	defer dir.Close()
	entries, err := dir.ReadDir(33)
	if len(entries) > 32 || (err != nil && err != io.EOF) {
		return "busy"
	}
	count := 0
	for _, entry := range entries {
		if entry.Type().IsRegular() && strings.HasSuffix(entry.Name(), ".lock") {
			count++
			if count >= limit || entry.Name() == agentLock(session, agent) {
				return "busy"
			}
		}
	}
	return "ready"
}

// The hook already holds the state lock. Logging failures never change a wake decision.
func (a app) recordPolicyObservation(session string, state *sessionState, row *policyObservation, capacity string) {
	if row == nil {
		return
	}
	if !shadowHex(state.ShadowID, 16) {
		id, err := shadowID()
		if err != nil {
			return
		}
		state.ShadowID = id
		if a.writeSession(session, *state) != nil {
			return
		}
	}
	id, err := shadowID()
	if err != nil {
		return
	}
	row.ID, row.Session, row.Features.Capacity = id, state.ShadowID, capacity
	row.Actual, row.Proposed = actionUnavailable, actionUnavailable
	row.Feasible = []policyAction{}
	if capacity != "ready" {
		row.UnavailableReason = capacity
	}
	if capacity == "launch_failed" {
		row.Features.Capacity = "ready"
	}
	if row.Features.Capacity == "ready" {
		row.Feasible = []policyAction{actionRun, actionSkip}
		row.Distribution = accountingShadowDistribution(row.Features, row.Incumbent)
		row.Proposed = actionRun
		if row.Distribution[actionSkip] > row.Distribution[actionRun] {
			row.Proposed = actionSkip
		}
		if capacity == "ready" {
			row.Actual = row.Incumbent
			row.Behavior = map[policyAction]float64{row.Actual: 1}
		}
	}
	_ = a.appendPolicyObservation(*row)
}

func openShadowFile(path string, flags int) (*os.File, error) {
	file, err := os.OpenFile(path, flags|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0600)
	if err != nil {
		return nil, err
	}
	info, err := file.Stat()
	if err == nil && (!info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 || info.Sys().(*syscall.Stat_t).Nlink != 1) {
		err = fmt.Errorf("shadow log must be a private regular file")
	}
	if err != nil {
		file.Close()
		return nil, err
	}
	return file, nil
}

// The caller holds the state lock. A full log keeps its existing observations.
func (a app) appendPolicyObservation(row policyObservation) error {
	data, err := json.Marshal(row)
	if err != nil {
		return err
	}
	data = append(data, '\n')
	file, err := openShadowFile(filepath.Join(a.state, shadowLogFile), os.O_WRONLY|os.O_CREATE|os.O_APPEND)
	if err != nil {
		return err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return err
	}
	if info.Size()+int64(len(data)) > shadowLogLimit {
		return fmt.Errorf("shadow log is full")
	}
	n, err := file.Write(data)
	if err == nil && n != len(data) {
		err = io.ErrShortWrite
	}
	if err != nil {
		return errors.Join(err, file.Truncate(info.Size()))
	}
	return err
}

// The caller holds the state lock. Offline joins read only the bounded shadow log.
func (a app) readPolicyObservations() ([]policyObservation, error) {
	file, err := openShadowFile(filepath.Join(a.state, shadowLogFile), os.O_RDONLY)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, shadowLogLimit+1))
	if err != nil {
		return nil, err
	}
	if len(data) > shadowLogLimit {
		return nil, fmt.Errorf("shadow log exceeds size limit")
	}
	var rows []policyObservation
	ids := map[string]bool{}
	for line := range bytes.SplitSeq(data, []byte("\n")) {
		if len(line) == 0 {
			continue
		}
		var row policyObservation
		decoder := json.NewDecoder(bytes.NewReader(line))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&row); err != nil {
			return nil, err
		}
		if decoder.Decode(new(any)) != io.EOF || !row.valid() || ids[row.ID] {
			return nil, fmt.Errorf("invalid or duplicate shadow observation")
		}
		ids[row.ID] = true
		rows = append(rows, row)
	}
	return rows, nil
}

func shadowHex(value string, length int) bool {
	decoded, err := hex.DecodeString(value)
	return err == nil && len(decoded) == length && strings.ToLower(value) == value
}

func (row policyObservation) valid() bool {
	f := row.Features
	if row.Schema != 1 || row.PolicyVersion != shadowPolicyVersion || !shadowHex(row.ID, 16) ||
		!shadowHex(row.Session, 16) || !shadowHex(f.Version, 32) ||
		(f.Origin != "prompt" && f.Origin != "term" && f.Origin != "turns") ||
		(f.Phase != "prompt" && f.Phase != "tool") ||
		(f.Scope != "accounting" && f.Scope != "ui" && f.Scope != "unknown") ||
		(f.Prior != "seen" && f.Prior != "unknown") || f.Context != "unknown" ||
		(row.Incumbent != actionRun && row.Incumbent != actionSkip) {
		return false
	}
	if row.Job != "" && (row.Actual != actionRun || !evidenceID.MatchString(row.Job)) {
		return false
	}
	if f.Capacity == "ready" {
		expected := accountingShadowDistribution(f, row.Incumbent)
		if len(row.Feasible) != 2 || row.Feasible[0] != actionRun || row.Feasible[1] != actionSkip ||
			len(row.Distribution) != 1 || row.Distribution[row.Proposed] != 1 || expected[row.Proposed] != 1 {
			return false
		}
		if row.UnavailableReason == "launch_failed" {
			return row.Incumbent == actionRun && row.Actual == actionUnavailable && len(row.Behavior) == 0
		}
		return row.UnavailableReason == "" && row.Actual == row.Incumbent &&
			len(row.Behavior) == 1 && row.Behavior[row.Actual] == 1
	}
	return (f.Capacity == "busy" || f.Capacity == "disabled") &&
		(row.UnavailableReason == "" || row.UnavailableReason == f.Capacity) &&
		row.Actual == actionUnavailable && row.Proposed == actionUnavailable && len(row.Feasible) == 0 &&
		len(row.Behavior) == 0 && len(row.Distribution) == 0
}
