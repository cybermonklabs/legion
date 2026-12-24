# composed-workflows.sh

This proof checks the issue scalar's reader release and the existing work views of an A2 child through real Dispatch, the full daemon, the real `dispatch` CLI and local Git.
The default selects the available `readers` case.

`bazel test //scripts:composed_workflows_test` runs the `readers` case.
The build takes the earlier server, CLI and daemon reader from one pinned archive and its frozen dependencies.
The test uses no Git history or network download.
`//packages/envoy/internal/dispatch/pmdoc:pmdoc_test` runs the manifest assertion separately.
The Bazel runner builds no web app and launches no Chromium, so it refuses `views` and the `views-legacy-steps` control; run both with the script, as below.

Run this proof in CI or a build Job, not in an issue pod:

```sh
bash scripts/e2e/composed-workflows.sh --cases readers --evidence-dir DIR
bash scripts/e2e/composed-workflows.sh --cases views --evidence-dir DIR
bash scripts/e2e/composed-workflows.sh --control remove-issue --evidence-dir DIR
bash scripts/e2e/composed-workflows.sh --control drop-client-issue --evidence-dir DIR
bash scripts/e2e/composed-workflows.sh --control views-legacy-steps --evidence-dir DIR
bash scripts/e2e/composed-workflows.sh \
  --capture-writer 4803fa099a4d9cf439f8814daa4d8f76bdf4ff65 \
  --forms ordinary-child,held-parent --evidence-dir DIR
```

The hosted registry invokes the script without arguments and gives it `COMPOSED_WORKFLOWS_EVIDENCE_DIR`.
Its row is `dispatch_only`, so a manual `e2e.yaml` run tests the exact branch head.
The nightly run excludes it.

