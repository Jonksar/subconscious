package subconscious

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

const (
	noteTTL = 2 * time.Hour
	runTTL  = 3 * 24 * time.Hour
)

func statePath() (string, error) {
	home, homeErr := os.UserHomeDir()
	value, set := os.LookupEnv("SUBCONSCIOUS_STATE")
	if !set {
		if homeErr != nil {
			return "", homeErr
		}
		value = filepath.Join(home, ".cache", "subconscious")
	}
	if value == "~" || strings.HasPrefix(value, "~/") {
		if homeErr != nil {
			return "", homeErr
		}
		value = filepath.Join(home, strings.TrimPrefix(value[1:], "/"))
	}
	return filepath.Abs(value)
}

func nowSeconds() float64 { return float64(time.Now().UnixNano()) / 1e9 }

func roundSeconds(s float64) float64 { return math.Round(s*10) / 10 }

func runPrefix() string { return time.Now().Format("20060102-150405-") }

func printJSON(w io.Writer, value any, indent string) error {
	encoder := json.NewEncoder(w)
	encoder.SetEscapeHTML(false)
	encoder.SetIndent("", indent)
	return encoder.Encode(value)
}

func encodeJSON(w io.Writer, value any) error { return printJSON(w, value, "") }

func writeJSON(path string, value any) error {
	var data bytes.Buffer
	if err := encodeJSON(&data, value); err != nil {
		return err
	}
	return os.WriteFile(path, data.Bytes(), 0666)
}

func writeJSONAtomic(path string, value any) error {
	var data bytes.Buffer
	if err := encodeJSON(&data, value); err != nil {
		return err
	}
	return writeFileAtomic(path, data.Bytes(), keepTempPermissions)
}

// Keep CreateTemp's 0600 permissions as restricted by the process umask.
const keepTempPermissions os.FileMode = ^os.FileMode(0)

func writeFileAtomic(path string, data []byte, perm os.FileMode) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), ".subconscious-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if perm != keepTempPermissions {
		if err := tmp.Chmod(perm); err != nil {
			tmp.Close()
			return err
		}
	}
	_, writeErr := tmp.Write(data)
	if err := errors.Join(writeErr, tmp.Close()); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

func readJSON(path string, value any) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	return json.Unmarshal(data, value)
}

func readJSONOptional(path string, value any) error {
	err := readJSON(path, value)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

func (a app) ledger(record map[string]any) error {
	return a.ledgerBatch([]map[string]any{record})
}

// Inventor spend rows must survive a crash, so they are synced to disk.
func durableEvent(event any) bool {
	return event == "inventor_call_started" || event == "inventor_call_finished" || event == "inventor_published"
}

// The state lock serializes appends from hooks and workers.
func (a app) ledgerBatch(records []map[string]any) error {
	if _, err := a.recoverContractRows(); err != nil {
		return err
	}
	if len(records) == 0 {
		return nil
	}
	if err := os.MkdirAll(a.state, 0777); err != nil {
		return err
	}
	var data bytes.Buffer
	for _, record := range records {
		if _, ok := record["at"]; !ok {
			record["at"] = roundSeconds(nowSeconds())
		}
		if err := encodeJSON(&data, record); err != nil {
			return err
		}
	}
	durable := slices.ContainsFunc(records, func(record map[string]any) bool { return durableEvent(record["event"]) })
	file, err := os.OpenFile(filepath.Join(a.state, "ledger.jsonl"), os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0666)
	if err != nil {
		return err
	}
	info, statErr := file.Stat()
	n, err := file.Write(data.Bytes())
	if n > 0 && n < data.Len() && statErr == nil && info.Mode().IsRegular() {
		err = errors.Join(err, file.Truncate(info.Size()))
	}
	if err == nil && durable {
		err = file.Sync()
	}
	if err := errors.Join(err, file.Close()); err != nil {
		return err
	}
	for _, record := range records {
		switch record["event"] {
		case "delivered", "withheld", "expired", "merged":
			id, _ := record["job"].(string)
			a.saveReceipt(id, ".note-terminal")
		case "bound", "bind-failed":
			group, _ := record["group"].(string)
			a.saveReceipt(group, ".bound-terminal")
		}
	}
	return nil
}

func (a app) saveReceipt(id, name string) {
	if id != "" && id == safeSession(id) && !a.hasReceipt(id, name) {
		path := filepath.Join(a.state, "runs", id, name)
		if os.MkdirAll(filepath.Dir(path), 0700) == nil {
			_ = writeFileAtomic(path, nil, keepTempPermissions)
		}
	}
}

func (a app) hasReceipt(id, name string) bool {
	if id == "" || id != safeSession(id) {
		return false
	}
	_, err := os.Stat(filepath.Join(a.state, "runs", id, name))
	return err == nil
}

func (a app) noteTerminal(id string) bool { return a.hasReceipt(id, ".note-terminal") }

func (a app) boundTerminal(group string) bool { return a.hasReceipt(group, ".bound-terminal") }

// Lock the state directory across cap checks, PID publication and note claims.
func (a app) lockState() (*os.File, error) {
	if err := os.MkdirAll(a.state, 0777); err != nil {
		return nil, err
	}
	return a.lockExistingState()
}

func (a app) lockExistingState() (*os.File, error) {
	dir, err := openStateLock(a.state)
	if err != nil {
		return nil, err
	}
	if err := lockExclusive(dir); err != nil {
		dir.Close()
		return nil, err
	}
	return dir, nil
}

func (a app) disabled() bool {
	_, err := os.Stat(filepath.Join(a.state, "off"))
	return os.Getenv("SUBCONSCIOUS") == "off" || err == nil
}

func (a app) setDisabled(off bool) error {
	if err := os.MkdirAll(a.state, 0777); err != nil {
		return err
	}
	path := filepath.Join(a.state, "off")
	if !off {
		err := os.Remove(path)
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE, 0666)
	if err != nil {
		return err
	}
	now := time.Now()
	return errors.Join(f.Close(), os.Chtimes(path, now, now))
}

type runningLock struct {
	PID   int    `json:"pid"`
	Job   string `json:"job,omitempty"`
	Group string `json:"group,omitempty"`
}

func readRunningLock(path string) (runningLock, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return runningLock{}, err
	}
	if len(data) == 0 {
		return runningLock{}, nil
	}
	text := strings.TrimSpace(string(data))
	if strings.HasPrefix(text, "{") {
		var lock runningLock
		err := json.Unmarshal(data, &lock)
		return lock, err
	}
	pid, err := strconv.Atoi(text)
	return runningLock{PID: pid}, err
}

