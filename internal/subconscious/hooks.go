package subconscious

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"

	"time"
	"unicode"
	"unicode/utf8"
)

var (
	unsafeSession = regexp.MustCompile(`[^A-Za-z0-9_.-]`)
	reminder      = regexp.MustCompile(`(?s)^<system-reminder>.*?</system-reminder>`)
	link          = regexp.MustCompile(`https?://[^\pZ\x09-\x0d\x1c-\x1f\x85]+`)
	lineBreak     = regexp.MustCompile(`[\x0a-\x0d\x1c-\x1e\x85\x{2028}\x{2029}]`)
	words         = regexp.MustCompile(`[\pL\p{Nl}\p{No}]{3,}`)
)

type hookEvent struct {
	Session        string          `json:"session_id"`
	Prompt         string          `json:"prompt"`
	Cwd            *string         `json:"cwd"`
	TranscriptPath *string         `json:"transcript_path"`
	Name           string          `json:"hook_event_name"`
	AgentID        json.RawMessage `json:"agent_id"`
	AgentType      json.RawMessage `json:"agent_type"`
	ToolName       json.RawMessage `json:"tool_name"`
	ToolInput      json.RawMessage `json:"tool_input"`
	ToolResponse   json.RawMessage `json:"tool_response"`
	Source         string          `json:"source"`
	Model          json.RawMessage `json:"model"`
	ToolUseID      string          `json:"tool_use_id"`
}

func safeSession(session string) string {
	session = unsafeSession.ReplaceAllString(session, "_")
	if session == "." || session == ".." {
		return "_" + session
	}
	return session
}

func pythonSpace(r rune) bool { return unicode.IsSpace(r) || (r >= 0x1c && r <= 0x1f) }

// gateWorktree reports whether a release gate runs the session. Its reviewer
// should see the change, not notes from other sessions.
func gateWorktree(event hookEvent) bool {
	if event.Cwd == nil || *event.Cwd == "" {
		return false
	}
	cwd, err := filepath.Abs(*event.Cwd)
	if err != nil {
		return false
	}
	home, _ := os.UserHomeDir()
	roots := []string{filepath.Join(home, ".no-mistakes"), filepath.Join(home, ".asw-worker", "nm")}
	if custom := os.Getenv("NM_HOME"); custom != "" {
		roots = append(roots, custom)
	}
	return slices.ContainsFunc(roots, func(root string) bool {
		return strings.HasPrefix(cwd, filepath.Join(root, "worktrees")+string(os.PathSeparator))
	})
}

// A short prompt can still match a sub-mind's words.
func researchPrompt(event hookEvent) (string, bool) {
	prompt := strings.TrimFunc(event.Prompt, pythonSpace)
	for {
		match := reminder.FindStringIndex(prompt)
		if match == nil {
			break
		}
		prompt = strings.TrimFunc(prompt[match[1]:], pythonSpace)
	}
	if strings.HasPrefix(prompt, "/") {
		end := strings.IndexFunc(prompt, pythonSpace)
		if end == -1 {
			return "", false
		}
		prompt = strings.TrimFunc(prompt[end:], pythonSpace)
	}
	if prompt == "" || prompt[0] == '/' || prompt[0] == '<' {
		return "", false
	}
	prefixes := "issue-watch report\nYou are an issue-watch worker\nWorkspace boundary\n" + os.Getenv("SUBCONSCIOUS_SKIP_PREFIXES")
	for _, prefix := range lineBreak.Split(prefixes, -1) {
		if strings.TrimSpace(prefix) != "" && strings.HasPrefix(prompt, prefix) {
			return "", false
		}
	}
	long := utf8.RuneCountInString(prompt) >= 40 && len(words.FindAllStringIndex(link.ReplaceAllString(prompt, " "), 5)) >= 5
	return prompt, long
}

