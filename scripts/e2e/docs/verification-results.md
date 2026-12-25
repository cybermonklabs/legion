# verification-results.sh

- `verification-results.sh`

  a recorded check result says where its commit stands against the commits and branches its check compares with, and the head it is compared with moves with the pull-request events Dispatch takes off the bus, driven over HTTP through the real `envoy-dispatch` against a loopback PostgreSQL the caller names, a NATS of the run's own and the e2e harness's fake GitHub:
  a result is read back under its check;
  a push that moves the pull request's head, published as the normalized `pull_request` envelope, leaves the earlier result at none of the commits the check compares with, and no write of Dispatch's does it, while the result at the new head stands at that head;
  a closed issue takes a result for an `after_merge` check and still refuses a document write 409 `ISSUE_CLOSED`;
  a `default_branch` result stands at the branch for a commit the compare calls `behind` and at no basis for one it calls `diverged`;
  an `after_merge` check whose author marks it `subject="production"` and names its program counts a result only at the build that program runs now;
  and a result whose issue resolves to a repository the installation lookup does not find is answered unknown, with the unreadable repository as the reason.
  Three more cases run the `dispatch` command as a process against that server.
  The command refuses a bare `-` given to any text flag its help lists but `dispatch artifact --path`, with exit 2 and a line that names the flag's `-file` twin.
  It keeps every other value of a text flag byte for byte.
  Run against a base binary (`DISPATCH_BIN`) or against the command of another tree (`VERIFICATION_RESULTS_E2E_DISPATCH_CLI`), with one case alone where `VERIFICATION_RESULTS_E2E_CASES` names it, it is the change's negative control

```sh
DATABASE_URL=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
  [DISPATCH_BIN=<envoy-dispatch>] [VERIFICATION_RESULTS_E2E_DISPATCH_CLI=<bin/dispatch.ts>] \
  [VERIFICATION_RESULTS_E2E_CASES=<case>[,<case>...]] \
  bash scripts/e2e/verification-results.sh     # → "verification results e2e: PASS in <n>s", exit 0
```

