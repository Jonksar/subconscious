package subconscious

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

const admissionDir = "inventor-active"

func randomHex(bytes int) (string, error) {
	data := make([]byte, bytes)
	if _, err := rand.Read(data); err != nil {
		return "", err
	}
	return hex.EncodeToString(data), nil
}

func (c inventorCandidate) agent() (agent, error) {
	v := c.Lineage
	if c.Schema != 1 || c.Procedure != inventorVersion || !strictChildID.MatchString(v.Child) ||
		v.Child != contentID([]string{v.Run, c.Cohort, c.Markdown}) || v.Agent != "invented-"+v.Child[:22] ||
		v.ID != contentID([]string{v.Child, c.Markdown}) || !writerModel.MatchString(c.Writer) ||
		c.Trial.Status != "passed" || c.Trial.Run != v.Run || c.Trial.Procedure != inventorVersion {
		return agent{}, fmt.Errorf("invalid inventor candidate identity")
	}
	positive, negative, improved := false, false, false
	for i, check := range c.Trial.Checks {
		if check.Case != i+1 || !check.Passed || check.Wake == nil || *check.Wake != check.WantWake ||
			check.Improved != (check.IncumbentWake != check.WantWake) {
			return agent{}, fmt.Errorf("candidate replay record is inconsistent")
		}
		positive = positive || check.WantWake
		negative = negative || !check.WantWake
		improved = improved || check.Improved
	}
	if !positive || !negative || !improved {
		return agent{}, fmt.Errorf("candidate replay record is incomplete")
	}

	m, err := validateCandidate(c.Markdown)
	if err != nil {
		return m, err
	}
	m.Name, m.Source, m.Lineage = v.Agent, "inventor admission", v
	return m, nil
}

// Preserve the legacy population and its priority. Admitted children fill spare slots only.
func (a app) loadMinds(retired map[string]bool, includeRetired bool) ([]agent, error) {
	minds, err := loadAgents(retired, includeRetired)
	if err != nil {
		return nil, err
	}
	minds = a.loadVariants(minds, retired, includeRetired)
	root, err := os.OpenRoot(a.state)
	if errors.Is(err, os.ErrNotExist) {
		return minds, nil
	}
	if err != nil {
		return minds, nil
	}
	defer root.Close()
	dir, err := root.Open(admissionDir)
	if err != nil {
		return minds, nil
	}
	defer dir.Close()
	entries, err := dir.ReadDir(64)
	if err != nil && err != io.EOF {
		return minds, nil
	}
	slices.SortFunc(entries, func(a, b os.DirEntry) int { return strings.Compare(a.Name(), b.Name()) })
	active := 0
	for _, m := range minds {
		if !retired[m.Name] {
			active++
		}
	}
	limit := rosterLimit()
	attempted := 0
	for _, entry := range entries {
		if attempted >= maxInventorCandidates || (active >= limit && !includeRetired) {
			break
		}
		id, jsonFile := strings.CutSuffix(entry.Name(), ".json")
		if !jsonFile || !strictChildID.MatchString(id) || !entry.Type().IsRegular() {
			continue
		}
		attempted++
		file, err := root.Open(filepath.Join(admissionDir, entry.Name()))
		if err != nil {
			continue
		}
		var c inventorCandidate
		data, readErr := io.ReadAll(io.LimitReader(file, 32*1024+1))
		file.Close()
		if readErr != nil || len(data) > 32*1024 || json.Unmarshal(data, &c) != nil || c.Lineage.Child != id {
			continue
		}
		m, err := c.agent()
		if err != nil || slices.ContainsFunc(minds, func(other agent) bool { return other.Name == m.Name }) {
			continue
		}
		if retired[m.Name] {
			if includeRetired {
				minds = append(minds, m)
			}
		} else if active < limit {
			minds = append(minds, m)
			active++
		}
	}
	return minds, nil
}

func (a app) currentIncumbent(rows []ledgerRow, version string) (agent, error) {
	minds, err := loadAgents(retiredAgents(a.mindStatuses(rows)), false)
	if err != nil {
		return agent{}, err
	}
	for _, m := range minds {
		if m.version().ID == version {
			return m, nil
		}
	}
	return agent{}, fmt.Errorf("incumbent version is not active")
}

func specSignature(m agent) string {
	words := slices.Clone(m.Words)
	slices.Sort(words)
	normalized := func(s string) string { return strings.ToLower(strings.Join(strings.Fields(s), " ")) }
	return contentID([]any{words, normalized(m.When), normalized(m.Instructions)})
}

