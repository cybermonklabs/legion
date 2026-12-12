# stalled-work.sh

```sh
LEGION_TEST_PG_DSN=… bash scripts/e2e/stalled-work.sh --part one      # → "stalled-work: PASS (part one) in <n>s; evidence <dir>", exit 0
LEGION_TEST_PG_DSN=… bash scripts/e2e/stalled-work.sh --part one --control <tell-once|cap-multiples|notice-at-two|conflict-counts>
```

Part one of the check `c-stalled-work`, which runs no model: a whole daemon from the head, `review_round_cap` at its default, takes one issue's scripted review events, four requests for changes with a conflict round between the second and the third, and the run reads the `pr-blocked` notices the daemon publishes to the architect's topic.
The driver is `TestTheArchitectIsToldOfStalledWorkFromTheCapLive` (`internal/daemon/stalled_work_live_test.go`); its steps are `counted-round-1-sends-no-notice`, `counted-round-2-sends-no-notice`, `the-conflict-round-counts-for-none`, `counted-round-3-sends-the-stalled-work-notice` and `counted-round-4-sends-it-again`.
Each control runs a daemon built from a scratch copy carrying one mutation (`scripts/e2e/scratch-world/mutate.mjs`): `tell-once` tells the cap once, `cap-multiples` only at multiples of the cap, `notice-at-two` one round early, and `conflict-counts` counts the conflict round; each fails at the line the script's header names.
The scratch copy keeps `go.work`, `go.work.sum` and every module listed by `go work edit -json`, including each module's `go.mod` and `go.sum`, so the driver uses the checkout's workspace dependency versions.
