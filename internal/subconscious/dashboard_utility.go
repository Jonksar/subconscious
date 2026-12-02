package subconscious

import (
	"maps"
	"slices"
	"time"
)

type dashboardUtility struct {
	Eligible         int                      `json:"eligible"`
	Paired           int                      `json:"paired"`
	Estimated        int                      `json:"estimated"`
	UnknownQuality   int                      `json:"unknown_quality"`
	UnknownEconomics int                      `json:"unknown_economics"`
	Scored           int                      `json:"scored"`
	NetUSD           *float64                 `json:"net_usd"`
	Per100USD        *float64                 `json:"per_100_usd"`
	KnownNetUSD      float64                  `json:"known_net_usd"`
	Versions         []dashboardVersion       `json:"versions"`
	Inventor         dashboardInventor        `json:"inventor"`
	Waterfall        []dashboardWaterfallStep `json:"waterfall"`
}

type dashboardVersion struct {
	Name        string   `json:"name"`
	ID          string   `json:"id"`
	Scored      int      `json:"scored"`
	Eligible    int      `json:"eligible"`
	NetUSD      *float64 `json:"net_usd"`
	KnownNetUSD float64  `json:"known_net_usd"`
}

type dashboardInventor struct {
	Protected     bool     `json:"protected"`
	Children      int      `json:"children"`
	OwnUSD        float64  `json:"own_usd"`
	UnpricedCalls int      `json:"unpriced_calls"`
	NetUSD        *float64 `json:"net_usd"`
	KnownNetUSD   float64  `json:"known_net_usd"`
}

type dashboardWaterfallStep struct {
	Name  string  `json:"name"`
	Value float64 `json:"value"`
	From  float64 `json:"from"`
	To    float64 `json:"to"`
}

func dashboardEvidence(rows []ledgerRow, filter dashboardFilter, dayIndex map[string]*dashboardDay, jobs map[string]dashboardJob) dashboardUtility {
	index := indexEvidence(rows)
	dayFor := func(at time.Time) *dashboardDay {
		return dayIndex[at.Local().Format(time.DateOnly)]
	}
	versionMatches := func(id string, ids []string) bool {
		if filter.Mind != "" && filter.Mind != agentName(index.versions[id].Agent) {
			return false
		}
		if filter.Project == "" {
			return true
		}
		if len(ids) == 0 {
			return filter.Project == "unknown"
		}
		for _, job := range ids {
			if entry, ok := jobs[job]; ok && entry.Project == filter.Project {
				return true
			}
		}
		return false
	}
	// Retain the full ledger for link validation and frozen linked-job cost coverage.
	report := measureUtilityScope(rows, filter.Basis, utilityScope{
		decision: func(e decisionEvidence) bool {
			return dayFor(e.ResolvedAt) != nil && versionMatches(e.Version, e.Jobs)
		},
		spend: func(row ledgerRow) bool {
			name, project := dashboardOwner(&row, jobs)
			return dayFor(dashboardTime(row.At)) != nil && filter.matches(name, project)
		},
		contribution: func(at, value float64) {
			if day := dayFor(dashboardTime(at)); day != nil {
				if day.NetUSD == nil {
					day.NetUSD = new(float64)
				}
				*day.NetUSD += value
			}
		},
	})
	p := report.Population
	u := dashboardUtility{
		Eligible: p.Eligible, Paired: p.Paired, Estimated: p.Estimated, UnknownQuality: p.UnknownQuality,
		UnknownEconomics: p.UnknownEvidence, KnownNetUSD: p.KnownNet, Versions: []dashboardVersion{},
		Waterfall: []dashboardWaterfallStep{},
		Inventor: dashboardInventor{Protected: true, OwnUSD: report.Inventor.OwnCost,
			UnpricedCalls: report.Inventor.UnknownOwnCalls, NetUSD: report.Inventor.Net, KnownNetUSD: report.Inventor.KnownNet},
	}
	scored := map[string]int{}
	for _, decision := range report.Decisions {
		if decision.Net != nil {
			scored[decision.Version]++
			u.Scored++
		}
	}
	if u.Scored > 0 {
		if u.Scored == u.Paired+u.Estimated {
			u.NetUSD, u.Per100USD = p.Net, p.Per100
		}
		var running float64
		add := func(name string, value float64) {
			u.Waterfall = append(u.Waterfall, dashboardWaterfallStep{name, value, running, running + value})
			running += value
		}
		add("avoided research", p.EstimatedResearch)
		add("avoided rework", p.EstimatedRework)
		add("extra verification", -p.EstimatedVerification)
		add("extra harm", -p.EstimatedHarm)
		if p.Paired > 0 {
			add("paired comparison delta", p.PairedDifference)
		}
		add("background spend", -(p.PricedUSD - p.IncludedUSD))
		u.Waterfall = append(u.Waterfall, dashboardWaterfallStep{"net", p.KnownNet, 0, p.KnownNet})
	}
	jobsByVersion := map[string][]string{}
	if filter.Project != "" {
		for id, job := range index.jobs {
			if job.Version != nil {
				jobsByVersion[job.Version.ID] = append(jobsByVersion[job.Version.ID], id)
			}
		}
	}
	children := map[string]bool{}
	for _, row := range rows {
		if row.Event != "inventor_published" || row.Version == nil || row.Version.Child == "" || row.Version.Run == "" {
			continue
		}
		if versionMatches(row.Version.ID, jobsByVersion[row.Version.ID]) {
			children[row.Version.Child] = true
		}
	}
	u.Inventor.Children = len(children)
	for _, id := range slices.Sorted(maps.Keys(scored)) {
		v := report.Versions[id]
		net := v.Net
		if scored[id] != v.Paired+v.Estimated {
			net = nil
		}
		u.Versions = append(u.Versions, dashboardVersion{v.Version.Agent, id, scored[id], v.Eligible, net, v.KnownNet})
	}
	return u
}
