# S3. Clusters

Branch `feat/clusters`, cut from the merged S2 (`contract.go`). Plan sections "Ledger events",
"S3"; design sections "Cluster", "Assignment" (Collisions only), "Outcome" (windows). This slice
only observes: no holdout, no arms, research and delivery unchanged.

## State the hook keeps (no ledger reads)

- `contexts/<session>.json` (extends S2's `contextState`): `cluster` (id, empty when the segment
  is unmeasured), `unmeasured` reason (`collision`, `after-window`, empty).
- `tasks/<id>.json` (extends `taskState`): `cluster` owning the task, `accepted` (always false in
  this slice).
- `clusters/<id>.json`: `id`, `started`, `period` (0 in this slice), `admission_ends`
  (`started` + admission period), `window_ends` (latest outcome window end; `started` + H until a
  rule becomes eligible in S4), `sessions`, `tasks` with their admission group, `closed` reason.

Settings come from `experiment.json` when present, else the defaults: admission 24 h, H 7 days.

## Rules, applied at every sighting (`recordSighting`) and segment start

Sighting task identity follows [Sessions, segments and tasks](../../how-it-works.md#sessions-segments-and-tasks),
including the design's shared-checkout rule.

1. Close first: a cluster whose `admission_ends` and `window_ends` are both past is closed
   (`cluster_closed`, reason `complete`) the next time any hook touches it. Its tasks lose their
   owner. A context still pointing at it becomes unmeasured (`after-window`) until its next
   segment.
2. Segment's first task step, segment has no cluster and is not unmeasured:
   - the task has an open owning cluster: the segment joins it (`cluster_joined`);
   - else start a cluster (`cluster_started`, `holdout: false`, `tasks` = this task, features:
     model, workspace, task kind, open-task count) and admit the task with group `open`.
3. Later step in a segment that has a cluster, on a task:
   - owned by the same cluster: nothing;
   - unowned: the task joins the cluster. Before `admission_ends` it is admitted
     (`task_admitted`, group `started`); after, it is a member without admission (logged as
     `task_admitted` with group `late`, so membership is still in the ledger);
   - owned by another open cluster: apply [Collisions](../../design/goal.md#assignment).
4. `segment_started` in a context that is unmeasured or whose cluster has closed clears the
   context's cluster, so the next task step applies rule 2.
5. A context task (kind `context`) follows the same rules; it can only ever be seen in its own
   session.

`task_seen` now carries `cluster`.

## Replay and audit

`clusterReplay(rows []ledgerRow, settings) []cluster` rebuilds clusters from `segment_started`,
`task_started` and `task_seen` rows alone, applying the same rules with row times. `subconscious
experiment show --audit` compares replayed clusters with the logged `cluster_*` and
`task_admitted` rows and prints differences, plus coverage buckets: for each of {in a cluster,
collided segment, after the last window, no segment yet} the number of sessions and segments.
(Step counts and spend per bucket are added in S5, which has the transcripts.)

## Acceptance tests

Each as a hook sequence with a fake clock and as the same rows through `clusterReplay`; the two
must agree.

- First task step starts a cluster; a second session in the same linked worktree joins it; one cluster.
- A compaction keeps the cluster; tasks continue into the new segment.
- A task started inside the admission period is admitted `started`; one started after is `late`.
- Session A on branch X, session B on branch Y, then B steps into X's linked worktree: one
  `cluster_collided`, both closed, both contexts unmeasured, B's next segment starts a new cluster.
- After admission and window end, the next hook closes the cluster; the context is `after-window`
  until its next segment, which starts a new cluster that the still-open task joins.
- The hook path does not read the ledger (reuse S2's test).
- `experiment show --audit` reports no difference on a mixed fixture, and reports one when a
  `cluster_started` row is removed.
