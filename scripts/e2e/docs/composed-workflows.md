# composed-workflows.sh

This proof checks the issue scalar's reader release through real Dispatch, the full daemon, the real `dispatch` CLI and local Git, and Dispatch's canonical-work routes through two real Dispatch processes on one database.
The default selects the available `readers` and `index` cases.

Run this proof in CI or a build Job, not in an issue pod:

```sh
bash scripts/e2e/composed-workflows.sh --cases readers,index --evidence-dir DIR
bash scripts/e2e/composed-workflows.sh --control remove-issue --cases readers --evidence-dir DIR
bash scripts/e2e/composed-workflows.sh --control drop-client-issue --cases readers --evidence-dir DIR
bash scripts/e2e/composed-workflows.sh --control remove-reservation-uniqueness --cases index --evidence-dir DIR
bash scripts/e2e/composed-workflows.sh --control remove-expected-revision --cases index --evidence-dir DIR
bash scripts/e2e/composed-workflows.sh \
  --capture-writer 4803fa099a4d9cf439f8814daa4d8f76bdf4ff65 \
  --forms ordinary-child,held-parent --evidence-dir DIR
```

The hosted registry invokes the script without arguments and gives it `COMPOSED_WORKFLOWS_EVIDENCE_DIR`.
The existing `dispatch_only` route makes a manual `e2e.yaml` run test the exact branch head, not a synthetic merge.
The `e2e` label and nightly runs exclude it.

