package subconscious

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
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

func followupQueueWrite(session string, pending []followup) (stateWrite, error) {
	raw, err := json.Marshal(pending)
	return stateWrite{Path: filepath.Join("followups", session+".json"), Value: raw}, err
}

func (a app) expireFollowups(session string, pending *[]followup, lastStep float64, reviewing string) (bool, error) {
	if pending == nil {
		return false, nil
	}
	now := roundSeconds(a.clock())
	if (sessionState{LastStep: lastStep}).quiet(now) && len(*pending) > 0 {
		var rows []map[string]any
		var keep []followup
		for _, f := range *pending {
			if a.runningFollowup(session, f.Agent, f.Job) || (f.JudgeStarted && f.Job != reviewing && a.reviewInProgress(f.Job)) {
				keep = append(keep, f)
				continue
			}
			rows = append(rows, map[string]any{"event": "followup_expired", "job": f.Job, "agent": f.Agent, "session": session, "at": now})
		}
		if len(rows) == 0 {
			return false, nil
		}
		write, err := followupQueueWrite(session, keep)
		if err != nil {
			return false, err
		}
		if err := a.publishContract(contractPublication{Rows: rows, States: []stateWrite{write}}); err != nil {
			return false, err
		}
		*pending = keep
		return true, nil
	}
	return false, nil
}

