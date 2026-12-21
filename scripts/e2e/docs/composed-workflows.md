# composed-workflows.sh

This proof uses real Dispatch, the full daemon, the `dispatch` command and local Git.
The default case, `readers`, checks readers of the plan task's `issue` attribute.
The `child-wait-defaults` case checks where an unbound child can hold its parent's work.
The `obsolete-holds` case checks the upgrade of a database that earlier releases wrote, including their obsolete holds, and the way back.

Run this proof in CI or a build Job, not in an issue pod:

```sh
bash scripts/e2e/composed-workflows.sh --cases readers --evidence-dir DIR
bash scripts/e2e/composed-workflows.sh --control remove-issue --evidence-dir DIR
bash scripts/e2e/composed-workflows.sh --control drop-client-issue --evidence-dir DIR
bash scripts/e2e/composed-workflows.sh --cases child-wait-defaults --control child-wait-all-prospective-starts --evidence-dir DIR
bash scripts/e2e/composed-workflows.sh --cases child-wait-defaults --control drop-default-child-input --evidence-dir DIR
bash scripts/e2e/composed-workflows.sh --cases child-wait-defaults --evidence-dir DIR
bash scripts/e2e/composed-workflows.sh \
  --capture-writer 4803fa099a4d9cf439f8814daa4d8f76bdf4ff65 \
  --forms ordinary-child,held-parent --evidence-dir DIR
```

The hosted registry invokes the script without arguments and gives it `COMPOSED_WORKFLOWS_EVIDENCE_DIR`.
Its row is `dispatch_only`, so a manual `e2e.yaml` run tests the exact branch head.
The nightly run excludes it.