func lockPID(path string) (int, error) {
	lock, err := readRunningLock(path)
	return lock.PID, err
}

func parallelLimit() int { return envInt("SUBCONSCIOUS_MAX_PARALLEL", 4) }

func runningLockTTL() time.Duration { return researchTimeout() + 120*time.Second }

// workerLease is the file in a worker's run directory that the hook creates and
// the worker keeps locked for its whole life. The system releases the lock when the process ends, however
// it ends, so unlike a PID it cannot name some later process.
const workerLease = "worker.lease"

func holdWorkerLease(runDir string) (*os.File, error) {
	file, err := os.OpenFile(filepath.Join(runDir, workerLease), os.O_RDWR, 0)
	if err != nil {
		return nil, err
	}
	if err := lockExclusive(file); err != nil {
		file.Close()
		return nil, err
	}
	return file, nil
}

// workerRunning reports whether the worker of job still holds its lease.
func (a app) workerRunning(job string) bool {
	if job == "" || job != safeSession(job) {
		return false
	}
	file, err := os.OpenFile(filepath.Join(a.state, "runs", job, workerLease), os.O_RDWR, 0)
	if err != nil {
		return false
	}
	defer file.Close()
	locked, err := tryLockShared(file) // shared, or two probes would each see a worker
	return err == nil && !locked
}

// slotExpired reports whether a research slot of this age no longer
// stands for a running worker. On a loaded machine a worker outlives the slot's
// lifetime; treating it as gone starts another worker and loads the machine
// further, and settles its cost as unknown.
func (a app) slotExpired(age time.Duration, job string) bool {
	return age > runningLockTTL() && !a.workerRunning(job)
}

func (a app) liveLocks() map[string]bool {
	dir := filepath.Join(a.state, "running")
	entries, _ := os.ReadDir(dir)
	live := make(map[string]bool)
	for _, entry := range entries {
		path := filepath.Join(dir, entry.Name())
		if _, followup := followupLockSession(entry.Name()); followup {
			_, pending, counted := a.followupSlotStatus(path)
			if !pending {
				_ = os.Remove(path)
			}
			if counted {
				live[entry.Name()] = true
			}
			continue
		}
		if !strings.HasSuffix(entry.Name(), ".lock") || !entry.Type().IsRegular() {
			continue
		}
		info, err := entry.Info()
		if err != nil {
			continue
		}
		lock, lockErr := readRunningLock(path)
		old := a.slotExpired(time.Since(info.ModTime()), lock.Job)
		gone := lockErr == nil && lock.PID > 0 && processGone(lock.PID)
		if old || gone {
			if os.Remove(path) == nil {
				continue
			}
		}
		if lockErr == nil {
			live[entry.Name()] = true
		}
	}
	return live
}

