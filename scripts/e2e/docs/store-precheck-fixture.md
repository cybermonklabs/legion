# store-precheck-fixture.sh

- `store-precheck-fixture.sh`

  writes one store that an older release left through its own code paths, as the dump the [store precheck rig](store-precheck.md) restores with `--fixtures`: it builds the release's own code with one driver added, runs the driver against a private PostgreSQL cluster, dumps the store the driver leaves, and reads the dump back

```sh
bash scripts/e2e/store-precheck-fixture.sh <case> \
  --out <directory> \
  [--work <short directory>] \
  [--readback <file>] \
  [--pg-bin /usr/lib/postgresql/18/bin]
```

Tools: `go`, `git`, `tar`, `jq`, `sha256sum`, `od`, and PostgreSQL 18's `initdb`, `pg_ctl`, `postgres`, `psql`, `pg_dump` and `pg_restore`, with `vector` and `pg_textsearch` installed beside them.
It runs no container: the PostgreSQL server and the driver are processes of the run.
It writes nothing in the checkout.
The run exits 0 only when the driver passed, the dump restored, the restored store's boots name the case's project, and the readback equals the earlier one it compares with, if any.

## Inputs

- `<case>` — required

  the store to write, one of the cases below.

- `--out` — required

  the directory that receives `<case>.dump`, `<case>.readback.json`, `<case>.driver.log` and the case's entry in `manifest.json`.
  A run replaces the files of its own case and keeps every other case's files and manifest entry.

- `--work` — optional

  the directory in which the run makes its work directory, `--out` when not given.
  The cluster's socket lies in it, so its path must stay short: the run stops if the socket's directory is 90 characters or longer.
  The run reads no `TMPDIR` of its caller: every program it starts, the Go build and the driver included, gets `TMPDIR` in the work directory.

- `--readback` — optional

  a `<case>.readback.json` of an earlier run to compare with, `<out>/<case>.readback.json` when not given and that file exists.
  The run stops, and leaves the case's dump, readback and manifest entry as they were, unless the new readback equals that file's `readback` value for value.
  It then writes the new readback as `<out>/<case>.readback-rejected.json` and prints the difference.
  To rebuild a case whose readback is meant to change, write it into a new `--out` directory.

- `--pg-bin` — optional

  the directory of PostgreSQL 18's programs.
  Without it, the run takes the directory of the `initdb` on `PATH`, or else `pg_config --bindir`.
  The run stops if that `postgres` is not PostgreSQL 18.

## Cases

Each driver is `scripts/e2e/store-precheck-fixtures/<case>.go.in`, a test file of one package of the producing release.
A driver writes application rows only through the release's own code: its store, supervisor, workflow engine, outbox, HTTP routes and `legion` CLI.
It reads rows only to check the state it made before the dump.

| Case | Producer | Package | Project | What the driver does |
| --- | --- | --- | --- | --- |
| `suspended-claims` | `6ca8f1c4` | `internal/daemon` | `PROOF` | boots the daemon in process, readies three claims of `PROOF-1`, suspends the implementer with the release's `legion claims suspend` and the tester through the controller's grant (`POST /legion/v1/agents/suspend`) |
| `stopped-claim` | `6ca8f1c4` | `internal/daemon` | `PROOF` | boots the daemon in process, readies the architect and the implementer of `PROOF-1`, stops the implementer with the release's `legion claims stop --wait`, then stops the daemon |
| `reported-only` | `6ca8f1c4` | `internal/daemon` | `PROOF` | boots the daemon in process, readies the architect of `PROOF-1`, and has it report its own exit (`POST /legion/v1/claims/exit`), so the supervisor suspends it by `exit` |
| `idle-release-sessions` | `6ca8f1c4` | `internal/daemon` | `PROOF` | releases the idle pods of `PROOF-1` and `PROOF-2` through the daemon's idle release and outbox, with worker events published, so each released claim's session is kept in `issue_release_worker_sessions`; the runtime fails `PROOF-1`'s teardown before it commits and `PROOF-2`'s after it commits |
| `kept-phase-task` | `6ca8f1c4` | `internal/daemon` | `PROOF` | boots the daemon in process with a notice listener for Envoy, queues an implementing start for `PROOF-1`, `PROOF-2` and `PROOF-3` through the release's outbox, then suspends each implementer while it is ready and keeps its phase task: `PROOF-1` with the release's `legion claims suspend`, `PROOF-2` through the controller's grant (`POST /legion/v1/agents/suspend`), and `PROOF-3` with the release's `legion project release`; it waits until the outbox is empty before it stops the daemon |
| `obsolete-holds` | `6ca8f1c4` | `internal/workflow` | `LEGION` | records `LEGION-208` and its child `LEGION-209` at implementing and holds the child through the engine's failure hold |
| `legacy-wait` | `legion-v26.111.1` (`dd5508d2`) | `internal/workflow` | `LEGION` | releases a held retro whose agent is busy, so the engine writes an agent wait at the retro place, then gives the plan a second version |

