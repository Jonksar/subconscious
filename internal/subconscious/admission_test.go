package subconscious

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestAdmissionScanStopsAt16Candidates(t *testing.T) {
	a, _ := fixtureInventor(t)
	dir := filepath.Join(a.state, admissionDir)
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	candidates := map[string]inventorCandidate{}
	for i := range 5000 {
		candidate := admissionFixtureCandidate(fmt.Sprintf("scan-fixture-%d", i))
		child := candidate.Lineage.Child
		name := child + ".json"
		candidates[name] = candidate
		if err := os.WriteFile(filepath.Join(dir, name), []byte("{}"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	// Use this filesystem's directory order so the fixture works on APFS and Linux.
	file, err := os.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	entries, err := file.ReadDir(64)
	file.Close()
	if err != nil || len(entries) != 64 {
		t.Fatalf("fixture entries = %d, error %v", len(entries), err)
	}
	slices.SortFunc(entries, func(a, b os.DirEntry) int { return strings.Compare(a.Name(), b.Name()) })
	for _, tc := range []struct {
		name, file string
		visible    bool
	}{
		{"past 16 candidates", entries[16].Name(), false},
		{"within bounds", entries[15].Name(), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := writeJSON(filepath.Join(dir, tc.file), candidates[tc.file]); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.WriteFile(filepath.Join(dir, tc.file), []byte("{}"), 0600) })
			got := hookRun(t, a, []string{"agents"}, nil)
			if strings.Contains(got, candidates[tc.file].Lineage.Agent) != tc.visible {
				t.Fatalf("candidate visible = %t, want %t", !tc.visible, tc.visible)
			}
		})
	}
}

func admissionFixtureCandidate(run string) inventorCandidate {
	child := contentID([]string{run, "cache", candidateMarkdown})
	return inventorCandidate{
		Schema: 1, Procedure: inventorVersion, Cohort: "cache", Markdown: candidateMarkdown, Writer: "claude-fable-5-2",
		Lineage: agentVersion{Agent: "invented-" + child[:22], Child: child, Run: run, ID: contentID([]string{child, candidateMarkdown})},
		Trial: inventorTrial{Run: run, Procedure: inventorVersion, Status: "passed", Checks: []triggerCheck{
			{Case: 1, Passed: true, Improved: true, WantWake: true, Wake: boolPtr(true)},
			{Case: 2, Passed: true, WantWake: false, Wake: boolPtr(false)},
		}},
	}
}

func TestAdmissionScanDoesNotPass64JunkEntries(t *testing.T) {
	a, _ := fixtureInventor(t)
	dir := filepath.Join(a.state, admissionDir)
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	for i := range 5000 {
		if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("00000000-junk-%04d", i)), nil, 0600); err != nil {
			t.Fatal(err)
		}
	}
	// Select a filename outside the first page in the filesystem's directory order.
	for i := range 128 {
		candidate := admissionFixtureCandidate(fmt.Sprintf("entry-fixture-%d", i))
		name := candidate.Lineage.Child + ".json"
		if err := writeJSON(filepath.Join(dir, name), candidate); err != nil {
			t.Fatal(err)
		}
		file, err := os.Open(dir)
		if err != nil {
			t.Fatal(err)
		}
		entries, err := file.ReadDir(64)
		file.Close()
		if err != nil {
			t.Fatal(err)
		}
		if slices.ContainsFunc(entries, func(entry os.DirEntry) bool { return entry.Name() == name }) {
			if err := os.Remove(filepath.Join(dir, name)); err != nil {
				t.Fatal(err)
			}
			continue
		}
		if got := hookRun(t, a, []string{"agents"}, nil); strings.Contains(got, candidate.Lineage.Agent) {
			t.Fatal("scan passed 64 junk entries to load a candidate")
		}
		return
	}
	t.Fatal("could not place the fixture candidate outside the first 64 entries")
}