type ledgerRow struct {
	Watch        map[string]float64   `json:"watch,omitempty"`
	Watches      map[string]watchDraw `json:"watch_draws,omitempty"`
	BillingBasis string               `json:"billing_basis"`
	Stage        string               `json:"stage"`
	Version      *agentVersion        `json:"agent_version"`
	Decision     *decisionEvidence    `json:"decision"`
	Candidate    *inventorCandidate   `json:"candidate"`
	Trial        *inventorTrial       `json:"trial"`
	Attempt      string               `json:"attempt_id"`
	Calls        []pricedCall         `json:"priced_calls"`
	Reserve      float64              `json:"reserved_usd"`
	Cohort       string               `json:"cohort"`
	Scope        string               `json:"scope"`
	Cursor       int                  `json:"cursor"`
	Phase        string               `json:"phase"`

	Cwd          string          `json:"cwd"`
	When         string          `json:"when"`
	Stimulus     string          `json:"stimulus"`
	Steps        int             `json:"steps"`
	Interval     int             `json:"interval"`
	Word         string          `json:"word"`
	Parent       string          `json:"parent"`
	WithholdP    float64         `json:"withhold_p"`
	Woke         *bool           `json:"woke"`
	By           string          `json:"by"`
	Cause        string          `json:"cause"`
	Evidence     string          `json:"evidence"`
	Reason       string          `json:"reason"`
	Agent        string          `json:"agent"`
	Group        string          `json:"group"`
	Kept         int             `json:"kept"`
	Merged       int             `json:"merged"`
	Conflicts    int             `json:"conflicts"`
	At           float64         `json:"at"`
	Event        string          `json:"event"`
	Job          string          `json:"job"`
	Session      string          `json:"session"`
	Via          string          `json:"via"`
	Useful       bool            `json:"useful"`
	RawExit      json.RawMessage `json:"exit"`
	Seconds      json.Number     `json:"seconds"`
	Note         string          `json:"note"`
	Sources      json.RawMessage `json:"sources,omitempty"`
	Kind         string          `json:"kind"`
	Claim        string          `json:"claim"`
	Action       string          `json:"action"`
	Message      string          `json:"message"`
	MessageBytes int             `json:"message_bytes,omitempty"`
	Prompt       string          `json:"prompt"`
	Transcript   string          `json:"transcript"`
	Verdict      string          `json:"verdict"`
	Effect       string          `json:"effect"`
	QuoteCost    *quotePrice     `json:"quote_cost,omitempty"`
	RetireCheck  bool            `json:"retirement_check"`
	SelectedBy   string          `json:"selected_by"`
	Scored       int             `json:"scored"`
	NetUSD       *float64        `json:"net_usd"`
	InputTokens  *int64          `json:"input_tokens"`
	CachedTokens *int64          `json:"cached_input_tokens"`
	OutputTokens *int64          `json:"output_tokens"`
	Model        string          `json:"model"`

	Segment   int      `json:"segment"`
	Task      string   `json:"task"`
	Workspace string   `json:"workspace"`
	Repo      string   `json:"repo"`
	Branch    string   `json:"branch"`
	Base      string   `json:"base"`
	Head      string   `json:"head"`
	Cluster   string   `json:"cluster"`
	Clusters  []string `json:"clusters"`
	Tasks     []string `json:"tasks"`

	Accepted json.RawMessage `json:"accepted"`
	Features json.RawMessage `json:"features"`

	// Assignment (S4): period_started, learning_switched, cluster_started, rule_eligible.
	Period        int                 `json:"period"`
	Seed          string              `json:"seed"`
	Series        int                 `json:"series"`
	Settings      *experimentSettings `json:"settings"`
	On            *bool               `json:"on"`
	Learning      *bool               `json:"learning"`
	Holdout       *bool               `json:"holdout"`
	HoldoutP      float64             `json:"holdout_p"`
	Arm           *bool               `json:"arm"`
	Draw          float64             `json:"draw"`
	CohortTasks   []string            `json:"-"` // rule_eligible's cohort; see UnmarshalJSON
	TaskCount     int                 `json:"-"` // outcome_settled's tasks, a count; see UnmarshalJSON
	OutcomeStatus string              `json:"-"`
	OutcomeUSD    *float64            `json:"-"`
	SpendUSD      *float64            `json:"-"`
	KnownSpendUSD float64             `json:"-"`
}

