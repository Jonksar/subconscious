package subconscious

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime/debug"
	"slices"
	"strings"
	"time"
)

type followupWork struct {
	followup
	Session string `json:"session"`
}

func followupTurns() int { return envInt("SUBCONSCIOUS_FOLLOWUP", 10) }

// followupIdle is how long a session may be quiet before a follow-up still
// queued in it stops holding settlement.
const followupIdle = 24 * time.Hour

func (a app) readFollowups(session string) ([]followup, error) {
	var pending []followup
	err := readJSONOptional(filepath.Join(a.state, "followups", session+".json"), &pending)
	return pending, err
}

func (a app) writeFollowups(session string, pending []followup) error {
	path := filepath.Join(a.state, "followups", session+".json")
	if len(pending) == 0 {
		err := os.Remove(path)
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	return writeJSONAtomic(path, pending)
}

func (a app) canReplaceFollowupQueue() bool {
	probe, err := os.CreateTemp(filepath.Join(a.state, "followups"), ".expiry-probe-*")
	if err != nil {
		return false
	}
	path := probe.Name()
	err = probe.Close()
	if err == nil {
		err = writeFileAtomic(path, []byte("null\n"), keepTempPermissions)
	}
	return errors.Join(err, os.Remove(path)) == nil
}

func (a app) expireFollowups(session string, pending *[]followup, lastStep float64) (bool, error) {
	if pending == nil {
		return false, nil
	}
	now := roundSeconds(a.clock())
	if (sessionState{LastStep: lastStep}).quiet(now, *pending) && len(*pending) > 0 {
		var rows []map[string]any
		var keep []followup
		for _, f := range *pending {
			if a.runningFollowup(session, f.Agent, f.Job) {
				keep = append(keep, f)
				continue
			}
			rows = append(rows, map[string]any{"event": "followup_expired", "job": f.Job, "agent": f.Agent, "session": session, "at": now})
		}
		if len(rows) == 0 {
			return false, nil
		}
		raw, err := json.Marshal(keep)
		if err != nil {
			return false, err
		}
		if err := a.publishContract(contractPublication{Rows: rows, States: []stateWrite{{Path: filepath.Join("followups", session+".json"), Value: raw}}}); err != nil {
			return false, err
		}
		*pending = keep
		return true, nil
	}
	return false, nil
}

func (a app) scheduleFollowups(session string, pending *[]followup, lastStep float64, tool bool, live func() map[string]bool) (bool, error) {
	if changed, err := a.expireFollowups(session, pending, lastStep); changed || err != nil {
		return changed, err
	}
	if pending == nil || !tool || followupTurns() <= 0 || !a.learningEnabled() {
		return false, nil
	}
	changed := false
	keep := (*pending)[:0]
	for _, f := range *pending {
		if f.TurnsLeft > 0 {
			f.TurnsLeft--
			changed = true
		}
		if f.TurnsLeft <= 0 {
			if f.Job == "" || f.Job != safeSession(f.Job) || !validAgent.MatchString(f.Agent) {
				changed = true
				continue
			}
			a.startFollowup(session, f, live)
		}
		keep = append(keep, f)
	}
	*pending = keep
	return changed, nil
}

func readFollowupWork(runDir string) (followupWork, error) {
	var work followupWork
	path := filepath.Join(runDir, "followup.json")
	info, err := os.Lstat(path)
	if err != nil {
		return work, err
	}
	if !info.Mode().IsRegular() {
		return work, errors.New("invalid follow-up")
	}
	err = readJSON(path, &work)
	if err == nil && (work.Job != filepath.Base(runDir) || work.Job != safeSession(work.Job) ||
		work.Session == "" || work.Session != safeSession(work.Session) || !validAgent.MatchString(work.Agent)) {
		err = errors.New("invalid follow-up")
	}
	return work, err
}

func probeFollowupWork(runDir string) (work followupWork, unreadable bool) {
	work, err := readFollowupWork(runDir)
	if err != nil {
		var pathErr *os.PathError
		return followupWork{}, !errors.Is(err, os.ErrNotExist) && errors.As(err, &pathErr)
	}
	return work, false
}

func (a app) startFollowup(session string, pending followup, live func() map[string]bool) bool {
	if !a.learningEnabled() {
		return false
	}
	name := followupLock(session, pending.Agent)
	if slots := live(); slots[name] || len(slots) >= parallelLimit() {
		return false
	}
	if _, pending, _ := a.followupSlotStatus(filepath.Join(a.state, "running", name)); pending {
		return false
	}
	dir := filepath.Join(a.state, "runs", pending.Job)
	if os.MkdirAll(dir, 0777) != nil || writeJSONAtomic(filepath.Join(dir, "followup.json"), followupWork{pending, session}) != nil {
		return false
	}
	if started, _ := a.startDetached("followup", dir, name, a.spawnFollowup, runningLock{Job: pending.Job}); !started {
		return false
	}
	live()[name] = true
	return true
}

func (a app) runFollowup(runDir string) error {
	lock, err := a.lockState()
	if err != nil {
		return err
	}
	work, err := readFollowupWork(runDir)
	if err != nil {
		lock.Close()
		return err
	}
	slot := followupLock(work.Session, work.Agent)
	lease, err := a.leaseFollowupSlot(runDir, slot, work.Job)
	if err != nil {
		lock.Close()
		return err
	}
	defer func() {
		lock, err := a.lockState()
		lease.Close()
		if err == nil {
			defer lock.Close()
			a.releaseSlot(slot)
		}
	}()
	if !a.learningEnabled() {
		lock.Close()
		return nil
	}
	lock.Close()

	reviewLock, err := a.lockReview(work.Job)
	if err != nil {
		return err
	}
	defer reviewLock.Close()
	start, note, message, done, err := a.reviewInput(work.Job, work.Session)
	if err != nil || done || note == "" {
		return err
	}
	excerpt, messages, excerptErr := reviewExcerpt(start.Transcript, work.Delivered)
	if work.Tries == 0 && messages < 3 && nowSeconds()-work.Delivered < noteTTL.Seconds() {
		return a.retryFollowup(work)
	}
	if !a.learningEnabled() {
		return nil
	}
	answer := verdict{Verdict: "unclear", Reason: "The transcript after delivery is unavailable."}
	if excerptErr == nil {
		debug.FreeOSMemory() // what the ledger and transcript took: the model needs minutes
		answer, err = a.judgeNote(start, note, message, excerpt)
		if err != nil {
			if work.Tries == 0 {
				return a.retryFollowup(work)
			}
			return nil
		}
	}
	if answer.Verdict == "unclear" && work.Tries == 0 {
		return a.retryFollowup(work)
	}
	return a.saveVerdict(start, work.Agent, "followup", answer)
}

func (a app) retryFollowup(work followupWork) error {
	turns := followupTurns()
	if turns <= 0 {
		return nil
	}
	lock, err := a.lockState()
	if err != nil {
		return err
	}
	defer lock.Close()
	if !a.learningEnabled() {
		return nil
	}
	work.Tries, work.TurnsLeft = 1, turns
	journal := filepath.Join(a.state, "contract-pending.json")
	var publication map[string]json.RawMessage
	if err := readJSONOptional(journal, &publication); err != nil {
		return err
	}
	var states []map[string]json.RawMessage
	if raw, ok := publication["states"]; ok {
		if err := json.Unmarshal(raw, &states); err != nil {
			return err
		}
	}
	queuePath := filepath.Join("followups", work.Session+".json")
	var pending []followup
	var target map[string]json.RawMessage
	hasFollowupWrite := false
	for _, write := range slices.Backward(states) {
		var path string
		if err := json.Unmarshal(write["path"], &path); err != nil {
			return err
		}
		if path != queuePath {
			if filepath.Dir(path) == "followups" && filepath.Ext(path) == ".json" {
				hasFollowupWrite = true
			}
			continue
		}
		if err := json.Unmarshal(write["value"], &pending); err != nil {
			return err
		}
		target = write
		break
	}
	if target == nil {
		pending, err = a.readFollowups(work.Session)
		if err != nil {
			return err
		}
	}
	pending = withFollowupRetry(pending, work.followup)
	var queueErr error
	if target == nil {
		queueErr = a.writeFollowups(work.Session, pending)
		if queueErr == nil || !hasFollowupWrite {
			return queueErr
		}
		path, _ := json.Marshal(queuePath)
		target = map[string]json.RawMessage{"path": path}
		states = append(states, target)
	}
	target["value"], err = json.Marshal(pending)
	if err != nil {
		return errors.Join(queueErr, err)
	}
	publication["states"], err = json.Marshal(states)
	if err != nil {
		return errors.Join(queueErr, err)
	}
	if err := a.writeState(journal, publication); err != nil || queueErr != nil {
		return errors.Join(queueErr, err)
	}
	return a.recoverContract()
}

func withFollowupRetry(pending []followup, retry followup) []followup {
	i := slices.IndexFunc(pending, func(entry followup) bool { return entry.Job == retry.Job })
	if i < 0 {
		return append(pending, retry)
	}
	pending[i] = retry
	return pending
}

func (a app) runningFollowup(session, agent, job string) bool {
	if job == "" || job != safeSession(job) {
		return false
	}
	slot := followupLock(session, agent)
	record, pending, _ := a.followupSlotStatus(filepath.Join(a.state, "running", slot))
	if !pending {
		return false
	}
	if record.Job != "" {
		return record.Job == job
	}
	if record.PID <= 0 {
		return true
	}
	work, unreadable := probeFollowupWork(filepath.Join(a.state, "runs", job))
	return unreadable || work.Job != "" && followupLock(work.Session, work.Agent) == slot
}

func (a app) followupSlotStatus(path string) (owner runningLock, pending, counted bool) {
	info, err := os.Lstat(path)
	if err != nil {
		return runningLock{}, !errors.Is(err, os.ErrNotExist), false
	}
	fresh := time.Since(info.ModTime()) <= runningLockTTL()
	if !info.Mode().IsRegular() {
		return runningLock{}, fresh, false
	}
	record, err := readRunningLock(path)
	if err != nil {
		var pathErr *os.PathError
		return runningLock{}, !errors.Is(err, os.ErrNotExist) && (fresh || errors.As(err, &pathErr)), false
	}
	if record.PID > 0 && processGone(record.PID) {
		return record, false, false
	}
	if fresh {
		return record, true, true
	}
	if record.Job == "" || record.Job != safeSession(record.Job) {
		return runningLock{}, false, false
	}
	file, err := openFollowupWork(filepath.Join(a.state, "runs", record.Job))
	if err != nil {
		return record, !errors.Is(err, os.ErrNotExist), false
	}
	defer file.Close()
	locked, err := tryLockShared(file)
	return record, err != nil || !locked, false
}

func openFollowupWork(runDir string) (*os.File, error) {
	path := filepath.Join(runDir, "followup.json")
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, errors.New("invalid follow-up")
	}
	return os.OpenFile(path, os.O_RDWR, 0)
}

