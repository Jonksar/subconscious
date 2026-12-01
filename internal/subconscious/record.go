package subconscious

import (
	"cmp"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
)

type recordJob struct {
	Start, Finished, Delivered, Review, Merged, Expired *ledgerRow
}

// Join by job before applying agent or project filters, including legacy outcome rows.
func ledgerJobs(rows []ledgerRow) []recordJob {
	jobs := []recordJob{}
	index := map[string]int{}
	for i := range rows {
		row := &rows[i]
		if row.Job == "" {
			continue
		}
		n, ok := index[row.Job]
		var job recordJob
		if ok {
			job = jobs[n]
		}
		var dest **ledgerRow
		switch row.Event {
		case "started":
			dest = &job.Start
		case "finished":
			dest = &job.Finished
		case "delivered":
			dest = &job.Delivered
		case "reviewed":
			dest = &job.Review
		case "merged":
			dest = &job.Merged
		case "expired":
			dest = &job.Expired
		default:
			continue
		}
		if *dest == nil || (*dest).At <= row.At {
			*dest = row
		}
		if ok {
			jobs[n] = job
		} else {
			index[row.Job] = len(jobs)
			jobs = append(jobs, job)
		}
	}
	slices.SortStableFunc(jobs, func(a, b recordJob) int {
		return cmp.Compare(a.first().At, b.first().At)
	})
	return jobs
}

func (j recordJob) first() ledgerRow {
	for _, row := range []*ledgerRow{j.Start, j.Finished, j.Delivered, j.Review, j.Merged, j.Expired} {
		if row != nil {
			return *row
		}
	}
	return ledgerRow{}
}

func (j recordJob) agent() string { return agentName(j.first().Agent) }

func (j recordJob) stimulus() string {
	var stimulus string
	if j.Start != nil {
		stimulus = j.Start.Stimulus
	}
	return stimulusName(stimulus)
}

func (j recordJob) judged() bool {
	return j.Merged == nil && j.Review != nil && slices.Contains(noteVerdicts[:], j.Review.Verdict)
}

func noteClaim(kind, claim, note string) (string, string) {
	if claim == "" {
		return "unknown", note
	}
	if kind == "" {
		kind = "unknown"
	}
	return kind, claim
}

type recordCounts struct {
	wakes, declines, notes, delivered, merged, used, ignored, unclear int
	causes                                                            map[string]int
}

func countRecord(jobs []recordJob) recordCounts {
	counts := recordCounts{causes: map[string]int{}}
	for _, j := range jobs {
		if j.Start != nil {
			counts.wakes++
		}
		if j.Finished != nil {
			if j.Finished.Woke != nil && !*j.Finished.Woke {
				counts.declines++
			} else if j.Finished.Useful {
				counts.notes++
			}
		}
		if j.Delivered != nil {
			counts.delivered++
		}
		if j.Merged != nil {
			counts.merged++
		}
		if !j.judged() {
			continue
		}
		switch j.Review.Verdict {
		case "used":
			counts.used++
		case "ignored":
			counts.ignored++
			counts.causes[recordCause(j.Review.Cause)]++
		case "unclear":
			counts.unclear++
		}
	}
	return counts
}

func (c recordCounts) String() string {
	return fmt.Sprintf("wakes %d, declines %d, notes %d, delivered %d, merged %d, used %d, ignored %d, unclear %d", c.wakes, c.declines, c.notes, c.delivered, c.merged, c.used, c.ignored, c.unclear)
}

func (c recordCounts) research() string {
	return fmt.Sprintf("notes %d, used %d, ignored %d, unclear %d\nignored causes: %s\n", c.notes, c.used, c.ignored, c.unclear, recordCauses(c.causes))
}

func recordCause(cause string) string {
	if cause = strings.Join(strings.Fields(cause), " "); cause == "" {
		return "unknown"
	}
	return cause
}

func recordCauses(causes map[string]int) string {
	parts := []string{}
	for _, cause := range slices.Sorted(maps.Keys(causes)) {
		parts = append(parts, fmt.Sprintf("%s %d", cause, causes[cause]))
	}
	if len(parts) == 0 {
		return "none"
	}
	return strings.Join(parts, ", ")
}

func agentRecordJobs(rows []ledgerRow, name string) []recordJob {
	jobs := []recordJob{}
	for _, j := range ledgerJobs(rows) {
		if j.agent() == agentName(name) {
			jobs = append(jobs, j)
		}
	}
	return jobs
}

