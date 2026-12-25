# conflict-merger.sh

A confirmed conflict does not stop accepting or retro.
The ordinary merger task handles it.
No other role gets a merge request, and the merger's update does not reopen review.

```sh
LEGION_TEST_PG_DSN=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
  bash scripts/e2e/conflict-merger.sh
```

The script runs `TestAConflictPastTheReviewIsTheMergersLive` with `-tags e2e`.
It needs a loopback PostgreSQL server, Go, Git, jj, awk and Python.
It starts its own NATS broker, or uses the binary named by `LEGION_E2E_NATS_BIN`.

| Step | What the driver observes |
| --- | --- |
| `step1-a-conflict-in-accepting-is-recorded-and-tells-the-architect` | Two conflicting reads confirm the head. The architect receives one conflict notice. The issue remains in accepting. |
| `step2-sign-off-and-retro-start-the-ordinary-merger-task` | Sign-off and retro advance the issue to merging and start the merger. The daemon does not send another merge request. |
| `step3-the-mergers-push-clears-the-conflict-without-reopening-review` | GitHub reports the updated head mergeable. The issue remains in merging and the reviewer receives no new task. |
| `step4-a-red-check-in-merging-reaches-the-merger-and-not-the-implementer` | The merger and architect receive the failed check. The implementer does not. |
| `step5-githubs-merge-moves-the-issue-to-verifying-and-its-checks-close-it-which-never-entered-implementing` | GitHub reports the merge. The issue moves to verifying and then done. It does not return to implementing. |

The driver uses the daemon's HTTP routes, worker stream and GitHub event handlers with test stand-ins for external services.
The driver checks that the daemon schedules confirmation one minute after the first GitHub read.
It then moves the recorded first-read time and that confirmation's due time back together, and lets the live executor reread GitHub.
After the move into merging and after the failed check, the driver counts role messages once their outbox rows finish.
`CONFLICT_MERGER_EVIDENCE_DIR` keeps the driver transcript, NATS log and daemon log.
