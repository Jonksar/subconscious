package subconscious

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"
)

var validAgent = regexp.MustCompile(`^[a-z0-9-]{1,32}$`)

type agent struct {
	Lineage      agentVersion
	Name         string
	Instructions string
	Source       string
	Words        []string
	When         string
	Rival        string // a variant and its parent split their stimuli
}

func builtinAgents() []agent {
	return []agent{
		{
			Name:         "existing-work",
			When:         "The request builds, adds, rewrites or automates something, or asks how to do a task that a tool, script, branch or earlier pull request may already do.",
			Instructions: "Look for work that already exists and that this request would duplicate or must build on: a merged or open pull request, a branch, a script, a command, a skill or an earlier implementation. Name it precisely: repository, path, pull request number or command. Report only work you have confirmed exists.\n\n" + taskWhere,
			Source:       "built-in",
		},
		{
			Name:         "premise",
			When:         "The request rests on a stated assumption about how something works, what state it is in, or what was decided, and being wrong about it would change the work.",
			Instructions: "Check the assumptions the request rests on. Look for evidence that one is wrong: the thing was already done, was decided against, is in a different state than described, or cannot work as described. Report only a contradiction you can source; do not report that an assumption holds.\n\n" + taskWhere,
			Source:       "built-in",
		},
		{
			Name:         "known-failure",
			Words:        []string{"deadlock", "oomkilled", "rate limit exceeded", "flaky"},
			When:         "The request takes an approach, uses a tool or touches an area where this team may have hit a failure, a limit or an incident before.",
			Instructions: "Look for a failure, limit or incident that this approach, tool or area has already hit here, with what happened and what fixed or avoided it. Prefer the team's own history over general knowledge. Report only a failure that would recur on the path the main agent is on.\n\n" + taskWhere,
			Source:       "built-in",
		},
		{
			Name:         "external-fact",
			Words:        []string{"deprecated", "breaking change", "end of life"},
			When:         "The request depends on the current behaviour, version, limit or price of something outside this codebase: a library, an API, a vendor, a product or a standard.",
			Instructions: "Check the current external facts the request depends on: whether an API, option or product behaviour still exists as assumed, published limits, breaking changes and removals. Use current official documentation. Report only a fact that differs from what the main agent is likely to assume.\n\n" + taskWhere,
			Source:       "built-in",
		},
	}
}

func agentsPath() (string, error) {
	home, err := os.UserHomeDir()
	value := os.Getenv("SUBCONSCIOUS_AGENTS")
	if value == "" {
		if err != nil {
			return "", err
		}
		value = filepath.Join(home, ".config", "subconscious", "agents")
	}
	if value == "~" || strings.HasPrefix(value, "~/") {
		if err != nil {
			return "", err
		}
		value = filepath.Join(home, strings.TrimPrefix(value[1:], "/"))
	}
	if !filepath.IsAbs(value) {
		return "", errors.New("SUBCONSCIOUS_AGENTS must be an absolute path")
	}
	return filepath.Clean(value), nil
}

func parseAgentFile(text string) (agent, error) {
	return parseAgentText(text, false)
}

func frontMatterEnd(lines []string) int {
	delimiter := func(line string) bool {
		return strings.TrimSuffix(strings.TrimSuffix(line, "\r\n"), "\n") == "---"
	}
	if !delimiter(lines[0]) {
		return 0
	}
	for i := 1; i < len(lines); i++ {
		if delimiter(lines[i]) {
			return i
		}
	}
	return 0
}