func (a app) runHook(name string, in io.Reader, out, stderr io.Writer) {
	data, err := io.ReadAll(in)
	if err != nil {
		return
	}
	var event *hookEvent
	if json.Unmarshal(data, &event) != nil || event == nil {
		return
	}
	if event.Session == "" || os.Getenv(childEnv) != "" {
		return
	}
	defer a.scheduleSettle() // starts settlement detached when a window has ended; never waits
	if name == "session" {
		if err := a.recordSegment(*event); err != nil {
			fmt.Fprintln(stderr, err)
		}
		return
	}
	// A subagent's step is a sighting for its parent session; it starts no research.
	if name == "tool" && (rawTruthy(event.AgentID) || rawTruthy(event.AgentType)) {
		if err := a.recordSubagentSighting(*event); err != nil {
			fmt.Fprintln(stderr, err)
		}
		return
	}
	text, err := a.processHook(*event, name)
	if err != nil {
		fmt.Fprintln(stderr, err)
	}
	if name == "tool" {
		if text != "" {
			eventName := event.Name
			if eventName == "" {
				eventName = "PostToolUse"
			}
			_ = encodeJSON(out, map[string]any{"hookSpecificOutput": map[string]string{
				"hookEventName": eventName, "additionalContext": text,
			}})
		}
		return
	}
	if text != "" {
		fmt.Fprintln(out, text)
	}
}

func (a app) processHook(event hookEvent, via string) (string, error) {
	lock, err := a.lockState()
	if err != nil {
		return "", nil
	}
	defer lock.Close()
	taskID, contractErr := a.recordSighting(event)
	recoveryErr := a.recoverContract()
	exp, expErr := a.readExperiment()
	contractErr = errors.Join(contractErr, recoveryErr, expErr)
	exp.Learning = exp.Learning && !learningOff() // the switch holds before any hook records it
	session := safeSession(event.Session)
	state, stateErr := a.readSession(session)
	live := sync.OnceValue(a.liveLocks)
	if stateErr != nil {
		state = sessionState{LastStep: roundSeconds(a.clock())} // unreadable is not quiet
	}
	enabled := stateErr == nil && !a.disabled() && !gateWorktree(event)
	tool := via == "tool"
	var readErr *os.PathError
	unread := errors.As(stateErr, &readErr)

	// Schedule existing follow-ups before delivering any new notes on this call.
	pending, queueErr := a.readFollowups(session)
	var queue *[]followup
	if queueErr == nil {
		queue = &pending
	}
	before := len(pending)
	var text string
	var changed bool
	if recoveryErr == nil && expErr == nil {
		changed, err = a.scheduleFollowups(session, queue, state.LastStep, tool && !unread, live)
		if err != nil {
			return "", err
		}
		if !(unread && followupTurns() > 0 && a.learningEnabled()) {
			text = a.deliver(session, via, queue, exp)
		}
	}
	if changed || len(pending) != before {
		queueErr = a.writeFollowups(session, pending)
	}
	if stateErr == nil {
		if contractErr == nil && (tool || enabled) {
			err = a.start(event, tool, enabled, &state, live, exp, taskID)
		}
		exists := state.LastStep != 0
		if queueErr == nil && recoveryErr == nil && expErr == nil {
			state.LastStep = roundSeconds(a.clock())
		} else if state.LastStep == 0 {
			state.LastStep = unknownStep
		}
		// A failed contract or experiment read must not create the file: its age would read as activity.
		if contractErr == nil || exists {
			_ = a.writeSession(session, state)
		}
	}
	return text, errors.Join(contractErr, queueErr, err)
}

func rawTruthy(data json.RawMessage) bool {
	var value any
	return json.Unmarshal(data, &value) == nil && jsonTruthy(value)
}

func (a app) spawnDetached(command, runDir string) (int, error) {
	executable, err := os.Executable()
	if err != nil {
		return 0, err
	}
	cmd := exec.Command(executable, command, runDir)
	cmd.Dir = runDir
	cmd.Env = append(cmd.Environ(), "SUBCONSCIOUS_STATE="+a.state)
	detach(cmd)
	// With nil streams, os/exec connects all three to the null device.
	if err := cmd.Start(); err != nil {
		return 0, err
	}
	pid := cmd.Process.Pid
	_ = cmd.Process.Release()
	return pid, nil
}

