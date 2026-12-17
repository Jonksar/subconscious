# The model

subconscious borrows its shape from the mind-system model in Culadasa's *The Mind Illuminated* (the Fifth
Interlude, with the training method of Stages Two to Four). That model describes how unconscious processes
learn what to bring to attention. This page fixes the vocabulary and says where the tool follows the model
and where it cannot.

## The model in one paragraph

A mind is many unconscious sub-minds, each with one job. Consciousness produces nothing itself; it is the
place where sub-minds put content that other sub-minds tuned in to it can receive. A sub-mind decides on
its own that something deserves notice and projects it, with more or less force. Content from different
sub-minds is bound together before it reaches consciousness. The system as a whole then takes it up or
lets it pass. That response is the teaching signal. Content that is taken up gets presented again, along with things
like it. Content that is passed over stops being presented. The same content can matter in one situation and
not in another, and sub-minds learn that difference from what was taken up where. Results are evaluated, and
the evaluation strengthens or weakens whatever produced them. Repeated often enough, a deliberate response
becomes automatic.

![Sub-minds whose triggers fit exchange notes with the main agent through shared context.](mind-system.svg)

## The loop, step by step

```mermaid
flowchart TB
  S["<b>Stimulus</b><br/>user prompt · wake word in the work · every N tool calls"]
  M["<b>Sub-minds</b> (unconscious, in parallel)<br/>existing-work · premise · known-failure · external-fact · your own"]
  S --> M
  M -.->|"trigger does not fit"| Q(["stays silent"])
  M -->|"trigger fits: research"| N["Note"]

  subgraph C["Main agent (conscious mind)"]
    direction LR
    AW["<b>Awareness</b><br/>note is in context"] -->|"taken up"| AT["<b>Attention</b><br/>agent acts on it"]
  end

  N --> B["Bind notes from the same wake"]
  B --> AW
  AT -->|"used"| F["<b>Follow-up</b><br/>the sub-mind reads what the agent did next"]
  AW -.->|"passed over: ignored"| F
  F --> R["<b>Stage 1 report</b> from the experiment's clusters: G, C and U"]
  W["<b>Adaptive exploration</b><br/>mature cluster costs and acceptance"] -->|"watch or skip"| M
  R -.->|"Stage 2 planned: retirement"| X(["Retired: stops waking"])
```

## Vocabulary

| Term | In the model | In subconscious |
|---|---|---|
| Sub-mind | An unconscious process with one job | One research agent: a Markdown file with words, a trigger and research instructions |
| Conscious mind | The shared space where content is exchanged | The main agent's context window |
| Stimulus | Whatever sets a sub-mind working | A user prompt, a wake word seen in the agent's work, or every N steps of the agent working alone |
| Words | A signal strong enough to capture attention unasked | Literal terms that wake one sub-mind, matched without a model call |
| Trigger | A sub-mind takes only what is relevant to its job | One sentence saying when this research is worth doing; the sub-mind reads it first and declines if it does not fit |
| Note | Content projected into consciousness | The finding a sub-mind sends |
| Tuned in | Only sub-minds receiving what is in consciousness can learn from it | Each research task receives a snapshot of [shared context](how-it-works.md#notes-awareness-and-binding) |
| Binding moment | What reaches consciousness is already combined from many sub-minds | Ready notes from the same wake can be [bound before delivery](how-it-works.md#notes-awareness-and-binding) |
| Lingua franca | Sub-minds exchange information in a form they all understand | A [structured note](how-it-works.md#notes-awareness-and-binding) |
| Peripheral awareness | Content is present, not yet acted on | A delivered note |
| Attention | The system takes the content up | A note judged `used` |
| Blocked | The system looks and lets it pass | A note judged `ignored`, with a cause |
| Follow-up | Results are evaluated and the evaluation reaches the process that produced them | The sub-mind reads what the main agent did after its note and records a verdict |
| Record | What a sub-mind has learned about its own worth | Its wakes, declines, notes and verdicts, read on its next run |
| Checking in | Looking on a rhythm instead of waiting to notice | The wake every N steps |
| Interval | Looking on a rhythm | A fixed tool-call interval for [periodic checks](how-it-works.md#which-prompts-are-researched), subject to [watch assignments](how-it-works.md#assignment) |
| Retirement | Content that is consistently passed over stops being presented | Retirement state follows [Persistence](how-it-works.md#persistence) |
| Reprogramming | Deliberate, repeated correction changes the automatic response | Manual `subconscious tune`; automatic variation is planned for later stages |

## The stage-1 estimate

The predictive estimate and [adaptive exploration](inventor-utility.md#adaptive-exploration) follow
the [rule-value runbook](inventor-utility.md#rule-value). The learning-cost report has a seeded Bayesian-bootstrap
90% interval over settled eligible clusters; an unknown cluster cost keeps the quantity unknown.
The dashboard reads the cached report and never fits a model in an HTTP request.

Baseline features come only from each cluster's `cluster_started` record. Exact model names are
sorted and encoded relative to the first known model; task kind uses branch, context and unknown,
relative to the first known category. Unknown categories have an indicator when they vary from known
values. Open-task counts use `log1p(open_tasks)` and a missing-value indicator. Constant columns are
omitted, including fields absent from every record. Workspace remains the model's stratum. Every
system, rule and acceptance outcome from a cluster shares its vector; later transcripts and outcomes
never fill missing baseline fields.

## Where the tool follows the model

- **Each dispatched sub-mind decides alone.** A sub-mind reads its own trigger and declines or
  researches. Optional [specialist routing](how-it-works.md#try-a-specialist-without-adding-a-second-investigation)
  controls which family member is dispatched.
- **The response is the feedback.** The main agent is never asked to grade a note. What it did next is the
  evidence.
- **Importance depends on the situation.** The record is shown overall and for the current working
  directory, so a kind of note that helps in one repository and not another is treated differently in each.
- **Feedback stays in the record.** A sub-mind sees which notes went unused on its next run. Manual
  tuning can revise its instructions from that evidence. Automatic selection waits for later stages.

## Where it cannot

- **The research model does not change.** A real sub-mind rewires itself. Today the tool supplies a
  record and supports manual instruction edits; automatic variation remains planned.
- **A note arrives late.** Projection in the model is moment by moment. Research takes about half a minute,
  and the main agent has often moved on. A late note's cost stays inside its cluster's outcome, so the
  experiment's estimate counts it like any other delivered note.
- **Self-assessment is lenient.** A sub-mind judging its own note leans towards `used`, so a `used` verdict
  must quote the agent's action word for word, and the quote is checked against the transcript.