The proof needs Go, Bun after `bun install`, git, jj, jq, tar, awk, python3 and libpq.
`LEGION_TEST_PG_DSN` must name an isolated loopback PostgreSQL server with pgvector and permission to create and drop databases.
Pinned writer capture also needs a `pg_dump` compatible with that PostgreSQL server.
The proof starts no database.
The shared [live-daemon harness](lib/live-daemon-proof.md#liblive-daemon-proofsh) starts NATS, using `LEGION_E2E_NATS_BIN` when supplied.
The index case also runs the real secrets broker (`ciphertest.NewRig`), whose store the script puts on the same server by setting `BROKER_TEST_DATABASE_URL` to `LEGION_TEST_PG_DSN`.
Only agents/runtime, the external listener and GitHub's external API have substitutes.
Repository operations use `githubtest.GitRepository` and real Git.
The public-admission fixture boots the full daemon without seeded issue, claim or progress rows.

The stable case names are `readers,index,identity,needs,unplanned-takeover,handover,subset,upgrade,views,child-wait-defaults,disposition`.
Only `readers` and `index` are implemented in this release.
A requested unknown, unavailable, duplicate, skipped, unmatched or incomplete case fails rather than reporting a partial pass.
Each available case is one `TestComposedWorkflowsLive` subtest.
The shared run reads the top-level test's line with [lib/go-tests-passed.sh](lib/go-tests-passed.md), and the script makes it in a subshell, as the subshell's last command.
The script then reads each named case's line the same way, and its completion record, in its own `cases` check.
Its last line is `composed workflows cases: PASS …`, or `FAIL at <check>` (for a writer capture, `composed workflow writer capture cases`).

The previous Dispatch build creates and migrates the reader case's database.
The production build migrates it forward before the case's first step.
The `issue` attribute is readable at schema 17 and creatable at schema 18.
The reader case first refuses a new issue attribute at schema 17.
It restarts the same production server with the existing `DISPATCH_TEST_HOOKS=1` and `DISPATCH_TEST_CREATE_STAGED=1` hooks to model the later document writer.
It then restarts without those hooks.
The evidence records that test writer separately from unchanged production writer captures.
The reader preserves the exact `issue` kind and value, `steps`, text and ids through actual HTTP version blocks, the daemon's client and CLI listing.
Public admission creates the owner.
The real `register_plan` handler then refuses the retained declaration without starting the child.

Before any restart to the previous build, the previous producer's unchanged `dispatch doc-read` reads that version from the current server.
It reads both markdown and `--blocks`.
The previous daemon's `PlanDocument` also reads that version from the current server.
The CLI prints the task block exactly as the current version handler rendered it and lists `child plan_task`.
The previous daemon client's decoded attributes equal the handler's answer and the current client's read, including `issue` and `steps`.
The previous Dispatch build and its CLI then refuse the new stored document with `DOC_NEWER_CONTENT`.
The handler fixture producer separately exercises manifests 16, 17 and 18 with real document services.

The index case runs Dispatch's canonical-work routes on two processes of the build under test, A and B, which serve one database on ports and homes of their own.
The previous Dispatch build creates and migrates that database, and A migrates it forward at its first start.
A and B each run with `DISPATCH_CANONICAL_WORKFLOWS_ENABLED=true`, which a deployed Dispatch does not set by default, and write their logs to `index-dispatch-a.log` and `index-dispatch-b.log`.
Every Dispatch process of the case, of both builds and at every start, carries one `DISPATCH_SIGNING_KEY` of the case's own, since a process whose signing keys a live server process does not share refuses to start, and one with none signs with a key of its own home's data dir.
The public-admission rig's daemon boots against A, logging to `index-daemon.log`, admits the parent issue `EXAMPLE-1` and registers its owner's plan, which it writes onto Dispatch at the run's first step.
The case then stops the daemon, whose part is done, and creates the child `EXAMPLE-2`, the plan task's view.
No row of a canonical or plan table is written with SQL.

Each canonical write authenticates as a deployed source daemon's does under `dispatch_token_broker`.
The broker rig of [`dispatch-broker.sh`](dispatch-broker.md) trades its `DaemonExchangeAccount`'s pod identity for a DPoP-bound token of the session `legion-daemon:EXAMPLE` that holds `legion-status`, and the daemon's own client presents it to A and B, which read it back at that broker.
The scratch server's shared agent token proves no session, and Dispatch refuses a canonical write from a credential that proves none.
That session is the daemon's of the project `EXAMPLE`, so the case's issues are that project's and the plan names that session as its writer.

A race is held at a transaction barrier.
A transaction of the test's own takes the owner advisory locks of `EXAMPLE-1`, `EXAMPLE-2` and the project with Dispatch's own statement, which every canonical write takes before it reads what it decides on (`writeCanonical`, `store.LockOwners`).
The barrier lets go only once each request's backend waits on a lock in `pg_locks` behind it, read by the backend's process (`PGAPPNAME`, `composed-index-a` or `composed-index-b`) and its owner-lock statement.

The index case's rows:

- `capability`: A and B grant the daemon's capability read entry, protocol version 1 with entry on.

- `selection-race`: two selections of the plan's workflow at composition revision 0, one through A and one through B, meet at the barrier.
  Exactly one commits, the other answers `409 WORK_REVISION_CONFLICT`, and A and B read the winner's selection alone, at revision 1.

- `reservation-race`: a selection binds the plan's task to the child under a manager.
  Two workers' acquisitions of the task's execution reservation at revision 0 meet at the barrier: exactly one commits, and the other answers `409 WORK_REVISION_CONFLICT`, since Dispatch compares the expected revision before it reads whether a reservation is live.
  Two more acquisitions at the held revision then meet at the barrier, and both answer `409 WORK_RESERVATION_CONFLICT`.
  Exactly one execution reservation is live throughout.

- `kill-before-commit`: the manager's keyed acquisition of the task's management reservation goes to A while the barrier holds.
  Once A's backend waits behind it, A is killed with SIGKILL, its backend is ended and gone, and only then does the barrier let go.
  B reads the operation as `404 WORK_NOT_FOUND`, the state is unchanged, and the same operation through B under a fresh key commits once.

- `kill-after-commit`: a keyed consumption of the execution reservation goes to A, whose answer nobody reads.
  Once B reads the operation as committed, A is killed.
  B answers the same receipt by the operation's id, the same key through B answers the stored receipt, and the state is the state after one commit.

- `refusal`: a selection at a stale revision answers `409 WORK_REVISION_CONFLICT`, and another project's session, whose token proves it but makes it no source of the task, answers `403 WORK_UNAUTHORIZED`.
  The selection, the bindings, the management and execution reservations and the child's view are unchanged on A and B.

- `old-server`: A and B stop, and the previous release's Dispatch serves the database with the case's signing key alone of its settings.
  A canonical write is refused before it changes anything, and its status and body are recorded.
  The issue, the plan document's version, the steps and the results answer through its `/api/v1` routes as the build under test answered them.
  The daemon's capability read grants no entry there, and its guard sends no write.
  The build under test then serves again, and the state is the one before the row.

After each row the case reads `GET /api/v2/issues/{key}/work` of both issues through A and B, requires one state, and compares it with the state the row expects.
Each row writes `index-<row>.json`: every request and answer of the daemon's clients in the row, with no header but the Idempotency-Key and the replay mark, the state after the row, and the row's facts.
`index-complete.json` records the case, `complete: true` and one entry per row, and is written only once every row passed.
A race that a second write wins prints `index selection race: second winner` or `index reservation race: second winner`, and a selection no one write made prints `index selection race: partial selection`; the case then fails.

`producer-manifest.json` records production and harness revisions, the command, and the shared test harness's path and hash (`harness_file`, `harness_file_sha256`).
It records these for both reader and capture runs.
It also records the previous readers with their overlay's path, hash and build command.
The evidence holds sanitized HTTP envelopes, version blocks, CLI output, actual process logs and each case's completion record.
Pinned captures include consistent-snapshot daemon and Dispatch database dumps and their SHA-256 records as full runtime evidence.
Those dumps stay outside the repository.
The dump harness removes pgx pool settings through `testdb.DatabaseURL`.
It uses the [loopback guard](lib/loopback-dsn.md)'s libpq parser to populate the private `PG*` environment.
Connection strings and passwords appear in neither process arguments nor dump diagnostics.

Copy only the small sanitized captures and their producer records into [`packages/contracts/fixtures/composed-workflows/`](../../../packages/contracts/fixtures/composed-workflows/):

- Reader files go in `readers/`.

- Index files go in `index/`.

- Pinned-producer files go in `capture/`.

Keep `producer-manifest.json` and `producer-archive.sha256` beside each set.
Preserve the run's bytes.
Biome excludes this directory.
Keep logs, dumps and installed source archives out of the repository.
The pinned capture overlays one `_test.go` harness on the producer's archive.
It changes no production source or generated code.
It accepts only the two forms that producer can write, never owner/part or multi-task states.
The reader case adds only `packages/daemon/internal/dispatch/composed_previous_reader_test.go` to the previous archive, after building its Dispatch.
This overlay compiles that release's `PlanDocument` as a test binary.
The controls apply one patch to a disposable copy of the committed head, and each requires its fixed assertion text in the run's output.
`remove-issue` and `drop-client-issue` require the reader case's value or creatability assertion.
`remove-reservation-uniqueness` removes the migration's unique live-reservation index and the in-transaction check that no reservation is live, and requires `index reservation race: second winner`.
`remove-expected-revision` removes the selection's comparison of its expected composition revision, and requires `index selection race: second winner`.
A control whose `--cases` leave out its own case, `readers` for the first two and `index` for the other two, is refused with exit status 2 before its copy is made.
`control-source.sha256` holds the patch's hash and one line for each file the patch changes.
A build failure is not a successful control.
Before it applies the patch, the control gives that copy node_modules of its own with `bun install --frozen-lockfile`.
