# merge-wait-readable.sh

This driver runs an approved review through the daemon's API and Dispatch check events through the daemon's JetStream consumer.
It reads the issue through `GET /legion/v1/state` after each change and observes CI settlement messages on the architect's role topic.
GitHub keeps reporting a merge hold on the reviewed pull request.

```sh
LEGION_TEST_PG_DSN=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
  bash scripts/e2e/merge-wait-readable.sh
```

Runs on any Linux host with `go`, `git`, `jj` 0.38 or later (the daemon's boot refuses to start without them), `awk` and `python3` (for [`lib/loopback-dsn.py`](./lib/loopback-dsn.md#libloopback-dsnpy)) — no Docker, no cluster, no agent — so a Legion pod, CI and a devbox all run it.
`LEGION_TEST_PG_DSN` is required and names the PostgreSQL the daemon migrates and runs on;
the script starts none.
The DSN's host must be loopback: `prerequisites` refuses one that is not with exit 2, before the driver is built and before the broker starts.
The broker is the run's own, as for [`conflict-no-takeover.sh`](./conflict-no-takeover.md#conflict-no-takeoversh).
The runner builds `TestApprovedReviewUsesDispatchCheckStatesLive` from `internal/daemon/merge_wait_readable_live_test.go` with the `e2e` build tag.
It uses the shared [`live-daemon-proof.sh`](./lib/live-daemon-proof.md#liblive-daemon-proofsh) runner, with an optional `LEGION_E2E_NATS_BIN` pointing to a local `nats-server`.

- The reviewer approves through `POST /legion/v1/reviews/submit` and a pending Dispatch check leaves the issue reviewing.
- A push changes the head. The reviewer approves the new head, and a Dispatch pass of the former head leaves the new round open.
- A Dispatch pass of the current head moves the issue to accepting before GitHub sends a check settlement.
- Repeated Dispatch evidence and two GitHub settlements leave the architect with one settlement notice on the current head.
- A request for changes sends a separate issue back to implementing. The issue with a closed pull request stays in reviewing.

The driver seeds the issues, pull requests and reviewer claims.
The fake runtime starts the claims, the GitHub HTTP stand-in receives reviews, and the Dispatch stand-in supplies events.
The daemon runs its actual API, store, workflow and durable consumers.
`MERGE_WAIT_READABLE_EVIDENCE_DIR` keeps the driver transcript and the daemon and broker logs.
By default the runner keeps them in a new directory under `TMPDIR`.
