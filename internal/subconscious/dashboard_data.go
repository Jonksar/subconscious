package subconscious

import (
	"cmp"
	"errors"
	"maps"
	"math"
	"os"
	"path/filepath"
	"slices"
	"time"
)

type dashboardPayload struct {
	dashboardAnalytics
	Mind             string           `json:"mind"`
	Project          string           `json:"project"`
	MindOptions      []string         `json:"mind_options"`
	ProjectOptions   []string         `json:"project_options"`
	Basis            string           `json:"basis"`
	Days             int              `json:"days"`
	Spend            dashboardSpend   `json:"spend"`
	Used             int              `json:"used"`
	MissingRateModel string           `json:"missing_rate_model"`
	PriceCard        string           `json:"price_card"`
	PriceError       string           `json:"price_error"`
	Trend            []dashboardDay   `json:"trend"`
	Minds            []dashboardMind  `json:"minds"`
	Causes           []dashboardCause `json:"causes"`
	Utility          dashboardUtility `json:"utility"`
	Shadow           dashboardShadow  `json:"shadow"`
	LedgerRows       int              `json:"ledger_rows"`
	UnreadableLines  int              `json:"unreadable_lines"`
	LatestEvent      *time.Time       `json:"latest_event"`
	StateDir         string           `json:"state_dir"`
}

// dashboardTokens counts model tokens for runs that reported usage. It is the
// cost measure the page falls back to while no price card is configured.
type dashboardTokens struct {
	Uncached int64 `json:"uncached_input"`
	Cached   int64 `json:"cache_read"`
	Output   int64 `json:"output"`
	Runs     int   `json:"metered_runs"`
}

func (t dashboardTokens) total() int64 { return t.Uncached + t.Cached + t.Output }

func (t *dashboardTokens) add(o dashboardTokens) {
	t.Uncached += o.Uncached
	t.Cached += o.Cached
	t.Output += o.Output
	t.Runs += o.Runs
}

type dashboardSpend struct {
	PricedUSD     *float64        `json:"priced_usd"`
	UnpricedRuns  int             `json:"unpriced_runs"`
	PerUsedUSD    *float64        `json:"per_used_usd"`
	Tokens        dashboardTokens `json:"tokens"`
	PerUsedTokens *int64          `json:"per_used_tokens"`
}

func (s *dashboardSpend) add(usd float64, priced, incomplete bool) {
	if priced {
		if s.PricedUSD == nil {
			s.PricedUSD = new(float64)
		}
		*s.PricedUSD += usd
	}
	if incomplete {
		s.UnpricedRuns++
	}
}

func (s *dashboardSpend) perUsed(used int) {
	if used > 0 && s.PricedUSD != nil {
		value := *s.PricedUSD / float64(used)
		s.PerUsedUSD = &value
	}
	if used > 0 && s.Tokens.Runs > 0 {
		value := s.Tokens.total() / int64(used)
		s.PerUsedTokens = &value
	}
}

type dashboardDay struct {
	Used        int            `json:"used"`
	NetUSD      *float64       `json:"net_usd"`
	Day         string         `json:"day"`
	Declined    int            `json:"declined"`
	Silent      int            `json:"silent"`
	NoteNotUsed int            `json:"note_not_used"`
	NoteUsed    int            `json:"note_used"`
	Runs        int            `json:"runs"`
	Spend       dashboardSpend `json:"spend"`
}

type dashboardMind struct {
	Name      string         `json:"name"`
	Status    string         `json:"status"`
	Group     int            `json:"group"`
	Prompt    int            `json:"prompt"`
	Word      int            `json:"word"`
	Turns     int            `json:"turns"`
	Declined  int            `json:"declined"`
	Notes     int            `json:"notes"`
	Delivered int            `json:"delivered"`
	Used      int            `json:"used"`
	Ignored   int            `json:"ignored"`
	Unclear   int            `json:"unclear"`
	Settled   int            `json:"settled"`
	UsedRate  *float64       `json:"used_rate"`
	Interval  int            `json:"interval"`
	Spend     dashboardSpend `json:"spend"`
}

