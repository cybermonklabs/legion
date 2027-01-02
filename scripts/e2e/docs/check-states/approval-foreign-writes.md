# Dispatch's journal of the Dispatch verification runs it writes

From the checkout root, run:

```sh
LEGION_TEST_PG_DSN='postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable' \
  CHECK_STATES_E2E_CASES=approval-foreign-writes bash scripts/e2e/check-states.sh
```

Use the prerequisites in [`check-states.sh`](../../check-states.sh):
loopback PostgreSQL with `pgvector` and a role that can create databases, and the local build and runtime tools.
The group does not start a tester pane and does not run the `dispatch` command.
The runner builds or takes the driver (`CHECK_STATES_DRIVER`), Dispatch (`CHECK_STATES_DISPATCH_BIN`), and listener (`CHECK_STATES_LISTENER_BIN`).
Use the same driver and listener for the base, the fixed server, and each faulted server; set `CHECK_STATES_DISPATCH_BIN` to the Dispatch binary under test.
Use a fresh `CHECK_STATES_EVIDENCE_DIR` per run.

For now the group holds one row: the journal row of a `Dispatch verification` run Dispatch writes at a merge group commit.
Its rows for other writes come later.

The stack and the members are those of [`approval-merge-groups`](./approval-merge-groups.md):
the merge window and Dispatch's verification writer on `acme/legion`, which keeps a merge queue,
and members that are pull requests of issues without a Legion run, which pass through Dispatch's results and steps routes.
In a run of this group alone, members J1 and J2 are #901 and #902.

- `journal`: J1 and J2 pass, and the queue lists them in two group commits.
  The stand-in takes Dispatch's first create of a `Dispatch verification` run at the group commit of J1 and J2 and answers it 502,
  so the run exists on GitHub and its writer is not told so (`group-create-taken`).
  The driver restarts Dispatch.
  Dispatch's journal (`check_run_verdicts`, check name `Dispatch verification`) then holds a row at that group commit
  that names the run GitHub holds and its conclusion (`journal-row`).
  The row's `decision_revision`, `app_id`, `posted_at` and `confirmed` are reported.
  30 seconds after the row appears, GitHub holds one run at the group commit, from one create (`one-run`).

## Controls

Run the unchanged group first against the fixed server.
Apply the following change to production code alone in a separate scratch build.
Reuse the unchanged driver and fixtures.
The listed assertion must fail; a setup failure or a failure only in another row is not evidence.

- `journal` / `journal-row`: For the posts that `(*Writer).drainGroups` (`packages/envoy/internal/dispatch/verification/writer_groups.go`) hands to `w.publish` (`writer_publish.go`), make the window's CheckPublisher post the run to GitHub but skip its journal row, neither inserting nor updating `check_run_verdicts`.
  The journal holds no row at the group commit.