// hideStaleOutcomes renames the outcome rows no reader may count: an older
// row for an outcome written again, and every outcome of a cluster with no
// cluster_started row in a ledger that records assignments.
func hideStaleOutcomes(rows []*ledgerRow) {
	assigned := map[string]bool{}
	for _, r := range rows {
		if r.Event == "cluster_started" {
			assigned[r.Cluster] = true
		}
	}
	latest := map[string]bool{}
	for i := len(rows) - 1; i >= 0; i-- {
		r := rows[i]
		if r.Event != "outcome_settled" {
			continue
		}
		key := outcomeKey(r.Kind, r.Cluster, r.Agent, r.Stimulus)
		if latest[key] || len(assigned) > 0 && !assigned[r.Cluster] {
			r.Event = supersededEvent
		}
		latest[key] = true
	}
}

func (r ledgerRow) launchFailed() bool { return r.Event == "finished" && r.Cause == "launch_failed" }

// UnmarshalJSON reads the three fields the ledger holds in two shapes each:
// cohort is an inventor cohort name (Cohort) or rule_eligible's task ids
// (CohortTasks); tasks is a list of task ids (Tasks) or outcome_settled's count
// (TaskCount); arm is rule_eligible's bool or outcome_settled's arm name, both
// read into Arm as true for the withheld arm. Optional dashboard prices
// must not invalidate an otherwise usable review or settlement.
func (r *ledgerRow) UnmarshalJSON(data []byte) error {
	type plain ledgerRow
	row := struct {
		*plain
		Cohort json.RawMessage `json:"cohort"`
		Tasks  json.RawMessage `json:"tasks"`
		Arm    json.RawMessage `json:"arm"`
		Status json.RawMessage `json:"status"`
		Quote  json.RawMessage `json:"quote_cost"`
	}{plain: (*plain)(r)}
	if err := json.Unmarshal(data, &row); err != nil {
		return err
	}
	if len(row.Quote) > 0 {
		var price quotePrice
		if json.Unmarshal(row.Quote, &price) == nil && price.valid() {
			r.QuoteCost = &price
		} else {
			r.QuoteCost = nil
		}
	}
	present := func(raw json.RawMessage) []byte {
		if text := bytes.TrimSpace(raw); len(text) > 0 && string(text) != "null" {
			return text
		}
		return nil
	}
	// The second shape is accepted only on the event the plan gives it to;
	// anywhere else a mistyped field stays an error.
	var errs []error
	if r.Event == "outcome_settled" {
		_ = json.Unmarshal(row.Status, &r.OutcomeStatus)
		if r.Kind == "system_cost" && r.OutcomeStatus == statusComplete {
			var cost struct {
				USD        json.RawMessage `json:"usd"`
				Spend      json.RawMessage `json:"spend_usd"`
				KnownSpend json.RawMessage `json:"known_spend_usd"`
			}
			if json.Unmarshal(data, &cost) == nil {
				amount := func(raw json.RawMessage) *float64 {
					var value *float64
					if json.Unmarshal(raw, &value) != nil || value == nil || !money(*value) {
						return nil
					}
					return value
				}
				r.OutcomeUSD, r.SpendUSD = amount(cost.USD), amount(cost.Spend)
				var subtotal float64
				if json.Unmarshal(cost.KnownSpend, &subtotal) == nil && money(subtotal) {
					r.KnownSpendUSD = subtotal
				}
			}
		}
	}
	if text := present(row.Cohort); text != nil && r.Event == "rule_eligible" {
		errs = append(errs, json.Unmarshal(text, &r.CohortTasks))
	} else if text != nil {
		errs = append(errs, json.Unmarshal(text, &r.Cohort))
	}
	if text := present(row.Tasks); text != nil && r.Event == "outcome_settled" {
		errs = append(errs, json.Unmarshal(text, &r.TaskCount))
	} else if text != nil {
		errs = append(errs, json.Unmarshal(text, &r.Tasks))
	}
	if text := present(row.Arm); text != nil && r.Event == "outcome_settled" {
		var name string
		errs = append(errs, json.Unmarshal(text, &name))
		withheld := name == armWithheld
		r.Arm = &withheld
	} else if text != nil {
		errs = append(errs, json.Unmarshal(text, &r.Arm))
	}
	return errors.Join(errs...)
}