func (a app) leaseFollowupSlot(runDir, name, job string) (*os.File, error) {
	path := filepath.Join(a.state, "running", name)
	record, err := readRunningLock(path)
	if err != nil {
		return nil, err
	}
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if time.Since(info.ModTime()) > runningLockTTL() || record.PID != os.Getpid() || (record.Job != "" && record.Job != job) {
		return nil, errors.New("follow-up reservation is no longer owned by this worker")
	}
	file, err := openFollowupWork(runDir)
	if err != nil {
		return nil, err
	}
	if locked, err := tryLockExclusive(file); err != nil || !locked {
		file.Close()
		if err != nil {
			return nil, err
		}
		return nil, errors.New("follow-up slot is already locked")
	}
	if record.Job == "" {
		if err := a.writeState(path, runningLock{PID: os.Getpid(), Job: job}); err != nil {
			file.Close()
			return nil, err
		}
	}
	return file, nil
}

const followupLockSuffix = ".followup.lock"

func followupLockSession(name string) (string, bool) {
	stem, followup := strings.CutSuffix(name, followupLockSuffix)
	session, _, named := strings.Cut(stem, "+")
	return session, followup && named
}

func followupLock(session, agent string) string {
	name := strings.TrimSuffix(agentLock(session, agent), ".lock")
	if agent == "research" {
		name += "+"
	}
	return name + ".followup.lock"
}

func (a app) releaseSlot(name string) {
	path := filepath.Join(a.state, "running", name)
	if pid, err := lockPID(path); err == nil && pid == os.Getpid() {
		_ = os.Remove(path)
	}
}
