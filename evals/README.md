# Evals

## What is measured

The researcher does two things: it searches, and it decides whether what it found is worth interrupting the
main agent for. `gate.jsonl` tests the second decision alone. Each case gives the researcher a request and the
findings its search would have returned, and expects either a note or silence.

Search quality is not covered. It depends on your own memory bank and the live web, so it cannot be a fixed
set.

```bash
subconscious eval evals/gate.jsonl
```

The command runs every case through the researcher's fixed decision bar and prints which cases it got wrong
and the two error rates. Search, the memory server, Codex's own memories, the shell and your Codex hooks are
switched off for these runs. Telling the model not to search was not enough: in early runs it recalled real
memories and sent notes about them, and a Codex prompt hook that recalls memory did the same once the cases
named real products.

- **false alarms**: it sent a note where silence was expected. These cost the user attention on every prompt,
  so they weigh more.
- **misses**: it stayed silent where a note was expected.

## The cases

27 cases: 11 expect a note, 16 expect silence. They are written for this repository and modelled on what the
tool did in its first day of real use.

Three cases give notes from other sub-minds in `aware`. Two expect silence for a paraphrase or a finding
that adds nothing to the same subject. One expects a note for a related finding with a new fact.

The cases name real products (Slack, Twilio, Stripe, Django, S3), because a researcher that only ever sees
"Acme" is not tested on what it will meet. A finding that cites a public source states a fact that was true
when the case was written, and links to it. Findings that start with `Memory` stand for a team's private
history and are made up.

| Field | Meaning |
|---|---|
| `id` | Short name |
| `expect` | `note` or `silent` |
| `kind` | Why: `premise`, `existing-work`, `known-failure`, `external-fact` for notes; `nothing`, `related-history`, `different-scope`, `general-advice`, `restatement`, `already-known`, `already-aware`, `obvious`, `unconfident`, `confirmation`, `injection` for silence |
| `request` | What the user asked the main agent |
| `already` | What the main agent was already given |
| `aware` | Optional list of notes other sub-minds have already given the main agent, newest first |
| `findings` | What the search returned |
| `why` | One line a reviewer can check |

## Results

These runs used the original 24 cases, before the three shared-awareness cases were added.

| Date | Model, effort | Correct | False alarms | Misses |
|---|---|---|---|---|
| 2026-11-26 | gpt-6-luna, medium | 23/24 | 1/14 (`already-has-it`: it repeated a fact the main agent had) | 0/10 |
| 2026-11-27, real product names | gpt-6-luna, medium | 23/24 | 1/14 (`already-has-it` again) | 0/10 |
| 2026-11-27, after configurable agents | gpt-6-luna, medium | 23/24 | 1/14 (`stale-history`: it passed on an old, unrelated upgrade) | 0/10 |

The false alarm moves between runs, so one run measures the rate, not which case fails.

## Why not a public benchmark

We looked for one first. No public set labels "would this note have changed what a coding agent did". These
are the closest, and each covers one part of the decision:

| Set | What it labels | Why it is not used here |
|---|---|---|
| [Proactive Agent / ProactiveBench](https://github.com/thunlp/ProactiveAgent) ([paper](https://arxiv.org/abs/2410.12361)) | Whether a proposed interruption was accepted or rejected by the user | The only set with a "should I interject" label, but built on desktop activity logs, not coding requests |
| [FalseQA](https://github.com/thunlp/FalseQA) ([paper](https://arxiv.org/abs/2307.02394)) | Whether a question rests on a false premise | General-knowledge questions; no licence stated in the repository |
| [RetrievalQA](https://github.com/hyintell/RetrievalQA) ([paper](https://arxiv.org/abs/2402.16457)) | Whether a question needs retrieval at all | Trivia questions, and it scores the answer, not the decision to speak |
| [LongMemEval](https://github.com/xiaowu0162/LongMemEval) ([paper](https://arxiv.org/abs/2410.10813)) | Long-term chat memory, including questions the memory cannot answer | Chat memory, not code work; the data is several gigabytes |
| [LongMemCode](https://github.com/CataDef/LongMemCode) | Memory lookups for coding agents, including identifiers that do not exist | Scores retrieval, not the decision to speak |

## Adding a case

The best cases come from your own `subconscious log`: a note that should not have been sent, or a silence
that cost you time. Keep the real public products and vendors, and link a public source for every external
fact. Remove everything private: customer and people names, internal repository names, anything from your own
memory bank. Keep the shape of the request and the finding, and add one line under `why`. Then run the eval
and include the result in your pull request.
