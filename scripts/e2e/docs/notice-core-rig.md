# Notice core live proof

[`notice-core-rig.sh`](../notice-core-rig.sh) runs the daemon, listener, NATS, scratch Dispatch and real Oh My Pi panes on loopback.
No model key is needed: the panes use the rig's stand-in model.
The only stand-in on the notice delivery path is a separate HTTP endpoint for the deployment's Pub/Sub alert topic.
The scratch broker issues a project-scoped daemon credential; the listener checks its proof and publishes real take receipts and dead letters.
The driver reads those reports on `notifications.legion.<project>.reports` and checks that the daemon's own intake consumer processed them.

Run on an isolated Linux host with Go, Git, jj 0.38 or later, Bun, awk, tar, Python 3 and the pinned Oh My Pi.
The PostgreSQL login must be able to create databases and use the Dispatch extensions, including pgvector.
Use a clean checkout whose listener supports scoped take receipts and dead letters:

```sh
bun install --frozen-lockfile
LEGION_OMP_PATH=/opt/omp/bin/omp \
  LEGION_TEST_PG_DSN='postgres://user@127.0.0.1:5432/postgres?sslmode=disable' \
  bash scripts/e2e/notice-core-rig.sh
```

`NOTICE_CORE_RIG_EVIDENCE_DIR` selects the evidence directory; otherwise the runner makes one under `TMPDIR`.
The driver writes `notice-listener.log` and the raw scoped report of each row as `notice-report-<row>.json`, beside `proof.log`, `daemon.log` and the pane logs.
`LEGION_E2E_NATS_BIN` can name a prebuilt nats-server.
The entry script takes no arguments.

An off-box build can supply `NOTICE_CORE_RIG_LISTENER_BINARY` and `NOTICE_CORE_RIG_LISTENER_REVISION` together, the executable and its full clean commit.
This permits a separately built head listener even when the daemon is built from a different revision.
The driver checks the binary's Go build metadata rather than accepting the production pin as evidence of receipt support.
See [the live rig library](lib/live-rig.md) for the other prebuilt inputs.

## What the driver reads

1. `an-absent-architect-gets-no-publish`: no claim or queued start, a live controller as a control, and no listener publish of the notice.

2. `its-issue-page-holds-the-message`: one matching issue message within 120 seconds of the raise, read from Dispatch's issue messages route.

3. `the-issue-fallback-settles-once`: the row finishes and a later read still finds only the original issue post.

4. `a-suspended-architect-the-same`: the same three observations for a claim suspended by the operator.

5. `a-running-architect-takes-it-once`: one card in the architect's transcript, a scoped listener receipt, a finished outbox row, and neither an issue post nor an alert.

6. `a-lost-answer-holds-and-is-not-sent-again`: the front closes the connection after the listener accepts the publish.
   The architect's pane is running but temporarily cannot reclaim its Envoy role.
   The real kept copy and the daemon's held row survive another outbox attempt with no second publish.
   The architect's own client then reclaims the role and its real receipt ends the row.

7. `a-dead-letter-moves-it-on`: only this boot uses a two-minute keep.
   The architect's listener role stays unclaimed while the kept copy expires.
   The listener may round the remaining keep down to whole minutes; the driver records the wire value.
   The dead letter must arrive by the two-minute keep plus one five-minute sweep interval, followed by one issue message and no operator alert or controller copy.

8. `no-operator-alerts`: the independently captured alert endpoint received no request for any notice.

9. `the-controller-got-nothing`: no request or stored controller copy matches any of the five notices raised in the proof.

## Negative control

Run separate faults in disposable source copies before you run the unmodified code:

- After the issue write, send an operator alert for that row. The alert capture must fail.
- After the issue write, send an unauthorized copy to the controller. The direct-recipient capture must fail even though Dispatch still holds the message.

Keep the assertions and listener unchanged in both fault runs.
A compile, startup or timeout failure is not that control result.