func (a app) showRecord(out io.Writer, name string) error {
	rows, err := a.readLedger()
	if err != nil {
		return err
	}
	learned, err := a.intervalSnapshot()
	if err != nil {
		return err
	}
	statuses := mindStatuses(rows)
	starting := defaultInterval()
	if name != "" {
		return printRecord(out, rows, name, learned.current(name, starting), starting, statuses[name])
	}
	agents, err := a.loadMinds(retiredAgents(statuses), true)
	if err != nil {
		return err
	}
	byName := map[string][]recordJob{}
	for _, agent := range agents {
		byName[agent.Name] = nil
	}
	for _, j := range ledgerJobs(rows) {
		name := j.agent()
		if jobs, ok := byName[name]; ok || name != "research" {
			byName[name] = append(jobs, j)
		}
	}
	var text strings.Builder
	for _, name := range slices.Sorted(maps.Keys(byName)) {
		fmt.Fprintf(&text, "%s: %s, interval %d steps, %s\n", name, countRecord(byName[name]), learned.current(name, starting), statuses[name])
	}
	_, err = io.WriteString(out, text.String())
	return err
}

func printRecord(out io.Writer, rows []ledgerRow, name string, current, starting int, status mindStatus) error {
	jobs := agentRecordJobs(rows, name)
	counts := countRecord(jobs)
	var text strings.Builder
	fmt.Fprintf(&text, "%s, %s\ninterval %d steps (starting %d)\n%s\n", agentName(name), status, current, starting, counts)
	byStimulus, byWord := map[string][]recordJob{}, map[string][]recordJob{}
	for _, j := range jobs {
		byStimulus[j.stimulus()] = append(byStimulus[j.stimulus()], j)
		if j.Start != nil && j.Start.Word != "" {
			byWord[j.Start.Word] = append(byWord[j.Start.Word], j)
		}
	}
	for _, stimulus := range []string{"prompt", "word", "turns"} {
		fmt.Fprintf(&text, "stimulus %s: %s\n", stimulus, countRecord(byStimulus[stimulus]))
	}
	fmt.Fprintf(&text, "ignored causes: %s\n", recordCauses(counts.causes))
	for _, word := range slices.Sorted(maps.Keys(byWord)) {
		counts := countRecord(byWord[word])
		fmt.Fprintf(&text, "word %q: wakes %d, notes %d\n", word, counts.wakes, counts.notes)
	}
	reasons := recordReasons(jobs)
	if reasons != "" {
		fmt.Fprintf(&text, "recent verdicts:\n%s", reasons)
	}
	_, err := io.WriteString(out, text.String())
	return err
}

func recordReasons(jobs []recordJob) string {
	jobs = slices.Clone(jobs)
	slices.SortStableFunc(jobs, func(a, b recordJob) int {
		var at, bt float64
		if a.Review != nil {
			at = a.Review.At
		}
		if b.Review != nil {
			bt = b.Review.At
		}
		return cmp.Compare(bt, at)
	})
	var text strings.Builder
	count := 0
	for _, j := range jobs {
		if !j.judged() {
			continue
		}
		reason := strings.Join(strings.Fields(strings.NewReplacer("`", " ", "#", " ").Replace(j.Review.Reason)), " ")
		if reason == "" {
			continue
		}
		label := j.Review.Verdict
		if label == "ignored" {
			label += "/" + recordCause(j.Review.Cause)
		}
		fmt.Fprintf(&text, "%s: %s\n", label, reason)
		count++
		if count == 8 {
			break
		}
	}
	return text.String()
}

func researchRecord(rows []ledgerRow, name, cwd string) string {
	jobs := agentRecordJobs(rows, name)
	counts := countRecord(jobs)
	if counts.used+counts.ignored+counts.unclear == 0 {
		return ""
	}
	var text strings.Builder
	text.WriteString(counts.research())
	if cwd != "" {
		local := []recordJob{}
		for _, j := range jobs {
			if j.Start != nil && j.Start.Cwd == cwd {
				local = append(local, j)
			}
		}
		counts := countRecord(local)
		if counts.used+counts.ignored+counts.unclear > 0 {
			fmt.Fprintf(&text, "cwd %s\n%s", strings.Join(strings.Fields(cwd), " "), counts.research())
		}
	}
	text.WriteString(recordReasons(jobs))
	return cut(text.String(), 1500)
}
