# Serial-less completion

Run `LEGION_OMP_PATH=/path/to/omp CHECK_STATES_E2E_CASES=serial-less-completion bash scripts/e2e/check-states.sh`.
The group uses the real Dispatch server, the listener, the daemon and its migrations, a run-owned database and broker, and the GitHub stand-in.
Three of its testers are real Oh My Pi processes under `legion worker-shim`, each with a scripted model stand-in of its own (the tester pane); the pane checks what it runs as [`dispatch-tells.md`](./dispatch-tells.md) says.
The fourth is the driver itself, registered over the daemon's own routes on this build's plugin contract, which posts its completion to the daemon's route as the `legion` tool posts one.
Each row has its own issues, filed in `acme/widgets`, none of whose pull requests opens at Dispatch.
Every test record carries no check states serial, as every test record this Dispatch writes holds it, so the tester's verdict decides the move.
The last row stops the daemon, so the group runs after every other case.

| Row | Input | Assertions |
| :--- | :--- | :--- |
| `refusal` | On the first issue the driver's tester sends the completion with no verdict, then with the verdict pass; on the second the pane's tool sends the same two completions in one turn. | The driver's first completion is answered 400 `TESTER_VERDICT_REQUIRED` (`refused`); the pane's is too, and the tool relays it (`pane-refused`); neither records anything: the tester's row holds no completion, no completion key is processed, the architect is told nothing and Dispatch holds no test record (`records-nothing`); each completion with the verdict pass is taken (`taken`), the issue moves to reviewing within 10 seconds (`moves`, `moves-within`), the answer names no `VERDICT_NOT_TAKEN` (`no-notice`), the tester's row holds the test record the daemon wrote, the head, the verdict and no serial (`row-holds`), and Dispatch holds no state or set of the issue (`no-state`). |
| `resend` | Leave what the release before left of a completion it took: its key in the daemon's processed events and the test record the daemon wrote under that key's Idempotency-Key; the pane's tool sends that completion, with no handoff id or version. | The daemon answers 409 `HANDOFF_ALREADY_RECORDED` by the stored key and the tool relays it (`already-recorded`); the issue stays in testing, the tester's row holds no completion, only that key is processed and the architect is told nothing (`records-nothing`); Dispatch's one test record is the one written before, at its version (`not-rewritten`). |
| `rollback` | The pane's tool completes with the verdict pass; the daemon stops; the way back each migration of this release carries runs, newest first; then the roll-forward's `Migrate`. | The issue moves to reviewing and the tester's row holds the completion, the verdict and no serial (`moved`); after the ways back the issue stands in reviewing, the row keeps its completion and its verdict, and `phases.states_serial`, `check_state_serials`, `check_state_through` and each migration's version row are gone (`kept`); after the roll-forward the row is the same, with no serial (`rolled-forward`). |

In each row no phase-finished notice of the tester holds the key `verdict` (`no-verdict`).

The key the release before gave a completion is the key this build's route gives it, read from the daemon's store as the route reads it: the issue, its tree's run, its generation, the run and entry the claim serves, the role, the phase of the claim's run, that run's task and the task's pass, the commit and the verdict.

## Controls

Plant each fault alone in product code; do not change the driver or its fixtures.

| Row | Fault | Required failure |
| :--- | :--- | :--- |
| `refusal` | Read an absent check states serial as 0 (`internal/dispatch/wire.go`). | The completion with the verdict pass is taken as one the check states decide, and no state moves the issue; the row fails at `moves`, and `rollback` fails at `moved` for the same reason. |
| `refusal` | Take a tester's completion with no verdict (`internal/api/handoff.go`, its `TESTER_VERDICT_REQUIRED` refusal). | The driver's completion with no verdict is not refused; the row fails at `refused`. |
| `resend` | Key a completion without its verdict (`internal/api/handoff.go`, `answerCompletion`'s `keyAt`), so the key the release before stored is not found; dropping only the route's early answer to a processed key is no control, since the intake's apply finds the key processed too and the route answers `HANDOFF_ALREADY_RECORDED` all the same. | The completion sent again is taken as a new one; the row fails at `already-recorded`. |
