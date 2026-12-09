// Nothing calls vary since the experiment took over learning (S4): variants
// return in a later stage, decided at period starts. The code stays for that.

package subconscious

import (
	"cmp"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// Automatic variation. When the value report cannot keep a sub-mind, a writer
// model proposes a revised version of it. The variant and its parent then
// split the parent's stimuli at random, so both are measured on the same
// situations, and the value report keeps or retires each like any other rule.
// Both face the same absolute utility test; their comparison adds no separate
// selection rule.

const variantsDir = "variants"

type variant struct {
	Parent   string `json:"parent"`
	Markdown string `json:"markdown"`
	Model    string `json:"writer_model"`
}

// agentMarkdown renders a sub-mind in its file format.
func agentMarkdown(m agent) string {
	return fmt.Sprintf("---\nwords: %s\nwhen: %s\n---\n%s", strings.Join(m.Words, ", "), m.When, m.Instructions)
}

func (a app) loadVariants(minds []agent, retired map[string]bool, includeRetired bool) []agent {
	entries, _ := os.ReadDir(filepath.Join(a.state, variantsDir))
	activeVariants := map[string]bool{}
	for _, entry := range entries {
		name, ok := strings.CutSuffix(entry.Name(), ".json")
		if !ok || !validAgent.MatchString(name) || slices.ContainsFunc(minds, func(m agent) bool { return m.Name == name }) {
			continue
		}
		var v variant
		if readJSON(filepath.Join(a.state, variantsDir, entry.Name()), &v) != nil {
			continue
		}
		m, err := parseAgentText(v.Markdown, true)
		if err != nil || (retired[name] && !includeRetired) {
			continue
		}
		m.Name, m.Source = name, "variant of "+v.Parent
		if !retired[name] {
			if activeVariants[v.Parent] && !includeRetired {
				continue
			}
			activeVariants[v.Parent] = true
			if !retired[v.Parent] {
				if i := slices.IndexFunc(minds, func(p agent) bool { return p.Name == v.Parent }); i >= 0 && minds[i].Rival == "" {
					minds[i].Rival, m.Rival = name, v.Parent
					minds = slices.Insert(minds, i+1, m)
					continue
				}
			}
		}
		minds = append(minds, m)
	}
	return minds
}

// takesTurn decides which of a sub-mind and its rival owns this stimulus.
func takesTurn(name, rival, id string) bool {
	first, second := min(name, rival), max(name, rival)
	sum := sha256.Sum256([]byte("turn " + first + " " + second + " " + id))
	return (sum[0]&1 == 0) == (name == first)
}

// vary revises at most one sub-mind after a fresh value report: the one with
// the most wakes among those the report cannot keep, that has no live variant
// and has not been varied in the last report window.
func (a app) vary(report valueReport, now time.Time) error {
	if a.disabled() {
		return nil
	}
	if err := os.MkdirAll(a.state, 0o700); err != nil {
		return err
	}
	variationLock, err := os.OpenFile(filepath.Join(a.state, ".vary.lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	defer variationLock.Close()
	if locked, err := tryLockExclusive(variationLock); err != nil || !locked {
		return err
	}
	rows, err := a.readLedger()
	if err != nil {
		return err
	}
	statuses := a.mindStatuses(rows)
	retired := retiredAgents(statuses)
	minds, err := a.loadMinds(retired, true)
	if err != nil {
		return err
	}
	wakes := map[string]int{}
	for _, r := range report.Rules {
		wakes[r.Agent] += r.Wakes
	}
	liveVariants := map[string]bool{}
	for _, m := range minds {
		if parent, ok := strings.CutPrefix(m.Source, "variant of "); ok && !retired[m.Name] {
			liveVariants[parent] = true
		}
	}
	recent := map[string]bool{}
	for _, row := range rows {
		if row.Event == "varied" {
			recent[row.Parent] = recent[row.Parent] || now.Sub(time.Unix(int64(row.At), 0)) < learnDays*24*time.Hour
		}
	}
	candidates := slices.DeleteFunc(slices.Clone(minds), func(m agent) bool {
		s := statuses[m.Name]
		return liveVariants[m.Name] || strings.HasPrefix(m.Source, "variant of ") || m.Lineage.Child != "" ||
			s.call == "" || s.call == "keep" || wakes[m.Name] < minExperience || recent[m.Name] ||
			tuneEvidenceError(m.Name, agentRecordJobs(rows, m.Name)) != nil
	})
	if len(candidates) == 0 {
		return nil
	}
	slices.SortFunc(candidates, func(x, y agent) int { return cmp.Compare(wakes[y.Name], wakes[x.Name]) })
	parent := candidates[0]
	if a.disabled() {
		return nil
	}
	revised, _, model, err := a.revise(parent.Name, rows, []byte(agentMarkdown(parent)), statuses[parent.Name], true)
	if err != nil {
		return err
	}
	lock, err := a.lockState()
	if err != nil {
		return err
	}
	defer lock.Close()
	rows, err = a.readLedger()
	if err != nil {
		return err
	}
	statuses = a.mindStatuses(rows)
	retired = retiredAgents(statuses)
	minds, err = a.loadMinds(retired, true)
	if err != nil {
		return err
	}
	current := slices.IndexFunc(minds, func(m agent) bool { return m.Name == parent.Name })
	if current < 0 || minds[current].Source != parent.Source || minds[current].Lineage != parent.Lineage ||
		agentMarkdown(minds[current]) != agentMarkdown(parent) || statuses[parent.Name].call == "" ||
		statuses[parent.Name].call == "keep" || tuneEvidenceError(parent.Name, agentRecordJobs(rows, parent.Name)) != nil {
		return nil
	}
	var latest valueReport
	if err := readJSON(filepath.Join(a.state, "value.json"), &latest); err != nil {
		return err
	}
	currentWakes := 0
	for _, r := range latest.Rules {
		if r.Agent == parent.Name {
			currentWakes += r.Wakes
		}
	}
	if currentWakes < minExperience {
		return nil
	}
	for _, m := range minds {
		if m.Source == "variant of "+parent.Name && !retired[m.Name] {
			return nil
		}
	}
	generations := 0
	for _, row := range rows {
		if row.Event == "varied" && row.Parent == parent.Name {
			generations++
			if now.Sub(time.Unix(int64(row.At), 0)) < learnDays*24*time.Hour {
				return nil
			}
		}
	}
	if a.disabled() {
		return nil
	}
	if strings.TrimSpace(revised) == strings.TrimSpace(agentMarkdown(parent)) {
		return a.ledger(map[string]any{"event": "varied", "parent": parent.Name, "reason": "writer kept the file"})
	}
	dir, err := agentsPath()
	if err != nil {
		return err
	}
	var name string
	for generation := generations + 1; ; generation++ {
		suffix := fmt.Sprintf("-v%d", generation)
		name = cut(parent.Name, 32-len(suffix)) + suffix
		if slices.ContainsFunc(minds, func(m agent) bool { return m.Name == name }) {
			continue
		}
		occupied := false
		for _, path := range []string{filepath.Join(dir, name+".md"), filepath.Join(a.state, variantsDir, name+".json")} {
			if _, err := os.Lstat(path); err == nil {
				occupied = true
			} else if !errors.Is(err, os.ErrNotExist) {
				return err
			}
		}
		if !occupied {
			break
		}
	}
	if err := os.MkdirAll(filepath.Join(a.state, variantsDir), 0o700); err != nil {
		return err
	}
	data, _ := json.Marshal(variant{Parent: parent.Name, Markdown: revised, Model: model})
	if err := writeFileAtomic(filepath.Join(a.state, variantsDir, name+".json"), data, 0o600); err != nil {
		return err
	}
	return a.ledger(map[string]any{"event": "varied", "agent": name, "parent": parent.Name, "model": model})
}
