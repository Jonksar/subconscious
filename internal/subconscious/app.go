package subconscious

import (
	"fmt"
	"io"
	"os"
	"path/filepath"

	"slices"
	"strconv"
	"strings"
	"time"
)

type app struct {
	meteringErrors  io.Writer
	state           string
	spawn           func(string) (int, error)
	spawnFollowup   func(string) (int, error)
	spawnInventor   func(string) (int, error)
	spawnPeriod     func(string) (int, error) // the detached period command; nil runs subconscious period
	inventorCommand func(model, prompt string, cap float64) (authorResult, error)
	tuneCommand     func(model, prompt string) ([]byte, error)
	now             func() float64 // the contract and cluster clock; nil is the wall clock
}

func (a app) clock() float64 {
	if a.now != nil {
		return a.now()
	}
	return nowSeconds()
}

const usage = "usage: subconscious {hook,agents,research,eval,log,stats,review,record,tune,revive,utility,experiment,settle,estimate,inventor,dashboard,off,on,update,version} ..."

// Main runs the command line and exits with its status.
func Main() {
	args := os.Args[1:]
	cleanupOldExecutable()
	if len(args) > 0 && (args[0] == "eval" || args[0] == "version" ||
		(len(args) == 2 && args[0] == "agents" && args[1] == "init")) {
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
	os.Exit(a.run(args, os.Stdin, os.Stdout, os.Stderr))
}

func (a app) run(args []string, in io.Reader, out, stderr io.Writer) int {
	a.meteringErrors = stderr
	if len(args) > 0 {
		switch args[0] {
		case "hook":
			if len(args) == 2 && (args[1] == "prompt" || args[1] == "tool" || args[1] == "session") {
				a.runHook(args[1], in, out, stderr)
				if args[1] != "session" {
					a.scheduleUpdateCheck()
				}
			}
			return 0
		case "auto-update":
			// The detached spawn passes the state directory as an argument.
			if len(args) <= 2 {
				a.autoUpdate()
				return 0
			}
		case "update":
			return reportError(stderr, a.runUpdate(args[1:], out))
		case "version":
			if len(args) == 1 {
				fmt.Fprintln(out, version)
				return 0
			}
		case "worker":
			a.meteringErrors = nil
			if len(args) == 2 {
				return reportError(stderr, a.runWorker(args[1]))
			}
		case "period":
			if len(args) <= 2 {
				return reportError(stderr, a.runPeriod())
			}
		case "recover-notes":
			if len(args) == 2 {
				return reportError(stderr, a.recoverNotes())
			}
		case "followup":
			a.meteringErrors = nil
			if len(args) == 2 {
				return reportError(stderr, a.runFollowup(args[1]))
			}
			if len(args) == 3 && args[2] == followupReservationArg {
				return reportError(stderr, a.runFollowupWorker(args[1], true))
			}
		case "agents":
			if len(args) == 1 {
				return reportError(stderr, a.showAgents(out))
			}
			if len(args) == 2 && args[1] == "init" {
				return reportError(stderr, initAgents(out))
			}
		case "research":
			if j, ok := researchArgs(args[1:]); ok {
				selected, err := a.researchMind(j.Agent)
				if err != nil {
					return reportError(stderr, err)
				}
				j.Agent, j.Instructions, j.When = selected.Name, selected.Instructions, selected.When
				j.Stimulus = "prompt"
				runs := filepath.Join(a.state, "runs")
				if err := os.MkdirAll(runs, 0o755); err != nil {
					return reportError(stderr, err)
				}
				runDir, err := os.MkdirTemp(runs, runPrefix()+"*-manual")
				if err != nil {
					return reportError(stderr, err)
				}
				v := selected.version()
				j.Version = &v
				attempt := a.beginMetered("manual_research", j.Agent, "", j.Version)
				at := time.Now()
				book, _ := readPrices()
				result := a.research(j, runDir)
				path := filepath.Join(runDir, "codex.log")
				bill := codexBill(path, result.Model, lastUsage(path), book, at)
				a.endMetered(attempt, []pricedCall{bill})
				return reportError(stderr, printJSON(out, result, " "))
			}
		case "dashboard":
			if addr, ok := dashboardArgs(args[1:]); ok {
				return reportError(stderr, a.serveDashboard(out, addr))
			}
		case "utility":
			return reportError(stderr, a.utilityCLI(args[1:], out))
		case "experiment":
			return reportError(stderr, a.experimentCLI(args[1:], out))
		case "settle":
			return reportError(stderr, a.settleCLI(args[1:], out))
		case "estimate":
			return reportError(stderr, a.estimateCLI(args[1:], out))
		case "inventor":
			return reportError(stderr, a.inventorCLI(args[1:], out))
		case "inventor-background":
			if len(args) == 2 && args[1] == a.state {
				return reportError(stderr, a.runInventor(io.Discard, true))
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
		case "record":
			if len(args) == 1 {
				return reportError(stderr, a.showRecord(out, ""))
			}
			if len(args) == 2 && validAgent.MatchString(args[1]) {
				return reportError(stderr, a.showRecord(out, args[1]))
			}
		case "tune":
			if len(args) == 2 || (len(args) == 3 && args[2] == "--apply") {
				return reportError(stderr, a.tune(out, args[1], len(args) == 3))
			}
		case "revive":
			if len(args) == 2 {
				return reportError(stderr, a.revive(out, args[1]))
			}
		case "off", "on":
			if len(args) == 1 {
				return reportError(stderr, a.setDisabled(args[0] == "off"))
			}
		case "-h", "--help":
			fmt.Fprintln(out, usage)
			fmt.Fprintln(out, "Run background research sub-minds for Claude Code sessions.")
			fmt.Fprintln(out, "  agents [init]")
			fmt.Fprintln(out, "  research TEXT [--agent NAME] [--cwd DIR]")
			fmt.Fprintln(out, "  eval FILE")
			fmt.Fprintln(out, "  stats")
			fmt.Fprintln(out, "  review")
			fmt.Fprintln(out, "  record [NAME]")
			fmt.Fprintln(out, "  tune NAME [--apply]")
			fmt.Fprintln(out, "  revive NAME")
			fmt.Fprintln(out, "  utility {show [BASIS],replay [BASIS],record FILE}")
			fmt.Fprintln(out, "  experiment show [SESSION|--audit]")
			fmt.Fprintln(out, "  settle [--dry-run | --reconcile DAYS]")
			fmt.Fprintln(out, "  estimate [--refresh] [--json] | --checks [--replicates N] [--seed S]")
			fmt.Fprintln(out, "  dashboard [--addr HOST:PORT]")
			fmt.Fprintln(out, "  inventor {status,run,inspect CHILD_ID,admit CHILD_ID,withdraw CHILD_ID}")
			fmt.Fprintln(out, "  update [--check]")
			fmt.Fprintln(out, "  version")
			return 0
		}
	}
	fmt.Fprintln(stderr, usage)
	return 2
}

func (a app) researchMind(name string) (agent, error) {
	lock, err := a.lockState()
	if err != nil {
		return agent{}, err
	}
	defer lock.Close()
	rows, err := a.readLedger()
	if err != nil {
		return agent{}, err
	}
	retired := retiredAgents(a.mindStatuses(rows))
	minds, err := a.loadMinds(retired, name != "")
	if err != nil {
		return agent{}, err
	}
	if name == "" {
		if len(minds) == 0 {
			return agent{}, fmt.Errorf("no active sub-minds")
		}
		return minds[0], nil
	}
	index := slices.IndexFunc(minds, func(mind agent) bool { return mind.Name == name })
	if index < 0 {
		return agent{}, fmt.Errorf("unknown sub-mind %q", name)
	}
	if retired[name] {
		return agent{}, retiredError(name)
	}
	return minds[index], nil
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
