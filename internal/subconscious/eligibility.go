package subconscious

import "fmt"

// What the hook knows of the experiment in one context: whether its cluster is
// assigning, whether it is a holdout, and which rules have drawn arms there. It
// reads only state files and publishes rule_eligible rows with the cluster file.

type contextAssignment struct {
	exp     experiment
	store   *fileClusters
	session string
	cluster string  // the context's cluster, assigning or not
	c       cluster // the cluster, when it is assigning
	live    bool    // the cluster takes part in the experiment now
	task    string  // the step's task, when admitted and inside the admission period
	rows    []map[string]any
}

func (a app) contextAssignment(exp experiment, session string, cwd *string, now float64) *contextAssignment {
	r := &contextAssignment{exp: exp, store: a.clusterFiles(), session: session}
	ctx := r.store.context(session)
	r.cluster = ctx.Cluster
	if !exp.Learning || ctx.Cluster == "" {
		return r
	}
	c, ok := r.store.cluster(ctx.Cluster)
	if !ok {
		if r.store.err == nil {
			r.store.err = fmt.Errorf("assignment cluster %q is missing", ctx.Cluster)
		}
		return r
	}
	if !exp.assigning(c, ctx) {
		return r
	}
	r.c, r.live = c, true
	if cwd == nil || *cwd == "" || now >= c.AdmissionEnds {
		return r
	}
	id := a.effectiveTask(r.store, session, *cwd, now).id()
	for _, t := range c.Tasks {
		if t.Task == id && (t.Group == "open" || t.Group == "started") {
			r.task = id
		}
	}
	return r
}

// holdout reports a holdout cluster: nothing is evaluated, started or delivered.
func (r *contextAssignment) holdout() bool { return r.live && r.c.Holdout }

// stimulus records that rule (agent, stimulus) saw its stimulus at now. The
// first time in an assigning cluster, on an admitted task inside the admission
// period, the rule becomes eligible and draws its arm.
func (r *contextAssignment) stimulus(agent, stimulus string, now float64) {
	if !r.live || r.c.Holdout || r.task == "" {
		return
	}
	if _, drawn := r.c.Arms[ruleKey(agent, stimulus)]; drawn {
		return
	}
	p := r.exp.Settings.WithholdP
	withheld, u := assign(r.exp.seed(), r.c.ID, agent+"\x00"+stimulus, p)
	r.c.eligible(agent, stimulus, ruleArm{Withheld: withheld, EligibleAt: now, Period: r.exp.Period, WithholdP: p, Draw: u},
		r.exp.clusterSettings().Horizon)
	r.store.putCluster(r.c)
	cohort := []string{r.task}
	for _, t := range r.c.Tasks {
		if t.Task != r.task && t.Group != "late" && !r.store.task(t.Task).Accepted {
			cohort = append(cohort, t.Task)
		}
	}
	r.rows = append(r.rows, map[string]any{"event": "rule_eligible", "cluster": r.c.ID, "agent": agent, "stimulus": stimulus,
		"task": r.task, "period": r.exp.Period, "arm": withheld, "withhold_p": p, "draw": u, "level": "full", "watched": true,
		"cohort": cohort, "at": now})
}

// job is the cluster a job runs in and its rule's arm there, nil when the rule drew none.
func (r *contextAssignment) job(agent, stimulus string) (string, *bool) {
	if !r.live {
		return r.cluster, nil
	}
	if arm, drawn := r.c.Arms[ruleKey(agent, stimulus)]; drawn {
		withheld := arm.Withheld
		return r.c.ID, &withheld
	}
	return r.c.ID, nil
}

func (r *contextAssignment) publish() error {
	if len(r.rows) == 0 {
		return nil
	}
	return r.store.publish(r.rows, r.session)
}

// withheldNote reports a note to keep from the main agent: its rule is in the
// withheld arm of a cluster that is still assigning, in a measured context.
func (a app) withheldNote(exp experiment, session string, note noteRecord) bool {
	if note.Arm == nil || !*note.Arm || !exp.Learning {
		return false
	}
	var ctx contextState
	if readJSON(a.contextPath(session), &ctx) == nil && ctx.Unmeasured != "" {
		return false
	}
	var c cluster
	if readJSON(a.clusterPath(note.Cluster), &c) != nil {
		return true // intention to treat: an unreadable cluster keeps its arm
	}
	return c.Measured && c.Started >= exp.Switched
}