Runs on any Linux host with `go`, `bun`, `curl`, `psql`, `openssl` and `python3` (for [`lib/loopback-dsn.py`](./lib/loopback-dsn.md#libloopback-dsnpy)) — no Docker.
It proves `comparisonReader` (`packages/envoy/internal/dispatch/api/results_comparison.go`) and `recordPullRequestHead` (`packages/envoy/internal/dispatch/delivery/pull_request_heads.go`) on the wire:
the real `envoy-dispatch` records each result and says where its commit stands against the commits and branches its check compares with, and the head a `before_merge` result is compared with moves only because a pull-request event reached the bus.
Two of its cases prove the rest of that answer:
the bases each check names, read through the `dispatch results` command as well as through the API, and the attribution that decides which issue a pull request's head answers for (`packages/envoy/internal/dispatch/delivery/attribution.go`), the reconcile's re-judging of a stored row included.
Three more cases prove the `dispatch` command itself (`parseCommand` in `packages/envoy-client/src/dispatch-command.ts`).
It refuses a bare `-` given to any text flag its help lists, except `dispatch artifact --path`, whose value names a local file.
It keeps every other value of a text flag byte for byte.

Each item below names an input and its default, then what it means.

- `DATABASE_URL` — required

  a fresh empty scratch PostgreSQL database with `pgvector` available, on `127.0.0.1`, `localhost` or `::1`: [`lib/loopback-dsn.py`](./lib/loopback-dsn.md#libloopback-dsnpy) asks libpq which host the DSN names, and the run refuses every other answer.
  Create a new database for every head or control invocation; do not reuse a database from an earlier run.
  The run empties its `public` schema with [`lib/loopback-dsn.sh`](./lib/loopback-dsn.md#libloopback-dsnsh)'s `empty_public_schema` before the server migrates it: every table, view, sequence, routine and type goes, and the extensions stay.
  In a Legion pod, a database that `createdb` makes on the server `LEGION_TEST_PG_DSN` names holds `vector`, so it serves.
  The run leaves what it wrote there for inspection.
  The driver also uses it as `VERIFICATION_RESULTS_E2E_DATABASE_URL` for isolated SQL fixtures and reads.
  It seeds older-rule heads and arms head/delivery rows for specific production paths, inserts one retained reason-less event while advancing its issue sequence, and inspects stored attribution, applied-delivery barriers, events and fixture issue/link isolation.
  A separate scratch `psql` connection holds the delivery reconcile's advisory lease while another writer is tested.
  These fixture writes do not stand in for a new attribution event: the real production writers must emit those, and the cases read them through the events API and actual CLI

- `DISPATCH_BIN` — unset

  a prebuilt `envoy-dispatch` to run; unset, the script builds `./cmd/dispatch` from this checkout's `packages/envoy`

- `VERIFICATION_RESULTS_E2E_DISPATCH_CLI` — unset

  the `bin/dispatch.ts` the driver runs in place of this checkout's `packages/envoy-client/bin/dispatch.ts`.
  The script reads it before it drops the inherited variables, and refuses a value that is not a readable file.
  The script makes the path absolute, because `dash-refused` runs the command in another directory.
  A negative control names the command of another tree here, with no change to the checkout

- `VERIFICATION_RESULTS_E2E_CASES` — unset

  a comma-separated list of the cases the driver runs; unset or naming none, every case runs.
  The script reads it beside `DISPATCH_BIN` and passes it to the driver.
  The setup runs either way, and every case the list leaves out prints `not selected <case>` and is neither run nor counted.
  A name that is no case of the driver fails the run, and the summary names it.
  It is the negative control's way to run one case alone

- `VERIFICATION_RESULTS_E2E_DISPATCH_PORT` — unset: the server serves on a socket [`lib/held-port.py`](lib/held-port.md) opened on a port the kernel chose (`DISPATCH_LISTEN_FD`)

  the server's port when set, used as given; refused when something already answers on it or when it lies inside the machine's ephemeral port range ([`lib/port-range.sh`](lib/port-range.md); a gVisor pod's is 16000–65535), where a client socket of the run itself can hold it

- `VERIFICATION_RESULTS_E2E_ENVOY_PORT` — unset: the fake Envoy binds port 0 and reports the port it got

  the fake Envoy listener's port when set; refused the same way

- `VERIFICATION_RESULTS_E2E_GITHUB_PORT` — unset: the fake GitHub binds port 0 and reports the port it got

  the fake GitHub's port when set; refused the same way, and the ports given must differ

The script drops every inherited `DISPATCH_*`, `ENVOY_*`, `NATS_*` and `FAKE_*` variable (and `PGHOSTADDR`, `PGSERVICE` and `PGSERVICEFILE`) before it starts anything, so a Legion pane's real listener, Dispatch and NATS credentials reach none of it.
It starts a NATS of its own (`internal/testnats/cmd/natsd`, JetStream on, on a port the kernel picks), the harness's fake Envoy listener (`packages/dispatch/e2e/fake-envoy.ts`), the harness's fake GitHub (`packages/dispatch/e2e/fake-github.ts`, which the server reads as `DISPATCH_GITHUB_API_BASE`), and the server with NATS on, dev sign-in, an insecure cookie, an agent token minted for the run and a throwaway RSA App key, in an environment holding nothing else.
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
The driver seeds three fake GitHub repositories and makes each the default repository of a project.
The default branch `main` of `acme/verification-live` holds the branch fixtures.
The installation lookup for `acme/verification-hidden` answers 404.
The issues and own PR of `acme/verification-sweep` stay separate from the recorded quoted-evidence inputs.
Setup waits for the delivery intake to bind its durable consumer, without a `delivery_settings` row.
The consumer starts at the stream's next message, so no case publishes an envelope before the bind.
`acme/verification-live`'s `commits` names every commit a case records at, since the record route asks GitHub whether the repository holds a result's commit and refuses one it does not; the one commit it names nowhere is what the refusal case drives.
`commit_pulls` starts empty:
the result cases learn heads only from envelopes, while the read-through triggers of `k-attribution-move-explains-text` seed a mapping for their own fixed head.
Reseeding retains earlier PRs, commit-pulls mappings and all three repositories.
Known PRs answer the paginated `/pulls/{number}/commits` route with their messages, or `200 []` when none were seeded.
The single-PR and commit-pulls routes return the same complete object, including `html_url`, `user.login`, labels and timestamps.
`/__fixture/requests` reports both `check_runs` and non-fixture GET counts by pathname as `paths`; every repository seed resets both.
Each case after the first seeds the issue it drives, with a spec that marks one requirement and a Verification document holding that case's checks.
The seed then gives the run's session the tester role of that issue through `PUT /api/v1/issues/{key}/role-holders`, written as the Legion daemon of the issue's project (`legion-daemon:<PROJECT>`), which the server takes from the agent token because that token names the daemon's session and its projects record no proven sessions.
Dispatch stores, as a result's role, the role its recording session holds on the issue it is recorded on, so every result the session records there is the tester's, whatever role the call names.
The probe issue of the first case gets no role: its one result is refused, so no role is stored, and a role-holders write in the setup would stop the negative control's run there, before the case it must fail at.

Each item below names a case and how it is driven, then what must hold for it to pass.

- `the-results-route-is-served` — a result naming a check a plain issue does not have

  `400 UNKNOWN_CHECK`, which is the run's first result write.
  A binary that serves no such route answers `404`, and where this case runs the run stops there, since every later case records a result too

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
  Both branch checks name only `main` at the pull request that landed `release/old`; the after-merge result stands there.
  With a commit named, to the command or to the API, every check of the issue compares with that commit and nothing else, the result at A2 reads at another commit, and a named commit no result is at leaves every result there.
  After the event the basis names A3 at the event's own update time, as the pull request's update time and not as a read.
  The unreadable repository is reported as that, with no pass standing, and never as nothing to compare with

- `after-merge-answer` — one `after_merge` check, its pull request `#31` merged, then three results recorded with `dispatch result`.
  A pass is recorded at the merge commit and a fail at a later commit, and `dispatch results` runs.
  A pass is then recorded at that later commit, and `dispatch results` runs again

  the fail stands at the check's basis, and the first `dispatch results` prints `A pass stands: no, as the newest result is fail <id> at <later commit>`.
  The second prints `A pass stands: not known, as pass <id> and fail <id> both count at <later commit>. A retraction of the wrong one ends it.`

- `deploy-recorded` — `dispatch deploy --repo acme/verification-live --program proof --commit <build> --json` with an agent token of the run's person, then `dispatch deploys --repo acme/verification-live` with the same token

  both exit 0, and the deploy's answer names the program `proof`, that build and `alice` as the user who recorded it.
  The list holds `proof`, the build and `user alice`

- `live-subject` — one `after_merge` check that marks neither subject nor program, its pull request `#51` merged, then five steps.
  Step 1 seeds the issue and publishes the merge.
  Step 2 reads `verification.md` with `dispatch doc-read` and uploads it whole again with `dispatch artifact --force --precondition-json '{"document":"<token>"}'`, the check's opening line now carrying `subject="production" program="live-proof"`.
  Step 3 runs `dispatch results` with no deploy of `live-proof`.
  Step 4 runs `dispatch deploy` of the first build as the run's person, records a pass at that build with `dispatch result`, and runs `dispatch results`.
  Step 5 deploys the second build, then runs `dispatch results` and reads `GET /api/v1/issues/{key}/results`

  step 2 exits 0, and the results route then reads the check's `subject` and `program`.
  Step 3 prints `A pass stands: not known, as Dispatch holds no deploy of live-proof in acme/verification-live`.
  Step 4 prints `A pass stands: yes, from tester, as the newest result is pass <id> at <first build>`.
  Step 5 prints `A pass stands: not known, as no result counts for live-proof at <second build>, deployed <time>`, with the time the deploy answered, and the results route marks the pass of step 4 `not_counted`, since it names a commit the current deploy does not run

- `k-attribution-what-decides-a-pull-request-issue` — five pull requests of one parent and its child: one on `legion/<child>` whose title and body name the parent first and the child second, one whose branch names no issue and whose body names one, one on `legion/<child>` whose URL a person linked to a third issue, one whose branch names no issue, whose title names one issue and whose URL a person linked to another, and two rows the driver stores credited to the parent under attribution rule 1, one open and one merged, which only the reconcile can re-judge

  the branch deciding the first, the body the second, and the person's link the third and the fourth, each row naming the source that decided it (`branch`, `title_body`, `external_link`).
  Every row, the two the reconcile re-judges included, holds the attribution rule the live intake stamped on the first pull request's row, which must be a rule newer than 1: the case reads the rule from that judgement and names no rule number of its own.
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

Every case prints `== <case>`, what it read, and `ok <case>` or `FAIL <case>: <why>`; a summary follows, and any FAIL, or a name in `VERIFICATION_RESULTS_E2E_CASES` that is no case, exits 1.
The work directory, under `TMPDIR`, holds the binaries and the logs of natsd, the two fakes and the server:
removed when the run passes, kept (without the binaries) and printed when it fails.
Every process the run started is stopped on any exit.

**Negative control.**
Built from this checkout with `POST /api/v1/issues/{key}/results` taken out, the same run passes its setup, fails at `the-results-route-is-served` and stops there.
The control deletes the route's declaration, `packages/envoy/internal/dispatch/api/route_api_v1_issues_{key}_results+post.go`, and that route's `dispatch_result` row in `packages/envoy/internal/dispatch/api/going_catalogue.go`, without which the server refuses to start.
A commit older than the record route is no control of this driver: its setup writes each project's default repository (`PUT /api/v1/projects/{key}/default-repository`), which such a server answers 404, so the run stops before its first case.

```sh
git -C <checkout> worktree add --detach "$TMPDIR/control-src" HEAD
git -C "$TMPDIR/control-src" rm -q 'packages/envoy/internal/dispatch/api/route_api_v1_issues_{key}_results+post.go'
# In "$TMPDIR/control-src/packages/envoy/internal/dispatch/api/going_catalogue.go", delete the
# dispatch_result row {Method: http.MethodPost, Pattern: "/api/v1/issues/{key}/results", …}.
go -C "$TMPDIR/control-src/packages/envoy" build -tags testhooks -o "$TMPDIR/envoy-dispatch-control" ./cmd/dispatch
DATABASE_URL=… DISPATCH_BIN="$TMPDIR/envoy-dispatch-control" bash scripts/e2e/verification-results.sh
# → FAIL the-results-route-is-served: the record route answers 404 NOT_FOUND, no other case run,
#   exit 1
```

In the builds Job ([`daemon-go-job.sh`](daemon-go-job.md#script-steps)) the same two deletions are a patch of the tested tree, and the script builds the server from that tree:

```sh
git -C "$TMPDIR/control-src" diff HEAD >"$TMPDIR/no-results-route.patch"
git -C <checkout> worktree remove --force "$TMPDIR/control-src"
scripts/e2e/daemon-go-job.sh --ref <commit> --patch "$TMPDIR/no-results-route.patch" --no-nats \
  --step 'script:scripts/e2e/verification-results.sh' --out <dir>
# → FAIL script:scripts/e2e/verification-results.sh exit 1, …;
#   <dir>/step-1.log holds FAIL the-results-route-is-served: the record route answers 404 NOT_FOUND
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

For `live-subject`, the input is a binary built from `2326c5d65772`, which reads a check's `subject` and `program` (block schema 6) but refuses to write them, with `VERIFICATION_RESULTS_E2E_CASES` running that case alone:

```sh
mkdir -p "$TMPDIR/schema6-src"
git --git-dir=<the checkout's git directory> archive 2326c5d65772 packages/envoy | tar -x -C "$TMPDIR/schema6-src"
go -C "$TMPDIR/schema6-src/packages/envoy" build -tags testhooks -o "$TMPDIR/envoy-dispatch-schema6" ./cmd/dispatch
DATABASE_URL=… DISPATCH_BIN="$TMPDIR/envoy-dispatch-schema6" VERIFICATION_RESULTS_E2E_CASES=live-subject \
  bash scripts/e2e/verification-results.sh
# → FAIL live-subject: step 2: dispatch artifact … exited 1, want 0: the check's
#   subject="production" program="live-proof" was not written
#   stdout "INVALID_MARKDOWN: … this Dispatch build reads attribute \"subject\" of typed block
#   \"check\" but cannot write it yet. …"
#   exit 1
```

## Explicit and quoted attribution process proofs

Run these on a host that may start the process stack, not in an issue pod.
They need the tools and isolated loopback PostgreSQL database described above, with `pgvector` installed.
Never name conversation storage as `DATABASE_URL`.
Create a fresh empty loopback database with `pgvector` for each head or control invocation.
Before every command below, set `SCRATCH_DATABASE_URL` to that new database's URL.
Run controls sequentially unless each invocation also uses separate ports.
All binaries, source copies, logs and caches belong under the caller's `TMPDIR`.
No browser or web build is needed.

The normal command still runs every case:

```sh
DATABASE_URL="$SCRATCH_DATABASE_URL" DISPATCH_BIN="$TMPDIR/envoy-dispatch-head" \
  bash scripts/e2e/verification-results.sh
```

The focused good run uses the head driver, CLI and fixture with a prebuilt head server:

```sh
DATABASE_URL="$SCRATCH_DATABASE_URL" DISPATCH_BIN="$TMPDIR/envoy-dispatch-head" \
  VERIFICATION_RESULTS_E2E_CASES=k-explicit-trailer-ownership,k-attribution-move-explains-text,k-quoted-evidence-moves-nothing \
  bash scripts/e2e/verification-results.sh
```

- `k-explicit-trailer-ownership` keeps one fixed PR head on A while B precedes `Dispatch: A` in its body, under a title that names no issue.
  Two prose edits, each under another title that names no issue, have distinct source delivery IDs and timestamps.
  Every edit checks the stored owner, unchanged move payloads and where the result stands (`standingProof`, below).
  A complete GitHub refresh and the four delivery-row paths below must agree with that owner and standing result.
  A second pull request, `#202`, whose title names B alone above the body trailer `Dispatch: A`, belongs to B: a title that names exactly one issue outranks the body's trailer.

- `k-attribution-move-explains-text` starts each trigger with A owning a fixed real PR head and a standing result.
  Only its body trailer changes to `Dispatch: B`.
  The API must show A's result at another commit and B's result standing at the same fixed head, and `standingProof` checks both through the CLI too.
  The shared `assertMove` checks both issues through the events API and actual `dispatch read --all-events`.
  Each side must hold exactly one A-to-B event with identical repo, number, URL, from, to, `title_body` source and the complete reason `the body's trailer "Dispatch: B"` with the real B key substituted.
  The same assertion runs for every trigger in the inventory below.
  Replaying an identical delivery ID twice and then delivering a new prose-only edit under B must append no move.
  A separately inserted retained event without `reason` must decode through the API and render through the real CLI.
  That retained fixture is not counted as proof of a new event writer.

- `standingProof` takes where the case put the result: at the head of a pull request the fixture opened or merged, with its number, or at none of the compared commits.
  It requires the same result, at that commit, from the API and from `dispatch results --json`, standing where the case put it.
  At a head, it also requires that pull request in the result's basis and in the check's `compared_with`, and a standing pass.
  In the text of `dispatch results` it reads only the check's own block: the result's line, found by its result ID, names the whole commit and the fixture's pull request number, or says the commit is none of the compared commits, and at a head the check's own first line says `A pass stands: yes`.
  It pins no wording of the head or final head, so a merged pull request's head reads as such.

- `k-quoted-evidence-moves-nothing` reads `scripts/e2e/testdata/quoted-metadata-neutral.json`.
  It preserves the two observed shapes' key order, repetitions, blank lines, bare citations and commit trailers.
  Only `SWEEP-1`, `QUOTE-1` and `QUOTE-2` become server-assigned fixture issue keys.
  `TEXT-8`, `TEXT-256` and bare `#110` through `#120` remain unknown and unlinked.
  The sweep issue resolves to `acme/verification-sweep`; both quoted issues resolve to `acme/verification-live`.
  The first quoted issue starts done with a previous merged PR P0 and a result standing at P0's merge.
  The sweep starts with its own open PR and external links, all snapshotted before either recorded shape.
  After every path, neither recorded PR may have an owner or an event on either quoted issue.
  P0, its standing result, and every sweep link and its own canonical PR must stay.
  The case prints the mapped metadata, six input lists, complete stored head/delivery rows, event payloads, canonical issue PRs and result answers.
  Failures accumulate across both shapes, so a merge-base run reports both wrong owners, their incorrect events and lost P0 selection instead of stopping at the first mismatch.
  None of these three cases gates its owner/event assertions on an attribution-rule version; `k-attribution-what-decides-a-pull-request-issue` is the case that asserts the stored rule, against the rule the server's own judgement stamps.

### Canonical writer and trigger inventory

Attribution events come from three writers, each of which appends both sides in the transaction that makes the move and publishes them after commit:

- The head write: `delivery.UpsertPullRequestHead` → `upsertPullRequestHead` → `upsertPullRequestHeadInTx` → `writeHeadAttributionAndLinkRead` in `packages/envoy/internal/dispatch/delivery/pull_request_heads.go`.

- The drop of a legacy head row stored under a second spelling of the repository, inside that same write and before its own move (`rekeyAndDropHead` → `dropMoveEvents`, same file).

- The reconcile's database-only walk of the stored delivery rows (`Attributor.AttributePullRequests` in `packages/envoy/internal/dispatch/delivery/stored_attribution.go`): where the pull request has a merged head row, it moves the head row and the delivery rows together where the owner row's stored inputs credit another issue than the head row; where it has no head row, it moves the owner delivery row where its stored inputs credit another issue than that row holds.

The driver exercises three distinct inputs to the head write, with the following real-process triggers:

| Driver trigger | Production call path | What forces this path |
| --- | --- | --- |
| `envelope-intake` | `Intake.handlePullRequestEnvelope` → `recordPullRequestHead` → `UpsertPullRequestHead` | Complete normalized body, state and head repository; the delivery reconcile lease is held and the fake's single-PR read count must be zero. |
| `complete-github-refresh` | `Reconcile.reconcilePullRequestHeads` → `refreshPullRequestHead` → `freshPullRequestHead` → `UpsertPullRequestHead` | Set `checked_at` null, seed the complete changed GitHub answer, wait for the checked stamp and require a single-PR endpoint read. |
| `post-result-read-through` | `api.readThroughPullRequests` in `results.go` → `Attributor.ReadThroughCommitPulls` → `StoreCommitPulls` → `UpsertPullRequestHead` | Keep the real head fixed, change only its stored SHA, seed its commit-pulls mapping, then POST a result before any result read. |
| `get-result-api-read-through` | `comparisonReader.readThroughHead` → `storeCommitPulls` in `results_comparison.go` → `ReadThroughCommitPulls` → `StoreCommitPulls` | The same absent stored SHA, with an existing result and a writer credential; GET results is the first read. |
| `get-result-cli-read-through` | The same writer GET path, entered by actual `dispatch results` | The command is the first results read after arming the absent stored SHA. |
| `get-merged-time-refresh` | `fillMergeTimes` → `refreshMerge` in `api/results_merge.go` → `RefreshPullRequestHead` → `freshPullRequestHead` | Two old merged rows lack `merged_at`; hold the delivery lease, GET results and require complete reads of both PRs. |
| `get-missing-merge-commit-refresh` | `comparisonReader.mergeOn` → `mergeCommitOf` → `refreshMerge` → `RefreshPullRequestHead` | One merged row has a merge time but lacks its merge SHA; an `after_merge` comparison forces the complete read independently of the two-row ordering path. |

Every row above ends with the same owner, standing and two-sided `assertMove` assertions.
The delivery lease is the real two-key `duty` lease (`leaseNamespace = 0x4C4F4F50`, `hashtext('delivery-reconcile')`), held by a scratch `psql` connection only while another writer is being tested.
It is released on every exit; no production mutation flag or new test API is used.
The read-through triggers require commit-pulls reads and zero single-PR reads, so reconcile cannot supply their proof.

These additional production callers use the complete-refresh writer already covered above, not separate event writers:

- `prclose.pass.try` in `packages/envoy/internal/dispatch/prclose/close.go` calls `FreshPullRequestHead`, which calls `freshPullRequestHead` in `packages/envoy/internal/dispatch/delivery/pull_request_heads.go`.
  `startupState.startDelivery` and `bootConfig.pullRequestCloser` in `packages/envoy/cmd/dispatch/startup_delivery.go` pass the process's same broker and attributor to the closer.

- `WindowReconcile.headRow` in `packages/envoy/internal/dispatch/delivery/window_reconcile.go` calls `refreshPullRequestHead` with `r.broker`.

- `WindowReconcile.readLinkedHeads` in `packages/envoy/internal/dispatch/delivery/window_reconcile.go` calls that same function with `r.broker` and `owedRead=true`.
  That flag changes linked-read retry bookkeeping, not the reason-bearing head, broker or head/event transaction.
  `startupState.startGitHubLoops` in `packages/envoy/cmd/dispatch/startup_github_loops.go` wires both through `WindowReconcile.WithHeads(attributor, broker)` in `packages/envoy/internal/dispatch/delivery/window_reconcile.go`.

All three callers retain `headRow`'s `AttributionReason` through `freshPullRequestHead` and `UpsertPullRequestHead`, all in `packages/envoy/internal/dispatch/delivery/pull_request_heads.go`, to the same transaction.
The harness does not enable close or merge-window subsystems solely to repeat this writer.
Read-only results use `ReadCommitPulls` or `ReadPullRequestHead` and request-local answers; they do not write canonical heads or attribution events.

### Delivery-row paths that copy the head row's issue emit no attribution event

`deliveryProof` enables delivery through `PUT /api/v2/settings/delivery`, written as the signed-in person because the route needs the `settings` scope and the shared agent token cannot hold it, using the separate sweep repository as `deploy_repo`, readable fake installation permissions and `octocat` as both envelope author and fetched `user.login`.
It seeds merged time, merge SHA, labels and first-commit authored time.
Each explicit/quoted shape exercises:

1. A merged normalized envelope → `completePullRequest` → `storeCompletedPullRequest`, which stores the head row's issue under the pull request's lock → `upsertPullRequestRow`.

2. A partial stored row → `Reconcile.completePartialPullRequest` → the same completion.

3. A complete row with unread inputs → `readAttributionInputs` → `StoreAttributionInputs`, which stores the inputs and never the issue.

4. A stored row with all six input arrays and null `attribution_checked_at` → database-only `AttributePullRequests`.

The six stored arrays must equal the fixture lists read by the complete path.
For each SQL-only path the driver first gives the delivery row the old owner, waits for completion and compares event counts before and after.
The head row already credits the trailer's owner, or nobody for quoted evidence, so the delivery row's owner must change back to it without an attribution event: the completion stores the head row's issue, and the walk copies the head row's issue to a delivery row that holds another, with no event.
The walk appends events only where the owner row's stored inputs credit another issue than the head row, which it then moves too, or, for a pull request with no head row, another issue than the owner row holds; these paths give it neither.

### Required negative controls

Keep the driver, CLI and neutral fixture at the good head for all server controls.
Build each server from a separate isolated source copy off-pod; do not mutate the working checkout or add runtime policy switches.
For example, after preparing each source copy under `TMPDIR`, build its binary with:

```sh
go -C "$TMPDIR/<control-source>/packages/envoy" build -tags testhooks \
  -o "$TMPDIR/<control-name>" ./cmd/dispatch
```

Apply these exact source mutations in separate head copies:

- `trailer-prose-first`: in `delivery/attribution.go`, move `rankTitleBodyMention` before `rankBodyTrailer` in the rank constants, which the arms of `attributionCandidates` take their ranks from.
  The title/body mention arm must precede the body's trailer arm while all other eligibility and stop rules stay.
  The explicit case must fail on the wrong B owner or lost A result, not setup or version.

- `move-no-reason`: in `delivery/pull_request_heads.go`, add `omitempty` to `IssuePullRequestAttributionEventPayload.Reason`'s JSON tag.
  In `writeHeadAttributionAndLinkRead`, clear `payload.Reason` only when both `left` and `head.IssueKey` are non-nil.
  Keep the ownership write, both issue appends and initial nobody-to-A explanations.
  Ownership must still move; `assertMove` must fail on the later A-to-B event's missing reason/API and CLI explanation.

- `move-no-departed`: in `writeHeadAttributionAndLinkRead`, use `[]*string{head.IssueKey}` instead of `[]*string{left, head.IssueKey}` only when both keys are non-nil.
  Keep the same head write, complete payload, initial nobody-to-A event and reached event.
  The departed issue's API/CLI assertion must fail on the A-to-B move.

- `move-no-reached`: use `[]*string{left}` only when both keys are non-nil; otherwise retain the original issue loop.
  The reached issue's API/CLI assertion must fail while ownership still moves and the initial nobody-to-A event stays.

Run each binary against the same corresponding head case:

```sh
DATABASE_URL="$SCRATCH_DATABASE_URL" DISPATCH_BIN="$TMPDIR/trailer-prose-first" \
  VERIFICATION_RESULTS_E2E_CASES=k-explicit-trailer-ownership \
  bash scripts/e2e/verification-results.sh

DATABASE_URL="$SCRATCH_DATABASE_URL" DISPATCH_BIN="$TMPDIR/move-no-reason" \
  VERIFICATION_RESULTS_E2E_CASES=k-attribution-move-explains-text \
  bash scripts/e2e/verification-results.sh

DATABASE_URL="$SCRATCH_DATABASE_URL" DISPATCH_BIN="$TMPDIR/move-no-departed" \
  VERIFICATION_RESULTS_E2E_CASES=k-attribution-move-explains-text \
  bash scripts/e2e/verification-results.sh

DATABASE_URL="$SCRATCH_DATABASE_URL" DISPATCH_BIN="$TMPDIR/move-no-reached" \
  VERIFICATION_RESULTS_E2E_CASES=k-attribution-move-explains-text \
  bash scripts/e2e/verification-results.sh
```

For quoted evidence, build the server from the merge base, whose title/body mentions precede commit trailers, not from a head copy with a version constant changed.
Pass that prebuilt binary to the unchanged head driver:

```sh
DATABASE_URL="$SCRATCH_DATABASE_URL" DISPATCH_BIN="$TMPDIR/envoy-dispatch-merge-base" \
  VERIFICATION_RESULTS_E2E_CASES=k-quoted-evidence-moves-nothing \
  bash scripts/e2e/verification-results.sh
```

That control must exit 1 and print both `shape 1 #501 wrong owner` and `shape 2 #502 wrong owner`, their quoted issues' incorrect move payloads, and `lost canonical P0 #490`.
A setup failure or an attribution-rule mismatch proves none of this.
Save the full output for the good run and every control.
