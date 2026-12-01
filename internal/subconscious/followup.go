package subconscious

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

const sweepLimit = 3

type followupWork struct {
	followup
	Session string `json:"session"`
}

func followupTurns() int { return envInt("SUBCONSCIOUS_FOLLOWUP", 10) }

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

func (a app) scheduleFollowups(session string, pending *[]followup, tool bool, now float64, live func() map[string]bool) bool {
	if followupTurns() <= 0 {
		return false
	}
	swept := 0
	schedule := func(id string, pending *[]followup, tool bool) bool {
		changed := false
		keep := (*pending)[:0]
		for _, f := range *pending {
			if tool && f.TurnsLeft > 0 {
				f.TurnsLeft--
				changed = true
			}
			due := tool && f.TurnsLeft <= 0
			quiet := now-f.Delivered > noteTTL.Seconds() && swept < sweepLimit
			if (due || quiet) && a.startFollowup(id, f, live) {
				if !due {
					swept++
				}
				changed = true
				continue
			}
			keep = append(keep, f)
		}
		*pending = keep
		return changed
	}
	changed := pending != nil && schedule(session, pending, tool)
	stamp := filepath.Join(a.state, "followups-sweep.json")
	sweepTime := nowSeconds()
	var last float64
	if readJSON(stamp, &last) == nil && sweepTime-last < 60 {
		return changed
	}
	if writeJSONAtomic(stamp, sweepTime) != nil {
		return changed
	}
	entries, _ := os.ReadDir(filepath.Join(a.state, "followups"))
	for _, entry := range entries {
		if swept == sweepLimit {
			break
		}
		id, ok := strings.CutSuffix(entry.Name(), ".json")
		if !ok || !entry.Type().IsRegular() || id == "" || id != safeSession(id) || id == session {
			continue
		}
		pending, err := a.readFollowups(id)
		if err == nil && schedule(id, &pending, false) {
			_ = a.writeFollowups(id, pending)
		}
	}
	return changed
}

func (a app) startFollowup(session string, pending followup, live func() map[string]bool) bool {
	if pending.Job == "" || pending.Job != safeSession(pending.Job) || !validAgent.MatchString(pending.Agent) {
		return true // An invalid queue entry cannot run.
	}
	name := followupLock(session, pending.Agent)
	if slots := live(); slots[name] || len(slots) >= parallelLimit() {
		return false
	}
	dir := filepath.Join(a.state, "runs", pending.Job)
	if os.MkdirAll(dir, 0777) != nil || writeJSON(filepath.Join(dir, "followup.json"), followupWork{pending, session}) != nil {
		return false
	}
	if started, _ := a.startDetached("followup", dir, name, a.spawnFollowup); !started {
		return false
	}
	live()[name] = true
	return true
}

func (a app) runFollowup(runDir string) error {
	// Wait for the hook to remove this entry from the queue and publish the PID.
	lock, err := a.lockState()
	if err != nil {
		return err
	}
	var work followupWork
	err = readJSON(filepath.Join(runDir, "followup.json"), &work)
	if err == nil && (work.Job != filepath.Base(runDir) || work.Job != safeSession(work.Job) ||
		work.Session == "" || work.Session != safeSession(work.Session) || !validAgent.MatchString(work.Agent)) {
		err = errors.New("invalid follow-up")
	}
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
	// A hook may have stopped after spawning us but before saving the queue.
	pending, err := a.readFollowups(work.Session)
	if err == nil {
		count := len(pending)
		pending = slices.DeleteFunc(pending, func(f followup) bool { return f.Job == work.Job })
		if len(pending) != count {
			err = a.writeFollowups(work.Session, pending)
		}
	}
	lock.Close()
	if err != nil {
		return err
	}

	reviewLock, err := a.lockReview(work.Job)
	if err != nil {
		return err
	}
	defer reviewLock.Close()
	start, note, done, err := a.reviewInput(work.Job)
	if err != nil || done || note == "" {
		return err
	}
	excerpt, messages, excerptErr := reviewExcerpt(start.Transcript, work.Delivered)
	if work.Tries == 0 && messages < 3 && nowSeconds()-work.Delivered < noteTTL.Seconds() {
		return a.retryFollowup(work)
	}
	answer := verdict{Verdict: "unclear", Reason: "The transcript after delivery is unavailable."}
	if excerptErr == nil {
		answer, err = judgeNote(start, note, excerpt)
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
	pending, err := a.readFollowups(work.Session)
	if err != nil {
		return err
	}
	work.Tries, work.TurnsLeft = 1, turns
	for i, entry := range pending {
		if entry.Job == work.Job {
			pending[i] = work.followup
			return a.writeFollowups(work.Session, pending)
		}
	}
	return a.writeFollowups(work.Session, append(pending, work.followup))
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
