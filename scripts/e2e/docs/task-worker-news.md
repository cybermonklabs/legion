# Task worker approval notices

The live proof runs the daemon against real Dispatch and Envoy listener processes and a JetStream broker started for the run.
Claude Envoy registers the worker sessions and delivers their notices to the fixture inbox.
The command-based cases start workers through the launcher and read the exact task binding with `dispatch task start`.
They check that an approval sends neither a ready-task notice nor an Agent Client Protocol (ACP) prompt.

| Script mode | Go test selector | What it checks |
| --- | --- | --- |
| `approval` (default) | `TestATaskWorkerIsToldANewApprovalLive` | The planner receives version 2 and is retired after its report. Dispatch reads the original listener receipt after retirement, including recovery when an older listener initially refuses the read with HTTP 405. The later implementer receives version 3, then receives version 4 after a daemon restart. |
| `command-mode` | `TestATaskWorkerIsToldANewApprovalByCommandLive` | The same approval sequence exercises the launcher, real Claude Envoy registration and `dispatch task start`. Each worker reads its own task, and a different worker's credential is refused. |
| `missed-notice` | `TestATaskWorkerCatchesUpAfterAMissedNoticeLive` | The fixture holds the original version 5 intent before its first send and ages it past the retry deadline. After the relay records that untried intent as failed and the daemon restarts, the same launch receives a distinct version 5 notice based on its last credited version, 4. |
| `lost-reply` | `TestATaskWorkerCatchesUpAfterALostNoticeReplyLive` | The real listener stores the version 5 notice and the proxy drops its HTTP reply. The proof ages Dispatch's original delivery intent past the retry deadline while JetStream still holds the envelope. Dispatch uses `PUT` to recover and settle the original listener receipt. The daemon restarts and credits version 5 from that receipt, then version 6, with one envelope for each. |

The relay can recover the original envelope after Dispatch's retry deadline. JetStream retains the receipt for 72 hours from publication.
A confirmed original credits its version. If the relay never tried the original, a new key lets the active binding catch up.
When the listener reports that it no longer holds the receipt, the catch-up says that it may repeat the same approval.
HTTP 405 from a listener without the receipt route leaves the delivery unresolved.

## Run on the build cluster

Use a pushed commit that contains the proof. The remote runner supplies the PostgreSQL sidecar through `LEGION_TEST_PG_DSN`.

```sh
"$LEGION_REMOTE_TEST" --ref "$commit" --class build-nosandbox-spot \
  --artifacts /work/out/task-worker-news \
  --sh '/work/bin/rt-npm-cache bun install --frozen-lockfile &&
    for mode in approval command-mode missed-notice lost-reply; do
      TASK_WORKER_NEWS_EVIDENCE_DIR="/work/out/task-worker-news/$mode" \
        bash scripts/e2e/task-worker-news.sh "$mode" || exit "$?"
    done'
```

Each invocation runs one exact selector with `-tags e2e`.
It writes `proof.log`, `daemon.log`, `nats.log` and `transcript.log` to `TASK_WORKER_NEWS_EVIDENCE_DIR` and requires the selected Go test's `PASS` line.
For the prerequisites of the shell driver, see [handoff-records.sh](handoff-records.md#handoff-recordssh).

To run either registration control, set `TASK_WORKER_NEWS_DISABLE_REGISTRATION=planner` or `TASK_WORKER_NEWS_DISABLE_REGISTRATION=implementer` inside the remote command before `bash scripts/e2e/task-worker-news.sh command-mode`.
The test should fail waiting for real Claude Envoy registration for the named worker.
