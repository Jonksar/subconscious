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

func followupQueuePath(session string) string {
	return filepath.Join("followups", session+".json")
}

func (a app) readFollowups(session string) ([]followup, error) {
	var pending []followup
	err := readJSONOptional(filepath.Join(a.state, followupQueuePath(session)), &pending)
	return pending, err
}

func (a app) writeFollowups(session string, pending []followup) error {
	path := filepath.Join(a.state, followupQueuePath(session))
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

func (a app) expireFollowups(session string, pending *[]followup, lastStep float64) (bool, error) {
	if pending == nil {
		return false, nil
	}
	now := roundSeconds(a.clock())
	if (sessionState{LastStep: lastStep}).quiet(now) && len(*pending) > 0 {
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
		if err := a.publishContract(contractPublication{Rows: rows, States: []stateWrite{{Path: followupQueuePath(session), Value: raw}}}); err != nil {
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
		if f.TurnsLeft <= 0 && a.startFollowup(session, f, live) {
			changed = true
			continue
		}
		keep = append(keep, f)
	}
	*pending = keep
	return changed, nil
}

func (a app) startFollowup(session string, pending followup, live func() map[string]bool) bool {
	if !a.learningEnabled() {
		return false
	}
	if pending.Job == "" || pending.Job != safeSession(pending.Job) || !validAgent.MatchString(pending.Agent) {
		return true // An invalid queue entry cannot run.
	}
	name := followupLock(session, pending.Agent)
	if slots := live(); slots[name] || len(slots) >= parallelLimit() {
		return false
	}
	if followupLockPending(filepath.Join(a.state, "running", name)) {
		return false
	}
	dir := filepath.Join(a.state, "runs", pending.Job)
	if os.MkdirAll(dir, 0777) != nil || writeJSONAtomic(filepath.Join(dir, "followup.json"), followupWork{pending, session}) != nil {
		return false
	}
	if started, _ := a.startDetached("followup", dir, name, a.spawnFollowup); !started {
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
	// Wait for the hook to remove this entry from the queue and publish the PID.
	lock, err := a.lockState()
	if err != nil {
		return err
	}
	work, err := readFollowupWork(runDir)
	if err != nil {
		lock.Close()
		return err
	}
	defer func() {
		if lock, err := a.lockState(); err == nil {
			defer lock.Close()
			a.releaseSlot(followupLock(work.Session, work.Agent))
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
	start, note, message, done, err := a.followupReviewInput(work)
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

func (a app) followupReviewInput(work followupWork) (ledgerRow, string, string, bool, error) {
	start := ledgerRow{Job: work.Job}
	lock, err := a.lockState()
	if err != nil {
		return start, "", "", false, err
	}
	defer lock.Close()
	ready, err := a.recoverFollowupQueue(work.Session)
	if err != nil {
		return start, "", "", false, err
	}
	if !ready {
		return start, "", "", true, a.enqueueFollowup(work)
	}
	// A hook may have stopped after spawning us but before saving the queue.
	pending, err := a.readFollowups(work.Session)
	if err != nil {
		return start, "", "", false, err
	}
	count := len(pending)
	pending = slices.DeleteFunc(pending, func(f followup) bool { return f.Job == work.Job })
	if len(pending) != count {
		if err := a.writeFollowups(work.Session, pending); err != nil {
			return start, "", "", false, err
		}
	}
	return a.readReviewInput(work.Job)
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
	if _, err := a.recoverFollowupQueue(work.Session); err != nil {
		return err
	}
	work.Tries, work.TurnsLeft = 1, turns
	return a.enqueueFollowup(work)
}

func (a app) recoverFollowupQueue(session string) (bool, error) {
	if err := a.recoverContract(); err != nil {
		var pending contractPublication
		if readErr := readJSON(filepath.Join(a.state, "contract-pending.json"), &pending); readErr != nil {
			return false, errors.Join(err, readErr)
		}
		if slices.ContainsFunc(pending.States, func(write stateWrite) bool {
			return strings.EqualFold(filepath.Clean(write.Path), followupQueuePath(session))
		}) {
			return false, err
		}
		return false, nil
	}
	return true, nil
}

func (a app) enqueueFollowup(work followupWork) error {
	pending, err := a.readFollowups(work.Session)
	if err != nil {
		return err
	}
	for i, entry := range pending {
		if entry.Job == work.Job {
			pending[i] = work.followup
			return a.writeFollowups(work.Session, pending)
		}
	}
	return a.writeFollowups(work.Session, append(pending, work.followup))
}

func (a app) runningFollowup(session, agent, job string) bool {
	_, err := os.Lstat(filepath.Join(a.state, "runs", job, "followup.json"))
	return !errors.Is(err, os.ErrNotExist) && followupLockPending(filepath.Join(a.state, "running", followupLock(session, agent)))
}

func followupLockPending(path string) bool {
	info, err := os.Lstat(path)
	if err != nil {
		return !errors.Is(err, os.ErrNotExist)
	}
	if !info.Mode().IsRegular() {
		return true
	}
	pid, err := lockPID(path)
	if err != nil {
		return !errors.Is(err, os.ErrNotExist)
	}
	return pid > 0 && !processGone(pid)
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
