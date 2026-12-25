# A completion with no pull request yet is held: the Go change for #10082

For #10082's owner (CompleteOnceFinish).
The copy is `origin/infra-6532/held-completion` 1bf2e43c (on `infra-6532/row7-row8-fix` c777f042).

## The ruling

LEGION ruled at 2026-12-18 09:36Z:

- A completion with no pull request known yet is held as on main.
  It waits for a pull request at its own head, then applies.
- Only a completion whose task's own pull request is closed without merging is refused, with its reason.
  The issue stays in implementing.

The core already holds such a completion as a core state.
`report` records the implementer's row and leaves the task in implementing (`step.go` `report`, the implementing case: `tellPullRequestAtAnotherHead` or `moveOn`, else nothing).
`pullRequestEvent` moves the task on when the pull request stands at the row's commit (`held.go:26-44`).
Main's engine does the same: `internal/workflow/engine_handoff.go:531-545` (the implementing case: no pull request returns, held) and `review.go:1819-1830` (`heldImplementationReady`).
So the change is rule 14c's site (i) clause only.