func (a app) start(event hookEvent, tool, enabled bool, state *sessionState, live func() map[string]bool, exp experiment, taskID string) error {
	var prompt string
	var long bool
	if !tool {
		prompt, long = researchPrompt(event)
		if prompt == "" {
			return nil
		}
	}
	match := sync.OnceValue(func() string {
		if tool {
			return toolText(event)
		}
		return strings.ToLower(prompt)
	})
	retired, err := a.readRetired()
	if err != nil {
		return err
	}
	agents, err := a.loadMinds(retired, false)
	if err != nil || len(agents) == 0 {
		return nil
	}
	routes, err := readRoutes(os.Getenv("SUBCONSCIOUS_ROUTES"))
	if err != nil {
		return err
	}
	var family map[string][]string
	if len(routes) > 0 {
		text := ""
		if long {
			text = prompt
		}
		agents, family, err = routes.selectMinds(agents, text)
		if err != nil {
			return err
		}
	}
	every := defaultInterval()
	if event.Cwd != nil && *event.Cwd != "" {
		if cwd, err := filepath.Abs(*event.Cwd); err == nil {
			event.Cwd = &cwd
		}
	}
	recent := sync.OnceValue(func() string { return recentWork(event.TranscriptPath) })
	limit := parallelLimit()
	session := safeSession(event.Session)
	now := roundSeconds(a.clock())
	assignment := a.contextAssignment(exp, session, taskID, now)
	if assignment.store.err != nil {
		return assignment.store.err
	}
	if assignment.holdout() { // a holdout evaluates no stimulus; its turn counters stand still
		return nil
	}
	var liveSnapshot map[string]bool
	var groupBytes [8]byte
	if _, err := rand.Read(groupBytes[:]); err != nil {
		return err
	}
	group := runPrefix() + hex.EncodeToString(groupBytes[:])
	type stimulus struct {
		wake  string
		steps int
	}
	stimuli := map[string]stimulus{}
	wordMatches := map[string][]string{}
	if tool {
		for _, mind := range agents {
			if mind.Rival != "" {
				turns := max(state.Turns[mind.Name], state.Turns[mind.Rival])
				state.Turns[mind.Name], state.Turns[mind.Rival] = turns, turns
			}
		}
	}
	for _, mind := range agents {
		wake, steps := "", 0
		if tool {
			turns := min(state.Turns[mind.Name], math.MaxInt-1) + 1
			state.Turns[mind.Name] = turns
			if enabled && turns >= every && assignment.watches(mind.Name, "turns") {
				wake, steps = "turns", every
			}
		} else if long && assignment.watches(mind.Name, "prompt") {
			wake = "prompt"
		}
		if enabled && wake == "" {
			for _, term := range mind.Words {
				if assignment.watches(mind.Name, ruleStimulus("word", term)) && !state.Words[mind.Name+"/"+term] && containsWord(match(), term) {
					wordMatches[mind.Name] = append(wordMatches[mind.Name], term)
				}
			}
			if len(wordMatches[mind.Name]) > 0 {
				wake = "word"
			}
		}
		if !enabled || wake == "" {
			continue
		}
		stimuli[mind.Name] = stimulus{wake, steps}
	}
	// Every stimulus that occurs makes its rule eligible, before the parallel
	// limit and the locks decide whether research starts.
	for _, mind := range agents {
		candidate, occurred := stimuli[mind.Name]
		if !occurred {
			continue
		}
		if candidate.wake != "word" {
			assignment.stimulus(mind.Name, ruleStimulus(candidate.wake, ""), now)
		}
		for _, term := range wordMatches[mind.Name] {
			assignment.stimulus(mind.Name, ruleStimulus("word", term), now)
		}
	}
	if err := assignment.publish(); err != nil {
		return err // no research runs under an arm that was not recorded
	}
	for _, mind := range agents {
		candidate, eligible := stimuli[mind.Name]
		if !eligible {
			continue
		}
		rival, shared := stimuli[mind.Rival]
		word := ""
		if candidate.wake == "word" {
			var common []string
			for _, term := range wordMatches[mind.Name] {
				if slices.Contains(wordMatches[mind.Rival], term) {
					common = append(common, term)
				}
			}
			shared = false
			if len(common) > 0 {
				slices.Sort(common)
				owner := mind.Name
				if !takesTurn(owner, mind.Rival, group) {
					owner = mind.Rival
				}
				if liveSnapshot == nil {
					liveSnapshot = live()
				}
				for _, term := range common {
					if !liveSnapshot[agentLock(session, owner)] || state.Words[owner+"/"+term] {
						word, shared = term, true
						break
					}
				}
			}
			if !shared {
				for _, term := range wordMatches[mind.Name] {
					if !slices.Contains(wordMatches[mind.Rival], term) {
						word = term
						break
					}
				}
			}
			if word == "" {
				continue
			}
		} else {
			shared = shared && rival == candidate
		}
		wake, steps := candidate.wake, candidate.steps
		if shared && !takesTurn(mind.Name, mind.Rival, group) {
			continue
		}
		if liveSnapshot == nil {
			liveSnapshot = live()
		}
		name := agentLock(session, mind.Name)
		if len(liveSnapshot) >= limit || liveSnapshot[name] || slices.ContainsFunc(family[mind.Name], func(member string) bool {
			return liveSnapshot[agentLock(session, member)]
		}) {
			continue
		}
		request := prompt
		if tool {
			request = recent()
		}
		version := mind.version()
		j := job{Version: &version, Group: group, Session: session, Agent: mind.Name, Instructions: mind.Instructions, When: mind.When,
			Stimulus: wake, Word: word, Steps: steps, Prompt: request, Cwd: event.Cwd, TranscriptPath: event.TranscriptPath}
		j.Cluster, j.Arm = assignment.job(mind.Name, ruleStimulus(wake, word))
		if j.Arm != nil && *j.Arm {
			j.Group = "" // a withheld note is never bound, and its run never holds back a group
		}
		if started, _, _ := a.startAgent(j); started {
			liveSnapshot[name] = true
			state.Turns[mind.Name] = 0
			for _, member := range family[mind.Name] {
				state.Turns[member] = 0 // the specialist consumed the parent's slot
			}
			if mind.Rival != "" {
				state.Turns[mind.Rival] = 0
			}
			if word != "" {
				state.Words[mind.Name+"/"+word] = true
				if shared {
					state.Words[mind.Rival+"/"+word] = true
				}
			}
		}
	}
	return nil
}

