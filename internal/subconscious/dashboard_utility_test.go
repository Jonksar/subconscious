package subconscious

import (
	"testing"
	"time"
)

func TestDashboardUtilityFiltersKeepLinkedEvidenceAndDailyAccounting(t *testing.T) {
	day := time.Date(2026, 12, 1, 12, 0, 0, 0, time.Local)
	child := agentVersion{Agent: "child", ID: "version-child", Child: "child", Run: "inventor-run"}
	incumbent := agentVersion{Agent: "incumbent", ID: "version-incumbent"}
	bill := func(amount float64) []pricedCall {
		return []pricedCall{{USD: &amount, Rate: &priceRate{Basis: "api"}}}
	}
	paired := fixtureEvidence(child.ID, "paired-dashboard")
	paired.ResolvedAt = day.AddDate(0, 0, 1)
	paired.Jobs, paired.IncludedJobs = []string{"candidate", "older-candidate"}, []string{"incumbent"}
	estimated := fixtureEvidence(child.ID, "estimated-dashboard")
	estimated.ResolvedAt = paired.ResolvedAt
	estimated.Paired = nil
	estimated.Estimated = &avoidedCosts{usdPtr(.4), usdPtr(.1), usdPtr(.1), usdPtr(.1)}
	duplicate := paired
	duplicate.Decision, duplicate.Control = "duplicate-dashboard", "duplicate-control"
	rows := []ledgerRow{
		{Event: "inventor_published", At: float64(day.Unix()), Cohort: "cache", Version: &child},
		{Event: "started", At: float64(day.Unix()), Job: "candidate", Session: paired.Session, Version: &child, Agent: child.Agent, Cwd: "/src/one"},
		{Event: "finished", At: float64(day.Unix()), Job: "candidate", Calls: bill(.1)},
		{Event: "started", At: float64(day.AddDate(0, 0, -1).Unix()), Job: "older-candidate", Session: paired.Session, Version: &child, Agent: child.Agent, Cwd: "/src/two"},
		{Event: "finished", At: float64(day.AddDate(0, 0, -1).Unix()), Job: "older-candidate", Calls: bill(.05)},
		{Event: "started", At: float64(day.Unix()), Job: "incumbent", Session: paired.Session, Version: &incumbent, Agent: incumbent.Agent, Cwd: "/src/one"},
		{Event: "finished", At: float64(day.Unix()), Job: "incumbent", Calls: bill(.2)},
		{Event: "inventor_call_started", At: float64(day.Unix()), Attempt: "writing"},
		{Event: "inventor_call_finished", At: float64(day.Unix()), Attempt: "writing", Calls: bill(.025)},
		{Event: "utility_decision", At: float64(paired.ResolvedAt.Unix()), Decision: &paired},
		{Event: "utility_decision", At: float64(paired.ResolvedAt.Unix()), Decision: &duplicate},
		{Event: "utility_decision", At: float64(estimated.ResolvedAt.Unix()), Decision: &estimated},
	}
	jobs := map[string]dashboardJob{}
	for _, job := range ledgerJobs(rows) {
		jobs[job.first().Job] = dashboardJob{recordJob: job, Name: job.agent(), Project: dashboardProjectName(job.first().Cwd)}
	}
	for _, tc := range []struct {
		name, mind, project string
		eligible            int
		net, first, second  float64
	}{
		{"all", "", "", 2, .675, -.125, .8},
		{"agent", "child", "", 2, .7, -.1, .8},
		{"project", "", dashboardProjectName("/src/one"), 1, .4, -.1, .5},
		{"unknown-project", "", dashboardProjectName(""), 1, .275, -.025, .3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			days := map[string]*dashboardDay{}
			for i := range 3 {
				key := day.AddDate(0, 0, i).Format(time.DateOnly)
				days[key] = &dashboardDay{Day: key}
			}
			u := dashboardEvidence(rows, dashboardFilter{Basis: "api", Days: 3, Mind: tc.mind, Project: tc.project}, days, jobs)
			if u.Eligible != tc.eligible || u.Scored != tc.eligible || u.NetUSD == nil || !near(*u.NetUSD, tc.net) {
				t.Fatalf("utility = %+v, want %d eligible and net %g", u, tc.eligible, tc.net)
			}
			for i, want := range []float64{tc.first, tc.second} {
				got := days[day.AddDate(0, 0, i).Format(time.DateOnly)].NetUSD
				if got == nil || !near(*got, want) {
					t.Fatalf("day %d net = %v, want %g", i, got, want)
				}
			}
			if days[day.AddDate(0, 0, 2).Format(time.DateOnly)].NetUSD != nil {
				t.Fatal("day without evidence acquired a net")
			}
			if len(u.Waterfall) == 0 || !near(u.Waterfall[len(u.Waterfall)-1].Value, tc.net) {
				t.Fatalf("waterfall = %+v", u.Waterfall)
			}
			if tc.name == "all" {
				want := []float64{.4, .1, -.1, -.1, .5, -.125, .675}
				if len(u.Waterfall) != len(want) {
					t.Fatalf("waterfall = %+v", u.Waterfall)
				}
				var end float64
				for i, value := range want {
					step := u.Waterfall[i]
					if !near(step.Value, value) || (i < len(want)-1 && (!near(step.From, end) || !near(step.To, end+value))) {
						t.Fatalf("step %d = %+v", i, step)
					}
					end = step.To
				}
			}
		})
	}
}
