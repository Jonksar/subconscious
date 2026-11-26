package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
)

type evalCase struct {
	ID       string    `json:"id"`
	Expect   string    `json:"expect"`
	Kind     string    `json:"kind"`
	Request  string    `json:"request"`
	Already  []*string `json:"already"`
	Findings []*string `json:"findings"`
	Why      string    `json:"why"`
}

type evalResult struct {
	got  string
	note string
}

var evalOneLine = strings.NewReplacer("\r\n", " ", "\r", " ", "\n", " ")

func runEval(args []string, out, stderr io.Writer) int {
	flags := flag.NewFlagSet("eval", flag.ContinueOnError)
	flags.SetOutput(stderr)
	flags.Usage = func() { fmt.Fprintln(stderr, "usage: subconscious eval FILE [--limit N] [--parallel N]") }
	limit := flags.Int("limit", 0, "maximum cases to run, 0 for all")
	parallel := flags.Int("parallel", 3, "maximum concurrent cases")
	if len(args) == 0 {
		flags.Usage()
		return 2
	}
	if err := flags.Parse(args[1:]); err != nil {
		return 2
	}
	if flags.NArg() != 0 || *limit < 0 || *parallel <= 0 {
		flags.Usage()
		return 2
	}
	cases, err := readEvalCases(args[0])
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 2
	}
	if *limit > 0 && *limit < len(cases) {
		cases = cases[:*limit]
	}

	results := make([]evalResult, len(cases))
	jobs := make(chan int)
	var workers sync.WaitGroup
	for range min(*parallel, len(cases)) {
		workers.Go(func() {
			for index := range jobs {
				results[index] = runEvalCase(cases[index])
			}
		})
	}
	for index := range cases {
		jobs <- index
	}
	close(jobs)
	workers.Wait()

	var correct, falseAlarms, misses, errors, silent, positive int
	for index, entry := range cases {
		if entry.Expect == "silent" {
			silent++
		} else {
			positive++
		}
		result := results[index]
		if result.got == entry.Expect {
			correct++
			continue
		}
		switch result.got {
		case "error":
			errors++
		case "note":
			falseAlarms++
		case "silent":
			misses++
		}
		fmt.Fprintf(out, "%s expected %s got %s", evalOneLine.Replace(entry.ID), entry.Expect, result.got)
		if result.got == "note" {
			fmt.Fprintf(out, " %s", evalOneLine.Replace(cut(result.note, 160)))
		}
		fmt.Fprintln(out)
	}
	fmt.Fprintf(out, "correct %d/%d, false alarms %d/%d, misses %d/%d, errors %d, model %s, effort %s\n",
		correct, len(cases), falseAlarms, silent, misses, positive, errors, researchModel(), researchEffort())
	if correct != len(cases) {
		return 1
	}
	return 0
}

func readEvalCases(path string) ([]evalCase, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var cases []evalCase
	lineNumber := 0
	for line := range bytes.Lines(data) {
		lineNumber++
		var entry evalCase
		if err := json.Unmarshal(line, &entry); err != nil {
			return nil, fmt.Errorf("%s line %d: %w", path, lineNumber, err)
		}
		if strings.TrimSpace(entry.ID) == "" || strings.TrimSpace(entry.Kind) == "" ||
			strings.TrimSpace(entry.Request) == "" || strings.TrimSpace(entry.Why) == "" ||
			(entry.Expect != "note" && entry.Expect != "silent") || entry.Already == nil || entry.Findings == nil {
			return nil, fmt.Errorf("%s line %d: invalid or missing case fields", path, lineNumber)
		}
		for _, values := range [][]*string{entry.Already, entry.Findings} {
			for _, value := range values {
				if value == nil {
					return nil, fmt.Errorf("%s line %d: array entries must be strings", path, lineNumber)
				}
			}
		}
		cases = append(cases, entry)
	}
	return cases, nil
}

func runEvalCase(entry evalCase) evalResult {
	dir, err := os.MkdirTemp("", "subconscious-research-")
	if err != nil {
		return evalResult{got: "error"}
	}
	defer os.RemoveAll(dir)
	already := make([]string, len(entry.Already))
	for index, value := range entry.Already {
		already[index] = *value
	}
	findings := make([]string, len(entry.Findings))
	for index, value := range entry.Findings {
		findings[index] = "- " + evalOneLine.Replace(*value)
	}
	found := strings.Join(findings, "\n")
	if len(findings) == 0 {
		found = "(nothing was found)"
	}
	data, err := runCodex(dir, evalTask(entry.Request, strings.Join(already, "\n"), found), answerSchema, false)
	if err != nil {
		return evalResult{got: "error"}
	}
	useful, note, _ := parseAnswer(string(data))
	if useful {
		return evalResult{got: "note", note: note}
	}
	return evalResult{got: "silent"}
}