The proof needs Go, Bun after `bun install`, git, jj, jq, tar, awk, python3 and libpq.
The `views` case also needs Chromium: `COMPOSED_WORKFLOWS_CHROMIUM` names its executable, `/usr/bin/chromium` by default, and the run refuses a path that is not an executable file.
`LEGION_TEST_PG_DSN` must name an isolated loopback PostgreSQL server with pgvector and permission to create and drop databases.
Pinned writer capture also needs a `pg_dump` compatible with that PostgreSQL server.
The proof starts no database.
The shared [live-daemon harness](lib/live-daemon-proof.md#liblive-daemon-proofsh) starts NATS, using `LEGION_E2E_NATS_BIN` when supplied.
Only agents/runtime, the external listener and GitHub's external API have substitutes.
Repository operations use `githubtest.GitRepository` and real Git.
The public-admission fixture boots the full daemon without seeded issue, claim or progress rows.

The stable case names are `readers,index,identity,needs,unplanned-takeover,handover,subset,upgrade,views,child-wait-defaults,disposition`.
Only `readers` and `views` are implemented in this release.
A requested unknown, unavailable, duplicate, skipped, unmatched or incomplete case fails rather than reporting a partial pass.
Each available case is one `TestComposedWorkflowsLive` subtest.
The shared run reads the top-level test's line with [lib/go-tests-passed.sh](lib/go-tests-passed.md), and the script makes it in a subshell, as the subshell's last command.
The script then reads each named case's line the same way, and its completion record, in its own `cases` check.
Its last line is `composed workflows cases: PASS …`, or `FAIL at <check>` (for a writer capture, `composed workflow writer capture cases`).

The previous Dispatch build creates and migrates the reader case's database.
The server built with `testhooks` migrates it forward before the case's first step.
The `issue` attribute is readable from schema 17, and this build can create it.
The reader case writes the new issue attribute with that build itself, through the real CLI and with no test hook.
The evidence records that writer beside the unchanged pinned producer's captures.
The reader preserves the exact `issue` kind and value, `steps`, text and ids through actual HTTP version blocks, the daemon's client and CLI listing.
Public admission creates the owner.
The real `register_plan` handler then refuses the retained declaration without starting the child.

Before any restart to the previous build, the previous producer's unchanged `dispatch doc-read` reads that version from the current server.
It reads both markdown and `--blocks`.
The previous daemon's `PlanDocument` also reads that version from the current server.
The CLI prints the task block exactly as the current version handler rendered it and lists `child plan_task`.
The previous daemon client's decoded attributes equal the handler's answer and the current client's read, including `issue` and `steps`.
The previous Dispatch build and its CLI then refuse the new stored document with `DOC_NEWER_CONTENT`.
The handler fixture producer separately exercises the manifests at 16, at 17 and at the version that creates `issue`, with real document services.

## views

The `views` case builds the checkout's web app (`DISPATCH_BUILD=<revision> bun --bun run build:web` in `packages/dispatch`, logged to `web-build.log`), which its Dispatch serves.
It runs in a separate project, `VIEWS`, and `views-browser.json` records the Chromium path and the build.
Use a short `TMPDIR` so both the daemon's worker socket and Chromium's profile socket fit.
The case prints both socket lengths and refuses a fallback to `/tmp`.
The operator sets the project's default mode to `a2` with the real `dispatch project-update`.
Public admission launches the A2 architect of the parent and of the child, and each registers on the session its launch reserved.
Each architect claims its own issue through Dispatch's claim route on a broker session credential.
The parent's architect takes in the unclaimed child and selects a plan whose task names the child as sub-owner.
The child's architect selects its original plan and requests one implementer.
The person approves the child's Verification document, whose check runs `after_merge`.

The daemon launches the implementer of that request, and its session registers and is ready.
`packages/dispatch/e2e/composed-work-views.ts` then opens the parent's Plan tab, follows its child link to the child's Steps tab, and keeps both pages open.
The fake runtime reports the implementer's process gone, and the supervisor launches the same request again.
The daemon records the first attempt `failed` (`process_lost`) and the replacement `starting` and `running` for the same request.
Both pages must show the failed attempt and the running replacement live, with no reload.
The replacement reports a pass through Dispatch on its own session's credential, the daemon ends that attempt, and the child's architect records the task done with `task_terminal`.
Both pages must then show the task done, the replacement's pass, the check's text with the standing `No result`, and no recorded evidence for that check.
The results read must answer the check `no_result`.

The case writes no session fact: every `session.fact_recorded` event of the child must be the project daemon's.
Each attempt runs once in the fake runtime, and the child's task holds one request.
The evidence holds both work records, the results reads, the report, the launches, the driver's log and screenshots of both pages at each phase under `views-pages/`.

## Evidence and controls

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

- Pinned-producer files go in `capture/`.

Keep `producer-manifest.json` and `producer-archive.sha256` beside each set.
Preserve the run's bytes.
Biome excludes this directory.
Keep logs, dumps and installed source archives out of the repository.
The pinned capture overlays one `_test.go` harness on the producer's archive.
It changes no production source or generated code.
It accepts only the two forms that producer can write, never owner/part or multi-task states.
The reader case adds only `packages/daemon/internal/dispatch/composed_previous_reader_test.go` to the previous archive, after building its Dispatch.
The `.go.in` source compiles only there: that release's `PlanDocument` client predates the checkout's `dispatchtest.Contract` constructor.
The reader controls install dependencies and apply one patch in a disposable copy of the committed head.
They require the named value or creatability assertion to fail.
`views-legacy-steps` selects the legacy Steps tab for the `VIEWS` project's child, so the child's page no longer reads the canonical work record; it requires `ASSERT child-steps-retry-agrees FAIL`.
It builds the web app from the checkout with only the patched Steps tab loaded from a private copy.
A build failure or a failure before the browser's named assertion is not a successful control.
A pull request that changes a patch, this driver or the code a patch applies to applies and builds that patch in the build graph, with no run ([control patches](control-patches.md)).
