# Worker task files

One file per slice of [the delivery plan](../goal-delivery.md). Rules for every slice:

- Read the [target design](../../design/goal.md) and [delivery plan](../goal-delivery.md) first.
  The plan's "Ledger events" and "Host contract" tables are the interface between slices: use
  those names and fields exactly.
- All code is in the Go package `internal/subconscious`. Follow the style of the files there:
  small functions, no new dependencies beyond `gonum`, tests beside the code using the existing
  helpers (`valueBook` and `transcript` in `cost_test.go`, `stepLine` and `stepsRoot` in
  `transcript_test.go`; `t.Setenv` for
  `SUBCONSCIOUS_STATE`, `SUBCONSCIOUS_TRANSCRIPTS`, `SUBCONSCIOUS_PRICE_CARD`).
- Hard rules from the design: an unknown cost stays unknown and is never zero (use `apiCost`);
  code on the hook path never reads `ledger.jsonl`, never calls a model, never waits for a
  process; deterministic code first, with seeds and inputs recorded; the main agent is never
  rerun; no customer data, transcripts or secrets in fixtures. Write fixtures by hand.
- Write the acceptance tests listed in the slice first, watch them fail, then implement.
- `make test` must pass (it vets for linux and windows too).
- Commit on the slice branch. Do not push, do not open a pull request, do not touch other branches.
- Finish with a short report: what changed by file, test names added, anything the task file got
  wrong about the code, anything left undone.
