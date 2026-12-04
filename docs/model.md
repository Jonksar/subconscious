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

![Sub-minds sit in the unconscious mind around the main agent. Those whose trigger fits are woken and exchange notes with the main agent's awareness, at whose centre is attention. Others stay asleep, and one whose notes went unused is retired.](mind-system.svg)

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
  F --> R["<b>Record</b> of verdicts per sub-mind"]
  R -->|"proves useful: persists"| M
  R -.->|"not useful enough: retires"| X(["Retired: stops waking"])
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
| Interval | Content that is consistently passed over is presented less often | Each sub-mind's learned tool-call interval for [periodic checks](how-it-works.md#which-prompts-are-researched) |
| Retirement | Content that is consistently passed over stops being presented | A sub-mind that fails its [persistence check](how-it-works.md#persistence) stops waking until revived |
| Reprogramming | Deliberate, repeated correction changes the automatic response | `subconscious tune`, which rewrites a sub-mind's file from its record |

## Where the tool follows the model

- **Each sub-mind decides alone.** There is no router. A sub-mind reads its own trigger and declines or
  researches.
- **The response is the feedback.** The main agent is never asked to grade a note. What it did next is the
  evidence.
- **Importance depends on the situation.** The record is shown overall and for the current working
  directory, so a kind of note that helps in one repository and not another is treated differently in each.
- **Ignored content fades.** A sub-mind whose notes go unused sees that in its record and is told to lean
  away from that kind of note. Whole sub-minds fade too. A sub-mind that fails its
  [persistence check](how-it-works.md#persistence) retires until revived.

## Where it cannot

- **The research model does not change.** A real sub-mind rewires itself. Here learning is explicit state:
  the record a sub-mind reads, and the file `tune` rewrites.
- **A note arrives late.** Projection in the model is moment by moment. Research takes about half a minute,
  and the main agent has often moved on. A note ignored as `late` is a timing fault and does not count
  against the research.
- **Self-assessment is lenient.** A sub-mind judging its own note leans towards `used`, so a `used` verdict
  must quote the agent's action word for word, and the quote is checked against the transcript.
- **Rewriting is deliberate, not automatic.** The model's habits form by themselves. Here a stronger model
  rewrites a sub-mind's words, trigger and instructions, only when asked, and shows the change before
  applying it.
