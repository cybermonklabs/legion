# composed-trees.sh

This proof checks that two workflow-core applies in different issue trees of one project can run at the same time, but two applies in the same tree run one at a time.
Each check uses a fresh project with two roots, A and B, and a child C under A.
A has two plan tasks so that its own planner can work while C is open.

## Run it

```sh
LEGION_TEST_PG_DSN='postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable' \
  bash scripts/e2e/composed-trees.sh
```

Run from a checkout on a Linux host with Go, Git, Jujutsu (`jj` 0.38 or later), `awk`, Python 3 and `libpq`.
The PostgreSQL server must be on loopback, offer `pgvector`, and let the test role create and drop databases.
The script starts no PostgreSQL server.
It starts the run's own NATS server with JetStream, using `LEGION_E2E_NATS_BIN` when set or building the pinned version otherwise.
To run at a pushed checkout, see the [GitHub-hosted runner guide](github-hosted-runner.md#proof-scripts).
The hosted runner starts this proof only on an explicit dispatch, so a run can test either side of the table split.

## Checks

The driver plays each planner's turn over the daemon's worker stream and sends its completion to `POST /legion/v1/handoff/complete`.
It locks A's planner phase row from a separate PostgreSQL connection and uses `pg_blocking_pids` to wait for A's composed apply to reach the phase write.
That write comes after the composition locks and before commit.
The driver reads the peak from `treelock.Minute` in its own process, where the daemon runs.
A separate database connection reads the completion's processed-event receipt, its workflow-core receipt, and its implementer start.
The handoff document in Dispatch is not a commit receipt: the route writes it before applying the fact.

| Check | Passes when | Fails when |
| --- | --- | --- |
| `same-tree` | With A held, C waits on A's advisory lock in class `1208003`, keyed by the hash of `tree/` followed by A's issue key; neither completion is visible and the peak is 1. On a checkout that takes only the project barrier, C instead waits in the pool's fact gate. | C commits before A is released, C does not wait at the expected lock, or the peak is not 1. |
| `overlap` | With A held and none of its writes visible, B commits its receipts and start, and the peak is 2. | B waits behind A, or B commits without a peak of 2. |

Both checks also require HTTP 200 and exactly one of each receipt and one implementer start per completion after A is released.
The driver reports `judged nothing` if it cannot establish a completion or a wait with a peak reading while A is held.
A checkout that serializes all facts at the pool's gate fails `overlap` with a peak of 1, even though both completions commit after release.
With tree scopes enabled but without the split, B waits on the project's `core_obligation_tables` row instead and the `overlap` check still fails with a peak of 1.

## Real parts and stand-ins

The proof boots the whole daemon against real scratch Dispatch built from the checkout, using the run's NATS server and separate PostgreSQL databases for the daemon and Dispatch.
The package's fake runtime, GitHub and Envoy listener stand-ins replace the agents and external services.
The proof runs no `dispatch` command and calls no deployed service.

`COMPOSED_TREES_EVIDENCE_DIR` names the kept evidence directory; otherwise the script creates and prints a directory under `TMPDIR`.
It keeps `transcript.log`, `nats.log` and `proof.log`, and each check keeps `daemon.log` and `dispatch.log` in its own subdirectory.
