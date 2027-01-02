# composed-workflows.sh

This driver exercises composed workflows through real Dispatch, the full daemon, the real `dispatch` CLI and local Git.
The default selects the available `readers` case.
The `upgrade` case checks task import on databases written by `legion-v34.1.0` and `legion-v35.2.2`.

`//scripts:composed_workflows_test` runs `--cases readers,upgrade` on x86_64 for Oh My Pi: the `readers` case, then the `upgrade` case.
Each driver run writes its Go report to a file of its own, and at the end the script joins those reports into the test's one JUnit report.
So `bazel/slow_tests.py` times each top-level test against its limit of 60 seconds ([which tests a CI job ran](../../../docs/testing/which-tests-a-ci-job-ran.md)).
If the runs pass but a run wrote no report of its own, or a report is missing or holds another test, the test fails.
The reader build takes the earlier server, CLI and daemon reader from one pinned archive and its frozen dependencies.
The upgrade build compiles each writer from its release's pinned source, module proxy and order stamp ([scripts/e2e/lib/composed-upgrade.bzl](../lib/composed-upgrade.bzl)).
It packs each writer's own pi-envoy and pi-legion with that release's frozen lockfile: that one action downloads the locked Bun packages, as the release source's own fetch does.
The test run itself reads no Git history and downloads nothing.
`//packages/envoy/internal/dispatch/pmdoc:pmdoc_test` runs the manifest assertion separately.

Run this proof in CI or a build Job, not in an issue pod:

```sh
bash scripts/e2e/composed-workflows.sh --cases readers --evidence-dir DIR
bash scripts/e2e/composed-workflows.sh --control remove-issue --evidence-dir DIR
bash scripts/e2e/composed-workflows.sh --control drop-client-issue --evidence-dir DIR
bash scripts/e2e/composed-workflows.sh \
  --capture-writer 4803fa099a4d9cf439f8814daa4d8f76bdf4ff65 \
  --forms ordinary-child,held-parent --evidence-dir DIR
```

Run it from the checkout you want to test and set `COMPOSED_WORKFLOWS_EVIDENCE_DIR` to keep the transcript.

