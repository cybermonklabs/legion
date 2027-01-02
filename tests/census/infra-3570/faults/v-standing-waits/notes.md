# v-standing-waits faults

All nine controls fail TestWaitsOfOneIssueAreReadLoggedAndEndedEachOnItsOwnAttempt (standing_waits_test.go), one scenario on one issue with a scratch Dispatch, a real PostgreSQL and the daemon with its controlled runtime.

- 1: the projection reads the run waits again from the import receipt after the wait ended.
- 2: the reader keeps the waits for a client on an older contract.
- 3, 4, 7, 8 change Dispatch. The test builds the Dispatch server it starts, so a local `go test` replay that reverts the patch before the test runs needs a Dispatch built with the patch (`LEGION_E2E_PREBUILT_ENVOY`). Bazel builds the server from the patched tree.
- 5, 6.1, 6.2: the wait view dates the declaration at read time, drops the reason, or drops the deadline.
- 8: the retry's new launch is read only after Dispatch recorded it, so a wait moved to the latest launch shows.