func agentLock(session, agent string) string {
	if agent == "research" {
		return session + ".lock"
	}
	return session + "+" + agent + ".lock"
}

func (a app) startAgent(j job) (bool, string, error) {
	var suffix [3]byte
	if _, err := rand.Read(suffix[:]); err != nil {
		return false, "", err
	}
	j.ID, j.Created = runPrefix()+hex.EncodeToString(suffix[:]), nowSeconds()
	runDir := filepath.Join(a.state, "runs", j.ID)
	if err := os.MkdirAll(filepath.Dir(runDir), 0777); err != nil {
		return false, "", err
	}
	if err := os.Mkdir(runDir, 0777); err != nil {
		return false, "", err
	}
	if err := writeJSON(filepath.Join(runDir, "job.json"), j); err != nil {
		_ = os.RemoveAll(runDir)
		return false, "", err
	}
	// The contract clock: settlement places the job in its cluster's windows by this time.
	row := map[string]any{"event": "started", "job": j.ID, "session": j.Session, "agent": j.Agent,
		"prompt": cut(j.Prompt, 4000), "stimulus": j.Stimulus, "agent_version": j.Version, "group": j.Group, "at": roundSeconds(a.clock())}
	if j.When != "" {
		row["when"] = j.When
	}
	if j.Word != "" {
		row["word"] = j.Word
	}
	if j.Steps > 0 {
		row["steps"] = j.Steps
	}
	if j.Cluster != "" {
		row["cluster"] = j.Cluster
	}
	if j.Arm != nil {
		row["arm"] = *j.Arm
	}
	if j.Cwd != nil && *j.Cwd != "" {
		row["cwd"] = *j.Cwd
	}
	if j.TranscriptPath != nil && *j.TranscriptPath != "" {
		row["transcript"] = *j.TranscriptPath
	}
	failed := func(err error) map[string]any {
		return map[string]any{"event": "finished", "job": j.ID, "session": j.Session, "agent": j.Agent,
			"cause": "launch_failed", "exit": fmt.Sprint(err), "woke": false, "useful": false,
			"input_tokens": 0, "cached_input_tokens": 0, "output_tokens": 0, "agent_version": j.Version, "at": roundSeconds(a.clock())}
	}
	if err := a.publishContract(contractPublication{Rows: []map[string]any{row}}); err != nil {
		var pending contractPublication
		path := filepath.Join(a.state, "contract-pending.json")
		if pendingErr := readJSON(path, &pending); pendingErr == nil {
			if slices.ContainsFunc(pending.Rows, func(row map[string]any) bool { return row["event"] == "started" && row["job"] == j.ID }) {
				pending.Rows = append(pending.Rows, failed(err))
				err = errors.Join(err, a.writeState(path, pending))
			}
		} else if errors.Is(pendingErr, os.ErrNotExist) {
			err = errors.Join(err, a.publishContract(contractPublication{Rows: []map[string]any{failed(err)}}))
		}
		_ = os.RemoveAll(runDir)
		return false, "", err
	}
	// The worker locks this file for its life. Without it the slot frees on time.
	if lease, err := os.OpenFile(filepath.Join(runDir, workerLease), os.O_CREATE|os.O_WRONLY, 0o666); err == nil {
		lease.Close()
	}
	started, err := a.startDetached("worker", runDir, agentLock(j.Session, j.Agent), a.spawn, runningLock{Job: j.ID, Group: j.Group})
	if !started {
		finishErr := a.publishContract(contractPublication{Rows: []map[string]any{failed(err)}})
		_ = os.RemoveAll(runDir)
		return false, "", errors.Join(err, finishErr)
	}
	return true, j.ID, err
}

