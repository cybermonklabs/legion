# composed-workflows.sh

This driver exercises composed workflows through real Dispatch, the full daemon, the real `dispatch` CLI and local Git.
The default selects the available `readers` case.
The `obsolete-holds` case checks the upgrade of a database that earlier releases wrote, including their obsolete holds, and the way back.
The `upgrade` case checks task import on databases written by `legion-v34.1.0` and `legion-v35.2.2`.

`bazel test //scripts:composed_workflows_test` runs the `readers` case.
The build takes the earlier server, CLI and daemon reader from one pinned archive and its frozen dependencies.
The test uses no Git history or network download.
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
The `obsolete-holds` candidate case also needs psql, tmux and `LEGION_OMP_PATH`, an Oh My Pi that the released `legion-v28.13.1` checks when it boots, and curl where the release asset is not staged.
With `LEGION_E2E_COMPOSED_SEED_DUMP` set, that case also writes `pg_dump` custom-format dumps of the `v-in-flight` seed to the evidence directory (`v87-seed-daemon.dump`, `v87-seed-dispatch.dump` and the paused copy's `v87-seed-paused-daemon.dump`, `v87-seed-paused-dispatch.dump`), taken as the earlier releases' writers and boots left it, before any control and before this release's first `Store.Migrate`; it then needs a `pg_dump` compatible with the server too.
The proof starts no database.
The shared [live-daemon harness](lib/live-daemon-proof.md#liblive-daemon-proofsh) starts NATS, using `LEGION_E2E_NATS_BIN` when supplied.
Only agents/runtime, the external listener and GitHub's external API have substitutes.
The reader case uses `githubtest.GitRepository` and real Git.
The reader case uses public admission and seeds no issue, claim or progress rows.

The stable case names are `readers,index,identity,needs,unplanned-takeover,handover,subset,upgrade,views,child-wait-defaults,disposition,obsolete-holds`.
The outside-work driver runs `child-wait-defaults`, `needs`, `unplanned-takeover`, `handover` and `subset`.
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
`obsolete-holds` and `upgrade` each run alone.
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

For a candidate run, omit `LEGION_E2E_COMPOSED_JOB_CONTROL` and give `LEGION_E2E_COMPOSED_JOB` the comma-separated selectors.
Keep the Job configuration, patch, verdict, and `artifacts/composed-workflows-*` together.
These artifacts identify the single-node case evidence.
The broader workflow verification also needs the protected delivery and real-agent runs assigned to it.

## Reader release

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
The `4803fa09` capture overlays one `_test.go` harness and accepts `ordinary-child` and `held-parent` only.
Capture overlays never change a producer's production or generated source.
Every harness the script builds in an older release tree comes from commit `00e95d38` (`harness_source`), not from this checkout: those releases ran with the design gate, and the checkout's copies build only in the checkout.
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
The candidate retains the running pane and receives its legacy report during the import.
The test stops the candidate daemon at the Dispatch import transaction's commit, at the committed import reply, and at the committed report reply.
It reads the original worker's workspace path from the process and checks the same directory and report identity after recovery.
The v35.2.2 case resumes the earlier daemon after the documented way backs and checks that testing begins from the accepted implementation without restarting it.
The evidence contains a `task-import-complete.json` and process logs for each writer.

## Obsolete holds

The historical writer at `b1ddce75e431fa459907f78c64122907951dd86b` writes the holds through the old workflow and supervisor.
`failed`, `escalated`, `paused-failed`, `children-retro` and `children-merge` capture the holds.
`agent-wait` is a control: task `y` has never entered, and its agent already works on task `x`.
`textless-behind` and `textless-level` start with historical tester assignments that the phase-entry migration reads as given/served `0/0` and `1/1`, respectively.
The old boot writer opens each textless entry, and the real terminal claim handler holds it without changing the entry or its counters.
The three `review-handoff-*` forms preserve the reviewer's accepted technical handoff while the round is undecided, approved at the current head, or approved only at a head the pull request has since left.
The older plan cases use separate archives: `7a5969af083f634b7d189a758c6760cabd0dbead` writes `grandfathered-plan` and `later-unattested` before the attestation rules, and `a1d9a8204b6e00dbafd5e29ffbadbadb6c6b7de9` writes `planner-blocks` before parent attributes.
The retro-before-merge fixture calls the old run writer to select that historical line before it drives the review that produces the hold.
No fixture creates a held row with SQL.

The standalone capture is independent of the final integration commits.
Use `pg_dump` from the test server's major PostgreSQL version or later:

```sh
bash scripts/e2e/composed-workflows.sh \
  --capture-writer b1ddce75e431fa459907f78c64122907951dd86b \
  --forms failed,escalated,paused-failed,children-retro,children-merge,agent-wait,textless-behind,textless-level \
  --evidence-dir "$OUT/writer"
```

The standalone early cohort does not use a candidate revision or its migrations:

```sh
bash scripts/e2e/composed-workflows.sh --capture-early --evidence-dir "$OUT/early"
```

The early route transfers one job-owned pair of databases from the pre-plan writer `0031d91331fc7f175b75e08c1b4aee00248d3620` to the planner writer and then to `7a5969af083f634b7d189a758c6760cabd0dbead`.
It uses the original project throughout and copies the stopped databases for the earlier controller's paused arm.
Each root an early writer records stands on a spec approved in that release's Dispatch.
The issue's owner writes the spec when Dispatch files the issue, and the person approves version 1 through Dispatch's review route.
The pre-plan writer's overlay does this before it records each root at admitted.
The planner and `7a5969af` writers' own rigs already do it.
The candidate proof runs this early cohort separately from the holds and agent-wait fixtures.
The standalone receipt is `v87-early-capture.json`; the five earlier writer operations and the paused copy each have a separate driver log.

Where the job runner cannot use Git's network transport, set `LEGION_E2E_COMPOSED_ARCHIVES` to a staged directory containing `SHA256SUMS` and four `<full commit>.tar.gz` files: the three early writer revisions above and `b1ddce75e431fa459907f78c64122907951dd86b` for the capture coordinator.
Create each file with `git archive <full commit> | gzip -n`; do not repackage an expanded tree.
`SHA256SUMS` names the compressed files by their relative filenames.
The driver checks all four digests and Git tar commit IDs before building, then writes `verified-input-archives.sha256`.
The candidate case also reads `legion-v28.13.1-legion-linux-amd64.tar.gz` from that directory where it is there, the release's own `legion-linux-amd64.tar.gz`; otherwise it fetches that asset from the public release.
Either way the driver holds it to the digest the release published, `ddaa889a34225f2c9c62b54cf4f701b24a378af1ad348ed67980730fdb1af059`, and writes `v28-release-archive.sha256`.
As an alternative, `--history-repo DIR` reads the same pins from an already provisioned Git repository with full history.
Neither transport fetches Git history inside the capture job.

The hosted route reads `scripts/e2e/composed-workflows-obsolete-holds-pins.json` from the branch under test.
Supply exactly `predecessor` and `migration`: the full lowercase commit hash of the predecessor and the 14-digit integer version of the obsolete-holds migration.
The candidate must contain the predecessor, and the predecessor must not carry that migration.
A run is provisional while its continuation with real agents does not run: it writes `"provisional": true` in `obsolete-holds-complete.json`, prints `PROVISIONAL`, and is not the recorded `v-in-flight` result.
That step takes its staging route from the environment: `LEGION_E2E_COMPOSED_REAL_AGENT_GATEWAY_URL` (the model gateway), `LEGION_E2E_COMPOSED_REAL_AGENT_KEY_FILE` (the file holding its credential) and `LEGION_E2E_COMPOSED_REAL_AGENT_DISPATCH_URL` (the staging Dispatch).
With none of them set, `v87-early-complete.json` and `obsolete-holds-complete.json` say `"real_agent": "real-agent step not run"`.
A run that names only some of them fails.
No staging route yet holds a preserved session of `legion-v28.13.1` for a real agent to continue, so a run that names all three fails too, rather than passing without the step.
None of the inputs defaults to a branch head.
This checks that the candidate descends from the predecessor; it does not make the historical writer's rows evidence of what the predecessor wrote.

```sh
bash scripts/e2e/composed-workflows.sh --cases obsolete-holds \
  --holds-pins "$PINS" --evidence-dir "$OUT/obsolete-holds"
gh workflow run e2e.yaml --repo cybermonklabs/legion \
  --ref <candidate branch> -f script=composed-workflows-obsolete-holds
```

The hosted and explicit candidate routes run `TestComposedWorkflowsLive/obsolete-holds` and require `obsolete-holds-complete.json` for both cohorts.
The writer stops before the candidate migrates the same isolated PostgreSQL databases; the hosted route transfers them in place and uploads no database dumps.
Before the candidate starts, each entered hold requires an ordinary open obligation for the exact saved claim, session, generation, task, place and entry.
When the saved prompt can be sent without rejudging a review, the migration also queues one ordinary start.
An unentered terminal place gets no wait on the children:
the candidate starts it once, at the same task, generation and place, while the real child is still open.
The check fails if the child is already closed when the place starts, since that start would show nothing about a wait.
The isolated project pause stays in force through the migration, the migration's way back run by `psql -X -v ON_ERROR_STOP=1` and the integrated predecessor's boot.
Reapplication keeps one pending delivery and the candidate delivers it after resume.
Separately, the early paused copy runs the ordered ways back and boots the released `legion-v28.13.1` executable while its original controller pause stays active.
That is the `legion` of the release's `legion-linux-amd64.tar.gz`, whose sha256 `e3e401688a99d9f525570e7894ac72b6373c5e20d13c4cad39f462ca95ef960c` and `legion version` the driver checks, and whose running process it reads from `/proc`.
It runs `legion config check` and `legion start` on the tmux runtime that release ships, beside the archived v28.13.1 Dispatch, and reads its `/healthz` and `/legion/v1/state`.
For 30 seconds after it serves, the driver reads each claim's recorded process and the panes of the daemon's tmux server:
a new process or a pane is a launch, and `v87-earlier-boot-launches.json` must list none.
Its schema comparison uses a fresh database migrated by that archive, and adds to that reference alone a fixed, checked-in list of what the migrations after that release that carry no way back (`v87NoWayBackShapes` in `composed_workflows_v87_rollback_live_test.go`) and `step_starts.sign_off_placeholder` add or replace (`v87NoWayBackAdded` and `v87NoWayBackReplaced` in `composed_workflows_v87_no_way_back_definitions_live_test.go`), never those migrations' SQL as the candidate embeds it.
The way back fails when the migrations it left without a way back are any other set.
After the migrations, every record the seven tables held before is still there, by its key (an issue, claim, pause, stored plan or plan task) or by its issue (a step start or a phase).
So is every record of the seven evidence tables main holds (`task_attestations`, `defects`, `check_states`, `check_state_sets`, `close_reads`, `close_comments` and `production_checks`), by its primary key, after the migrations and again after the first candidate boot;
an attestation is read by its key before `20261222161400_attestation_block_identity`, which adds `task_block_id` and `attester_block_id` to it.
Only `defects`, `close_reads` and `production_checks` exist in the earlier releases' schema, and the writers' seed writes no row to any of the seven; a real-copy seed can.
While `dispatch read` still shows the legacy parent's child open, the parent stands in `awaiting_children`, its wait on the child holding the start of implementing.
The person then closes the open child with `dispatch issue-update --status done` and reads it with `dispatch read`, with a personal token of the person.
The parent then returns to implementing, and its implementer claim continues in the session it held while it waited.
Each owner gives its plan versions with `dispatch artifact --force` in its own session, the architect claim's session the earlier release recorded, with the scratch Dispatch's agent token.
Both run this checkout's command line client against Dispatch's own routes.
For each textless entry the migration writes the original open obligation but no empty start.
After rollback, reapplication and resume, the ordinary repair renders its tester prompt, delivers the same entry once, and closes that obligation.
That delivery sets the tester claim's given entry to the entry and leaves its served entry where the history left it (`0` for `textless-behind`):
a served entry moves only when a confirmed task retires.
The migration releases each reviewer fixture as a completed step: it writes no start, obligation or point for the reviewer.
The booted daemon starts and launches no reviewer:
it advances the current-head approval to accepting, and leaves the undecided round and the newer unapproved head in review.
Each case reads back the same technical handoff from Dispatch.
The failed-claim case also lets the ordinary start's lease expire after a failed finish and requires replay to keep the first confirmed delivery and launch count.
The plan cases pin main's behaviour.
Each unattested plan goes on at boot with its plan as stored.
Legion takes the same older unattested version again with one warning.
Legion refuses a text-only later version of the second unattested plan, which changes the text of its unattested task, with `409 PLAN_REFUSED` naming that task, so that plan stays at version 1.
Each goes on with the steps its plan stored and starts no tester or reviewer.
The grandfathered plan reaches done; the second unattested plan, whose change no independent pass checks, stops in merging and nothing of it merges.
The planner-block case keeps each original block under one default task.
The `planner-blocks` writer predates role profiles, and the textless writer opens its tester's run with no launch profile, so the candidate's first launch of that implementer or tester ends the stored run and starts the same step again under the same claim and entry (a relaunch on another role profile).
The stored-entry check accepts that later run only when each run from the stored one is ended at the same claim, entry and entry text, and the daemon's log names that many relaunches on another role profile of the place.
`TestComposedWorkflowsObsoleteHoldsKeptEntry` (`-tags e2e`, PostgreSQL only) checks this rule.
With `LEGION_E2E_COMPOSED_KEPT_ENTRY_CONTROL=kept-entry-no-split-log` (no relaunch line) or `kept-entry-changed-text` (another entry text on the second start), it must fail with `obsolete-holds stored plan did not keep its implementing entry`.
The receipt and archive records identify the loaded commits and executable digests.

### The seed: `--seed writers|real-copy`

`--seed` chooses the database the early cohort starts from.
`writers`, the default and the public hosted run's, is the database the pinned earlier writers write, as above.
`real-copy` restores a copy of a real project's database off production, which a private Job names in `LEGION_E2E_COMPOSED_V87_COPY` (an absolute path or a `file://` URI) and which `pg_restore` restores with no owner, privilege or comment.
It takes the gated documents of that project's issues from a dump of production's Dispatch database, which the Job names in `LEGION_E2E_COMPOSED_V87_COPY_DISPATCH` the same way.
The names and the records of either never reach a tracked file, a commit, a pull request, a GitHub comment or a public run.
The script refuses `real-copy` in a hosted run (`GITHUB_ACTIONS=true`), writes `PRIVATE-DO-NOT-UPLOAD` into the evidence directory, and the receipts say `"private": true`; keep that evidence in the private Job's output.
The route runs in this order, and no statement of the harness writes a row of the daemon's database:

1. The Dispatch of `0031d913`, the oldest release that serves the copy, imports each issue of the copy's project at the status the copy stores, through Dispatch's own routes, in key order.
   A number the copy holds no issue at is an issue of its own, which the import closes.

2. Each named case the copy cannot carry is written by the oldest release whose own writer produced it in production.
   `0031d913` writes the four pre-plan forms into the copy's project:
   the walk takes each to done on the stand-in GitHub, which serves the walk's own repository alone, so no issue of the copy, whose repositories are real, can be one of them.
   `a1d9a820` writes the planner's blocks with no parent into the plan document of the scratch Dispatch's copy of that issue.

3. `legion-v28.13.1`'s own `Store.Migrate` brings the copy to that release's schema, and its Dispatch migrates the scratch Dispatch's database (`TestComposedWorkflowsSealV87` with seal `migrate`).

4. Each document a design gate of the copy's own issues names comes from the Dispatch dump under its own id, at its stored approval.
   Dispatch draws a new document's id itself, so its routes cannot keep the id a gate names.
   The run first writes the owner's limits for this step into its log.
   `pg_restore -t` restores only the dump's three document tables (`artifacts`, `artifact_versions`, `artifact_reviews`), never the whole dump, into a scratch schema in a database of the Job's own.
   The harness then copies into the scratch Dispatch's database, in one transaction, the rows of those documents alone (each document, its versions and its reviews), and drops the scratch schema.
   The run fails where a table's columns differ from the scratch Dispatch's (no column is adapted), where the scratch Dispatch's own constraints refuse a row (such as a review that names an approval ask, which the copy does not take), or where the dump holds none of the documents.
   `legion-v28.13.1`'s Dispatch then serves each document to a person at the version the dump stores.

5. That release's own writers add what it produces: the two unattested plans, and each boundary issue and claim state the copy lacks.
   A boundary issue of the copy counts where the checks can read it as one (its phase, generation 1, no plan and no step start).

`v87-copy-writers.json` names, for each case, the commit whose writer put it into the copy, or `copy` where the copy holds it; it holds no key, title or row of the copy.
`v87-copy-census.json`, which is private, also holds the copy's keys, the number of imported issues, the counts of the gated documents step 4 took and of their approval states as Dispatch serves them, and the count of the copy's own issues in each phase, which every step carries and the record and claim checks read but the walk does not take to done.

Run each negative case separately with `--control NAME` and a fresh evidence directory:

| Control | Required failure |
| --- | --- |
| `missing-holds-fixture` | The case cannot read the required writer receipt. |
| `omit-holds-sql` | The historical issue is still held before daemon startup. |
| `omit-holds-start` | No ordinary start is queued for the entered run. |
| `duplicate-holds-start` | Two ordinary starts are queued for the same entered run. |
| `fresh-holds-entry` | The ordinary start does not name the saved entry. |
| `lose-holds-claim` | The restored issue no longer has the writer's claim. |
| `end-holds-pause` | The compatible paused arm loses its active pause before the scheduled resume. |
| `repeat-holds-launch` | Once the daemon stops, the runtime it launched through takes the failed case's one launch of the entered claim again, so the single-launch assertion counts two launches of that claim in the runtime's record. |
| `drop-holds-wait` | The occupied agent's legitimate wait has been lost or changed. |
| `v87-overlap` | The actual earlier daemon still serves, and the candidate cannot take the same project's lock or migrate its database. |
| `v87-omit-default-migration` | The entire embedded default-plan migration is absent. If a later migration fails before boot, `v87-whole-migration-omission.json` records that first error without claiming the missing-plan test ran. |
| `v87-widen-no-way-back` | `20261202073007_answer_questions_holds_decision.up.sql` writes one column more, with the fixed list unchanged, so the early way back's schema comparison finds one unexpected definition. |
| `v87-lost-review-claim` | The earlier reviewing claim's exact token is missing from the project census. |
| `v87-lose-issue-record` | The admitted issue, deleted after the before read, is a record the migrations lost. It is the red of the record check, not one of v-in-flight's ten controls. |
| `v87-missing-review-entry` | The earlier reviewer's actual report is refused at the missing persisted entry. |
| `v87-ended-pause` | The earlier controller ended the original pause before the candidate boot. |
| `v87-repeat-launch` | Once the paused boot stops, its own runtime, the one its daemon launched through, takes each Spawn and Resume of the first boot again. The two-boot launch check, which every run makes on the paused boot's runtime record, then finds a claim that launches two times. |
| `v87-reject-stored-plan` | The missing-attester refusal, applied at boot as well as at registration, stops the first issue with an unattested task before its stored entry continues. |
| `v87-accept-later-plan` | The missing-attester refusal, dropped for a later plan version only, lets Legion take the second issue's text-only version at registration. |
| `v87-drop-owner-hint` | The earlier planner blocks survive, but the continued owner's launch prompt lacks the sentence of `architect.md` on a planner's blocks with no `parent`. |

Each control requires an observed failure at the listed assertion and writes no `obsolete-holds-complete.json`.
For the last three controls, supply `--control-patch FILE` with the single production fault against the exact candidate revision.
For `v87-drop-owner-hint`, that file is `scripts/e2e/controls/composed-workflows/v87-drop-owner-hint.patch`.
The script applies the patch to a disposable candidate archive and records its digest.
A capture-only receipt does not substitute for a candidate run.
A positive candidate run does not count as a negative-control result.
