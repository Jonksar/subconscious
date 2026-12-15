# S1. Price all main-agent steps

Original worker brief for `feat/price-all-steps`, plan section "S1". The `value` command below
was removed in S9; the current report is [`subconscious estimate`](../../inventor-utility.md#rule-value).
Current transcript intake follows [Sessions, segments and tasks](../../how-it-works.md#sessions-segments-and-tasks).

## Why

The design counts subagents the main agent delegates to as main-agent spend. Today
`measureValue` (`value.go:448`) globs `transcriptRoot()/*/*.jsonl` and `scanSession`
(`value.go:172`) skips every `isSidechain` line, so subagent steps are never priced. Claude Code
writes subagent steps to `<project>/<sessionId>/subagents/agent-<id>.jsonl`; each line there has
`isSidechain: true`, `agentId`, `sessionId` (the parent's), `cwd`, `gitBranch`, `timestamp` and a
`message` with `model` and `usage` like a main line. Compactions appear in the main file as a
line with `type: "system"` and `subtype: "compact_boundary"`.

## Change

1. Move transcript reading out of `value.go` into `transcript.go`:
   `readSteps(root string, from, to time.Time) ([]mainStep, error)`. A `mainStep` has: session,
   agentID (empty for the main thread), cwd, branch, time, model, cost (`apiCost`), the read and
   write rates `priceStep` returns today, and `boundary` (true for a compaction line, which carries
   no cost). Keep `priceStep`'s rules unchanged, including when a step is unknown.
2. `readSteps` reads both `*/*.jsonl` and `*/*/subagents/agent-*.jsonl`, de-duplicates by
   `message.id` across both, and still skips `<synthetic>` and `isMeta` lines.
3. `scanSession` and `measureValue` use it. Session cost now includes subagent steps. The
   attention and discard logic keeps using main-thread steps only (a note is read by the main
   thread).
4. `subconscious value` (both forms) prints a table: model, steps, priced steps, unknown share,
   priced USD. Add the same rows to the JSON report as `models`.

## Acceptance tests

- A session with one main step and one subagent step in `subagents/agent-x.jsonl` prices both and
  reports them under one session.
- A step on a model with no price row is unknown, makes the session cost unknown, and appears in
  that model's unknown share. Nothing is priced at zero.
- A `<synthetic>` line and a second line with a repeated `message.id` are skipped, also when the
  repeat is in the subagent file.
- A `compact_boundary` line is returned with `boundary` true and no cost.
- Steps outside `[from, to)` are not returned.

## Live check (run by the orchestrator)

`subconscious value 7` on the live state.
