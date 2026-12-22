# held-merge-close.sh

A child held for its stopped task enters `verifying` when its own pull request merges.
The proof boots the whole daemon and uses a separate child for each case so a passing check, a status echo or a refused write cannot supply evidence for another case.

```sh
LEGION_TEST_PG_DSN='postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable' \
  bash scripts/e2e/held-merge-close.sh     # → "held merge close e2e: PASS in <n>s", exit 0
```

Runs on any Linux host with `go`, `awk` and `python3` (for [`lib/loopback-dsn.py`](./lib/loopback-dsn.md#libloopback-dsnpy)) — no Docker, no cluster, no agent, no GitHub — so a Legion pod, CI and a devbox all run it.
`LEGION_TEST_PG_DSN` is required and names the PostgreSQL the daemon migrates and runs on;
the script starts none.
The DSN's host must be loopback: `prerequisites` refuses one that is not with exit 2, before the driver is built and before the broker starts.
The script starts its own broker from `LEGION_E2E_NATS_BIN` if set, or builds the pinned `nats-server`, as [`parent-waits.sh`](./parent-waits.md#parent-waitssh) does.
The four checks below are [`lib/live-daemon-proof.sh`](./lib/live-daemon-proof.md#liblive-daemon-proofsh)'s, the run `parent-waits.sh` makes too.

| check | what it holds |
| :--- | :--- |
| `prerequisites` | `LEGION_TEST_PG_DSN` is set (the DSN itself is not printed), `go`, `awk` and `python3` are on PATH, the DSN names a loopback host ([`lib/loopback-dsn.sh`](./lib/loopback-dsn.md#libloopback-dsnsh)'s `require_loopback_dsn` reads it, and a host that is not `127.0.0.1`, `localhost` or `::1` ends the run with exit 2 before the driver is built), and a `nats-server` is named or built |
| `broker` | that `nats-server`, with JetStream, listening on a loopback address of the run's own and ready |
| `driver` | a test binary of `TestHeldMergeCloseLive` (`internal/daemon/held_merge_close_live_test.go`, `-tags e2e`) |
| `proof` | the five scenarios below, each a subtest on its own child; `FAIL <subtest> at <assertion>` names the first failed assertion of a scenario without stopping the rest |

The root is implementing with its design gate approved and its pull request open against `main`.
Its architect registers and reports ready through the daemon's HTTP API.
The driver waits until the daemon has read the running issues' links on boot; a merge cannot advance an issue before that read.
Each of the five children starts held from `admitted` for a stopped task (`holdReason: task-stopped`), at `todo`, in generation 1, with no slot.
Each has one task on its own issue branch and no pull request until GitHub's opening event arrives.
The merge event carries the merge commit and GitHub's `merged_at`.

The project's production checks are off so the child's Verification document alone decides whether it closes.
The Dispatch stand-in answers with one `after_merge` check against `main` at the child's merge commit: b's check has a pass and the others have no result.
Because the stand-in does not publish echoes, the driver waits for the child's outbox status rows to drain, then publishes the writes it recorded in order as Dispatch events from the daemon's own session (`legion-daemon:<project>`).
A write caused by an echo is echoed in turn.
The driver uses `GET /legion/v1/state` and the stand-in for state and Dispatch writes; it reads the store for processed events and outbox status rows because the API does not expose them.

| subtest | driven by | read back as |
| :--- | :--- | :--- |
| `a-the-merge-stands-the-held-child-in-verifying` | open the child's pull request, confirm it is still held, then send its merge before any Dispatch echo | the pull request is recorded merged; the child is in `verifying` at `testing` in generation 1 and `closeWait.since` equals the merge time |
| `b-a-child-whose-check-passes-closes-on-its-checks` | merge a held child whose check passes, then deliver the echoes | the child reaches `done`, the daemon's last status write is `done`, and after the echoes the child stays `done` at generation 1 for three seconds |
| `c-a-check-with-no-pass-keeps-it-in-verifying-and-close-wait-md-names-it` | merge a held child whose check has no result | the latest `close-wait.md` upload names the check; for three seconds the child stays in `verifying` at `testing` and generation 1 with no `done` write |
| `e-the-echoes-of-the-daemons-status-writes-leave-it-in-verifying` | merge a held child whose check has no result, then deliver at least one status echo | for three seconds after the echoes the child stays in `verifying` at `testing` and generation 1, and Dispatch shows `testing` |
| `g-a-refused-first-status-write-still-leaves-dispatch-at-testing` | open the held child's pull request, arm a single `409 ISSUE_CHANGED` refusal, then send the merge and echo the writes the stand-in accepts | the stand-in made the refusal; after the retry and echoes Dispatch shows `testing` and the child remains in `verifying` at generation 1 |

The proof runs the daemon and its store, consumers and outbox with a real PostgreSQL server and `nats-server`.
The shared fixtures stand in for the Dispatch and GitHub HTTP endpoints and the Envoy listener; the fake worker runtime provisions the workspaces without starting agents.
Scenario g's stand-in refuses the fenced status write without applying it, as Dispatch does when a non-status edit overtakes the write's read.
Set `HELD_MERGE_CLOSE_EVIDENCE_DIR` to keep the transcript, broker and daemon logs, and `proof.log` at a known path; otherwise the script prints the fresh evidence directory it created.

## Negative controls

Run the same script and driver on two separate scratch checkouts, with one daemon fault in each.
Each run must exit nonzero and `proof.log` must name the specified assertion, not a prerequisite, wait or read failure.

- In `packages/daemon/internal/workflow/pullrequest.go`, change `closeMerged` to return `nil, nil` when `!s.awaitsMerge()` instead of taking `stoppedChildMergeScope`.
  The merge is recorded but the child stays held, so the five scenarios fail at `a-verifying`, `b-moved`, `c-verifying`, `e-verifying` and `g-verifying`.

- In `packages/daemon/internal/daemon/outbox.go`, invert the `read.Status != payload.ObservedStatus` comparison in `writeStatus` after the `ISSUE_CHANGED` reread.
  The status still observed is `todo`, so the daemon finishes the refused row without retrying and g fails at `g-dispatch-shows-testing`.
  Scenarios a, b, c and e do not force that refusal.

Scenario d expected the merge alone to leave the child held, the opposite of the contract that a checks.
Scenario f and the controls that queued a stale set-back before e's echoes or let the architect's `done` stand in f have no corresponding daemon path: Dispatch refuses an architect's request to close the child, so the daemon has no such event to set back.
