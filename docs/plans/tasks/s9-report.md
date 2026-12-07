# S9. Report in the dashboard

Branch `feat/report`, from `feat/trusted-estimate` (S1 to S8 merged). Plan sections "S9",
"Orchestrator acceptance", "Abstract modules"; design sections "Value", "Trusting the Estimate",
"Cost Boundary". Read `checks.go`, `estimate.go`, `settle.go` (settlement, `--reconcile`),
`transcript.go` (`stepCoverage`, model table), `cluster.go` (audit and coverage), and the
dashboard files (`dashboard*.go`, `dashboard_app.{html,js,css}`, their tests).

## Step 0: repair the integration build

The merge of the checks slice does not compile: `checks.go` reads `settleExtra.Holdout` and
`.Period`, which the assignment merge moved (see `state.go` `ledgerRow.UnmarshalJSON`,
`outcome.go`). Fix it, then close three gaps the checks slice reported:
- the holdout share audit must use the `holdout_p` now recorded on `cluster_started`;
- residual correlation must come from the fitted variance terms: expose them from the
  multilevel fit without changing the pinned draws (add an accessor; do not reorder sampling);
- the acceptance part of the sensitivity analysis (per-arm shifts of missing tasks' acceptance
  probability; the guard passes only if no shift within its margin moves it to failure).
`make test` green before anything else; commit.

## The estimate payload: `subconscious estimate [--json] [--checks]`

One function builds one payload from the live ledger and transcripts; the CLI prints it and the
dashboard serves it. Never synthetic data. Cache it in `estimate.json` in the state directory
(written by the detached `settle` run after it settles, and by `estimate --refresh`); the
dashboard reads the cache and shows its age, and never fits a model inside an HTTP request.

Payload:
- `system`: N with posterior mean and 90% interval, its parts (holdout mean, non-holdout mean,
  mean spend, h), clusters by status (complete, censored, missing), `status` (`trusted` or
  `unknown`) and `blocked_by` (check names).
- `rules[]`: per rule G, C, U, learning cost, each with interval, eligible clusters per arm,
  utility per wake, `status`, `blocked_by`. A rule with no settled clusters is listed as
  unknown with the reason, not omitted.
- `checks[]`: every row of "Trusting the Estimate": name, scope, status (pass, fail, not
  shown), evidence numbers, what it blocks, seed and inputs hash where sampled.
- `acceptance`: the orchestrator criteria with current numbers:
  - coverage: transcript files read vs unreadable; assistant lines = steps + skips by reason;
    steps and USD by bucket (measured window, in cluster outside windows, collided or
    after-window, no segment recorded, learning off) summing to the total; sub-mind spend by
    bucket (operating, learning, attributed to no cluster, unknown-cost calls); closed clusters
    settled vs not;
  - accuracy: per model steps, priced, unknown share, USD; price-card rows in use with their
    `version`/`effective`; models with no row;
  - each item marked `ok`, `gap` (with the number) or `not yet measurable`.
- `generated`, `window`, `inputs` hash, experiment period and settings.

Unknown is never rendered as 0: a missing number is `null` with a reason, and the UI prints
"unknown" and the reason. No number is labelled trusted unless `trusted()` says so.

## Dashboard

Add a first tab "Estimate" to the existing board (keep the current tabs; the old rule-value
panel stays until the old estimator is removed below), following the existing vanilla JS and
CSS conventions in `dashboard_app.*`: a system card (N, interval, status chip, blocked-by);
a rules table (G, C, U with intervals, clusters per arm, status chip, blocked-by on hover and in
a details row); a checks table (status, evidence, blocks); an acceptance panel (coverage
reconciliation as a small table whose rows sum visibly to the total; accuracy per model). An
empty state for "no settled clusters yet" that says what is being waited for and when the
first clusters can close (admission + horizon after the first `cluster_started`). Extend
`dashboard_app_test.js` and the Go HTTP tests.

## Remove the old estimator

Delete `measureValue`'s G and utility (the discard-window estimator, bootstrap, Beta
shrinkage), `value.json`, `value-history.jsonl`, `subconscious value`'s report, `learn`, and
the dashboard's old value panel, keeping what other code needs (`apiCost`, `priceStep`, `known`,
transcript pricing, the per-model table, which moves under `estimate`). `utility.go`,
`inventor.go`, `tune.go`, `vary.go` stay. Update `docs/how-it-works.md`, `docs/model.md`,
`README.md` where they describe rule value, and `docs/design/status.md` ("How today's code
differs") to the new state. Keep statements short and factual.

## Acceptance tests

- Payload from a fixture with settled outcomes: numbers match the estimator; a rule blocked by
  a failing check is `unknown` with that check in `blocked_by`; nothing is `trusted` when a
  system-level check is not shown.
- Empty ledger and a ledger with clusters but none settled: payload and page render the empty
  state, no zeros standing in for unknowns.
- Coverage buckets sum to totals; a model without a price row appears with unknown share 100%.
- Dashboard HTTP: `/data.json` carries the estimate from the cache; a stale or missing cache is
  reported, not computed in the request.
- JS test: status chips, unknown rendering, blocked-by rendering.

Machine load: one `go test` at a time, targeted `-run` while iterating, `make test` once per
commit at most.
