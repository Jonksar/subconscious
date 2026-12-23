# Goal

subconscious runs small background researchers, [[#Sub-mind|sub-minds]], beside a coding agent, the
[[#Main Agent|main agent]]. While the main agent works, a sub-mind can look something up and hand it
a short sourced [[#Note|note]]. The goal is to lower the main agent's total token cost of finishing
its work by more than the sub-minds cost. The system learns from its own logs which research pays
off and does more of it.

This is the target design. Current behaviour, measured numbers, implementation notes and work items
live in the companion status document.

## Priority

First comes an estimate of [[#Utility|utility]] that can be trusted. Every learning decision rests
on it: how often a rule wakes, retirement, variants, new stimuli. Work that makes the estimate
trustworthy precedes work that acts on it. The rest waits in [[#Follow-up Tasks]].

- **First stage.** The first trusted estimate needs only clusters, the holdout, the two arms with
  every rule at full wake share, the cost boundary, the model and the checks.
- **Later stages.** Wake-share levels, variants, the underpowered regime and probes build on that.
  The sections below mark them "later stage".

## Principles

- **Domain-neutral.** Nothing assumes what the main agent works on. The host supplies tasks,
  contexts and acceptance through a small contract, described in [[#Task]].
- **Logs only.** subconscious measures everything from what was logged as it happened: the
  [[#Ledger|ledger]], the main agent's transcripts, the host's events. It never reruns the main
  agent to compare. It keeps logs until every outcome they feed has settled.
- **Unknown stays unknown.** A cost or outcome that can't be established is unknown, never zero.
  Unknowns block decisions, and only a stated, guarded assumption can fill them in. See
  [[#Missing Data]].
- **Deterministic and reproducible.** Estimates come from deterministic code where possible.
  Sampling records seeds and inputs, so the same logs give the same numbers. subconscious uses a
  model only where no rule can decide. It records the model's output and reuses it on reruns.
- **Information, not instructions.** A note states facts. The main agent has the fuller context and
  decides what they mean.
- **Minimal machinery.** A mechanism stays only while it earns its cost, measured like everything
  else.

## Concepts

### Main Agent

The agent the user works with, including subagents it delegates to. It never waits for research.
subconscious prices its token spend at the verified rates of the model each step ran on. Agents
started separately are out of scope, even on the same task. On a coding host, examples are automated
reviewers and CI fixers.

### Task

One coherent piece of the main agent's work. The host supplies the following, logged as they happen:

| Supplied | Meaning |
|---|---|
| Start | When the task begins |
| Membership | Which main-agent steps belong to the task, across contexts, subagents and days, fix-up work included. The host's contract fixes it, and it is not inferred afterwards |
| Contexts | Which context each step ran in, and when a context starts or resets. A context is one continuous main-agent conversation |
| Acceptance | The host's own signal that the work was accepted: a merged change on a coding host, whatever counts as done on another. A context task inherits acceptance from branch tasks sighted in the same session during the outcome window. It is accepted if any was accepted within that window. In an untruncated window it is not accepted if every sighted branch is fully reported and none was accepted, including when none was sighted; otherwise it is missing |
| Workspace | The shared environment a task works in, through which clusters can affect each other outside their contexts. It follows the shared information channels, not a fixed unit. On a coding host it is usually the repository. Repositories sharing persistent memory form one workspace, and a task spanning workspaces joins them into one |
| Features | What the host knows about a task before research could affect it. The model uses them as covariates and works without them |

A task is **open** from its start until accepted. Fix-up work after acceptance counts in its outcome
but doesn't reopen it. A cluster's cost is what its contexts spent in the window, so it needs no
step assigned to a task. The host's task events say which tasks exist and when each started; a
step's own label is weaker evidence. If the start event identifies a recorded triggering step for
that task, its timestamp marks the start. A step that names a task with no start event, or predates
that start, is assigned to no task. Such a step in the window leaves only the cohort's cost and the
count of later tasks unknown. Work before a context's first contract row is outside every window.

### Cluster

The unit of randomisation. A cluster is the tasks that share a context, since a fact delivered in
one can help the others. Per-task randomisation would leak delivered notes into tasks counted as
withheld.

- **Segments.** A context splits into **segments** at each reset. At segment start, the segment
  joins the one existing cluster whose tasks continue into it, or starts a new cluster with its
  first task step. If tasks of two clusters continue into it, they **collide** and it belongs to
  none. [[#Assignment]] covers collisions.
- **Admission.** A cluster's **admitted tasks** come in two groups. The first is the tasks open when
  it starts, including tasks continuing in from a closed cluster. This group is fixed before
  anything runs. The second is the tasks that start in its segments within a maximum admission
  period from the cluster's start. Later tasks run under its assignments and count in its cost
  outcomes, but join no cohort and can't make a rule eligible. A task stays in its cluster while any
  outcome it belongs to is measured, so no measured task changes sides.
- **Closing.** Once admission is over and all outcomes are complete, the cluster **closes**. The
  next segment in its contexts starts a new cluster, which continuing tasks join.
- **Unmeasured work.** In a context that never resets, work after the last outcome window is
  unmeasured. Until a reset it runs as if learning were off, as [[#Switch]] describes. Nothing is
  withheld or held out where nothing is measured. The cluster-size check reports this spend per arm.
  When the ledger records assignments, a replayed cluster needs its own assignment record to count.
  Without one, its spend remains in the totals as unmeasured work. Settlement writes no outcome for
  it, and readers ignore earlier outcomes for it, regardless of when the cluster began.
  This rule leaves ledgers with no recorded cluster assignments unchanged.
- **Leakage.** Memory, shared files and summaries are channels outside the context, and they still
  leak. See [[#System]].

### Sub-mind

A background researcher. It consists of instructions for what to look for, the stimuli it listens to
and a note template. Research has no side effects the main agent can observe: no shared files,
caches or memory. Its only output is the note, so a withheld note leaks nothing.

### Stimulus

A signal in the main agent's work that research may pay off now. Examples are a user prompt, a term
appearing in the work and elapsed steps. Stimulus kinds are an implementation choice under constant
scrutiny. A kind stays only while its [[#Rule|rules]] earn their utility, and a new kind replaces an
old one when it does better under the same experiment.

### Rule

One sub-mind under one stimulus. It is the unit that is assigned, valued and learned about, so the
learning policy can turn down a stimulus that doesn't pay without silencing the sub-mind.

- **Eligible.** A rule becomes eligible in a cluster at the step where its stimulus first occurs
  there, if that step belongs to an admitted task and falls in the admission period. The step counts
  even if evaluating the stimulus finishes later. Other stimuli don't count, so a cluster lives at
  most its admission period plus the horizon $H$. $H$ is the fixed outcome window defined in
  [[#Outcome]].
- **Wakes, writes.** It wakes when a stimulus starts research and writes a note when research finds
  something.
- **Cohort.** The cluster's admitted tasks open when the rule becomes eligible, the triggering task
  included.

### Note

A sourced fact relevant to the main agent's current work. It holds a claim and its sources, in the
sub-mind's template. It may point out a contradiction between the fact and an assumption, statement
or plan in the main agent's own work, quoting both sides. It still leaves the conclusion to the main
agent. The main agent reads and pays for every token, so the template is under the same scrutiny as
everything else and can differ per sub-mind.

### Binding

When several notes are due together, a binder may fold duplicates and flag contradictions between
them. Claims stay as written. The rules whose notes it handled carry its cost.

### Hook

Where the host lets subconscious see the main agent's work: a prompt, a step. Hooks start research,
deliver notes and start settlement. They never wait for either and never call a model. A stimulus
that needs a model is evaluated outside the hook.

### Judge

A model that reads what the main agent did after a delivered note and records a **verdict**:

- **used**, with a transcript quote showing the use;
- **misled**, when the note sent the main agent the wrong way;
- **ignored**, with a cause.

It also flags notes that instruct rather than inform. Verdicts explain the numbers and feed the
rewriting of sub-minds. They are not part of the [[#Rule Effect|rule effect]], and judging is a cost
of learning, not of delivering.

### Ledger

The append-only log of every event: evaluations, wakes, runs, notes, assignments, deliveries,
verdicts, task, context and cluster events, retirements. All learning comes from it, the transcripts
and the host's events.

## The Experiment

One session can't show a note's value, because a missing fact may cost nothing now and a day of
rework later. So a randomised experiment that runs all the time measures value.

### Assignment

**Holdout.** A starting cluster becomes a holdout with a probability $h$ fixed for the period. It
starts at 0.10; `subconscious experiment holdout` changes it for a new period. subconscious
watches and researches nothing there. Holdouts measure the whole system and take no part in rule
comparisons.

**Arms.** In every other cluster, a rule draws an **arm** the moment it becomes eligible. In the
**delivered** arm its notes reach the main agent. In the **withheld** arm the rule writes its notes,
but they are never shown and never bound into deliveries. The arm holds for the rest of the cluster
and covers every note the rule writes there, including notes that expire before delivery. This is
intention to treat. Each rule draws its arm independently of other rules.

**Wake-share levels (later stage).** With its arm, and also independently of other rules, a rule
draws a **wake-share level** for the rest of the cluster. The level is the fraction of its stimuli
that start research, and an independent recorded draw decides each stimulus. The small set of levels
always includes **full**, where every stimulus wakes the rule. The first stage has only full. Not
running at all isn't a level. It saves nothing by construction, so it needs no clusters and is the
zero that [[#Calls]] compares every level with. Randomising keeps evidence current at every level,
so a rule never moves to a share nobody has measured.

**Settings.** The [[#Learning Policy|learning policy]] sets the draw probabilities per rule, for the
withheld arm and for each level. It sets them from earlier settled evidence, never from the cluster
itself. They change only at the start of an **assignment period**, defined in
[[#Evidence and Change]]. Each draw uses the period in force when it was made, and records that
period and its probabilities.

**Sub-mind assignments (later stage).** Two comparisons run per sub-mind instead of per rule. Their
**sub-mind cohort** is the cluster's admitted tasks open when a stimulus of any compared sub-mind
first occurs there. At that moment the whole sub-mind draws one arm. Its rules share it, run at full
wake share, and make no draws of their own in that cluster.

- **Variants.** A [[#Variant|variant]] and its parent are near-perfect substitutes, so they never
  run in the same cluster. subconscious watches both. At the first stimulus of either, the cluster
  is also assigned to one of them with equal probability. Only that one runs there, even if its own
  stimuli never occur. This too is intention to treat. Each one's sub-mind utility comes from its
  own arms. The contrast of the two delivered arms, over the same cohort definition and net of each
  one's operating cost, decides between them. Watching the other candidate is a learning cost.
- **Underpowered regime.** A sub-mind whose rules are too sparse to pass the Power check in
  [[#Trusting the Estimate]] one by one is assigned as a whole. This evidence decides only keep or
  retire for the whole sub-mind, and it is kept apart from rule-level evidence. The sub-mind stays
  in the regime while its rules stay sparse and leaves as a whole. At a period start, once its
  rules' rates of eligible clusters would reach power one by one within a set number of periods, all
  return to rule-level assignment in new clusters. If even the sub-mind never reaches power, only
  the system question is decided. That question is whether subconscious runs at all, and the system
  saving $N$ from [[#System]] decides it.

A sub-mind's outcome, cost and acceptance are defined like a rule's, over its cohort and clusters.
See [[#Cost Boundary]].

**Shared checkouts.** A task belongs to a context that takes it up. On a coding host a branch
checked out in a repository's main working tree shows in every context that runs a step there,
whoever switched to it, so seeing it is no evidence of taking it up. While another context's open
cluster owns that branch, a step there counts as the context's own work and no clusters meet. A
linked worktree has its branch to itself. A context with no cluster of its own that steps into one
takes the task up and joins its cluster. A context that already has a cluster is **visiting**, as an
orchestrator does to review another context's work: its step counts as its own work too. Closing
both clusters over a visit would cut two observations short for a step that changes neither. The
price is that a context which really takes over another cluster's task is not detected: that task's
acceptance stays with the cluster that owns it.

**Collisions.** When tasks of two clusters meet in one segment, every open outcome in both is
**truncated** at once, whatever the assignments. [[#Missing Data]] defines truncation. Truncating
only where assignments differ would hit the rarer arm more often by construction. Delivery can still
change when collisions happen, and the missing-data guards check for that. Both clusters close.
Neither admits tasks or gains eligible rules afterwards. The collided segment is unmeasured and runs
as if learning were off, as in [[#Switch]]. The next segment in those contexts starts a new cluster.
Otherwise a rule delivered in one cluster could become eligible, and draw withheld, in a context
that already holds its notes.

### Outcome

Cost is measured over the whole cluster, so savings and costs cover the same work. Acceptance is
measured over tasks fixed before anything could affect it. An outcome is complete when its window
ends.

| Outcome | Population | Measured over | Window |
|---|---|---|---|
| Rule cost $Y_{r}$ | Non-holdout clusters where rule $r$ became eligible | All steps in the cluster's contexts | $H$ from $r$'s eligibility |
| Rule acceptance $A_{r}$ | Same | $r$'s cohort | Same |
| System cost, $Y$ | All clusters | All steps in the cluster's contexts | $H$ from the cluster's start |
| System acceptance, $A$ | All clusters | The system cohort: tasks open when the cluster started, meaning the task that opened it and any that continued in | Same |

- **Cost outcome.** The main agent's total token cost in the cluster's contexts in the window,
  reading notes and fix-up work after acceptance included. Tasks that start later in the
  window count too, since a note can save work on them. The rule's spend on them is charged as well.
- **Acceptance outcome.** The share of its tasks accepted in the window. Host events that cover the
  whole window and show no acceptance mean not accepted. Incomplete reporting means missing. On a
  coding host, a pull request reports on a task when it comes from the task's branch and contains
  the commit first seen there, matched by hash or, once a rebase or an amend has rewritten it, by
  its author and author time.
- **Horizon** $H$. Set from the observed time to acceptance so that nearly all tasks are accepted
  within it. Changing $H$ changes every outcome definition, so it starts a new evidence series, like
  a change of wake policy.

**Outcome guards.** Delivery can change how much later work starts within the cost window, so a
lower total might reflect less work. Three guards prevent that, for a rule over its cohort and for
the system over its cohort:

- **Acceptance.** Its tasks are fixed before the rule's first note, or for the system before
  anything runs. A cluster starts with the first step of a task in a new segment, and its holdout
  status is drawn then. Doing less of the intended work, or abandoning the triggering task, then
  shows as lower acceptance, not as a saving. The pass rule is the acceptance guard below.
- **Later work.** Delivery must be shown not to lower the number of tasks started in the window
  after the cohort was fixed. Only fewer later tasks in the delivered arm fails it. This is a
  one-sided equivalence test (non-inferiority) within its margin.
- **Cohort agreement.** With high posterior probability, the cost contrast over the fixed cohort
  alone has the same sign as the whole-cluster contrast, or lies within a margin of it.

If later work or cohort agreement fails, or isn't yet shown, the estimate is unknown.

**Guard form.** Every guard in this design that requires two arms not to differ is an equivalence
test. The posterior probability that the difference lies within a margin fixed in advance must be
high. So a guard never passes for lack of evidence.

**Acceptance guard.** A rule's acceptance is:

- **passed** when it has a minimum number of its own cohorts and, under a sceptical prior, the
  posterior probability that delivery lowers acceptance by no more than a set margin is high. Only
  then do its savings count. The sceptical prior assumes harm until the rule's own evidence shows
  otherwise;
- **shown harmful** when it has the same minimum and, under the neutral prior, the posterior
  probability that delivery lowers acceptance by more than the margin is high. The rule is retired
  whatever its cost;
- **not yet shown** otherwise. This blocks a keep call and nothing else.

The system's saving has the same guard, on holdout against non-holdout clusters.

**Known limits.**

- More later work in the delivered arm reads as cost and understates the saving, as when a helpful
  note lets the next task start sooner.
- Later work deferred beyond the horizon reads as fewer later tasks and fails the later-work guard.
- A note that makes a follow-up task unnecessary also reads as less later work and leaves the
  estimate unknown. This limit is conservative.
- Whether later tasks were the ones the user intended isn't measured. This limit is conservative.
- Cost isn't normalised by work done, so more work on the same tasks after delivery reads as cost.

### Cost Boundary

Main-agent spend, reading notes included, is inside every outcome. Sub-mind spend is outside:

- **Operating cost** $C_{r}$ of a rule, per eligible cluster and wake-share level:
  - after eligibility: all the rule's stimulus evaluation, research and binding in the cluster
    within its window, whichever task triggered it, as incurred in the delivered arm at that level,
    which is how the rule runs in normal operation. This covers the same work as the cost outcome;
  - before eligibility, and in clusters where it never became eligible: its stimulus evaluation
    spend, spread over its eligible clusters, so a rarely firing stimulus that is expensive to watch
    carries its full cost. This part is the same at every level.
- **Learning cost**: judging, writing variants, and the rule's spend after eligibility in
  withheld-arm clusters.

A sub-mind's operating cost follows the same boundary over its sub-mind cohort: all its spend in the
cluster within the window, plus its watching before the cohort is fixed and in clusters where it
never is, spread over its clusters.

Each dollar is counted once. Attention, the main agent reading a note, is inside the outcome, so it
isn't subtracted again. Any unknown operating cost makes the rule's utility unknown.

### Missing Data

Incomplete outcomes stay in the model, each kind under one stated assumption.

- **Truncated.** A truncated outcome is one cut short by a collision or the switch. It is censored,
  meaning its cost is at least what was observed. An outcome cut short before any cost was observed
  says only that its cost is at least 0, which is true of every cost, so it adds nothing to the fit;
  it does not count toward cost power or spend support. It has no cost from which to complete its
  spend, so under uninformative censoring the spend rate and watching mean use the other rows.
  It still counts in the censored share and all other tallies, and its acceptance is unchanged.
  A complete outcome with cost 0 leaves its cost comparison unsupported, unless it is unanswered.
  Dropping an informative truncated outcome would select against long, expensive
  windows, where much of the value lives. The sub-mind spend charged against it is the rule's
  operating cost, or the cluster's system spend. That spend is censored at the same moment and
  modelled with it, so the model reconstructs both savings and spend for the original assignment
  under one assumption. Spend after truncation, under the stricter assignment, is learning cost. The
  assumption is uninformative censoring: within an arm, given the cost so far and the features known
  before eligibility, a truncated window would have gone on like an untruncated one.
- **Missing.** A cost outcome is missing if a step in its window can't be priced or its transcript
  data is incomplete. One missing only for want of a price is settled again, in either arm, once every
  step in its window has a price, if the step its reason names is still in the transcripts. A lost
  subagent file that held only other steps is not detected, and the cost then settles too low. Missing task assignments affect only the figures defined in [[#Task]].
  Assumption: within an arm, given the features known before eligibility, a missing outcome is
  distributed like a complete one. The data can't check this, and cost has no natural upper bound,
  so worst-case bounds can't replace it.
- **Unanswered.** A complete outcome with cost 0 is unanswered if the transcripts were read without a
  gap from its cluster's start to the outcome's end and no model answered a call in that time. This
  happens in a provider outage, when the host logs only its own error messages. No work was done for
  a note to change, so it is not an outcome of the experiment. The rule, the same in both arms, leaves
  it out of the cost and acceptance estimates. One answered call keeps it, whatever the call cost. A
  missing or unreadable transcript is missing, never unanswered. The rule looks at what happened after
  assignment, so it assumes the arm doesn't change whether the provider answers. Sub-minds can share
  the main agent's quota, so the arm balance guard tests that assumption. Sub-mind spend on an
  unanswered outcome is left out of the estimates with it, so they describe answered work only; the
  guard reports that spend and how often it is unknown. The assignment audit, the ledger's spend
  totals and the comparisons by original assignment, which allow zero cost, keep every cluster.
  This rule was fixed on 2026-12-22, before any estimate was computed under it.

An arm mean then rests partly on a fitted tail and an unchecked assumption, so guards apply. If any
fails, the estimate is unknown.

- **Share.** The censored share, per rule and for the system, is below a cap, and the missing share
  is below a threshold.
- **Arm balance.** The truncation rate, the cost observed at truncation, the missing share and the
  unanswered share don't differ between arms. The report gives the unanswered count per arm for
  each scope with an answered outcome. Among missing outcomes, features known before eligibility are
  balanced between arms.
- **Sensitivity.** The sensitivity analysis shifts the missing and censored outcomes' cost by a
  different amount in each arm, which also covers missing tasks whose effect differs from observed
  ones. The decision stands only if the smallest shift that changes it exceeds a margin fixed in
  advance. The margin is a share of mean cluster cost.

Acceptance is handled the same way. In a truncated window a task accepted before truncation counts
as accepted. One still unaccepted has missing acceptance, as does one with incomplete reporting. The
missing share is capped and must not differ between arms. The sensitivity analysis shifts those
tasks' acceptance probability by a different amount in each arm, and the acceptance guard passes
only if no shift within its margin moves it to failure. Acceptance observed after truncation is
never used, since the exposure has changed.

### Inference

One Bayesian hierarchical model of cluster outcomes carries all uncertainty. It replaces separate
machinery for intervals, shrinkage and multiple comparisons.

| Aspect | Choice |
|---|---|
| Unit | The cluster is the unit of observation. The model never treats tasks within a cluster as independent, and the outcomes one cluster gives to many rules share a cluster term, so pooling across rules doesn't count them twice. Calibration keeps this structure |
| Between clusters | The model assumes clusters in different workspaces are independent. Clusters in the same workspace and period share a term, so dependence there widens the posterior instead of counting as extra evidence. Workspaces also connect periods, so calibration resamples whole workspaces across periods and the workspace dependence check covers cross-period correlation |
| Hierarchy | Rules are nested in sub-minds, sub-minds in the population, so rules with little evidence borrow strength from their parents |
| Tails | Cluster cost is right-skewed with a long tail, where much of a note's value lives. The likelihood is a skewed, heavy-tailed family. Each arm's mean cost comes from the fitted distribution, so the estimate is a difference in means, not medians. Calibration injects effects into the tail as well as shifts |
| Levels (later stage) | The model fits a rule's utility jointly across its wake-share levels, smoothly in the level, so choosing the best level doesn't just pick the luckiest estimate. The calibration replay includes that choice |
| Covariates | Only features the host supplies before a rule's eligibility |
| Costs | The posterior carries pricing uncertainty |
| Priors | Weakly informative and centred on no effect, so a rule with little evidence is called neither way. Calibration confirms the priors don't drive decisions. [[#Outcome]] sets the acceptance guard's priors |

Every decision is a posterior probability crossing a threshold. The thresholds are set so that the
decision rule, replayed as it actually runs, keeps wrong calls rare. See [[#Trusting the Estimate]].

### Evidence and Change

Everything that changes the experiment changes at the start of an **assignment period**: withholding
and wake-share probabilities, calls, retirements, new variants, regime changes, new rules and
stimuli. Within a period, settings are fixed. New calls, retirements, variants, regimes, rules and
stimuli apply only to new clusters. Open clusters keep assignments already drawn; later draws use
the period then in force. The one exception is the [[#Switch]], which truncates open outcomes.

- **What an estimate describes.** A rule's effect depends on how the other rules run, and the mix
  changes every period. So each rule's effect has its own value per period, drawn around its
  long-run effect. Comparisons are made within periods with a time effect, so drift in cost or task
  mix isn't read as an effect. A decision concerns the current period's effect. That effect is a
  prediction when decided, since its outcomes haven't settled. Earlier periods inform it only as far
  as the observed spread between periods allows, and that spread widens the posterior. A rule made
  redundant when another starts supplying the same facts shows as a changed period effect, not as an
  average with its past.
- **Recent evidence.** A decision also needs a minimum number of clusters from recent periods.
- **Retirement sequencing.** Two rules **share clusters** when both became eligible, and so could
  act, in a material share of the same clusters. Among rules or sub-minds that share clusters, at
  most one is retired per period, the one most certainly below zero, so two substitutes can't cross
  the threshold together. This covers a rule, a pooled sub-mind and a variant competition's loser.
  Every rule that shared clusters with the retired one then needs the minimum number of clusters
  again, from periods after the retirement, before it can be retired in turn.
- **Timing.** A contribution enters the estimate once complete. Decisions are read at the next
  period start. Decisions therefore lag the horizon, and the exploration budget in [[#Wakes]] bounds
  what can be spent under a stale decision.

## Value

### Rule Effect

$$
G_{r} = \overline{Y}_{r,\text{withheld}} - \overline{Y}_{r,\text{delivered}}
$$

per eligible cluster, at a wake-share level. $G_{r}$ is the main-agent cost that delivering the
rule's notes saves in its eligible clusters, net of reading them. Every eligible cluster counts,
including those where the rule wrote nothing, so savings and costs share one denominator. The other
rules run as the experiment runs them, randomised arms and levels included, so $G$ is the effect
under the experiment's mix, not under a mix without it.

The following are diagnostics only, never estimated separately and summed: avoided research; avoided
rework, including fixes after review, checks or acceptance; extra verification of a delivered note;
harm from a misleading note and its rework; attention spent reading the note.

### Utility

$$
U_{r}(\ell) = G_{r}(\ell) - C_{r}(\ell)
$$

per eligible cluster at wake-share level $\ell$, for the current mix of rules. Savings and costs
don't simply scale with how often a rule wakes. Watching a stimulus costs money even without waking,
and repeated research can bring diminishing returns. So utility is estimated per level, not
extrapolated. Dividing by wakes per eligible cluster gives utility per wake, for reporting. The
learning cost is reported beside utility, never mixed into it.

### System

Per cluster, across all clusters:

$$
N = (1 - h) \left( \overline{Y}_{\text{holdout}} - \overline{Y}_{\text{non-holdout}} \right) - \overline{S}
$$

$\overline{S}$ is the average, over the same clusters, of each cluster's sub-mind spend. That spend
has two parts. The first is everything spent in the cluster within its window: watching, research,
binding and withheld research. The second is the learning spend the cluster caused, wherever and
whenever that happens: judging its notes, and variant writing spread over the clusters started while
that variant competes. Holdouts count with zero spend, so savings and spend come from the same
clusters. The system outcome settles only once that spend is in. See
[follow-up expiry and cleanup](../how-it-works.md#checking-that-it-earns-its-cost) for when an
unjudged note holds settlement. Settlement can take as long as a variant competition, which has no
fixed end in time. Logs are kept that long.

$N$ is an **assignment effect**. It is what a cluster saves by being run rather than held out, under
the experiment's mix, measured afresh for each period's clusters. Leakage outside the context
doesn't bias it. Reading $N$ as the saving from notes in a cluster's own contexts, or as the saving
against no system at all, needs one more assumption: facts reaching a cluster through channels
outside its contexts (shared files, memory, summaries) change its cost negligibly. This design
doesn't test that, as [[#Open Questions]] notes. Until it can, claims about $N$ are claims about the
assignment effect only. Rule effects are read the same way.

### Typical session

$N$ is an average, and a few clusters hold most of the cost. On 2026-12-23, after two weeks at
$h = 0.10$, one cluster held 21% of all cost and the smallest detectable change was four times the
mean cost. Waiting does not fix that. The owner therefore chose equal arms and a second question:
does subconscious change the cost of a **typical** cluster?

- **Outcome.** $y = \ln(\text{cost})$, where cost is the main agent's cost plus sub-mind spend in the
  cluster's window, limited to between \$0.01 and \$10,000. A change in the mean of $y$ is a
  percentage change in the geometric mean cost, in which every cluster counts the same.
- **Clusters.** Only those assigned at $h = 0.5$ or more, so none that were already seen when this was written.
  A cluster without main-agent cost, answered or not, counts at \$2 plus its sub-mind spend, in both
  arms. Nothing is left out after assignment, so when both arms have similar shares of such clusters
  the comparison moves towards no change: at 18%, paid clusters 30% cheaper read as about 25%. Their number is
  shown per arm. If the shares differ much, for instance because research used up the quota, distrust the reading.
- **Missing cost.** An unknown main-agent cost lies anywhere from what was observed to \$10,000. When
  only sub-mind spend is unknown, the unpriced part is at most \$10; the largest fully priced spend in
  549 clusters was \$0.47. The interval allows for the worst case. A second interval over complete
  costs only is recorded beside it and decides nothing.
- **Interval.** The 95% interval holds however often it is read. Each cluster's $y$ is compared with
  $\ln 2$, close to the mean of the 442 earlier paid clusters (\$2.28), which removes variance. The
  reference is a constant: a running mean would move later clusters' scores whenever an earlier
  cost settled late. The guarantee over repeated looks also needs the \$10 limit on unpriced spend to
  hold, and a settled cost never to fall below what was observed before.
- **Reading it.** The typical session is cheaper with subconscious when the whole interval is below
  zero, dearer when it is above, and otherwise not shown. Read it beside the acceptance interval:
  cheaper with lower acceptance is no gain.

In simulation at the live spread (standard deviation 1.85 in logs, 18% of clusters without cost, none
missing), paid clusters 30% cheaper are shown after a median of 1,200 clusters, 20% after 2,600 and
10% after 16,000.
Unknown main-agent costs set a floor no sample size removes: with 1% of clusters unknown, a typical
cluster must be about 15% cheaper before it can be shown, with 2% about 25% and with 5% about 50%.

This is not $N$, and it gives no dollar total: it says nothing about rare, expensive clusters. It
retires no rule. The outcome, limits, reference, clusters and reading above were fixed before any cluster was
assigned at $h = 0.5$. Changing one of them starts the question again with new clusters.

### Net utility visibility

A reader should be able to trace net utility to seven components, even before the experiment
supports a dollar estimate. Show these together on Estimate, in this order:

| Effect on net utility | What to look for |
| --- | --- |
| + Avoided research | A search, investigation or repeated lookup the main agent no longer needs. |
| + Avoided rework | A wrong assumption caught in time, avoiding later context reconstruction, repeated work, checks and review. Work beyond the observation window is not captured. |
| − Additional verification | Extra work to check a note's claims or resolve a contradiction. |
| − Harm from bad advice | A new wrong turn caused by a note, including the cost of correcting it. |
| − Main-agent attention | Reading the delivered information, including its length and repetition. |
| − Operating costs | Watching triggers, investigating them and combining notes, including calls that decline or find nothing useful. |
| − Learning costs | Judging, withheld research, late binding and creating or testing alternatives, including invention. |

**Net utility = the combined main-agent saving from the first five effects − attributed operating
costs − attributed learning costs.** [[#System]] defines the target in dollars per cluster, including
variant writing spread over the competition. Show the combined effect, background spend and net with
their uncertainty, sample sizes, horizon and trust limits.
Do not subtract reading or verification twice. [[#Utility]] for a rule excludes learning costs.

For each component, show the available evidence, its scope and what remains unmeasured. Distinguish
observed spend, usage and review signals, separate replay estimates and experimental effects. A
used note does not prove a search or correction was avoided. Missing prices and effects that cannot
be isolated are not zeros. Show unassigned costs outside the calculation, including any learning
work that has not been attributed. Never subtract whole-window totals from a per-cluster estimate.
Current dollar evidence and its limits follow the [dashboard runbook](../inventor-utility.md#dashboard).

## Trusting the Estimate

The estimate is trusted only when these checks pass. Balance, placebo, assignment audit and cluster
size are observed directly. Calibration and the missing-data guards test assumptions, by simulation
and by sensitivity analysis. They can show that a decision is robust to the assumptions, not that
the assumptions hold.

A failed check blocks the decisions it names. While blocked, calls and setting probabilities stay at
their last trusted values, and the exploration budget in [[#Wakes]] caps research beyond them. At
cold start there are no trusted values, so every rule is unvalued and runs within that budget.

| Check | Passes when | A failure blocks |
|---|---|---|
| Balance (A/A) | Many random splits of one arm in two give posterior differences centred on zero | For the system's comparison, all learning decisions, since every number rests on that model. For a rule's comparison, decisions for that rule, so a rule with little data holds back no other |
| Calibration | Simulating the actual sequential decision rule, period-by-period assignment probabilities included, on A/A splits and on splits with a known injected effect, keeps wrong keeps and wrong retirements below their targets, and posterior intervals cover at their stated rate | As balance: the system's blocks all learning decisions, a rule's blocks that rule |
| Placebo | Main-agent spend in a rule's clusters before its eligibility doesn't differ between its arms | Decisions for that rule |
| Assignment audit | The realised arm and level shares match the recorded probabilities in each period. Holdout draws are tested per period, and withholding draws per period over all rules together. A period with too few draws to test alone is tested together with the other periods. A rule is also tested alone once it has enough draws; one that rarely becomes eligible is covered by the pooled test | All learning decisions |
| Outcome and missing-data guards | The later-work and cohort-agreement guards in [[#Outcome]] and the guards in [[#Missing Data]] pass | Every call for that rule, since its estimate is unknown; for the system, success claims |
| Acceptance | The acceptance guard in [[#Outcome]] has passed | Savings claimed for that rule, meaning a keep call; for the system, success claims. Shown harmful retires the rule |
| Power | The smallest detectable effect, and the smallest difference the equivalence guards can rule out, are smaller than what would change a decision. For the system, the holdout share is set so $N$ can reach this | Retirement of that rule; for the system, success claims. A rule that can't reach power stays in explore within the budget, or enters the underpowered regime in [[#Assignment]] |
| Cluster size | Clusters stay small and numerous enough that a few don't dominate the effective sample, and the share of spend left unmeasured since recording began stays below a threshold, independently of the report's rolling display window. A context's pre-contract spend is excluded when its first contract row is known. Unknown-cost steps outside measured windows count at the largest priced step cost seen, making the share an upper bound; unknown costs inside windows make their outcomes missing | All learning decisions |
| Workspace dependence | The correlation between clusters left after the workspace term is within a margin, wherever two workspaces span two periods so it can be measured | All learning decisions |

**Scope.** Assignment is randomised cluster by cluster inside a workspace, so the effect in the
workspaces observed is identified however few they are. What few workspaces can't support is a
claim about other workspaces. With fewer than the minimum number of workspaces, or one holding most
clusters, every number is **scoped to this deployment**: it is the effect here, under this mix of
work, and the report says so beside the workspace check. A single-owner machine whose repositories
share memory is one workspace and is always scoped. Balance and calibration, run on the
deployment's own clusters, are what show the intervals hold under whatever dependence those
clusters have. When too few workspaces span two periods to measure the cross-period correlation,
that limit is part of the scope. A supported system cost fit is still required.

## Learning Policy

### Calls

A **settled** cluster has outcomes that are complete or censored and pass the guards. The learning
policy compares utility at each level, including all operating cost ([[#Cost Boundary]]), against
zero, the utility of a rule that isn't watched at all. A rule is:

- **unvalued** until it has enough settled clusters for any call;
- **keep**, at its best level, when the probability that utility there is above zero passes the keep
  threshold and its acceptance guard has passed;
- **retire** when the joint probability that no level has utility above zero passes the retire
  threshold, or when its acceptance is shown harmful, as defined in [[#Outcome]];
- **explore** otherwise.

Full is always a level, so a rule is never retired for a share it was squeezed into. It retires only
if no level pays. Retirements follow the sequencing in [[#Evidence and Change]].

A sub-mind is retired when all its rules are, or when its pooled evidence in the underpowered regime
passes the retire threshold. Pooled evidence then takes precedence over its rules' own calls. This
is the one terminal state. A retired sub-mind receives no stimuli, gathers no evidence, and returns
only when the owner revives it or through a variant.

### Withholding

The learning policy sets a rule's withholding probability from two things. The first is its **need
for learning**, which is highest when the sign of its utility at its best level is most uncertain
and zero when it is settled. The second is the posterior probability that its delivery **harms**,
that is $G_{r} < 0$. So a rule believed harmful is shown less, not more. The probability stays
between a floor and a ceiling. The floor means every rule keeps a control group. The ceiling keeps
an uncertain rule mostly delivered at some cost in learning speed, so the main agent's experience
stays close to normal operation. An unvalued rule starts at the ceiling.

### Wakes

The **wake policy** turns an eligible stimulus into a wake now, later or never. At its simplest it
applies the rule's wake-share level and a concurrency limit. The concurrency limit applies alike to
every rule in every state, in every stage. Analysis is by assigned level, so an estimate describes a
level as it runs under that limit. It may grow richer, for example by waiting until a stimulus has
occurred several times in a short span. A change of wake policy starts a new evidence series for the
rules it affects, so levels are never pooled across policies. An owner's edit to a sub-mind's
instructions or note template also starts a new evidence series. Like stimuli, the wake policy is
kept only while it beats the alternatives.

The call sets where a rule runs:

- **Kept**: watched in every non-holdout cluster.
- **Exploring or unvalued**: watched in the share of new clusters the exploration budget allows.
- **Levels (later stage)**: for kept, exploring and unvalued rules, the level probabilities move
  toward the level with the highest posterior utility. Every level keeps a minimum probability so
  its evidence stays current.
- **Retired, in a live sub-mind (later stage)**: watched only in a small **probe** share of
  clusters, chosen at cluster start, running there like an exploring rule and costing nothing
  elsewhere. If the probe evidence no longer passes the retire threshold, it returns to explore. A
  rule retired as harmful gets no probes and can return only through a variant of its sub-mind.

**Exploration budget.** A cap on the sub-mind spend of unvalued and exploring rules, relative to
main-agent spend. At each period start it becomes the share of new clusters in which each such rule
is watched, drawn at cluster start, larger for rules with fewer settled clusters. Only these watch
draws enforce it. Stopping a wake inside a level never does, so a level runs the same before and
after a call. A rule not watched in a cluster costs nothing there, so the shares can always meet the
cap in expectation. Realised spend against the cap is reported. Unknown value never means unlimited
spending.

### Variant

A variant is a later-stage mechanism: a rewritten sub-mind that a writer model produces from the
sub-mind's record when the sub-mind has enough settled clusters and none of its rules is kept. It
sits beside its parent in the hierarchy and competes with it as described in [[#Assignment]]. A
retired parent runs again in its share of clusters for the competition, without any rule retired as
harmful. The competition ends when one is credibly better, and the other retires. If neither is
credibly better after a maximum number of clusters, the variant retires and the parent returns to
its earlier state. Variation is rate-limited so the experiment keeps enough clusters per rule.

### Switch

One switch, `SUBCONSCIOUS_LEARNING=0`, turns the loop off. From that moment no new assignments or
holdouts are made, and open holdout clusters start receiving research. Every note is deliverable.
Rules run within the exploration budget at their most probable wake-share level, which is full for a
rule with no evidence. Nothing is judged or valued. Retirements stay in force. Retired rules and
sub-minds don't run, and no probes run. Every outcome open at the switch, in either arm, is
truncated. Turning learning back on starts a new assignment period. Clusters that started while
learning was off are never measured. Only clusters that start afterwards are assigned.

## The Learning Loop

Learning has no schedule of its own. It runs on two clocks, and hooks start both, so it moves at the
pace of the main agent's work:

1. **Note clock.** A recorded random draw samples delivered notes for judging, so verdict rates
   aren't selected. Each sampled note starts a countdown of main-agent steps or time. When it ends,
   the note is judged.
2. **Settlement clock.** Any hook, in any context, that finds windows complete but not yet counted
   starts their measurement outside the hook. Any hook that finds the current assignment period over
   starts the next. If no hook fires for a long time, both wait until work resumes. Nothing is lost
   while the logs are kept.

## What Success Looks Like

These define success under the running experiment. The broader goal, lower total cost than with no
system at all, follows from them only under the leakage assumption in [[#System]].

1. The estimate passes every system-level check in [[#Trusting the Estimate]], and every rule with a
   keep or retire call passes its own.
2. $N$ is above zero with high posterior probability.
3. $N$ stays above zero, period after period, as decisions accumulate. This design doesn't identify
   whether the current mix beats the starting mix on today's work. See [[#Open Questions]].

## Open Questions

- What contexts, acceptance signal and membership should hosts other than a coding host provide?
- How much do channels outside the context (memory between contexts, shared files, summaries) leak
  delivered facts into withheld and holdout clusters? How could that spillover be measured, so the
  value of the whole system can be known and not only $N$?
- How large should the holdout share be, given its cost against the value of knowing $N$? On
  2026-12-23 the owner chose 0.5, for the [[#Typical session]] question.
- How should $H$ trade earlier decisions against catching late rework, and what acceptance margin is
  acceptable?
- How long should an assignment period be?
- Which wake-share levels should be offered?
- Is it worth running a small frozen reference arm on the starting settings, so the current mix can
  be compared with it directly?
- Verdicts are fast and cheap, and $G$ is slow. Can verdicts be validated as an early proxy for $G$,
  so decisions can start before windows end?
- How many notes should be judged, given that verdicts are a cost of learning?

## Follow-up Tasks

After the estimate can be trusted:

- Which stimulus kinds earn their cost, how new ones are proposed and tested, and learning trigger
  terms instead of writing them by hand. The same applies to the wake policy.
- Per-sub-mind note templates that keep the use rate at fewer main-agent tokens.
