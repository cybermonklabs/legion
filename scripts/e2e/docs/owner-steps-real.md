# owner-steps-real.sh

`owner-steps-real.sh` runs the daemon and a real Oh My Pi worker through its plugin and worker shim.
`owner-steps-real.sh --claude` uses a real Claude Code worker and its plugin instead.
The listener, NATS, PostgreSQL and Dispatch are real; the model and GitHub API are scripted stand-ins.

The worker submits its implementing report with one `handoff_complete`.
The proof reads the record back under the worker's session and checks the tester's task carries the report.
The tester declares a wait on the pull request's checks, which gives its admission slot back.
CI settlement reaches the worker through the listener and ends the wait before its deadline.
The controls cover a reportless completion, same and changed retries, the held slot before the declaration and unsettled CI.

Run with `LEGION_OMP_PATH` and a loopback `LEGION_TEST_PG_DSN` set, after `bun install --frozen-lockfile`.
The Claude Code run also needs `LEGION_TEST_CLAUDE`.
`OWNER_STEPS_REAL_EVIDENCE_DIR` names the evidence directory.
The run around the driver is `scripts/e2e/lib/live-rig.sh`.