func parseAgentText(text string, requireFrontMatter bool) (agent, error) {
	parsed := agent{Instructions: text}
	lines := strings.SplitAfter(text, "\n")
	headerEnd := frontMatterEnd(lines)
	var hasWords, hasWhen bool
	if headerEnd > 0 {
		parsed.Instructions = strings.Join(lines[headerEnd+1:], "")
		for _, line := range lines[1:headerEnd] {
			key, value, hasColon := strings.Cut(line, ":")
			key, value = strings.TrimSpace(key), strings.TrimSpace(value)
			switch key {
			case "words":
				if !hasColon || !utf8.ValidString(value) {
					return agent{}, errors.New("words must be comma-separated phrases")
				}
				hasWords = true
				parsed.Words = nil
				for _, word := range strings.Split(value, ",") {
					word = strings.ToLower(strings.TrimSpace(word))
					if word == "" {
						continue
					}
					if utf8.RuneCountInString(word) < 2 || utf8.RuneCountInString(word) > 40 {
						return agent{}, errors.New("each word phrase must contain 2 to 40 characters")
					}
					parsed.Words = append(parsed.Words, word)
				}
				if len(parsed.Words) > 20 {
					return agent{}, errors.New("words must contain at most 20 phrases")
				}
			case "when":
				if !hasColon || !utf8.ValidString(value) || lineBreak.MatchString(value) || utf8.RuneCountInString(value) > 400 {
					return agent{}, errors.New("when must be one line of at most 400 characters")
				}
				hasWhen, parsed.When = true, value
			}
		}
	}
	if requireFrontMatter && (headerEnd == 0 || !hasWords || !hasWhen || parsed.When == "") {
		return agent{}, errors.New("tuned sub-mind requires words and nonempty when front matter")
	}
	if strings.TrimSpace(parsed.Instructions) == "" {
		return agent{}, errors.New("sub-mind body must contain text")
	}
	return parsed, nil
}

// Expanding the roster does not raise the concurrent worker limit.
func rosterLimit() int {
	return min(10, max(8, envInt("SUBCONSCIOUS_MAX_AGENTS", 8)))
}

func loadAgents(retired map[string]bool, includeRetired bool) ([]agent, error) {
	limit := rosterLimit()
	dir, err := agentsPath()
	if err != nil {
		return nil, err
	}
	var active, retiredMinds []agent
	hasValidFile := false
	entries, _ := os.ReadDir(dir)
	slices.SortFunc(entries, func(a, b os.DirEntry) int {
		return strings.Compare(strings.TrimSuffix(a.Name(), ".md"), strings.TrimSuffix(b.Name(), ".md"))
	})
	for _, entry := range entries {
		if !includeRetired && len(active) == limit {
			break
		}
		name, markdown := strings.CutSuffix(entry.Name(), ".md")
		if !markdown || !validAgent.MatchString(name) {
			continue
		}
		isRetired := retired[name]
		if isRetired {
			if !includeRetired && hasValidFile {
				continue
			}
		} else if len(active) == limit {
			continue
		}
		path := filepath.Join(dir, entry.Name())
		if info, err := os.Stat(path); err != nil || !info.Mode().IsRegular() {
			continue
		}
		text, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		parsed, err := parseAgentFile(string(text))
		if err != nil {
			continue
		}
		parsed.Name, parsed.Source = name, path
		hasValidFile = true
		if !isRetired {
			active = append(active, parsed)
		} else if includeRetired {
			retiredMinds = append(retiredMinds, parsed)
		}
	}
	if !hasValidFile {
		for _, mind := range builtinAgents() {
			if !retired[mind.Name] {
				active = append(active, mind)
			} else if includeRetired {
				retiredMinds = append(retiredMinds, mind)
			}
		}
	}
	return append(active, retiredMinds...), nil
}

func (a app) showAgents(out io.Writer) error {
	rows, err := a.readLedger()
	if err != nil {
		return err
	}
	statuses := a.mindStatuses(rows)
	minds, err := a.loadMinds(retiredAgents(statuses), true)
	if err != nil {
		return err
	}
	for _, mind := range minds {
		if _, err := fmt.Fprintf(out, "%s\t%s\t%s\n", mind.Name, mind.Source, statuses[mind.Name]); err != nil {
			return err
		}
	}
	return nil
}

func initAgents(out io.Writer) error {
	dir, err := agentsPath()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	var errs []error
	for _, agent := range builtinAgents() {
		path := filepath.Join(dir, agent.Name+".md")
		file, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		_, writeErr := file.WriteString(agentMarkdown(agent))
		if err := errors.Join(writeErr, file.Close()); err != nil {
			errs = append(errs, err)
			continue
		}
		if _, err := fmt.Fprintln(out, path); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}
