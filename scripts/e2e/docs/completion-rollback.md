# completion-rollback.sh

This non-hosted proof runs an isolated H → R → H daemon lifecycle with real Oh My Pi or Claude Code panes.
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
`LEGION_E2E_NATS_BIN` can name the prepared nats-server; otherwise the shared live-proof wrapper installs its pinned server under the run's scratch directory.
Every model endpoint is the existing local model stand-in, but the daemon, Dispatch, broker, host, plugin and requests are real.

`COMPLETION_ROLLBACK_EVIDENCE_DIR` selects the retained evidence directory.
It defaults to `LATE_COMPLETION_EVIDENCE_DIR`, then to a fresh directory under `TMPDIR`.
`LATE_COMPLETION_PAIRINGS` and `LATE_COMPLETION_RECEIPTS` retain the shared matrix input and receipt interfaces.
`TWO_TREE_EXPECT_SERVER_TREE` and `TWO_TREE_EXPECT_CLIENT_TREE` can declare independently recorded tree identities.
A declared tree mismatch or a support tree equal to H fails before it can count as a cross-release pass.

## Lifecycle and observations

The Oh My Pi case is `TestStepRunRollbackAndReapplyWithTheNewPaneLive`.
The Claude case is `TestStepRunRollbackAndReapplyWithTheNewClaudePaneLive`.
Both use the shared separate-process launcher and shipped tmux runtime with an isolated HOME, state directory, socket and pane workspace.
Stopping a daemon leaves that tmux server and its panes alive.
Cleanup stops only the proof's isolated processes and tmux server.

H starts with valid task, run and claim data and mints the credentials the real pane registers with.
A real implementation completion and a failing tester completion return the issue to implementing.
That gives the downgrade a completed implementation run, a completed tester run, and a second live implementation run to fold.
The second H implementation turn is held at its model endpoint.
Its Dispatch handoff is written as its actual registered session at the pushed head.
The proof records H and R refs, commits and trees, the Go daemon/helper release-order stamps and entry maps, and executable/plugin digests.
The JavaScript plugin identity is its source build, registered contract number and bundle digests, not a claimed embedded entry map.
The original session, launch generation and pane/shim/bridge PIDs are recorded separately.
At least one actual saved pull-request selection must exist before its metadata is discarded.

The proof stops H alone and extracts the actual fenced command from [The ways back a rollback runs](../../../docs/kubernetes.md#the-ways-back-a-rollback-runs) in H's checkout.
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

R then boots as its actual executable, and its launches load R's own helpers and plugins.
The held H pane keeps the H plugin files it loaded.
This is a coordinated tmux rollback: the hosts' launch bundle moves back to R with the daemon.
A tmux launch installs no plugin and runs the bundle its host selects, while a Kubernetes launch installs the daemon's own plugin pair (`runtime.PluginInstall`), so on Kubernetes the daemon's rollback alone moves its launches.
A pass of this row is no evidence that a rollback of the daemon executable alone works on a tmux host whose launch plugins stay H.
There R relaunches each idle H pane onto the same H plugins, and the claim fails with cause `stale_plugin`.
Before any record or completion operation, `retained-session-pids-at-support` requires the original session, launch generation, pane/shim/bridge PIDs, registered H contract and H executable/plugin identities.
R's own supervision decides whether the pane resumes, suspends or relaunches.
Both real hosts use normal tmux supervision: the runtime is relaunchable, and neither host has the Kubernetes Claude no-plugin-install exception.
Whether a launch attaches a plugin-install specification does not change that policy.
The retained-turn checkpoint is independent of fresh-registration acceptance and grants no exemption.
A replacement or updated pane fails this checkpoint even if it can complete work afterward.
The original held turn then calls the shipped H completion tool, which reads the real claimed record and obtains its grant before posting its completion.
The proof captures the real record's `completionPhase`, the tool result and the server's own completion response, including the handoff identity, version and commit.
It requires the resulting tester start to be queued, and confirmed by the turn it started, and its actual turn to reach the model endpoint.
The pending task's `DeliveredAt` is the prompt's acknowledgement, not proof that the task arrived: the daemon leaves it unset when the turn's start reaches it first, so the proof records it as observed and does not require it.
That tester is a launch of R's, so it carries R's helpers and contract.

The proof stops R, boots H normally on that same store, and requires H to reapply the removed migrations.
It checks that discarded saved selections remain unknown and the discarded first-start marker remains false, rather than reconstructing them from text.
It checks the retained runs' identities, record, timestamps and commit columns across reapplication.
The tester R launched is still in its held turn at the H boot.
`retained-support-turn-at-reapply` requires its R session, processes, generation, contract and plugin files to be unchanged, and H keeps it under its mid-turn exemption.
H's launches load H's helpers again.
The tester then performs its own real record/completion operation at H, and the next reviewer start, H's next launch, must be queued, and confirmed by the turn it started.
Dispatch must still hold the implementation handoff at its original id, version and head.
A successful pairing is recorded only after these observations.
A refusal or relaunch of a held pane remains a failed pairing with its actual identities and lifecycle in the evidence.
Each boot's `daemon-boot` event names the helpers its launches load; each retained pane's own build is in its `pane` events.
The receipt's `client` is the H build of the pane held across the downgrade, not the helpers R launched.
The completed H implementation and failed tester records are read from Dispatch before the downgrade and compared by id and complete native record value after reapplication.
This checks that folding the local run table does not erase those earlier records from Dispatch.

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

Run the unchanged older-boundary check separately through the same off-pod route.

```sh
go -C packages/daemon test -count=1 -v \
  -run '^TestARollbackAndItsRollForwardKeepEveryRecordOfTheWalk$' ./internal/daemon
```