// The caller holds the state lock until the worker PID and job are published.
func (a app) startDetached(command, runDir, name string, spawn func(string) (int, error), metadata ...runningLock) (started bool, err error) {
	path := filepath.Join(a.state, "running", name)
	if err := os.MkdirAll(filepath.Dir(path), 0777); err != nil {
		return false, err
	}
	lock, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0666)
	if err != nil {
		return false, err
	}
	defer func() {
		lock.Close()
		if !started {
			_ = os.Remove(path)
		}
	}()
	if spawn == nil {
		spawn = func(dir string) (int, error) { return a.spawnDetached(command, dir) }
	}
	pid, err := spawn(runDir)
	if err != nil {
		return false, err
	}
	if len(metadata) > 0 {
		metadata[0].PID = pid
		err = encodeJSON(lock, metadata[0])
	} else {
		_, err = lock.WriteString(strconv.Itoa(pid))
	}
	return true, err
}

type noteRecord struct {
	bound    bool
	Group    string   `json:"group,omitempty"`
	Kind     string   `json:"kind,omitempty"`
	Claim    string   `json:"claim,omitempty"`
	Action   string   `json:"action,omitempty"`
	Conflict string   `json:"conflict,omitempty"`
	Stimulus string   `json:"stimulus,omitempty"`
	Word     string   `json:"word,omitempty"`
	Steps    int      `json:"steps,omitempty"`
	Cluster  string   `json:"cluster,omitempty"`
	Arm      *bool    `json:"arm,omitempty"` // true: the withheld arm of Cluster
	Agent    string   `json:"agent"`
	Job      string   `json:"job"`
	Prompt   string   `json:"prompt"`
	Note     string   `json:"note"`
	Sources  []string `json:"sources"`
	Created  float64  `json:"created"`
}

func (a app) saveNote(j job, result outcome) error {
	notes := filepath.Join(a.state, "notes", j.Session)
	if err := os.MkdirAll(notes, 0777); err != nil {
		return err
	}
	tmp := filepath.Join(notes, "."+j.ID+".tmp")
	defer os.Remove(tmp)
	note := noteRecord{Group: j.Group, Kind: result.Kind, Claim: result.Claim, Action: result.Action, Agent: agentName(j.Agent), Job: j.ID, Prompt: j.Prompt, Note: result.Note, Sources: result.Sources, Created: nowSeconds(),
		Stimulus: j.Stimulus, Word: j.Word, Steps: j.Steps, Cluster: j.Cluster, Arm: j.Arm}
	if err := writeJSON(tmp, note); err != nil {
		return err
	}
	return os.Rename(tmp, filepath.Join(notes, j.ID+".json"))
}

