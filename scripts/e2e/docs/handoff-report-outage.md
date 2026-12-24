# handoff-report-outage.sh

Run the real Oh My Pi `legion handoff_complete` tool with the Legion daemon, Dispatch, PostgreSQL and NATS on the [single-node live rig](../../../packages/daemon/internal/daemon/RIG.md).
The model is scripted, and GitHub is a stand-in; neither accepts a completion or writes a receipt.

```sh
LEGION_OMP_PATH=/opt/omp/bin/omp \
  LEGION_TEST_PG_DSN='postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable' \
  bash scripts/e2e/handoff-report-outage.sh
```

Use the [live rig prerequisites](lib/live-rig.md), including a private loopback PostgreSQL with the extensions and privileges scratch Dispatch uses.
The rig needs Git and jj for the worker's local workspace and origin, plus Bun with the checkout's dependencies installed.
It needs no model key and no deployed Dispatch.
The script prints the evidence directory; its named subdirectories hold the daemon and pane logs and the receipts read from `GET /api/v2/issues/{key}/runs/{id}/report`.
The script fails if its test is missing or skipped.

| Driver subtest | What it checks |
| :--- | :--- |
| `outage` | Hold ready until Dispatch acknowledges the implementer's binding, then hold the pane's original turn and stop the daemon. Release one real tool call. Dispatch returns one accepted receipt and writes one handoff and one acceptance event; no tester starts. On restart an unavailable GitHub read leaves the same receipt accepted. Once GitHub answers again, the same receipt becomes applied and the tester takes its task, without another completion call or a second implementation run. |
| `returned-report` | Dispatch accepts the report while the daemon is down. After restart, the daemon sees a different pull request head, returns the receipt and sends the reason and the original task identity to the same session. The worker corrects its report on the same run and launch. A new receipt is applied and the tester starts. |
| `late-binding-in-reused-session` | The tester sends the work back, and the same implementer process and session get a second task. Hold Dispatch's binding reply until the task reaches the model. After the reply, submitting a changed completion with the old identity still targets the old run and is refused. The unbound turn then completes through the legacy route, leaving the old receipt unchanged and no direct receipt for the second run. |
| `in-flight-report-wins-relaunch` | Hold the original pane's report request after receiving it, then kill that exact worker process group. Hold the daemon's retirement request, let Dispatch accept the report, and release retirement. Dispatch returns the standing receipt instead of retiring the launch. The tester starts without a replacement implementer. |

Pass one subtest name to run it alone, for example `bash scripts/e2e/handoff-report-outage.sh outage`.
The test holds actual requests or model turns to establish ordering; it does not infer that nothing happened from a quiet interval.

On an unpatched checkout with only the proof files added, run `bash scripts/e2e/handoff-report-outage.sh --baseline` with the same prerequisites.
This test passes only if the old tool attempts to read its daemon during the outage and returns an unreachable error after its retry budget, with no receipt, handoff or next worker.
A baseline pass is evidence of that refusal, not evidence that outage reporting works.
