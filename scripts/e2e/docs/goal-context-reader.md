# goal-context-reader.sh

This proof reads the root architect's goal context from a real Legion daemon and Dispatch server.
It checks the version of the spec that a person approved, the plan Legion selected, the worker and movement records, and every command the context gives for omitted records.
No model, hosted service, or production credentials are needed.

```sh
systemd-run --user --scope -p TasksMax=1024 -p MemoryMax=24G \
  env LEGION_TEST_PG_DSN='postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable' \
  bash scripts/e2e/goal-context-reader.sh
```

Run this on Linux with Go, Bun, `awk` and `python3` on PATH, and `bun install` already run in the checkout.
`check_jj` fails the run with `FAIL <check>: …` and exit 1 unless the jj the daemon runs, `LEGION_JJ_PATH` where it is set and the `jj` on `PATH` otherwise, is 0.38 or later, read from `jj --version` as the daemon's boot reads it.
Use a loopback PostgreSQL server for tests.
The script starts a broker and creates separate scratch databases for the daemon and Dispatch.
It does not start PostgreSQL.
`LEGION_E2E_NATS_BIN` can name a local `nats-server` binary; otherwise the script builds the version pinned by the checkout.

The Go driver registers two root architect sessions and gives Legion the selected plans through its plan registration route.
It seeds the recorded task history rather than running hundreds of agent turns.
The two reviewers have separate claims: the oldest task's reviewer claim is queued, not working, while its launch is still open, and the next task's reviewer is working.
The fixture gives separate tasks a last step start, a later run end, and a later pull request merge to check which time each line uses.

The Bun driver uses the registered architect's credential to read daemon state.
It reads actual Dispatch approvals and immutable document versions while spec version 4 is unapproved and again after version 5 is approved.
The running plan stays at version 7 even though Dispatch has version 8.
On a second root, which runs the default task, the child still supplies requirement links from its registered plan.
The first plan also cites a requirement that its task does not serve.
The context counts the citation as a link, not as proof that the task serves the requirement.

The proof checks all 300 lines from “Open plan tasks and their state” between the retained prefix and the omitted suffix, as well as all 60 requirement headlines and the 25 unlinked requirements.
The approved version with longer headlines forces a headline cut after all task lines have been removed.
For each cut, the driver calls the architect's actual `read_goal_context` operation using the emitted arguments and compares its ordered answer with the missing fixture records.
It also checks the size of the full context and its capped sections, the links to the full documents, and that no plan body appears.

## Negative controls

Append one of these arguments to the same command.
A control counts only when the script exits 1 with the named assertion on a `CONTROL <name>:` line.
A prerequisite failure, an unexpected pass, or any other failure exits 2.

| Arguments | Expected assertion |
| --- | --- |
| `--control newest-spec` | `approved spec v3 stays in force while v4 is draft` |
| `--control newest-plan` | `open tasks come from selected plan v7, not draft v8` |
| `--control open-launch-worker` | `suspended reviewer on an open launch is not working` |
| `--control default-unlinks` | `default root preserves the child's requirement links` |
| `--control ignore-run-end` | `an open native task's run end is its newest movement` |
| `--control ignore-merge` | `an open native task's own merge is its newest movement` |

Each control changes one input to the production reader after the real routes have returned the fixture.
The assertions are the same as in the normal run.

The normal run ends with `goal context reader e2e: PASS in <n>s` and prints its evidence directory.
Set `GOAL_CONTEXT_READER_EVIDENCE_DIR` to choose that directory.
`proof.log` names each case, prints the context, and records which routes the reader and tool used and how many records each command returned.
The directory also holds `transcript.log`, `daemon.log`, `dispatch.log`, and `nats.log`.
