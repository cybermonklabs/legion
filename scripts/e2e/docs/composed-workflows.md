# composed-workflows.sh

This proof checks composed workflows through real Dispatch, the full daemon, the real `dispatch` CLI and local Git.
The default selects `readers`.

Run this proof in CI or a build Job, not in an issue pod:

```sh
bash scripts/e2e/composed-workflows.sh --cases readers --evidence-dir DIR
bash scripts/e2e/composed-workflows.sh --cases unplanned-takeover --evidence-dir DIR
bash scripts/e2e/composed-workflows.sh --cases handover --evidence-dir DIR
bash scripts/e2e/composed-workflows.sh --cases subset --evidence-dir DIR
bash scripts/e2e/composed-workflows.sh --control remove-issue --evidence-dir DIR
bash scripts/e2e/composed-workflows.sh --control drop-client-issue --evidence-dir DIR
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
Repository operations use `githubtest.GitRepository` and real Git.
The public-admission fixture boots the full daemon without seeded issue, claim or progress rows.

The stable case names are `readers,index,identity,needs,unplanned-takeover,handover,subset,upgrade,views,child-wait-defaults,disposition`.
`readers`, `unplanned-takeover`, `handover` and `subset` are available.
A requested unknown, unavailable, duplicate, skipped, unmatched or incomplete case fails rather than reporting a partial pass.
Each available case is one `TestComposedWorkflowsLive` subtest.
When the command selects several cases, each gets its own broker and evidence subdirectory.
The shared run reads the top-level test's line with [lib/go-tests-passed.sh](lib/go-tests-passed.md), and the script makes it in a subshell, as the subshell's last command.
The script then reads each named case's line the same way, and its completion record, in its own `cases` check.
Its last line is `composed workflows cases: PASS …`, or `FAIL at <check>` (for a writer capture, `composed workflow writer capture cases`).

## Taking in unplanned work

`unplanned-takeover` starts with databases migrated by the pinned producer's Dispatch build and daemon store code.
The current binaries migrate both stores before the case writes its first issue.
The case creates issues with the CLI and moves them through the dashboard's person-authenticated route.
It verifies the actor on each status event and seeds no workflow, claim or plan rows.

- The queued root waits at a full admission cap.
  A take-in reserves it before a slot frees up, so the admission pass cannot open a root for it.
  It waits for the new owner's plan without a slot.
  Once the owner registers `selected` (an implementer, then the tester that attests its work), its first worker is the selected implementer on the original issue key.
  The ordinary child architect belongs to the taking tree, not to a revived root.

- The released root had an architect but no plan.
  A person parks it in backlog and waits for cleanup to release the holder, then returns the issue to todo.
  The new tree takes it without reopening the old one.

- The promoted root had a queued architect start but no acting worker.
  An outbox barrier holds the original row before it leases, and the test releases it after take-in.
  The row finishes without a root launch.

- The live-manager and silent-holder roots keep their architect claims.
  The silent architect goes idle after a real worker-stream turn.
  Both requests return HTTP 409 with the session's name and change no Dispatch link, event, daemon issue record or claim.

- Two architects request the same issue at the fact transaction barrier.
  The outbox holds the winning reservation while the other request is refused with the winner's tree.

The daemon restarts with the stored Dispatch receipts queued for redelivery and an outbox row whose finish was lost.
The proof checks one Dispatch receipt and one adopted generation for each accepted issue, and one execution of the selected step.
`unplanned-takeover-complete.json` names the rows and records the migration counts, winning tree and replayed row.

## Handing over planned work

`handover` uses the same upgraded Dispatch and daemon stores as `unplanned-takeover`.
It creates its issues, plans and question through the CLI, and registers and completes real steps through the daemon.

- An independent root registers three tasks, commits work to its branch and records a tester's passing verdict.
  The next reviewer cannot start, a dependent task remains unclaimed, and a question stays open.
  A person parks the root and its architect's claim ends.
  Another tree takes over the work under a new parent at the same generation.
  The issue starts with no explicit repository and resolves to the project's default, `acme/widgets`, rather than the taking tree's `acme/coordinator`.
  Dispatch sets the issue's repository to `acme/widgets` during reparenting, so its effective repository stays the same.
  The seeded defect remains open.

- A second root has a live architect and a worker in a confirmed step.
  A request without the architect's acknowledgement returns HTTP 409 and changes no claim, record, reservation or Dispatch event.
  The architect acknowledges the same operation and the taking tree keeps the existing parent.
  The daemon restarts with the reservation held before the ownership write.
  It restarts again after ownership changes, with the receipt pending replay.
  It refuses the old manager's plan and acceptance, then accepts the worker's completion in the original session and attempt.
  The environment moves into the taking tree at the same generation once the remaining owner step and the old claim end.
  The new manager registers a version with an added task, which runs and reaches acceptance under a fresh architect session.

The proof compares task positions, Git branch heads, step attempts, verdicts and open questions across the transfer.
It reads the recorded defects before and after and compares the Dispatch issue reads except for parent, sequence, update time and `approval_gate[*].step`.
The latter labels approval entries by the current tree's gate and can change without a change to the approvals or the recorded design gates.
For the reparented issue, the proof expects an explicit repository and one increment of `rank_revision`.
The rank itself must not change.
It requires one managing owner and no new branch, run, pod launch, claim or check pass from the transfer.
The daemon keeps a temporary management row while the live workflow has open steps.
`handover-complete.json` records each row's operation, generation, receipt and step IDs, the compared Dispatch fields and the independent root's defect.
`producer-manifest.json` records the handover harness hash.

## Claiming a ready subset

`subset` uses real Dispatch and the daemon on the upgraded stores.
A person moves a running root under the claiming tree in Dispatch.
The source keeps its own architect, plan and work.

- Two source tasks share an implementer.
  The claim holds one task's Dispatch write while the implementer finishes the other task's first step.
  A new source plan version makes the source scheduler reconsider the waiting task while the claim is pending.
  The original scheduler cannot start it.

- Dispatch commits the reservation before the daemon receives its answer.
  The restarted daemon replays the write and settles one receipt.
  The claimed task runs once on the claim's agents, using its original block, branch and generation.
  A repeat of the operation creates no new run.

- The claiming architect cannot select the source's next plan version.
  The source architect can select it while other source work continues.
  An earlier worker's completion cannot advance the claimed task's current step.
  The implementation author cannot record a pass.
  Dispatch shows the actual worker sessions and their head, and the independent checker's attestation.
  A person's Steps read shows the claiming tree and reservation on the original task, not on the unrelated source task.
  The source remains open after the claimed task passes.

- The claiming tree's approval cannot start an unapproved source task.
  That task starts on the claim's agent after its own approval.
  A claim outside the composition does not reserve or start work.

`subset-complete.json` records the operations, original task identities, executor claims, step runs, heads, verdicts and the reservation a person reads.
Its dependent-result row is not exercised because it requires qualified cross-issue needs.
`producer-manifest.json` records the subset harness hash.

## Reader and writer capture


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
The pinned capture overlays one `_test.go` harness on the producer's archive.
It changes no production source or generated code.
It accepts only the two forms that producer can write, never owner/part or multi-task states.
The reader case adds only `packages/daemon/internal/dispatch/composed_previous_reader_test.go` to the previous archive, after building its Dispatch.
This overlay compiles that release's `PlanDocument` as a test binary.
The controls archive one `HEAD` commit and apply the patch from that archive.
The control run's `producer-manifest.json` records that same revision.
Commit source and patch changes before measuring a control: it does not copy working-tree edits or untracked files.
`remove-issue` and `drop-client-issue` require the named reader assertion to fail.
`exclusive-ownership`, `plan-before-start`, `silent-holder` and `live-manager` select the takeover case and require its named [assertion](control-patches.md#take-in-assertions) to fail.
`fresh-adoption`, `management-fence`, `skip-acknowledgement`, `forget-skipped` and `inherited-repository` select `handover` and require their named [assertions](control-patches.md#handover-assertions) to fail.
`issue-wide`, `both-schedulers`, `stale-completion`, `parent-approval` and `access-bypass` select `subset` and require their named [assertions](control-patches.md#subset-assertions) to fail.
Neither a build failure nor a fixture failure satisfies a control.
The control installs the copy's dependencies with `bun install --frozen-lockfile`.
A pull request that changes a patch, this driver or the code a patch applies to applies and builds that patch in the build graph, with no run ([control patches](control-patches.md)).