type dashboardCause struct {
	Name  string `json:"name"`
	Count int    `json:"count"`
}

type dashboardShadow struct {
	Observations int     `json:"observations"`
	Skip         int     `json:"skip"`
	Run          int     `json:"run"`
	Bytes        int64   `json:"bytes"`
	Limit        int     `json:"limit"`
	Percent      float64 `json:"percent"`
	NearCapacity bool    `json:"near_capacity"`
	Error        string  `json:"error"`
}

func dashboardTime(at float64) time.Time {
	seconds := int64(at)
	return time.Unix(seconds, int64(math.Round((at-float64(seconds))*1e9)))
}

func (a app) dashboardLedger() ([]ledgerRow, int, error) {
	lock, err := a.lockExistingState()
	if errors.Is(err, os.ErrNotExist) {
		return nil, 0, nil
	}
	if err != nil {
		return nil, 0, err
	}
	defer lock.Close()
	return a.ledgerRows(false)
}

func (a app) dashboardData(filter dashboardFilter, now time.Time) (dashboardPayload, error) {
	basis, days := filter.Basis, filter.Days
	rows, unreadable, err := a.dashboardLedger()
	if err != nil {
		return dashboardPayload{}, err
	}
	values, pending, err := a.readIntervalFiles()
	if err != nil {
		return dashboardPayload{}, err
	}
	if pending != nil && pending.recorded(rows) {
		values[pending.Agent] = pending.Interval
	}
	statuses := mindStatuses(rows)
	configured, err := a.loadMinds(retiredAgents(statuses), false)
	if err != nil {
		return dashboardPayload{}, err
	}
	active := map[string]bool{}
	for _, mind := range configured {
		active[mind.Name] = true
	}

	data := dashboardPayload{
		Basis: basis, Days: days, Mind: filter.Mind, Project: filter.Project, Trend: make([]dashboardDay, days), Minds: []dashboardMind{},
		LedgerRows: len(rows), UnreadableLines: unreadable, StateDir: a.state,
		PriceCard: os.Getenv("SUBCONSCIOUS_PRICE_CARD"),
	}
	book, err := readPrices()
	if err != nil {
		data.PriceError = err.Error()
	}
	dayIndex := make(map[string]*dashboardDay, days)
	now = now.Local()
	for i := range data.Trend {
		day := &data.Trend[i]
		day.Day = now.AddDate(0, 0, i-days+1).Format(time.DateOnly)
		dayIndex[day.Day] = day
	}
	dayFor := func(row *ledgerRow) *dashboardDay {
		if row == nil {
			return nil
		}
		return dayIndex[dashboardTime(row.At).Local().Format(time.DateOnly)]
	}
	minds := map[string]*dashboardMind{}
	getMind := func(name string) *dashboardMind {
		if minds[name] == nil {
			minds[name] = &dashboardMind{Name: name}
		}
		return minds[name]
	}
	models, rated := map[string]int{}, map[string]bool{}
	addSpend := func(row *ledgerRow, day *dashboardDay, name string) (*float64, *int64) {
		bills := dashboardBills(row, book, basis)
		var tokens dashboardTokens
		for _, bill := range bills {
			if u := bill.Usage; u != nil {
				tokens.add(dashboardTokens{Uncached: u.Input + u.CacheWrite, Cached: u.CacheRead, Output: u.Output})
				tokens.Runs = 1
			}
			if bill.Model != "" {
				models[bill.Model]++
				rated[bill.Model] = rated[bill.Model] || bill.Rate != nil && bill.Rate.Basis == basis
			}
		}
		usd, unknown := addBills(bills, basis)
		priced := len(bills) > unknown
		data.Spend.add(usd, priced, unknown > 0)
		day.Spend.add(usd, priced, unknown > 0)
		getMind(name).Spend.add(usd, priced, unknown > 0)
		data.Spend.Tokens.add(tokens)
		day.Spend.Tokens.add(tokens)
		getMind(name).Spend.Tokens.add(tokens)
		var price *float64
		if unknown == 0 && priced {
			price = &usd
		}
		var used *int64
		if tokens.Runs > 0 {
			total := tokens.total()
			used = &total
		}
		return price, used
	}

	jobs, jobIndex, names, projects := dashboardJobs(rows)
	attempts := dashboardAttempts(rows)
	for _, attempt := range attempts {
		name, project := dashboardOwner(attempt, jobIndex)
		names[name], projects[project] = true, true
	}
	data.MindOptions = slices.Sorted(maps.Keys(names))
	data.ProjectOptions = slices.Sorted(maps.Keys(projects))
	colors := dashboardColors(data.MindOptions)
	analytics := newDashboardAnalytics(colors, filter.Mind)
	windowed := map[string][]recordJob{}
	for _, job := range jobs {
		if !filter.matches(job.Name, job.Project) {
			continue
		}
		var inRange recordJob
		if day := dayFor(job.Start); day != nil {
			inRange.Start = job.Start
			mind := getMind(job.Name)
			switch job.stimulus() {
			case "prompt":
				mind.Prompt++
			case "word":
				mind.Word++
			case "turns":
				mind.Turns++
			}
			analytics.addWake(job)
		}
		if day := dayFor(job.Finished); day != nil {
			inRange.Finished = job.Finished
			day.addRun(job.recordJob)
			price, tokens := addSpend(job.Finished, day, job.Name)
			analytics.addRun(job, price, tokens)
			if job.Start == nil {
				analytics.addHeat(job.Finished)
			}
		}
		if dayFor(job.Delivered) != nil {
			inRange.Delivered = job.Delivered
		}
		if day := dayFor(job.Review); day != nil {
			inRange.Review = job.Review
			if job.Review.Verdict == "used" {
				day.Used++
			}
			if dashboardSettled(job.Review) {
				analytics.addVerdict(job, day.Day)
			}
		}
		analytics.addLag(job, dayFor)
		if inRange != (recordJob{}) {
			windowed[job.Name] = append(windowed[job.Name], inRange)
		}
	}
	var latest float64
	for i := range rows {
		row := &rows[i]
		latest = max(latest, row.At)
		if row.Interval < 25 || row.Interval > 1000 || dashboardTime(row.At).Local().Format(time.DateOnly) > data.Trend[days-1].Day {
			continue
		}
		name, project := dashboardOwner(row, jobIndex)
		if filter.matches(name, project) {
			analytics.addInterval(name, row)
		}
	}
	for _, attempt := range attempts {
		day := dayFor(attempt)
		name, project := dashboardOwner(attempt, jobIndex)
		if day != nil && filter.matches(name, project) {
			addSpend(attempt, day, name)
		}
	}
	for i := range data.Trend {
		day := &data.Trend[i]
		day.Spend.perUsed(day.Used)
	}

	causes := map[string]int{}
	for name, jobs := range windowed {
		mind := getMind(name)
		counts := countRecord(jobs)
		mind.Declined, mind.Notes, mind.Delivered = counts.declines, counts.notes, counts.delivered
		mind.Used, mind.Ignored, mind.Unclear = counts.used, counts.ignored, counts.unclear
		for _, job := range jobs {
			if job.Review != nil && dashboardSettled(job.Review) {
				mind.Settled++
			}
		}
		mind.UsedRate = dashboardRate(mind.Used, mind.Settled)
		data.Used += mind.Used
		for cause, count := range counts.causes {
			causes[cause] += count
		}
	}
	for _, cause := range []string{"late", "off-topic", "already-known", "no-action", "unseen"} {
		data.Causes = append(data.Causes, dashboardCause{cause, causes[cause]})
	}
	starting := defaultInterval()
	for name, mind := range minds {
		status := statuses[name]
		mind.Interval = values.current(name, starting)
		switch {
		case name == "inventor":
			mind.Status = "protected"
		case status.isRetired():
			mind.Group, mind.Status = 1, "retired"
		case active[name]:
			mind.Status = status.String()
		default:
			mind.Group, mind.Status = 2, "ledger only"
		}
		mind.Spend.perUsed(mind.Used)
		data.Minds = append(data.Minds, *mind)
	}
	slices.SortFunc(data.Minds, func(a, b dashboardMind) int {
		return cmp.Or(cmp.Compare(a.Group, b.Group), compareSpend(b.Spend.PricedUSD, a.Spend.PricedUSD), cmp.Compare(a.Name, b.Name))
	})
	dominant := ""
	for _, model := range slices.Sorted(maps.Keys(models)) {
		if models[model] > models[dominant] {
			dominant = model
		}
	}
	if !rated[dominant] {
		data.MissingRateModel = dominant
	}
	if latest > 0 && latest < 253402300800 { // The JSON timestamp must fit in years 0000–9999.
		at := dashboardTime(latest).Local()
		data.LatestEvent = &at
	}
	data.Spend.perUsed(data.Used)
	data.Utility = dashboardEvidence(rows, filter, dayIndex, jobIndex)
	analytics.finish(&data)
	data.Shadow = a.dashboardShadow()
	return data, nil
}