`idle-release-sessions` leaves one uncommitted idle release with no pod release (`PROOF-1`) and one committed idle release with no pod release (`PROOF-2`).
Each release's teardown row stays queued with the runtime's error, as a release in flight does.
The candidate's `20261225235258` deletes the first mark and the session it kept; the second mark and its session go when `20261225235356` drops the tables.

`kept-phase-task` leaves one suspended claim for each of `operator`, `controller` and `project_release`, each with a pending delivery of its `implementing` task.
The cold check counts the `operator` and `controller` claims as `claim.suspended.kept_phase_task` at `20261225235259`, and the `project_release` claim at `20261225235301`.

## The run

1. It checks that the checkout holds the producing commit, and that a release's tag, where the checkout has it, names that commit.

2. It extracts `git archive <commit>` into a work directory, copies the driver into the package as `zz_store_precheck_fixture_test.go`, and `store-precheck-fixtures/shared/fixture_dump.go.in`, the `fixtureDump` every driver calls to dump its store, as `zz_store_precheck_fixture_dump_test.go` under the driver's own package clause.
   It builds the package's test binary with `go test -c`.
   A case that drives the release's CLI also builds its `legion` with `go build -trimpath`.

3. It starts a private PostgreSQL 18 cluster on a unix socket in the work directory, with `pg_textsearch` preloaded, `vector` and `pg_textsearch` in `template1`, and a `legion_fixture` login role that may create databases.

4. It runs `fixture.test -test.run '^<test>$' -test.v -test.count=1 -test.timeout 45m` in the package's directory, with an environment that keeps only `PATH`, `USER`, `LOGNAME` and `GOMAXPROCS` of the caller's and adds `HOME` and `TMPDIR` in the work directory, `LANG=C.UTF-8` and the driver's own settings.
   `LEGION_TEST_PG_DSN` names the cluster as `legion_fixture`, with no password.
   The driver creates its own database there, as the release's tests do, and dumps it with `pg_dump --format=custom --no-owner --no-privileges` before its test ends and drops it.

5. The run stops unless the binary exited 0, printed `--- PASS: <test>`, and wrote the dump: a test that skips also exits 0.

6. It restores the dump into a fresh database the way the rig does: without the dump's `EXTENSION` entries, into a database made from `template1`, with `pg_restore --exit-on-error`.

7. It reads the restored store back with the case's queries and compares the readback with the earlier one, if any, then writes the readback and adds the case to `manifest.json`.

8. It stops the cluster through `pg_ctl` and checks the postmaster's pid and start time, and removes the work directory, at every exit.

Each build takes about a gigabyte of tree and build cache, so run the cases one at a time.

## Outputs

- `<case>.dump` — the store, `pg_dump -Fc`.

- `<case>.readback.json` — the case, the producing commit, the dump's SHA-256 and size, and `readback`: one array of rows for each query, read from the restored dump.
  `obsolete-holds` runs the checkout's own `packages/daemon/internal/store/obsolete_holds_precheck.sql` as one of its queries.
  `idle-release-sessions` gives, for each release, its kind, role, `committed`, its suspended claims, its pod releases, the rows of `issue_release_worker_sessions`, and its queued rows with their attempts.
  `legacy-wait`'s `guard` gives, for each agent wait, the precheck's guard columns; `beside` is the retro's `run_retros.retro_beside_merge`, false where the retro has no row or the store has no such column.

- `<case>.driver.log` — the driver's `-test.v` output.

- `manifest.json` — `{"cases": [...]}`, one entry for each case, in case order.
  An entry names the dump and its SHA-256, the project, the producing commit, release and tree, the driver, the shared file and this script with their SHA-256, the checkout that ran it, the Go version, each binary with its SHA-256 and the command that built it, the exact command of the run and of the driver, the server's version, the applied `schema_version` set, the readback, the earlier readback it equals (`readback_compared`: the file, its dump's SHA-256 and producing commit, or `null` when the run compared none), the time it was written and the run's seconds.
