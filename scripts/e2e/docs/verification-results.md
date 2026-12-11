# verification-results.sh

- `verification-results.sh`

  a recorded check result says where its commit stands against the commits and branches its check compares with, and the head it is compared with moves with the pull-request events Dispatch takes off the bus, driven over HTTP through the real `envoy-dispatch` against a loopback PostgreSQL the caller names, a NATS of the run's own and the e2e harness's fake GitHub:
  a result is read back under its check;
  a push that moves the pull request's head, published as the normalized `pull_request` envelope, leaves the earlier result at none of the commits the check compares with, and no write of Dispatch's does it, while the result at the new head stands at that head;
  a closed issue takes a result for an `after_merge` check and still refuses a document write 409 `ISSUE_CLOSED`;
  a `default_branch` result stands at the branch for a commit the compare calls `behind` and at no basis for one it calls `diverged`;
  and a result whose issue resolves to a repository the installation lookup does not find is answered unknown, with the unreadable repository as the reason.
  Three more cases run the `dispatch` command as a process against that server.
  The command refuses a bare `-` given to any text flag its help lists but `dispatch artifact --path`, with exit 2 and a line that names the flag's `-file` twin.
  It keeps every other value of a text flag byte for byte.
  Run against a base binary (`DISPATCH_BIN`) or against the command of another tree (`VERIFICATION_RESULTS_E2E_DISPATCH_CLI`), it is the change's negative control

```sh
DATABASE_URL=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
  [DISPATCH_BIN=<envoy-dispatch>] [VERIFICATION_RESULTS_E2E_DISPATCH_CLI=<bin/dispatch.ts>] \
  bash scripts/e2e/verification-results.sh     # → "verification results e2e: PASS in <n>s", exit 0
```

Runs on any Linux host with `go`, `bun`, `curl`, `psql`, `openssl`, `jq` and `python3` with PyYAML — no Docker.
Python's standard library and libpq serve [`lib/loopback-dsn.py`](./lib/loopback-dsn.md#libloopback-dsnpy); PyYAML reads the actual action and captured workflow model.
It proves `comparisonReader` (`packages/envoy/internal/dispatch/api/results_comparison.go`) and `recordPullRequestHead` (`packages/envoy/internal/dispatch/delivery/pull_request_heads.go`) on the wire:
the real `envoy-dispatch` records each result and says where its commit stands against the commits and branches its check compares with, and the head a `before_merge` result is compared with moves only because a pull-request event reached the bus.
Two of its cases prove the rest of that answer:
the bases each check names, read through the `dispatch results` command as well as through the API, and the attribution that decides which issue a pull request's head answers for (`packages/envoy/internal/dispatch/delivery/attribution.go`), the reconcile's re-judging of a stored row included.
Three more cases prove the `dispatch` command itself (`parseCommand` in `packages/envoy-client/src/dispatch-command.ts`).
It refuses a bare `-` given to any text flag its help lists, except `dispatch artifact --path`, whose value names a local file.
It keeps every other value of a text flag byte for byte.

Each item below names an input and its default, then what it means.