func (a app) readLedger() ([]ledgerRow, error) {
	rows, _, err := a.ledgerRows(false)
	return rows, err
}

func (a app) readLedgerStrict() ([]ledgerRow, error) {
	rows, _, err := a.ledgerRows(true)
	return rows, err
}

// countLines returns the bytes of file from its start and the lines they hold,
// the unterminated last one included.
func countLines(file io.Reader) (size int64, lines int, err error) {
	buffer := make([]byte, 1<<20)
	for {
		n, err := file.Read(buffer)
		size += int64(n)
		lines += bytes.Count(buffer[:n], []byte("\n"))
		if err == io.EOF {
			return size, lines + 1, nil
		}
		if err != nil {
			return 0, 0, err
		}
	}
}

func (a app) ledgerRows(strict bool) ([]ledgerRow, int, error) {
	file, err := os.Open(filepath.Join(a.state, "ledger.jsonl"))
	if errors.Is(err, os.ErrNotExist) {
		return nil, 0, nil
	}
	if err != nil {
		return nil, 0, err
	}
	defer file.Close()
	// Several workers read a ledger of over 100 MB at once. Count its lines, then
	// decode them one at a time, instead of holding the text and growing the rows.
	size, count, err := countLines(file)
	if err != nil {
		return nil, 0, err
	}
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		return nil, 0, err
	}
	rows := make([]ledgerRow, 0, count)
	reader := bufio.NewReaderSize(io.LimitReader(file, size), 1<<20)
	var line []byte
	i, unreadable := 0, 0
	for more := true; more; {
		line = line[:0]
		for {
			part, err := reader.ReadSlice('\n')
			line = append(line, part...)
			if err == nil {
				break
			}
			if err == io.EOF {
				more = false
				break
			}
			if err != bufio.ErrBufferFull {
				return nil, 0, err
			}
		}
		i++
		if len(bytes.TrimSpace(line)) == 0 {
			continue
		}
		var row ledgerRow
		if json.Unmarshal(line, &row) != nil || row.Event == "" {
			if strict {
				return nil, 0, fmt.Errorf("ledger.jsonl has an unreadable event on line %d", i)
			}
			unreadable++
			continue
		}
		row.Agent = agentName(row.Agent)
		rows = append(rows, row)
	}
	refs := make([]*ledgerRow, len(rows))
	for i := range rows {
		refs[i] = &rows[i]
	}
	hideStaleOutcomes(refs)
	return rows, unreadable, nil
}

func (a app) showLog(w io.Writer, count int) {
	data, err := os.ReadFile(filepath.Join(a.state, "ledger.jsonl"))
	if err != nil {
		fmt.Fprintln(w, "no jobs yet")
		return
	}
	delivered, expired, merged := map[string]string{}, map[string]bool{}, map[string]bool{}
	var finished []ledgerRow
	for line := range bytes.SplitSeq(data, []byte("\n")) {
		var row ledgerRow
		if json.Unmarshal(line, &row) != nil {
			continue
		}
		switch row.Event {
		case "delivered":
			delivered[row.Job] = row.Via
		case "expired":
			expired[row.Job] = true
		case "merged":
			merged[row.Job] = true
		case "finished":
			finished = append(finished, row)
		}
	}
	if count > 0 {
		finished = finished[max(0, len(finished)-count):]
	}
	for _, row := range finished {
		when := time.Unix(int64(row.At), 0)
		var exit any
		_ = json.Unmarshal(row.RawExit, &exit)
		status := "nothing"
		if via, ok := delivered[row.Job]; ok {
			status = "sent via " + via
		} else if merged[row.Job] {
			status = "merged"
		} else if expired[row.Job] || (row.Useful && a.noteExpired(row)) {
			status = "expired"
		} else if row.Useful {
			status = "note waiting"
		} else if exit != float64(0) {
			if exit == nil {
				exit = "None"
			}
			status = fmt.Sprintf("failed (%v)", exit)
		}
		seconds := row.Seconds.String()
		if seconds == "" {
			seconds = "?"
		} else if !strings.ContainsAny(seconds, ".eE") {
			seconds += ".0"
		}
		fmt.Fprintf(w, "%s  %6ss  %-16s %s\n", when.Format("01-02 15:04"), seconds, status, cut(row.Note, 140))
	}
}