The proof needs Go, Bun after `bun install`, git, jj, jq, tar, awk, python3 and libpq.
`LEGION_TEST_PG_DSN` must name an isolated loopback PostgreSQL server with pgvector and permission to create and drop databases.
Pinned writer capture also needs a `pg_dump` compatible with that PostgreSQL server.
The proof starts no database.
The shared [live-daemon harness](lib/live-daemon-proof.md#liblive-daemon-proofsh) starts NATS, using `LEGION_E2E_NATS_BIN` when supplied.
Only agents/runtime, the external listener and GitHub's external API have substitutes.
The reader case uses `githubtest.GitRepository` and real Git.
The reader case uses public admission and seeds no issue, claim or progress rows.

The available cases are `readers`, `child-wait-defaults`, `needs`, `unplanned-takeover`, `handover`, `subset`, `outside-verified-close`, `outside-backlog`, `launch-identity`, `review-pass-first`, `review-pass-merge-only`, `review-pass-ci-ok`, `review-pass-ci-ok-after-merge`, `nested-join`, `pod-plan-to-close`, `upgrade` and `views`.
The outside-work driver exercises child waits, qualified dependencies, takeovers, handovers and limited grants.
It uses project-scoped credentials from the real test broker and distinct PostgreSQL databases for Dispatch and both project daemons.
The controlled worker runs as a separate process and confirms the actual delivery through the daemon’s worker stream and task route before reporting to Dispatch as its own session.
The proof retains each Dispatch answer and each observed process start and report in the evidence directory.
An unread runtime population prints `UNKNOWN` and fails the case.
`child-wait-defaults` reads `GET /api/v2/issues/{key}/close` and asks the issue's proven project daemon to use the same revision on `POST /api/v2/issues/{key}/close`.
It requires Dispatch's verified `issue.closed` event to release the original child consumer and requires the separate aggregate close to name its open child.
The `needs` case requires the whole-issue milestone run as well as the qualified dependency cases.
The milestone run merges branches in the isolated Git repository, posts the observed GitHub delivery to a real Envoy listener, and waits for Dispatch's attributed `pull_request.finalized` events.
The document-only arm records a pass at the observed default-branch revision and holds its dependent until Dispatch closes the source through the typed route.
Without a readable typed writer or the attributed finalization, the case reports `UNKNOWN` and writes no completion record.
The separate open-child probe checks the earlier transitions and records verified close as `UNKNOWN`.
`outside-verified-close` requires one outside grant and one refused take, a report from the winning worker and verified close by the source daemon after the protected merge check.
`outside-backlog` has an outside team run a source task, then a person moves only the team's issue to Backlog.
The fixture holds the worker's scope stop after Dispatch closes the grant, and the still-live worker sends a fresh report in that window.
Dispatch must keep that report only as history and leave the current result unchanged.
The case requires a durable end of the launch, the earlier accepted prerequisite report, and no replacement launch when the move is replayed.
`launch-identity` confirms a launch using the recorded pull request event while GitHub would give a different repository ID.
It checks that Dispatch stores the event's repository ID, pull request ID and head, that a single worker starts, and that its report is accepted.
`review-pass-first` checks that an authored failure returns work to the implementer even after a GitHub approval.
`review-pass-merge-only` checks that merge-only checks can remain pending while the authored pass releases owner acceptance.
`review-pass-ci-ok` and `review-pass-ci-ok-after-merge` require the same authored pass to stand only after `ci-ok` succeeds, including when the pull request has already merged.
`nested-join` binds a parent task to a child issue whose two independent tasks start at once under the child's own team, and whose third task joins both on a protected pull request.
The parent's waiting task must stay unready through the protected merge, then start after the child's verified close in a worktree placed at the protected head that holds the joined head and both inputs.
A second child works on beside it, and the case fails if an architect of the tree is sent a notice that asks nothing of it.
It writes the count of the messages to each architect, by kind, to `nested-join-architect-messages.json` in the evidence directory.
`pod-plan-to-close` runs one issue from its owner plan to the daemon's close on a pod runtime that keeps the sandbox runtime's launcher-slot rules.
A planner, an implementer, a reviewer, the generated merger and the generated production tester each report at once, and no claim may start while its earlier process runs.
Each pod refuses each start it lacks the slot of once, and that start runs in the next pod within 10 seconds, while the orphan sweep keeps its production interval of one minute.
The `views` case needs the Chromium installation for Dispatch's Playwright suite.
Run `bash scripts/e2e/composed-workflows.sh --cases views --evidence-dir DIR` on the exact checkout to test.
The case keeps the parent Plan and the child's steps open while an assigned worker reports a failure and completes the replacement attempt.
It leaves the child's production check without a result and keeps screenshots from both pages in the private evidence directory.
Use `--control positional-child-steps` with a different evidence directory to replace only the child's browser read with the older positional reader in a disposable copy.
The control requires the child retry comparison to fail without a failure on the parent page.
`upgrade` runs alone or after `readers`.
A requested unknown, unavailable, duplicate, skipped, unmatched or incomplete case fails.
All available cases except `upgrade` use `TestComposedWorkflowsLive` subtests.
The shared run reads the top-level test's line with [lib/go-tests-passed.sh](lib/go-tests-passed.md), and the script makes it in a subshell, as the subshell's last command.
The script then reads each named case's line the same way, and its completion record, in its own `cases` check.
The reader's last line is `composed workflows cases: PASS …`, or `FAIL at <check>` (for a writer capture, `composed workflow writer capture cases`).

## Outside-work cases

Run the selected cases on a build Job from the candidate checkout.

```sh
bash scripts/e2e/composed-workflows.sh \
  --cases child-wait-defaults,needs,unplanned-takeover,handover,subset \
  --evidence-dir DIR
```

The daemon Go Job can stage a test-only patch on the earlier writer or a candidate patch on the integration head.
Use `LEGION_E2E_COMPOSED_JOB=red` for the earlier writer’s Dispatch probes.
The test checks behavior through the routes even when the earlier shell rejects the names.
Use `LEGION_E2E_COMPOSED_JOB=child-wait-open` on the candidate to run the open-child probe.
Its `child-wait-defaults-open-child.json` has `complete: false` and records the original child report and the two observed parent starts.

```sh
scripts/e2e/daemon-go-job.sh --ref REF --patch PATCH \
  --step 'packages/daemon:./internal/daemon:TestComposedWorkflowsOutsideJob' \
  --env LEGION_E2E_COMPOSED_JOB=needs \
  --env LEGION_E2E_COMPOSED_JOB_CONTROL=accept-dependency-cycle \
  --out DIR
```

Run controls before the candidate.
Give each invocation its own output directory.
The control requires a case failure and the named behavioral observation.

| Control | Case | Required failure |
| --- | --- | --- |
| `accept-dependency-cycle` | `needs` | Dispatch accepts the direct B–D dependency cycle. |
| `drop-removal-notice` | `needs` | The committed wait remains, and its architect gets no removal notice. |
| `live-manager` | `unplanned-takeover` | Dispatch grants a second team the live holder’s plan. |
| `management-fence` | `handover` | Dispatch accepts plan selection from the former manager after custody changes. |
| `parent-approval` | `subset` | Dispatch grants the foreign implementation while the source’s approval is pending. |
| `access-bypass` | `subset` | Dispatch grants the take when the daemon can only attest to another repository. |
| `omit-shutdown` | `outside-backlog` | The daemon records no end of the held launch, so the original process stays alive. |
| `accept-late-report` | `outside-backlog` | Dispatch takes the report sent after the move as the task's current result. |

For a candidate run, omit `LEGION_E2E_COMPOSED_JOB_CONTROL` and give `LEGION_E2E_COMPOSED_JOB` the comma-separated selectors.
Keep the Job configuration, patch, verdict, and `artifacts/composed-workflows-*` together.
These artifacts identify the single-node case evidence.
The broader workflow verification also needs the protected delivery and real-agent runs assigned to it.

## Reader release

The previous Dispatch build creates the reader case's database.
The last release that holds the covered migrations then serves on it until it has copied the delivery state of the older events, since the current build refuses a database that lacks a covered migration or that copy.
The server built with `testhooks` migrates it forward before the case's first step.
The `issue` attribute is readable from schema 17, and this build can create it.
The reader case writes the new issue attribute with that build itself, through the real CLI and with no test hook.
The evidence records that writer beside the unchanged pinned producer's captures.
The reader preserves the exact `issue` kind and value, `steps`, text and ids through actual HTTP version blocks, the daemon's client and CLI listing.
Public admission creates the owner.
The real `register_plan` handler then refuses the retained declaration without starting the child.

The previous producer's unchanged `dispatch doc-read` reads that version from the current server.
It reads both markdown and `--blocks`.
The previous daemon's `PlanDocument` also reads that version from the current server.
The CLI prints the task block exactly as the current version handler rendered it and lists `child plan_task`.
The previous daemon client's decoded attributes equal the handler's answer and the current client's read, including `issue` and `steps`.
A separate database stays on the previous Dispatch build's own schema.
The reader case copies the version's stored markdown and live document update into that database's fixture.
The previous Dispatch version endpoint must then return HTTP 409 `DOC_NEWER_CONTENT`, and the previous `dispatch doc-read` must exit with the same refusal.
The handler fixture producer separately exercises the manifests at 16, at 17 and at the version that creates `issue`, with real document services.

`producer-manifest.json` records production and harness revisions, the command, and the shared test harness's path and hash (`harness_file`, `harness_file_sha256`).
It records these for both reader and capture runs.
It also records the previous readers with their overlay's path, hash and build command.
Copied Go harnesses use each selected archive's module-derived import prefix, without changing other source bytes or the chosen historical API form.
`<role>-materialized-overlays.sha256` and `candidate-materialized-overlay.sha256` identify the installed copies separately from the canonical overlay inputs.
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
The `4803fa09` capture overlays one `_test.go` harness and accepts `ordinary-child` and `held-parent` only.
Capture overlays never change a producer's production or generated source.
The reader case adds only `packages/daemon/internal/dispatch/composed_previous_reader_test.go` to the previous archive, after building its Dispatch.
The `.go.in` source compiles only there: that release's `PlanDocument` client predates the checkout's `dispatchtest.Contract` constructor.
The removal controls apply one patch to a disposable copy of the committed head.
They require the named value or creatability assertion to fail.
A build failure is not a successful control.
Before it applies the patch, the control gives that copy node_modules of its own with `bun install --frozen-lockfile`.
A pull request that changes a patch, this driver or the code a patch applies to applies and builds that patch in the build graph, with no run ([control patches](control-patches.md)).

## Task workflow import

Run from the committed candidate with `LEGION_OMP_PATH` for Oh My Pi and set `TWO_TREE_EXPECT_CLIENT_COMMIT` and `TWO_TREE_EXPECT_CLIENT_TREE` to the candidate's independently recorded identities.

```sh
bash scripts/e2e/composed-workflows.sh --cases upgrade --seed writers --evidence-dir DIR
```

Each release's writer populates its own databases and runs an implementer in Oh My Pi.
The last Dispatch release that holds the covered migrations then serves on the writer's Dispatch database until it has copied the delivery state of the older events.
The candidate imports that work in three top-level tests, each in a driver run of its own, with its own broker, databases and daemons:

- `TestTaskWorkflowImportContinuesAReleasedWriterLive` imports the `legion-v34.1.0` writer's work.

- `TestTaskWorkflowImportContinuesAnOpenTurnLive` imports the `legion-v35.2.2` writer's work while the implementer's turn is open.

- `TestTaskWorkflowImportContinuesAnIdleImplementerLive` imports the `legion-v35.2.2` writer's work while the implementer is idle between two turns.

The imports run one after another, so that they do not compete for the machine.
An import that fails does not stop the next one.
`upgrade-exit.tsv` records each release's exit status.
Each import declares ClickHouse's reader of the notification stream, as a deployment has one, so a daemon stops without a 5-second wait for that reader.
The candidate retains the running pane and receives its legacy report during the import.
The test stops the candidate daemon before the Dispatch import transaction commits and checks that the transaction rolled back.
It then stops the candidate daemon at the committed import reply and at the committed report reply.
It reads the original worker's workspace path from the process and checks the same directory and report identity after recovery.
The evidence contains a `task-import-complete.json` and process logs for each import.
The idle import of `legion-v35.2.2` keeps its evidence in `legion-v35.2.2/idle_between_turns/`.

In the Bazel run, `LEGION_E2E_COVERED_MIGRATIONS_DISPATCH` names the server of that last release, and the script builds it from its commit when the variable is unset.
`LEGION_E2E_UPGRADE_WRITERS` names each writer's build, and `LEGION_E2E_UPGRADE_CLIENT` names the candidate's.
The candidate's build is a Git bundle of its sources, with its legion and legiond linked to that bundle's commit and to the candidate's order of the contract entries ([owner_order.txt](../../../packages/daemon/internal/daemon/owner_order.txt)).
The script clones the bundle as the client's tree, so the expected client identities are the bundle's.
`LEGION_E2E_UPGRADE_PLUGINS` holds the candidate's plugins, which the upgrade case alone takes as `LEGION_TEST_CHAIN_PLUGINS`; the server profile installs the writer's own.

## Early writer capture

The capture uses only pinned release archives.

```sh
bash scripts/e2e/composed-workflows.sh --capture-early --evidence-dir "$OUT/early"
```

The early route transfers one job-owned pair of databases from the pre-plan writer `0031d91331fc7f175b75e08c1b4aee00248d3620` to the planner writer and then to `7a5969af083f634b7d189a758c6760cabd0dbead`.
It uses the original project throughout and copies the stopped databases for the earlier controller's paused arm.
Each root an early writer records with its design gate open has an approved spec in that release's Dispatch.
The issue's owner writes the spec when Dispatch files the issue, and the person approves version 1 through Dispatch's review route.
The pre-plan writer's overlay does this before it records each root at admitted with its gate open on that spec.
The planner and `7a5969af` writers' own rigs already do it.
The standalone receipt is `v87-early-capture.json`.
The five earlier writer operations and the paused copy each have a separate driver log.

Where the job runner cannot use Git's network transport, set `LEGION_E2E_COMPOSED_ARCHIVES` to a staged directory containing `SHA256SUMS` and four `<full commit>.tar.gz` files: the three early writer revisions above and `b1ddce75e431fa459907f78c64122907951dd86b` for the capture coordinator.
Create each file with `git archive <full commit> | gzip -n`; do not repackage an expanded tree.
`SHA256SUMS` names the compressed files by their relative filenames.
The driver checks all four digests and Git tar commit IDs before building, then writes `verified-input-archives.sha256`.
As an alternative, `--history-repo DIR` reads the same pins from an already provisioned Git repository with full history.
Neither transport fetches Git history inside the capture job.
