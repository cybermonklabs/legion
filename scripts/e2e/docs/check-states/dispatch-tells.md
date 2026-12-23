# Dispatch tells the daemon

Run `LEGION_OMP_PATH=/path/to/omp CHECK_STATES_E2E_CASES=dispatch-tells bash scripts/e2e/check-states.sh`.
The group uses the real Dispatch server, its results route, state settler and outbox, the listener, the daemon, a run-owned database and broker, and the GitHub stand-in.
The tester is a real Oh My Pi process under `legion worker-shim`, with a scripted model stand-in of its own (the tester pane).
When it starts, the pane checks that `LEGION_OMP_PATH` names an absolute path to an executable Oh My Pi, that `bun` is on `PATH`, and that the checkout has `node_modules`.
The tester records its result with the real `dispatch` command as its pane's registered session, and its `legion` tool sends the completion, from whose report the daemon writes the test record.
The group has one issue, filed in `acme/widgets`, whose Verification document holds the `before_merge` checks `k1` and `k2`; the daemon's record holds it in testing on its pull request at H1.
While dispatch://INFRA-9171's R-32 pause holds, Dispatch stores no check states serial with a test record, so the tester's verdict moves the issue.

| Row | Input | Assertions |
| :--- | :--- | :--- |
| `held` | Open the pull request at H1 at Dispatch; record a fail of `k1` at H1. | Dispatch stores `k1` at H1 no for `no_result` once the pull request opens (`head-set`), then no for `fail` (`states-stored`); within 10 seconds of the start of the write the daemon's log holds `workflow: a check state is held` for the issue, `k1`, H1, no and `fail` (`held`, `held-within`); the daemon's store holds that state (`daemon-holds`); the broker carried Dispatch's `check.state_changed` event of it (`state-event`). |
| `verdict-decides` | The tester's tool completes testing with the verdict pass. | The tool's answer is no error and names no `VERDICT_NOT_TAKEN` (`completion`); Dispatch stores no check states serial with the test record the daemon wrote (`no-serial`); the issue is in reviewing within 10 seconds of the completion (`reviewing`, `reviewing-within`); `k1` is still stored no for `fail` (`still-fail`). |

The row `held` reads the daemon's line before the broker's event, so a Dispatch that tells the daemon nothing fails at `held`.

## Controls

Plant the fault in product code; do not change the driver or its fixtures.

| Row | Fault | Required failure |
| :--- | :--- | :--- |
| `held` | Make Dispatch's outbox skip each `check.state_changed` event. | No held line comes within 10 seconds of the write; the row fails at `held`. |