func compareSpend(a, b *float64) int {
	switch {
	case a == nil && b == nil:
		return 0
	case a == nil:
		return -1
	case b == nil:
		return 1
	default:
		return cmp.Compare(*a, *b)
	}
}

func (day *dashboardDay) addRun(job recordJob) {
	day.Runs++
	switch {
	case job.Finished.Woke != nil && !*job.Finished.Woke:
		day.Declined++
	case !job.Finished.Useful:
		day.Silent++
	case job.Review != nil && job.Review.Verdict == "used":
		day.NoteUsed++
	default:
		day.NoteNotUsed++
	}
}

func dashboardBills(row *ledgerRow, book priceBook, basis string) []pricedCall {
	bills := slices.Clone(row.Calls)
	if len(bills) == 0 && row.Event == "finished" {
		var usage *tokenUsage
		in, cached, out := row.InputTokens, row.CachedTokens, row.OutputTokens
		if in != nil && cached != nil && out != nil && *cached >= 0 && *in >= *cached && *out >= 0 {
			usage = &tokenUsage{Input: *in - *cached, CacheRead: *cached, Output: *out}
		}
		bills = []pricedCall{{Model: row.Model, Usage: usage}}
	}
	at := dashboardTime(row.At)
	for i, bill := range bills {
		if bill.verifiedUSD(basis) {
			continue
		}
		if bill.Usage != nil && bill.Rate != nil && bill.Rate.Basis == basis && bill.USD != nil && money(*bill.USD) {
			continue
		}
		rate := book.rate(bill.Model, at)
		if rate != nil && rate.Basis != basis {
			rate = nil
		}
		bills[i] = priceCall(bill.Model, bill.Usage, rate)
	}
	return bills
}

