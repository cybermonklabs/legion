# completion-rollback.sh

This non-hosted proof runs four isolated rollback traces with real Oh My Pi or Claude Code panes, including the existing H → R → H preservation path.
H is the checkout under test, and R is the published canonical completion-support tag recorded by the rollback-promise inventory.
It does not roll back a deployed database or authorize a release.

## Inputs and route

Run the commands through the prepared remote-test builds-Job route, not in an issue pod or a GitHub-hosted e2e job.
Use the inventory's published R, its exact commit, release archive and image digests, and stamped contract entry map.
Do not substitute an interim release or H for R.

The wrapper takes `--support-ref R`, optional `--claude`, and optional `--pairings FILE`.
Supply the recorded inventory through `--pairings` or `LATE_COMPLETION_PAIRINGS`; the wrapper refuses a run with neither.
Its support tag, commit, entry stamp and published image/archive digests must bind the selected R.
The shared two-tree preparation resolves and fetches the named tag, obtains main's history, computes each build's release-order stamp, and builds the selected daemon and H helpers.
The live constructor installs each build's plugins from that build's own source, so R's launches run R's executable and plugins.
A source rebuild is identified by its own executable digest, not claimed to be the published archive's binary.
`LEGION_E2E_TWO_TREE_INPUT` points to the prepared build identities, expected server/client trees, backend, pairing row and receipt paths.
`LEGION_E2E_TWO_TREE_MODE=rollback` makes the live constructor boot H first while retaining R as the downgrade target.
The row is `rollback:<support tag>:omp` or `rollback:<support tag>:claude`.
The pairing inventory keeps every promised historical window, including unresolved ones; an immediate-support result does not prove a further pre-support rollback.
The row names a driver route, not a unique build pairing or rollback window.
A receipt must retain its exact server/client builds and matching promise identities; it cannot satisfy other image layers or windows merely because their route strings match.
`LATE_COMPLETION_PROMISE_RESOLUTIONS` can name the shared harness's JSON array of explicit promise resolutions, each retaining its id, source window and qualification.
An unresolved or unbound inventory is not a compatibility pass.

Required host inputs are `LEGION_OMP_PATH`, `LEGION_TEST_PG_DSN`, a writable `TMPDIR`, and, for Claude, `LEGION_TEST_CLAUDE`.
The PostgreSQL server must be loopback PostgreSQL 18 with pgvector and pg_textsearch, with a login that can create the isolated daemon and Dispatch databases.
The script requires Go, the checkout's Bun and dependencies, jj, git, tmux, psql, jq, awk, tar and Python 3.
`LEGION_E2E_NATS_BIN` can name a prepared nats-server v2.15.3 or later; otherwise this wrapper builds v2.15.4, the version `packages/envoy` pins, into the run's scratch directory.
The traces share one broker, which the next trace resets only after the preceding trace's clients and daemons have stopped.
The existing reset refuses an older broker.
Every model endpoint is the existing local model stand-in, but the daemon, Dispatch, broker, host, plugin and requests are real.

`COMPLETION_ROLLBACK_EVIDENCE_DIR` selects the retained evidence directory.
It defaults to `LATE_COMPLETION_EVIDENCE_DIR`, then to a fresh directory under `TMPDIR`.
`LATE_COMPLETION_PAIRINGS` and `LATE_COMPLETION_RECEIPTS` retain the shared matrix input and receipt interfaces.
`TWO_TREE_EXPECT_SERVER_TREE` and `TWO_TREE_EXPECT_CLIENT_TREE` can declare independently recorded tree identities.
A declared tree mismatch or a support tree equal to H fails before it can count as a cross-release pass.

## Lifecycle and observations

The Oh My Pi case is `TestStepRunRollbackAndReapplyWithTheNewPaneLive`.
The Claude case is `TestStepRunRollbackAndReapplyWithTheNewClaudePaneLive`.
Each runs `rollback-reapply`, `rollback-reviewer`, `rollback-merger` and `rollback-r-continuation` sequentially.
Every trace has its own store, issue, evidence directory and `subcase` identity.
All four must run before the backend writes one pass receipt; a skipped trace writes none.
Both hosts use the shared separate-process launcher and shipped tmux runtime with an isolated HOME, state directory, socket and pane workspace.
Stopping a daemon leaves that tmux server and its panes alive.
Cleanup stops only the trace's isolated processes and tmux server.

Each trace starts H with valid task, run and claim data and credentials minted for the real pane.
A real implementation completion and a failing tester completion return the issue to implementing.
That produces a completed implementation run, a completed tester run and a second live implementation run for the downgrade to fold.
The second H implementation turn is held at its model endpoint.
Its Dispatch handoff is written as its actual registered session at the pushed head.
The reviewer and merger traces then complete that implementation under H and drive H's ordinary testing and review transitions before holding their selected role.
At least one actual saved pull-request selection must exist before its metadata is discarded.

