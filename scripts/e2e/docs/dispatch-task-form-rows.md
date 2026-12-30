# dispatch-task-form-rows.sh

`dispatch-task-form-rows.sh` runs the task-form and drawing rows and the fixture checks that the production check repeats, from the checkout under test against isolated databases.
The Job around it only checks out that commit and invokes this driver.
The deployment supplies the Job's image, resources and result storage; this script creates no Job and takes no deployment credential.

## What it runs

- `bun install --frozen-lockfile` at the repository root.

- For browser rows, the contracts and web builds and `bunx playwright install chromium` in `packages/dispatch`.
  `DISPATCH_BUILD` stamps the web build with the checkout's commit.

- For `task-form`, every Chromium row of `e2e/task-form.e2e.ts`: version, block, current and historical count reads, task-box edits, body reads, published writes, live `setMarkdown`, plain-text paste and read-only drawing.
  It also runs the reset row `a reset ends the backend of a reset its row gave up on, then empties the database`, keeping its inventory assertion.

- For `task-form`, nine named task-progress tests in `internal/dispatch/docs` cover recounts, late counts, cancellation, changed versions, bounded transactions and retries after a lock clears.
  It also runs `TestIssueProgressAtAnEarlierCutCountsItsVersionWhateverALaterStampSays` in `internal/dispatch/api/tests/issues` and `TestSeedOnTheSchemaBeforeTheTaskProgressRulesTable` in `cmd/dispatch-seed`.
  `dispatch_task_form_go_rows NAME PACKAGE TEST...` builds one anchored `-run "^(A|B)$"` pattern from the test names and runs `go test -tags testhooks` from `packages/envoy` with `-count=1 -v` and the flags of `scripts/nats-server-stamp.sh`.
  It records `NAME`, requires each named top-level test's own pass line through `lib/go-tests-passed.sh` as `NAME-passed`, and refuses any skip line as `NAME-no-skips`.

- For `drawing`, every Chromium row of `e2e/task-comment-drawing.e2e.ts`, its iPhone inbox-question row, and every row of `e2e/task-comment-drawing.multiprocess.e2e.ts` with two processes of this tree (`DISPATCH_E2E_PROCESSES=2`).

- For `writers`, `gen/compare-writers.ts` in `packages/envoy/internal/dispatch/pmdoc` compares the base and checkout on both the base's fixtures and the checkout's fixtures.
  Both strict checks require a nonempty set of verdicts containing only `equal` or `refused at both`.
  The driver installs the base from a Git archive and compares both builds without changing their writers.
  Each report's `fixtures` is an array of fixture paths, including a single-element array for an explicit `--fixtures`.

- For `go-excerpts`, the four Go API tests `TestEachCutOfATaskFormLeavesOutOnlyWhatItsWholeTextLeavesOut`, `TestACommentRunningToTheCutsEndIsDecidedOnlyOnAProvenWholeText`, `TestTheGraphReadLeavesOutEachTaskFormCommentItsCutOrProvenTextDecides` and `TestBodyGraphExcerptsLogOncePerReadWithoutWholeTexts` run against real Postgres.
  Two pmdoc tests run beside them: `TestATaskFormReadingReadsTheCompleteParseAndNoneTheGuardStopped` proves that the display read of a whole text the weighed element limit refuses, or whose table row is wider than its header, shows the list as literal text, and `TestADefinitionOfTheBoxAfterATaskReadsAsNoLink` logs Go's reading of a `[x]: /url` and a `[ ]: /url` definition after a task.
  Each passed-check requires all its tests to pass and none to skip.