The proof needs Go, Bun after `bun install`, git, jj, jq, tar, awk, python3 and libpq.
`LEGION_TEST_PG_DSN` must name an isolated loopback PostgreSQL server with pgvector and permission to create and drop databases.
Pinned writer capture also needs a `pg_dump` compatible with that PostgreSQL server.
The proof starts no database.
The shared [live-daemon harness](lib/live-daemon-proof.md#liblive-daemon-proofsh) starts NATS, using `LEGION_E2E_NATS_BIN` when supplied.
Only agents/runtime, the external listener and GitHub's external API have substitutes.
The reader case uses `githubtest.GitRepository` and real Git.
The reader case uses public admission and seeds no issue, claim or progress rows.

The stable case names are `readers,index,identity,needs,unplanned-takeover,handover,subset,upgrade,views,child-wait-defaults,disposition,obsolete-holds`.
`readers`, `child-wait-defaults` and `obsolete-holds` are available. `obsolete-holds` runs alone; it does not select the reader manifest or the separate `upgrade` case.
A requested unknown, unavailable, duplicate, skipped, unmatched or incomplete case fails rather than reporting a partial pass.
Each available case is one `TestComposedWorkflowsLive` subtest.
The shared run reads the top-level test's line with [lib/go-tests-passed.sh](lib/go-tests-passed.md), and the script makes it in a subshell, as the subshell's last command.
The script then reads each named case's line the same way, and its completion record, in its own `cases` check.
The reader's last line is `composed workflows cases: PASS …`, or `FAIL at <check>` (for a writer capture, `composed workflow writer capture cases`).

The previous Dispatch build creates and migrates the reader case's database.
The production build migrates it forward before the case's first step.
The `issue` attribute is readable from schema 17, and the production build creates it.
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

The child-wait case files an ordinary child through `dispatch issue`.
The default task finishes its running implementation on the same claim and entry, then waits before testing.
The owner stops that saved start and selects a valid plan whose new independent task starts while the child remains open.
On a separate parent with an explicit multi-task plan, adding an independent task starts it without a child wait.
The explicit plan can finish testing and merge, but the issue's close reports the open child.
The first control makes every prospective task wait and must fail at the new independent task's start.
The second control drops the default task's child input and must fail when it starts testing with the child open.
Use a different empty evidence directory for each control and the unmodified procedure.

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
The reader case adds only `packages/daemon/internal/dispatch/composed_previous_reader_test.go` to the previous archive, after building its Dispatch.
This overlay compiles that release's `PlanDocument` as a test binary.
The removal controls apply one patch to a disposable copy of the committed head.
They require the named value or creatability assertion to fail.
A build failure is not a successful control.
Before it applies the patch, the control gives that copy node_modules of its own with `bun install --frozen-lockfile`.
A pull request that changes a patch, this driver or the code a patch applies to applies and builds that patch in the build graph, with no run ([control patches](control-patches.md)).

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

The standalone capture is independent of the final integration commits. Use `pg_dump` from the test server's major PostgreSQL version or later:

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
The candidate proof runs this early cohort separately from the holds and agent-wait fixtures.
The standalone receipt is `v87-early-capture.json`; the five earlier writer operations and the paused copy each have a separate driver log.

Where the job runner cannot use Git's network transport, set `LEGION_E2E_COMPOSED_ARCHIVES` to a staged directory containing `SHA256SUMS` and four `<full commit>.tar.gz` files: the three early writer revisions above and `b1ddce75e431fa459907f78c64122907951dd86b` for the capture coordinator.
Create each file with `git archive <full commit> | gzip -n`; do not repackage an expanded tree.
`SHA256SUMS` names the compressed files by their relative filenames.
The driver checks all four digests and Git tar commit IDs before building, then writes `verified-input-archives.sha256`.
As an alternative, `--history-repo DIR` reads the same pins from an already provisioned Git repository with full history.
Neither transport fetches Git history inside the capture job.

The hosted route reads `scripts/e2e/composed-workflows-obsolete-holds-pins.json` from the branch under test.
Supply exactly `predecessor`, `agents_b`, `tree`, `s6` and `migration`: full lowercase commit hashes and the 14-digit integer version of the obsolete-holds migration.
The candidate must contain the integrated predecessor, and that predecessor must contain the `tree`, `s6` and `agents_b` revisions.
While Agents B is not on main, `agents_b` may be the literal `pending`.
Such a run checks every other input, writes `"provisional": true` in `obsolete-holds-complete.json`, prints `PROVISIONAL`, and is not the recorded `v-in-flight` result.
None of the inputs defaults to a branch head.
This checks source ancestry; it does not make the historical writer's rows evidence of what Agents B, the tree release or S6 wrote.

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
An unentered terminal place remains a native child-input wait at the same task and generation; it starts once when the real child closes.
The isolated project pause stays in force through the migration, the migration's way back run by `psql -X -v ON_ERROR_STOP=1` and the integrated predecessor's boot.
Reapplication keeps one pending delivery and the candidate delivers it after resume.
Separately, the early paused copy runs the ordered ways back and boots the actual `legion-v28.13.1` daemon while its original controller pause stays active.
Its schema comparison uses a fresh database migrated by that archive, with `step_starts.sign_off_placeholder` and the three documented retained shapes added only to the reference.
For each textless entry the migration writes the original open obligation but no empty start.
After rollback, reapplication and resume, the ordinary repair renders its tester prompt, delivers the same entry once, and closes that obligation.
The reviewer fixtures require no physical start before the ordinary round judge runs.
It resumes the undecided entry once, advances the current-head approval without launching a reviewer, and leaves the newer unapproved head in review.
Each case reads back the same technical handoff from Dispatch.
The failed-claim case also lets the ordinary start's lease expire after a failed finish and requires replay to keep the first confirmed delivery and launch count.
The plan cases take the same older unattested version with one warning, refuse a text-only later version, and finish on the original plan. The planner-block case keeps each original block under one default task.
The receipt and archive records identify the loaded commits and executable digests.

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
| `repeat-holds-launch` | Reading the first boot's observed launch twice fails the single-launch assertion. |
| `drop-holds-wait` | The occupied agent's legitimate wait has been lost or changed. |
| `v87-overlap` | The actual earlier daemon still serves, and the candidate cannot take the same project's lock or migrate its database. |
| `v87-omit-default-migration` | The entire embedded default-plan migration is absent. If a later migration fails before boot, `v87-whole-migration-omission.json` records that first error without claiming the missing-plan test ran. |
| `v87-lost-review-claim` | The earlier reviewing claim's exact token is missing from the project census. |
| `v87-missing-review-entry` | The earlier reviewer's actual report is refused at the missing persisted entry. |
| `v87-ended-pause` | The earlier controller ended the original pause before the candidate boot. |
| `v87-repeat-launch` | Reading the first boot's actual launch again fails the paused boot's launch comparison. |
| `v87-reject-stored-plan` | Applying the later-plan check at boot stops the grandfathered entry from continuing. |
| `v87-accept-later-plan` | The invalid text-only version is accepted and stored as version 2. |
| `v87-drop-owner-hint` | The earlier planner blocks survive, but the continued owner's launch omits the repair instruction. |

Each control requires an observed failure at the listed assertion and writes no `obsolete-holds-complete.json`.
For the last three controls, supply `--control-patch FILE` with the single production fault against the exact candidate revision.
The script applies the patch to a disposable candidate archive and records its digest.
A capture-only receipt does not substitute for a candidate run. A positive candidate run does not count as a negative-control result.