The evidence records H and R refs, commits and trees, daemon/helper release-order stamps and entry maps, and executable/plugin digests.
JavaScript plugin identity is its source build, registered contract number and immutable launch-selected package paths and file digests, not a claimed embedded entry map or loaded-JavaScript attestation.
The original session, launch generation and pane/shim/bridge/host PIDs and host start time are separate observations.
`loadedBundleSha256` remains `null`, and the transcript keeps `loaded-bundle-sha256=unavailable`.

Before stopping H, the proof records unresolved pod-replacement preparations and requires that read to be empty.
The current daemon must resolve a preparation before downgrade.
An older daemon does not honor it.
The proof then stops H alone and extracts the actual fenced command from [The ways back a rollback runs](../../../docs/kubernetes/the-ways-back-a-rollback-runs.md#the-ways-back-a-rollback-runs) in H's checkout.
It substitutes the resolved target tag and private connection inputs, then executes that command against the isolated store.
The command selects migrations by the store's recorded set minus the target tag's files, in reverse `applied_at` order with version as its tie-breaker.
The driver does not compare version numbers to infer release membership.
It matches the printed SQL against native migration-header helpers, retains each complete header and supplemental rollback document, and gives each printed way back to its own `psql -X -v ON_ERROR_STOP=1` execution.
It does not copy migration SQL into the test or wrap all ways back in another transaction.
The target release's migration prerequisites still apply; a SQL refusal is a failed pairing, not permission to skip that group.
Where both are selected, `saved_start_pull` must precede `step_runs`, declared waits must be removed before runs fold, and task attestations must be removed before join waits narrow.

The evidence keeps the exact executed command, printed groups and SQL, per-group psql output, whole-run and outbox snapshots, and schema-version reads before and after each group.
The schema captures run `psql -X -A -t -v ON_ERROR_STOP=1 -c 'select version, applied_at from schema_version order by applied_at desc, version desc'` against the isolated database.
They retain both version and application time rather than only a maximum version.
The private pgpass file is mode 0600 under scratch and is removed with the test's scratch directory.
Neither that file, a password-bearing URL, a boot token, a session secret nor a grant is printed or copied into evidence.

R boots as its actual executable, with R's own plugins and helpers selected for every new launch.
The held H pane retains its original processes and immutable H package paths and file digests.
This is a coordinated tmux rollback: the hosts' launch bundle moves back to R with the daemon.
A tmux launch installs no plugin and runs the bundle its host selects, while a Kubernetes launch installs the daemon's own plugin pair (`runtime.PluginInstall`).
This proof does not support a daemon-only rollback on a tmux host whose launch bundle stays H.
A run that forces a fresh H launch onto R tests the stale-plugin fence, not compatibility, and its refusal is no pass.

Both real hosts use normal tmux stale-plugin policy.
The runtime is relaunchable, and neither host has the Kubernetes+Claude `noPluginInstall` exception.
Outside these tmux traces, R also keeps a fresh registration when `PluginRelaunchable` is false; on Kubernetes, that includes a daemon with no plugin pair.
The existing rollout qualification records both the deployed backend selection and the daemon's plugin-pair presence.
R serves a retained H claim while its agent is working in its original turn; it refuses a stale idle caller and relaunches onto the host's currently selected R bundle.
There is no synthetic exemption or required fresh H registration at R.

### Retained implementation and reapplication

`rollback-reapply` preserves the existing H → R → H path.
`retained-session-pids-at-support` requires the original H session, generation, pane/shim/bridge/host processes, host start time, registered contract, helper digests and immutable selected package paths and file digests before any record or completion operation.
A replacement pane fails this checkpoint even if it can complete afterward.
The held H implementation then calls the shipped completion tool under R.
The proof reads its actual `completionPhase`, tool result and R's completion response, including the handoff id, version and commit.
Its next tester start must be queued and confirmed by the real turn that reaches the model endpoint.
That tester is R's own launch and remains held.

The proof stops R and boots H on the same store, requiring H to reapply every removed migration.
Discarded saved selections remain unknown and the discarded first-start marker remains false; no text reconstructs them.
The retained runs keep their identities, records, timestamps and commit columns.
Reapplication restores the pod-replacement preparation fields empty, without recreating an earlier preparation.
`retained-support-turn-at-reapply` requires the tester's original R identity and selected package files while H serves its held turn.
That tester writes its own Dispatch record and completes through the real tool under H, and H's next reviewer start must be queued and confirmed by its real turn.
The implementation handoff retains its id, version and head.
The completed H implementation and failed tester records are compared by id and complete native value with Dispatch's records from before the downgrade.

### Retained reviewer

`rollback-reviewer` lets an actual H reviewer submit its approval on H and holds the reviewer's completion while the issue is still reviewing.
The proof runs the documented downgrade and boots R with R's own launch bundle.
It requires the original H reviewer identity and sends a GitHub check settlement for the approved head.
On R, the resulting mergeability read moves the issue to accepting while the reviewer still holds its completion.
The proof requires a real R-served record with `completionPhase=reviewing` and that claim's ended default review run.
The held H tool makes one completion request under R, naming its actual review handoff id, version and head.
R must take it with 200, retain that handoff on the reviewer's state row and leave the issue in accepting.
The existing finished-implementer and finished-tester late-repeat fences remain checked.

### Retained merger

`rollback-merger` first lets H take the reviewer's report and the real architect's sign-off.
H's actual merger takes its merging task and is held with its delivery generation, phase entry and commit recorded.
After the documented downgrade, R must retain that original H pane and serve its real merging record.
A real Dispatch child holds the eventual close while the merge event moves the issue to verifying.
The owed completion mark must be set and no receipt may already exist.
The merger's first completion under R must receive one 200 at the merge commit with no fabricated handoff record.
Its receipt must match the original run generation and entry and clear the owed mark.
A repeat must receive `409 HANDOFF_ALREADY_RECORDED`.
A completion at another commit after the step ended must receive `409 HANDOFF_NOT_CURRENT_PHASE`.
Both refusals leave the receipt, cleared owed mark and unrelated issue/task records unchanged.
The existing API no-run and wrong-run controls remain separate checks; the ended-step refusal is not relabelled `HANDOFF_NO_RUN`.

### Idle H refusal and full R-served continuation

`rollback-r-continuation` records the actual idle H tester and its original launch's boot-token pointer before the swap.
The H architect is also idle.
Only this R boot uses the supported native wake rate of one per minute and burst of one, so the architect's earlier sorted claim consumes the first refresh allowance.
The probe runs immediately after R's boot readiness, before schema captures or retained-turn settling.
It requires the original tester to remain idle and alive, with either its native queued wake or the boot refresh-gate hold observed.
A queued wake must leave more than the existing HTTP request timeout before its due time.

The driver posts a native `claims/register` request with that original session, session file, real boot token and observed H contract.
This is an explicit original-identity re-registration probe, not an automatic request from the host and not a fresh H launch.
The response must be actual HTTP 409 with R's exact `StalePluginContract(H,R)` message.
The original idle identity must still be observable after that refusal, with its native paced replacement queued.
No boot token, capability secret or grant is copied into the evidence.

Normal R supervision then replaces the pane.
The replacement must have a higher launch generation, a different incarnation and processes, R's actual helper digest, R's plugin source and R's registered contract.
Its real registration and native H-to-R stale-plugin relaunch are recorded separately from the refusal.
After the retained H implementation completes under R, the R tester takes its own testing task.
It writes its own Dispatch test handoff, reads its real R-served record and completes through the shipped R tool while that same R boot still serves it.
R must queue the reviewer start, and the actual R reviewer turn must confirm that delivery and reach the model endpoint.
The proof waits for R's actual `supervise: launched` event for that reviewer before starting the existing registration wait.
Native pacing may keep this launch queued longer than the registration wait; its queue wait has a span of its own, 15 minutes, past pacing and the default registration deadline of 120 s × 3, and ends sooner only at the test binary's deadline less testwait's margin, not at a sleep until an estimated due time.
The reviewer must still register on R's contract, confirm its queued task and reach the real model endpoint under that same R boot.
This trace never reapplies H; a tester that completes only after H returns cannot satisfy it.

### Receipt identities

Every boot's `daemon-boot` event binds its daemon PID, executable and health contract, launch helper identity and launch package records.
Each retained pane and replacement has its own `pane` evidence.
The receipt's `client` remains H; its `nextClient` is R for the downgrade.
Each `runs[]` entry separately records its final actual `nextClient` and package records: H for `rollback-reapply`, R for the other three traces.
All observation events name their actual `subcase`, boot number, server commit and server PID.
The [receipt checker](lib/two-tree-required-pairings.md) requires the complete canonical policy before using this receipt for an exact matching canonical R/H support-server promise.
It never counts setup acceptance under H, an R replacement labelled H, or a stale refusal as fresh H acceptance.

The pending task's `DeliveredAt` is a prompt acknowledgement, not proof of arrival.
The daemon can leave it unset when the turn's start arrives first, so the proof records it and requires `QueuedAt`, `ConfirmedAt` and the actual model turn instead.

## Data-preservation coverage

`TestARollbackAndItsRollForwardKeepEveryRecordOfTheWalk` remains unchanged and is a separate required check.
Its older-boundary SQL/component walk is not evidence that R booted or that an H pane survived a real downgrade.

| Original named check, retained unchanged | Observation at the actual H/R boundary |
| --- | --- |
| Nonempty step/other outbox rows, one task and a second open implementation run | Real H completions create the returned run and its one task; the H/R snapshots retain every actual queued row except each header's specified conversion or deletion. |
| Step-commit way back removes only four documented commit fields | The live driver applies this conversion only if the actual target lacks that migration; otherwise the actual run's commit fields stay intact. |
| Step-run way back folds to each place's latest run | The live driver requires multiple implementation runs, keeps the highest start count per place, and compares every remaining column and kept record. |
| Other ways back keep queued rows and run rows | Each actual printed group is checked against whole-row snapshots, with only its documented column loss, rename, payload conversion or deletion allowed. |
| Earlier-release tester handoff clear, entry raise and preserved claim/counters | R performs the actual completion/start transition; the resulting real tester delivery and later H completion use that claim's own task, run and handoff. |
| Older owner-plan removal and step-record rollback witness | These remain in the original check where that older boundary is actually crossed; canonical R is not falsely treated as a release before them. |
| Ten Dispatch records, original stopped timestamp and separate tester attempts | The original check retains these exact older-boundary assertions; the real pairing separately checks the records and retained run identities that its actual R boundary promises to keep. |
| Reapplication restores forward schema without the retired kind catalog | The actual H boot reapplies each selected migration and preserves retained data; the original check retains its older-catalog assertion. |
| Saved selection/provenance loss | Whole issue/task/run rows are compared after only the nine snapshot columns and first-start marker are removed, and reapplication must not recover that metadata. |

## Commands

Supply R from the recorded inventory and set `PAIRINGS` to that inventory's JSON file.
Run both positives separately, with distinct evidence directories and the same declared H/R identities.

```sh
R=legion-v27.6.0
COMPLETION_ROLLBACK_EVIDENCE_DIR="$OUT/rollback-omp" \
  bash scripts/e2e/completion-rollback.sh --support-ref "$R" --pairings "$PAIRINGS"
COMPLETION_ROLLBACK_EVIDENCE_DIR="$OUT/rollback-claude" \
  bash scripts/e2e/completion-rollback.sh --support-ref "$R" --pairings "$PAIRINGS" --claude
```

Run each control as its own command on each host, retaining the positive rows.
`omit-step-runs` omits only that required printed group after valid H setup and must fail `rollback-schema-support-operation` on the incompatible per-place start schema.
`restart-pane-at-support` actually kills the retained pane and observes R launching its replacement, then must fail `retained-session-pids-at-support` on the original process identity.
A missing host, setup failure, unrelated SQL error, skipped test, generic exit status or predicted failure is not a passing control observation.

```sh
COMPLETION_ROLLBACK_CONTROL=omit-step-runs COMPLETION_ROLLBACK_EVIDENCE_DIR="$OUT/omit-step-runs-omp" \
  bash scripts/e2e/completion-rollback.sh --support-ref "$R" --pairings "$PAIRINGS"
COMPLETION_ROLLBACK_CONTROL=restart-pane-at-support COMPLETION_ROLLBACK_EVIDENCE_DIR="$OUT/restart-pane-omp" \
  bash scripts/e2e/completion-rollback.sh --support-ref "$R" --pairings "$PAIRINGS"
COMPLETION_ROLLBACK_CONTROL=omit-step-runs COMPLETION_ROLLBACK_EVIDENCE_DIR="$OUT/omit-step-runs-claude" \
  bash scripts/e2e/completion-rollback.sh --support-ref "$R" --pairings "$PAIRINGS" --claude
COMPLETION_ROLLBACK_CONTROL=restart-pane-at-support COMPLETION_ROLLBACK_EVIDENCE_DIR="$OUT/restart-pane-claude" \
  bash scripts/e2e/completion-rollback.sh --support-ref "$R" --pairings "$PAIRINGS" --claude
```

The R-is-not-H input control must fail `tree-identities` before a host starts and writes no pass receipt.

```sh
TWO_TREE_CONTROL=server-is-client LATE_COMPLETION_EVIDENCE_DIR="$OUT/server-is-client" \
  bash scripts/e2e/late-completion.sh --server-ref "$R"
```

Run the unchanged older-boundary check separately through the same off-pod route.

```sh
go -C packages/daemon test -count=1 -v \
  -run '^TestARollbackAndItsRollForwardKeepEveryRecordOfTheWalk$' ./internal/daemon
```
