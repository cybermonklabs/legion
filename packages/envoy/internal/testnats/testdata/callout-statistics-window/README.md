# The callout row's create with a member's statistics gone

The record of the forced-window runs behind the callout row's check; nothing here is built (`go` and Gazelle skip `testdata`).

`TestTheCalloutClusterSendsUnknownClientsToTheServiceFromEveryMember` failed in CI with `create stream THREE: nats: no suitable peers for placement, peer offline` (envoy-go leg 5, job 153218653085, run 49737313377).
A member's record can lose its JetStream statistics after the cluster's start (a route registration that is the only connection to its remote stores the record with none, nats-server v2.15.1 `server/route.go:2371-2389`), and the start's `AwaitReady` was the last check before the create.
The row now calls `AwaitReady` again right before the create.

## Files

- `window_export_test.go`: `ClearStatisticsEverywhere`, which takes a member's statistics out of every running member's record of it through `clearStatistics` (`../../statistics_window_test.go`); given to the package's tests through `go test -overlay`.
- `forced-window-main.patch`: the line that forces the window right before the create in main's `callout_test.go` (`767e1c7b`), which has no check there.
- `forced-window-head.patch`: the same line right before this change's `AwaitReady` call.
- `runs.sh`: the script that ran each binary 20 times, each run a process of its own, all at once, under `-race` on 48 CPUs (its paths are the author's scratch directory).
- `tally.txt`: what those runs answered.

## Result

| Binary | Runs | Answer |
| --- | --- | --- |
| Callout row, forced window, main's create (no check) | 20 | 20 failed at the create: `create stream THREE: nats: no suitable peers for placement, peer offline`, the CI failure's message |
| Callout row, forced window, this change's check | 20 | 20 passed |
| `TestAThreeCopyCreateAfterAMembersStatisticsWentMissingIsPlacedOnlyOnceAwaitReadyHasSeenThemBack`, both rows | 20 | 20 passed: without the check the create is refused, with it the create is placed on three members |