func dashboardAttempts(rows []ledgerRow) []*ledgerRow {
	var attempts []*ledgerRow
	index := map[[2]string]int{}
	for i := range rows {
		row := &rows[i]
		var family string
		switch row.Event {
		case "utility_attempt_started", "utility_attempt_finished":
			family = "utility"
		case "inventor_call_started", "inventor_call_finished":
			family = "inventor"
		default:
			continue
		}
		key := [2]string{family, row.Attempt}
		if n, ok := index[key]; row.Attempt != "" && ok {
			if row.Event != attempts[n].Event && (row.Event == "utility_attempt_finished" || row.Event == "inventor_call_finished") {
				attempts[n] = row
			}
		} else {
			if row.Attempt != "" {
				index[key] = len(attempts)
			}
			attempts = append(attempts, row)
		}
	}
	return attempts
}

func (a app) dashboardShadow() dashboardShadow {
	s := dashboardShadow{Limit: shadowLogLimit}
	info, err := os.Stat(filepath.Join(a.state, shadowLogFile))
	if err == nil {
		s.Bytes = info.Size()
		s.Percent = 100 * float64(s.Bytes) / float64(s.Limit)
		s.NearCapacity = s.Percent >= 80
	}
	observations, err := a.readPolicyObservations()
	if err != nil {
		s.Error = err.Error()
		return s
	}
	s.Observations = len(observations)
	for _, observation := range observations {
		switch observation.Proposed {
		case actionRun:
			s.Run++
		case actionSkip:
			s.Skip++
		}
	}
	return s
}