- `DATABASE_URL` — required

  a scratch PostgreSQL database with `pgvector` available, on `127.0.0.1`, `localhost` or `::1`: [`lib/loopback-dsn.py`](./lib/loopback-dsn.md#libloopback-dsnpy) asks libpq which host the DSN names, and the run refuses every other answer.
  Create a new database owned by this proof before running it, and drop that database after its processes stop.
  Never pass an inherited shared database or the database named by `OMP_SESSION_SQL_DSN_FILE`.
  The run empties its `public` schema with [`lib/loopback-dsn.sh`](./lib/loopback-dsn.md#libloopback-dsnsh)'s `empty_public_schema` before the server migrates it: every table, view, standalone sequence, routine and type goes, and the extensions stay.
  In a Legion pod, a database that `createdb` makes on the server `LEGION_TEST_PG_DSN` names holds `vector`, so it serves.
  The run leaves its data for inspection.
  The driver uses `VERIFICATION_RESULTS_E2E_DATABASE_URL` for legacy pull-request attribution, the isolated reader-before-create refusal row's temporary staging and reads of persisted target/selection evidence.

- `DISPATCH_BIN` — unset

  a prebuilt `envoy-dispatch` to run; unset, the script builds `./cmd/dispatch` from this checkout's `packages/envoy`

- `VERIFICATION_RESULTS_E2E_DISPATCH_CLI` — unset

  the `bin/dispatch.ts` the driver runs in place of this checkout's `packages/envoy-client/bin/dispatch.ts`.
  The script reads it before it drops the inherited variables, and refuses a value that is not a readable file.
  The script makes the path absolute, because `dash-refused` runs the command in another directory.
  A negative control names the command of another tree here, with no change to the checkout

- `CI_TARGET_FIXTURES` — `packages/envoy/cmd/ci-report/testdata/recorded-run`

  The hosted capture includes `command.txt`, original event metadata, merge parents, `envoy-client/{bep.json,test-results.jsonl,testlogs}` and the tested source's `graph/graph.jsonl`.
  `envoy-client/configs.json` is derived from the captured `graph/units.json` declaration (`flags: []`), not a downloaded runner artifact.
  Its sibling `recorded-selection` holds the genuine selective run's reached files, event/merge identity, base and tested graph.
  An override replays an independent tester capture in the same layout.
  An absent or unreadable input fails; it never means an empty invocation.
  An explicitly empty `test-results.jsonl` and BEP result set can represent an empty invocation.

- `CI_REPORT_BIN` — unset

  A prebuilt real `ci-report`, for a disposable-build negative control or a local run that builds each program under a separate bound.
  Unset, the script builds this checkout's `packages/envoy/cmd/ci-report`.

- `VERIFICATION_RESULTS_E2E_CASE_FILTER` — unset

  An optional case-name regular expression for a named negative control.
  The route probe always runs.
  The driver prints the filter and says that a filtered run is not the full positive proof.
  Leave it unset for acceptance; a filtered run cannot establish that the original cases still pass.
  `^(p1-|target-row-|configuration-|relay-row-)` runs the process target/configuration/relay portion alone.
  Filtering for `target-row-9-missing-named-case` or `target-row-11-legacy-job-only` also runs `p1-genuine-target-report`, whose job/evidence those rows use.
  `configuration-row-12-reader-before-create-refusals` seeds its own reader fixture and can run alone.
  A filter that matches no requested case fails setup; the always-run route probe alone does not make that filter pass.

- `VERIFICATION_RESULTS_E2E_DISPATCH_PORT` — `19061`

  the server's port; refused when something already answers on it

- `VERIFICATION_RESULTS_E2E_ENVOY_PORT` — `19063`

  the fake Envoy listener's port; refused the same way

- `VERIFICATION_RESULTS_E2E_GITHUB_PORT` — `19065`

  the fake GitHub's port; refused the same way, and the three must differ

The script drops every inherited `DISPATCH_*`, `ENVOY_*`, `NATS_*` and `FAKE_*` variable (and `PGHOSTADDR`, `PGSERVICE` and `PGSERVICEFILE`) before it starts anything, so a Legion pane's real listener, Dispatch and NATS credentials reach none of it.
It starts a NATS of its own, the harness's fake Envoy listener, the ordinary comparison/delivery GitHub fake, a proof-owned Actions API/issuer transport and Dispatch.
Only Dispatch trusts the proof CA and uses the issuer's CONNECT proxy; all GitHub reads remain on loopback.
The App key is what makes the delivery intake run at all, and every GitHub call it makes goes to the fake.
The server presents `packages/dispatch/e2e/fake-listener-account-token` as its identity at the fake listener, which checks no bearer, as `packages/dispatch/e2e/run-server.sh` does, since a Dispatch with no identity refuses every send before it calls the listener.
The server also runs its delivery reconcile every two seconds, and its first pass as it starts (`DISPATCH_TEST_HOOKS=1`, `DISPATCH_TEST_DELIVERY_RECONCILE_INTERVAL=2s`, `DISPATCH_TEST_RECONCILE_AT_START=1`), in place of the five minutes a deployment runs it at:
the attribution case waits for one pass to re-judge two stored rows.

The driver, `verification-results.ts`, acts as one session with the agent token (each write naming the session as `actor`) and as the person `alice` through `GET /auth/_dev/signin`.
It also runs the `dispatch` command as a process: the `bin/dispatch.ts` that `VERIFICATION_RESULTS_E2E_DISPATCH_CLI` names, else this checkout's `packages/envoy-client/bin/dispatch.ts`.
The setup line names the command the run uses.
Each run gets `DISPATCH_HOST=omp`, the run's own session, `DISPATCH_URL` and token, and a scratch `HOME`, and the driver gives it a stdin and a working directory when a step needs them.
The bases case reads two of its answers through the command, which is the surface a reviewer reads.
The three cases of a bare `-` drive the command for every step, and judge each step by its exit code and what it printed.
The driver's setup seeds the fake GitHub with two repositories — `acme/verification-live`, whose default branch `main` holds three of the run's commits, and `acme/verification-hidden`, which the installation lookup answers 404 for — sets each as a project's default repository, and waits for the delivery intake to bind its durable, which it does with no `delivery_settings` row; the durable's first bind starts at the stream's next message, so no case publishes an envelope before it.
`acme/verification-live`'s `commits` names every commit a case records at, since the record route asks GitHub whether the repository holds a result's commit and refuses one it does not; the one commit it names nowhere is what the refusal case drives.
`commit_pulls` is empty on purpose:
the record route's read-through asks GitHub which pull requests name a result's commit, so with no answer there the only thing that can teach Dispatch a head is the envelope a case publishes.
`pulls`, what GitHub answers about one pull request, is empty until the attribution case seeds the two its own stored rows name, since one reader alone reads it: the reconcile's refresh of a stored head row.
Each case after the first seeds the issue it drives, with a spec that marks one requirement and a Verification document holding that case's checks.
The seed then gives the run's session the tester role of that issue through `PUT /api/v1/issues/{key}/role-holders`, written as the Legion daemon of the issue's project (`legion-daemon:<PROJECT>`), which the server takes from the agent token because it runs without `DISPATCH_LEGION_STATUS_SCOPE` and its projects record no proven sessions.
Dispatch stores, as a result's role, the role its recording session holds on the issue it is recorded on, so every result the session records there is the tester's, whatever role the call names.
The probe issue of the first case gets no role: its one result is refused, so no role is stored, and a role-holders write in the setup would stop the negative control's run there, before the case it must fail at.

Each item below names a case and how it is driven, then what must hold for it to pass.

- `the-results-route-is-served` — a result naming a check a plain issue does not have

  `400 UNKNOWN_CHECK`, which is the run's first result write.
  A binary that serves no such route answers `404`, and the run stops there, since every later case records a result too

- `a2-record-and-read` — one result recorded against a `before_merge` check, then read back through `GET /api/v1/issues/{key}/results`

  exactly one result under that check, at the commit it was recorded at, with the verdict and the `observed` it carried, and the pull-request body line Dispatch printed for it

- `a4-a-push-moves-the-head` — the pull request's `opened` envelope on `notifications.github.acme.verification-live.pr.7`, a result at that head, then its `synchronize` envelope at a later head, and a result at the new one

  the first result at that head once the envelope has landed, a pass of the check standing from the tester, then the same result at none of the compared commits after the push and no pass standing — with no write of Dispatch's, the reads alone — and the result at the new head standing there again

- `a-fork-pull-request-is-no-basis` — the same pull request published twice, first with its head branch in `stranger/verification-live` and then with its head in `acme/verification-live`, with one result at that head

  the check comparing with nothing while the head is the fork's, for `no_pull_request_or_branch`, and the result standing at that head once the same pull request names a head of this repository

- `a5-a-closed-issue-takes-the-after-merge-result` — the issue closed, then a result for its `after_merge` check, a result for its `before_merge` check, and a document write

  the after-merge result recorded, and `409 ISSUE_CLOSED` for both the before-merge result and the document write

- `a10-a-default-branch-result-follows-the-branch` — one `default_branch` check with a result at a commit the fake's compare calls `behind` and another at a commit it calls `diverged`

  the first at the branch the check compares with, the second at another commit

- `a-result-at-a-commit-the-repository-does-not-hold-is-refused` — a result at a 40-hex commit the fake GitHub was seeded with nowhere, against a `before_merge` check of an issue that resolves to `acme/verification-live`

  `400 RESULT_COMMIT_UNKNOWN`, naming the whole commit and `acme/verification-live`, and no result under that check afterwards

- `an-unreadable-repository-answers-unknown` — a `default_branch` result and a `before_merge` result on an issue whose project's default repository is `acme/verification-hidden`

  both unknown, naming the unreadable repository, and whether a pass of either check stands unknown with them:
  Dispatch can reach no installation token for that repository, so it can say nothing about where either commit stands

- `k-compared-commit-the-bases-each-check-names` — one issue holding a `before_merge`, an `after_merge` and a `default_branch` check, with two open pull requests at the heads A and A2, a merged pull request whose base branch `release/old` the fake holds no commits for, and five results: one at A, one at A2, one at a commit that heads no pull request, and one for each branch check at a commit `main` carries.
  The run reads them through `dispatch results` with no `--at`, with `--at A` and with `--at B` (a commit no result is at), and through `GET /api/v1/issues/{key}/results` and `?at=`, then publishes the `synchronize` envelope that moves A to A3 and reads the first check again.
  Its last read is of an issue whose project's default repository is `acme/verification-hidden`

  the before-merge check naming the head of every pull request of the issue, open and merged, each with its number and the time Dispatch learned it.
  Each result stands at its own pull request's head, which is this case's control:
  a read that named one head alone would leave the result at A2 at another commit and fail here.
  The after-merge check names `release/old` and `main`, and its result stands at `main`, the branch that carries it, named;
  the default-branch check names `main` alone.
  With a commit named, to the command or to the API, every check of the issue compares with that commit and nothing else, the result at A2 reads at another commit, and a named commit no result is at leaves every result there.
  After the event the basis names A3 at the event's own update time, as the pull request's update time and not as a read.
  The unreadable repository is reported as that, with no pass standing, and never as nothing to compare with

- `k-attribution-what-decides-a-pull-request-issue` — five pull requests of one parent and its child: one on `legion/<child>` whose title and body name the parent first and the child second, one whose branch names no issue and whose body names one, one on `legion/<child>` whose URL a person linked to a third issue, one whose branch names no issue, whose title names one issue and whose URL a person linked to another, and two rows the driver stores credited to the parent under attribution rule 1, one open and one merged, which only the reconcile can re-judge

  the branch deciding the first, the body the second, and the person's link the third and the fourth, each row naming the source that decided it (`branch`, `title_body`, `external_link`).
  The child's result stands at its pull request's head, while the parent's check takes none of it and its result at that commit reads at another commit.
  The reconcile moves both stored rows from the parent to the child, the merged one included, and each move appends one `issue.pull_request_attribution_changed` on the parent and one on the child, naming the issue the pull request left, the issue it reached and the source.
  The controls are in the case:
  the second pull request is on a branch that names no issue, so the branch rule swallows no other source;
  the third is on the child's own branch, so the person's link stands above it;
  and the last envelope moves a head without moving its attribution, which appends no event, so an event marks a change and never a pass

- `dash-refused` — one issue with the `before_merge` check `k1`, and eight calls of the command, in order.
  Step 1 is the reported call, `dispatch result --issue <issue> --check k1 --verdict pass --commit <commit> --run - --observed - --negative-control -`, with a here-document on stdin.
  Step 2 gives `--run=-` alone, and step 3 gives `--observed -` with `--dry-run`.
  Step 4 is `dispatch comment --issue <issue> --body -`, and step 5 is `dispatch message --issue <issue> --body -`.
  Step 6 is `dispatch issue --project VRF --title -`.
  Step 7 is the call the refusal of step 1 leads to: `--run-file <file A>`, `--observed-file -` with the here-document, and `--negative-control-file <file B>`.
  Step 8 is `dispatch artifact --issue <issue> --name dash.txt --path -`, in a directory that holds a file named `-`

  step 1 exits 2, prints exactly the first text of R1 of dispatch://INFRA-2618/spec and a line feed, and prints nothing on stderr.
  When step 1 exits 0, the failure names the `run`, `observed` and `negative_control` that `k1` then stores.
  Steps 2 to 5 each exit 2.
  Between the `was not called` line and the `- Example:` line, each prints exactly the one problem line for the flag it gives `-`, and none prints a `- Allowed flags:` line.
  Step 6 exits 2 and prints exactly the second text of that requirement and a line feed.
  The project holds as many issues after step 6 as before it, each count read over every page of `GET /api/v1/issues?project=VRF`.
  After step 6, the issue holds no result, no comment and no message.
  Step 7 exits 0, and `k1` then holds one result, whose `run`, `observed` and `negative_control` equal the bytes of file A, the here-document and file B.
  Step 8 exits 0, and version 1 of `dash.txt`, read through `GET /api/v1/issues/{key}/artifacts/dash-txt/versions/1`, holds the bytes of the file named `-`

- `dash-refused-every-flag` — `dispatch --help`, then `dispatch <command> --help` for each command it lists.
  For each `--X-file <path>` row whose `--X` the help lists with a value other than `<json>`, the case calls `dispatch <command> --X - --dry-run`.
  It leaves out `--path-file` of `dispatch artifact`, because `--path` names a local file to upload

  each call exits 2, and its output holds, as a whole line, the problem line that R1 gives for `--X`.
  The case reads the line as well as the exit code, because a dry run that lacks a required flag also exits 2.
  The case stops at the first call that fails, and names its command, its flag, its exit code and its output.
  It prints each command with the flags it called, then the two counts.
  It fails when it called fewer than 28 commands or fewer than 112 flags

- `values-kept` — one issue with three `before_merge` checks, and five steps.
  Step 1 records a result for the first check with `--run "go test ./internal/workflow/ -run 'AppendOnly|Line|StartWrittenOverAnOwedRow' -count=1"`, with `--observed-file -` fed the two lines `--- PASS: TestAppendOnly (0.00s)` and `ok`, and with `--negative-control "-run 'A|B' with the guard taken out: 2 tests fail"`.
  Step 2 records a result for the second check with `--observed='--- PASS: TestLine (0.00s)'`, and with `--negative-control-file` naming a file that holds the one character `-` and no line feed.
  Step 3 records a result for the third check with `--observed-file -` fed the one character `-` and no line feed, and with `--negative-control` set to the control step 1 sends, because the server refuses a `before_merge` pass that states none.
  Step 4 gives the third check `--observed '--- PASS: TestLine (0.00s)'`, the value as a word of its own.
  Step 5 reads `GET /api/v1/issues/{key}/results`

  steps 1 to 3 each exit 0.
  Step 4 exits 2 and prints the whole line `- --observed needs a value`, as the command did before this change.
  In step 5 each check holds one result.
  Each stored `run`, `observed` and `negative_control` equals byte for byte what its step gave, and the stdin text of step 1 keeps both its line feeds.
  A field that a step did not send reads as the empty string

Every case prints `== <case>`, what it read, and `ok <case>` or `FAIL <case>: <why>`; a summary follows, and any FAIL exits 1.
The work directory under `TMPDIR` holds binaries, process logs and the target proof's runner materializations, raw inputs and sanitized action logs.
A pass removes it; a failure keeps it without the shell-built binaries, NATS store and executable stand-ins.
Every process the run started is stopped on any exit.

**Negative control.**
Built from the pull request's base commit, `cd99d1b266d7`, which serves no `POST /api/v1/issues/{key}/results`, the same run fails at `the-results-route-is-served` and stops there:

```sh
mkdir -p "$TMPDIR/base-src"
git --git-dir=<the checkout's git directory> archive <base commit> packages/envoy | tar -x -C "$TMPDIR/base-src"
go -C "$TMPDIR/base-src/packages/envoy" build -o "$TMPDIR/envoy-dispatch-base" ./cmd/dispatch
DATABASE_URL=… DISPATCH_BIN="$TMPDIR/envoy-dispatch-base" bash scripts/e2e/verification-results.sh
# → FAIL the-results-route-is-served: the record route answers 404 NOT_FOUND, no other case run,
#   exit 1
```

The three cases of a bare `-` take their negative controls from `VERIFICATION_RESULTS_E2E_DISPATCH_CLI`, so the checkout does not change.
For `dash-refused` and `dash-refused-every-flag`, the input names the command of a git worktree of the commit this change starts from:

```sh
git -C <checkout> worktree add --detach "$TMPDIR/<base tree>" <base commit>
(cd "$TMPDIR/<base tree>" && bun install --frozen-lockfile)
DATABASE_URL=… [DISPATCH_BIN=<envoy-dispatch>] \
  VERIFICATION_RESULTS_E2E_DISPATCH_CLI="$TMPDIR/<base tree>/packages/envoy-client/bin/dispatch.ts" \
  bash scripts/e2e/verification-results.sh
# → FAIL dash-refused: step 1: dispatch result … --run - --observed - --negative-control - exited 0,
#   want 2: k1 stores run "-", observed "-", negative_control "-"
# → FAIL dash-refused-every-flag: step <n>: dispatch <command> <flag> - --dry-run exited <code>,
#   want 2: its output holds no problem line for <flag>
#   exit 1
git -C <checkout> worktree remove --force "$TMPDIR/<base tree>"
```

For `values-kept`, the input names the command of a git worktree of this change's head, where the new rule refuses every value that starts with `-` and not the value `-` alone:

```sh
git -C <checkout> worktree add --detach "$TMPDIR/<head tree>" <head commit>
(cd "$TMPDIR/<head tree>" && bun install --frozen-lockfile)
# In "$TMPDIR/<head tree>/packages/envoy-client/src/dispatch-command.ts", the bare-`-` rule of
# parseCommand tests `value === STDIN`: change that test to `value.startsWith(STDIN)`.
DATABASE_URL=… [DISPATCH_BIN=<envoy-dispatch>] \
  VERIFICATION_RESULTS_E2E_DISPATCH_CLI="$TMPDIR/<head tree>/packages/envoy-client/bin/dispatch.ts" \
  bash scripts/e2e/verification-results.sh
# → FAIL values-kept: step 1: dispatch result … exited 2, want 0, and its stdout holds the problem
#   line for --negative-control
#   exit 1
git -C <checkout> worktree remove --force "$TMPDIR/<head tree>"
```

## The reset-and-remigrate step

After the driver's cases pass, the script stops `envoy-dispatch` and the run's own role adds a quoted standalone sequence and a materialized view to `public` of the same database.
It records the installed extensions and the objects they own, then calls [`lib/loopback-dsn.sh`](./lib/loopback-dsn.md#libloopback-dsnsh)'s `empty_public_schema`.
psql must then read no relation of `public` of kind r, p, f, v, m or S that no extension owns, and the same extensions and extension members as before.
The script starts `envoy-dispatch` again with the same environment on that database and waits for `/healthz`, so the server migrates the emptied schema.
The migrated schema already holds identity and serial columns, whose sequences go with their tables, and the standalone `merge_window_queue_requests` sequence, which a reset that skips standalone sequences leaves to collide with the next migration (42P07).
Each check fails as `FAIL reset-and-remigrate: <why>`.

Negative control: a disposable copy of the checkout whose `scripts/e2e/lib/loopback-dsn.sh` is the version before standalone sequences and materialized views were dropped fails this step, while the driver runs one case under `VERIFICATION_RESULTS_E2E_CASE_FILTER`.

## Target reports and configuration selectors

The same driver also runs the actual shell steps of `.github/actions/dispatch-results/action.yml`.
The fake GitHub API, issuer transport, Git fixture adapter, installed toolchains, workspace install and tailnet join are stand-ins.
The action runs in proof-owned directories; the Git adapter serves only an explicit known-commit set and exact SHA/path file map.
For the two hosted captures, that map holds the original immutable `workflow.yaml` bytes at the captured workflow SHA/path.
Semantic rows use explicitly synthetic SHAs and workflow models; replay run IDs, check-run IDs and refs are fixture context rather than hosted-run records.
The adapter rejects unknown SHAs, unknown paths, unsupported commands and every fetch, so it cannot change the caller's checkout or reach origin.
Its boundary checks compare the exact workflow bytes and require those unknown-input reads to fail.
Those fixture-adapter checks are separate from the reporter and derivation controls below.
The reporter binary, Dispatch CLI, authenticated HTTP POSTs, database and result derivation are real.
Each action invocation has its own runner directory and HOME, with an explicit environment.
Mask commands are removed before logs are saved, and runner tokens and JWTs are redacted.
No real runner or inherited service credential is used.

`lib/verification-results-actions.ts` reuses `packages/envoy-client/test/fake-github-actions.ts`.
It gives only the proof's Dispatch process a proof-owned CA and a CONNECT proxy that reaches `token.actions.githubusercontent.com:443` alone.
The issuer remains GitHub's fixed issuer.
The process still checks signatures, expiration, its real canonical audience and the existing producer allow-list.
The reused fake's API-only metadata mode and default push context remain available to its other callers.

The first target comparison uses outputs from hosted run `48337904700`, attempt 1, head `fec63b02f49734b0fcf9d820b8faf4bacf0c2cd3`, tested tree `6e635b0da87f65d49c26903ba7356cf35f47299a`.
The fixture's `command.txt` records source URLs, download commands, artifact digests and the public BEP projection.
The logs and XML are genuine runner outputs.
`configs.json` is derived declared-flag metadata, not a downloaded artifact.
The captured `graph/units.json` records an empty flag list for the unit at that tested tree; BEP's `started.optionsDescription` names only `--config=ci`.
The independent oracle reads every result identity, Bazel status, execution kind, tested graph tag and runner case, and compares the persisted reports exactly.

The `changes` invocation replays run `48383605490`'s captured reached files and tested graph through the existing selector's `report_selection` observation code.
`lib/verification-results-selection.py` supplies the observation's captured external reads.
Its oracle reads base/tree from original event metadata and independently evaluates unit patterns over the full captured graph.
It also checks that the unit-pattern union equals the captured CI-test graph, before comparing stored snapshot identity, tags, reached sets and complements.
The run retained no `plan.json`, `answer.json` or `selection.json`; those replay files are not claimed as original artifacts.
The replay also runs the current observation code with the `changes` job's own check run, run and attempt.
It checks the producer in each snapshot, then sends the file unchanged as the `selection-report` relay.
The replay's workflow fixture appends that relay job to the captured ci.yaml, which predates it; the captured graph and reached-target records remain unchanged.
An inventoried `docs-site.yaml` / `pull_request` invocation is unadmitted: its actual action stops before token acquisition or reporting, names the event and workflow, and creates neither a report nor a target result.

The remaining rows use deliberate semantic inputs, not genuine-run captures.
Target rows 1–8 and 10 invoke the action and real CLI; row 9 reads the report/job established by `p1-genuine-target-report`, and row 11 reads that job's legacy check without invoking the action itself.
The missing-case row uses the genuine successful fixture job and its actual runner log.
External local and remote reuse are each refused.
The configuration producer comparison uses the existing declared-flags reader for plain, race and natslive race, and checks the exact stored target and selection sets.
All twelve configuration rows run: exact race pass, plain-only head, cross-configuration failure dominance, superset refusal, race base pass, plain first base, plain first link, two race links, plain terminal base, plain second link, no selector and reader-before-create refusals.
Their logs name every row as `ok` or `FAIL`.

Four `relay-row-` cases hold the second part of `v-ci-relay` through the same real reporter, action transport and HTTP Dispatch.
The GitHub fixture answers `/actions/jobs/{id}` from its registered check-run records, not from the request's words.
Row 1 stores the snapshot of `changes` in the relay's own run and attempt, and the target it names not selected derives a pass from the base.
Row 2 refuses reports from `changes` and `lint`, two jobs of ci.yaml other than the relay.
Row 3 refuses a producer from another run and another attempt of the same run.
Row 4 refuses a snapshot naming `lint`, and one whose words say `changes` while GitHub's record of its named check run is `lint`.
Each refusal checks its code and cause in the action's report log, stores no selection rows, and leaves the target without a result.
Admitting every ci.yaml job, skipping the run/attempt comparison or trusting the snapshot's job words makes the corresponding row fail.
The first part of `v-ci-relay` still needs a hosted run: the job body references no secret, `changes` keeps `bazel_units` without a `Skip output` line, a routed job runs, and the relay downloads and sends that attempt's snapshot.

Positive P1, captured, target, configuration and relay rows create the three selectors under the shipped schema 17, without feature-enable SQL.
Only `configuration-row-12-reader-before-create-refusals` temporarily stages `check/ci_target`, `check/ci_test` and `check/ci_config` above the served schema version.
It seeds its existing target document before staging, waits until `GET /api/v1/schema/blocks` serves the temporary gates, and requires the addition of `ci_config` to fail naming that attribute.
Its `finally` restores each original gate and awaits the served schema even if staging or the refusal assertion fails.
It does not set the global staged-creation flag or change `plan_role` or `ci_repo`.
Pull-request heads arrive through NATS delivery; an unfiltered run also exercises the comparison, refusal and text-flag cases.

### Independent comparator

```sh
bun scripts/e2e/ci-target-results-compare.ts \
  --actual <json> --records <directory> --check <block-id> \
  --target <label> --head <sha> [--test-case <exact-case>]
bun test scripts/e2e/lib/ci-target-results-compare.test.ts \
  -t 'compares target provenance and detects a flipped status'
```

`--actual` is the saved JSON answer of `dispatch api --path '/api/v1/issues/<issue>/results?at=<sha>'`.
The comparator reads raw result records, BEP identities and summaries, the tested graph and the referenced runner logs/XML directly.
It takes each result's identity and status from `test-results.jsonl`, and refuses a status unlike BEP's.
It takes each result's execution kind from BEP alone, as `ci-report` does: `cachedLocally` is `reused-local`, else `executionInfo.cachedRemotely` is `reused-remote`, else `executed`.
It never reads the execution hint that the capture copies into `test-results.jsonl`, so a stale or missing copy changes no kind.
It imports no reporter or server outcome builder.
It checks target, head, verdict, exact case, execution kinds, immediate base, terminal pass and the external-target rule.
The named test runs this CLI, then flips only the target's raw status in a disposable copy and requires a nonzero status mismatch naming the target and both statuses.
The highest reporter `check_run_id` wins within each job/unit/declared-configuration group that reports the requested target; a run attempt is not an ordering key, and the manifest has no field for one.
A newer invocation with no evidence for that target cannot replace its older evidence.
Equal-newest report inputs are all retained, so a failing input is not silently discarded.
Within one newest job/unit/declared-configuration group, any failing invocation fails the group, and any incomplete invocation blocks that group's pass.
An independent complete group may still supply a pass; incomplete groups do not veto other groups.
A passing group's execution kinds are the union across all its invocations.
The newest passing group supplies execution provenance.
Where distinct passing groups tie on check-run ID, the server's report IDs choose the explanation; those IDs are absent from this raw-input manifest, so either tied group's computed execution set is accepted, not a union across groups.
A failing completed Bazel summary fails even without result rows or with passing result rows, including when its declared configuration does not match the pass selector.
A summary-only passing report establishes no pass and cannot authorize traversal to a base.
Failure at the head means `fail`; failure encountered at a base means `no_result`.
For a named case, each Bazel configuration and configured run must have exactly one terminal passing copy across its complete shard grid.
The other shards may lack the case; duplicate copies establish no pass, and any failing copy still fails.

A single committed `recorded-run` layout needs no extra manifest.
For production captures with more than one invocation or a base chain, put `evidence.json` in `--records`:

```json
{
  "invocations": [
    {
      "commit": "<head-or-base-sha>",
      "directory": "runs/<capture>",
      "graph": "graphs/<tested-tree>.jsonl",
      "job": "<verified-job>",
      "unit": "<declared-unit>",
      "check_run_id": 42
    }
  ],
  "selections": [
    {"path": "selections/<head>.json", "check_run_id": 43},
    {"path": "selections/<base>.json", "check_run_id": 44}
  ]
}
```

Paths are relative to the manifest, and each invocation has its own raw inputs and declared `configs.json`.
An invocation that gives `job` and `unit` requires `check_run_id`, the positive check-run ID of the job that reported it, and the comparator refuses an invocation without one rather than read it as 0.
An invocation that lacks `job` or `unit` is keyed by its directory alone and needs no ID; the default manifest of a single `recorded-run` layout is one such invocation.
Each selection file is the raw snapshot array, with its commit, base, configuration, universe/tags, reached and not_selected sets.
Keep those snapshot bytes unchanged.
The manifest's `check_run_id` is the verified reporting relay's check run, not the snapshot's `producer.check_run_id`, which identifies `changes`.
Collect it from the relay job's `check_run_url` in `GET /repos/<owner>/<repo>/actions/jobs/<relay-job-id>` for the same workflow run and attempt:
the final URL component is the check-run ID.
Retain that job response beside the capture so the reporter identity can be checked.
Each selection entry requires this ID; a filename, array order or producer ID is no substitute.
At each commit, only snapshots whose universe names the requested target compete for the newest reporting check-run ID within each configuration.
Those newest target-containing rows decide selection, bases and graph tags; a newer unrelated snapshot cannot discard the target's older explicit base.
Equal-newest rows are retained, and conflicting bases establish no pass.
The newest rows of all configurations can mark the target external even when `ci_config` narrows pass eligibility; stale rows cannot supply tags.
Include every effective unit/configuration, and the terminal base's evidence.
The manifest supplies provenance and file locations, never expected verdicts.

### Target and configuration negative controls

Run each control with unchanged raw captures and a disposable source/build copy.
The case filter includes the genuine-report prerequisite when row 9 or row 11 is selected.
Use `DISPATCH_BIN` or `CI_REPORT_BIN` to select its real binary; never install a permanent mutation flag.
Each run must reach the following assertion, fail it and exit nonzero, rather than fail setup or authentication:

| Control | Disposable change | Required failing assertion |
| --- | --- | --- |
| N1 | Omit the reporter's external tags | `p1-genuine-target-report`, tagged-target tags |
| N2 | Derive from the genuine fixture job's successful conclusion | `target-row-9-missing-named-case`, no pass |
| N3 | Borrow a base without explicit nonselection | `target-row-6-selected-without-report`, no pass |
| N4 | Ignore external reuse | `target-row-10-external-reuse-and-base`, no pass |
| C1 | Label the plain producer invocation race | `configuration-producers-plain-race-natslive-race`, persisted plain-report |
| C2 | Ignore configuration at the head | `configuration-row-2-plain-head-no-pass` |
| C3 | Drop configuration at the first base | `configuration-row-6-plain-first-base-no-pass` |
| C4 | Keep configuration at the first base, then drop it | `configuration-row-9-two-links-plain-terminal-no-pass` |

The `E2E proofs` workflow (`e2e.yaml`), with script `verification-results`, runs the unfiltered process proof from its depth-1 checkout.
The proof uses committed event/merge/runner/graph evidence and synthetic GitHub context, so it needs no checkout history or network.
That workflow takes only the script input; it does not forward a local `VERIFICATION_RESULTS_E2E_CASE_FILTER`.
Use the filter on local commands as documented above, not as an implied workflow input.
A local command that reaches its 180-second bound is not a pass; the full positive proof belongs on the hosted route.