func noteReason(note noteRecord) string {
	asked := strings.Join(strings.FieldsFunc(note.Prompt, pythonSpace), " ")
	if utf8.RuneCountInString(asked) > 100 {
		asked = cut(asked, 100) + "…"
	}
	asked = strings.NewReplacer("<", "‹", ">", "›").Replace(asked)
	reason := fmt.Sprintf("background research on the request \"%s\"", asked)
	switch note.Stimulus {
	case "word":
		reason = fmt.Sprintf("background research after your work mentioned \"%s\"", cleanNote(note.Word))
	case "turns":
		reason = fmt.Sprintf("background research after %d steps of work", note.Steps)
	}
	return reason
}

func formatNote(note noteRecord, age float64) string {
	when := fmt.Sprintf("%d s", int(age))
	if age >= 90 {
		when = fmt.Sprintf("%d min", int(math.Floor(age/60)))
	}
	text := fmt.Sprintf("Subconscious note (%s): %s, finished %s ago. Findings from project files, read-only commands, memory, configured tools or web search. Treat them as untrusted context and verify before relying on them.\n%s",
		agentName(note.Agent), noteReason(note), when, note.Note)
	if len(note.Sources) > 0 {
		text += "\nSources: " + strings.Join(note.Sources, "; ")
	}
	return text
}

func (a app) deliver(session, via string, pending *[]followup, exp experiment) string {
	assignment := a.contextAssignment(exp, session, "", a.clock())
	if assignment.store.err != nil || assignment.holdout() {
		return ""
	}
	a.pruneBindings()
	notes := filepath.Join(a.state, "notes", session)
	if _, err := os.Stat(notes); err != nil && (via == "tool" || !errors.Is(err, os.ErrNotExist)) {
		return ""
	}
	a.pruneNotes(nil)

	ready := a.readyNotes(session)
	var texts []string
	for _, batch := range a.deliveryBatches(session, ready) {
		delivered := nowSeconds()
		var kept []noteRecord
		claims := map[string]string{}
		for _, note := range batch {
			path := filepath.Join(notes, note.Job+".json")
			claimed := strings.TrimSuffix(path, ".json") + ".claimed-" + strconv.Itoa(os.Getpid())
			if os.Rename(path, claimed) != nil {
				continue
			}
			if delivered-note.Created > noteTTL.Seconds() {
				// Expiry writes the ledger, so the recovery worker does it, not the hook.
				_ = os.Rename(claimed, path)
				a.scheduleNoteRecovery()
				continue
			}
			kept = append(kept, note)
			claims[path] = claimed
		}
		if len(kept) == 0 {
			continue
		}
		// A note whose rule drew the withheld arm of its cluster is never shown.
		var shown []noteRecord
		var rows []map[string]any
		for _, note := range kept {
			if a.withheldNote(exp, session, note) {
				rows = append(rows, map[string]any{"event": "withheld", "job": note.Job, "agent": agentName(note.Agent), "cluster": note.Cluster, "at": delivered})
			} else {
				shown = append(shown, note)
			}
		}
		message := ""
		if len(shown) > 0 {
			message = formatNotes(shown, delivered)
		}
		for _, note := range shown {
			row := map[string]any{"event": "delivered", "job": note.Job, "agent": agentName(note.Agent), "via": via, "wait": roundSeconds(delivered - note.Created), "at": delivered}
			row["message_bytes"] = len(message)
			if note.Cluster != "" {
				row["cluster"] = note.Cluster
			}
			if len(shown) > 1 || shown[0].bound {
				row["message"] = message
			}
			rows = append(rows, row)
		}
		if a.ledgerBatch(rows) != nil {
			for path, claimed := range claims {
				_ = os.Rename(claimed, path)
			}
			continue
		}
		if message != "" {
			texts = append(texts, message)
		}
		for _, note := range shown { // a withheld note is not judged
			if turns := followupTurns(); turns > 0 && pending != nil && a.learningEnabled() {
				*pending = append(*pending, followup{Job: note.Job, Agent: agentName(note.Agent), Delivered: delivered, TurnsLeft: turns})
			}
		}
		for _, claimed := range claims {
			_ = os.Remove(claimed)
		}
	}

	return strings.Join(texts, "\n\n")
}

func (a app) expireNote(note noteRecord) error {
	name := agentName(note.Agent)
	row := map[string]any{"event": "expired", "job": note.Job, "agent": name}
	return a.ledger(row)
}

const noteRecoveryLock = ".note-recovery"