func (a app) duplicateCandidate(rows []ledgerRow, newMind agent) bool {
	sig := specSignature(newMind)
	active, err := loadAgents(nil, true)
	if err != nil {
		return true
	}
	for _, m := range append(active, builtinAgents()...) {
		if specSignature(m) == sig {
			return true
		}
	}
	for _, row := range rows {
		if row.Event == "inventor_published" && row.Candidate != nil {
			if m, err := row.Candidate.agent(); err == nil && specSignature(m) == sig {
				return true
			}
		}
	}
	return false
}

func candidateSummaries(rows []ledgerRow) map[string]inventorCandidate {
	result := map[string]inventorCandidate{}
	for _, r := range rows {
		if r.Event != "inventor_published" || r.Candidate == nil {
			continue
		}
		c := *r.Candidate
		c.Markdown = ""
		result[c.Lineage.Child] = c
	}
	return result
}

func (a app) inspectCandidate(out io.Writer, id string) error {
	if !strictChildID.MatchString(id) {
		return fmt.Errorf("invalid child ID")
	}
	lock, err := a.lockState()
	if err != nil {
		return err
	}
	defer lock.Close()
	rows, err := a.readLedgerStrict()
	if err != nil {
		return err
	}
	for _, r := range rows {
		if r.Event == "inventor_published" && r.Candidate != nil && r.Candidate.Lineage.Child == id {
			return printJSON(out, r.Candidate, "  ")
		}
	}
	return fmt.Errorf("unknown inventor candidate")
}

func (a app) changeAdmission(out io.Writer, id string, admit bool) error {
	if !strictChildID.MatchString(id) {
		return fmt.Errorf("invalid child ID")
	}
	lock, err := a.lockState()
	if err != nil {
		return err
	}
	defer lock.Close()
	root, err := os.OpenRoot(a.state)
	if err != nil {
		return err
	}
	defer root.Close()
	path := filepath.Join(admissionDir, id+".json")
	if !admit {
		if info, err := root.Lstat(admissionDir); err == nil && !info.IsDir() {
			return fmt.Errorf("inventor admission path is not a directory")
		}
		if err := root.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return printJSON(out, map[string]string{"child_id": id, "status": "withdrawn"}, "  ")
	}
	c, err := readInventorConfig()
	if err != nil {
		return err
	}
	if !c.Enabled || a.disabled() {
		return fmt.Errorf("inventor is off")
	}
	rows, err := a.readLedgerStrict()
	if err != nil {
		return err
	}
	i := slices.IndexFunc(rows, func(r ledgerRow) bool {
		return r.Event == "inventor_published" && r.Candidate != nil && r.Candidate.Lineage.Child == id
	})
	if i < 0 {
		return fmt.Errorf("child has no passed inventor publication")
	}
	child := rows[i].Candidate
	if child.Scope != c.Scope || child.Cohort != c.Cohort || child.Evaluation != contentID(c.HeldOut) ||
		child.Incumbent != c.Incumbent {
		return fmt.Errorf("candidate scope, incumbent or held-out set changed")
	}
	if _, err := a.currentIncumbent(rows, c.Incumbent); err != nil {
		return err
	}
	m, err := child.agent()
	if err != nil {
		return err
	}
	retired := retiredAgents(a.mindStatuses(rows))
	if retired[m.Name] {
		return retiredError(m.Name)
	}
	minds, err := a.loadMinds(retired, false)
	if err != nil {
		return err
	}
	for _, mind := range minds {
		if mind.Lineage == child.Lineage {
			return printJSON(out, m.Lineage, "  ")
		}
		if mind.Name == m.Name {
			return fmt.Errorf("candidate name conflicts with an existing agent")
		}
	}
	if len(minds) >= rosterLimit() {
		return fmt.Errorf("no spare active agent slot")
	}
	if err := root.MkdirAll(admissionDir, 0700); err != nil {
		return err
	}
	dir, err := root.Lstat(admissionDir)
	if err != nil || !dir.IsDir() {
		return fmt.Errorf("inventor admission path is not a directory")
	}
	tmpID, err := randomHex(12)
	if err != nil {
		return err
	}
	tmp := filepath.Join(admissionDir, ".new-"+tmpID)
	file, err := root.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	defer root.Remove(tmp)
	if err := errors.Join(encodeJSON(file, child), file.Close()); err != nil {
		return err
	}
	if err := root.Link(tmp, path); err != nil {
		return fmt.Errorf("publish admission: %w", err)
	}
	return printJSON(out, m.Lineage, "  ")
}
