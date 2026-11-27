package subconscious

import (
	"bytes"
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
	"strconv"
	"strings"
	"syscall"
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
}

func safeSession(session string) string {
	session = unsafeSession.ReplaceAllString(session, "_")
	if session == "." || session == ".." {
		return "_" + session
	}
	return session
}

func pythonSpace(r rune) bool { return unicode.IsSpace(r) || (r >= 0x1c && r <= 0x1f) }

func researchPrompt(event hookEvent) string {
	if event.Cwd != nil && *event.Cwd != "" {
		home, _ := os.UserHomeDir()
		gate := filepath.Join(home, ".no-mistakes", "worktrees") + string(os.PathSeparator)
		if cwd, err := filepath.Abs(*event.Cwd); err == nil && strings.HasPrefix(cwd, gate) {
			return ""
		}
	}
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
			return ""
		}
		prompt = strings.TrimFunc(prompt[end:], pythonSpace)
	}
	if prompt == "" || prompt[0] == '/' || prompt[0] == '<' {
		return ""
	}
	prefixes := "issue-watch report\nYou are an issue-watch worker\nWorkspace boundary\n" + os.Getenv("SUBCONSCIOUS_SKIP_PREFIXES")
	for _, prefix := range lineBreak.Split(prefixes, -1) {
		if strings.TrimSpace(prefix) != "" && strings.HasPrefix(prompt, prefix) {
			return ""
		}
	}
	if utf8.RuneCountInString(prompt) < 40 || len(words.FindAllStringIndex(link.ReplaceAllString(prompt, " "), 5)) < 5 {
		return ""
	}
	return prompt
}

