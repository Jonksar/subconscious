package subconscious

import (
	"fmt"
	"io"

	"path/filepath"
	"strings"
	"unicode/utf8"
)

// A specialist occupies its parent's prompt slot, never a second slot. Routes
// nominate existing names, not executable prompts or admission grants.
type promptRoute struct {
	Parent     string   `json:"parent"`
	Specialist string   `json:"specialist"`
	Terms      []string `json:"terms"`
}

type routes []promptRoute

func readRoutes(path string) (routes, error) {
	var rules routes
	if path == "" {
		return nil, nil
	}
	if !filepath.IsAbs(path) {
		return nil, fmt.Errorf("research routes require an absolute path")
	}
	if err := readJSON(path, &rules); err != nil {
		return nil, err
	}
	if len(rules) == 0 || len(rules) > 32 {
		return nil, fmt.Errorf("expected 1 to 32 research routes")
	}
	parents, children := map[string]bool{}, map[string]bool{}
	for i, r := range rules {
		if !validAgent.MatchString(r.Parent) || !validAgent.MatchString(r.Specialist) ||
			r.Specialist == r.Parent || children[r.Parent] || parents[r.Specialist] || children[r.Specialist] ||
			len(r.Terms) == 0 || len(r.Terms) > 20 {
			return nil, fmt.Errorf("invalid or overlapping research family at route %d", i+1)
		}
		parents[r.Parent], children[r.Specialist] = true, true
		for j, term := range r.Terms {
			term = strings.ToLower(strings.TrimSpace(term))
			if n := utf8.RuneCountInString(term); n < 2 || n > 40 || lineBreak.MatchString(term) {
				return nil, fmt.Errorf("invalid research term at route %d", i+1)
			}
			r.Terms[j] = term
		}
	}
	return rules, nil
}

// Use only the recorded prompt prefix, so replay sees exactly the same cues.
func routeText(prompt string) string { return strings.ToLower(cut(prompt, 4000)) }

func (rs routes) matches(parent, text string) []string {
	var names []string
	for _, r := range rs {
		if r.Parent != parent {
			continue
		}
		for _, term := range r.Terms {
			if containsWord(text, term) {
				names = append(names, r.Specialist)
				break
			}
		}
	}
	return names
}

// Resolve before eligibility and arm draws. Keep lock checks after eligibility:
// an in-flight family member blocks dispatch, not the experimental observation.
func (rs routes) selectMinds(minds []agent, prompt string) ([]agent, map[string][]string, error) {
	byName := map[string]agent{}
	for _, m := range minds {
		byName[m.Name] = m
	}
	children := map[string]bool{}
	families := map[string][]string{}
	for _, r := range rs {
		if byName[r.Parent].Rival != "" || byName[r.Specialist].Rival != "" {
			return nil, nil, fmt.Errorf("research routes cannot overlap active variants")
		}
		children[r.Specialist] = true
		families[r.Parent] = append(families[r.Parent], r.Specialist)
	}
	text := routeText(prompt)
	var selected []agent
	locks := map[string][]string{}
	for _, m := range minds {
		if children[m.Name] {
			continue
		}
		parent := m.Name
		if siblings := families[parent]; len(siblings) > 0 {
			for _, name := range rs.matches(parent, text) {
				if child, ok := byName[name]; ok {
					m = child
					break
				}
			}
			locks[m.Name] = append([]string{parent}, siblings...)
		}
		selected = append(selected, m)
	}
	return selected, locks, nil
}

// Replay only observed starts, not hypothetical eligibility, savings or usefulness.
func (a app) overlap(path string, out io.Writer) error {
	rs, err := readRoutes(path)
	if err != nil {
		return err
	}
	rows, err := a.readLedgerStrict()
	if err != nil {
		return err
	}
	now := a.clock()
	since := now - freshness.Seconds()
	routed := map[string]int{}
	for _, route := range rs {
		routed[route.Specialist] = 0
	}
	used := map[string]bool{}
	for _, row := range rows {
		if row.Event == "reviewed" && row.Verdict == "used" {
			used[row.Job] = true
		}
	}
	starts, matched, contested, risk := 0, 0, 0, 0
	for _, row := range rows {
		if row.Event != "started" || row.Stimulus != "prompt" || row.At < since || row.At > now {
			continue
		}
		starts++
		names := rs.matches(row.Agent, routeText(row.Prompt))
		if len(names) == 0 {
			continue
		}
		matched++
		routed[names[0]]++
		if len(names) > 1 {
			contested++
		}
		if used[row.Job] {
			risk++
		}
	}
	return printJSON(out, map[string]any{
		"days": int(freshness.Hours() / 24), "prompt_starts": starts, "reassigned": matched,
		"multiple_matches": contested, "used_at_risk": risk, "routed": routed,
	}, "  ")
}