`bun e2e/tools/check-slow-rows.ts` reads the task-form, drawing-one and drawing-two Playwright reports.
The selected iPhone row does not decide the whole file's slow markers.
`bun e2e/tools/excerpt-log-lines.ts` reads the drawing-one and drawing-two runs' output, where the server's log lines go, and writes `<report>-server-log.json`: for each event a drawing row's evidence owes under `owed_log`, the server's own lines of that event for the row's nodes, and for each event it names `absent` (a miss where none is owed, both events where a read owes none), the server's lines of that event for each of those nodes that no read of the report owes it for.
For body-mode graph excerpts, it records each observed request's identity and start/end times and checks exactly one excerpt event inside that request's interval for its node, including `node_kind`, `comments` and `hidden`; for such a read it also reads each absent event inside that interval, where another read's owed event does not excuse it.
It consumes each physical server-log record once and fails where a record's request is ambiguous, where a body read has no agreeing event, more than one, or one whose attributes disagree, where another owed event has no agreeing line, where an absent event has a line, and, for drawing-one on a run no `--grep` narrows, where no row owes an event.
The drawing-two run is the multiprocess one, in which both processes serve the head tree (#10993); it owes no excerpt events, so its server log gets the same checks without requiring an owed event.
Each browser command uses one worker, `--max-failures=0` and the list and JSON reporters.
The reset and iPhone calls pass their fixed narrowing pattern as a fourth argument to `dispatch_task_form_playwright`.
With a user-supplied `--grep`, that function intersects both patterns; without a fixed pattern, it passes the user's pattern unchanged.
The browser harness starts and stops its own isolated Postgres from `--pg-bin`; no browser row uses a supplied database or deployed server.

## Inputs and machine

Run on Linux with `go`, `bun` and `bunx`, `git`, `jq`, `tar`, GNU coreutils and findutils, PostgreSQL 18 binaries with `vector` and `pg_textsearch`, and Chromium's system libraries.
The machine needs network access to the public origin and package and browser downloads, and disk for the checkout, caches and builds.
Run builds and browser rows in a build Job rather than an issue pod.

- `--out <dir>` is required and must not already hold `statuses`.
  Prefer a short absolute path outside the checkout, since Postgres's Unix socket has a path-length limit.

- `--rows task-form|drawing|writers|go-excerpts|all` selects the steps above and defaults to `all`.

- `--writers-base <commit>` is required when `--rows` includes writers (`writers` or `all`).
  For a pull request run, pass main at the pull request's merge base; for a production rerun, pass the merge's first parent.
  Selections without writers need no base.

- `--grep <pattern>` narrows browser rows for a control, not the Go or writer checks.
  A narrowed report does not prove that an unselected row ran.

- `--pg-bin <dir>` defaults to `DISPATCH_E2E_PG_BIN`, then `pg_config --bindir`.
  The directory supplies the browser harness's Postgres and the Go checks' private Postgres.

- `DISPATCH_TEST_DATABASE_URL`, when supplied, selects an isolated test server for the Go checks only.
  Otherwise the driver starts its own Postgres with `pg_textsearch.compress_segments=off`, as the browser harness does.
  It records the version, durability settings and segment-compression setting, and stops the server before returning.
  A database supplied through `DISPATCH_TEST_DATABASE_URL` must also run with `pg_textsearch.compress_segments=off`.
  Supply the DSN through the environment, never a command argument or a shared production database.

- `DISPATCH_TASK_FORM_JOB` labels the task-form records and defaults to the output directory's name.
  The driver sets `DISPATCH_TASK_FORM_COMMIT` to `git rev-parse HEAD`, the tested checkout commit.

- `--allow-dirty` permits a recorded pre-push run with uncommitted changes.
  Without it, a dirty checkout or driver that differs from its committed blob is refused.

Both drivers source [`lib/dispatch-driver.sh`](lib/dispatch-driver.md) for checkout evidence, work isolation under `--out/work`, the Playwright command and result copying.
The shared commands keep the worker and reporter flags identical while this driver chooses each project, spec, report path and `results/<name>/` destination.

For a pull request run:

```bash
bash scripts/e2e/dispatch-task-form-rows.sh --out "$TMPDIR/task-form-drawing" \
  --writers-base <main-at-pull-request-merge-base>
```

For a production rerun, replace that base with the merge's first parent.

## Evidence and failure

`driver.txt` records the public repository, repository path, checkout commit, `git rev-parse HEAD:<path>`, `git hash-object <path>`, whether dirty execution was allowed and whether the checkout was modified.
A production check requires matching hashes and no modified checkout; `--allow-dirty` is evidence of a pre-push run, not that proof.
`checkout-status.log` and `inputs.txt` preserve the checkout changes and selected inputs without printing the supplied database DSN.
`inputs.txt` leaves `writers_base` empty when no base was supplied.
For writer runs it also records the resolved base commit as `writers_base_commit`, matching `writers-base-commit.txt`.
Each step writes `<step>.log` and appends `name=exit` to `statuses`.
The driver keeps each Playwright JSON report, copied JSON results, error contexts and traces from `packages/dispatch/e2e/test-results`, both writer reports, the resolved writer-base commit and its work and builds under `--out`.
A report is copied before the next Playwright run can replace its results.

Independent steps continue after failures so their records remain available.
The driver exits `1` if any step failed, including strict checks, passed-checks, slow-row checks or Postgres teardown, and exits `2` for refused inputs or checkout provenance.
A failed row is not converted into a pass or hidden as an expected failure.
The task-form and drawing checks run their respective selections, and the production check runs `all` from the serving commit with the merge's first parent as `--writers-base`.