func (a app) scheduleFollowups(session string, pending *[]followup, lastStep float64, tool bool, live func() map[string]bool) (bool, error) {
	if changed, err := a.expireFollowups(session, pending, lastStep, ""); changed || err != nil {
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

func (a app) startFollowup(session string, pending followup, live func() map[string]bool) bool {
	if pending.JudgeStarted || !a.learningEnabled() {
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
	start, note, message, done, err := a.reviewInput(work.Job, false)
	if err != nil {
		return err
	}
	if done || note == "" {
		return a.dropFollowup(work)
	}
	pending, err := a.readFollowups(work.Session)
	if err != nil {
		return err
	}
	if slices.ContainsFunc(pending, func(f followup) bool { return f.Job == work.Job && f.JudgeStarted }) {
		return nil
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
		claimed, err := a.claimFollowupJudge(work.Session, work.Job, false)
		if err != nil || !claimed {
			return err
		}
		answer, err = a.judgeNote(start, note, message, excerpt)
		if err != nil {
			if work.Tries == 0 {
				return a.retryFollowup(work)
			}
			return a.dropFollowup(work)
		}
	}
	if answer.Verdict == "unclear" && work.Tries == 0 {
		return a.retryFollowup(work)
	}
	return a.saveVerdict(start, work.Session, work.Agent, "followup", answer)
}

func (a app) claimFollowupJudge(session, job string, manual bool) (bool, error) {
	lock, err := a.lockState()
	if err != nil {
		return false, err
	}
	defer lock.Close()
	if !a.learningEnabled() {
		return false, nil
	}
	if err := a.recoverContract(); err != nil {
		return false, err
	}
	var pending []followup
	if session != "" && session == safeSession(session) {
		pending, err = a.readFollowups(session)
		if err != nil {
			return false, err
		}
	}
	find := func(f followup) bool { return f.Job == job }
	i := slices.IndexFunc(pending, find)
	if manual {
		if i == -1 {
			rows, err := a.readLedger()
			return err == nil && !slices.ContainsFunc(rows, func(row ledgerRow) bool {
				return row.Job == job && reviewTerminal(row.Event)
			}), err
		}
		if err := a.expireReviewFollowups(session, &pending, job); err != nil {
			return false, err
		}
		i = slices.IndexFunc(pending, find)
		if i == -1 {
			return false, nil
		}
	}
	if i == -1 {
		return true, nil
	}
	if pending[i].JudgeStarted {
		return false, nil
	}
	pending[i].JudgeStarted = true
	err = a.writeFollowups(session, pending)
	return err == nil, err
}

func (a app) resetFollowupJudge(session, job string) error {
	if session == "" || session != safeSession(session) {
		return nil
	}
	lock, err := a.lockState()
	if err != nil {
		return err
	}
	defer lock.Close()
	return a.persistFollowupUpdate(session, func(pending []followup) ([]followup, bool) {
		i := slices.IndexFunc(pending, func(f followup) bool { return f.Job == job })
		if i == -1 || !pending[i].JudgeStarted {
			return pending, false
		}
		pending[i].JudgeStarted = false
		return pending, true
	})
}

func (a app) followupsWithoutJob(session, job string) ([]followup, bool, error) {
	pending, err := a.readFollowups(session)
	if err != nil {
		return nil, false, err
	}
	pending, changed := removeFollowup(pending, job)
	return pending, changed, nil
}

func removeFollowup(pending []followup, job string) ([]followup, bool) {
	count := len(pending)
	pending = slices.DeleteFunc(pending, func(f followup) bool { return f.Job == job })
	return pending, len(pending) != count
}

func (a app) dropFollowup(work followupWork) error {
	lock, err := a.lockState()
	if err != nil {
		return err
	}
	defer lock.Close()
	if !a.learningEnabled() {
		return nil
	}
	if err := a.recoverContract(); err != nil {
		return err
	}
	pending, changed, err := a.followupsWithoutJob(work.Session, work.Job)
	if err != nil || !changed {
		return err
	}
	return a.writeFollowups(work.Session, pending)
}

func (a app) retryFollowup(work followupWork) error {
	turns := followupTurns()
	if turns <= 0 {
		return a.dropFollowup(work)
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
	work.JudgeStarted = false
	return a.persistFollowupUpdate(work.Session, func(pending []followup) ([]followup, bool) {
		i := slices.IndexFunc(pending, func(f followup) bool { return f.Job == work.Job })
		if i >= 0 {
			pending[i] = work.followup
			return pending, true
		}
		return append(pending, work.followup), true
	})
}

func (a app) persistFollowupUpdate(session string, update func([]followup) ([]followup, bool)) error {
	journal := filepath.Join(a.state, "contract-pending.json")
	recoveryErr := a.recoverContract()
	var publication contractPublication
	if recoveryErr != nil {
		if err := readJSON(journal, &publication); err != nil {
			return errors.Join(recoveryErr, err)
		}
	}

	path := filepath.Join("followups", session+".json")
	i := slices.IndexFunc(publication.States, func(write stateWrite) bool { return write.Path == path })
	var pending []followup
	var err error
	if i >= 0 {
		err = json.Unmarshal(publication.States[i].Value, &pending)
	} else {
		pending, err = a.readFollowups(session)
	}
	if err != nil {
		return errors.Join(recoveryErr, err)
	}
	pending, changed := update(pending)
	if !changed {
		return nil
	}
	if recoveryErr == nil {
		if err = a.writeFollowups(session, pending); err == nil {
			return nil
		}
	}
	write, encodeErr := followupQueueWrite(session, pending)
	if encodeErr != nil {
		return errors.Join(recoveryErr, err, encodeErr)
	}
	if recoveryErr == nil {
		return errors.Join(err, a.stageContract(contractPublication{States: []stateWrite{write}}))
	}
	if i >= 0 {
		publication.States[i] = write
	} else {
		publication.States = append(publication.States, write)
	}
	return errors.Join(recoveryErr, a.writeState(journal, publication))
}

func (a app) runningFollowup(session, agent, job string) bool {
	if job == "" || job != safeSession(job) {
		return false
	}
	record, pending, _ := a.followupSlotStatus(filepath.Join(a.state, "running", followupLock(session, agent)))
	if !pending {
		return false
	}
	if record.Job != "" {
		return record.Job == job
	}
	if record.PID <= 0 {
		return false
	}
	work, err := readFollowupWork(filepath.Join(a.state, "runs", job))
	return err == nil && work.Session == session && work.Agent == agent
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
		return runningLock{}, fresh && !errors.Is(err, os.ErrNotExist), false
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
	locked, err := tryLockExclusive(file)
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
	return name + followupLockSuffix
}

func (a app) releaseSlot(name string) {
	path := filepath.Join(a.state, "running", name)
	if pid, err := lockPID(path); err == nil && pid == os.Getpid() {
		_ = os.Remove(path)
	}
}
