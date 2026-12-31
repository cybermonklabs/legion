# task-worker-news.sh

- `task-worker-news.sh`

  each agent that holds a task of a tree is told of a version of the tree's design that a person approves while the task runs, driven against the real Dispatch server this checkout builds and the whole daemon, on the plan that Dispatch gives a new issue:
  a running planner is told of version 2;
  the implementer that starts after it is told of version 3, and not of version 2, which it started with;
  a second approval of version 2 tells nobody again;
  a version that is approved while the daemon is stopped reaches the implementer after the daemon starts, once;
  No GitHub, no cluster

```sh
LEGION_TEST_PG_DSN=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
  [LEGION_E2E_NATS_BIN=<nats-server>] bash scripts/e2e/task-worker-news.sh     # → "task worker news e2e: PASS in <n>s", exit 0
```

It needs the same host, PostgreSQL and tools as [`handoff-records.sh`](./handoff-records.md#handoff-recordssh), and makes the same four checks.
The driver builds Dispatch and the Envoy listener of the checkout and starts them as [`check-states.sh`](./check-states.md#check-statessh) does, with their events on the run's own broker, so the daemon hears of an approval at once.
The default runs `TestATaskWorkerIsToldANewApprovalLive`.
Pass `missed-notice` to run `TestATaskWorkerCatchesUpAfterAMissedNoticeLive`, which checks that an exhausted delivery recovers after restart in approval order.
Pass `lost-reply` to run `TestATaskWorkerCatchesUpAfterALostNoticeReplyLive`, which checks recovery when Dispatch loses the listener's reply.
All three drivers are in `packages/daemon/internal/daemon/design_news_workers_live_test.go` and use `-tags e2e`.

It seeds nothing in the daemon's store.
A person creates the issue in Dispatch with a spec, gives it the label `legion` and sets it to `todo`.
The daemon admits it under `gates.design: root-issues` and launches its architect, which asks for approval and registers the spec.
Each approval is the person's own review in Dispatch, and each new version is an edit by the architect's session.
Dispatch makes the plan and its tasks, and each worker reports with the credential of its own session.

| step | driven by | read back as |
| :--- | :--- | :--- |
| `a-running-planner-is-told-the-new-version` | version 1 is approved and the planner starts; version 2 is written and approved | no message to the planner before version 2; then the daemon records the approval of version 2, and the planner's session gets one message with version 2, the changed section and the command that reads it |
| `a-later-implementer-is-told-only-what-came-after-its-start` | version 2 is approved again; the planner reports and the implementer starts; version 3 is written and approved | the implementer's session gets one message in all, of version 3; the planner's session gets no second message |
| `an-approval-while-the-daemon-is-down-reaches-the-worker-once` | the daemon stops; version 4 is written and approved; the daemon starts | the implementer's session gets one more message, of version 4; the planner's session gets none |
| `terminal-delivery-restarts-with-the-same-worker-and-notice-key` | version 5 reaches terminal relay failure while the listener is unreachable, then version 6 is approved during the outage and the daemon starts again; the listener stores version 5 and Dispatch loses the reply | the exact launch stays at version 4 through both failed attempts; the next relay records a duplicate receipt for the original version 5 event; JetStream stores one version 5 followed by one version 6, and the same launch records version 6 |

The first three steps use an HTTP stand-in for the listener's send route.
The terminal-delivery step forwards requests to the real listener and controls whether Dispatch can send to it or receive its reply.
It advances the pending intents' timestamps in the fixture database so the real relay can exhaust its retry window within the test.
GitHub is a stand-in too, and the package's fake runtime launches every claim, so no agent runs.
On a daemon that does not tell task workers, the first step fails at the wait for the planner's message, after the daemon recorded the approval.