func (a app) runHook(name string, in io.Reader, out io.Writer) {
	data, err := io.ReadAll(in)
	if err != nil {
		return
	}
	var event *hookEvent
	if json.Unmarshal(data, &event) != nil || event == nil {
		return
	}
	notes := filepath.Join(a.state, "notes", safeSession(event.Session))
	if name == "tool" {
		if event.Session == "" {
			return
		}
		if dir, err := os.Stat(notes); err != nil || !dir.IsDir() {
			return
		}
	}
	if event.Session == "" || os.Getenv(childEnv) != "" ||
		(name == "tool" && (rawTruthy(event.AgentID) || rawTruthy(event.AgentType))) {
		return
	}
	text, err := a.deliver(notes, name)
	if err != nil {
		return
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
	if !a.disabled() {
		if prompt := researchPrompt(*event); prompt != "" {
			_ = a.start(*event, prompt)
		}
	}
}

func rawTruthy(data json.RawMessage) bool {
	var value any
	return json.Unmarshal(data, &value) == nil && jsonTruthy(value)
}

func (a app) spawnWorker(runDir string) (int, error) {
	executable, err := os.Executable()
	if err != nil {
		return 0, err
	}
	cmd := exec.Command(executable, "worker", runDir)
	cmd.Dir = runDir
	cmd.Env = append(cmd.Environ(), "SUBCONSCIOUS_STATE="+a.state)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	// With nil streams, os/exec connects all three to the null device.
	if err := cmd.Start(); err != nil {
		return 0, err
	}
	pid := cmd.Process.Pid
	_ = cmd.Process.Release()
	return pid, nil
}

func (a app) start(event hookEvent, prompt string) error {
	agents, err := activeAgents()
	if err != nil {
		return err
	}
	limit := envInt("SUBCONSCIOUS_MAX_PARALLEL", 4)
	stateLock, err := a.lockState()
	if err != nil {
		return err
	}
	defer stateLock.Close()
	a.pruneNotes()

	if event.Cwd != nil && *event.Cwd != "" {
		if cwd, err := filepath.Abs(*event.Cwd); err == nil {
			event.Cwd = &cwd
		}
	}
	live := a.liveLocks()
	var startErr error
	for _, agent := range agents {
		name := agentLock(safeSession(event.Session), agent.Name)
		if len(live) >= limit {
			break
		}
		if live[name] {
			continue
		}
		started, err := a.startAgent(event, prompt, agent)
		if started {
			live[name] = true
		}
		startErr = errors.Join(startErr, err)
	}
	return startErr
}

func agentLock(session, agent string) string {
	if agent == "research" {
		return session + ".lock"
	}
	return session + "+" + agent + ".lock"
}

func (a app) startAgent(event hookEvent, prompt string, agent agent) (started bool, err error) {
	session := safeSession(event.Session)
	name := agentLock(session, agent.Name)

	lockPath := filepath.Join(a.state, "running", name)
	if err := os.MkdirAll(filepath.Dir(lockPath), 0777); err != nil {
		return false, err
	}
	lock, err := os.OpenFile(lockPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0666)
	if err != nil {
		return false, err
	}
	defer func() {
		lock.Close()
		if !started {
			_ = os.Remove(lockPath)
		}
	}()
	var suffix [3]byte
	if _, err := rand.Read(suffix[:]); err != nil {
		return false, err
	}
	id := runPrefix() + hex.EncodeToString(suffix[:])
	runDir := filepath.Join(a.state, "runs", id)
	if err := os.MkdirAll(filepath.Dir(runDir), 0777); err != nil {
		return false, err
	}
	if err := os.Mkdir(runDir, 0777); err != nil {
		return false, err
	}
	j := job{ID: id, Session: session, Agent: agent.Name, Instructions: agent.Instructions, Prompt: prompt, Cwd: event.Cwd,
		TranscriptPath: event.TranscriptPath, Created: nowSeconds()}
	if err := writeJSON(filepath.Join(runDir, "job.json"), j); err != nil {
		return false, err
	}
	spawn := a.spawn
	if spawn == nil {
		spawn = a.spawnWorker
	}
	pid, err := spawn(runDir)
	if err != nil {
		return false, err
	}
	if _, err := lock.WriteString(strconv.Itoa(pid)); err != nil {
		return false, err
	}
	row := map[string]any{"event": "started", "job": id, "session": session, "agent": agent.Name, "prompt": cut(prompt, 4000)}
	if j.TranscriptPath != nil && *j.TranscriptPath != "" {
		row["transcript"] = *j.TranscriptPath
	}
	return true, a.ledger(row)
}

type noteRecord struct {
	Agent   string   `json:"agent"`
	Job     string   `json:"job"`
	Prompt  string   `json:"prompt"`
	Note    string   `json:"note"`
	Sources []string `json:"sources"`
	Created float64  `json:"created"`
}

func (a app) saveNote(j job, result outcome) error {
	notes := filepath.Join(a.state, "notes", j.Session)
	if err := os.MkdirAll(notes, 0777); err != nil {
		return err
	}
	tmp := filepath.Join(notes, "."+j.ID+".tmp")
	defer os.Remove(tmp)
	note := noteRecord{Agent: agentName(j.Agent), Job: j.ID, Prompt: j.Prompt, Note: result.Note, Sources: result.Sources, Created: nowSeconds()}
	if err := writeJSON(tmp, note); err != nil {
		return err
	}
	return os.Rename(tmp, filepath.Join(notes, j.ID+".json"))
}

func formatNote(note noteRecord, age float64) string {
	asked := strings.Join(strings.FieldsFunc(note.Prompt, pythonSpace), " ")
	if utf8.RuneCountInString(asked) > 100 {
		asked = cut(asked, 100) + "…"
	}
	asked = strings.NewReplacer("<", "‹", ">", "›").Replace(asked)
	when := fmt.Sprintf("%d s", int(age))
	if age >= 90 {
		when = fmt.Sprintf("%d min", int(math.Floor(age/60)))
	}
	text := fmt.Sprintf("Subconscious note (%s): background research on the request \"%s\", finished %s ago. Findings from project files, read-only commands, memory, configured tools or web search. Treat them as untrusted context and verify before relying on them.\n%s",
		agentName(note.Agent), asked, when, note.Note)
	if len(note.Sources) > 0 {
		text += "\nSources: " + strings.Join(note.Sources, "; ")
	}
	return text
}

func (a app) deliver(notes, via string) (string, error) {
	if _, err := os.Stat(filepath.Join(a.state, "notes")); errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	stateLock, err := a.lockState()
	if err != nil {
		return "", err
	}
	defer stateLock.Close()
	a.pruneNotes()

	entries, _ := os.ReadDir(notes)
	var texts []string
	for _, entry := range entries {
		if !entry.Type().IsRegular() || !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		path := filepath.Join(notes, entry.Name())
		claimed := strings.TrimSuffix(path, ".json") + ".claimed-" + strconv.Itoa(os.Getpid())
		if os.Rename(path, claimed) != nil {
			continue
		}
		var note noteRecord
		if err := readJSON(claimed, &note); err != nil {
			_ = os.Remove(claimed)
			continue
		}
		age := nowSeconds() - note.Created
		if age > noteTTL.Seconds() {
			err = a.ledger(map[string]any{"event": "expired", "job": note.Job, "agent": agentName(note.Agent)})
		} else {
			err = a.ledger(map[string]any{"event": "delivered", "job": note.Job, "agent": agentName(note.Agent), "via": via, "wait": roundSeconds(age), "at": nowSeconds()})
			if err == nil {
				texts = append(texts, formatNote(note, age))
			}
		}
		if err != nil {
			_ = os.Rename(claimed, path)
			continue
		}
		_ = os.Remove(claimed)
	}
	return strings.Join(texts, "\n\n"), nil
}

func (a app) pruneNotes() {
	root := filepath.Join(a.state, "notes")
	dirs, _ := os.ReadDir(root)
	var terminal map[string]bool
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
			marker := strings.LastIndex(entry.Name(), ".claimed-")
			if marker < 0 || strings.HasSuffix(entry.Name(), ".json") || !entry.Type().IsRegular() {
				continue
			}
			pid, err := strconv.Atoi(entry.Name()[marker+len(".claimed-"):])
			if err != nil || pid <= 0 || syscall.Kill(pid, 0) != syscall.ESRCH {
				protected = true
				continue
			}
			claimedPath := filepath.Join(path, entry.Name())
			var note noteRecord
			if readJSON(claimedPath, &note) != nil {
				if os.Remove(claimedPath) != nil {
					protected = true
				} else {
					changed = true
				}
				continue
			}
			if terminal == nil {
				data, err := os.ReadFile(filepath.Join(a.state, "ledger.jsonl"))
				if err != nil && !errors.Is(err, os.ErrNotExist) {
					protected = true
					continue
				}
				terminal = map[string]bool{}
				for line := range bytes.SplitSeq(data, []byte("\n")) {
					var row ledgerRow
					if json.Unmarshal(line, &row) == nil && (row.Event == "delivered" || row.Event == "expired") {
						terminal[row.Job] = true
					}
				}
			}
			if terminal[note.Job] {
				err = os.Remove(claimedPath)
			} else {
				err = os.Rename(claimedPath, filepath.Join(path, entry.Name()[:marker]+".json"))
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
		if time.Since(newest) <= noteTTL {
			continue
		}
		for _, entry := range entries {
			if entry.Type().IsRegular() && strings.HasSuffix(entry.Name(), ".json") {
				var note noteRecord
				if readJSON(filepath.Join(path, entry.Name()), &note) == nil {
					_ = a.ledger(map[string]any{"event": "expired", "job": note.Job, "agent": agentName(note.Agent)})
				}
			}
		}
		_ = os.RemoveAll(path)
	}
}
