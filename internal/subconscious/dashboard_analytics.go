package subconscious

import (
	"cmp"
	"fmt"
	"maps"
	"math"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

type dashboardAnalytics struct {
	Funnel       []dashboardStage     `json:"funnel"`
	UsedRate     []dashboardSeries    `json:"used_rate"`
	Probation    []dashboardProbation `json:"probation"`
	SpendPerUsed []dashboardMindSpend `json:"spend_per_used"`
	Stimuli      []dashboardStimulus  `json:"stimuli"`
	Words        []dashboardWord      `json:"words"`
	CauseGroups  []dashboardCauseSet  `json:"cause_groups"`
	Lag          []dashboardLag       `json:"lag"`
	Cost         []dashboardCost      `json:"cost"`
	Heatmap      []dashboardHeatCell  `json:"heatmap"`
	Intervals    []dashboardSeries    `json:"intervals"`
	Projects     []dashboardProject   `json:"projects"`
	Takeaways    map[string]string    `json:"takeaways"`
}

type dashboardStage struct {
	Name  string   `json:"name"`
	Count int      `json:"count"`
	Share *float64 `json:"share"`
}

type dashboardSeries struct {
	Name   string           `json:"name"`
	Color  int              `json:"color"`
	Points []dashboardPoint `json:"points"`
}

type dashboardPoint struct {
	Day     string  `json:"day"`
	At      float64 `json:"at"`
	Value   float64 `json:"value"`
	Used    int     `json:"used,omitempty"`
	Settled int     `json:"settled,omitempty"`
}

type dashboardProbation struct {
	Name     string   `json:"name"`
	Color    int      `json:"color"`
	Status   string   `json:"status"`
	Used     int      `json:"used"`
	Settled  int      `json:"settled"`
	UsedRate *float64 `json:"used_rate"`
}

type dashboardMindSpend struct {
	Name  string         `json:"name"`
	Color int            `json:"color"`
	Used  int            `json:"used"`
	Spend dashboardSpend `json:"spend"`
}

type dashboardStimulus struct {
	Name       string   `json:"name"`
	Wakes      int      `json:"wakes"`
	Notes      int      `json:"notes"`
	Used       int      `json:"used"`
	UsedPer100 *float64 `json:"used_per_100"`
}

type dashboardWord struct {
	Name        string `json:"name"`
	Wakes       int    `json:"wakes"`
	Used        int    `json:"used"`
	NoteNotUsed int    `json:"note_not_used"`
	Nothing     int    `json:"nothing"`
}

type dashboardCauseSet struct {
	Name   string           `json:"name"`
	Count  int              `json:"count"`
	Causes []dashboardCause `json:"causes"`
}

type dashboardLag struct {
	Name     string   `json:"name"`
	Used     int      `json:"used"`
	NotUsed  int      `json:"not_used"`
	UsedRate *float64 `json:"used_rate"`
}

type dashboardCost struct {
	Name     string             `json:"name"`
	Color    int                `json:"color"`
	Research *dashboardQuartile `json:"research"`
	Declined *dashboardQuartile `json:"declined"`
	// Token quartiles cover every run that reported usage, priced or not.
	ResearchTokens *dashboardQuartile `json:"research_tokens"`
	DeclinedTokens *dashboardQuartile `json:"declined_tokens"`
}

type dashboardQuartile struct {
	Count  int     `json:"count"`
	Q1     float64 `json:"q1"`
	Median float64 `json:"median"`
	Q3     float64 `json:"q3"`
}

type dashboardHeatCell struct {
	Weekday int `json:"weekday"`
	Hour    int `json:"hour"`
	Count   int `json:"count"`
	Level   int `json:"level"`
}

type dashboardProject struct {
	Name string `json:"name"`
	dashboardDay
}

type dashboardJob struct {
	recordJob
	Name, Project string
	Expired       *ledgerRow
}

func (f dashboardFilter) matches(name, project string) bool {
	return (f.Mind == "" || f.Mind == name) && (f.Project == "" || f.Project == project)
}

func dashboardProjectName(cwd string) string {
	// A session in <repo>/.claude/worktrees/<name> belongs to <repo>, not to its throwaway worktree.
	if repo, _, nested := strings.Cut(filepath.ToSlash(cwd), "/.claude/worktrees/"); nested {
		cwd = repo
	}
	name := filepath.Base(cwd)
	if name == "" || !dashboardDimension(name) {
		return "unknown"
	}
	return name
}

func dashboardJobs(rows []ledgerRow) ([]dashboardJob, map[string]dashboardJob, map[string]bool, map[string]bool) {
	jobs := []dashboardJob{}
	index := map[string]dashboardJob{}
	names, projects := map[string]bool{}, map[string]bool{}
	expired := map[string]*ledgerRow{}
	for i := range rows {
		row := &rows[i]
		switch {
		case row.Event == "expired" && row.Job != "":
			if prior := expired[row.Job]; prior == nil || row.At > prior.At {
				expired[row.Job] = row
			}
		case row.Event == "finished" && row.Job == "":
			jobs = append(jobs, dashboardJob{recordJob: recordJob{Finished: row}, Name: agentName(row.Agent), Project: dashboardProjectName(row.Cwd)})
		}
	}
	for _, job := range ledgerJobs(rows) {
		first := job.first()
		cwd := first.Cwd
		if cwd == "" && job.Finished != nil {
			cwd = job.Finished.Cwd
		}
		entry := dashboardJob{job, job.agent(), dashboardProjectName(cwd), expired[first.Job]}
		jobs = append(jobs, entry)
		index[first.Job] = entry
	}
	for _, job := range jobs {
		names[job.Name], projects[job.Project] = true, true
	}
	return jobs, index, names, projects
}

func dashboardOwner(row *ledgerRow, jobs map[string]dashboardJob) (string, string) {
	if strings.HasPrefix(row.Event, "inventor_call_") {
		return "inventor", dashboardProjectName(row.Cwd)
	}
	if job, ok := jobs[row.Job]; ok {
		return job.Name, job.Project
	}
	return agentName(row.Agent), dashboardProjectName(row.Cwd)
}

func dashboardColors(names []string) map[string]int {
	colors := make(map[string]int, len(names))
	for i, name := range names {
		colors[name] = i
		if len(names) > 8 && i >= 7 {
			colors[name] = -1
		}
	}
	return colors
}

func dashboardRate(numerator, denominator int) *float64 {
	if denominator == 0 {
		return nil
	}
	return new(100 * float64(numerator) / float64(denominator))
}

func dashboardSettled(row *ledgerRow) bool {
	return row.Verdict == "used" || (row.Verdict == "ignored" && row.Cause != "late")
}

const usedRateMinSettled = 5

type dashboardSamples struct {
	dashboardAnalytics
	colors       map[string]int
	selectedMind string
	words        map[string]*dashboardWord
	projects     map[string]*dashboardProject
	rates        map[string][]dashboardPoint
	intervals    map[string][]dashboardPoint
	prices       map[string][2][]float64
	tokens       map[string][2][]float64
}

func newDashboardAnalytics(colors map[string]int, mind string) *dashboardSamples {
	s := &dashboardSamples{
		colors: colors, selectedMind: mind, words: map[string]*dashboardWord{},
		projects: map[string]*dashboardProject{}, rates: map[string][]dashboardPoint{},
		intervals: map[string][]dashboardPoint{}, prices: map[string][2][]float64{}, tokens: map[string][2][]float64{},
	}
	for _, name := range []string{"Wakes", "Researched", "Note written", "Delivered", "Judged", "Used"} {
		s.Funnel = append(s.Funnel, dashboardStage{Name: name})
	}
	for _, name := range []string{"prompt", "word", "turns"} {
		s.Stimuli = append(s.Stimuli, dashboardStimulus{Name: name})
	}
	for _, name := range []string{"<10 s", "10–30 s", "30–60 s", "1–2 min", "2–5 min", "5–30 min", ">30 min", "Expired undelivered"} {
		s.Lag = append(s.Lag, dashboardLag{Name: name})
	}
	for weekday := range 7 {
		for hour := range 24 {
			s.Heatmap = append(s.Heatmap, dashboardHeatCell{Weekday: weekday, Hour: hour})
		}
	}
	return s
}

func (s *dashboardSamples) key(name string) string {
	if s.colors[name] < 0 && s.selectedMind == "" {
		return "Other"
	}
	return name
}

func (s *dashboardSamples) seriesColor(name string) int {
	if name == "Other" && s.selectedMind == "" && len(s.colors) > 8 {
		return -1
	}
	return s.colors[name]
}

func (s *dashboardSamples) addWake(job dashboardJob) {
	s.addHeat(job.Start)
	researched := job.Finished != nil && (job.Finished.Woke == nil || *job.Finished.Woke)
	note := researched && job.Finished.Useful
	delivered := note && job.Delivered != nil
	judged := delivered && job.judged()
	used := job.Review != nil && job.Review.Verdict == "used"
	for i, reached := range []bool{true, researched, note, delivered, judged, judged && used} {
		if reached {
			s.Funnel[i].Count++
		}
	}
	for i := range s.Stimuli {
		stim := &s.Stimuli[i]
		if stim.Name == job.stimulus() {
			stim.Wakes++
			if note {
				stim.Notes++
				if used {
					stim.Used++
				}
			}
			break
		}
	}
	if word := strings.TrimSpace(job.Start.Word); word != "" && job.stimulus() == "word" {
		if s.words[word] == nil {
			s.words[word] = &dashboardWord{Name: word}
		}
		w := s.words[word]
		w.Wakes++
		switch {
		case note && used:
			w.Used++
		case note:
			w.NoteNotUsed++
		default:
			w.Nothing++
		}
	}
}

func (s *dashboardSamples) addRun(job dashboardJob, price *float64, tokens *int64) {
	if s.projects[job.Project] == nil {
		s.projects[job.Project] = &dashboardProject{Name: job.Project}
	}
	s.projects[job.Project].addRun(job.recordJob)
	key, kind := s.key(job.Name), 0
	if job.Finished.Woke != nil && !*job.Finished.Woke {
		kind = 1
	}
	if price != nil {
		buckets := s.prices[key]
		buckets[kind] = append(buckets[kind], *price)
		s.prices[key] = buckets
	}
	if tokens != nil {
		buckets := s.tokens[key]
		buckets[kind] = append(buckets[kind], float64(*tokens))
		s.tokens[key] = buckets
	}
}

func (s *dashboardSamples) addHeat(row *ledgerRow) {
	at := dashboardTime(row.At).Local()
	s.Heatmap[(int(at.Weekday())+6)%7*24+at.Hour()].Count++
}

func (s *dashboardSamples) addVerdict(job dashboardJob, day string) {
	point := dashboardPoint{Day: day, At: job.Review.At}
	if job.Review.Verdict == "used" {
		point.Used = 1
	}
	key := s.key(job.Name)
	s.rates[key] = append(s.rates[key], point)
}

func (s *dashboardSamples) addLag(job dashboardJob, dayFor func(*ledgerRow) *dashboardDay) {
	if job.Finished == nil || !job.Finished.Useful {
		return
	}
	bucket := 7
	switch {
	case job.Delivered == nil && dayFor(job.Expired) != nil:
	case dayFor(job.Delivered) != nil && job.Delivered.At >= job.Finished.At:
		seconds := job.Delivered.At - job.Finished.At
		bucket = 0
		for _, bound := range []float64{10, 30, 60, 120, 300} {
			if seconds >= bound {
				bucket++
			}
		}
		if seconds > 1800 {
			bucket++
		}
	default:
		return
	}
	if bucket != 7 && job.Review != nil && job.Review.Verdict == "used" {
		s.Lag[bucket].Used++
	} else {
		s.Lag[bucket].NotUsed++
	}
}

func (s *dashboardSamples) addInterval(name string, row *ledgerRow) {
	s.intervals[name] = append(s.intervals[name], dashboardPoint{
		Day: dashboardTime(row.At).Local().Format(time.DateOnly), At: row.At, Value: float64(row.Interval),
	})
}

func dashboardQuartiles(values []float64) *dashboardQuartile {
	if len(values) == 0 {
		return nil
	}
	slices.Sort(values)
	percentile := func(fraction float64) float64 {
		index := fraction * float64(len(values)-1)
		lower, upper := int(index), int(math.Ceil(index))
		return values[lower] + (index-float64(lower))*(values[upper]-values[lower])
	}
	return &dashboardQuartile{len(values), percentile(.25), percentile(.5), percentile(.75)}
}

func (s *dashboardSamples) finish(data *dashboardPayload) {
	for i := 1; i < len(s.Funnel); i++ {
		s.Funnel[i].Share = dashboardRate(s.Funnel[i].Count, s.Funnel[i-1].Count)
	}
	for _, name := range slices.Sorted(maps.Keys(s.rates)) {
		points := s.rates[name]
		slices.SortStableFunc(points, compareDashboardPoints)
		var used int
		for i := range points {
			used += points[i].Used
			points[i].Used, points[i].Settled = used, i+1
			points[i].Value = *dashboardRate(used, i+1)
		}
		// A rate over one or two verdicts swings between 0% and 100% and says nothing yet.
		if len(points) < usedRateMinSettled {
			continue
		}
		points = points[usedRateMinSettled-1:]
		s.UsedRate = append(s.UsedRate, dashboardSeries{name, s.seriesColor(name), points})
	}
	s.finishMinds(data.Minds)
	for i := range s.Stimuli {
		stim := &s.Stimuli[i]
		stim.UsedPer100 = dashboardRate(stim.Used, stim.Wakes)
	}
	for _, word := range s.words {
		s.Words = append(s.Words, *word)
	}
	slices.SortFunc(s.Words, func(a, b dashboardWord) int {
		return cmp.Or(cmp.Compare(b.Wakes, a.Wakes), cmp.Compare(a.Name, b.Name))
	})
	s.Words = s.Words[:min(15, len(s.Words))]
	s.CauseGroups = []dashboardCauseSet{{Name: "Delivery"}, {Name: "Research"}}
	for _, cause := range data.Causes {
		group := &s.CauseGroups[1]
		if cause.Name == "late" || cause.Name == "unseen" {
			group = &s.CauseGroups[0]
		}
		group.Causes = append(group.Causes, cause)
		group.Count += cause.Count
	}
	for i := range s.Lag {
		bucket := &s.Lag[i]
		bucket.UsedRate = dashboardRate(bucket.Used, bucket.Used+bucket.NotUsed)
	}
	costNames := map[string]bool{}
	for name := range s.prices {
		costNames[name] = true
	}
	for name := range s.tokens {
		costNames[name] = true
	}
	for _, name := range slices.Sorted(maps.Keys(costNames)) {
		priced, metered := s.prices[name], s.tokens[name]
		s.Cost = append(s.Cost, dashboardCost{
			Name: name, Color: s.seriesColor(name),
			Research: dashboardQuartiles(priced[0]), Declined: dashboardQuartiles(priced[1]),
			ResearchTokens: dashboardQuartiles(metered[0]), DeclinedTokens: dashboardQuartiles(metered[1]),
		})
	}
	var heatMax int
	for _, cell := range s.Heatmap {
		heatMax = max(heatMax, cell.Count)
	}
	for i := range s.Heatmap {
		if cell := &s.Heatmap[i]; cell.Count > 0 {
			cell.Level = (5*cell.Count + heatMax - 1) / heatMax
		}
	}
	s.finishIntervals(data.Trend[0].Day)
	for _, project := range s.projects {
		s.Projects = append(s.Projects, *project)
	}
	slices.SortFunc(s.Projects, func(a, b dashboardProject) int {
		return cmp.Or(cmp.Compare(b.Runs, a.Runs), cmp.Compare(a.Name, b.Name))
	})
	s.Projects = s.Projects[:min(10, len(s.Projects))]
	s.addTakeaways(data)
	data.dashboardAnalytics = s.dashboardAnalytics
}

func compareDashboardPoints(a, b dashboardPoint) int { return cmp.Compare(a.At, b.At) }

func (s *dashboardSamples) finishMinds(minds []dashboardMind) {
	probation := map[string]*dashboardProbation{}
	spends := map[string]*dashboardMindSpend{}
	for _, mind := range minds {
		name := s.key(mind.Name)
		if probation[name] == nil {
			status := strings.Fields(mind.Status)[0]
			if name != mind.Name {
				status = "mixed"
			} else if status == "ledger" {
				status = "probation"
				if mind.Settled >= probationVerdicts {
					status = "persists"
				}
			}
			probation[name] = &dashboardProbation{Name: name, Color: s.seriesColor(name), Status: status}
			spends[name] = &dashboardMindSpend{Name: name, Color: s.seriesColor(name)}
		}
		p, spend := probation[name], spends[name]
		p.Used += mind.Used
		p.Settled += mind.Settled
		spend.Used += mind.Used
		if mind.Spend.PricedUSD != nil {
			spend.Spend.add(*mind.Spend.PricedUSD, true, false)
		}
		spend.Spend.Tokens.add(mind.Spend.Tokens)
		spend.Spend.UnpricedRuns += mind.Spend.UnpricedRuns
	}
	for _, name := range slices.Sorted(maps.Keys(probation)) {
		p, spend := probation[name], spends[name]
		p.UsedRate = dashboardRate(p.Used, p.Settled)
		spend.Spend.perUsed(spend.Used)
		s.Probation = append(s.Probation, *p)
		s.SpendPerUsed = append(s.SpendPerUsed, *spend)
	}
}

func (s *dashboardSamples) finishIntervals(firstDay string) {
	type intervalEvent struct {
		point dashboardPoint
		name  string
	}
	grouped := map[string][]intervalEvent{}
	for _, name := range slices.Sorted(maps.Keys(s.intervals)) {
		for _, point := range s.intervals[name] {
			key := s.key(name)
			grouped[key] = append(grouped[key], intervalEvent{point, name})
		}
	}
	start, _ := time.ParseInLocation(time.DateOnly, firstDay, time.Local)
	for _, key := range slices.Sorted(maps.Keys(grouped)) {
		events := grouped[key]
		slices.SortStableFunc(events, func(a, b intervalEvent) int { return compareDashboardPoints(a.point, b.point) })
		current := map[string]float64{}
		var sum float64
		var points []dashboardPoint
		moved := false
		for _, event := range events {
			point := event.point
			old, seen := current[event.name]
			if !seen {
				old = float64(defaultInterval())
				current[event.name] = old
				sum += old
			}
			previous := sum / float64(len(current))
			sum += point.Value - old
			current[event.name] = point.Value
			if point.Day < firstDay {
				continue
			}
			if !moved && point.Value != old {
				if len(points) == 0 && point.At > float64(start.Unix()) {
					points = append(points, dashboardPoint{Day: firstDay, At: float64(start.Unix()), Value: previous})
				}
				moved = true
			}
			point.Value = sum / float64(len(current))
			if len(points) == 0 || points[len(points)-1].Value != point.Value {
				points = append(points, point)
			}
		}
		if moved {
			s.Intervals = append(s.Intervals, dashboardSeries{key, s.seriesColor(key), points})
		}
	}
}

func (s *dashboardSamples) addTakeaways(data *dashboardPayload) {
	s.Takeaways = map[string]string{}
	add := func(chart string, samples int, format string, args ...any) {
		if samples >= 10 {
			s.Takeaways[chart] = fmt.Sprintf(format, args...)
		}
	}
	wakes, notes := s.Funnel[0].Count, s.Funnel[2].Count
	if wakes >= 10 {
		drop := 1
		for i := 2; i < len(s.Funnel); i++ {
			if s.Funnel[i-1].Count-s.Funnel[i].Count > s.Funnel[drop-1].Count-s.Funnel[drop].Count {
				drop = i
			}
		}
		before, after := s.Funnel[drop-1], s.Funnel[drop]
		if before.Count > after.Count {
			add("funnel", wakes, "The largest drop was from %s to %s (%d fewer).", strings.ToLower(before.Name), strings.ToLower(after.Name), before.Count-after.Count)
		}
	}
	var runs, declined, pricedDays int
	for _, day := range data.Trend {
		runs += day.Runs
		declined += day.Declined
		if day.Spend.PricedUSD != nil {
			pricedDays++
		}
	}
	add("trend", runs, "%d of %d completed runs declined at the trigger check.", declined, runs)
	if data.Spend.PricedUSD != nil {
		add("spend", pricedDays, "Priced spend averaged $%.4f on the %d days with priced activity.", *data.Spend.PricedUSD/float64(pricedDays), pricedDays)
	}
	if data.Spend.PerUsedUSD != nil {
		add("spend_per_used", data.Used, "Across this selection, priced spend was $%.4f per used note.", *data.Spend.PerUsedUSD)
	}
	var used, settled, passed int
	for _, mind := range s.Probation {
		used += mind.Used
		settled += mind.Settled
		if mind.Settled >= probationVerdicts && mind.UsedRate != nil && *mind.UsedRate >= 20 {
			passed++
		}
	}
	if rate := dashboardRate(used, settled); rate != nil {
		add("used_rate", settled, "%.1f%% of %d settled verdicts were used.", *rate, settled)
		add("probation", settled, "%d of %d series reached both 20 verdicts and a 20%% used rate in this selection.", passed, len(s.Probation))
	}
	add("stimuli", wakes, "%d of %d wakes produced a note.", notes, wakes)
	if len(s.Words) > 0 {
		word := s.Words[0]
		add("words", word.Wakes, "%q woke research %d times and produced %d used notes.", word.Name, word.Wakes, word.Used)
	}
	deliveryCauses, researchCauses := s.CauseGroups[0].Count, s.CauseGroups[1].Count
	add("causes", deliveryCauses+researchCauses, "%d of %d classified ignores came from delivery.", deliveryCauses, deliveryCauses+researchCauses)
	var early, late dashboardLag
	var lagSamples int
	for i, bucket := range s.Lag {
		if i != 7 {
			lagSamples += bucket.Used + bucket.NotUsed
		}
		switch {
		case i < 2:
			early.Used += bucket.Used
			early.NotUsed += bucket.NotUsed
		case i >= 4 && i < 7:
			late.Used += bucket.Used
			late.NotUsed += bucket.NotUsed
		}
	}
	earlyN, lateN := early.Used+early.NotUsed, late.Used+late.NotUsed
	if earlyN >= 10 && lateN >= 10 {
		add("lag", earlyN+lateN, "Notes delivered in under 30 s were used %.1f%% of the time. At 2 min or more, %.1f%%.", *dashboardRate(early.Used, earlyN), *dashboardRate(late.Used, lateN))
	} else if lagSamples >= 10 && s.Lag[7].NotUsed > 0 {
		add("lag", lagSamples, "%d notes expired before delivery.", s.Lag[7].NotUsed)
	}
	var researched, cheapDeclines []float64
	for _, series := range s.prices {
		researched = append(researched, series[0]...)
		cheapDeclines = append(cheapDeclines, series[1]...)
	}
	if len(researched) >= 10 && len(cheapDeclines) >= 10 {
		add("cost", len(researched)+len(cheapDeclines), "Median priced cost was $%.4f for research and $%.4f for declines.", dashboardQuartiles(researched).Median, dashboardQuartiles(cheapDeclines).Median)
	} else if len(researched) >= 10 {
		add("cost", len(researched), "The median of %d priced research runs was $%.4f.", len(researched), dashboardQuartiles(researched).Median)
	} else if len(cheapDeclines) >= 10 {
		add("cost", len(cheapDeclines), "The median of %d priced declines was $%.4f.", len(cheapDeclines), dashboardQuartiles(cheapDeclines).Median)
	} else {
		var metered, meteredDeclines []float64
		for _, series := range s.tokens {
			metered = append(metered, series[0]...)
			meteredDeclines = append(meteredDeclines, series[1]...)
		}
		if len(metered) >= 10 && len(meteredDeclines) >= 10 {
			add("cost", len(metered)+len(meteredDeclines), "A research run took a median of %.0fk tokens. A decline took %.0fk.", dashboardQuartiles(metered).Median/1000, dashboardQuartiles(meteredDeclines).Median/1000)
		} else if len(metered) >= 10 {
			add("cost", len(metered), "The median of %d research runs was %.0fk tokens.", len(metered), dashboardQuartiles(metered).Median/1000)
		}
	}
	var busiest dashboardHeatCell
	var heatRuns, changes int
	for _, cell := range s.Heatmap {
		heatRuns += cell.Count
		if cell.Count > busiest.Count {
			busiest = cell
		}
	}
	add("heatmap", heatRuns, "The busiest local slot was %s at %02d:00 (%d runs).", time.Weekday((busiest.Weekday+1)%7), busiest.Hour, busiest.Count)
	for _, series := range s.Intervals {
		changes += len(series.Points) - 1
	}
	add("intervals", changes, "Turns intervals changed %d times across %d series.", changes, len(s.Intervals))
	if len(s.Projects) > 0 {
		project := s.Projects[0]
		add("projects", runs, "%q had %d of %d completed runs.", project.Name, project.Runs, runs)
	}
	add("utility", data.Utility.Eligible, "%d of %d eligible decisions have a scored result.", data.Utility.Scored, data.Utility.Eligible)
}
