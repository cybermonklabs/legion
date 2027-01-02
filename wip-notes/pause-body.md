- **Outcome:** `//scripts:composed_workflows_test` no longer fails on `main` by timing with "scratch Dispatch exited before it was ready".
- **Why:** INFRA-10514's migration `20270101135900_agreements_wait_for_key_fill` refuses a database where a key fill has begun and not ended. `runCoveredRelease` starts an older Dispatch release on an empty database, and that release begins a key fill by itself. Where the fill had begun before the test stopped the release, the tested Dispatch refused to migrate. The refusal is right, so this changes the test.
- **Change:**
  - `runCoveredRelease` runs `migrate` with the older release, sets `paused` in `key_fill_control`, and only then starts that release's server. So that server begins no fill.
  - `scratchDispatch` has one method, `subcommand`, that makes the command line and environment for the server and for `migrate`.
- **Proven by:** two runs of `//scripts:composed_workflows_test` on the build cluster, with `"$LEGION_REMOTE_TEST" --ref <commit> --bazel //scripts:composed_workflows_test`. Both commits are this `main` (`6c544c329557`). They also hold an added wait before the older release is stopped, which has no effect: its condition is true from the start.
  - Without this change (`df9778f0bf5e`), `TestComposedWorkflowsLive/readers` fails. The tested Dispatch logs "migration 20270101135900_agreements_wait_for_key_fill.up.sql: ERROR: a key fill has begun, and these of its steps have not ended: answer_agreements, artifact_versions, asks, decision_keeps", and the test reports "scratch Dispatch exited before it was ready (exit status 1)".
  - With this change (`77099918f75d`), the test passes in 198.3 s.
  - A stricter control asks for 20 s whether the older release has begun one of the steps that the migration refuses, and fails if it has. Without this change (`5cca0a343fa4`) it fails at once: the release has begun `artifacts` and `artifact_versions`. With this change (`8aaa2d5e462f`) no step has begun in any of the four places. That run is red for another reason: the four added waits took 80 s, and the last subtest met the deadline of the test binary.
  - `go -C packages/daemon vet -tags e2e ./internal/daemon/`: no finding.
  - `git grep` over the repository for the tests that start an older Dispatch release: `runCoveredRelease` is the only one that let such a release begin a fill before a newer one migrates. The others in `packages/envoy/cmd/dispatch` and `packages/dispatch/e2e` already pause it.
- **Not proven:** how often the test failed on `main`, because that depends on timing.

This pull request changes tests only, so it has no changelog fragment.

Checks: `dispatch results --issue INFRA-10514` at `b25f8a886d5f8ddae4bb0a782963dfc0dab6a6cc`; no check of the issue covers this repair.
