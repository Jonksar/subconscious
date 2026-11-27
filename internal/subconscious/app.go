package subconscious

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

type app struct {
	state string
	spawn func(string) (int, error)
}

const usage = "usage: subconscious {hook,worker,agents,research,eval,log,stats,review,off,on} ..."

// Main runs the command line and exits with its status.
func Main() {
	args := os.Args[1:]
	if len(args) > 0 && (args[0] == "eval" || args[0] == "agents") {
		os.Exit((app{}).run(args, os.Stdin, os.Stdout, os.Stderr))
	}
	state, err := statePath()
	if err != nil {
		if len(args) > 0 && args[0] == "hook" {
			return
		}
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	a := app{state: state}
	a.spawn = a.spawnWorker
	os.Exit(a.run(args, os.Stdin, os.Stdout, os.Stderr))
}

func (a app) run(args []string, in io.Reader, out, stderr io.Writer) int {
	if len(args) > 0 {
		switch args[0] {
		case "hook":
			if len(args) == 2 && (args[1] == "prompt" || args[1] == "tool") {
				a.runHook(args[1], in, out)
			}
			return 0
		case "worker":
			if len(args) == 2 {
				return reportError(stderr, a.runWorker(args[1]))
			}
		case "agents":
			if len(args) == 1 {
				agents, err := activeAgents()
				if err != nil {
					return reportError(stderr, err)
				}
				for _, agent := range agents {
					fmt.Fprintf(out, "%s\t%s\n", agent.Name, agent.Source)
				}
				return 0
			}
			if len(args) == 2 && args[1] == "init" {
				return reportError(stderr, initAgents())
			}
		case "research":
			if j, ok := researchArgs(args[1:]); ok {
				agents, err := activeAgents()
				if err != nil {
					return reportError(stderr, err)
				}
				selected := agents[0]
				if j.Agent != "" {
					found := false
					for _, agent := range agents {
						if agent.Name == j.Agent {
							selected, found = agent, true
						}
					}
					if !found {
						return reportError(stderr, fmt.Errorf("unknown agent %q", j.Agent))
					}
				}
				j.Agent, j.Instructions = selected.Name, selected.Instructions
				runs := filepath.Join(a.state, "runs")
				if err := os.MkdirAll(runs, 0o755); err != nil {
					return reportError(stderr, err)
				}
				runDir, err := os.MkdirTemp(runs, runPrefix()+"*-manual")
				if err != nil {
					return reportError(stderr, err)
				}
				result := research(j, runDir)
				return reportError(stderr, printJSON(out, result, " "))
			}
		case "eval":
			return runEval(args[1:], out, stderr)
		case "log":
			if count, ok := logArgs(args[1:]); ok {
				a.showLog(out, count)
				return 0
			}
		case "stats", "review":
			if len(args) == 1 {
				if args[0] == "review" {
					return reportError(stderr, a.reviewNotes(out))
				}
				return reportError(stderr, a.showStats(out))
			}
		case "off", "on":
			if len(args) == 1 {
				return reportError(stderr, a.setDisabled(args[0] == "off"))
			}
		case "-h", "--help":
			fmt.Fprintln(out, usage)
			fmt.Fprintln(out, "A background Codex researcher for Claude Code sessions.")
			fmt.Fprintln(out, "  agents [init]")
			fmt.Fprintln(out, "  research TEXT [--agent NAME] [--cwd DIR]")
			fmt.Fprintln(out, "  eval FILE")
			fmt.Fprintln(out, "  stats")
			fmt.Fprintln(out, "  review")
			return 0
		}
	}
	fmt.Fprintln(stderr, usage)
	return 2
}

func reportError(stderr io.Writer, err error) int {
	if err == nil {
		return 0
	}
	fmt.Fprintln(stderr, err)
	return 1
}

func researchArgs(args []string) (job, bool) {
	cwd, _ := os.Getwd()
	var j job
	hasText, options := false, true
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch {
		case options && arg == "--":
			options = false
		case options && arg == "--cwd" && i+1 < len(args):
			i++
			cwd = args[i]
		case options && strings.HasPrefix(arg, "--cwd="):
			cwd = strings.TrimPrefix(arg, "--cwd=")
		case options && arg == "--agent" && i+1 < len(args):
			i++
			j.Agent = args[i]
			if j.Agent == "" {
				return job{}, false
			}
		case options && strings.HasPrefix(arg, "--agent="):
			j.Agent = strings.TrimPrefix(arg, "--agent=")
			if j.Agent == "" {
				return job{}, false
			}
		case hasText || (options && len(arg) > 1 && arg[0] == '-'):
			return job{}, false
		default:
			j.Prompt, hasText = arg, true
		}
	}
	j.Cwd = &cwd
	return j, hasText
}

func logArgs(args []string) (int, bool) {
	count := 20
	for i := 0; i < len(args); i++ {
		if !strings.HasPrefix(args[i], "-n") {
			return 0, false
		}
		num := strings.TrimPrefix(args[i], "-n")
		num = strings.TrimPrefix(num, "=")
		if num == "" && i+1 < len(args) {
			i++
			num = args[i]
		}
		var err error
		count, err = strconv.Atoi(num)
		if err != nil || count < 0 {
			return 0, false
		}
	}
	return count, true
}

func envOr(key, fallback string) string {
	if value, ok := os.LookupEnv(key); ok {
		return value
	}
	return fallback
}

func envInt(key string, fallback int) int {
	value, err := strconv.Atoi(strings.TrimSpace(os.Getenv(key)))
	if err != nil {
		return fallback
	}
	return value
}

func cut(s string, n int) string {
	for i := range s {
		if n == 0 {
			return s[:i]
		}
		n--
	}
	return s
}

var validAgent = regexp.MustCompile(`^[a-z0-9-]{1,32}$`)

type agent struct {
	Name         string
	Instructions string
	Source       string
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

func activeAgents() ([]agent, error) {
	dir, err := agentsPath()
	if err != nil {
		return nil, err
	}
	var agents []agent
	entries, _ := os.ReadDir(dir)
	slices.SortFunc(entries, func(a, b os.DirEntry) int {
		return strings.Compare(strings.TrimSuffix(a.Name(), ".md"), strings.TrimSuffix(b.Name(), ".md"))
	})
	for _, entry := range entries {
		name, markdown := strings.CutSuffix(entry.Name(), ".md")
		if !markdown || !validAgent.MatchString(name) {
			continue
		}
		path := filepath.Join(dir, entry.Name())
		if info, err := os.Stat(path); err != nil || !info.Mode().IsRegular() {
			continue
		}
		instructions, err := os.ReadFile(path)
		if err == nil && strings.TrimSpace(string(instructions)) != "" {
			agents = append(agents, agent{name, string(instructions), path})
			if len(agents) == 4 {
				break
			}
		}
	}
	if len(agents) == 0 {
		return []agent{{"research", taskWhere, "built-in"}}, nil
	}
	return agents, nil
}

func initAgents() error {
	dir, err := agentsPath()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	file, err := os.OpenFile(filepath.Join(dir, "research.md"), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	_, err = file.WriteString(taskWhere)
	return errors.Join(err, file.Close())
}