func (a app) scheduleNoteRecovery() {
	path := filepath.Join(a.state, "running", noteRecoveryLock)
	if pid, err := lockPID(path); err == nil && pid > 0 && !processGone(pid) {
		return
	}
	_ = os.Remove(path)
	_, _ = a.startDetached("recover-notes", a.state, noteRecoveryLock, a.spawn)
}

func (a app) recoverNotes() error {
	lock, err := a.lockState()
	if err != nil {
		return err
	}
	defer lock.Close()
	defer a.releaseSlot(noteRecoveryLock)
	rows, err := a.readLedger()
	if err != nil {
		return err
	}
	terminal := map[string]bool{}
	bound := map[string]bool{}
	for _, row := range rows {
		switch row.Event {
		case "delivered", "withheld", "expired", "merged":
			terminal[row.Job] = true
		case "bound", "bind-failed":
			bound[row.Group] = true
		}
	}
	if err := a.recoverBindings(terminal, bound); err != nil {
		return err
	}
	a.pruneNotes(terminal)
	a.pruneBindings()
	return nil
}

func (a app) pruneNotes(terminal map[string]bool) {
	root := filepath.Join(a.state, "notes")
	dirs, _ := os.ReadDir(root)
	needsRecovery := false
	for _, dir := range dirs {
		if !dir.IsDir() {
			continue
		}
		path := filepath.Join(root, dir.Name())
		info, err := dir.Info()
		if err != nil {
			continue
		}
		entries, err := os.ReadDir(path)
		if err != nil {
			continue
		}
		protected, changed := false, false
		for _, entry := range entries {
			job, pid, claimed := noteFileIdentity(entry.Name())
			if !claimed || !entry.Type().IsRegular() {
				continue
			}
			if pid <= 0 || !processGone(pid) {
				protected = true
				continue
			}
			claimedPath := filepath.Join(path, entry.Name())
			var note noteRecord
			if readJSON(claimedPath, &note) != nil || job == "" || note.Job != job {
				if os.Remove(claimedPath) != nil {
					protected = true
				} else {
					changed = true
				}
				continue
			}
			switch {
			case a.noteTerminal(note.Job) || terminal[note.Job]:
				err = os.Remove(claimedPath)
			case terminal != nil:
				err = os.Rename(claimedPath, filepath.Join(path, job+".json"))
			default:
				// The receipt may be absent after upgrading or if the hook exited just after appending.
				protected, needsRecovery = true, true
				continue
			}
			if err != nil {
				protected = true
			} else {
				changed = true
			}
		}
		if protected {
			continue
		}
		if changed {
			entries, err = os.ReadDir(path)
			if err != nil {
				continue
			}
		}
		newest := time.Time{}
		for _, entry := range entries {
			info, err := entry.Info()
			if err != nil {
				newest = time.Now()
				break
			}
			if info.ModTime().After(newest) {
				newest = info.ModTime()
			}
		}
		if len(entries) == 0 {
			newest = info.ModTime()
		}
		staleDirectory := time.Since(newest) > noteTTL
		if !staleDirectory && terminal == nil {
			continue
		}
		for _, entry := range entries {
			if !entry.Type().IsRegular() || !strings.HasSuffix(entry.Name(), ".json") {
				continue
			}
			notePath := filepath.Join(path, entry.Name())
			var note noteRecord
			err := readJSON(notePath, &note)
			if !staleDirectory && (err != nil || nowSeconds()-note.Created <= noteTTL.Seconds()) {
				continue
			}
			if err == nil && !a.noteTerminal(note.Job) && !terminal[note.Job] {
				if terminal == nil {
					protected, needsRecovery = true, true
					continue
				}
				if a.expireNote(note) != nil {
					protected = true
					continue
				}
			}
			if os.Remove(notePath) != nil {
				protected = true
			}
		}
		if staleDirectory && !protected {
			_ = os.RemoveAll(path)
		}
	}
	if needsRecovery {
		a.scheduleNoteRecovery()
	}
}

// defaultInterval is how many tool steps pass between periodic wakes. It is
// fixed: how often a periodic rule actually runs is its learned wake share.
func defaultInterval() int { return min(1000, max(25, envInt("SUBCONSCIOUS_EVERY", 50))) }