func (a app) noteExpired(row ledgerRow) bool {
	created := row.At
	if row.Session != "" && row.Session == safeSession(row.Session) && row.Job != "" && row.Job == safeSession(row.Job) {
		var note noteRecord
		if readJSON(filepath.Join(a.state, "notes", row.Session, row.Job+".json"), &note) == nil {
			created = note.Created
		}
	}
	return nowSeconds()-created > noteTTL.Seconds()
}

func (a app) pruneRuns() {
	lockDir := filepath.Join(a.state, "running")
	locks, err := os.ReadDir(lockDir)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return
	}
	activeJobs, protectedSessions := map[string]bool{}, map[string]bool{}
	ownerlessSlots := map[string]bool{}
	for _, entry := range locks {
		session, followup := followupLockSession(entry.Name())
		if !followup {
			continue
		}
		path := filepath.Join(lockDir, entry.Name())
		record, pending, _ := a.followupSlotStatus(path)
		if !pending {
			continue
		}
		if record.Job != "" {
			activeJobs[record.Job] = true
		} else {
			ownerlessSlots[entry.Name()] = true
		}
		protectedSessions[session] = true
	}
	root := filepath.Join(a.state, "runs")
	dirs, _ := os.ReadDir(root)
	unknownReviewSession := false
	for _, dir := range dirs {
		if info, err := dir.Info(); err == nil && dir.IsDir() && !activeJobs[dir.Name()] && time.Since(info.ModTime()) > runTTL {
			path := filepath.Join(root, dir.Name())
			work, unreadable := probeFollowupWork(path)
			if work.Job != "" {
				if a.reviewInProgress(work.Job) {
					protectedSessions[work.Session] = true
					continue
				}
				if ownerlessSlots[followupLock(work.Session, work.Agent)] {
					continue
				}
			} else if unreadable {
				if a.reviewInProgress(dir.Name()) {
					unknownReviewSession = true
					continue
				}
				if len(ownerlessSlots) != 0 {
					continue
				}
			}
			_ = os.RemoveAll(path)
		}
	}
	recoveryBlocked := a.recoverContract() != nil
	if unknownReviewSession {
		return
	}
	if recoveryBlocked {
		var publication *contractPublication
		if err := readJSON(filepath.Join(a.state, "contract-pending.json"), &publication); err != nil || publication == nil {
			return
		}
		for _, write := range publication.States {
			if !filepath.IsLocal(write.Path) {
				return
			}
			path := filepath.Clean(write.Path)
			if id, ok := strings.CutSuffix(filepath.Base(path), ".json"); ok && filepath.Dir(path) == "followups" {
				protectedSessions[id] = true
			}
		}
	}
	// drain expires the follow-ups of a quiet session and reports whether none is left.
	drain := func(id string) bool {
		pending, err := a.readFollowups(id)
		if err != nil {
			return false
		}
		if len(pending) > 0 {
			if recoveryBlocked || slices.ContainsFunc(pending, func(f followup) bool { return a.reviewInProgress(f.Job) }) {
				return false
			}
			state, err := a.readSession(id)
			if err != nil || !state.quiet(roundSeconds(a.clock()), pending) || !a.canReplaceFollowupQueue() {
				return false
			}
			if _, err := a.expireFollowups(id, &pending, state.LastStep); err != nil {
				recoveryBlocked = true
				return false
			}
			if len(pending) > 0 {
				return false
			}
		}
		return a.writeFollowups(id, nil) == nil
	}
	for _, folder := range []string{"sessions", "followups"} {
		entries, _ := os.ReadDir(filepath.Join(a.state, folder))
		for _, entry := range entries {
			id, ok := strings.CutSuffix(entry.Name(), ".json")
			if !ok || !entry.Type().IsRegular() || id == "" || id != safeSession(id) || protectedSessions[id] {
				continue
			}
			if folder == "followups" {
				// A queue whose activity file is gone is not reached through sessions.
				if _, err := os.Lstat(a.sessionPath(id)); errors.Is(err, os.ErrNotExist) {
					drain(id)
				}
				continue
			}
			if info, err := entry.Info(); err == nil && time.Since(info.ModTime()) > runTTL && drain(id) {
				_ = os.Remove(a.sessionPath(id))
			}
		}
	}
}

func agentName(name string) string {
	if name == "" {
		return "research"
	}
	return name
}

func stimulusName(stimulus string) string {
	if stimulus == "" {
		return "prompt"
	}
	return stimulus
}
