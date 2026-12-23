# dispatch-identifier-refusals.sh and dispatch-identifier-refusals-recovery.sh

- `dispatch-identifier-refusals.sh`

  Drives `TestIdentifierRefusalsLive` (`packages/envoy/cmd/dispatch/identifier_refusals_e2e_test.go`, build tag `e2e`) over real `envoy-dispatch` and native `envoy-listener` processes for the warning release `W`, the exact incorporated main control `B`, and the candidate head `H` (or unmodified production `P`).
  Each role runs on an isolated PostgreSQL database (`storetest.Empty`), a real `nats-server` (`testnats.Start`) with provisioned buckets and stream, `dev-oidc-issuer` code-flow sign-in and verified Dispatch listener identity (`ENVOY_DISPATCH_PRINCIPAL`), a local TLS front door, a counting/fault-injecting listener HTTP proxy, a frame-safe NATS proxy between the listener and `nats-server`, a stub broker behind a front that counts token introspections apart from credential relays, a GitHub stand-in, and an isolated S3 stand-in.
  Entries that call a test-hook route run on a separate NATS-less stack of the same role with `DISPATCH_TEST_HOOKS=1`.
  That stack holds a signed-in page's agent view of the session the test-hook builders publish to, opened before its first case, since the in-memory agent relay hands a frame only to the views attached when it is published.
  The view stays open until the stack stops; where Dispatch closes its socket at its age, the harness opens it again at once, as a page does.
  Shared row stacks have no GitHub App key.
  Builders that need the GitHub stand-in call `registerIdentifierGitHubEntries(ids ...string)` from `init()`.
  Each declared entry gets fresh App-enabled stacks; the harness waits for the rate reading at startup, then fails any group that reaches its next 10-minute reading.

  - The legacy `W` seeding (`seedWarningOnce`), whose database `H` (or `P`) then migrates, runs every registered `W` seeder in registration order on one `W` stack whose Dispatch process serves the GitHub App only while a run of seeders registered as needing it (`identifierWarningSeedHook.App`) runs.
    At each change of need the process stops by its own shutdown, its log must show it deregistered before the next process's log shows that one registered, and `W` starts again, with the App or without it, on the same database, NATS and listener.
    Each process with the App has a window of its own and logs its elapsed time against it, and each process logs the seeders it ran (`legacy-warning-seed ... process=<n>/<m> seeders=<names>`).
    A seeder registered without the App whose requests reached the route of a registered GitHub entry, as its process's access lines show, fails the seeding, named.
    Each process ends with the registry of server processes holding its own row alone, or the seeding fails naming each other row and what the logs of the processes launched on the database say of it (`identifierForeignRegistrations`), since a row no process deregistered is pruned ten minutes later, on whichever `W` process's timer, inside whatever window is open then.
    So the keyed seeder's `abandoned-status-change` seed, which kills a `W` process of its own mid-request, ages that process's registry row past `W`'s prune age on the seeding database and waits up to 60 s for `W`'s own prune to delete it before it goes on, failing by the instance's name (`famKeyedEndKilledRegistration`).

  Before the first case, the harness holds each stack's real `architecture-import`, `delivery-reconcile`, `ci-reconcile`, `webhook-redelivery`, `settlement-resumption`, `block-index`, `refs-forms-result`, `search-term-stats` and `document-compaction` lease (`identifierIdleDuties`).
  Quiesce waits for unsettled live documents, outbox work, in-flight GitHub stand-in calls and the native listener durable to drain, and first gives each project its meaning vector partition.
  Probe diffs retain each new stored notification's subject, headers and exact data, each observed HTTP request's query, headers and exact payload beside its method, path and status, each stop frame a stack's interrupt responders took (subject, headers and exact data), and each frame a hook stack's agent view received (session, event and exact data).
  Never boots `W` on a database migrated beyond `W`.
  For `fetchHolderLiveness`'s nil-Envoy claim 503 branch where normal `cmd/dispatch` startup defaults an empty `ENVOY_URL` to `defaultEnvoyURL`, the wrapper also builds one separately labelled API-host harness executable per revision from `packages/envoy/cmd/dispatch/testdata/identifier-refusals/apihost/main.go.txt`, or from `main_peoplestore.go.txt` beside it for a revision with `store/peoplestore` and `poolguard`, against that revision's own `routes.BuildAppContext`/`routes.New` production code with `EnvoyURL` empty.
  Because first-stage `actorWithOriginLineFeeds` (`W` `internal/dispatch/api/server.go:1822,1886-1901`) already normalizes CRs in `actor.origin.session_title` to LF, complete and production modes also build a separately identified pre-first-stage seeding build (normal `cmd/dispatch` at `02efb736c39624d5fc8333c724dfe20a36082655`, where `bearerSessionActor` at `server.go:1745-1803` stored raw origin titles verbatim) to write historical CR-bearing origin-title claims through the real claim routes before `W` upgrades and writes the lone-CR holder-ID claims; in production mode, both seeders write only the isolated fixture database and are never compared roles.
  Its proof runs as a fixed list of shards, each in a Job of its own, and a union check over their records ([Shards and the union](#shards-and-the-union)).

- `dispatch-identifier-refusals-recovery.sh`

  Submits one reviewed `builds-linux` Job that runs `TestIdentifierRefusalsRecoveryLive` (`packages/envoy/cmd/dispatch/identifier_refusals_recovery_e2e_test.go`, build tag `e2e`) from the head checkout against the exact recovery image `R`, signed or an unsigned candidate ([Image identity](#image-identity)), or an explicitly labelled recovery-route rehearsal image, which runs unmodified as a co-located container executing `/usr/local/bin/envoy-dispatch`.
  [Recovery exercise](#recovery-exercise) says what it seeds, drives, asserts and uploads.
  With `--role rehearsal` the same Job also runs `TestIdentifierRefusalsRehearsalLive` inside a second container of the rehearsal image ([The rehearsal drive](#the-rehearsal-drive)).

## Invocation

```sh
LEGION_TEST_PG_DSN=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
  [DISPATCH_BIN=<envoy-dispatch>] [DISPATCH_COMMIT=<40-hex>] [DISPATCH_CLI=<bin/dispatch.ts>] \
  [BASE_BIN=<envoy-dispatch>] [BASE_COMMIT=<40-hex>] [BASE_CLI=<bin/dispatch.ts>] \
  [WARNING_BIN=<envoy-dispatch>] [WARNING_COMMIT=<40-hex>] [WARNING_CLI=<bin/dispatch.ts>] \
  [LISTENER_BIN=<envoy-listener>] [BASE_LISTENER_BIN=<envoy-listener>] [WARNING_LISTENER_BIN=<envoy-listener>] \
  [APIHOST_BIN=<apihost-harness>] [BASE_APIHOST_BIN=<apihost-harness>] [WARNING_APIHOST_BIN=<apihost-harness>] \
  [PRESTAGE_SEED_BIN=<prestage-envoy-dispatch>] \
  [ISSUER_BIN=<dev-oidc-issuer>] \
  [WARNING_ONLY=1 | PRODUCTION_MODE=1] \
  [IDENTIFIER_REFUSALS_GO_TEST_RUN=<anchored non-proof dev selector>] \
  [IDENTIFIER_REFUSALS_CAPTURE_MEASURE=<positive integer, with IDENTIFIER_REFUSALS_GO_TEST_RUN>] \
  [IDENTIFIER_REFUSALS_SHARD=<proof shard>] \
  [EXPECTED_TESTED_MAIN=<40-hex>] \
  [IDENTIFIER_REFUSALS_GO_TEST_TIMEOUT=<positive Go duration>] \
  [IDENTIFIER_REFUSALS_EVIDENCE_DIR=<dir>] \
  [IDENTIFIER_REFUSALS_DIFFERENCE_INVENTORY=<absolute empty dir>] \
  bash scripts/e2e/dispatch-identifier-refusals.sh
```

```sh
IDENTIFIER_REFUSALS_UNION=<dir holding every shard's evidence directory, record or artifacts.tar.gz> \
  IDENTIFIER_REFUSALS_UNION_RECOVERY_RECORD=<the inputs.json of the recovery exercise's evidence> \
  IDENTIFIER_REFUSALS_UNION_SELECTION_RECORD=<the selection-record.json that selected R> \
  bash scripts/e2e/dispatch-identifier-refusals.sh
```

```sh
bash scripts/e2e/dispatch-identifier-refusals-recovery.sh \
  --recovery-image <repository>@sha256:<platform manifest digest> \
  --recovery-commit <40-hex> \
  --image-evidence <signature and provenance record> \
  --selection-record <the record that selected the image> \
  [--recovery-index-digest sha256:<64 hex> --index-manifest <signed index bytes>] \
  --head-commit <40-hex> [--role recovery|rehearsal] [--fill-pass natural|forced|forced-retention|negative-control] \
  [--base-commit <40-hex> --enforcement-commit <40-hex> --target-commit <40-hex> --p-commit <40-hex> \
   [--rehearsal-parts all|inventory]] \
  --namespace <namespace> --node-selector <key=value>[,<key=value>...] \
  [--label <key=value>]... [--annotation <key=value>]... \
  --out gs://<bucket>/<prefix> \
  [--kubeconfig <manager kubeconfig>] [--worker-kubeconfig <worker kubeconfig>] \
  [--deadline <seconds>] [--dry-run]
```

## Remote commands

Focused one-entry development loop (explicitly non-proof; builds `W` from `--second-ref` and `B`/`H` from the checkout):

```sh
bash "$REMOTE" --ref <sha> --second-ref 6cece6d2631cdcae657df24b08c873a9acc6e08d \
  --namespace builds-linux --project linux --artifacts /work/evidence \
  --sh 'bun install --frozen-lockfile && IDENTIFIER_REFUSALS_GO_TEST_RUN="^TestIdentifierRefusalsLive$/(warning-build|refusal-build)/issue-labels-create-v1/" IDENTIFIER_REFUSALS_EVIDENCE_DIR=/work/evidence LEGION_TEST_PG_DSN="$DISPATCH_TEST_DATABASE_URL" bash scripts/e2e/dispatch-identifier-refusals.sh' \
  --out "$TMPDIR/process/live-labels.log"
```

No-build-tag comparator, layered scanner, fixture-parser and table guard tests (CI runs these on every pull request; the table guard's needs `DISPATCH_TEST_DATABASE_URL`):

```sh
bash "$REMOTE" --ref <sha> --namespace builds-linux --project linux \
  --go packages/envoy ./cmd/dispatch \
  --run '^(TestIdentifierComparisonsRejectUnexplainedValues|TestIdentifierRefusalParsersReadCapturedOutput|TestIdentifierTableGuardNamesEachUnlistedTableThatChanged)$' \
  --count 1 -v --out "$TMPDIR/process/unit-parsers-compare.log"
```

Warning-release prerequisite mode (`WARNING_ONLY=1`; default `go test -timeout 2h`, `--one-shot` on-demand with `--deadline 9000` for test plus build/setup):

```sh
bash "$REMOTE" --ref <tests-head> --second-ref 6cece6d2631cdcae657df24b08c873a9acc6e08d \
  --namespace builds-linux --project linux --one-shot --deadline 9000 \
  --sh 'bun install --frozen-lockfile && LEGION_TEST_PG_DSN="$DISPATCH_TEST_DATABASE_URL" WARNING_COMMIT=6cece6d2631cdcae657df24b08c873a9acc6e08d WARNING_ONLY=1 bash scripts/e2e/dispatch-identifier-refusals.sh' \
  --out "$TMPDIR/process/warning-only.log"
```

Complete before-merge proof: every shard of [Shards and the union](#shards-and-the-union), then its union command.
A run with no shard and no development selector runs every case in one process, which takes longer than a build Job's 12-hour limit.

Production check against unmodified serving commit `P` (no `--pr-base`; default `go test -timeout 4h`, `--one-shot` on-demand with `--deadline 16200`):

```sh
bash "$REMOTE" --ref <P> --namespace builds-linux --project linux --one-shot --deadline 16200 \
  --sh 'bun install --frozen-lockfile && LEGION_TEST_PG_DSN="$DISPATCH_TEST_DATABASE_URL" PRODUCTION_MODE=1 HISTORICAL_BASE_SEED_COMMIT=b5d250267c3126086841c5cf2901874bfeb7a212 HISTORICAL_WARNING_SEED_COMMIT=6cece6d2631cdcae657df24b08c873a9acc6e08d bash scripts/e2e/dispatch-identifier-refusals.sh' \
  --out "$TMPDIR/process/production.log"
```

Adding `IDENTIFIER_REFUSALS_SHARD=<shard>` and `IDENTIFIER_REFUSALS_EVIDENCE_DIR=/work/evidence`, with `--artifacts /work/evidence`, runs the production check as shards, and its union runs at `--ref <P>`, with the record of a recovery exercise whose `--head-commit` is `P`; production mode has no tested main, so it takes no `EXPECTED_TESTED_MAIN`.

In production mode `W` is the historical warning seed build (`HISTORICAL_WARNING_SEED_*`, recorded as `roles.W`), and `P` is compared with it as complete mode compares `H` with `W`.
`warning-build` runs every form on `W` with request-effect capture, and `refusal-build` compares `W`'s stored answer and request effects for an ordinary, LF, CRLF or compatibility form with `P`'s, under the compatibility list's entries for the case and the case's R4 permissions (`identifierRefusalBuildComparesWToHead`, `compareWToH`); a difference neither names fails the case.
`P`'s refusal of a control or answered-by form is held whole to its field's refusal, as `H`'s is in complete mode, with no effect.
The families read the fixtures `W` seeds on a database that `P` then migrates (`ensureUpgradedFromWarning`), as `H` does in complete mode, and compare `W`'s answers with `P`'s where they compare them with `H`'s.
What needs `B` keeps its complete-mode evidence and does not run at `P`:

- the families `main-control`, its nine parts (`identifierMainControlParts`, [Shards and the union](#shards-and-the-union)), and `mixed-build`, which send each form to `B`, and `reply-controls`, `delivery-acceptance-controls` and `own-session-subscriber-controls`, whose cross-build comparisons, `W`-to-`B` and `B`-to-`H`, each read `B`;

- in `keyed`, the in-flight cases, the SDK refused run and the `warning-key-finished` case of each entry `W` predates or ignores, which `B` seeds; in `keyed/legacy-refusal-replay`, the in-flight barrier `T2` and `B`'s repeat of each stored refusal; the family `keyed/w-created-replays`, whose replays run on `B`; and the `B` side of each refused run;

- in `client` and `upload-clients`, the steps that run `B`; in `free-text`, its `B` stack; and in `reads`, the `B`-to-`H` comparisons of the read forms and of the legacy readers.

R4 cases run `W` beside `P` and compare `W`'s observation with `P`'s where complete mode compares `B`'s with `H`'s, under the compatibility list's entries for the case and its R4 permissions at once (`r4CompareWithHead`, `r4WToHeadConfig`); a difference neither names fails the case.
`W` writes the stored replays, the API-host claims and the ambiguous comment ids that `P` then reads, and the historical base seed build writes the historical CI refusal row.
Each R4 part that drives code `W` predates compares `P` with nothing at `P`, logs `head-uncompared` with its reason, and keeps its complete-mode `B`-to-`H` evidence:

- `r4/native/slot-d/publish/dispatch-unheld-role-publish`, since `W` has no `PublishToRole` route;

- `r4/target-read/reply-role-holder` and `r4/native/slot-d/role-publish-attempt` where `W` keeps no attempt for the role, since `W` predates `publishForRole` and `keptRoleHolder`;

- `r4/github/unlisted-merge-bot-workflow`, since `W` has no merge-bot shadow route;

- `r4/outputs/merge-state-resolution`, since `W` has no merge-state reader;

- `r4/outputs/context-end-path`, since `W` writes no line when a request's context ends;

- in `r4/client-refusal-log/named-consumers`, each read `W` answers without reaching the listener: the successor read of a direct conversation, the comment-handover predecessor read and `read_pending`.

Collect-all `W`-to-`B` difference inventory (the evidence for amending the compatibility list): the complete before-merge case set with no development selector, `B` built from `BASE_COMMIT`, the main the head contains, and `--artifacts` storing the evidence directory, which holds the copied records.
In this collect mode each comparison with `W`'s stored answer (refusal-build, reads, reply-controls, `keyed/legacy-refusal-replay` and `keyed/w-created-replays`) records its `W`-to-`B` differences and counts its `W`-to-`H` differences in place of failing on them, and a refusal-build form `warning-build` stored no `W` answer for is recorded as not compared ([Difference inventory records](#difference-inventory-records)), so a shard passes with them; a run without the inventory fails on each.
The union of a collect census is its verdict: it reads every shard's inventory and fails on each of those differences and forms ([Shards and the union](#shards-and-the-union)).
Adding `IDENTIFIER_REFUSALS_SHARD=<shard>` collects it one shard at a time:

```sh
bash "$REMOTE" --ref <tests-head> --second-ref 6cece6d2631cdcae657df24b08c873a9acc6e08d \
  --namespace builds-linux --project linux --one-shot --deadline 36000 \
  --artifacts /work/evidence \
  --sh 'bun install --frozen-lockfile && LEGION_TEST_PG_DSN="$DISPATCH_TEST_DATABASE_URL" IDENTIFIER_REFUSALS_EVIDENCE_DIR=/work/evidence IDENTIFIER_REFUSALS_DIFFERENCE_INVENTORY=/work/difference-inventory BASE_COMMIT=<tested main> bash scripts/e2e/dispatch-identifier-refusals.sh' \
  --out "$TMPDIR/process/difference-inventory.log"
```

Shard rules, the union check's own faults and the verdict on a form with no `W` answer (build tag `e2e`, no stack and no input):

```sh
bash "$REMOTE" --ref <sha> --namespace builds-linux --project linux \
  --go packages/envoy ./cmd/dispatch --tags e2e \
  --run '^(TestIdentifierRefusalsShardAssignment|TestIdentifierRefusalsShardUnionNamesEachFault|TestIdentifierRefusalsMissingWarningAnswer)$' \
  --count 1 -v --out "$TMPDIR/process/shard-rules.log"
```

The watchdog's control (build tag `e2e`, no stack and no input):

```sh
bash "$REMOTE" --ref <sha> --namespace builds-linux --project linux \
  --go packages/envoy ./cmd/dispatch --tags e2e \
  --run '^(TestIdentifierWatchdogNamesASilentRun|TestIdentifierWatchdogHearsARunThatKeepsPrinting|TestIdentifierWatchdogEndsARunWhoseOutputBlocks)$' \
  --count 1 -v --out "$TMPDIR/process/watchdog.log"
```

The listener timeout's controls (build tag `e2e`, no stack and no input, a shell as the stand-in listener):

```sh
bash "$REMOTE" --ref <sha> --namespace builds-linux --project linux \
  --go packages/envoy ./cmd/dispatch --tags e2e \
  --run '^(TestIdentifierTimedOutListenerCallDumpsThatListenerFirst|TestIdentifierTimedOutCallToAnotherServerTakesNoDump|TestIdentifierListenerOutputScanFailsOnlyWhereHeld)$' \
  --count 1 -v --out "$TMPDIR/process/listener-timeout.log"
```

The native GitHub cases' controls of the front scrub, the stand-in's token lifetime, the fixture times and the window copies of a permitted text (build tag `e2e`, no stack and no input):

```sh
bash "$REMOTE" --ref <sha> --namespace builds-linux --project linux \
  --go packages/envoy ./cmd/dispatch --tags e2e \
  --run '^(TestIdentifierR4NativeTextsNameTheirOwnGitHubFrontAsOne|TestIdentifierR4NativeStandInTokensOutliveTheClientsSlack|TestIdentifierR4NativeFixtureTimesBindToTheirSidesStandIn|TestIdentifierR4NativePermissionsReachTheirWindowCopies)$' \
  --count 1 -v --out "$TMPDIR/process/native-github-controls.log"
```

The controls of `target-read/reply-role-holder`'s capture: its read classes, its replay, its measurement count, its listener-answer scan and its wake draws' binding by the report each carries (build tag `e2e`, no stack and no input):

```sh
bash "$REMOTE" --ref <sha> --namespace builds-linux --project linux \
  --go packages/envoy ./cmd/dispatch --tags e2e \
  --run '^(TestR4NativeRoleCaptureClassNamesEachOrderByItsText|TestR4NativeRoleRigReplaysOnlyTheReadItWasArmedFor|TestR4NativeCaptureMeasureNeedsAPositiveCountAndASelector|TestR4NativeRoleCaptureLeaksFindTheRawHolder|TestR4NativeRoleWakeDrawsBindByTheReportEachCarries)$' \
  --count 1 -v --out "$TMPDIR/process/reply-capture-controls.log"
```

The compaction wait's, the settle budget's, the compaction guard's and the sweep tripwire's controls, with the held-duty control (build tag `e2e`, no stack and no input, an injected clock and stand-in schedules and logs):

```sh
bash "$REMOTE" --ref <sha> --namespace builds-linux --project linux \
  --go packages/envoy ./cmd/dispatch --tags e2e \
  --run '^(TestIdentifierCompactionWaitFailsAStuckCompactionAtItsOwnGrace|TestIdentifierCompactionWaitFailsAnOverdueCompactionAtOnce|TestIdentifierCompactionWaitNotesADocumentOnlyAnEarlierProcessWrote|TestIdentifierCompactionWaitHoldsADocumentNotedDuringTheSettleToItsOwnBound|TestIdentifierCompactionWaitPassesALongRunOfOnTimeCompactions|TestIdentifierCompactionWaitFailsADocumentWrittenDuringTheSettle|TestIdentifierCompactionWaitEndsWhenACompactionLandsOnADocumentDueAgainLater|TestIdentifierCompactionWaitWaitsOutARoomEviction|TestIdentifierCompactionLandingNamesARoomEvictionFold|TestIdentifierSettleCountsOtherWorkInFullBesideACompactionRun|TestIdentifierSweepStartedInsideAWindowFailsIt|TestIdentifierCompactionLandingInsideAWindowFailsIt|TestIdentifierCompactionSettleWaitsOutADueCompaction|TestIdentifierCompactionSettleNotesWhatNoQueueMayHold|TestIdentifierR4StackRunsNoBackgroundPassInAWindow)$' \
  --count 1 -v --out "$TMPDIR/process/compaction-wait.log"
```

The capture's pre-settle control and the settle's notes, the family `compaction-run` alone (explicitly non-proof; one stack of `H`, about 30 minutes):

```sh
bash "$REMOTE" --ref <sha> --second-ref 6cece6d2631cdcae657df24b08c873a9acc6e08d \
  --namespace builds-linux --project linux --artifacts /work/evidence \
  --sh 'bun install --frozen-lockfile && IDENTIFIER_REFUSALS_GO_TEST_RUN="^TestIdentifierRefusalsLive$/^compaction-run$" IDENTIFIER_REFUSALS_EVIDENCE_DIR=/work/evidence LEGION_TEST_PG_DSN="$DISPATCH_TEST_DATABASE_URL" bash scripts/e2e/dispatch-identifier-refusals.sh' \
  --out "$TMPDIR/process/compaction-run.log"
```

The rate of each class of `target-read/reply-role-holder`'s capture reads, 100 reads for each side that captures and each holder form (explicitly non-proof; `--pr-base main` makes `B` `main`, whose listener has no lone-CR protection):

```sh
bash "$REMOTE" --ref <sha> --second-ref 6cece6d2631cdcae657df24b08c873a9acc6e08d \
  --namespace builds-linux --project linux --pr-base main --artifacts /work/evidence \
  --sh 'bun install --frozen-lockfile && IDENTIFIER_REFUSALS_GO_TEST_RUN="^TestIdentifierRefusalsLive$/^r4$/^target-read$/^reply-role-holder$" IDENTIFIER_REFUSALS_CAPTURE_MEASURE=100 IDENTIFIER_REFUSALS_EVIDENCE_DIR=/work/evidence LEGION_TEST_PG_DSN="$DISPATCH_TEST_DATABASE_URL" bash scripts/e2e/dispatch-identifier-refusals.sh' \
  --out "$TMPDIR/process/reply-capture-measure.log"
```

The controls of `target-read/moved-role-send`'s tries: its cut check, its background stream read, its miss classes, its hit, its measurement's accounting, and the restore of a listener's bus between tries, which `target-read/reply-role-holder` shares (build tag `e2e`, no stack and no input):

```sh
bash "$REMOTE" --ref <sha> --namespace builds-linux --project linux \
  --go packages/envoy ./cmd/dispatch --tags e2e \
  --run '^(TestR4NativeMovedRoleCutLandsJustAfterTheTwoClaimReads|TestR4NativeMovedRoleBackgroundStreamInfoIsAMissAloneAfterTheClaimReads|TestR4NativeMovedRoleMissNamesEachMissByItsText|TestR4NativeMovedRoleHitIsTheReconnectWaitByItsText|TestR4NativeMovedRoleMeasureCountsEachTryByItsClass|TestR4NativeListenerReconnectsNamesEachClientStillDown|TestR4NativeNATSProxy|TestR4NativeNATSProxyRestoreWaitsForAFiredCut)$' \
  --count 1 -v --out "$TMPDIR/process/moved-role-controls.log"
```

The rate of each class of `target-read/moved-role-send`'s tries, 100 tries for each probe, side and holder form (explicitly non-proof; `--pr-base main` makes `B` `main`):

```sh
bash "$REMOTE" --ref <sha> --second-ref 6cece6d2631cdcae657df24b08c873a9acc6e08d \
  --namespace builds-linux --project linux --pr-base main --artifacts /work/evidence \
  --sh 'bun install --frozen-lockfile && IDENTIFIER_REFUSALS_GO_TEST_RUN="^TestIdentifierRefusalsLive$/^r4$/^target-read$/^moved-role-send$" IDENTIFIER_REFUSALS_CAPTURE_MEASURE=100 IDENTIFIER_REFUSALS_EVIDENCE_DIR=/work/evidence LEGION_TEST_PG_DSN="$DISPATCH_TEST_DATABASE_URL" bash scripts/e2e/dispatch-identifier-refusals.sh' \
  --out "$TMPDIR/process/moved-role-measure.log"
```

## Shards and the union

One process cannot run every case of `TestIdentifierRefusalsLive` inside a build Job's 12-hour limit, so the proof runs it as a fixed list of disjoint shards, each in a Job of its own, and then checks the shards' records together.
Each shard holds units that took about 6000 s or less of a census run's test time, so its Job ends within about 2 h with its build, and a shard run again after a merge of `main` costs that shard's time alone.
A shard is not a development selector: it is a proof run of every unit the shard holds, and the proof passes only when every shard passes and the union check passes.
`IDENTIFIER_REFUSALS_SHARD=<shard>` selects one shard in any mode.
The wrapper refuses a name that is not in the list, refuses it together with `IDENTIFIER_REFUSALS_GO_TEST_RUN` or `IDENTIFIER_REFUSALS_CAPTURE_MEASURE`, and prints no NON-PROOF note for it.

A unit is one form of an inventory entry in one phase, one registered family other than `r4`, one entry the family `reads` reads, one entry the family `mixed-build` runs, or one R4 case.
`identifierShardRules` in `packages/envoy/cmd/dispatch/identifier_refusals_shards_e2e_test.go` gives each unit to the first rule that names it, or to `main-control` when none does, so a new entry, read entry, `mixed-build` entry, family or R4 case always lands in exactly one shard.
An entry rule names a method and API version, and where one shard cannot hold all of those entries, the resources it holds, the path segment after `api-v<n>-` in the entry ID; an entry of a resource no rule names runs in `main-control`.
Every phase of an entry (`warning-build`, `warning-build/not-applicable` and `refusal-build`) follows its entry ID, because `refusal-build` compares each form with the answer `warning-build` recorded in the same process.
An R4 case follows its group, the first segment of its name.
The family `reads` reads each `?session` read of row 2 on stacks of its own (`actRowIsReadEntry`), and each of those is a read unit apart from the same entry's phases: the entry `r02-get-<x>` runs its phases in `r02-get` and its reads in `reads-get`.
The family runs in each shard that holds one of its read units or its own unit, and reads there only the entries whose read unit that shard holds.
Its own unit stands for its readers outside those entries, `label-filter`, `boundary-removed` and `unchanged-readers` (`actRowRunLegacyReaders`), which run only in `reads-get`.
The family `mixed-build` runs each entry of class `refuses` that has a control in a case of its own (`famMiscIsMixedEntry`), and each of those is a `mixed-build` unit apart from the same entry's phases: the entry `r01-post-<x>` runs its phases in an `r01-post-` shard and its `mixed-build` case in `mixed-build-1`.
The family runs in each shard that holds one of its `mixed-build` units or its own unit, and runs there only the entries whose unit that shard holds.
Its own unit stands for its case `no-control`, the entries of class `refuses` that have no control, which runs only in `mixed-build-1`.
A shard that holds a family that needs the upgraded database (`ensureUpgradedFromWarning`), as `reads`, `keyed`, the families that share `keyed`'s shard and `mixed-build` do, spends about 1800 s on it before its first family, so those shards hold fewer units.
`TestIdentifierRefusalsLive` leaves out each unit outside its shard by that assignment, never by a `-run` pattern, so the unit has no subtest and no SKIP line.
The wrapper holds the same list in `identifier_shards`, and `TestIdentifierRefusalsShardAssignment` holds the two lists equal, every rule to registered units, no unit to two rules, no shard empty, and the splits of `reads` and `mixed-build` to the rules over inventories of their own.

- `r01-post-1`: the entries whose IDs start `r01-post-api-v1-issues-`.

- `r01-post-2`: the entries `r01-post-api-v1-` of the resources `agents`, `artifacts`, `asks`, `comments`, `delivery`, `messages`, `priorities` and `results`.

- `r01-post-3`: the entries `r01-post-api-v1-projects-`, the entries `r01-post-api-v2-` of the resources `agents`, `artifacts`, `priorities`, `projects` and `session`, and the R4 group `github`.

- `r01-post-4`: the entries `r01-post-api-v2-` of the resources `comments`, `issues` and `messages`.

- `r01-other-1`: the entries `r01-delete-`, and the R4 groups `client-target` and `client-refusal-log`.

- `r01-other-2`: the entries `r01-patch-`, `r01-put-api-v1-` and `r01-put-api-v2-asks-`.

- `r01-other-3`: the entries `r01-put-api-v2-` of the resources `comments`, `issues`, `messages`, `projects`, `results` and `settings`, and the R4 group `outputs`.

- `r02-head`: the entries `r02-head-`, and the R4 groups `architecture-title`, `architecture-failure`, `broadcast-title`, `delivery-title`, `roster` and `ci-refusal`.

- `r02-get`: the entries `r02-get-`, and the families `client`, `upload-clients`, `reply-controls`, `delivery-acceptance-controls` and `own-session-subscriber-controls`.

- `reads-get`: the read units of the entries `r02-get-`, and the own unit of the family `reads`, so the family's readers outside its entries run here.

- `reads-head`: the read units of the entries `r02-head-`.

- `r02-post-1`: the entries `r02-post-api-v1-` of the resources `agents` and `artifacts`, and the family `compaction-run`.

- `r02-post-2`: the entries `r02-post-api-v1-` of the resources `asks`, `broadcasts` and `definitions`, and the family `suggestion-sweep-hold`.

- `r02-post-3`: the entries `r02-post-api-v1-` of the resources `comments`, `credential`, `issues`, `machine`, `me` and `signins`.

- `r02-post-4`: the entries `r02-post-api-v2-`.

- `r02-put-1`: the entries `r02-put-api-v1-` of the resources `asks`, `comments` and `projects`, and the R4 groups `copies`, `last-error` and `cause`.

- `r02-put-2`: the entries `r02-put-api-v1-me-` and `r02-put-api-v2-credential-`.

- `r02-put-3`: the entries `r02-put-api-v2-asks-`.

- `r02-put-4`: the entries `r02-put-api-v1-issues-` and `r02-put-api-v2-comments-`.

- `r02-put-5`: the entries `r02-put-api-v2-issues-`.
  The steps and commit-set rows of the resource `issues` take most of `r02-put-4` and `r02-put-5`.

- `r02-delete-patch-1`: the entries `r02-delete-api-v1-` of the resources `artifacts`, `asks` and `comments`.

- `r02-delete-patch-2`: the entries `r02-delete-api-v1-` of the resources `issues`, `me`, `messages` and `projects`, and the entries `r02-patch-api-v1-`.

- `r02-delete-patch-3`: the entries `r02-delete-api-v2-`.

- `r02-delete-patch-4`: the entries `r02-patch-api-v2-me-`.

- `r02-delete-patch-5`: the entries `r02-patch-api-v2-` of the resources `artifacts`, `asks`, `comments`, `messages` and `projects`.

- `r03-on-1`: the entries `r03-` to `r09-`.

- `r03-on-2`: the entries `r10-` to `r99-`.

- `keyed`: the families `keyed`, `keyed/legacy-refusal-replay`, `keyed/w-created-replays`, `legacy`, `whole-set`, `structured-member`, `stored-identifier`, `free-text` and `logs`.
  `logs` protects the values `keyed`, `structured-member` and `stored-identifier` seed, which each enforcement build's stop scans its stderr for ([Synthetic evidence output format](#synthetic-evidence-output-format)), so the four share a shard.

- `mixed-build-1`: the `mixed-build` units of the entries `r01-`, and the own unit of the family `mixed-build`.

- `mixed-build-2`: the `mixed-build` units of the entries `r02-delete-`, `r03-` to `r99-` and `issue-labels-`.

- `mixed-build-3`: the `mixed-build` units of the entries `r02-patch-` and `r02-post-`.

- `mixed-build-4`: the `mixed-build` units of the entries `r02-put-`.

- `r4-native-1`: the R4 groups `native`, `claim-title`, `scalars` and `listener-reason`.

- `r4-native-2`: the R4 groups `refusal` and `target-read`.
  The cases of `refusal` take up to about 14 GiB, so it shares its shard with no group that needs memory of its own.

- `main-control`: the family `main-control`, the R4 group `historical`, and every unit no other rule names, such as an entry whose ID has no `rNN-` prefix.
  The family `main-control` sends every registered entry's forms to `B` alone inside a whole-schema window and holds each to the tables its request may change and to rows of the request's own, a row that carries an identifier of the request or its answer, or one whose whole primary key, as `B`'s own catalog gives it, a row of the request's own holds as resource names, while `refusal-build` compares the values of those rows with `W`'s, column by column (`TestIdentifierMainControlFormsAreComparedInRefusalBuild` holds that every such form is compared).
  One process cannot send them all inside a shard's time, so `identifierMainControlParts` (`identifier_refusals_r4_e2e_test.go`) gives the entries to the nine parts listed below.
  The family `main-control` keeps every other entry: `r01-patch-`, `r01-post-api-v2-`, the entries whose IDs have no `rNN-` prefix, and any entry under a prefix no part names.
  The request's identifiers include the values it sent in its route's identifier slots, its actor and its session (`identifierSlotValues`), each value its path holds in one of its route's parameters, whatever it looks like, the ref key `<key>/<slug>` B forms from a route's key and slug, and the id of a path's `<kind>/<id>` node (`identifierRouteIdentifiers`).
  A resource name holding whitespace joins only where it is byte for byte a value the request sent in one of its route's identifier slots, its line ending included.
  A row whose every key column holds an identifier, a value of the request's own path, query or body, or a login its credential holds (`r4CredentialIdentities`) is own (`identifierKeyOfRequest`).
  The request's identifiers include too each session B's act records for it, which B trims from a `?session` or body actor's session it was sent, or takes from the credential itself where that trim is empty (`identifierActSessions`, `r4CredentialSession`).
  An `events` row the window added whose actor is, field for field, the act B records for a personal token's request, from the token's row in the window's images, and whose project is the project of an issue or ask the request named there, is own (`identifierActedEvent`): the event of a write whose act records no session, which names nothing the request sent.
  A key joins on its columns other than its table's qualifiers, a node's kind, a grammar owe's kind, a version number or a lexeme, of which one at least must be held (`identifierQualifierColumns`, `identifierKeyHeld`).
  A row of a table with no key or a serial one joins only through its owner column, the document or issue B's catalog gives it (`identifierOwnerColumns`), and a graph tuple through its nodes alone: its from node own or with an identifier for its id, and its to node so too where the window created it (`identifierOwnGraphTuple`).
  An `embedding_window_states` key joins by a kind its build's insert writes and an owner an own row holds or its build forms as `<kind>/<uuid>` from an own row's id (`identifierKeyHeld`).
  A `meaning_vectors_owner_repairs` row the request added, whose key is an identity of its own, joins where its `kind` and `owner_id` name an own row's post as the trigger names it, the same kind and `<kind>/<uuid>` owner an `embedding_window_states` key takes (`identifierOwnOwnerRepair`).
  A `text_trees` row the request added joins where its key and tree are the ones its build computes for a text an own row holds (`identifierOwnTextTree`).
  A `search_coverage_counts` class a table's rows count moves only by the window's own inserts of that table less its deletes, its items alone (`identifierCoverageCountsOwn`).
  An issue class moves only by its own `search_coverage_issues` rows' class moves, as the issue-class trigger writes them (`identifierIssueClassMove`).
  A `delivery_changes` row names no row, so it is judged on its own table: one insert of its kind for each change the session-group or settings triggers log for the request's own rows, past the highest seq before the window (`identifierDeliveryChangesOwn`, `TestIdentifierOwnRowsJoinAsTheirWritersFormThem`, `TestIdentifierMainControlRulesJoinTheRequestsOwnRows`).

- The nine parts of `main-control`, each a family that runs in the shard of its name: `r01-post-api-v1-` to `main-control-r01-post-v1`, `r01-delete-` and `r01-put-` to `main-control-r01-delete-put`, `r02-delete-` to `main-control-r02-delete`, `r02-get-` and `r02-head-` to `main-control-r02-get-head`, `r02-patch-` to `main-control-r02-patch`, `r02-post-api-v1-` to `main-control-r02-post-v1`, `r02-post-api-v2-` and `r02-put-api-v2-` to `main-control-r02-post-put-v2`, `r02-put-api-v1-` to `main-control-r02-put-v1`, and `r03-` to `r99-` to `main-control-r03-on`.

- `after-w`: the families `after-w-controls`, `after-w-b-control` and `after-w-outages`, each on stacks of its own.
  `after-w-controls` is the `W` evidence of the step, commit-set and attestation rows that `main` opened after `W` (`afterWStepsSince`): `W` must refuse the ordinary form and each lone-CR form of every credential branch, with no row, event or other effect, and a form `W` accepts or leaves unanswered fails its row.
  `after-w-b-control` takes `B` as the control of the rows `W` refuses: on a `B` stack of its own, the lone-CR request `H` refuses must be accepted with the warning alone and stored, and `H`'s refusal and no-effect assertions must each fail against `B`'s answer and storage.
  `after-w-outages` is the run evidence for POST `/api/v2/projects/{key}/legion-outages`, which `main` opened after `W` and whose body has neither an actor nor labels member: `W` must refuse a project daemon's first join 404 with no effect in the ordinary form and each lone-CR form of the body's `actor.id` and of a label, and `B` and `H` must accept each form as they accept the ordinary one, with the same answer, rows and actors, no CR stored and no lone-CR warning.

Before the first shard starts, take the tested main from the pushed head: the main the head contains, which its last merge of `main` brought in.
The proof command for one shard (complete mode with no development selector; `BASE_COMMIT` and `EXPECTED_TESTED_MAIN` both name that main; default `go test -timeout 9h`, `--one-shot` on-demand with `--deadline 36000` within the 43,200 s ceiling) names the shard and the tested main, and stores its evidence directory; run it once for each shard at the same pushed head:

```sh
bash "$REMOTE" --ref <pushed-head> --second-ref 6cece6d2631cdcae657df24b08c873a9acc6e08d \
  --namespace builds-linux --project linux --one-shot --deadline 36000 \
  --artifacts /work/evidence \
  --sh 'bun install --frozen-lockfile && LEGION_TEST_PG_DSN="$DISPATCH_TEST_DATABASE_URL" IDENTIFIER_REFUSALS_SHARD=<shard> IDENTIFIER_REFUSALS_EVIDENCE_DIR=/work/evidence BASE_COMMIT=<tested main> EXPECTED_TESTED_MAIN=<tested main> bash scripts/e2e/dispatch-identifier-refusals.sh' \
  --out "$TMPDIR/process/shard-<shard>.log"
```

No run merges anything: `B` is built from `BASE_COMMIT`, the main the pushed head contains, so a later move of `main`'s tip changes no shard's `B`.
The wrapper fails before any build when `BASE_COMMIT` is missing, when it is not `EXPECTED_TESTED_MAIN`, when the head's history does not hold it, and when the checkout is a merge of the head onto it made at run time, as `--pr-base` makes.
A shard needs `IDENTIFIER_REFUSALS_EVIDENCE_DIR`, so its record outlives the run, and in complete mode `BASE_COMMIT` and `EXPECTED_TESTED_MAIN` too.
No shard needs the recovery image `R`: no case of `TestIdentifierRefusalsLive` runs it, and the union reads it from the record of the recovery exercise, which does ([Recovery exercise](#recovery-exercise)).

Each run, with a shard or without, writes `identifier-refusals-shard-record.json` to its evidence directory:

- `shard`, `mode`, `head_commit` (the pushed head, `HEAD`; a development run's `--pr-base` merge stands for its second parent), `tested_main` (`B`'s commit, the main the head contains) and `warning_commit`.

- `inventory_sha256`: the SHA-256 of `packages/envoy/internal/dispatch/api/testdata/identifier-inventory.json` as the run read it; `required_sha256`: the SHA-256 of the sorted `required` list.

- `manifest`: every field of the run's `manifest.json`, one value per dotted path; `manifest_sha256`: the digest of the manifest file.

- `required`: every unit `inventory/every-entry-ran` requires in the mode, from the code that check runs; `static_failures`: that check's findings no run changes; `routes`: each entry's method, pattern, field and branch.

- `ran`: each unit the run ran, each R4 case with its P row.

- `test_passed`, and `wrapper_verdict`, which the wrapper writes after its own checks of the run's log and which is `pass` only when they passed.

- `difference_inventory_summary_sha256`, in a run with the difference inventory: the SHA-256 of the `summary.json` the run's inventory wrote, so the union takes no other run's inventory for the shard's.

A record names entry IDs, forms, families, cases, commits and digests, and no protected value.

`--artifacts /work/evidence` stores each shard's evidence directory as `gs://<bucket>/out/legion/<run>/artifacts.tar.gz`, and the shard's log names that archive's SHA-256.
A collect shard's evidence directory holds its difference inventory in `difference-inventory/`, beside its record, where the wrapper copies it, so its archive carries the inventory to the union.
REMOTE's `--input` reads only objects under `in/`, so copy each shard's archive to `gs://<bucket>/in/<prefix>/<shard>.tar.gz` and read each copy's generation with `gcloud storage objects describe`.
A shard whose pod is killed before its command ends stores no archive, and keeps only the progress [A killed run's progress](#a-killed-runs-progress) names.

The union builds nothing and needs no database.
`IDENTIFIER_REFUSALS_UNION=<dir>` reads every record under `<dir>` and inside each `*.tar.gz` there, and in a collect census each shard's `difference-inventory/` beside its record, and runs `TestIdentifierRefusalsShardUnion`, `TestIdentifierRefusalsShardAssignment` and `TestIdentifierRefusalsShardUnionNamesEachFault`.
It also reads two records of the recovery exercise ([Recovery exercise](#recovery-exercise)): `IDENTIFIER_REFUSALS_UNION_RECOVERY_RECORD`, the `inputs.json` at the top of the `evidence.tar.gz` that a passing run of `dispatch-identifier-refusals-recovery.sh` at the same pushed head uploads, and `IDENTIFIER_REFUSALS_UNION_SELECTION_RECORD`, the record that selected `R`, which that run took as `--selection-record`.
REMOTE's `--input` reads only objects under `in/`, so copy each of them there as you copy the shards' archives.
It runs at the pushed head itself, without `--pr-base`:

```sh
bash "$REMOTE" --ref <pushed-head> --namespace builds-linux --project linux \
  --input r01-post-1.tar.gz=<prefix>/r01-post-1.tar.gz#<generation>@<sha256> \
  --input r01-post-2.tar.gz=<prefix>/r01-post-2.tar.gz#<generation>@<sha256> \
  --input r01-post-3.tar.gz=<prefix>/r01-post-3.tar.gz#<generation>@<sha256> \
  --input r01-post-4.tar.gz=<prefix>/r01-post-4.tar.gz#<generation>@<sha256> \
  --input r01-other-1.tar.gz=<prefix>/r01-other-1.tar.gz#<generation>@<sha256> \
  --input r01-other-2.tar.gz=<prefix>/r01-other-2.tar.gz#<generation>@<sha256> \
  --input r01-other-3.tar.gz=<prefix>/r01-other-3.tar.gz#<generation>@<sha256> \
  --input r02-head.tar.gz=<prefix>/r02-head.tar.gz#<generation>@<sha256> \
  --input r02-get.tar.gz=<prefix>/r02-get.tar.gz#<generation>@<sha256> \
  --input reads-get.tar.gz=<prefix>/reads-get.tar.gz#<generation>@<sha256> \
  --input reads-head.tar.gz=<prefix>/reads-head.tar.gz#<generation>@<sha256> \
  --input r02-post-1.tar.gz=<prefix>/r02-post-1.tar.gz#<generation>@<sha256> \
  --input r02-post-2.tar.gz=<prefix>/r02-post-2.tar.gz#<generation>@<sha256> \
  --input r02-post-3.tar.gz=<prefix>/r02-post-3.tar.gz#<generation>@<sha256> \
  --input r02-post-4.tar.gz=<prefix>/r02-post-4.tar.gz#<generation>@<sha256> \
  --input r02-put-1.tar.gz=<prefix>/r02-put-1.tar.gz#<generation>@<sha256> \
  --input r02-put-2.tar.gz=<prefix>/r02-put-2.tar.gz#<generation>@<sha256> \
  --input r02-put-3.tar.gz=<prefix>/r02-put-3.tar.gz#<generation>@<sha256> \
  --input r02-put-4.tar.gz=<prefix>/r02-put-4.tar.gz#<generation>@<sha256> \
  --input r02-put-5.tar.gz=<prefix>/r02-put-5.tar.gz#<generation>@<sha256> \
  --input r02-delete-patch-1.tar.gz=<prefix>/r02-delete-patch-1.tar.gz#<generation>@<sha256> \
  --input r02-delete-patch-2.tar.gz=<prefix>/r02-delete-patch-2.tar.gz#<generation>@<sha256> \
  --input r02-delete-patch-3.tar.gz=<prefix>/r02-delete-patch-3.tar.gz#<generation>@<sha256> \
  --input r02-delete-patch-4.tar.gz=<prefix>/r02-delete-patch-4.tar.gz#<generation>@<sha256> \
  --input r02-delete-patch-5.tar.gz=<prefix>/r02-delete-patch-5.tar.gz#<generation>@<sha256> \
  --input r03-on-1.tar.gz=<prefix>/r03-on-1.tar.gz#<generation>@<sha256> \
  --input r03-on-2.tar.gz=<prefix>/r03-on-2.tar.gz#<generation>@<sha256> \
  --input keyed.tar.gz=<prefix>/keyed.tar.gz#<generation>@<sha256> \
  --input mixed-build-1.tar.gz=<prefix>/mixed-build-1.tar.gz#<generation>@<sha256> \
  --input mixed-build-2.tar.gz=<prefix>/mixed-build-2.tar.gz#<generation>@<sha256> \
  --input mixed-build-3.tar.gz=<prefix>/mixed-build-3.tar.gz#<generation>@<sha256> \
  --input mixed-build-4.tar.gz=<prefix>/mixed-build-4.tar.gz#<generation>@<sha256> \
  --input r4-native-1.tar.gz=<prefix>/r4-native-1.tar.gz#<generation>@<sha256> \
  --input r4-native-2.tar.gz=<prefix>/r4-native-2.tar.gz#<generation>@<sha256> \
  --input main-control.tar.gz=<prefix>/main-control.tar.gz#<generation>@<sha256> \
  --input main-control-r01-post-v1.tar.gz=<prefix>/main-control-r01-post-v1.tar.gz#<generation>@<sha256> \
  --input main-control-r01-delete-put.tar.gz=<prefix>/main-control-r01-delete-put.tar.gz#<generation>@<sha256> \
  --input main-control-r02-delete.tar.gz=<prefix>/main-control-r02-delete.tar.gz#<generation>@<sha256> \
  --input main-control-r02-get-head.tar.gz=<prefix>/main-control-r02-get-head.tar.gz#<generation>@<sha256> \
  --input main-control-r02-patch.tar.gz=<prefix>/main-control-r02-patch.tar.gz#<generation>@<sha256> \
  --input main-control-r02-post-v1.tar.gz=<prefix>/main-control-r02-post-v1.tar.gz#<generation>@<sha256> \
  --input main-control-r02-post-put-v2.tar.gz=<prefix>/main-control-r02-post-put-v2.tar.gz#<generation>@<sha256> \
  --input main-control-r02-put-v1.tar.gz=<prefix>/main-control-r02-put-v1.tar.gz#<generation>@<sha256> \
  --input main-control-r03-on.tar.gz=<prefix>/main-control-r03-on.tar.gz#<generation>@<sha256> \
  --input after-w.tar.gz=<prefix>/after-w.tar.gz#<generation>@<sha256> \
  --input recovery-inputs.json=<prefix>/recovery-inputs.json#<generation>@<sha256> \
  --input selection-record.json=<prefix>/selection-record.json#<generation>@<sha256> \
  --sh 'IDENTIFIER_REFUSALS_UNION="$RT_INPUTS" IDENTIFIER_REFUSALS_UNION_RECOVERY_RECORD="$RT_INPUTS/recovery-inputs.json" IDENTIFIER_REFUSALS_UNION_SELECTION_RECORD="$RT_INPUTS/selection-record.json" bash scripts/e2e/dispatch-identifier-refusals.sh' \
  --out "$TMPDIR/process/union.log"
```

The union check fails unless:

- each shard of the list has exactly one record, and no other record is there, neither a run with no shard nor a name not in the list;

- every record names the same mode, head, tested main, `W` commit, `inventory_sha256` and `required_sha256`, and that head is the commit the union runs at;

- in complete mode every record's tested main is its manifest's `expected_tested_main`;

- the recovery exercise's record is a recovery run's, `recovery_role` `recovery`, since a rehearsal labels its target `rehearsal` and never `R`, and of a fill pass a proof runs, `fill_pass` `natural`, `forced` or `forced-retention`, since the negative control never passes;
  it names the head the union runs at as its `head_commit`, and the recovery image `R` that the selection record selects: its `recovery_kind` is the selection record's `selected.kind`, or `signed` where that names none, the digest after the `@` of its `recovery_image` is the selection record's `selected.amd64_platform_digest`, which is `sha256:<64 hex>`, and its `recovery_index_digest` is `selected.index_digest`;
  where either record is not named or cannot be read as JSON, the union fails naming it;

- every manifest field has one value in every shard, once each value has `<work_dir>` and `<checkout_head>` in place of its own Job's work directory and merge commit (the stamps a build path, `H`'s commit, archive source and harness label, and a `go version -m` line carry);
  only the stamps themselves may differ: `checkout_head`, `work_dir`, each executable digest (`dispatch_sha256`, `listener_sha256`, `executable_sha256`, `issuer_sha256`), the shard's own `shard`, its `build_seconds`, and the record's `manifest_sha256`;

- every record passed, with `test_passed` and `wrapper_verdict=pass`, and no record holds a static finding of `inventory/every-entry-ran`;

- each required unit ran in exactly one shard, and no shard ran a unit no record requires;

- every record's directory keeps its `private-protected-tokens.json`, and no file of any shard's evidence directory but its `private-` files holds a token pair any shard protected ([Synthetic evidence output format](#synthetic-evidence-output-format));

- where any record's manifest names a `difference_inventory` (a collect census), every record names one, and every shard's directory keeps its whole inventory beside its record in `difference-inventory/`, as the wrapper copies it there: the `summary.json` the record names by `difference_inventory_summary_sha256`, whose `run` names the record's own mode, `H` commit (the manifest's `roles.H_or_P.commit`), tested main and `W` commit, and `differences.jsonl`, `comparisons.jsonl` and `cases.jsonl`, each the file `summary.json` names by its SHA-256 and each record of it readable ([Difference inventory records](#difference-inventory-records));
  a shard with no such inventory fails the union by name, so a shard that recorded nothing never passes for one that found no difference;

- in a collect census, no shard recorded a `W`-to-`B` difference record in `differences.jsonl`, and no case of `cases.jsonl` counts a `W`-to-`H` difference: each is one no compatibility-list rule explained, since a difference a rule explains leaves no record, only a `compat` binding of its comparison that names the rule's entry;

- in a collect census, no case of `cases.jsonl` is `not-compared` for a reason that fails the case outside collect mode: `w-answer-not-observed` (`compareWarningAnswer` fails a form `warning-build` stored no `W` answer for), `did-not-run` and `not-built-at-head` (`inventory/every-entry-ran` fails them), `failed-before-comparison` (the case failed) or `skipped` (the wrapper fails a skipped case).
  Every other reason names a case that passes in either mode: `no-w-to-b-comparison-in-case`, `unreachable-entry`, `no-b-in-mode`, `w-route-absent`, `shadowed-by-entry` and `unreachable-for-credential` name a comparison the case makes no attempt at by design, `w-to-b-comparisons-compared-no-area` leaves each difference its comparisons found to `differences.jsonl`, and `ran-only-in-warning-build` is recorded in collect mode alone (`identifierCollectFailingReasons`).

A census whose records name no `difference_inventory` reads no inventory, and its union checks the rest alone.

The union prints every compared field with its one value (`same in every shard: <field> = <value>`), and every stamped field with each shard's value (`stamped by each Job (<why>): <field>: <shard>=<value> ...`).

A failure names each missing or duplicated entry unit by its phase, ID, form, method, pattern, field and branch, each read unit as `read <ID>` and each `mixed-build` unit as `mixed-build <ID>`, each with its method, pattern, field and branch, each family by name and each R4 case by name and P row.
For the removed-builder control, run every shard and the union: each record holds the finding `<n> inventory entries lack a registered builder (first 20): <id> (<method> <pattern> field=<field> branch=<branch>)`, and the union fails naming it and the shards that report it.

`TestIdentifierRefusalsShardUnionNamesEachFault` holds the check of the recovery exercise's record to a whole passing set of shard records and records it writes: the record of an exercise that ran the selected `R` at the union's head passes, and the union fails by name on a record that names another image, another index digest or another head, on a rehearsal's record and a negative control's, on no record, on no selection record, and on a selection record that names no `R`.

In a collect census the union groups every shard's `W`-to-`B` difference records as the inventory's own difference groups are grouped, by comparator, area, kind, `location_group`, `detail` and each side's role, whether observed, whether present, type and class, and fails once for each group: `unexplained W-to-B difference group: <count> records in <n> cases, area=<area> location_group=<group> kind=<kind> detail="<detail>" comparator=<comparator> <role>=<class>/<type>,<observed|unobserved>,<present|absent> <role>=<class>/<type>,<observed|unobserved>,<present|absent>; first case <case> (shard <shard>); no rule of <list version> explains it`, the first case being the first record read in shard order.
The inventory records no `W`-to-`H` difference by itself, only each case's count (`modes["w-to-h"].differences`), so the union fails once for each case family whose cases count any: `unexplained W-to-H differences of family <family>: <count> in <n> cases (the inventory counts them by case and records none by area or location); first case <case> (shard <shard>); no rule of <list version> explains them`.
It fails once for each case recorded not compared for a reason that fails it outside collect mode: `case <case> (family <family>, shard <shard>) was recorded not compared for <reason> (<detail>), and outside collect mode <where it fails>`.
It prints, for each shard, the `W`-to-`B` and `W`-to-`H` comparisons and differences it read there, and its verdict line, and the wrapper's last line after it, ends with what it read in all: `difference inventories of <n> shards: <a> W-to-B comparisons with <b> unexplained difference records, <c> W-to-H comparisons with <d> unexplained differences; W-to-B/W-to-H comparisons whose bindings name each list entry: WB-1=<w-to-b>/<w-to-h> ...; with a compat binding of no list entry: <w-to-b>/<w-to-h>`.
The wrapper takes that coverage from the verdict line at the head the union runs at alone, so no other union's verdict line can reach the PASS line, though no fault test logs one.
Where a shard record's manifest names a `difference_inventory`, in the union directory or in an archive there, and that verdict line gives no coverage, as it would if the verdict's opening words changed, the union fails: `a shard record names a difference_inventory, and the union's verdict line at head <head> gave no coverage`.
A census whose records name none, as `null` or not at all, passes with no coverage.
An entry is counted once in each comparison, a comparator control is no comparison, and every entry of the list is printed, so an entry that explained nothing shows `0/0`.
`TestIdentifierRefusalsShardUnionNamesEachFault` holds the gate to a collect census it writes.
Inventories that hold only rule-explained differences and cases not compared for reasons that pass in either mode pass, are counted by entry, and give a verdict line (`identifierShardUnionCheck`, which `TestIdentifierRefusalsShardUnion` runs) that ends with their coverage.
Each of these fails it by name: `W`-to-`B` records differing from one another in one key field each, every one of the five fields of each side among them, each in a group of its own; `W`-to-`H` counts of two families, one of them in two cases; a case not compared for each reason that fails outside collect mode; a shard with no inventory, run without one, or whose inventory names another mode, `H` commit, tested main or `W` commit, or whose summary is not the one its record names; and each JSONL file grown, cut or changed after its summary, or holding a record cut short, and a missing `differences.jsonl`.
`TestIdentifierRefusalsMissingWarningAnswer` holds `identifierMissingWarningAnswer` to the failure that names the comparison outside collect mode, and to exactly `w-answer-not-observed` in it, in `W`-to-`B` and in `W`-to-`H`.
Over a real inventory it holds the step `compareWarningAnswer` takes for a form with no `W` answer (`identifierRecordMissingWarningAnswer`) to the case record it leaves, `not-compared` for exactly `w-answer-not-observed`: in a production case that named `no-b-in-mode` before its `W`-to-`P` comparison, in a complete-mode form compared with `B` alone, and in one compared with `B` and with `H`; with no inventory the step fails the case by that failure.
`scripts/e2e/lib/dispatch-identifier-refusals-progress.test.ts` runs the wrapper's union mode over a union directory holding one shard record, and a stand-in `go` whose log holds the union's verdict line and, standing for another union's, one at another head.
It holds the PASS line to the union's own coverage; its control, a coverage `sed` not tied to the union's head, carries the other union's coverage into the PASS line.
Where the record names a `difference_inventory`, a verdict line whose opening words changed fails the union by name, with the record in the union directory and with it only in `r01-post-1.tar.gz`, as a union's inputs hold it; with the record only in the archive, a verdict line with no coverage passes where it names `null` or none.

## Carrying a shard's result across a merge of main

`packages/envoy/cmd/identifier-shard-reach` decides, for each shard, whether a later merge of `main` into the head reaches the code that the shard's run runs.
A shard that no change reaches can carry its result across the merge, and only the reached shards run again at the new head and tested main.
It reads two diffs: the old head `H` to the new head `H'`, and the old tested main `B` to the new tested main `B'`.
It needs the four commits and, for each shard, the evidence of its run at `H` and `B`:

```sh
go run ./cmd/identifier-shard-reach -old-head <H> -new-head <H'> -old-main <B> -new-main <B'> \
  -evidence <run>=<the shard's artifacts.tar.gz or evidence directory> ... \
  -out reach.json -summary reach.txt
```

Run it at the root of `packages/envoy` in a checkout that holds the four commits.
It loads the programs of each commit, as the read census does, so run it in a build Job, not on a shared machine:

```sh
bash "$REMOTE" --ref <pushed-head> --namespace builds-linux --project linux --mem 16Gi --deadline 3600 \
  --input <shard>.tar.gz=<prefix>/<shard>.tar.gz#<generation>@<sha256> ... \
  --sh 'for c in <H> <H′> <B> <B′>; do git fetch -q --depth=1 origin $c; done && cd packages/envoy &&
    go run ./cmd/identifier-shard-reach -old-head <H> -new-head <H′> -old-main <B> -new-main <B′> \
      -evidence <run>="$RT_INPUTS/<shard>.tar.gz" ... -out /work/evidence/reach.json -summary /work/evidence/reach.txt' \
  --artifacts /work/evidence --out "$TMPDIR/process/reach.log"
```

### What a shard's run runs

For each commit, the tool builds SSA of each program that a shard's run builds there.
At a head, these are Dispatch (`cmd/dispatch`), the harness's test binary (`cmd/dispatch`'s tests with the `e2e` tag), the listener and the sign-in issuer.
At a tested main, these are Dispatch and the listener.
Its call graph follows each static call, and each call on an interface to every method of a module type that the call can reach.
It also follows each function named as a value, each closure, and each exported method of a module type of which a value becomes an interface.

- Every shard runs Dispatch's start (its `main` and package initializers), the route layers (`routeLayers`, `routeHandler`, `ServeHTTP`), the keyed layer (`request_keys.go`), the request decoder (`decode_v2.go` and `decodeJSON`), the listener and the issuer, and what each of them reaches.
  The walk from Dispatch's start enters a route's handler only where code calls it, never where a route table only names it.

- A shard's routes are the routes that its previous run's Dispatch processes served on that build (`H` for the head pair, `B` for the main pair), from the run's routes-hit records.
  The routes of the inventory entries that the shard's units send are added to them: its entries, its read and mixed-build units, and the main-control family that sends its entries' forms to `B`.
  The code of a shard's routes is the closure of their handlers.

- A shard's harness cases are the harness files that register only families and R4 cases of that shard (`registerIdentifierFamily`, `registerR4Case`, each named by a constant).
  Every other harness file is every shard's: the driver, the comparators, the parsers, the shard rules, the entry builders that several families share, and the warning seeders.
  The init functions, `TestMain` and package-level initializers of the other tests that build into the same binary are every shard's.
  What the harness's functions call in its own process, the module's code among it, takes the shards of the functions that call it.

Each Dispatch process that the run stops leaves the routes it served in the run's evidence directory, under `routes-hit/<role>/<label>-<n>.txt`.
`<role>` is the build's role (`W`, `B`, `H` or `P`) and `<label>` the stack's label.
Each line is one `<method> <route>` pair from the process's access lines, with the route pattern Dispatch mounted, and never a path or another value.
An access line whose method or route is not of that form gives `? ?`.

### How a change reaches a shard

Each changed declaration is judged on its side of the diff, in the programs of that commit, so a function that a merge removes is judged where it was.

- A changed function reaches the shards whose code holds it, and every shard where it is code that every shard runs.

- A changed variable, constant, type, `init` function, blank import or build directive reaches each shard whose code holds a function of its package.

- A changed declaration of the harness's test binary reaches the shards that run it or read it, and every shard where it is in a file that every shard runs.

- Every shard is reached by a migration or another SQL file, a build or configuration file (`go.mod`, `go.sum`, `go.work`, `BUILD.bazel`, Bazel files, `package.json`, `bun.lock`), an asset that a program embeds and the dispatch CLI (`packages/envoy-client` and the workspace packages it imports).
  At a head, the harness's script, its libraries and its test data reach every shard too, and so does any other file of `packages/envoy` that the tool cannot place.

- No shard is reached by a comment outside every declaration, documentation, a changelog entry, the test data of another package, a Go file that no program compiles, or a file outside the module, the CLI, the harness and the build configuration.

A shard that no change reaches is `carried`.
Any other shard is `reached`, and its deciding changes are every change that reaches it.

### Where the tool takes every route

A shard takes every route, and the report says why, in each of these cases:

- no evidence of its previous run was given;

- the evidence is of another head or tested main than the old pair;

- the run did not pass (`test_passed` false, or `wrapper_verdict` not `pass`);

- the evidence holds no routes-hit record of the role, as no run before the records existed does;

- a routes-hit record holds `? ?`.

The listener logs no line for each request, so no shard's set of listener handlers can be known: all of the listener is every shard's.

### The report

`-out` writes JSON: the tool's name and version (`sha256:` of its own sources, `cmd/identifier-shard-reach` and `cmd/internal/routegraph`), the two head commits and the two main commits.
For each shard, it holds the verdict, where its routes came from on each pair (the evidence's run, path, SHA-256, head and tested main, or the reason it took every route) and each deciding change, with its pair, side, `file:line`, declaration and reason.
Under `changes`, it holds every change that the tool judged, with the shards it reaches, an empty list where it reaches none.
`-summary` writes one line for each shard and each reached shard's first deciding changes.
The tool's last line on standard error gives its elapsed time and its peak resident memory.

### Controls

`go test ./cmd/identifier-shard-reach` runs the tool over a small module of its own, laid out as Envoy's, with four shards and their evidence:

- a no-op edit inside a function that only one route runs reaches the shards whose runs served that route, and no other shard, and with no edit every shard is carried;

- a no-op edit in a function that no program calls, and in a package that no program imports, reaches no shard;

- a harness edit that makes a family send a route that its shard's previous run never served reaches that family's shard;

- a shard with no evidence, or with evidence of another head, takes every route;

- a migration, `go.mod`, the keyed layer and Dispatch's start reach every shard;

- a function that a merge removes from a shard's code reaches that shard.

On real commits, the controls run the tool with the merge's old head and tested main as the old pair, the same tested main as the new one, and a new head that the Job makes on the old head with `git commit-tree`, which adds the one statement `_ = 0` as the first line of one function.
Give one shard evidence whose routes the tool can read.

- An edit in the handler of a route that the shard's run served reaches that shard, with that handler as its deciding change.

- An edit in the handler of a route that the shard's run did not serve leaves that shard carried, and reaches each shard that takes every route.

- An edit in a function of a command that no shard's run builds, such as `cmd/cipherd`, reaches no shard.

## A killed run's progress

`--artifacts` packs the evidence directory only after the command ends, so a Job whose pod is killed before then, as one killed for memory is, keeps none of it.
So where `RT_STORE` is set, as `--artifacts` and `--store-key` set it, the wrapper stores the run's progress while the test runs: 60 s after the test starts, and 60 s after each store ends, each of these files that grew since its last store is put as one more piece, holding the bytes it gained.

- `manifest.json`, the run's manifest, once.

- `go-test.log`, the test's output so far: each case's `=== RUN` line, its `--- PASS` or `--- FAIL` line and comparison failures, the `mem:` lines and the `case ... finished in` lines.

- `difference-inventory/differences.jsonl`, `difference-inventory/comparisons.jsonl` and `difference-inventory/cases.jsonl`, the difference inventory's records so far, where the run has an inventory.

Each is a file the evidence directory keeps unprotected under the same name, which the union's evidence scan holds to no protected value.
The private stores are not stored: `private-answers/`, `private-protected-tokens.json` and the inventory's `private-request-effects-*.json`.
The shard commands above give `--artifacts`, so every shard stores its progress; a run without `RT_STORE`, such as a local run, stores nothing.

A piece is named `progress/<start>[-<shard>]/<file>/<first byte>-<byte after the last>`, relative to the run's store key, `gs://<bucket>/out/legion/scored/<key>/`.
`<start>` is the UTC time the test started (`20261216T101500Z`), the shard's name follows it where the run has one, and each byte offset has 12 digits.
The key is the run's id, the `run <run>` that ends the launcher's `job <namespace>/<job>: ...` line, unless `--store-key` gives one; each run stores under a directory of its own, since one key can serve more than one run.
The pieces of one file, in name order, join end to start into the file's first bytes: a put that fails is put again at the next store with the same bytes and name, so no two pieces overlap.
A kill loses at most what the files gained in the last 60 s, a 1 s poll and the time a store takes, and what a store under way was putting.
The store ends with the test, within its 1 s poll and after a store under way, and stores nothing after it, since the packed evidence then holds the whole run.
[`lib/dispatch-identifier-refusals-progress.test.ts`](../lib/dispatch-identifier-refusals-progress.test.ts) holds the wrapper's own store functions to that over a stand-in `RT_STORE`; `test:e2e-lib` runs it, and alone it is `bun test --timeout 200000 scripts/e2e/lib/dispatch-identifier-refusals-progress.test.ts` from the repository root.

To list a killed run's pieces and join its log, from a machine that can read the bucket:

```sh
gcloud storage ls 'gs://<bucket>/out/legion/scored/<key>/progress/**'
for piece in $(gcloud storage ls 'gs://<bucket>/out/legion/scored/<key>/progress/<start>-<shard>/go-test.log/*' | LC_ALL=C sort); do
  gcloud storage cat "$piece"
done >go-test.log
```

A command of `legion-remote-test.sh` given `--store-key <key>` reads the same names relative to the key: `"$RT_STORE" list progress/` names them, and `"$RT_STORE" get <name> <file>` fetches one.

## Inputs and verdict contract

- `LEGION_TEST_PG_DSN` — required loopback PostgreSQL server checked through [`lib/loopback-dsn.sh`](./lib/loopback-dsn.md#libloopback-dsnsh).

- `DISPATCH_BIN`, `DISPATCH_COMMIT`, `DISPATCH_CLI`, `LISTENER_BIN`, `APIHOST_BIN` — head `H` (or production `P`) binaries, CLI, and separately labelled nil-Envoy API-host harness executable.
  When omitted, the wrapper builds `envoy-dispatch`, `envoy-listener`, and the per-revision API-host harness from the checkout stamped with `main.buildCommit` and `internal/buildversion.commit`, `envoy-dispatch` with `-tags testhooks`, as every launcher of a Dispatch server for a test builds it, but for production mode, which builds `P` as the release does, untagged; the API-host harness, which carries no flag or hook, is built untagged.
  The API-host harness is labelled as an API-host harness against the named revision, never `cmd/dispatch` or a serving image.

- `BASE_BIN`, `BASE_COMMIT`, `BASE_CLI`, `BASE_LISTENER_BIN`, `BASE_APIHOST_BIN` — exact incorporated main control `B` (including its per-revision API-host harness).
  Never defaults to `W`; missing inputs fail before any test starts.

- `WARNING_BIN`, `WARNING_COMMIT`, `WARNING_CLI`, `WARNING_LISTENER_BIN`, `WARNING_APIHOST_BIN` — historical warning release `W` (default `WARNING_COMMIT=6cece6d2631cdcae657df24b08c873a9acc6e08d`, including its per-revision API-host harness).
  Built from `RT_SECOND_ROOT` when its `HEAD` matches or from `git archive`.
  In production mode `W`'s `envoy-dispatch`, listener and CLI are the historical warning seed build's, and the wrapper refuses `WARNING_BIN`, `WARNING_LISTENER_BIN` and `WARNING_CLI` there.

- `PRESTAGE_SEED_BIN` — optional prebuilt pre-first-stage `envoy-dispatch` seeding binary at `02efb736c39624d5fc8333c724dfe20a36082655` (`4dd31079^1`).
  When omitted in complete and production modes, the wrapper fetches that exact commit by SHA if not already local, builds `./cmd/dispatch`, and records it separately under `seeding_builds.pre_first_stage_dispatch` (never as W/B/H/P or a serving proof).
  In production mode, the wrapper also builds `WARNING_APIHOST_BIN` at `WARNING_COMMIT`, recorded as `roles.W`'s API-host harness, which the R4 API-host cases compare with `P`'s.

- `HISTORICAL_BASE_SEED_COMMIT`, `HISTORICAL_WARNING_SEED_COMMIT` — explicit historical native fixture-writer pins required in production mode.
  The fixed base is `b5d250267c3126086841c5cf2901874bfeb7a212`; the warning build is `6cece6d2631cdcae657df24b08c873a9acc6e08d`.
  Each also accepts optional prebuilt `_BIN`, `_LISTENER_BIN` and `_CLI` inputs.
  Complete mode reuses its existing `B` and `W` inputs.
  In production mode the historical warning seed build is `W`, the role `P` is compared with, so `HISTORICAL_WARNING_SEED_COMMIT` must be `WARNING_COMMIT`; the historical base seeder never populates a compared role or proves serving identity.
  Stop each historical process before advancing its database schema; never restart `B` on a database that `P` has migrated.
  Current unmodified `P` separately performs the historical reads, replays, copies and pass-through writes.

- `IDENTIFIER_REFUSALS_GO_TEST_TIMEOUT` — positive Go duration passed to `go test -timeout`, printed in the run header and recorded in `manifest.json`.
  Defaults by mode: `2h` (`warning-only`), `9h` (`complete`), `4h` (`production`); runs with `IDENTIFIER_REFUSALS_GO_TEST_RUN` follow the same per-mode defaults unless explicitly overridden.

- `IDENTIFIER_REFUSALS_SHARD` — one name of the fixed shard list, a proof run of that shard alone ([Shards and the union](#shards-and-the-union)).
  It needs `IDENTIFIER_REFUSALS_EVIDENCE_DIR`, and in complete mode `EXPECTED_TESTED_MAIN`; it refuses `IDENTIFIER_REFUSALS_GO_TEST_RUN`.

- `IDENTIFIER_REFUSALS_REFUSED_ON_B_CONTROL` — a control for development runs alone: comma-separated `mixed-build` entry ids whose refused request goes to `B` in place of `H`, on the database the two serve.
  `B` stores the row `H` must not, so the entry's no-effect checks must fail on it with `mixed-build/<entry>/head: refusal caused unexpected side effects:` and a line naming that row's table.
  The test refuses it without `IDENTIFIER_REFUSALS_GO_TEST_RUN`, so no proof run takes it.

- `EXPECTED_TESTED_MAIN` — complete mode only: the 40-hex tested main the proof chose before its first shard.
  The wrapper fails before any build unless the tested main (`BASE_COMMIT`) is that commit, and records it in `manifest.json` as `expected_tested_main`.

- `IDENTIFIER_REFUSALS_EVIDENCE_DIR` — the directory that keeps the run's record: `manifest.json`, `go-test.log`, `run-summary.json`, the shard record, the copied difference inventory, the private answers ([Private answers](#private-answers)), the private `private-protected-tokens.json` the union's evidence scan reads ([Synthetic evidence output format](#synthetic-evidence-output-format)) and, where the watchdog ended the run, its `goroutines-<unix seconds>.txt` ([Storage a case compares](#storage-a-case-compares)).
  Complete mode and a shard require it; the wrapper sets `IDENTIFIER_REFUSALS_PRIVATE_ANSWERS` to `<evidence>/private-answers` whenever it is set, and refuses that directory where it already holds files.

- `RT_STORE` — the store command `legion-remote-test.sh` gives a run with `--artifacts` or `--store-key`; the wrapper only reads it.
  Where it is set, the run stores its progress while the test runs ([A killed run's progress](#a-killed-runs-progress)); where it is unset, nothing is stored.

- `IDENTIFIER_REFUSALS_PRIVATE_ANSWERS` — the private answer store's directory, which only the wrapper sets; it refuses a value its caller sets.

- `IDENTIFIER_REFUSALS_E2E_<ROLE>_TREE` and `IDENTIFIER_REFUSALS_E2E_<ROLE>_TREE_ID` — set by the wrapper for `HEAD`, `BASE`, `WARNING`, `PRESTAGE_SEED`, `HISTORICAL_BASE_SEED` and `HISTORICAL_WARNING_SEED`: the directory of the role's source tree and the git tree id of the role's commit.
  A tree that `resolve_tree` extracted from an archive is exported as it is; for a checkout, which also holds files no commit names (its `.git`, the packages `bun install` wrote), the wrapper extracts the commit's archive into `<work_dir>/trees/source-<commit>` and exports that.
  The manifest records each exported directory as `source_tree_dir` beside the role's `source_tree`.
  Before the test reads a build's source it computes the directory's git tree id from its files and refuses a directory whose id is not the role's, so neither the column-default scan nor the comment-list ETag derivation can read another build's source.
  A missing tree or a malformed tree id fails the test before any case runs.

- `IDENTIFIER_REFUSALS_UNION` — a directory holding every shard's evidence directory, record or `artifacts.tar.gz`; the wrapper then builds nothing, needs no `LEGION_TEST_PG_DSN`, and runs the union check (default `go test -timeout 30m`).

- `IDENTIFIER_REFUSALS_UNION_RECOVERY_RECORD`, `IDENTIFIER_REFUSALS_UNION_SELECTION_RECORD` — read in union mode alone: the record of the recovery exercise (the `inputs.json` of its evidence) and the record that selected the recovery image `R` (its `--selection-record`), which the union holds the exercise to ([Shards and the union](#shards-and-the-union)).
  The wrapper makes a relative path absolute and gives the two to `TestIdentifierRefusalsShardUnion` as `IDENTIFIER_REFUSALS_E2E_UNION_RECOVERY_RECORD` and `IDENTIFIER_REFUSALS_E2E_UNION_SELECTION_RECORD`.

- `IDENTIFIER_REFUSALS_DIFFERENCE_INVENTORY` — an absolute directory that is absent or empty, where every `W`-to-`B` comparison records each unexplained difference, every comparison records the areas it compared and the bindings it applied, and every case records whether it was compared.
  Each comparison with `W`'s stored answer (refusal-build, reads, reply-controls, `keyed/legacy-refusal-replay` and `keyed/w-created-replays`) records its `W`-to-`B` differences and counts its `W`-to-`H` differences in place of failing the case, a refusal-build form `warning-build` stored no `W` answer for is recorded as not compared in place of failing it, and the union of a collect census fails on each of them ([Shards and the union](#shards-and-the-union)).
  The mode adds records, among them each table guard finding of a window, which counts toward its assertion as every other window's does ([Storage a case compares](#storage-a-case-compares)); every other comparison result, assertion, failure and verdict stays as it is, and comparisons of every mode other than `W`-to-`B` are counted but never filtered.
  The wrapper refuses a directory that already holds files, records the path in `manifest.json` as `difference_inventory`, prints the summary's counts and largest difference groups, and copies the records into `<evidence>/difference-inventory/` (`IDENTIFIER_REFUSALS_EVIDENCE_DIR`, or the kept work directory's `evidence/`).

- Verdict — [`lib/go-tests-passed.sh`](./lib/go-tests-passed.md#libgo-tests-passedsh) and [`lib/run-verdict.sh`](./lib/run-verdict.md#librun-verdictsh) enforce that `TestIdentifierRefusalsLive` (in union mode, `TestIdentifierRefusalsShardUnion`, `TestIdentifierRefusalsShardAssignment` and `TestIdentifierRefusalsShardUnionNamesEachFault`) prints `--- PASS` and that zero `FAIL` or `SKIP` lines appear.
  Outside union mode the wrapper also fails a run that started no case, and names its selector: the development selector, or the shard and the `-run` pattern.
  A case is a leaf subtest two or more levels below `TestIdentifierRefusalsLive`: a `=== RUN` name that no other `=== RUN` name extends with `/`.
  A family's own subtest, such as `r4` or `reads`, is one level below and never a case.
  A subtest named `w-seed` is no case either: the harness seeds a case before it runs, in a subtest named along the case's own path (`keyed/legacy-refusal-replay/<template>/<variant>/w-seed`), so the seed's parent counts as the case, with that parent's own result, where that parent ran as a subtest of its own.
  The run fails where its log holds `testing: warning: no tests to run` or `[no tests to run]`, or where no case started.
  `go test` exits 0 and prints `--- PASS` for a pattern whose levels match no case: `-run` splits a pattern into levels only at slashes outside parentheses, so `^TestIdentifierRefusalsLive$/^r4$/^(target-read/(registry|x))` matches no name at its third level.

Each HEAD is paired with a GET on the same stack.
The HEAD body must be empty, its status must match the paired GET's status, and its `Content-Length` presence must equal the paired GET's `Content-Length` presence.
When both carry `Content-Length`, the HEAD length must match the paired GET body length; a builder may declare `HeadVolatileTimestamps` for JSON paths whose server-time values the request cannot fix, each bound to a request-window timestamp inside the paired GET's operation window, recording `derived-head-content-length` with the declared paths and window.
When both omit `Content-Length` (for responses that overflow Go's 2048-byte `bufferBeforeChunkingSize` before handler return, so the paired GET is chunked), the check records `head-content-length-absent` with the paired GET's body length and `Transfer-Encoding`.
HEAD absent while GET carries `Content-Length`, or the reverse, fails, and cross-build comparison checks `Content-Length` presence.

## Storage a case compares

A case that snapshots storage before and after its request (`captureEffectSnapshot`, and the capture of `W`'s, `B`'s and `H`'s request in every complete-mode run) reads its compared set row by row: the default tables (`issues`, `near_copy_checks`, `events`, `graph_tuples`, `graph_nodes`, `request_keys`, `request_key_steps` and `message_send_request_keys`) and the tables its builder names (`ExtraTables`: an act-row or actor-row entry's inventory `effects` that name a table, and for every builder the tables its route's handler, triggers and started workers write, by route in `identifierRouteWriteTables`, which `registerIdentifierWritingBuilder` adds).
A request's capture also reads the tables whose rows after it the compatibility list's builders bind its answer to, rows the write read but did not change among them, without adding them to its compared set (its read list, `ReadTables`, which `identifierWToBCapturingBuilders` fills from `identifierWToBCaptureTables`).
On a route of `WB-11a` or `WB-14a` that is every table of `identifierWToBAfterTables`, for a comment's mentions and deliveries, a document's reviews, versions and retirement, an ask's followers, an ask's asked-of person, and a document's question-map revisions, which `WB-11b` holds a revision bump's fold to.
Elsewhere it is the tables each event type the entry's `effects` name needs (`identifierWToBEventTables`), and all of them for an untyped `events` effect: `user_threads` for a comment, ask or message event that person-inbox read (1) covers, `messages` for a message event's thread root, `ask_followers` for a comment or ask event whose copies to an ask's followers the list leaves as gaps, and `asks` and `projects` for an ask event whose ask's asked-of person read (3) names, so that `WB-1`'s builder reads them from each side's after snapshot.
For a `project.updated` they are that project's `project_rank_orders` and `delivery_rank_project_revisions` rows, which `WB-34` binds `W`'s `rank_order` to and `WB-17` binds `B`'s `rank_revision` 1 to, and both tables are in `identifierWToBAfterTables`, so their rows reach each side's after rows.
Such a table is compared only where the compared set above names it anyway: no `W`-to-`B`, `W`-to-`H` or `B`-to-`H` comparison sees any other, the table guard below holds it unchanged by its fingerprint as it holds every table outside the set, and a build that does not have it, as `W` has no `artifact_deletions`, gives its builders no rows of it and makes no difference (`TestIdentifierReadTablesReachTheBuildersUncompared`).
Read (3) takes the ask's issue from the rows the request's window wrote, since appending an event on an issue changes the issue's row in the same statement (`wtobAskedOfPerson`).
Each request the harness sends to a Dispatch process for a case to compare, a CLI's through the harness's proxy among them, goes over a connection of its own with no `Connection` header added (`identifierOneConnectionEach`), since Dispatch answers a request on a connection past a set age with `Connection: close` and a keyed write stores that header with the answer it keeps in `request_keys`, so on a reused connection a stored answer would depend on how long the harness waited before sending it.
A Define entry's `effects` name `word_questions`, the row `store.RecordDefineUse` writes in the request's own transaction, so `H`'s no-effect assertion, the request captures and the `W`-to-`B`, `W`-to-`H` and `B`-to-`H` comparisons each read the word row.
In each of those comparisons the word row binds as every row a request writes binds: its `id` as the row's own identity, its `text_key` through the `definitions.id` pair the case binds, and its `written_at` to each side's capture window by the clock rule.
Its `day`, which `store.RecordDefineUse` writes as the UTC date of `written_at`, must be the UTC date of the same row's `written_at` on each side, whether or not the two days are equal.
Row pairing reads a `day` that is its own row's date as that rule and any other `day` as written, so a word row whose `day` is one off its `written_at` pairs with no row, while two rows written on either side of a UTC midnight still pair.
A comment's or a message's delete entry's `effects`, and its route's writes (`identifierRouteWriteTables`), name `meaning_vectors_owner_repairs`, the row the trigger `meaning_vectors_owner_changed` of `B` and `H` inserts in the delete's own transaction as it takes the post out of its project, so `H`'s no-effect assertion holds a refused delete to no such row and the `B`-to-`H` comparison reads an accepted one's; `W` has no such table, so the `W`-to-`B` comparison finds the row on `B` alone.
An issue creation's route writes, and an accepted suggestion's (`POST /api/v1/comments/{id}/accept` and `PUT /api/v2/comments/{id}/state`), name `issue_task_progress_rules`, the stamp of the issue's task count that `B` and `H` write in the statement that writes the count (`stampTaskProgress` in `docs`); `W` has no such table, so the `W`-to-`B` and `W`-to-`H` comparisons of a creation `W` accepts find the row on the other side alone.
An upload to an issue or a project (`POST /api/v1/issues/{key}/artifacts`, `/api/v2/issues/{key}/artifacts`, `/api/v1/projects/{key}/artifacts` and `/api/v2/projects/{key}/artifacts`) names `reference_excerpt_owed` and `refs_forms_owed`: an upload that versions a document with the text it already holds renders no tree, so it owes the document's excerpts whole and leaves the version's forms row owed (`identifierUnrenderedVersionWrites`).
An accepted suggestion's route writes also name the issue's embedding and coverage rows, which its spec version's triggers refresh, the keyword fill's new version of the issue and the spec vector pass's mark of the version it replaced; and each `/api/v2` route whose handler is its `/api/v1` sibling's names that sibling's tables.
The three review routes (`POST /api/v1/artifacts/{id}/reviews`, `POST /api/v1/artifacts/{id}/versions/{number}/reviews` and `POST /api/v2/artifacts/{id}/reviews`) name `text_trees`: they share `recordReview`, which stores the display tree of the reason it recorded after its commit, and a tree is keyed by its text, so the first accepted review of a reason in a stack stores it, whichever of the three routes that review takes.
Each route whose write fires a `search_items_queue` trigger names the queue row it queues beside the `search_items` row the search index writes from it (`identifierSearchIndexWrites`), since a window that waits after its request for the cursor workers alone, such as a shadowed control's, still holds that row (`TestShadowedAskRewordJudgesItsQueueRowAsAWrite`).
A `mixed-build` request capture (`famMiscSendSettled`) waits after its request only until the keyword fill and the Legion facts loop have passed every event its window wrote (`r4AwaitCursors`), reading each cursor from the table guard's image of its table, which the capture does not compare (`r4CursorWorker.at`), since the table guard holds each cursor at or past every event a window wrote and each worker moves its cursor only after the commit that wakes it.
`TestR4CursorsOwedReadARequestCapturesGuardImages` holds the wait to a capture's images, and `TestR4AwaitCursorsClosesARequestCaptureOnceEachCursorPassesItsEvents` holds it to a real database whose cursors pass the window's event some moments after it commits.
Each snapshot also fingerprints every other table of schema `public` (the table guard, `identifierTableGuard`): the rows it holds and the MD5 of each row version's `ctid` and `xmin` in `ctid` order, in one statement that scans each table once, after one read of the catalog.
An insert, a delete and an update each change a fingerprint, an update that writes every value as it was among them; VACUUM and freezing change none.
A partitioned table, as `B`'s and `H`'s `text_trees` (by display tree version) and `meaning_vectors` (by project), is one table there and in every whole-schema snapshot (`captureSchemaRows`), read through itself under its own name, so each row of its partitions reports under the name of the root of the partition's tree and never under the partition's, as `W`'s ordinary `text_trees` reports, while each partition, by its name, its root and its bound, is schema that two snapshots compare apart from any row (`identifierGuardedTable`, `readIdentifierPartitionBounds`, `identifierPartitionChanges`).
Every assertion that diffs two snapshots (`identifierSnapshotTableDiffs`, `r4PreparedClaimEffects`) and every request capture name each table outside the compared set that changed, was created or was dropped between them, and each partition created, attached, detached, dropped or given another bound between them, whether or not its root is compared, as a problem of that assertion, which fails its case unless the assertion is a control's that must fail against an accepted write (`famMiscRequireChecksFail`), but for the partition of a project the window itself created, and a table an assertion allows to change is still guarded where it is outside the compared set.
That partition is the one partition a window may create: `B`'s and `H`'s index build loop creates `meaning_vectors_p_<lower(key)>` for a project that has none and attaches it in one transaction at its next pass, which can fall inside the window whose request created the project, so the guard passes it where the window created exactly one project on its side and that project's partition, attached to `meaning_vectors` and named as the database's own `meaning_vectors_partition_name` names it, is the only table or partition the window created (`identifierProjectWindowPartition`).
Another key's partition, the partition of a project that stood before the window, an unattached table of that name, a second new table beside the partition, and the partitions of a window that created two projects each fail naming every table and partition the window created; the index builds that follow the attach create no table, and the settle before each window leaves no other project without its partition.
That settle (`settlePartitions`, run by `quiesce`, by a request capture's settle and by `r4AwaitDuePasses`) reads the catalog, and where a project of a database that has `meaning_vectors` (`W`'s has none) lacks its attached partition it runs the product's own partition step once, `store.EnsureMeaningVectorPartitions`, the step every `B` and `H` process's index build loop runs each minute at the start of a pass with no lease and no setting, and then reads the catalog again until every project has its partition (`identifierAwaitPartitions`); the wait is bounded at two of the loop's passes (`identifierPartitionBound`), for an attach that times out on a lock, and fails naming each project still without its partition.
For each such project the step creates the table, adds its check constraint, moves the project's rows out of `meaning_vectors_default`, queuing their owners' repairs, and attaches the table, in one transaction, and builds no index, which the loop's next step does; the settle refuses a project whose rows `meaning_vectors_default` holds before the step runs, since the harness runs every build without vectors and a move between windows would reach no guard.
`H` carries the step of the main it incorporates, `B`, unchanged, so the harness's own build of it is the one `B`'s process runs, and a settle inside an open window finds every partition attached by the settle before it, since nothing in such a window creates a project before its settle, so it runs no step there.
Each settle logs one line, `partition settle role=<role> case=<case> label=<label> missing=<n> step_ran=<bool> waited=<duration>`, so each case's wait for its partitions is measured.
A `quiesce` that readies a window also waits for each takeover record write its listener's kept-role sweep owes within the lead its place gives it, the bound of that window plus `identifierReadyLeadMargin` (`awaitTakeoverWrites`).
The sweep runs every `roleWakeInterval` (`cmd/listener/wake.go:164` at `W`, `:188` at `B` and `H`) and passes each takeover record (a claim that takes a role from its holder, as the `role` branch makes) and each handover record (a claim that names the session it replaces, as the `successor` branch makes), on the stack's stream although no request made it (`role_takeover.go:606-818` at `W`, `:639-852` at `B` and `H`; `role_handover.go:1-22` and `:48-65`):

- A handover record's pass copies nothing while the replaced session reads live.
  At the first sweep after its live window ends (`contracts.SessionLiveWindow`, five minutes), it copies that session's unread messages to the claimant's subject, raises the claimant's wake and writes the record.

- A pass that changed nothing writes the record again once its last write is fifteen minutes old (`takeoverRecordRefresh`, `role_takeover.go:521` at `W`, `:554` at `B`).

- A takeover record's pass writes it finished an hour after its claim (`takeoverRecordLife`).

The wait reads each record's last write and, for a handover record, its place on the replaced session's subject and that subject's last message.
Until it knows the tick of the stack's listener process, it holds a record whose next write comes due within the lead from that moment until a read finds the record written since, and fails by name a record still owed two sweeps and 30 s after its write came due (`identifierTakeoverWriteBound`).
The first such write teaches it the tick: the sweep runs every five minutes at a fixed phase of the epoch (`startSweep` and `untilPhase`, `cmd/listener/main.go:2481-2510` at `W`, `:2869-2898` at `B` and `H`), so that write's stored time fixes each tick of that process, which `sweep-tick: role=<role> listener_pid=<pid> t0=<time> learned_from=<record>` logs, and a restarted or new listener process is learned again.
Once it knows the tick, it waits only where the next tick's span (15 s either way, `identifierSweepWriteSlack`, since the three stacks' processes of one run learned ticks within 0.1 s of the same phase) opens within the lead and some record's write is due by that tick, and only until that tick's writes have landed; a write off the tick, and a write sure to be due that is missing when the span ends (a late tick), fail by name.
A settle inside a window waits for none, since a wait there could only bring the write into the window; instead it fails by name a window of its stack that has outlasted its bound and met a tick, with the bound, the span and the tick (`identifierWindowMetTick`).
After a takeover wait the settle reads the session reaper again, since that wait can bring a reap within the reaper's lead, and repeats both until a takeover read holds nothing (`identifierAwaitReapsAndSweeps`, `TestIdentifierSettleReadsTheReaperAgainAfterASweepWait`).
Each wait logs one line, `takeover-settle: role=<role> case=<case> label=<label> held=<n> kinds=<copy, refresh and finish counts> waits=<records and the tick it waited for> t0=<time> waited=<duration> stack_waited=<duration>`, so a run's cost of the wait is read per stack.
`TestIdentifierTakeoverWriteWaitKeepsSweepWritesOutOfTheWindow` holds the wait to a stream of its own: the copy and the refresh a pass makes inside a window opened without the wait each fail its `B`-to-`H` comparison naming `effect:nats-calls-right[0]`; once the record is written it owes nothing and a window the wait readies compares equal; and a copy or refresh still owed past its bound is named.
`TestIdentifierSweepTickHoldsOnlyATickWithAWriteDue` holds the tick rule under a 20 s window's lead: a tick with no write due, or beyond the lead, holds nothing; a write off the tick, a missing sure write and a window that outlasted its bound and met a tick are named; and a restarted listener does not use the old process's tick.
Each `quiesce` logs one line, `quiesce-phases: role=<role> case=<case> label=<label> ready_lead=<duration>`, with the lead its settles took and the time of each of its phases (`partitions`, `renewal`, `settle`, `reaps` with the sessions it held for the reaper, `takeovers` with the records it held for the sweep, and `resettle`) and, beside each settle, the time it waited on each kind of busy work; each request `sendBuiltWitnessed` sends logs `send-phases:` with its waits before its window, its exchange and its access line, and `reply-controls` logs `reply-seed-phases:` for each seed and `reply-probe-phases:` for each lone-CR probe, so a case's long wait is named by its phase.
Every 30 s, and at the end of each case (an entry's form in one phase, a family or an R4 case), the run prints one line to standard output rather than to a test's log, `mem: at=<case-end|tick> case=<case> phase=<phase> go_heap=<B> go_goal=<B> go_total=<B> go_limit=<B|unset> goroutines=<n> rss=<B> children=<n> children_rss=<B> sandbox=<B> pgdata=<B>` (`identifierMemLine`): the test process's Go heap, heap goal, Go total and soft memory limit, its goroutines and VmRSS, the count and VmRSS of the processes that descend from it, its cgroup's memory as the remote test launcher's sampler reads it (under gVisor, the whole sandbox's) and the size of `/pgdata`, each `unread` where the process cannot read it.
Its case and phase are the ones the case's helpers last named (`identifierInventoryPhase`), or `compare` while a comparison runs, so a case that never ends shows as a run of `tick` lines naming it, and a comparison that never ends as those lines at `phase=compare` with a rising `go_heap`.
At its start `TestIdentifierRefusalsLive` sets that soft limit on its own process alone (`debug.SetMemoryLimit` sets no environment variable) to four fifths of the limit in `/sys/fs/cgroup/memory.max`, or in cgroup v1's `/sys/fs/cgroup/memory/memory.limit_in_bytes` where that file is absent, rounded down to a whole byte, so its collector runs before the heap passes it rather than at twice the heap it holds, and logs `soft memory limit:` with both figures, or with why it set none where the file names no limit or cannot be read (`identifierSetSoftMemoryLimit`, `TestIdentifierSoftMemoryLimitIsFourFifthsOfTheCgroupLimit`).
Where the run has an evidence directory, which the wrapper gives every run of the test, `TestMain` puts one pipe in place of the test process's standard output and standard error, and of the log package's output, before the first test, and a reader forwards each byte to the real standard output and notes when it got there (`watchIdentifierRunOutput`).
`go test` hands the test binary one pipe as both its outputs, so the log keeps every write whole and in the order it was made.
The pipe hears every byte the process's Go code writes: the testing package takes `os.Stdout` as its writer when its tests start, after the pipe is in place, and every other writer reads `os.Stdout` or `os.Stderr` as it writes.
Only the runtime's own reports, such as a crash's, go to the real standard error unheard, and a crash ends the process with whatever the reader had not yet forwarded.
From the start of `TestIdentifierRefusalsLive` (`identifierArmWatchdog`) until the reader has forwarded the process's last byte, a watchdog ends a run that gets no byte to the real standard output for 10 minutes (`identifierSilenceBound`); the mem line alone prints every 30 s, so only a run whose ticker or whose output is stuck reaches the bound.
It writes every goroutine's stack (`runtime/pprof`'s goroutine profile at debug 2) to `goroutines-<unix seconds>.txt` in the evidence directory, then to standard error, then prints `--- FAIL: TestIdentifierRefusalsLive (identifier refusals watchdog: no byte reached standard output or standard error for <silence> (bound 10m0s); last case mark case=<case> phase=<phase>; every goroutine's stack is in <file>)`, whose case and phase are the ones the mem line would print, and ends the process with status 1.
It gives the two outputs a minute at most (`identifierWatchdogWriteBound`), so a standard output that takes no write, which stalls the reader and so is a silence too, still ends the run, with the file as its record.
`TestIdentifierWatchdogNamesASilentRun`, `TestIdentifierWatchdogHearsARunThatKeepsPrinting` and `TestIdentifierWatchdogEndsARunWhoseOutputBlocks` hold the watchdog to that on a short bound, with the end of the process replaced so that the test goes on.
Every harness call to a native listener that fails ends in `identifierListenerCallFailure`: each one `doHTTPRequest` sends, the role cases' forward of Dispatch's role read (`r4NativeRoleRig`), and the last read of each listener readiness poll.
Where the call timed out, it first sends SIGQUIT to that listener's own process, by the pid of the process the harness started (`newNativeListenerProcess`), on which the Go runtime writes every goroutine's stack to the listener's stderr and exits with status 2.
It keeps what the listener wrote after the signal in `private-stderr-listener-<label>-goroutines-<n>.log` in the private store, or logs it in the test's log where the run keeps no private store, and only then fails once, naming the call, the listener and its pid.
The listener has then ended, so a later call to it fails naming that dump, and the later cases on its stack fail too.
`TestIdentifierTimedOutListenerCallDumpsThatListenerFirst` and `TestIdentifierTimedOutCallToAnotherServerTakesNoDump` hold it to that against a stand-in listener that never answers.
The failures of `doHTTPRequest` and of `identifierListenerCallFailure` state a timeout's error after the harness's own `timed out: ` (`identifierTimeoutMarker`), since Go words the same client timeout differently by where its deadline ends the request; `TestIdentifierCallErrorMarksOnlyATimeout` holds the marker to timeouts alone.
On a `B` or `H` database, `quiesce` also waits until no check state mark is due (`check_states_owed` rows with `due_at <= now()`, `identifierCheckStatesOwedBusy`), and fails naming that table and the count past its bound: a write to a table a check state is computed from inserts its issue's mark in the writer's own transaction, and the check states settler every `B` and `H` process runs deletes it in a pass at most a second later, so a window that closed first would hold the mark; `W` has no such table, so nothing is waited for there.
On a stack where each runs, `quiesce` also waits until the keyword fill's cursor (`search_text_versions_fill.event_id`, `identifierKeywordFillBusy`) and the Legion facts loop's events cursor (`issue_facts_cursor` row `events`, `identifierLegionFactsBusy`) stand at or past the newest event, each for at most a minute (`identifierKeywordFillBound`, `identifierLegionFactsBound`), and fails naming the cursor and both event ids past it, since the table guard holds both cursors at or past every event a window wrote (`identifierCursorViolations`).
On a database that has `search_text_versions_spec`, each settle then waits, for at most a minute (`identifierSpecVectorBound`), until the keyword spec vector pass has marked every issue version that a later version of the same issue replaced, but for one whose spec version the build's own pass leaves for a later sweep, as its own candidates read (`identifierSpecVectorsOwedQuery`, `identifierAwaitSpecVectors`), and fails naming the pass and the count past it.
That spec version is, by the build the stack runs (`identifierSpecVectorLeftOf`), one that holds markdown and no vector at `W` (`textversions/specvectors.go:138` at `6cece6d2`), and a document version, whole or delta, with no vector at `B` and `H` (`:141` at `ccd91893`, `versions.IsDocument`, so a delta version whose text its `artifact_version_forms` row records counts too); a stack of any other build fails the settle naming it (`TestIdentifierSpecVectorOwedCountIsEachBuildsOwn`).
The keyword fill's holder runs the pass only after a fill pass that caught up, so the fill's cursor at the newest event does not say the versions its events replaced are marked, and a mark written after a window closed would land in a later window.
`TestIdentifierClosingSettleWaitsForTheSpecVectorPass` holds the wait to that on a stand-in database: without the wait the next window's guard finds `search_text_versions_spec` changed, with it the request's own window holds the mark, and a mark that does not land within the bound fails the settle naming the pass.
A rewrite case's exchange hook (`actRowHoldRewrite`) waits inside the request's window for the run to end, then fails the case naming the ask where the run sent a side question (`actRowRewriteSideQuestion`): the case's ask is written by `idRefSharedAgentSess`, which `registerListenerSession` registers with no capabilities, so no build sends it one, and no settle waits for the refine `B`'s run makes of an answered one (`api/ask_rewrite.go:411-425` and `:705-711` at `ccd91893`).
The failure names the wait a case whose writer takes `btw` adds first: `ask_rewrites.refined_at`, bounded by the question's `created_at` plus `sideQuestionWait` plus the refine's model call.
The hook records the run on its stack (`recordRewriteRun`) and logs it on a line prefixed `rewrite-run:` (its role, ask, state and whether it sent a side question); the first `quiesce` that ends past it marks it with the newest event (`closeRewriteRuns`), and each later `quiesce` and the stack's end fail, naming the ask, its case and the event, on an `ask.edited` of that ask above the mark (`lateRewriteEdits`), once per run.
The end's check (`endRewriteRuns`) runs once, from the stack's `stop` or from a cleanup that runs just before the stack's pool closes, whichever comes first, since the harness stops `H` and `B` only after their pools' own cleanups; it logs how many runs it read for and how many it named on a line prefixed `rewrite-runs:`.
`TestActRowRewriteSideQuestionFailsByName` and `TestIdentifierLateRewriteEditFailsByName` hold both checks to that, including a run whose row holds a side question and a late edit of a recorded ask, which fail, and an edit of an ask no run holds and one at or below the mark, which pass.
`TestIdentifierRewriteRunsEndCheckFailsALateEditFromEitherEnd` holds the end's check, on a stand-in database, to failing a late edit by name whether the pool's cleanup or `stop` runs it first, once, and to failing naming the read where the pool closed before any check.
Every window, a probe's (`openWindow`), a request capture's and an R4 window, holds the suggestion outcome sweep on its database from its readying to its closing snapshot (`identifierWindowReadiness`, `identifierTakeSweepHold`).
Readying the window settles the stack and then opens a connection of the harness's own to the database and runs `BEGIN; LOCK TABLE suggestion_outcome_cursor IN EXCLUSIVE MODE`.
Each pass of the sweep first takes the cursor's row `for update` in its page's transaction, which waits behind that lock, and the lock itself waits for a page in progress to commit, while a plain read of the table takes no lock that conflicts with it.
The window releases the hold, committing and then closing that connection, right after its closing snapshot, and also where an R4 window's end or a request capture's finish gives up before it and where its test ends with the window still open, so an abandoned window leaves no hold taken.
A window opened inside another window's hold on its database (a request capture or an R4 window within a probe's, or a probe's within an R4 window's) takes no second hold, and its close leaves the outer window's hold taken.
The hold refuses a database whose sessions start with a nonzero `lock_timeout`, `statement_timeout` or `idle_in_transaction_session_timeout`, under which a waiting pass would fail inside the window or the lock would end before it closes.
The hold's reads of the cursor and the suggestions go by the simple protocol, so its idle transaction holds no snapshot (`backend_xmin` null, which `suggestion-sweep-hold` checks while a pass waits on it), and no `CREATE INDEX CONCURRENTLY` of `B`'s or `H`'s meaning vector or search index builds waits on it.
A hold whose connection or transaction was lost before its window closed fails the window naming it, and its lock is still released (`TestIdentifierWindowsOpenUnderTheSweepHold`).
The settle that readies a window waits out a listener_ready report, a document compaction and the lapse of the person's sign-in confirmation due within the window's bound plus 10 s (`identifierSettleReadyLead`, `identifierReadyLeadMargin`), 30 s for a 20 s window, so none comes due inside a window that keeps its bound.
An R4 window counts its listener_ready reports only after its closing snapshot, so its settle waits out a report due within the larger of that lead and its stack's previous R4 window's time from that settle's reading of the due time to its count, plus 10 s; a stack's first window keeps the bound's lead, and each window logs its lead on a `listener-ready-lead:` line and its own time on a `listener-ready-exposure:` line (`r4ListenerReadyLead`, `r4RecordReadyExposure`, `TestIdentifierR4ListenerReadyLeadFollowsTheStacksOwnLastWindow`).
Where a relay viewer's heartbeat refreshes that confirmation the settle waits for it, and on any other stack whose person signs in with a cookie it waits for the lapse and refreshes the confirmation with one cookie request of its own outside every window; an R4 window whose confirmation still lapses within its bound fails as it opens, naming the lapse (`signInConfirmationBusy`, `identifierSignInLapseInWindow`, `TestIdentifierSettleRefreshesTheSignInConfirmationBeforeTheWindow`).
A settle inside a window open on its database, the one that closes a probe's window or a request capture's and one nested in an outer window, waits out none of them, since a wait there could only bring what it waits for inside the window; a listener_ready report that lands inside a request capture or an R4 window anyway still fails it (`identifierListenerReadyInWindow`, `TestIdentifierClosingSettleWaitsOutNoListenerReady`).
A `quiesce` run while a window's hold is taken on its database, before that window's opening snapshot, waits out none of them either (`settleReadyLead`, `TestIdentifierSettleUnderAWindowsHoldWaitsOutNoListenerReady`): the window's span counts from the hold's taking, and its opener's settle, run before it took the hold, had the lead of the window's whole bound.
Every stack that runs a listener waits these listener_ready reports out, in an R4 window's settle as in a request capture's, logs its listener's first report before its first window, and lets its listener's wakes stand still before a capture's closing snapshot but those a copy it holds for its session's own consumer owes (`runsListener`, `identifierDurableBusy`), a hook stack too: only its Dispatch runs without NATS, and its listener publishes on the stack's stream as every stack's does (`TestIdentifierHookStackSettleWaitsOutItsListenersReport`).
A settle that readies a window starts waiting for each document compaction the stack's serving process will make within its lead (`identifierCompactionOwed`): of a document whose rows that process wrote since it registered (`servingSince`, its own `registered this server process` line), or whose room the settle noted on that process's compaction queue itself, and that process has not logged as not folding (`identifierUnfoldableRooms`), at the later of its due moment and its queue's first check 2 minutes after the earlier of that process's first write of it and the settle's note (`identifierCompactionCompactsIn`, as docs' `compaction_queue.go` does at `W`, `B` and `H`).
A load notes a room on that queue too, and no table records a load, so a document only an earlier process wrote may be compacted by the serving process's queue at its due moment, as `T6`'s was inside its window, or never.
So the settle notes each such document itself (`identifierCompactionToNote`, `noteCompaction`), once it comes due within the lead plus 2 minutes, so that the queue's first check comes by its due moment, and it notes every overdue document, whoever wrote it.
The note is one read of the document's text, `GET /api/v1/artifacts/{id}/text` as the shared agent, whose credential reads and writes no row, on a route that writes nothing; the notes step of `compaction-run` shows that the read leaves each table of the database as it was, the compared set by every row and every other table by its row count and the ctid and xmin of every row version (`identifierTableFingerprint`), which any insert, update or delete changes, so no row differs between sides because one side noted a document.
A document the queue compacts may land as soon as it is due, since a load no settle made may have queued an earlier check, so the settle waits for each one due within its lead however late its latest landing is; a document the serving process wrote, one of whose older rows an earlier process wrote, is waited for once that older row is due.
No window opens while a noted document is due before that window's closing bound: its compaction is waited for first, and a compaction that still lands inside a window fails that window by name (`identifierCompactionLandings`).
A stack that runs no Dispatch process of its own, the recovery exercise's database stack, notes through the process that serves its database (`servingAPI`).
It also waits for the compaction the eviction of a document's room makes: ygo's idle sweeper evicts a room a minute to a minute and a half after its last write (`roomIdleTimeout` and its sweep every 30 s), and the eviction folds, under the 2-minute tail rule, every row a tail old then (`servicePersistenceAdapter.Compact`).
A document the serving process wrote, two of whose rows are a tail old by the earliest eviction moment, is owed from when that moment falls within the lead, is expected by the latest moment, and is held to the same grace (`identifierNextCompaction`); the settle reads the last write from that process's own rows, as for the queue.
A document two of whose rows are a tail old only by the latest eviction moment is folded only where the sweep comes late enough, and a room the sweep evicted sooner folds nothing and leaves no trace, so that document is owed alike from when the earliest moment falls within the lead, and is waited for until its fold lands or until 5 s past the latest moment, by which the sweep has evicted its room (`identifierRoomEvictionSlack`), and then ends without failing.
An accepted suggestion's window on `B`, which waits about 10 s for the search coverage fold before it closes, can otherwise meet the eviction of a room an earlier case wrote a minute and a half before, which `TestIdentifierCompactionWaitWaitsOutARoomEvictionThatMayFold` holds the wait to.
Each compaction it waits for must land by its own due moment plus a minute (`identifierCompactionGrace`), its due moment read when the settle first found it owed, so one already more than a minute overdue fails at once; one still owed past that fails the settle naming the document's artifact id, its due moment and how far past it the settle is (`identifierCompactionWait`).
The whole wait must also end by the latest due moment of any compaction at its start, or of a document the settle noted since, read when the wait first finds it noted, plus a minute, since no request runs during a settle to write another document, and a wait past that fails naming each compaction still owed (`TestIdentifierCompactionWaitHoldsADocumentNotedDuringTheSettleToItsOwnBound`).
A run of documents falling due less than the lead apart keeps the settle busy for as long as the run lasts, each compaction landing on time; the time the settle waits on compactions alone counts against no other work's 20 s deadline, and every other kind's busy time counts in full (`identifierSettleBudget`).
That time, which compactions add to the settle, is logged as `compaction_alone` beside each settle on its `quiesce-phases:` line and beside `capture-settle` on the request's `send-phases:` line, and an R4 window's wait as `r4-compaction-wait:`.
A settle whose context ends first fails naming what was still busy.
Each window's table guard names a document compaction that wrote in it, a fold of `doc_updates` or `doc_compaction_owed` letting go of a document whose rows still stand, whether or not its case compares those tables (`identifierCompactionLandings`); an R4 window names one too.
A pass of the hourly compaction sweep whose tick, by its process's own `leased pass ran` line, was due between a window's readying and its close fails that window (`identifierSweepsStartedIn`); the held `document-compaction` lease keeps every pass out, so on a run that holds it this never fires.
No request handler runs or waits for that sweep at `W`, `B` or `H`: its one caller is the goroutine the store loops start (`startup_store_loops.go:149` at `W`, `:200` at `B` and `H`), and a request's cold read of a document only queues it on the serving process's own compaction queue (`docsCompactionNote`, `api/read_classes.go:125` at `W`, `:158` at `B` and `H`).
A pass of the maintenance sweep fails a window the same way, by its own `leased pass ran` line (its lease is named `suggestion-outcomes`, `api/maintenance.go:26` at `W`, `:28` at `B` and `H`, though it is not the suggestion outcome sweep the window holds), since its delivery sweep sends the pending attempts no window's settle waits for; a stack on the role stacks' background schedule runs it once a day, its first pass a day after the start (`identifierQuietBackground`), so it fires only on a stack whose case sets a shorter interval.
Before a request capture that opens no window inside another, `sendBuiltWitnessed` runs `quiesce` with the lead of the capture's window bound plus 20 s, one `identifierReadyLeadMargin` more than the capture's own, and no time limit, so it waits out such a run; the capture's own settle, limited to 120 s, then follows within that margin and owes no compaction, and its `send-phases:` line names that wait `pre-settle`.
`quiesce` itself waits for no pass of the sweep: the hold keeps every pass out of the window.
As it takes the hold, each window logs `suggestion-drain: role=<role> case=<case> label=<label> owed=<work>`, what the sweep had yet to do then, which the hold keeps it from doing until the window closes.
As it closes, each window logs `window-span: role=<role> case=<case> label=<label> span=<duration> bound=<duration>`, its span from the hold's taking to its closing snapshot beside 20 s (`identifierWindowSpanBound`) or a longer bound its case names on the opener (`openWindowWithin`, `beginR4WindowWithin`, `identifierBuiltRequest.WindowBound`), as `listener-reason`'s role and `d27-ms` windows do; neither line fails anything.
A window that opens with no hold taken on its database fails naming the window, and so does a probe's snapshot (`captureEffectSnapshot`) that no opener readied.
The sweep moving the cursor or changing a suggestion's `swept` or `outcome` between the hold's taking and its release fails the window naming the table, while a request's insert of a suggestion and a delete's cascade do not (`TestIdentifierWindowsOpenUnderTheSweepHold`).
A request capture waits until no Dispatch process holds a broker answer its request could reuse: for a request that presents a broker token, until 5 s and 250 ms after the broker front last answered an introspection of any token, since one front serves every stack (`ciphertoken.AffirmativeCacheTTL`); and for every request, until as long after the front last relayed the broker's metadata document (`identifierBrokerCacheWait`).
A request that presents a fresh broker token waits out no introspection.
`identifierSharedRig.freshBrokerPersonToken` mints a token that the stub broker answers as it answers the rig's own, and every build of one read, or of one entry's form, presents the same token.
Dispatch keeps a broker's answer in each process alone, keyed by the token (`ciphertoken`'s `Verifier.known`), so each process meets the token new in its own window.
The introspection's form body, `token=<token>`, is the only compared byte the token reaches, and it is the same on both sides with nothing bound.
The window must then hold the broker's introspection of that token, or the case fails, naming the request: its broker answer came from a cache entry a prior window filled (`identifierFreshBrokerAnswer`).
The wait for the metadata document stays for every request.
Each read of the family `reads` that uses a broker token presents a token of its own (`actRowReadKey`), and so does each captured `warning-build` and `refusal-build` request of an entry's form that uses a broker token (`presentFreshBrokerToken`), but for:

- `W`'s request of an entry `W` lacks (`warningBuild` `absent`): `W`'s router answers 404 before it authenticates, so its window holds no introspection to check, and it keeps the wait;

- a request whose builder signs a broker token of its own: an approval form's (`actRowApproveBrokerToken`), or a daemon's (`fieldRowDaemonHeaders`, whose builder fills Dispatch's cache on purpose before the capture); each keeps its token and the wait.

`reads/cached-broker-answer-control`, which runs in `reads-get`, presents one token in two windows on one stack with no wait, and holds the check to naming the second window.
`TestIdentifierReadsFreshBrokerTokenControls` holds the check, and the equal comparison of a shared token, to deltas of its own.
The family `suggestion-sweep-hold` proves on one stack of `H` (`P` in production mode) that a pass that comes due inside a held window waits on the hold's lock and moves the cursor only after the window's closing snapshot.
The family `compaction-run` proves on one stack of `H`, on a database of its own, that a request capture sent amid a run of compactions opens its window clear of them:
its serving process writes 14 documents through its own routes, one every 10 s, each due 15 minutes after its edit, so its queue compacts each at its due moment;
it sends one captured request 25 s before the first falls due, and fails where the capture fails, where its window's table guard names a document compaction that landed, or where a document of the run still owes its compaction after the capture.
The run comes due by the tail age, as rows written before a request under the 16-row rule all come due within 2 minutes of it, inside the capture's own 120 s.
It then edits a fresh document again 65 s after its first edit and sends one captured request 30 s later, and fails where that document's first row has not moved when the capture closes, since its room's eviction, due from a minute after the edit, would then land after a window no settle held for it.
Last it writes four documents, relaunches the stack's process and, while none serves the database, puts three of them 20 minutes back, so each reads as an earlier process's and overdue, which no queue of the new process holds (`runCompactionNotes`).
With the settle's note removed, the read that notes one, made as `T6`'s load was, leaves every table as it was, and the window that holds that document's compaction names it, as `T6`'s did;
the step fails where the read changes a table or the window does not name the compaction.
With the note, one loaded so and one never loaded are both compacted before the window the settle readies opens, the second by the settle's note alone, and the step fails where either is not, or where that window names either.
Then the window's own edit of the fourth document, which the settle does not note, makes its room's eviction fold the older rows inside the window, and the step fails where the settle noted that document or the window's table guard does not name the fold.
`TestIdentifierCompactionWaitNotesADocumentOnlyAnEarlierProcessWrote` holds the note to stand-in schedules, with no stack.
Each request a stack sends meets its fixture sessions freshly registered on its listener, and `reply-controls` registers each ordinary reply's replier again just after them, with the body its seed registered it with and for no session the case did not register (`TestActorReplyRenewalRepostsOnlyTheRegisteredReplier`), so each reads live at the request on every build;
both renewals end before the request's window opens, and a role's earlier holder and a session its successor replaced are never registered again.
Each seed project a stack creates (`ensureSeedProject`) first waits, on a build that makes the delivery rank cutover, `B`'s and `H`'s, until the cutover is made and its own events are published, and fails, named, after its bound (`identifierAwaitRankCutover`, `TestIdentifierAwaitRankCutoverWaitsForTheCutover`).
So the project is created after the cutover:
its rank order is the cutover's `one_board_order`, its revision row starts at 1 in its create, and the cutover appends no `project.updated` to it.
`W` makes no cutover and does not wait.
A stack whose Dispatch runs without NATS, as the keyed hook stacks do, starts no outbox (`startOutbox`, `cmd/dispatch/startup_outbox.go:18` and `:41` at `B` and `H`), so nothing publishes the cutover's events there:
its seed project waits, under the same bound, for the cutover to be made alone, and fails, named, where it is not;
the events stay unpublished in the compared tables, alike on every such stack.
A write that background work makes inside the window is judged on its own side:
in `duty_holds`, `duty_passes` and `server_processes` only a renewal of the stack's own hold, a pass of its own timer (a timer's first pass inserting its row pair) or its own heartbeat passes (`identifierOwnRowChanges`), and `event_horizon` passes only as its own log bounds it (`identifierEventHorizonViolations`).
The stack's own holds are those of `identifierOwnHolds`:
the outbox's publisher hold, the keyword fill's and each delivery intake's, which `W`, `B` and `H` all take;
the CI record watch's (`dispatch-ci-record-watch`), which only `B` and `H` take, in a process with NATS and no GitHub App key;
and the CI intake's (`delivery-intake-dispatch-ci`), which only `B` `298a7f84` and `H` take, in every process with NATS.
Each hold's own holder is the holder its row held live at the window's start.
The CI intake's watch after every fetch finds the durable quiet and moves its position row's `behind_since` to the NATS server's clock, about every 5 s.
So `ci_event_positions` is judged on each side too: only the row of `dispatch-ci` at worker 0 may change, and only its `behind_since`, forward and to no later than the window's end; the row may be inserted only where none stood, by a first bind whose `last_commit_at` lies in the window (`identifierCIPositionViolations`).
A write any other background work makes inside the window fails the case as the request's own would.
An R4 window takes those tables out of its cross-side comparison only once that judgment passes, and a table whose rows fail it stays in the comparison and fails the case (`identifierJudgeR4Window`).
The reference forms drain is an idle duty (`refs-forms-result`) for that same rule:
every 30 s it indexes each document a seed wrote by SQL, which the version's triggers leave owed, the rebuild builder's among them, so it would index one side's seed before that side's window and the other side's inside it;
held, each such seed stays owed until its own request indexes it.
A write a request's own credential makes outside the compared set is judged on its own side too:
a session cookie's request whose person's sign-in confirmation has lapsed refreshes it, and may write only `refresh_token` and a `confirmed_at` inside the window, on the `people` row of the person an access line tied to it names as its user (`identifierSignInRefreshProblems`).
Where a case's compared set holds `agent_tokens` or `agent_read_tokens`, only a presented token's use, its `last_used_at`, is judged there, and the comparison judges every other column and every row the request added or deleted (`identifierOwnRequestRowChanges`).
At `B` and `H`, the verification of a broker token that names a person ties the session it proves to that person's canonical login in `session_owners`, once, where no row holds the pair, before any route decides (`recordSessionToken`, `api/broker_token.go:404` and `:624-649`, `access.TieSession` at `access/store.go:706-723`, at `B` `ccd91893` and `H`; `W` writes no tie).
A broker-token request's compared set holds `session_owners` beside `dpop_proofs` (`identifierOwnRequestTablesOf`), so the `B`-to-`H` comparison compares the row, and the rule admits at most one added row, of the pair a token presented in the window ties, where none stood before; a second row of that pair, a row of another pair, a row of a token that names no person, a change and a delete each fail, named by the row's key (`identifierSessionTieChanges`, `TestIdentifierSessionTieIsTheProvedSessionsOneRow`).
The harness records each token's tie as the stub broker is told to answer it (`identifierBrokerSays`).
A read case opens only after a request with its personal credential has stamped that token's use within the last 45 seconds, so no stamp falls due between its clean and CR reads or their paired GETs, which would answer different `last_used_at` values (`famKeyedSettleTokenUse`, called from `actRowObserveRead`).
Inside an R4 window, every Dispatch process the stack itself stopped or launched is its own, named from the process's own log:
the instance it registered and deregistered and the holders it took its holds under (`identifierStackProcessOf`), with its registration or deregistration inside the window (`identifierWindowProcesses`).
A stopped process's registry row may be deleted and its holds released or lapsed as its shutdown does, and a launched process's registry row and holds may be inserted or taken over as its start does, the keyword fill's hold moving only from the stopped process's fill holder to the launched one's;
any other such row fails the case (`identifierProcessRowChange`).
The keyword fill cursor's holder moves only to the launched process's logged fill holder, and only from the logged fill holder of a process stopped inside the window or, where the case stopped its process before it opened the window (`r4PreparedRestartReconcileWindowed`, `r4PreparedReconcilePass`), of the stack's process that deregistered last before the window opened, while no stack process was live at its start;
the cursor row's value before the window must be that holder exactly, so an older process's holder, a holder no stack process logged, or a process's still live at the start fails (`identifierStoppedBefore`, `identifierProcessChanges`).
The keyword fill's cursor row, judged on each side alone, may name the holder of the fill hold live at the window's start or end, or the fill holder a process the window launched logged, so a launched process that wrote the row and released its hold before the window closed passes, while a holder only a stopped process logged fails (`identifierFillHolders`, `identifierCursorViolations`).
A delivery intake, the CI record watch of `B` and `H` and the CI intake of `B` `298a7f84` and `H` each log their take without the holder they write (the CI intake names its durable, `dispatch ci intake: took the hold` with `durable=dispatch-ci`), so such a hold inserted or taken over inside the window is the launched process's only where every registry row live at the window's end is named by one of the stack's processes, exactly one of them logged taking that hold inside the window and it is the launched process, the row's holder differs from the one it had before, and its expiry follows the clock rule (`identifierIntakeTakeExplained`).
The set of what those processes did, each named only as stopped or launched, is carried in the window's delta (`own_process_changes`) and compared `W`-to-`B` and `B`-to-`H`, so a hold one build leaves held fails even where that build's own shutdown explains it (`identifierProcessChanges`, `TestIdentifierRestartWindowJudgesTheStacksOwnProcesses`).
With `IDENTIFIER_REFUSALS_DIFFERENCE_INVENTORY` set, each finding is also recorded in `differences.jsonl` ([Difference inventory records](#difference-inventory-records)).
An R4 case that reads only the rows it names after its request takes no snapshot before it, so the guard does not hold its window.
An R4 case's answer that carries the rows its request window changed compares them under the case's own R4 table permissions, as the case's tables are compared, so a permitted R4 change in a window row passes only where a permission of that table names it;
a permission that names an answer covers that answer's window rows alone.
A case that permits `H`'s change to a value its request wrote permits each copy of that value in the rows a window of the same answer changed on both sides, at that window's rows alone (`r4WindowCopies`).
No such permission names a window's image from before it of a row a seeder or `B` stored and `H` reads as stored, where `H`'s image is `B`'s own value (`r4PreparedWithoutStoredImages`).
A keyed write's stored answer whose error a case permits takes the same change at its decoded error and, by a permission of its `error` member, at its bytes (`r4PermitStoredErrors`).
A stored answer that holds a prepared value below its top level, a broadcast's exclusion title or an architecture sync's `items[0].last_error`, takes a permission of that member too (`r4TablePermission.Member`, `r4PermitStoredAnswerBytes`).
Under a permission of a member, `H`'s string there must be the rule's change of `B`'s, `B`'s answer must hold that string nowhere else, at a member whose name it repeats included, and the rest of the answer, its bytes or a JSON text a string holds, compares token by token under the comparison's bound ids and times, with that one pair of strings taken as one more substitution in the spelling Go's encoder gives by default (`compareR4StoredMember`).
A window's delta also keeps each time its last snapshot read that a search item the window wrote copies into `written_at`:
its issue's `created_at`, its document search row's, or its message's `edited_at`, or `created_at` where the message was never edited (`r4WindowSourceTimes`).
It also keeps the `created_at` of the message that each `message_deliveries` row the window wrote names, which that attempt's delivery frame carries, so a retry's send copies a time its window found before it (`r4WindowSourceTimes`).
A native case and a broadcast case bind the two sides' times of one such source by the clock rule as found before the window, a source named by an id each side drew, as a message is, found on the right under the id the binder pairs with the left's (`r4BoundSource`), and bind the ids each side drew on its own inside a window:
each wake report's `dedupe_key`, which its `Nats-Msg-Id` repeats, and its envelope's ids, paired in their order on one subject, a wake report on `notifications.legion.wake` in its order among the reports there of the same kind and role, session or topic (`identifierNotificationPairKey`), a wake draw already bound to another report's draw a difference naming its member and both values (`r4DrawFault`), and the `envelope_id` of a delivery attempt both windows wrote once (`r4BindWindows`).
A request whose answer carries its own window (`r4NativeSendObserved`) binds its sources the same way, as `listener-reason`'s aged retries do:
each retry's delivery frame carries the `created_at` of its message, which the retry's window found before it (`agedConfig`).
The ids of a direct send's envelope (`contracts.AgentSendEnvelope`) whose `event_id` no delivery row of the window holds, as an attempt the session answered before its send settled holds none, pair the same way, its `event_id`, `source_event_id` and `trace_id` only:
its `dedupe_key` names the message it delivers and binds only through that message's id (`r4BindDraws`).
Every `W`-to-`B` and `W`-to-head comparison of an R4 case asks the compatibility list for the case:
its configuration carries a list case (`r4ComparisonConfig.WToB`), which `r4NativeAssertCompareTriple` and `r4PreparedCompare` name with the case's `r4/` label (`r4WToBForCase`) and `r4CompareWithHead` gives every comparison that names none.
An entry's take-out then removes exactly what the entry permits, so each listener interests read `B` makes for a subject it stored a window's events on leaves `B`'s listener log by WB-1's reads, with WB-10a's project-keyed subject.
A site gives its list case what neither answer shows:
the replay state it made (`r4WToBReplay`, as `broadcast-title`'s `new-recovery` replays and `refusal/structured-exceptions`'s `window:replay` do), the request of a window answer that keeps none (`r4WToBRequest`), and fixture values (`identifierWToBFixture`:
per-answer recipients, the project, the stored events' subjects, `roster`'s listener rows and `Retry-After`).
It names as lone-CR identifier values each value its requests send in an identifier inventory field that holds a lone CR (`r4WToBLoneCR`);
a value the case seeds into storage or the listener is none.
Where answers share one flight, and so one window whose rows go on one of them, the site names on that answer how many answers' effects its window holds (`identifierWToBRequest.WindowAnswers`, as `architecture-failure/shared-flight` does for `sync-a`), and the take-out of a write's interests reads then removes one read per subject of the write's events for each of those answers, and no more.
`W`'s role stack numbers its events apart from the other build's, so a comparison of `W`'s attempt sets first binds each window's `events` rows of one type that name one message or comment, or carry one created item, the left's item as the binder pairs it, in id order where both windows hold as many (`r4BindWindowEvents`).
An R4 window's snapshots read each `artifact_versions` row's render stamp beside it, as a request capture's do, and its answer carries its stack's `/healthz` commit and the commit the harness built it from, so a window row's `doc_update_row` and `near_copy_checks.build_commit` bind as a request capture's do (`captureSchemaRows`, `r4ObserveWindow`).
`historical/anchor-refresh` binds its edit window's rows and notifications to what each reader's database held (`r4PreparedRefreshBindings`).
Each `created_at` of a comment or of its delivery attempt that a `comment.anchor_refreshed` event copies, the resumed attempt's backdated one among them, binds only as the two sides' values of one catalog identity as the window found them, both exact, so a copy one second off its own side's source, or another of its own side's rows' value, fails (`r4PreparedRefreshTimesOf`).
The version row the edit wrote binds its `document_token` on each side to the token of that side's own stored tree, read where the row's `head_version` and `doc_update_row` still stand, and the two trees as the token encodes them must be one once the binder's pairs are put in, a node's marks as a set (`r4PreparedDocumentTokenCheck`).
Before any case reads a historical fixture, its reader folds the fixture's document whole: it notes the document on its compaction queue as it starts, and the fixture waits until `doc_updates` holds one row of it at or below its head and `doc_compaction_owed` no longer names it, by the note plus `compactTail` plus `identifierCompactionGrace` (`r4PreparedFoldWhole`).
So the `B` reader's edit window and `H`'s open on the same stored state however old either fixture's rows are by then, and the edit names the document in `doc_compaction_owed` again on both sides.
Each version the seed wrote then binds its `doc_update_row` to the value its own side's seed stored, read once `B` stopped and held then to the xmin of its head row (`r4PreparedSeedStamps`), and the version the edit wrote binds to the xmin of its own side's head row.
The case also observes each reader's version rows of the document, so the coverage inputs' spec version binds by the catalog identity of the row it is;
each comment whose anchor the edit refreshes binds by the comments row the edit's own transaction updates (`refreshAnchors`), before the window's list marks pair.
An R4 case's request log compares each access line's `db_calls` exactly from `B` to `H`, and from `W` to `B` as any count, since the two releases run different numbers of statements for one request (`r4OutputsRequestLogConfig`).
`target-read/registry` and `target-read/nonleader-interest` compare the read's log text, the listener's lines about their session, named by its id as it stands and as the head shows it (`r4NativeLogSessionLines`);
a native `github/` case compares its passes' diagnostic lines, `permanent-jobs` each pass's under a prefix of its own (`r4NativeProcessPassLogs`).
These cases compare no access line, since no covered producer writes one:
a target read's Dispatch requests, the reads that show a stored text's copies and the requests an unlisted caller answers are compared by their answers and copies alone.
A permission may also name a value inside the JSON text one of an answer's calls carries, a notification's `data.json.payload` or a listener call's `payload.json.payload`, by the call's log, its left index, the text's member and the value's JSON path (`r4EffectCallLocation`), only as a copy of a stored text another permission of the case covers (`EffectCopies`, `r4EffectCopyPermission.Copies`):
on each side the value must equal that side's stored value, and H's value must be what the case's own rule, its kind and slot or its projection, makes of B's, so the text, and the raw bytes that carry it, differ exactly as the stored text does and in no other way (`identifierEffectContext.r4Copies`).
A case takes these permissions from `r4EffectCopiesOf`, given the answer, the stored texts it permits with their rules and the values' JSON paths (`r4AddEffectCopies` for the window copies a case permits):
a notification's text is the event the outbox publishes, whose `$.payload.error` is the event's stored `events.payload.error` (`outbox/publisher.go` `envelope`), as a delivery receipt's is and as `architecture-failure`'s `architecture.sync_failed` carries the text source A's row stores (`r4EventPayloadError`), and it permits each call of the answer that holds the left side's stored value there, once, and fails unless the right side holds as many calls with the value the rule makes of it.
A native case's attempt comparison also takes a delivery receipt's `$.payload.title`, the receipt's stored `events.payload.title` (`r4EventPayloadTitle`), so the title a case permits `H` to write with its lone CRs as LF reaches each notification of the receipt, on its owner's topic and on that topic's project-keyed form alike (`r4NativeAttemptComparison`).
A case whose change composes two rules, as `delivery-title/resolve-error`'s lone-CR session id does (the session id whole as the placeholder words and the title's lone CRs as LF), takes its change at each attempt row and receipt, at each copy in its windows' rows and in each notification that carries one at `$.payload.error` or `$.payload.title`, each exactly its change of `B`'s value (`r4NativeComposedCopies`).
A `cause/` case permits, in each window, every copy of the cause one mode's failed pass stored, as the mode's observed attempt row holds it once the stand-in's prepared body matched it:
the pass's own rows (the attempt's `cause`, a source's or the delivery settings' `last_error`, the `architecture.sync_failed` event's error and its notification's `$.payload.error`) and the images the next window found of them before it;
at each, B's value must be B's stored cause and H's value H's own, which must be B's with its lone CRs written as LF, and any other value fails (`r4PreparedCauseCopies`).
A window a case names a witnessed reconcile pass for on each side (`identifierObservePassWindow`, `identifierComparisonConfig.EffectPasses`) binds every time it prints through that side's own pass by the derivation the observed rows use, whether or not the two sides' values are equal:
a stored diagnostic's window fragments in a row's image after the window (`identifierFragmentBinding`), a runs listing's created window and the merged search's `merged:` window in each member of the call that carries them (`bindPassCall`), and a runs backfill's progress `through` after the window as the row its pass left (`identifierBackfillThroughBinding`), so a time of another pass, or one shifted, fails;
a window the case names no pass for, though a pass's prefix covers its name, binds none of them.
The case also names, on each side, the earlier pass whose writes the window's rows held before it (`EffectPriorPasses`), by table where a pass's write of one table was refused, so its rows still hold an earlier pass's text (a `last-error/` sub-case whose text `W` and `B` cannot store, which leaves `delivery_settings` the calibration pass's);
a diagnostic in a row's image before the window binds through that pass alone, so the window's own pass's time there, or one shifted, fails.
A windowed reconcile pass (`r4PreparedRestartReconcileWindowed`) observes its runs backfills (`r4PreparedBackfillPassScopes`), and its witness is read as soon as its process exits, before another process runs a pass on the database (`r4PreparedForgetReconcile`);
`cause/delivery_reconcile`'s retry cases, `copies/` and `last-error/` name each such window's own pass and the one before it, a sub-case's calibration window and its pass's window each their own, and `sql-failure`'s prior and failing windows each their own.
Held-last-try's window copies of its stored cause and `last_error` take P09's and P10's permission only where B's copy is B's stored text with H's times put in and H's is H's stored text, H's being B's with its lone CRs written as LF (`r4PreparedPassCopies`).
`last-error/` holds the window copies of each pass's stored cause and `last_error` to the same rule, in the pass's own window and in the image the next window found before it (`r4PreparedLastErrorPassCopies`):
a sub-case's cause and `last_error`, a `hub-verdict` step's `last_error`, whose pass's cause is that same text, and `sql-failure`'s failing pass's cause, which the case observes for that.
A native `github/` case's own permission of a stored text, D14's view or D15's and D16's lone CRs as LF, reaches each copy of that text in its windows' rows under the row's real key, in the image after the window and the one before it, on the same terms:
B's copy must be B's stored text with H's times put in, H's must be H's stored text, and H's text must be the rule's of B's (`r4NativePermitWindowCopies`).
Where `B`'s database refuses a failed pass's `last_error` and `H` stores its P10 preparation (`cause/delivery_reconcile/short`'s NUL modes, and `last-error/`'s `split`, `cut-retained-nul`, `cut-retained-invalid-utf8`, `uncut-nul`, `uncut-invalid-utf8`, `repair-expands` and `repair-shrinks`), that pass's window holds `H`'s `delivery_settings` row alone;
the spec's newly storable write takes it out of the window's comparison, with its evidence logged, only where `B` logged the refused write and `H` did not, `H`'s row moved `last_error` alone, from the value stored before the pass to `H`'s stored value, and that value is P10's preparation of the pass's text, so any other one-sided row still fails (`r4PreparedNewlyStoredDiagnostic`, `r4PreparedWithoutNewlyStoredDiagnostics`).
The next sub-case's calibration window writes `delivery_settings` on both sides, so `H`'s row stays in that window, and its image before the window is held as the stored row is:
`B`'s must be the calibration pass's text, which its refused write left, and `H`'s the pass's P10 preparation, each with its own pass's times (`r4PreparedPermitSafetyCopies`).
A message send's listener text is its delivery frame, the `message.created` event of the message with its attempt (`api/message_delivery.go` `finishPendingMessageDelivery`), whose only error member is its message's `deliveries[].error`;
the message the send carries is read with no attempts (`api/messages.go` `loadMessage`, whose `scanMessage` leaves `deliveries` empty), so a listener send copies no stored error and takes no such permission.
A request's window opens once the keyword fill and the Legion facts loop have passed every event committed before it, and ends once each has passed every event the window wrote, on a stack where that worker runs.
The API host runs neither worker, though the database a `cmd/dispatch` build seeded holds both cursors, and no output its cases compare depends on either, so its window opens without that wait (`beginR4WindowOnAPIHost`).
A window on a stack also opens only once the background passes the core's settle waits out have come (`r4AwaitDuePasses`, as `quiesceResult` waits for them):
the search coverage fold has moved every delta row, the search index has drained its queue, no live document's settlement timer may still be armed, no check state mark is due, the keyword spec vector pass has marked every replaced issue version, and every project of the database has its meaning vector partition attached;
the window then takes the hold of the suggestion outcome sweep as a probe's window does, on a database no stack serves too.
It also waits until each delivery attempt something running ends has ended, but those the case holds (`identifierPendingDeliveriesBusy`):
one a sender holds, its claim written within the claim lease, and one a write opened with no claim within the lease, which its worker has yet to claim (`identifierDeliveryOwedSQL`, the lease read as `model.DeliveryClaimLapseInterval`, a minute at `W`, `B` and `H`).
A pending attempt free of a claim past the lease is the delivery sweep's alone, which runs inside the maintenance sweep, so no window waits for it:
`delivery-title/receipt/all-producers` stages such an attempt for its retry to supersede.
Before those passes, outside another window, it waits within `identifierTermStatsBound` (10 minutes) for the fact of each term-statistics refresh an earlier related check of the serving process started (`awaitEarlierTermStats`, `identifierAwaitTermStatsRefresh`), as a request's or a probe's window does first in its readying settle (`quiesceFor`, `identifierQuiesceSteps`):
the check starts that refresh on that process's lifetime when its project has no totals row, so one a seed or an earlier case started could otherwise land inside the window.
Inside another window the wait would hold that window open for checks that are not its own, and that window's own closing settle waits for the refreshes its checks started.
It reads each check by the one rule every path reads (`identifierUnrefreshedChecks`, `identifierRelatedCheckClass`, `identifierChecksOwed`):
a check with no reason, a reason recorded only once the pick answered, or `search_failed` with the pick's terms recorded, started it;
one with `search_failed` and no terms, `timeout` or `cancelled` may have, and fails its own case by name at once; a reason no class names fails by name.
A check's wait ends once its project holds a totals row, or a process serving the database logged that project's refresh failure since the check began, its `created_at` less its `total_ms` (`identifierTermStatsWaiting`, `identifierTermStatsFailedSince`);
a failure line logged before it is an earlier refresh's.
An opening's wait reads the failure lines of every stack serving its database (`termStatsFailures`, `TestIdentifierOpeningWaitReadsEveryServingProcessesFailures`), since a check it reads may be another process's, as `B`'s and `H`'s are on the database they share in mixed-build.
A check whose project's fact does not come within the bound fails the window, naming the check as the cause, and a wait that held logs `term-stats-wait: role=<role> case=<case> label=<label> checks=<checks> waited=<duration> bound=<duration>` (`TestIdentifierAwaitTermStatsRefreshWaitsForItsProjectsTotals`, `TestIdentifierWindowOpeningWaitsOutStartedChecksAndDefersUnclearOnes`).
An earlier case's check whose record does not show whether it started a refresh is deferred instead, unless a check of its project that the same wait reads started one and the wait read that project's fact;
a wait that times out or fails defers it (`TestIdentifierAwaitTermStatsRefreshWaitsForItsProjectsTotals`, `TestIdentifierFailedOpeningWaitKeepsItsDeferredChecks`).
No window waits for it, a window its refresh writes in fails naming it, and so does the last release of the database's hold;
it is logged once, `term-stats-deferred: role=<role> case=<case> label=<label> checks=<checks>`, and a wait reads the unclear checks of each of its polls.
The deferred checks are kept once per database (`identifierDeferredSet`), shared by every stack serving it, so a check the opening waits of `B` and `H` both read is kept and logged once (`TestIdentifierStacksOfOneDatabaseShareTheirDeferredChecks`).
The harness holds the stack's `search-term-stats` lease (`holdIdleDuties`), which keeps the leased pass (`RunSearchTermStatsRefresh`, `api/related_terms.go:421-425` at B ccd91893) from running, since a held lease is a skipped tick (`duty/exclusive.go:283-285`);
the check's own refresh takes no lease (`ensureSearchTermStats`, `:433-449`) and can write despite it.
So each request's, probe's and R4 window that opens outside another reads, as it takes its hold of the suggestion outcome sweep, the `search_term_totals` row, its `refreshed_at` and `xmin`, of each deferred check's project, reads it again as it releases the hold, and fails naming the check as its likely writer where the row was written in between, a rewrite that moves only its `xmin` included;
the check is then settled, so no later window and no release names that row again (`identifierDeferredTermsMark`, `TestIdentifierDeferredRefreshWriteInALaterWindowFailsNamingTheCheck`).
A window inside another reads no mark of its own; the outer window's covers it.
A hold whose mark cannot be read is given back (`TestIdentifierWindowHoldIsReleasedWhereItsMarkFails`).
A mixed-build writer window reads its own mark around its step (`famMiscDeferredWindow`), and a request's writer window reads its mark while its capture holds the sweep and names from it each write in the tail it closes after the capture's release (`identifierWriterTerms`, `recordClosed`).
A wait for a refresh, an opening's, a write's own or an R4 end's, settles the project's deferred checks only once a read has found the project's fact, its totals row or its failure (`settleDeferred`, `TestIdentifierClosingSettleWaitsForARequestsTermStatsRefresh`, `TestIdentifierR4WindowEndWaitsForTheRefreshesItsChecksStarted`, `TestIdentifierWindowOpeningWaitsOutStartedChecksAndDefersUnclearOnes`);
a poll that finds the refresh owed, a timed-out wait and a failed one settle none.
Only the last stack to give back the database's hold of the idle duties, at its stop or at the recovery exercise's copies, first names each deferred check whose project gained a totals row (`releaseIdleDuties`, `identifierDeferredWrites`, `TestIdentifierStacksOfOneDatabaseShareTheirDeferredChecks`, `TestIdentifierWindowOpeningWaitsOutStartedChecksAndDefersUnclearOnes`), and the database keeps no deferred check past it (`TestRecoveryCopyReadsTheDeferredChecksBeforeItGivesBackTheHold`).
A check recorded before the serving process registered (`servingSince`) started its refresh on an earlier process, whose stop lost it, so no window waits for it (`identifierUnrefreshedChecksQuery`, `TestIdentifierTermStatsOwedSinceReadsOnlyChecksTheServingProcessRecorded`):
`r4/outputs/keyed-lost-answer-and-inflight` stops the `W` stack whose issue create recorded such a check, then serves that database from `H`.
Before it takes that hold it waits, as that settle does, for each document compaction the stack's serving process will make within the window's bound plus 10 s, under each compaction's own bound and the wait's outer bound rather than its passes' bound (`identifierAwaitCompactions`), and for none where the window opens inside another;
a wait that held it logs `r4-compaction-wait: role=<role> case=<case> label=<label> lead=<duration> waited=<duration>`.
An R4 window ends only once the check states settler has deleted each mark the window wrote that was due as the window ended, as it waits for each other row a worker carries on (`r4SettleRules`, `r4CheckStateMarkDue`);
a mark a settle leaves due later is compared as it stands.
It ends only once each term-statistics refresh that a related check it wrote started, on a project without a totals row as it read as it opened (`openBefore`), is no longer owed, by that rule, a failure line counting from the window's opening:
the snapshot a poll reads, which the window closes on once nothing is owed, must hold the project's totals row (`settleWaits`, `settleEnd`, `TestIdentifierR4WindowEndWaitsForTheRefreshesItsChecksStarted`);
a poll that finds one owed holds the end to `identifierTermStatsBound` from its start, a poll that finds none keeps `r4WindowSettleBound`, and the end logs `r4-term-stats-wait: role=<role> case=<case> label=<label> projects=<projects> held=<duration>`, the time from its start to its first poll that found no refresh owed, a poll that also waited for every other row.
It ends only once its own coverage delta rows are gone, too, so the counters a fold moves inside it are its own (`identifierCoverageCountsOwn`).
An R4 window ends only once each event it wrote or changed is published or pending (`r4SettleRules`):
an event backing off to a later attempt retries and can land in a later window, and the poll of a window's end is that window's only exit, so the window waits for such an event up to its bound unless its case holds the stack's publication (`r4HeldPublication`).
`TestR4SettleOutboxSQLAndImageCheckGiveEachEventOneVerdict` holds the image check that opens that wait and the SQL the wait polls to one verdict for a published, a pending, a never-tried, a due and a backed-off event.
The core's settle leaves a backed-off event out, so that a case that makes one does not hang the settle, and a retry of it inside a later window is a write that window's snapshot diff reports as unexplained (`quiesceResult`).
An R4 window ends only once the keyword spec vector pass has marked each issue version that a keyword row the window holds replaced (`r4SpecVectorOwes`, `r4SpecVectorSettledSQL`, the condition of the core's settle, `identifierSpecVectorOwedSQL`, with the left predicate of the build of the stack serving the window's database):
the window's delta holds the newest version the keyword fill wrote, and the pass marks the version it replaced, so a mark that lands after the window's closing snapshot would fall outside every window.
A window whose database no stack serves, and which holds a keyword row, fails naming the rule.
`TestR4SettleSpecVectorSQLAndImageCheckGiveEachIssueOneVerdict` holds that image check and that SQL, with `W`'s predicate on tables of `W`'s shape, to one verdict on real tables for a marked, an owed, a one-version, a left-for-sweep issue and a comment, and fails a settled SQL without the mark check and one that reads the delta's row alone; `B`'s predicate cannot read those tables, and `TestIdentifierSpecVectorOwedCountIsEachBuildsOwn` holds the image check to `B`'s and `H`'s predicate on tables of their shape.
An R4 window's delta carries each partition its window created, attached, detached, dropped or gave another bound, by its name, as a table of one row whose images are its root and bound (`identifierPartitionChangesTable`, `r4WindowDelta`), but for the partition of the one project the window created, which the index build loop may attach inside it.
A partition one side changed and the other did not is then a difference of the two sides' deltas by its name, one both changed alike is none, and a window judged on its own fails naming it (`identifierJudgeOwnRows`);
the API host's window, on a database no loop of its own serves, waits for no partition.
An R4 window also reads the call logs of its stack's fronts as a request capture reads them (`readEffectFronts` with its calls, and no table, since the window's rows are its own snapshots'), as it opens and once its rows have settled and the listener's wakes have stood still, so its answer carries every listener, broker, broker introspection, GitHub and blob call and every new notification its stack sent inside it, compared `W`-to-`B` and `B`-to-`H` under the same pairing and bindings as a request capture's (`TestIdentifierR4WindowComparesItsCalls`, `TestIdentifierR4WindowHoldsEveryRowAndReadsItsFrontsAlone`).
Each call is kept whole from the first reading of it, so a window opened inside another leaves the outer window's calls whole.
An ephemeral native stack (`r4NativeStartEphemeralStack`) and a prepared stack (`r4PreparedStart`) each run a broker front of their own, and the ephemeral stack a blob proxy and a GitHub front that logs every call in front of the case's stand-in, or of one that answers 404;
each registers its process at every launch, so the credentials a request presents to it are counted against its database (`TestIdentifierR4WindowJudgesTheTokensTheRigPresents`).
Each GitHub front logs beside each call the process's connection it read the call on, the call's place among that connection's requests and a digest of its method, target and `Authorization` (`githubProxyCall.Connection`), which `github/workflow/all-failures/dropped-connection` prints:
a call Go's transport sends again on a reused connection shows its digest again.
The front of `dropped-connection`'s stacks answers each call with `Connection: close` (`GitHubFrontCloses`), so the process's transport, which sends a request again only on a connection it reused, has no connection on which to send the dropped call again.
The prepared stacks of a case that call one stand-in reach one GitHub front, since Dispatch writes the address it calls into the failure texts it stores, so every side, and a probe stack whose text seeds a prior, writes one address;
the case runs those stacks one at a time, and the front logs each call on the newest of them still running (`r4CaseGitHubFront`).
A native `github/` case's stacks each reach a front of their own before a stand-in of their own, since one stand-in for both sides would run its handlers' counts across both, so each side's compared texts, its windows' rows among them, name its own front as one placeholder, and a text that names another stack's front fails, naming the text and the front (`r4NativeFrontText`).
A front a stack lacks leaves its log out of the window, named not collected rather than read as an empty log:
the API host has none, a prepared stack has no blob store, and a stack without a listener or a GitHub App has no listener or GitHub log.
Before a window opens it waits, as a request capture does, for a listener_ready report due within the window's bound plus 10 s, none where it opens inside another window, and until no Dispatch process holds a broker answer, and a listener_ready report inside the window leaves its effects unexamined.
`listener-reason`'s `postAndWaitErr` windows each hold a send that the product's listener take-over retry may keep trying for 12 s and a wait of at most 25 s for the stored error, and its role windows, `d27-rnk-pref`'s and `d27-rnk-bare`'s, also a second such send and a wait of at most 10 s for the attempt to await its role holder.
So the role windows open with a bound of 60 s and `d27-ms`'s with one of 40 s (`beginR4WindowWithin`, `r4ListenerReasonRoleWindowBound`, `r4ListenerReasonMaybeStoredWindowBound`), and each waits only for a report due within its bound plus 10 s;
a report inside such a window still fails it (`TestIdentifierListenerReasonWindowsWaitOnlyForAReportWithinTheirBound`).
A window's delta carries the keys and the blob secret its stack signs with, and, for a broadcast, the registry reads its request makes at once, by which a comparison whose own configuration names none binds each side's calls, where both sides carry the same.
An ephemeral native stack and a prepared stack run their background work as a role stack does:
the role stacks' settings stop every loop a setting stops (`identifierQuietBackground`), and the stack holds the lease of each idle duty (`identifierIdleDuties`), so a pass whose lease it holds is skipped;
a case that drives a pass itself names that duty (`Background`) and sets its schedule, and the stacks of one database hold the same leases (`TestIdentifierR4StackRunsNoBackgroundPassInAWindow`).
A probe whose fixtures leave rows no pass settles runs on an ephemeral stack of its own for each role and each form, which ends with the probe, as `outputs/held` and `outputs/key-paths` run theirs, so no later case's settle or window meets those rows;
the stack registers the fixture sessions a role stack's start registers (`r4NativeStartProbeStack`).
`outputs/fallback` runs so for its dead-letter and decide copies, which the fallback pass never settles, and `outputs/outbox-holder` for its event, which the outbox retries for ever while the role's holder has no session record.
Its decide event's epoch `created_at` reads to the keyword fill's cursor and the persisted event horizon as a reset of the log, so the case wakes them with the notification an event's insert sends and waits before its window until both carry the log's time (`r4AwaitEventLogReset`), which the window reads again before its opening snapshot.
`outputs/key-paths` keeps its seeder's leases held past the seeder's stop until the next build's stack on that database holds them, since that process's block index ticks at start in a race with the stack's take of the lease and would drain the owed work the seeder's upload left on one side and not the other (`r4OutputsKeepIdleDuties`).
The background `outputs/` cases, `destination`, `fallback`, `held`, `outbox-holder` and `expiry-role`, keep each line their producers write whole and compare every attribute:
its time binds to its side's window, an attribute that names an issue, a comment, an event or the stream sequence of a notice binds to its side's own, and a `held_for` lies within its side's window (`r4OutputsBackgroundConfig`).
They keep each row they read whole (`r4OutputsRows`), and each column binds as a column of a row a window changed binds:
a value the case's ids pair, a string that carries only such values, and a time inside its side's window (`r4OutputsRowsBind`);
a time the case staged, or a worker set past the window, binds by its own rule (`r4OutputsRowTime`).
`destination`, `fallback` and `held` keep their stack's Dispatch metrics whole, each `envoy_dispatch_` series by its name and labels:
a timing of the run, a histogram's buckets and sum or a gauge in seconds, binds as a non-negative number on each side, each bucket within its histogram, and every count, label set and series compares exactly (`r4OutputsMetrics`, `r4OutputsMetricsConfig`).
`destination` compares the answer whose event the outbox refused with its window's request effects, and `fallback` the window of its fallback pass;
`outbox-holder` compares the event the outbox retries, and `expiry-role` the cursor row its notice moved, bound to each side's notice and stream, and the copy expiries its notice wrote none of, each with the envelopes of its event the stream stored, whole (`r4NativeOutputStoredEvents`, `r4OutputsExpiryRead`).
The issue creation that `fallback` and `expiry-role` make to wake the outbox's pass is compared beside the case's other answers, under the case's own ids, rather than with the shared setup answers (`r4NativeCreateIssueForcedAnswer`).
`fallback`'s is the answer of its pass's window, which takes that window's delta (`r4ObserveWindow`):
the creation's own window ends wherever its settle does, while the decide copy is still backing off, so it would hold a count of passes of its own on each side.
`expiry-role`'s is `setup:wake`, whose own window moves the cursor from the sequence it stood at before the notice, which binds to the other side's own (`r4OutputsPriorCursor`), to the notice's.
`fallback`'s wake title shares no word with the case's comments, so its related-item check offers none of them.
An answer's number binds, as its id does, where each side's own window wrote a row whose own `id` holds it, an event's id in `write_recipients.event_ids` (`r4NativeBindNumberID`).
`fallback`'s window ends once its decide copy, which fails each pass and waits 1 s doubled per failed attempt, holds five failed attempts (`r4OutputsDecidePasses`), its sixth pass 16 s away, so every side's window holds the same passes;
the case fails by name unless the copy's row in the window's after image holds exactly five and the side's own log records exactly five decide failures of it (`r4OutputsWindowAttempts`, `r4OutputsDecidePassesLogged`, `TestIdentifierR4OutputsDecidePassesCountEachLine`).
Each step that these cases, the other `outputs/` cases and `refusal/structured-exceptions` set up with a request of their own, other than an issue's creation or a listener registration, is sent in a window of its own and its answer compared whole beside the case's other answers, its ids and times bound to its own side's, and an answer of another status than the case expects fails, naming the step (`r4OutputsSetupSend`, `r4OutputsBindAnswerValues`);
a step whose effects no window can hold, `held`'s and `outbox-holder`'s comments, whose events wait from their commit on, and `structured-exceptions`' caller read, which records a listener answer in `route_roster` for a TTL no window records, is compared alone (`r4OutputsSetupAlone`).
An issue's creation and a listener registration that a shared setup helper sends (`r4NativeCreateIssue`, `r4NativeCreateIssueForced`, `r4NativeRegisterSession`) are compared as each R4 case ends, each side's answer with the other sides' answers of the same identity:
the subtest path with each segment that names a side left out, the stack's role past its side, the step and its ordinal (`r4NativeCompareHelperAnswers`, `r4NativeHelperPairs`).
A `W` stack of the r4 family is named `W-r4` or `W-r4-<probe>`, so that `r4` segment is left out of `W`'s identity and its answers compare `W`-to-`B` as `B`'s compare with `H`'s (`r4NativeHelperStep`, `TestIdentifierR4SetupAnswersPairWAcrossItsStackName`).
`WB-1` holds the answer `held`'s and `outbox-holder`'s comments get on `B` (on the head in production mode) to the recipients the case's own setup gives, built from its inputs and its stored ids, never from that answer (`r4OutputsHeldRecipients`, `r4OutputsHolderRecipients`, `TestIdentifierR4OutputsSetupCommentsHoldBToTheirSetup`):
`held`'s, a person's comment on an issue with no route and no claim, reaches the issue's creator, whom its primary document credits, as a routed session, and its one mention as that session's pending first attempt;
`outbox-holder`'s reaches the role its issue is routed to, pending on the holder the case seeded, which has no session record.
`outbox-holder` gives `WB-1` the role route its setup gave the issue before each answer (`RoleRoutes`, `r4OutputsHolderRoleRoutes`):
its route PATCH, sent before the case seeds the role's claim, keeps the event's copy for the role (`will_keep`), and its comment, sent after, holds the copy pending on the seeded holder (`TestIdentifierR4OutputsHolderRoleRoutesGiveWB1ItsPatterns`).
Every other R4 write answer that reaches `WB-1` gives it the recipients its case's inputs predict (`Predicted`), never `B`'s rows:
the shared setup helpers' issue creation names its `issue.created` event and nobody, unknown on a stack whose Envoy refused connections (`r4NativeIssueCreatedPrediction`, `r4NativeHelperWToB`);
a message or a comment names its own events and the attempts its target, mode and the listener's answer plan, to the session or role `B` resolves (`r4NativeMessageWritePrediction`, `r4NativeCommentWritePrediction`, `r4NativeAttemptWToB`, `r4NativeListenerReasonWToB`, `r4NativeOutageWToB`);
the outputs setup sends name their ask, follower, document, route, comment and status-change events with the person, routed session or kept role each reaches (`r4OutputsAskOpenedPrediction`, `r4OutputsFollowerAddedPrediction`, `r4OutputsDocumentPrediction`);
a broadcast names the copy its answer gives the session that advertises the mode (`r4PreparedBroadcastPredictions`);
and an architecture sync names as many `architecture.synced` or `architecture.sync_failed` events as the case's source, prior and tree make it append (`r4PreparedArchTitleWToB`, `r4PreparedArchFailEvents`).
Each event binds only to a row of its predicted kind the side's own window appended, so a value naming another event, another item or another state fails by name (`TestIdentifierR4WB1PredictionsHoldBToTheCaseInputs`).
`outputs/successor-link` runs each form, `outputs/keyed-lost-answer-and-inflight` its fresh-key steps, and `refusal/not-removable` its fresh removals, on probe stacks of their own as well, so every side starts from an empty database and generates the same issue keys, event ids and `seq`.
`refusal/write-ids` runs its fresh refusals of the step, plan and attestation writes the same way, one request per site and form with the same record id and key on every side, and then repeats each refusal `W` or `B` stored under a key on `H` over the same database, under either `Prefer` (`r4StepInputCase`).
A follower that `W` and `B` keep and `H` refuses then moves no later form's ids, and the clean issue creation under the fresh key, an accepted write, is compared with the same request on `B` (on `W` in production mode), its answer's `key` and `primary_artifact_id` bound as the refusal build binds a created issue's (`fieldRowBindIssueAfterComparison`).
`listener-reason`'s `prclose` window holds exactly one pass of the delivery reconcile, the product's own loop ticking every second (`DISPATCH_TEST_DELIVERY_RECONCILE_INTERVAL=1s`, the same option at `W`, `B` and `H`):
its stack holds the reconcile's lease, so every tick is skipped, until the window gives the lease back;
the pass that takes it queues the stack's take of the lease again from the listener read it makes, so the lease returns to the stack as that pass ends (`r4OnePass`), and the window fails unless the process's own lines record exactly one pass (`r4OnePassIn`, `TestIdentifierOnePassWindowCountsTheProcessesPasses`).
Its idle pull request head is seeded before the window, so on `B` and `H` the check-state settle its insert starts (a `check_states_owed` mark, then a `check.state_changed` event and `check_state_sets` and `check_state_serials` rows) is setup that the window's opening waits out (`r4AwaitDuePasses`).
The pass's own read of that head, which the GitHub stand-in answers 404, stamps its `checked_at` and `attribution_rule` inside the window, and the comparison binds that row as any row:
`checked_at` to each side's window, each time the pass left unchanged as the pass found it.
The times the pass prints from its own clock, its runs backfills' `through`, its merged search's `merged:` window and its runs listings' created windows, bind through the pass each side ran in that window (`identifierObservePassWindow`, `identifierDerivedConfig`).
The pass's record starts as the window opens, while the stack still holds the lease, and ends as the window closes (`identifierPassRecord.closeWindow`):
it holds only the pass lines its process logged in between, so the passes the stack's loop ran as its process booted, before the stack held the lease, are never its own, and it fails, as a gap, unless exactly one pass ran in between (`TestIdentifierWindowPassRecordHoldsOnlyItsWindowsPass`).
Every other pass record is of a process launched for its one pass and counts the passes of that process's whole log.
`ci-refusal/leased`'s windows hold exactly one pass of the CI reconcile the same way:
its stack holds the reconcile's lease, so every tick, one as the loop starts and then one each second (`DISPATCH_TEST_CI_RECONCILE_AT_START`, `DISPATCH_TEST_CI_RECONCILE_INTERVAL=1s`), is skipped, the pass that takes the lease queues the stack's take again from its listing of the runs, and the drive fails unless the process's own lines since before its window opened record exactly one pass (`r4PreparedCIPass`).
The process starts again before the case's first drive, and before `historical-row`'s repeat, whose pass is then the first of its process as `H`'s read on `B`'s database is;
the restart only sets the pass up, so no window holds it, and each window opens once the process's own line shows its loop's first tick skipped (`r4PreparedAwaitCIStart`).
Each pass records its counts under the instance its process registered, which that process's own registration line names, so each comparison binds the two sides' instances drive by drive (`r4PreparedCIBindInstances`).
The `cause/` cases', `architecture-failure/leased-loop`'s, the `copies/` cases' and every `last-error/` case but `hub-verdict`'s stacks also hold their loop's lease (`architecture-import`, `delivery-reconcile`, `ci-reconcile` or `webhook-redelivery`):
the architecture importer and the delivery reconcile tick first at any moment within one interval of their process's start (`duty.RunJittered`), so a process the case is about to stop could otherwise serve the period that its successor's pass at start must run in, and a launched process could tick a second time;
`hub-verdict` relies on its loop ticking every second, so its lease stays free (`r4PreparedStartDeliveryStack`).
Each restart that runs that pass forgets the served period, opens the pass's window and stops the process, gives the lease back only once the process has exited, then starts the next one (`restartForPass`).
Once the pass's attempt and line are in, the stack takes the lease back, and fails by name unless the launched process's own lines record exactly that one pass within the bound (`r4HoldLeaseAfterPass`, `TestR4HoldLeaseAfterPassTakesTheLeaseBackAfterItsOnePass`).
The window then logs a `cause-pass:` line with the process's pid and instance, and fails unless that process registered, and wrote its mode's line, inside the window (`r4PreparedCausePassIn`, `TestPreparedCausePassInHoldsThePassToTheProcessItsWindowLaunched`).
Each start of such a stack's process with a GitHub App waits, as a role stack's start does, for the App's first rate reading, which no lease or setting stops, and a window that reaches the next reading of a process serving its stack, 10 minutes after that process started, fails the case, a process a restart inside the window stopped included (`r4WindowReachesRateReading`).
A native `github/` case's reconcile pass window holds the one pass of a process launched for it (`r4NativeReconcilePass`), which the case names for that window (`identifierObservePassWindow`).
`permanent-jobs` holds its marking pass and the next pass, which lists the marked run and reads none of its jobs, in a window each, the second naming the first as the pass whose writes it found, whose witness is read as its process exits, before the next process runs a pass;
`pr-unfetchable-unchanged` answers the deleted repository's installation before it seeds the rows its pass reads.
Its pass completes the two partial rows at once, up to eight at a time, so that window compares each row's GitHub calls in their order and the rows' groups of calls as a set by the repository and number each names, and pairs the `delivery_changes` rows the completions write by their content, each pair's `seq` bound one to one, since each completion draws its row's `seq` as it commits (`PartialCompletions`, `identifierGroupPartialCompletions`, `pairPartialChanges`).
`refusal/id-ambiguous-deleted-by`'s `W` writer splits its App entry group as `W`'s seeding does:
before a comment batch that could reach its process's next rate reading, and before the compared read, its process stops by its own shutdown and `W` starts again on the same database, NATS and listener, the handover read from both processes' logs (`restartHandedOver`, `identifierProcessHandover`), and each process's App group time is logged against its 10-minute window; no window is lengthened.
Before each side's compared read, a process whose build's own source holds the comment-list warm-up (`packages/envoy/internal/dispatch/api/comment_list_warm.go`, which `B` and `H` hold and `W` does not) is waited on for at most 2 minutes, until it has logged the warm-up's end, `dispatch: warmed comment lists`, and no statement on its database names `text_trees`;
past that bound the wait fails, naming the role and what is still owed, and the window reads both facts again before its opening snapshot (`r4AwaitCommentListWarm`, `TestR4CommentListWarmWaitNamesWhatTheWarmUpOwes`).
The warm-up starts up to 30 s after its process and stores the display tree of each comment of the lists it builds, in a store of its own that can outlast the end line, so the first build at display tree version 10 to read the comments `W` wrote would store their trees inside its window, and a later build would find them stored.
Which builds hold the warm-up is read from each role's verified source tree, never from its name (`r4BuildWarmsCommentLists`, `TestR4BuildWarmsCommentListsReadsItsOwnSource`).
`listener-reason`'s stack with the App restarts its process where one plan, made before any side runs, says, so `W`, `B` and `H` restart before the same step whatever their own times, and each window the case compares runs on every side on a process started before the same step (`r4PlanAppGroup`, `r4ListenerReasonAppSteps`).
The plan counts each process from its launch, budgeted at a minute up to the next step, and adds each step's budget:
a reason's three windows, which no restart splits, at their bounds, each role window at its 60 s, the first with 5 s for the role keys and sessions it needs, and each other window at its bound.
Before a step whose budget would bring its process to the next rate reading, the edge included, the process stops by its own shutdown and starts again on the same database, NATS and listener, between two windows, the handover read from both processes' logs:
the stopped process deregistered before the started one registered, and the next window opens only once the started one has taken every hold the stopped one took, since it takes them in the background once its NATS client connects and a take inside a window fails it (`restartHandedOver`).
No window holds the restart, and each process's App group time is logged beside the plan's budget of it (`App entry group r4/listener-reason ... budget=<duration> window=10m0s`).
The plan restarts each side once, before the ninth reason, and `TestIdentifierR4AppGroupRestartsWhereItsBudgetReachesTheReading` holds it to restart before a step that would reach the reading and before no other, at the same steps whatever a side's own times.
`roster/lifetime` stops its process while the agents read's shared fetch is held at the listener hook:
the case waits until the hook holds the read, stops the process, waits until the stop has ended the held read there, and only then lets later reads through, so each side's outcome, its status and call count, is what a stop makes of a held read and compares exactly;
a read the hook does not hold before the stop, or a stop that does not end it, fails the case's setup by name.
`outputs/context-end-path` reads, on a test-hooked stack of `B` and of `H`, a document whose name holds a lone CR by that name, while the harness holds `artifact_versions` in a transaction of its own, a table that read's handler reads only once every layer has passed it.
Once a statement waits on that hold the case cancels the read, so its context ends while its handler runs, and it compares the line Dispatch writes then (`r4HookPathCase`):
`B`'s names the decoded path in the escaped spelling slog's text handler writes, `H`'s names the words `a path that holds a lone carriage return` in its place (D13), its time binds to its side's window, its `remote` to its side's own connection, and every other attribute is exact.
A read that ends before a statement waits on the hold, or a cancel that writes no such line naming the read's connection, fails the case's setup by name.
`delivery-title/resolve-error` writes one comment as the person on `W`, `B` and `H` before its first window, so every side's stack holds the person graph node a comment's author takes before any window, whatever earlier cases left there.
`target-read/moved-role-send` cuts the listener's NATS connection just after the proxy relays the answers to the role's two claim reads, so that the holder's session read starts on a reconnecting connection.
Which answer a try gets is decided inside the listener, so each side's native probe takes another try on its stack after a miss it names, and its Dispatch drive another on a stack of its own, within `r4NativeMovedRoleCutTries` and `r4NativeMovedRoleDispatchTries` tries.
Each budget is the smallest count n for which the worst miss rate measured for its probe over every side and holder form, to the power n, is below 1e-6.
Each try's proxy record must show the cut just after those two answers, with no other read answered after the first claim read and none in flight (`r4NativeMovedRoleCutMisplaced`), and a failed check names the read that broke it.
The send's own reads, at `W` and `B` alike, are the role's claim from the role bucket stream's leader, read twice, and then the holder's session record from the session bucket stream's leader, the target read;
the route reads nothing before the first.
The check sets aside the reads `r4NativeMovedRoleOffPathReads` names, each with the worker that makes it:
the selection bucket's cutover marker, which the marker gate's reconnect hook reads on each new connection, so a try's cut can find the previous try's reconnect still reading it.
It also sets aside, wherever answered, a read of a stream's state with no body of a stream `r4NativeMovedRoleBackgroundStreamInfos` names (`r4NativeMovedRoleBackgroundRead`):
the role, session, interest or known-session bucket's stream, which each of the listener's watchers reads every 2 seconds, or the notification stream, which its stream keeper reads every 30 seconds and its read of the stream's subjects every 60 seconds;
such a read answered between the claim reads leaves the cut where the case arms it.
One record the check fails is a miss instead, `background-stream-info` (`r4NativeMovedRoleBackgroundStreamInfo`):
the cut just after those two answers with one such read alone in flight.
Such a try takes another try within the budget whatever the listener answered, and no judgment rests on it;
a read of any other stream's state, one with a body, or a second request in flight still fails the check by name.
Before each try after the first, the probe restores the listener's bus and waits until each client the cut closed has logged its disconnect and its reconnect (`envoy nats disconnected`, `envoy nats reconnected`) since a mark taken while every client was connected, then reads the role once, which must answer from the bus, the lapsed or absent holder's 404 or a live holder's 200 (`r4NativeRestoreListenerBus`).
The proxy's restore first waits for a cut that fired to finish closing its connections, so a restore made as soon as the listener answers, as a lapsed holder's 404 is, is never undone by the cut it follows.
The bus writes its clients' lines through Go's default logger (`<date> <time> INFO envoy nats disconnected name=<client> ...`), apart from the listener's own JSON lines, and the wait reads them so.
The wait is bounded by `r4NativeListenerReconnectBound`, a connection's reconnect wait, nats.go's jitter and its connect timeout;
at that bound it fails naming each client with no reconnect, and any other answer to the role read fails at once with its status and text.
Each restore is logged as `r4-listener-reconnect:` with the connections the cut closed, the disconnects logged, the clients back, the time it took and the role read's status.
A try wins where the listener's own answer to the send is the reconnect wait by its whole text, with the holder as the build shows it or as it is (`r4NativeMovedRoleHit`), so a holder that leaked reaches the case's scans and comparisons;
in the Dispatch drive that answer decides, not the error Dispatch stores in its own words.
A try is retried only where its record is that miss or its answer is one of the five misses `r4NativeMovedRoleMiss` names by each build's own text;
any other record or answer fails the case at once, naming the text with the holder's tokens masked.
Each miss is logged as `r4-cut-miss:` with its side, probe, stack, try, class, its text's digest and the proxy's record, and each win as `r4-cut-tries:` with the tries it took.
A miss its text names says nothing against the cut:
its record passed the check, so the cut fell where the case arms it, just after the two claim reads, and the listener's own order of its reads after the cut gave another answer than the reconnect wait, most often the lapsed holder's 404 of a target read answered before its client read the connection as down;
the probe takes another try by design, and only a budget spent with no win fails the case.
Under `IDENTIFIER_REFUSALS_CAPTURE_MEASURE=<n>` (below), each side's native probe makes n tries on its stack and its Dispatch drive n tries, each on a stack of its own, for each holder form before its budgeted tries, and a hit does not end them (`r4NativeMovedRoleMeasure`).
Each measuring try is classed as the hit, `reconnect-wait`, as `background-stream-info` by its record, or as the miss its text names (`r4NativeMovedRoleTryClass`), and a cut that fell elsewhere or an answer that names neither fails the case at once, as it does a budgeted try.
Each is logged as `r4-capture-measure-try:` with its side, form, probe, stack, try, class, status, its text's digest and the proxy's record, and one `r4-capture-measure:` line per side, form and probe gives the tries and the count of each class.
The measuring tries record nothing the case compares, and the probe then makes its budgeted tries as it does without them.
`target-read/reply-role-holder` needs the listener's own answer to Dispatch's kept-role read (`keptRoleHolder`) to be the session read's reconnect wait, and which answer that read gets is decided inside the listener, after the last byte the NATS stand-in relays.
With the bus cut just after the read's claim read is answered, nats.go marks its connection down only once its read loop meets the close, while the claim's answer reaches the role read on another goroutine.
Where the connection is marked down after that answer and before `Refresh` reads its state, the session read waits for the reconnect, the hit;
where `Refresh` reads its state first, a holder nats.go's key alphabet refuses is read as not found with nothing sent, the lapsed holder's 404, unless the read's wait sees the drop before that local refusal comes back and answers the read as lost, and a holder it takes is read on the dropped connection and lost, or is refused at its send where nats.go marks the connection down between that read of its state and the send;
where the connection is marked down before the claim's answer reaches the read, the claim read is lost.
No cut the case places decides that order, so the case captures and replays.
Each side that kept its attempts (`B`, and `H` or `P`) reads the role from its own listener directly, by the path and query of Dispatch's role read, with the cut armed after the read's claim read, until the answer is the reconnect wait, within `r4NativeReplyCaptureTries` reads (`r4NativeRoleRig.capture`).
That budget, 33, is the smallest count at which every read missing has a chance below 1e-6 at the worst miss rate measured for any side and holder form, 0.65.
Before each read, and after the capture, the rig restores its listener's bus as `target-read/moved-role-send`'s probe does before a try, waiting for each client the last cut closed to log its reconnect and then for one role read answered from the bus (`r4NativeRestoreListenerBus`).
The fault proxy then answers that side's Dispatch's second role read of each reply, `keptRoleHolder`'s, with the captured status, headers and body, and only where Dispatch sent exactly the path and query the capture sent;
the first role read and every other request go to the listener, and a second read that names another request fails the case (`r4NativeRoleRig.replayLocked`).
Each capture read is classified by its whole text (`r4NativeRoleCaptureClass`):
the reconnect wait, with the holder as the build shows it or as it is, so a holder that leaked reaches the case's scans;
the lapsed holder's 404, only on a holder the key alphabet refuses;
a lost read's 503, the claim read's, or the session read's on any holder, with the holder only as the build shows it, through `H`'s words for a lone CR and as it is at `B`;
or the session read refused while the connection reconnects, `envoy: the message bus did not answer: read role holder session: bus: NATS is reconnecting`, only on a holder the alphabet takes, since nats.go refuses any other key before its send.
Any other answer, or a read the cut did not follow, fails the case at once, naming the text with the holder's tokens masked.
Each read is logged as `r4-capture-try:` with its side, stack, try, class, its text's digest and the stand-in's record, and each capture as `r4-capture-tries:` with the reads it took and the count of each class.
The captured answer is compared as `role_read`, `B`'s with `H`'s, under `D05` for a lone-CR holder, and the reply to it goes through the Dispatch-side checks and scans a reply always did.
For a lone-CR holder, `H`'s captured answer and every line its listener wrote over the capture go through the listener-answer scan (`r4NativeRoleCaptureLeaks`), whose control is an answer without the lone-CR protection, which must fail it:
`B`'s own capture, since `B`'s `Refresh` writes the holder as it is, or in production mode, which runs no `B`, `H`'s answer with the raw holder put back at its slot.
`IDENTIFIER_REFUSALS_CAPTURE_MEASURE=<n>` has each side that captures make n reads as a capture makes them, for each holder form, before its capture:
each is logged as `r4-capture-measure-try:` with its class, an answer no class names as `unnamed` with its text masked, and one `r4-capture-measure:` line per side and form gives the count of each class.
The measuring reads assert nothing and record nothing, and the case then runs as it does without them.
The wrapper takes the input only beside `IDENTIFIER_REFUSALS_GO_TEST_RUN`, refuses it beside a shard or the union and when it is no positive integer, names it in its NON-PROOF note, and hands it to the test as `IDENTIFIER_REFUSALS_E2E_CAPTURE_MEASURE`.
`TestIdentifierTableGuardNamesEachUnlistedTableThatChanged` holds the guard to a real database, a table a capture reads only for the builders among those it guards;
`TestIdentifierProjectWindowAdmitsOnlyItsOwnPartition` holds the partition a window's own project gets to that one partition, and `TestIdentifierPartitionSettleNamesEachProjectWithoutItsPartition` and `TestIdentifierPartitionSettleRunsTheProductsStepOnce` hold the settle before a window to every project's partition.
`TestIdentifierTableGuardNamesAPartitionedTableByItsRoot` holds the guard to a database that carries every migration:
a display tree a window stores is a row of `text_trees`, compared or guarded under that name whether stored through the root or into its partition, an ordinary table named like a partition keeps its own name, and a partition created, given another bound, detached, attached again or dropped fails naming it and its bound.
`TestIdentifierR4WindowNamesAPartitionedTableByItsRoot` holds an R4 window's delta to the same rule:
a tree `B` stores in its partition is a `text_trees` row an own row's text owns, pairs under WB-19 with the tree `W` stores in its ordinary `text_trees`, and fails naming `text_trees` where the request may not change it, and a partition one side alone creates is a difference by its name.

## Synthetic evidence output format

Public logs and manifests print only synthetic case/field identifiers, statuses, counts, timings, approved compatibility-list version (`w-to-b-compatibility-list-md@v2`), and SHA-256 digests.
Protected lone-CR identifier side tokens never appear in public output or leak summaries.

Every Dispatch process and API-host harness of an enforcement build (`H`, or `P` in production mode) has its whole stderr scanned once it has exited at its stack's stop, a process a relaunch replaced included, for the side tokens of every lone-CR identifier the run sent or seeded; `W` and `B` are unprotected baselines and are not scanned.
Each native listener's output, `W`'s and `B`'s as well, is scanned for the same tokens once the test that started the listener has ended, and the scan logs its counts as `scanned listener-<label> output:` and fails nothing: a listener's output is diagnostic evidence outside the leak scan's scope (`identifierListenerStderrHeld`, `TestIdentifierListenerOutputScanFailsOnlyWhereHeld`).
Each request `sendBuiltWitnessed` sends with a lone CR in its percent-decoded target, raw in its body or as a `\r` escape in a JSON body records its `SideTokens`, and a case records what it seeds another way, a stored row, listener state or a request it sends itself (`identifierSharedRig.protectTokens`).
An ordinary, LF or CRLF request records none: its tokens are its own, and `H` logs that accepted value as it logs any other.
So the scan also reads every line logged after a request's own log slice ends, such as outbox, delivery and settlement work.
The one access line of a lone-CR probe's own seeding write that names the probe's replier as its caller, the reply family's definition writer's ask, is set aside for that probe's tokens on the stack the write ran on, by its method, path and User-Agent and logged before the probe; any other line holding them, and a CR spelling of them in that line, raw or escaped, still fails (`identifierStderrLeaks`, `TestIdentifierStopScanSetsAsideOnlyTheSeedingWritesLine`).
The access line of a request that sent an ordinary spelling of a protected value, such as the legacy family's LF lookup by name, is set aside by that request's User-Agent, a value that names its case and that no other request of the run sends, since Dispatch logs a request id only for a browser timing request; that one line passes only where the tokens stand in that exact spelling, as the line writes it, and any other line, the CR spelling or the tokens beside it still fail (`identifierSeedLine.Spelling`).
The stack's stderr must hold exactly one line that carries that User-Agent, and that line its access line: the stop logs `stop scan of <role>: the spelled set-aside of request <user-agent> finds <n> line(s) carrying its User-Agent, <m> of them access lines`, and fails naming the User-Agent where it finds another count (`identifierSpelledSeedLines`, `TestIdentifierStopScanSetsAsideOneRequestsSpelling`).
The stop scan logs each line a finding is in, and each line it sets aside, by its message, method, route, status, User-Agent and request id, which name no value.
Each run keeps every pair it recorded in `private-protected-tokens.json` beside its record, mode `0600`, and the union scans every file of every shard's evidence directory but the `private-` ones for the pairs of every shard, since a shard's `go-test.log` and record are whole only after its run.

The layered leak scan (`scanIdentifierLeaks`) reads an enforcement build's answer body, its headers and the Dispatch lines its request logged for a case's side tokens, at every layer of raw, percent, JSON and Go-quoted spelling; `B`, the unprotected baseline, keeps only the scan of its warning line (`assertWarningLogCount`).
A case that runs it through `identifierLeakScan` logs `leak-scan <case>: body_bytes=<n> header_values=<n> log_lines=<n> protected_token_pairs=<n> returned_members=<n> findings=<n> lone_cr_scan=<bool> lone_cr_places=<n>` and fails on a finding.
An exact read of a stored legacy value, which the enforcement build answers with that value, names each member of its answer that returns the value by its JSON path and the value (`identifierReturnedMember`), and the successor `Link` a successful `/api/v1` read carries, which writes the read's own path value, by the header's name and its exact value (`identifierSuccessorLink`).
The scan leaves out such a member or header value only where it holds that value exactly; a path that names no member of the answer, a header that holds no such value and a refused answer given any fail, and the value anywhere else in the body, in another header or in a line fails.
Where the request sent a lone CR (`identifierRequestHoldsLoneCR`), `identifierLeakScan` also runs the lone-CR layer (`identifierLoneCRPlaces`) over the same answer and lines, with the same members and header values left out, which is the only scan that sees an `only` form, whose bare CR carries no token.
A request sends one where its target holds it raw once percent-decoded or in a query value that is JSON holding one, as an `actor` query parameter is (`identifierTargetHoldsLoneCR`), and where its body holds it raw, in a string of a JSON body, as `\r` or `\u000d`, or in a multipart part that is no file and is JSON holding one, as an `actor` form field is (`identifierBodyHoldsLoneCR`).
It decodes each body string by its JSON path, each header value and each line at every layer of raw, percent, JSON and Go-quoted spelling, and fails on a CR that no LF follows at any layer, naming the place and the layer, never the value.
It never fires on an LF or a CRLF.
The first unquoting of a line, a header value or a body that is no JSON, such as slog's quoting of an attribute, decodes a literal backslash-r to two characters and a CR escape to the byte, so a CR it yields is a finding, as is one that percent-decoding yields, whatever the request sent.
Every other unquoting reads the two characters a decoding left, a JSON body's decoded strings among them, or text outside any quoted string, and cannot tell a literal backslash-r from an escape: a CR such an unquoting yields from a backslash-r is exempt only as many times in one place as the request itself sent a backslash-r (`identifierSentBackslashRValues`).
`TestIdentifierLoneCRLayerReportsEverySpellingOfALoneCR` feeds it a raw CR byte, `%0D`, `%0d`, `\u000d`, and `\r` in JSON and in Go quoting, whole and embedded, on a line, a header, a body and a JSON member, and wants each reported, and none of LF, CRLF or the request's own backslash-r; it also wants an escaped bare CR beside a bare backslash-r the request sent reported, and a backslash-r written in one place more times than the request sent it.
`TestIdentifierLeakScanFindsALoneCRTheRequestSent` holds a probe that logs a bare CR, and one that logs an escaped bare CR beside a sent bare backslash-r, to failing by its place, and the literal backslash-r forms to passing.
Every request `sendBuiltWitnessed` sends with a lone CR in an identifier and no side token is recorded (`identifierSharedRig.noteLoneCRSend`).
On a route the inventory names, that is a value in one of the route's identifier slots (`identifierRequestLoneCRValues`), so free text is in none; on a route it names none, it is any path segment, query value, JSON string or multipart field other than a file that holds one.
A lone CR with no identifier text beside it, as an `only` form sends, is not recorded.
Once every request and scan of the run is done, `TestIdentifierRefusalsLive` logs `lone-CR sends: <n> sent with no side token: <p> held by a protected token, <s> by a token a layered leak scan looked for, <l> by the lone-CR layer's scan of the enforcement build's answer, <m> held by neither a protected nor a scanned token`, each send counted once, in that order.
It fails each recorded send that no protected pair and no pair a layered leak scan looked for holds, and whose request, by a digest of its method, target and body (`identifierRequestKey`), no enforcement build answered under the lone-CR layer's scan (`identifierNoteLoneCRLayerScan`), naming the family that sent it, its method, stack and case and a digest of its target, never the value (`identifierSharedRig.loneCRSendFindings`).
A pair holds a send where one of its sides is found in the text beside each lone CR the send holds.
The legacy refusal replay's role-name rows, T7, T10, T11 and T13, send `decisions.md` or `plan.md` with a lone CR inside, whose sides are words every build logs, so no token of them is protected: the lone-CR layer's scan of the head's answer to each repeat holds them (`famReplaySend`).
Their seeds run in every run that seeds the upgraded database, the reads and mixed-build shards among them, where that repeat does not run, so `W`'s own repeat of each is scanned where it is sent: `W`'s legacy refusal quotes the name in its `error` (`api/artifacts.go:3030-3032` and `:3122`, `api/artifact_rename.go:154` at `W`), the scan leaves out that member alone, every other place of `W`'s answer and lines must hold no lone CR, and the scan is recorded for the check (`famReplayWEchoPlaces`, `TestFamReplayScansWsRepeatOfATokenlessLoneCRSeed`).
A request whose lone-CR value can carry no protected token and that no lone-CR layer scan holds states why in `UnprotectedLoneCR`, with where its family proves it, and is not recorded.
The broker-own-session leading and trailing forms state that their value is the caller's own session id, which every build logs as the request's caller, and `actRowOwnSessionLoneCR` checks that the value with its CR removed is the session the credential proves.
`TestIdentifierLoneCRSendsNeedAProtectedOrScannedToken` is the check's control: a probe family that sends an unprotected, unscanned lone-CR identifier fails by its name.
`TestIdentifierLeakScanLeavesOutOnlyTheReturnedMembers` holds the returned members to their rule.

Each run writes `manifest.json` holding:

- `mode`, `non_proof_dev_selector`, `base_equals_head_dev_mode`, `w_to_b_compatibility_list`

- `checkout_head`, `head_commit`, `checkout_tree`, `incorporated_main`, `expected_tested_main`, `shard`, `work_dir`, `build_seconds`, `go_test_timeout`, `issuer_sha256`, and `recovery` (`image`, `index_digest`)

- `roles.W`, `roles.B`, `roles.H_or_P`: each with `commit`, `archive_source`, `source_tree` (the git tree of `commit`), `dispatch_sha256`, `listener_sha256`, `cli_sha256`, and `apihost_harness` (`label`, `source_sha256`, `harness_bytes_sha256`, `executable_path`, `executable_sha256`, `go_version_m_revision`)

- `seeding_builds.pre_first_stage_dispatch`: a separately identified fixture seeder with `label`, `commit`, `archive_source`, `source_tree`, `source_sha256`, `harness_bytes_sha256`, `executable_path`, `executable_sha256`, and `go_version_m_revision`

- `seeding_builds.historical_base_dispatch`, `seeding_builds.historical_warning_dispatch`: separate native fixture writers with source/archive/tree, package, executable and `go version -m` identities, plus their native listener and CLI identities.

Each run but the union also writes `run-summary.json` into the evidence directory (`IDENTIFIER_REFUSALS_EVIDENCE_DIR`, or the kept work directory's `evidence/`) once `go test` has ended, before the wrapper's verdict, holding:

- `go_test_run`, `non_proof_dev_selector`, `shard`

- `test_seconds`: the seconds `go test` ran, a run its timeout ended included; with the manifest's `build_seconds` it is the run's wall time, so the next split of the shards rests on a measurement.

- `subtest_seconds`: the seconds of each subtest one or two levels below `TestIdentifierRefusalsLive` that printed its result line: a family or phase, and each of its entries or cases.
  A run its timeout ended prints none, so its `test_seconds` alone is measured.

- `cases_started`: the cases the run started, as the verdict counts them ([Inputs and verdict contract](#inputs-and-verdict-contract))

- `families.G2` to `families.G9`: each coverage closure's `prefixes`, the subtest paths below `TestIdentifierRefusalsLive/` that run its cases, and the cases `started` under them, with those of them that `passed` and that `failed`.
  `G2` is `refusal-build/`; `G3` is `mixed-build/`; `G4` is `keyed/legacy-refusal-replay/`; `G5` is `reads/`; `G6` is `delivery-acceptance-controls/`, `own-session-subscriber-controls/` and `reply-controls/`; `G7` is `r4/target-read/` and `r4/github/`; `G8` is `r4/outputs/`; `G9` is `r4/refusal/not-removable/`.

A case counts as started from its `=== RUN` line, so a run that `go test` ended at its timeout, which prints no result line, still counts the cases it started.
The wrapper prints one line for each family and one with the cases started in all.
It never changes the difference inventory's `summary.json`.

Each leak finding summary prints only `[case=<id> field=<field> surface=<surface> loc=<path> layer=<layer> side=<left|right> sha256=<digest>]`.

## Difference inventory records

Every comparison is recorded where it runs, whether a core entry or a family calls `compareIdentifierAnswers`, `compareR4Observations`, `compareR4WToB`, `compareR4BToH` or `compareR4Triple`, and the case it belongs to is the test whose goroutine called a core helper last.
A comparison on a goroutine no case touched is kept under `unattributed/goroutine-<n>`, never dropped.

Each complete-mode `refusal-build/<id>/<form>` case compares the `W` answer `warning-build` stored for that form (with its paired GET for a `HEAD`) to the `B` answer the case observed (`W`-to-`B`), and, for an ordinary, LF, CRLF or compatibility form, to the `H` answer (`W`-to-`H`), each with both sides' request effects: `H` incorporates `B`'s main, so `W` may differ from either only as the compatibility list and R4 allow.
Outside collect mode either comparison fails the case on any difference, naming each, and so does a form `warning-build` stored no `W` answer for.
In collect mode (`IDENTIFIER_REFUSALS_DIFFERENCE_INVENTORY` set) neither fails the case: the `W`-to-`B` differences are recorded here, the `W`-to-`H` comparison is kept with every other comparison in the [private answers](#private-answers) and its differences counted in its case's record, a form `warning-build` stored no `W` answer for is recorded as not compared (`w-answer-not-observed`), and the union of the collect census fails on each of them ([Shards and the union](#shards-and-the-union)).
A declared ID path (the builder's, plus the paths its B-to-H binding declared) binds `W`'s value to the other side's only where each side's database stores the value in the path's source column, a declared timestamp takes a side's value as expected only where its binding set it or that side's database stores it, and a value the reads cannot verify stays a difference.
The builder's binder runs on `W`'s stack and the other side's, `W` on the left, under a soft handle, and for `W`-to-`H` its `AfterWToHComparison` runs in its place where it has one.
A value of a row that every case of a stack rewrites, such as the person's `user_agent_pin` or the `delivery_settings` singleton, binds only as the builder's exchange hook read that row on each side's own stack right after that side's own request (the paired GET's, for a `HEAD`): a read when the comparison runs would find a later case's write.
So does each token the person's token list answers, with its `last_used_at` (`actRowTokenRowsHook`): Dispatch stamps a token's use as it authenticates a request, at most once a minute, so a later request with the person's token can move it after the answer.
The compatibility list's entries for the case apply to both comparisons, since `H` incorporates `B`'s main: the comparison asks the registry, `identifierWToBList` (`identifier_refusals_wtob_list_test.go`, label `w-to-b-compatibility-list-md@v2`), which runs every entry's builder in the list's order on the case's request, both answers and their request effects (`identifierWToBRulesFor`).
`W`-to-`H` also applies the case's R4 permissions, and `W`-to-`B` applies no R4 permission.
An entry permits only the route and state its text names, and each of its clauses that does not hold is a difference naming it.
The entries read the request as the side sent it (`sentRequest`: its key, whether its one `Prefer` line is exactly `return=representation; include="dispatch-recipients"`, its credential), the session that credential proves and its key's origin: refusal-build sends each form once on each build, so a keyed form's key is fresh (`identifierRefusalBuildWToBRequest`).
The scope rule applies to each difference on its own.
In `W`-to-`B` an entry permits `B`'s recorded value as the entry states it, lone CR included.
In `W`-to-`H`, and in `W`-to-`P`, which production mode runs as `compareWToH`, no entry permits a difference whose value holds one of the request's lone-CR identifier values: a value of an identifier inventory field of its route, decoded from the path, query or body, that holds a CR no LF follows (`identifierRequestLoneCRValues`).
Free text is no identifier, and every other difference of the case keeps its entry.
A `B`-to-`H` comparison takes no entry, path rule, take-out or listed member.
A read of a count route `WB-9a` names (`me/asks/by-session`, `me/asks/waiting-count`, `projects/{key}/asks/waiting-count`) that the side answered 200 binds to the asks and snoozes stored in that side's database through the Inbox's filters: its fixture is the side's own Inbox listing, read right after the answer as the same person, counted by the rules the count routes share with the Inbox (`identifierInboxCountsFixture`).
Each effect snapshot reads each row's `xmin` in the row's own statement and keeps it apart from the row (`identifierSnapshotTable.XMin`), by which `WB-11b` holds each row change it permits to the transaction of the accepted write, or of the outbox that publishes its events.
The same case compares the `B` answer to an ordinary, LF, CRLF or compatibility form with the `H` answer (`B`-to-`H`, `identifierRefusalBuildBToH`), each with its own request's effects, under the case's R4 permissions and no compatibility rule, and any difference fails the case in every mode.
Its binder is the builder's, run on `B`'s stack and `H`'s, `B` on the left, after which each side's own `write_recipients` rows and fixture tokens bind as they do for `W`-to-`B`; a value nothing binds stays a difference.
`H`'s refusal of a control or answered-by form, which `B` accepts, is held whole to the refusal its field's template writes (`identifierExpectedHeadRefusal`): its status, its body byte for byte, and every header it carries, with no other.
`Content-Length` must be the length of that body and `Date` an HTTP-date within the request's window; every other header must have exactly its derived values: the JSON type, `Vary` on `Accept-Encoding` then on `Dispatch-Trees`, `nosniff`, and on `/api/v2` the service-desc `Link`.
Where the request presents a personal token that the stack it is sent to resolves, the refusal also carries that token's `expires_at` as `Dispatch-Token-Expires`, which the limited-token gate sets before any layer behind it answers: the value is read from that stack's own row of the token the request's `Authorization` presents, as the gate writes it (`identifierGateTokenExpiry`), and every other refusal carries none.
On `/api/v1` the refusal carries the version's `Deprecation` and the `Link` of the successor its route declares, read as data from the route files and row files of the tree the harness runs (`identifierParseV1Routes`), which fails naming the file on a declaration shape it does not know.
That `Link` follows the spec's rule (`identifierV1RefusalLink`): `GET /api/v2`'s for a route that names no successor, the route's unfilled link naming its successor where a path or query value the fill would use holds a lone CR, and otherwise the declared successor filled from the request's own path and query values.
The five routes `identifierRefusedBeforeHandler` names (the issue and project document `edits` and `versions` routes by slug, and `POST /api/v1/artifacts/{id}/blocks/{block_id}/keep`) take the unfilled link too: each successor needs a value only the route's handler resolves, after the refusal has answered.
On each of them, where `B` refuses the form `H` refuses, `B`'s `Link` must be `H`'s, and where `B` accepts it, the case logs the success `Link` `B` carries.
Any other successor whose fill needs a value the request does not carry has no derived `Link`, and its refusal fails on its `Link`, naming why.
`keyed`'s pre-claim refusals on `H` (`fresh-key`, `warning-key-finished`, `recovery-bearing` and the SDK refused run's guard) and `mixed-build`'s refusal on `H`, a shadowed form's included, are held whole the same way.
`keyed`'s refused run on the database `W` seeded (`r05-patch-api-v1-issues-key-labels/refused-run`, under the held key and under a key that holds nothing) compares `H`'s answer with `W`'s under `WB-54` alone (`famKeyedRefusedRunWToH`): `H`'s gate names the expiry of the personal token the request presents there, `W`'s kept headers hold no such header to copy over it, and `H`'s value must be exactly that token's `expires_at`.
`mixed-build` compares no `W` answer: `W` cannot boot on the database `H` migrated, which `B` serves beside `H`, and each case says so as its reason.
It compares `B`'s answer to each control form there, captured with its request effects, with `B`'s answer to the same form on a copy of that database that `B` alone migrates (`compareWithOwn`, mode `b-on-h-database`, `B-own` on the left).
The copy is a file copy on the same server (`create database … template … strategy file_copy`, `famMiscReference`), taken once `W` has stopped and before `H` first boots on the database, in each of the family's phases: the upgraded database once `W`'s seeding stops, the session-group and external-link entries' database once the one `W` that seeds them stops, and, for the test-hook entries and for each GitHub App entry, the new empty database that `H`, or for a GitHub App entry `B`, then migrates.
So the copy holds `W`'s rows with the same ids, a request built for the shared database means the same on the copy, and since `H` adds no migration to `B`'s, the two databases then differ only by what `H` and the processes beside it wrote.
Like every test database the copy runs with JIT off, and it is dropped with force when the test that took it ends.
The copy is refused, naming the stack, once a stack of a build other than `W` has served the database or while a `W` stack still runs there (`famMiscReferenceRefusal`), and a copy Postgres refuses with SQLSTATE 55006, a session still connected to the database, fails naming each such session by its pid, `application_name`, state and `backend_start` (`famMiscReferenceFailure`).
Each phase stops the processes it started before the next starts its own, so at most three of the family's Dispatch processes, a phase's `H`, `B` and `B-own`, run beside the harness's, and the copy starts none.
On every database `B` shares with `H` over NATS, `B`'s process holds the events outbox's publisher hold, `dispatch-outbox`, while the family sends to `B` there.
The hold's one holder publishes every event of the database to its own NATS, and each stack has a NATS of its own, so only then does `B`'s capture read the notifications of `B`'s own writes on `B`'s stream, as `B-own`'s does on the copy.
On the session-group and external-link entries' database and on each GitHub App entry's, `B` starts first and migrates it, and `H` starts only once `B`'s process holds the hold: its own log records its take of the hold under the instance the database's live row names, within 30 s (`famMiscAwaitOutboxHold`).
On the upgraded database, where `H` booted first and its process holds the hold, `H`'s process stops by its own shutdown, which releases the hold to `B`'s standby, and starts again on the same database only once `B`'s holds it (`famMiscHandOutboxTo`, `identifierRoleStack.relaunch`); the hold goes back to `H` once the family stops `B`.
Each capture of a request sent to `B` on such a database, the comparison's and the no-control cases' alike, first requires that `B`'s process still holds the hold, and fails by name otherwise (`famMiscRequireOutboxHold`, `TestMixedBuildBSharedCaptureNeedsItsOwnOutboxHold`).
The test-hook entries' stacks run without NATS, publish nothing, and take no such check.
Where `W` seeds the request, `B-own` is sent that request too; otherwise `B-own` builds its own with the seq `B`'s was built with, once `B`'s answer and effects are captured.
`H`'s request is built in a project of its own for its seq (`fieldRowOwnProject`), so the rows `H`'s builder writes on the database it shares with `B` never land in the project `B`'s builder seeds there.
Each builder call on `B` and `B-own` runs once every process serving its database has settled, between two reads of the database's transaction snapshot (`famMiscMixed.buildIn`); on the session-group and external-link entries' database the window is that of `W`'s build of the entry, which the file copy keeps with its rows' `xmin`s (`famMiscMixedGroupPair`).
Each of the two `B` requests' captures keeps its before snapshot, and before the answers are compared the rows of each side that `B`'s request can depend on are held to the other side's (`famMiscPriorState`); this is the check that the copy matched.
The harness holds the block-index reconciliation's lease idle on every database (`holdIdleDuties`), so the debts each database owes stand as the passes before the hold left them: what `W`'s seeding owed on the upgraded database and on its copy, some hundreds of documents owed their windows in a shard that runs every `W` seeder, and on the shared database the rows `H`'s schema queues for `B`'s writes.
So the family's set-up, before its first case, runs `B`'s block-index passes on the upgraded database and on `B-own`'s copy as `B`'s set-up writes (`famMiscRunMixedBuild`), and before the settle that readies each of the two `B` stacks for its request, `B`'s process runs block-index passes on that stack's database one at a time, which then drain only what the case's own steps owe (`famMiscMixed.blockIndexPasses`, `oneBlockIndexPass`): for each pass, every other process serving the database, `H`'s beside `B` on the shared one, is stopped (`SIGSTOP`), only where no request the harness sent it on its clients is in flight (`famMiscRequestsInFlight`, `identifierRoleStack.countRequests`), and only at rest: a process stopped with a database session inside a statement or a transaction would hold its locks, such as the coverage counts' transaction lock `B`'s fold takes (`countsLock`, `embedqueue/counts.go:111` at `B`), through the pass's closing wait, so while a session of its, found in `pg_stat_activity` by the local ports of its sockets (`famMiscRestingRefusal`, `famMiscProcessPorts`), is not idle, it is continued and stopped again, within 30 s (`famMiscRestBound`), and its sessions at rest are counted on a `block-index-pass: at rest` line; it is checked stopped before the lease is given back and once it is taken again (`famMiscHeldOut`), continued (`SIGCONT`) right after that take and checked running again, as `H`'s next step checks it before it starts (`famMiscRunningAgain`), each stop and continue logged with its time on a `block-index-pass:` line; a transaction holding `refs_grammar_owed`, which every tick reads, keeps the pass holding the lease until the one-pass driver (`r4OnePass`) has queued the take of the lease again behind it, and the pass's transactions join the writer log as `B`'s `block-index pass` of the entry, or of the set-up.
The passes go on until the block index owes nothing a pass can pay there, as its tick counts its backlog (`docs/block_index.go:456-467` at `B` `ccd91893`): no document owed a block index, no row of `block_grammar_owed` or `refs_grammar_owed`, no comment, message or ask owed its blocks' index, and no owner owed its windows as the window arm lists them (`refs/blocks.go:1516-1527` and `refs/item_blocks.go:1750-1763` at `B`), each count in `famMiscBlockIndexOwed`, less the documents the arm lists and cannot window: one holding no version with markdown, for which `windowDocument` answers with no write (`docs/block_index.go:716-721` at `B`), so no pass settles it; those are named by id on a `block-index-pass: left owed by B's window arm` line.
Their number is at most the bound the debt before them gives (`famMiscBlockIndexDebt.passes`): a pass per batch each arm reads (20 documents, `blockIndexDocumentBatch`, `docs/block_index.go:38` at `B`; 200 owed items, texts and item blocks, `blockIndexItemBatch`, `:39`; 200 window owners, `blockIndexWindowBatch`, `:40`, of which the documents, those the arm cannot window among them, take at most 20 and the comments, messages and asks the rest, so at least 180, `windowOwners`, `:499-521`), one more since the document and window arms read after cursors their process keeps from pass to pass, and one for the windows a pass's own index owes; a debt left after that fails the case naming it, and the settled count is logged on a `block-index-pass: settled` line.
Without the passes an owed row lands in one prior state and is named, a windows debt is named and bound at the window arm's batches, and a document the arm cannot window is left out of the debt and named (`TestFamMiscBlockIndexPassLeavesNoOwedRowToThePriorStates`); a process left running beside a pass is named as not held out, so a pass it could have taken fails the case, and one left stopped is named before its next step (`TestFamMiscHeldOutNamesAProcessNotStopped`); a process with a session holding the coverage counts' lock in a transaction is named not at rest with its backend, state and statement (`TestFamMiscRestingRefusalNamesASessionInATransaction`); and a stop attempted while a request is in flight is refused by name (`TestFamMiscStopRefusesARequestInFlight`).
The display tree fill (`texttreefill.Run`, lease `text-tree-fill`, `texttreefill.go:70-71` at `B` ccd91893) is background work aligned to the hour on no identifier path: a pass serves one aligned hour, ticks first as its process starts (`:386-389`), and runs where its database's `duty_passes` holds no pass of that hour (the constants `readPeriod` and `recordPass`, `duty/exclusive.go:172-180`, with their docs at `:100-103` and `:167-171`), a record a copy carries from its source, so a process that starts in a later hour than its source's fills its copy alone.
A comparison's sides must not depend on the clock, so every database this family creates (the test-hook pair's, the session-group pair's, each App entry's and the no-control `W`'s, and each copy, `B-own`'s of the upgraded database among them) holds the fill from before any process launches there, its `W` stacks' included, and the upgraded database holds it in every run, whichever families the run holds, from after the harness's `W` seeding and before `H-upgraded` launches (`holdUpgradedFill`, `TestIdentifierUpgradedDatabaseHoldsTheFillInEveryRun`): each stack takes the fill's lease on its database's duty holder before its process launches (`identifierSharedRig.holdFillOn`, `holdFillBeforeLaunch`, `launchHoldingFill`), and the idle-duty release of the database's last stack gives it back (`releaseIdleDuties`).
So every family's cases on the upgraded database run with the fill held, and no verdict there depends on the hour an `H` or `B` process started.
The seeding is left to fill: its passes, the first as its first process starts, at any hour, run before every copy, `B-own`'s and the legacy family's, is taken, and each copy carries what they stored with their record, which the legacy family's copy needs.
`H-upgraded`'s start and each `B` started on the upgraded database (`ensureBaseOn`) fail naming the stack where its fill is not held, in every run.
Each `B`, `H` and `B-own` stack's start fails naming the stack where its fill is not held or its processes logged a pass of it (`famMiscFillRefusal`), and every stack's stop on a database that holds the fill, in every family, fails naming the stack where its processes, relaunched ones included, logged a pass (`identifierFillPassRefusal`, `TestFamMiscStartRefusesAFillNotHeldOrRun`), as does structured-member's own `H` process on the upgraded database at its stop; a launch takes the hold before its process starts, so a fill tick at the start is skipped, and a hold taken after the start would let it run (`TestIdentifierStackHoldsTheFillFromBeforeItsLaunch`).
R4 and the recovery exercise hold no fill and keep their own checks of it ([The display tree fill](#the-display-tree-fill)).
The rows held on each side (`famMiscSelectPriorRows`) are:

- its seed: each row whose `xmin` committed inside the transactions the builder there ran until it returned;

- each row the background work of one of the case's own steps committed in that step's closed window after the step returned, held as a continuation of that step whether or not the route reads its table (`famMiscContinuationOf`, `famMiscCaseSteps`); an earlier case's continuation rows are compared in that case, and in a later case they are prior state, classed by their writer, never held again as continuations;

- each `agent_tokens` or `agent_read_tokens` row whose token a request of the builder there carried, held as that builder's token use, whether or not the builder's request stamped it (`famMiscTokenUse`);

- each row its own request's effects changed or deleted;

- the rows the route's code reads, by the read census (`famMiscReadCensus`, below).
  Where a statement sets key columns equal to a parameter or to another table's column, it holds the rows each of whose key columns holds a value the request carries, or a value of a row already held, repeated until a round holds no new row.
  The values a request carries are each segment of its path, each query value, each scalar of its body, each value of every header it is sent with, the token its `Authorization` presents and each cookie's value (each also as its SHA-256 the way a row's JSON writes a `bytea`), and the person, session and projects its credential acts for (`famMiscCredentialValues`).
  A statement that also sets columns to constants holds only the rows that hold those constants, and one that sets columns to constants alone holds exactly those rows.
  An `INSERT ... ON CONFLICT` with no target holds each row that matches the inserted values on any unique index the database's catalog names at the check (`famMiscConflictPlan`): an index on a column left to a fresh default (an identity, a sequence, a random UUID, the clock) or to NULL meets no row, and one on an expression, or on a value of unknown kind, holds the whole table.
  Every other read holds its whole table, as does one the census could not rebuild and classify.

No row of the serving processes' own registration tables is held: `server_processes`, `server_process_keyword_spec_vectors`, `server_process_excerpts_owed_by_document`, `server_process_mergeable_barriers`, `server_process_rank_lock_order` and `server_process_version_forms` (`famMiscServingProcessTables`, each cited from its migration).
The list is every table whose first create in the migrations names it `server_process…`, each cited at that create, and the recovery start allows each one's rows (`TestFamMiscServingProcessTablesAreTheRegistryTables`).
The database `B` shares with `H` always holds `H`'s registration and `B-own`'s copy never does, so each answer that reads them is compared, and a difference `H`'s live process makes in `B`'s answer fails the comparison by name.
No other table leaves the check on that ground.
A keyed read whose parameter the code computes from something outside those values can hold fewer rows than it reads; the answer comparison still compares exactly, so a difference that follows from such a row fails the case there.
A route the census does not hold, such as a test-hook route its walk never reaches, has every table either capture read held whole.
`access.Resolve`'s read of `VisibleProjectsSQL` (`access/access.go:605`), which nearly every route makes, holds no row: each side evaluates the statement with its own `$1` to `$4`, as `Resolve` reads them from the actor its credential resolves to, against its own prior state (`famMiscReadViewer`: the prior rows of `projects`, `people`, `project_access` and `access_group_members` fill temporary tables of those names in one rolled-back transaction), and the two viewers are compared in place of the rows.
`Restricted`, `AnyPrivate` and the held list compare exactly (`famMiscViewerFlagDiffs`), and of the projects each viewer sees, each key that either side's values carry at their fixpoint must be seen on both sides or on neither (`famMiscViewerSeesDiffs`); a difference is named `VisibleProjectsSQL` with the flag or `sees=` and the key.
If the projects that only one database holds still change `B`'s answer, the answer comparison fails, and that failure is a finding to investigate.
`access.PersonClause`'s statement (`access/access.go:244`), which passes a person, by login, to a viewer, holds no row where both sides resolve a viewer: each side evaluates the clause bound as `B` binds it (`access.VisibilityArgument` of the viewer `Resolve` answers from its read of `VisibleProjectsSQL`, `famMiscRequestViewer`) against its own prior state, in the same kind of rolled-back transaction (`famMiscReadPersonClause`, `famMiscPriorTx`), for every value either side's closure carries at its fixpoint, and each login it passes on one side and not the other is a difference named `PersonClause` with `passes=` and the login (`famMiscPersonClauseDiffs`); a side that cannot answer is a difference named by its error.
A route whose sides resolve no viewer keeps the statement's sites, which hold its rows.
The held rows pair where they agree once every timestamp is masked and every generated id is bound (`famMiscPriorStateDiffs`):

- a UUID binds through the fixture tokens refusal-build's `B`-to-`H` comparison binds and the UUIDs paired rows hold;

- the hash of the secret each side's request presented binds to the other side's (`famMiscBindPresentedSecrets`), and the hash of each personal token the two builders' stacks minted at their start binds to the other stack's of the same name (`famMiscBindStackSecrets`, `newAgentToken` at `api/agent_tokens.go:585`), since each stack mints secrets of its own and `B`'s builder sends its seeds with them;

- an integer of a table's own identity column (a sequence or identity default, read from the catalog) is masked until a pair binds it, and an integer a column holds as another table's identity (by a foreign key, or one of `famMiscEventIDHolders`, each cited from its migration, the graph, priority and workflow tables' `source_event` among them) is written as its binding, and as itself where none binds it, so an unbound holder stays a difference; a holder never binds, and an id `BindPair` refuses as not one to one leaves both rows unpaired;

- a transaction id, each database's own counter, is masked: a column of type `xid` or `xid8` (read from the catalog, the `question_*_revisions.xid` columns among them) and `artifact_versions.doc_update_row`, the writing transaction's `xmin` as text (`famMiscTransactionIDColumns`);

- a measured duration, a clock reading of the writing process, is masked: `near_copy_checks.read_ms` (`famMiscMeasuredColumns`);

- a `doc_updates.update` is read as the document its artifact's updates build through its version, each element by its name, attributes and children and each text by its runs and their marks (`famMiscDocUpdateImages`): the Yjs bytes carry the writer's random client id, so two writers' bytes of one document differ, and its block ids bind as UUIDs;

- an agent token's `prefix` is read as the slice of the token its `token_hash` names (`famMiscTokenPrefixImage`), so it pairs where the hash binds;

- an `ask.opened` event's `payload.opened_event_id` is read as the row's own id where it is that row's id (`famMiscOpenedEventImage`): `B`'s broker writes the event's own id there (`events/broker.go:326` at `B` `ccd91893`) and each database numbers its events, so the event pairs, and its id binds, through its integer identity, and the rows whose `source_event` names it pair through the holders; an `ask.opened` event's `opened_event_id` naming another event stays as it is;

- in any other event, `payload.opened_event_id` holds the id of the ask's `ask.opened` event (`api/events.go:85`, `:657` at `B` `ccd91893`) and binds only through that event's own pair; an event a held row names, by a holder column such as `source_event` or by this member, is held as `named by <table>.<column>` (`famMiscHoldNamedEvents`), so it pairs through its own row and is compared by value like any held row;

- the `at` of an ask's resolution in a `graph_tuples` resolution value (`ResolutionValue`, `asks/settle.go:532` at `B` `ccd91893`, whose `At` `docs/ask_row.go:153` mints) is read as a time its writer minted where the row's `xmin` committed in a recorded writer window of its side and the `at` lies inside that window's time (`famMiscResolutionAtImage`): that member alone is replaced by the writer's name and every other byte of the value is compared; an `at` outside the window, or a time in another member, stays as it is;

- each side's one `backlink_counts.storage`, its database's storage identity (`keptCountStorage`, `refs/kept_counts.go:73` at `B` `ccd91893`, which `store.StorageIdentity` hashes over each counted relation's oid and file node), binds to the other side's once (`famMiscBindKeptCountStorage`); a side holding two values binds none;

- the person's `people` row is read as the recorded sign-ins wrote it (`famMiscSignInImage`): where its `xmin` committed no earlier than the latest sign-in window recorded on its side (each stack's start-up, `famMiscWriterLog.started`), its `refresh_token`, a secret each sign-in mints, is read as one a recorded sign-in minted, and its `signin_epoch` as one per recorded sign-in where it equals their number; every other column, and an epoch of another number, is compared as it stands, and the row classes by the sign-in that wrote it last;

- `request_keys.response` is read through as the effect comparison reads it (`famMiscStoredAnswer`): its JSON value, and its bytes as their string tokens, decoded, with every other byte kept exactly;

- `search_coverage_issues.inputs` is read by its parts (`famMiscCoverageInputs`, `identifierParseCoverageInputs`, `20261124011834_search_coverage_counts.up.sql:200-205` and `:262-263` at `B` `ccd91893`): the issue's `created_at` in epoch seconds as a moment, its embeddings row's and its spec version's `xmin` each as a transaction id, and its embeddings row's id, its spec version's id, its embedding's content hash and its title as they stand; a value of another shape is kept whole;

- an `issue_facts_computed.computed_build` is written as the Legion facts passes of the one process whose own log records passes inside the family's recorded window holding the row's `computed_at`, that process's `/healthz` commit being the build (`famMiscBindFactsBuild`, `identifierFactsPassBuild`); with no such window or process it stays as it is, named in the log.

Once nothing more pairs, each unpaired held row whose key maps through the binder (each id in it its counterpart, every other token itself) to a row the other side holds no hold of holds that row, as `mapped from <side>'s unpaired row`, and the rows pair again until no new row is held (`famMiscPriorStateDiffs`): a row a background pass wrote inside a builder window on one side and outside it on the other is compared with its counterpart; a key holding an unbound id maps to none.

A case with a held row on one side that pairs with none, or a side whose capture read no prior rows, records it: its first 50 differing rows, findings first, each by its table, the SHA-256 of its key, its side, its class with the writer it names, its `xmin` and why it was held (`seed`, `request`, `read <file:line>`, `named by <table>.<column>` or `mapped from <side>'s unpaired row`).
Each row takes its class by who wrote it, from its `xmin` and the transaction windows the family records on each database (`famMiscWriterLog`): each stack's start-up (its sign-in, token mints, seed project and listener sessions) and each project the family creates there, as the set-up of the build that ran it, and each case's `B` and `H` builder calls, block-index passes and requests (`famMiscPriorStateClass`, `famMiscPriorRecord`).
A step's window closes only once the background work it started has committed (`famMiscWriterLog.awaitContinuations`), so the rows that work writes are the step's.
The wait reads the one list of background work a request's closing settle reads (`quiesceResult`), each kind within its own bound, cited at `B` `ccd91893`: the closing settle covers a request's own background work, inside the request's window, and the step's window covers the work of the step, so a kind added to the list is waited for by both.
Among the kinds:

- the outbox's publish record of each event, which sets `published_at` and writes its `delivered_to` tuples (`outbox/publisher.go:972`, `:1058-1079`): no event unpublished and due, within the settle's 20 s;

- each term-statistics refresh a related-item check of the write started, which only the write's own window shows (`identifierStepWork`, `stepWork`, `api/related_terms.go:434-451`): its project holds a `search_term_totals` row, or the serving process logged that project's refresh failure (`:441`) since the write began, within `SearchTermStatsInterval`, 10 minutes (`:47`, `identifierTermStatsBound`), the one bound of every wait for a refresh; a read that finds one owed holds the settle to that bound from its start (`identifierStepWork.poll`).
  A request's closing settle that owes one runs past the 120 s that bound the close's reads (`closingSettle`, `identifierClosingReadBound`), and logs its whole time as `waited=` on its `closing-settle:` line, as a step's `continuation-wait:` line does.
  A refresh starts where the project held no totals row as the write began (`identifierReadTermTotals`, read as a request's window opens, after its before snapshot (`openCapture`), and as a step begins), one the write created among them, and a `related_checks` row of that project, committed by the write's own transactions, records a reason that reaches the refresh's start (`api/related_terms.go:722-730`), or `search_failed` with the terms its pick answered, which only the keyword stage's failure after the pick records (`api/suggestions.go:594-596`, `:663`); `blank_text`, `project_unresolved` and `too_many_blocks` return before it, `already_exists`, a create of an issue Dispatch already holds, records its check as not run with no pick (`relatedCheckNotRun`, `api/suggestions.go:153-162`, from `api/issue_create.go:957-961`), a check recording `search_failed` with no terms, `timeout` or `cancelled`, which can come before or after it, fails the write by name, and so does a reason no class names (`identifierRelatedCheckStarts`, `identifierRelatedCheckClass`, `identifierTermStatsOwed`, `TestFamMiscTermStatsOwedFollowsTheCheckReasons`, `TestIdentifierClosingSettleWaitsForARequestsTermStatsRefresh`).
  Before a request's or a probe's window opens, outside another window, its readying settle first waits for the fact of each refresh an earlier check started, and defers each check whose record does not show it, as an R4 window does (`awaitEarlierTermStats`); it waits first because each later step of that settle, the reaper's and the kept-role sweep's waits among them, reads what comes due within its lead from its own reading, which a long wait after them would leave behind (`identifierQuiesceSteps`, `TestIdentifierQuiesceWaitsForEarlierRefreshesBeforeItsLeads`); a request's closing settle holds past its own 20 s while a read finds its refresh owed (`TestIdentifierClosingSettleWaitsForARequestsTermStatsRefresh`);

- the coverage fold of the coverage deltas (`embedqueue/counts.go:117-121`): no `search_coverage_deltas` row left, within one fold period, its jitter and one fold's timeout, 21 s (`:43-45`, `identifierCoverageFoldBound`);

- the decisions step's node backfill (`docs/decision_step.go:644`): while processes of two or more builds serve the database, no row the step owes a node (`graphcensus.AsksOwed`, `identifierNodeBackfillOwed`), read once every other kind holds and, after a backfill it waited for, every kind read once more (`identifierBackfillReadAgain`, `TestIdentifierSettleReadsEveryKindAgainAfterABackfill`), within two of its ticks and 15 s for the second tick's backfill to commit (`identifierNodeBackfillBound`).
  A backfill that commits after a request returns lands in that request's delta, and a backfilled row that differs fails the case by name (`TestIdentifierClosingSettleWaitsForTheNodeBackfill`);

- the live-edit settlement (`docs/service.go:71-73`, `docs/settlement.go:212`): no document marked pending in the last 5 s and no statement of the settlement's running, within the quiesce's 20 s.

A request's captured effects stay those of its own window; only its writer window closes later.
Outside another window, a builder's or set-up step's writer window first waits for the refresh each earlier related check may have started (`awaitEarlierTermStats`), as a window's readying settle does, since such a refresh committing inside it would be classed as its write, and a deferred check's refresh that writes inside it fails the case naming the check (`famMiscWriterLog.wrote`, `famMiscDeferredWindow`, `TestFamMiscDeferredWindowWaitsMarksAndNames`).
A request's writer window waits through its capture's readying settle, and its mark is read while the capture still holds the sweep (`identifierWriterTerms`:
in the capture for `B`'s and `B-own`'s requests, after the before snapshot in `famMiscSendSettled` for `H`'s):
the capture's release names such a write in the capture's own window and settles it, and `recordClosed` names, from that mark, each one from the release to the window's close, so no deferred write in the window goes unnamed.
`TestFamMiscWriterLogWaitsAndNamesThroughTheCapturesMark` holds `recordClosed`'s naming from a mark read under a hold, and the release's naming of the write inside it;
the two reads under a capture's hold and `recordClosed`'s failure where no mark was read run only inside a live request (`sendBuiltWitnessed`, `famMiscSendSettled`), so no unit reaches them and they are checked by review.
A builder's seed is the transactions it ran until it returned;
rows its background work commits inside the closed window are classed as that builder's writes but are not seed, and they compare under the existing class and derived-count rules (`search_coverage_counts` under the derived-count rule).
Such a row is held as a continuation of its step in its own case, whether or not the route reads its table, and is never seed:
a continuation row on a table no route reads that differs beyond the derived count fails the case by name, and so does one on a table no derived rule names that differs at all (`TestFamMiscBuilderContinuationRowsCompareUnderTheClassRules`).
An earlier case's continuation row that differs fails by name in that case, and a later case on the same databases neither holds it nor names that step;
a window recorded whole, with no transactions of its own apart, holds no continuation;
a set-up step's background rows, which no case names, are prior state classed by their writer, never held as continuations (`TestFamMiscContinuationsAreHeldInTheirOwnCaseOnly`).
A row a seed holds whose `xmin` committed in a step's closed window after the step returned fails the case by name as a continuation of that step counted as seed, whichever step it is, `B`'s, `H`'s or `W`'s, as `unclassed` whatever its writer's class, named by its own writer and class and then the finding, and listed once where it also pairs with none (`famMiscContinuationSeeds`, `TestFamMiscContinuationRowCountedAsSeedFailsByName`).
Each wait is logged on a `continuation-wait:` line with each kind of work it waited for and how long, and each `doc_updates` row its own window wrote on a `continuation-doc-update:` line with its image;
one whose document was never pending while the wait read fails the step by name (`famMiscUnsettledDocUpdates`).

A builder's request stamps its personal token's use as Dispatch authenticates it: `recordUse` sets `last_used_at = now()` where `revoked_at is null and expires_at > now() and (last_used_at is null or last_used_at < now() - interval '1 minute')` (`agentTokenUse`, `api/agent_tokens.go:59-63`, run at `:550-557` at `B` `ccd91893`).
`now()` is the start of that statement's transaction on the database's clock, taken while Dispatch handles the request, so it lies between the harness's send and answer times of that request (`identifierRecordPresentation`, which records the send time and, for the harness's own sender, the time the answer was read whole).
Those two times are on the test host's clock, so each builder's token reads, as it begins and as it returns, read `clock_timestamp()` between two readings of the harness's clock, and the request's span on the database's clock is its send and answer times moved by the skew those reads bound, a microsecond wider each way for a `timestamptz`'s resolution (`famMiscReadTokens`).
So the two builders, which run at different times, may stamp the same token's row on one side and not the other.
Only the row's value as the builder returned is read, so each builder's stamps are judged request by request against the latest stamp some history recordUse allows leaves (`famMiscJudgeTokenUse`, `famMiscTokenStampFinding`):

- a request whose send is surely past the latest stamp plus the interval and the identity cache's 5 s stamps, and its stamp lies in its span: a lookup that found the use not due, at most the interval after it, keeps the token for up to those 5 s, and a request the kept token serves makes no lookup and no stamp (`famMiscTokenUnstamped`, `identity.IdentityCacheTTL`);

- a request whose answer is not past the latest stamp plus the interval stamps nothing;

- a request whose span holds the latest stamp plus the interval, or lies within those 5 s past it, may do either, and each outcome is followed;

- the row's value as the builder returned must be one such a history leaves, the last use as it began where the builder stamped nothing, and its other columns are as they were.

So a chain of stamps each past the one before plus the interval passes, whatever earlier requests were sent within it.
A builder sends its requests one at a time, so two requests carrying one token whose spans overlap leave the order of their uses unknown and fail the case by name.
A row that breaks the rule fails the case by name as `unclassed`, with its own writer and class, the builder, why, and the database clock's measured skew (`famMiscTokenFindings`): a stamp not past the last use plus the interval, no stamp though a request was sent surely past it, a stamp outside every request's span, a second stamp within the interval of the one before, no second stamp though a request was sent surely past the first plus the interval, and a change of another column (`TestFamMiscTokenUseFollowsRecordUse`, which checks each on the finding and on the prior state, at the interval's 1 µs edge and at a span's edge the skew widens).
Where both builders keep the rule, each side holds the token rows its builder's requests carried, so a stamp one side's builder made and the other's did not leaves both rows held, and they pair under the masks every row compares under.

The classes are:

- `b-seeds`: its `xmin` committed in a window of `B`'s, a set-up step or the builder or the request of any case, named, so it is a difference of `B`'s own two builds;

- `h-writes`: its `xmin` committed in a window of `H`'s, a set-up step, a builder or a request; and a `VisibleProjectsSQL` `sees=` difference whose key is that of a `B-shared` `projects` row this rule places, a project `H`'s side wrote;

- `w-seeds`: its `xmin` committed before the first process after `W`'s seeding served the shared database, `H`'s, or `B`'s where `B` started first (`identifierRoleStack.startXact`), a row `W`'s seeding wrote and the copy holds too; a `B-own` row of `W`'s whose `B-shared` row of the same table and key is `h-writes` is `h-writes`, the copy's state of a row `H`'s side changed;

- `unclassed`: a row in no recorded window, named with its table and `xmin`; each such row is also logged on a `prior-state no-writer row:` line naming the recorded windows it committed between, the last that ended before its `xmin` and the first that began after (`famMiscBetweenWriters`), so its writer can be found, with its image for a `doc_updates` row.
  A row of a table a continuation writes is named as a continuation that landed after its window closed, with its work and the step whose window last began before its transaction (`famMiscLateContinuation`); without the wait such a row stays `unclassed` and fails by that name, and inside the window the wait closes it is the step's (`TestFamMiscLateContinuationNamesItsStepAndWriter`).

Two rows a background pass derives from rows `H` wrote are `h-writes`, named by that rule (`famMiscDeriveCounts`), counted from the full prior snapshot:

- a `search_coverage_counts` class both sides hold, of any kind the counts fold keeps (`countsGroups`, `embedqueue/counts.go:175-190` at `B` `ccd91893`), derived from that kind's own state rows by its group's predicate (`famMiscCountKinds`), never from `B`'s counts:

  - `issue`: `search_coverage_issues` rows with `has_text`, by `model`, `matched` and `dead` (`issueClasses`, `counts.go:160-161`; `issueKind`, `coverage.go:41`);

  - `document_block`, `comment_block`, `message_block` and `ask_part`: `embeddings` rows of the kind whose `text_snapshot` has a character that is not white space, `matched` where `embedding` is not null and `embedded_hash` is `content_hash`, then of `model`, by `dead` too (`windowClasses`, `counts.go:148-156`; `windowKindArray`, `coverage.go:143`; `windowCoverageKinds`, `coverage.go:94`; `windowItems`, `coverage.go:135-137`; `somethingToEmbed`, `queue.go:687-693`).
    PostgreSQL's `[:space:]` is the six ASCII spaces under every locale and classes other characters by the database's locale (`pg_wc_isspace`): none under `C`, `White_Space` under the builtin provider, `iswspace` under libc, and under ICU `u_isspace`, which also counts the controls U+001C-U+001F (`IS_THAT_CONTROL_SPACE`, icu4c `common/uchar.cpp`).
    So a row whose text holds no character but ASCII spaces and characters some locale classes as space has a class the harness cannot know (`famMiscTextClass`), and fails by name where it can move a count: a row `H` wrote on `B-shared`, or its bound `B-own` counterpart; such a row alike on both sides and written by neither builder moves none and passes;

  - `component`, `document_version`, `result` and `handoff`: every row of `components`, `artifact_versions`, `check_results` and `handoffs`, in one class (`notIndexedKinds`, `coverage.go:780-789`; `counts.go:180-188`).

  Each `B` request's capture reads every such state table beside `search_coverage_counts` (`famMiscCountStateTables`).
  The state rows of every kind bind wherever both prior states read its table, whether or not a count of it differs (`famMiscBindStateRows`), through the case's prior-state binder and the one row value and image the prior-state check pairs rows by (`famMiscRowValue`, `famMiscPriorImage`, `famMiscPriorBind`), without joining the row comparison: a row `B` wrote on its side binds where its key, its ids written through the binder, is a key the other side holds; else rows `B` wrote bind by image, only as whole groups of one image, of equal size on both sides; else a `B-own` row binds to the one `B-shared` row `H` wrote that differs from it in nothing but the columns its kind's predicate reads (an `H` re-class), where each is the other's only such row.
  Those columns are every column the predicate reads but the state row's key, which stays its identity: `has_text`, `matched`, `model` and `dead` for `issue`; `text_snapshot`, `embedding`, `embedded_hash`, `content_hash`, `model` and `dead` for a window kind, whose key is (`kind`, `id`); none for a not-indexed kind (`famMiscCountKinds`).
  The class is then derived where `B-shared`'s `items` less `B-own`'s equals the sum, over each state row in an `H` window on `B-shared`, of one where that row is of the count's class less one where its bound `B-own` counterpart is (`famMiscStateBinding.expected`), so a state row `H` moved between classes counts on both.
  A held `B-written` state row an `H` re-class bound, and its `B-shared` counterpart, are `h-writes`, named "an H re-class of a B-written <table> row".
  Each of these fails the case by name, held for the count's state rows (`count state` in `differing_rows_by_hold`): a count whose state table either side did not read, a count of a kind the harness does not encode, a `B`-written state row that binds to no row of the other side, a group or a re-class that is not one to one, a re-class whose ids the binder refuses, and a state row `B-own` holds that no `B` window wrote and `B-shared` lacks (`TestFamMiscIssueCountsDeriveFromTheIssuesHWrote`, `TestFamMiscCountsDeriveFromEachKindsStateRows`, `TestFamMiscCountsDeriveForEveryKind`).
  The harness records the source lines of each predicate it encodes at `ccd91893`, and at the start of the mixed-build family it reads them again in `B`'s source at the read census's commit (`git show`), failing by name where any no longer reads as recorded, or where a kind's re-class column is in none of its recorded lines (`famMiscCountSourceDrift`, `famMiscRequireCountSources`);

- a `B-shared` `backlink_counts` row of an ask that is a `B-shared` `asks` row in an `H` window, with `count` 0 and no `keys` or `deltas`.

A row `B`'s block-index pass wrote on `B-shared` over a row `H` wrote is `h-writes`, named "B's block-index pass over a row H wrote" (`famMiscPassOverH`, `famMiscDerivePassRows`): a row of `document_block_versions`, `comment_block_state`, `message_block_state` or `ask_block_state`, or an `embeddings` window of a document's, comment's, message's or ask's blocks, whose `xmin` is in `B`'s `block-index pass` window there and whose owner, the `artifacts`, `comments`, `messages` or `asks` row its owner id names, is a `B-shared` row in an `H` window; a window names its owner in its id, `<owner key>#<suffix>`, the owner key a document's artifact id or an item's `<kind>/<uuid>` (`writeWindows`, `refs/blocks.go:1336-1337`, `ItemKind.WindowOwnerKey`, `refs/item_blocks.go:135-137` at B ccd91893); a row whose owner `B` wrote, or that has no owner row, keeps its class (`TestMixedBuildPriorStateClassesBlockIndexPassRows`).
The count-state binding holds such a window as `H`'s write too, so the count it moves derives from it and it needs no `B-own` row to bind to (`famMiscBindStateRows`, `TestFamMiscCountsDeriveFromBsPassWindowsOverHsItems`).

A `B-own` `b-seeds` row of an entry's `B` builder whose `B-shared` row of the same table and key is in an `H` window of that entry, `H` having written that row first so that `B`'s builder there left it as it stood, is `h-writes` as the copy of a row `H` wrote first, where the two differ only in columns holding, on `B-shared`, the id of a row whose `xmin` is in an `H` window, a value `H`'s write generated (such as a `source_event` naming `H`'s event); any other differing column keeps it a finding (`famMiscPriorStateDiffs`).
On a table keyed only by its own sequence, which each database draws for itself, such as `graph_tuples.seq`, the `B-shared` row is the one that meets those conditions with the sequence masked, one to one: a row two `B-shared` rows match, or whose one match another `B-own` row matches too, is named ambiguous and stays a finding, and every other unpaired row of such a table names the other side's nearest unpaired rows by their own sequence and the columns that still differ, so a finding there shows both sides' sequences (`TestMixedBuildPriorStatePairsFirstWritesBySequence`).

A side no capture read is `unread`.
The record's class is the first of `unread`, `unclassed`, `b-seeds`, `w-seeds` and `h-writes` its rows hold.
An `h-writes` row is left out of the comparison of rows and named in a log line; every other class, and an unread side, is a finding (`famMiscPriorFinding`) that fails the case by name, in a collect run too.
Either way the case's two answers are compared (`famMiscCompareCase`): no prior-state row keeps them from it, so every `mixed-build` case is recorded compared.
The two answers, rows, probes and calls compare exactly under the binders refusal-build's `B`-to-`H` comparison runs, with no compatibility rule and no R4 permission (`famMiscBOnHDatabase`), and any difference fails the case by name: no rule yet traces an answer difference to an `h-writes` row.
Two binders are the family's own.
The issue a request's path names at the `{key}` slot after `issues` binds to the other side's where the two differ and each is an issues row of its own side's database (`famMiscBindPathIssueKeys`): a builder that creates its issue on the stack it builds on draws its key from its project's `next_number`, and `H`'s request is built first on the database `B` shares with `H`.
The personal token each side's request presented, the row whose `token_hash` is the SHA-256 of that side's own bearer, binds to the other side's (`famMiscBindPresentedTokens`): each stack that started on a database minted a token of each fixture name there, so the fixture tokens' binding binds none.
The read census is `packages/envoy/cmd/dispatch/testdata/identifier-refusals/mixed-build-reads.json`: the tested main's commit, every SQL statement site its routes reach, each with its table, its `file:line` in that tree and its rule (`keyed` with its key columns and any constants, `matched` with its constants, `conflict` with each inserted column's value, `whole`, or `whole-unclassified`), by route, the sites its handler, the functions its declaration gives the route layers to call (`routeColumnRoots`) and the route layers reach, and, by statement position, how the census read its tables (`statements`): by a rebuild, by the field, parameter, part, completion or unparsed rule below (the last with how many texts it took, `unparsed_texts`, and the parser's error on the first, `unparsed`), by the walk rule (a walk start the closure cannot reach reads `graph_tuples` whole), or by the classifier alone, with the tables its sites name and the texts each rule read; a field, parameter or part one of whose texts the census cannot read is no closed set, and its texts are under `unread`, its rule not named (`TestTheRecordNamesTheRuleThatRead`).
The family fails by name before its first case where the census does not parse, names a site it does not list, a rule it does not know or a rule with fields it does not take, holds no site at `access.Resolve`'s read (`famMiscResolvePos`) or at `access.PersonClause`'s statement (`famMiscPersonClausePos`), or was taken at a commit other than the run's tested main (`famMiscLoadReadCensus`).
A statement's constant is read from the statement as the census rebuilds it, so a changed predicate changes the rows it holds.
`packages/envoy/cmd/identifier-read-census` writes it, a command of its own beside the harness whose tests run in CI: it loads the module's internal packages and the Dispatch command (`cmd/dispatch`) from source, with the build tags the harness builds each server with (`-tags testhooks`, `serverTags`) and for linux, the platform CI runs the harness on, whatever platform the census runs on (`serverLoad`, `TestTheCensusLoadsTheServersFiles`), walks from each route's handler, from each function its declaration gives the route layers to call and from the route layers every handler runs in (static calls, functions referenced as values, each function a call through a value or an interface can run, below, and the functions a module string global's initializer calls where the handler reads that global, or a global that initializer reads, through any number of them, whose text a statement sent from that global runs, `initCallees`, `TestAGlobalsInitializerRunsWhatItsGlobalsRun`), renders each SQL string from its source and parses it with Postgres's parser.
A route's declaration gives the route layers functions to call beside its handler, a keyed write's replay, reread and refusal among them, in its own columns (a `routeRow`'s `Replay`) and in an entry of a table keyed by its name (`keyedReplays`, `keyedRereads`), so `POST /api/v1/broadcasts` and `POST /api/v2/broadcasts` hold the reads `replayBroadcast` makes for a repeat under a committed key; each function the declaration names, through a call, a generic helper's instance or a variable, and each one a store inside it puts there, through a pointer, an interface or a helper that returns what a field or a map holds, is a root of its routes alone, and so is each one a function its other columns reach stores into the same field, and the census fails naming a column or entry whose function it cannot name and an entry keyed by a route it does not hold (`routeColumnRoots`, `flows.attribute`, `TestARouteHoldsWhatItsDeclarationsColumnsName`, `TestAFunctionTheLayersCallIsHeldWhereverItIsStored`).
A call that names no function runs each function the value it calls can be (`flows`): each one the loaded program stores into the field, element type, global or local variable it loads the value from, `cmd/dispatch`'s writers among them, so every write route's answer runs `outbox.SelectWriteDestinations`, which `cmd/dispatch` stores in `Deps.ResolveWriteDestinations`, a store through a pointer parameter writing each address the program's calls pass for it and one through a free variable each address its closures bind (`placed`); each one a `sync/atomic` `Pointer` or `Value` or a `sync.Map` holds, which its `Load`, `Swap`, `LoadOrStore`, `LoadAndDelete` or `Range` gives back as its stores on the same field, placed so too, gave it (`heldMethod`); each one a context's `Value` returns as `context.WithValue` stored it under each type its key can have (`contextKeys`); each element of the map or the channel a range over a map or a select's receive gives, a select's send among the channel's writers, and each key of a map of its type the program writes for a key a range over a map gives; for a field of a third-party package's type, or an element of a list a function of that package that is no method can fill, as one it returns or is handed (`fillers`), each function the program hands that package's own state too (below); each one a call it is the result of returns, and, of a call of another module's function, each function the call hands it, as `sync.OnceValue`'s is, so `GET /api/v1/issues/{key}/references` runs the statements `refs.linksOutQuery` builds, while one the standard library returns runs that library's own code, as a context's cancel function and an iterator do (`inStandardLibrary`), and one a third-party package returns runs that package's own code and each function any value the program hands the package can carry, by a call, of a function the package returns too where that function returns a value of the called value's type, or an invoke of its interface, a receiver among them, or by a store into a field of the package's type (`handed`, `handOn`, `inside`): a function, boxed in an interface or not; the methods of a module type's value an interface holds or a type parameter's constraint names, and what that value holds; for any other value of an interface with methods, the method of each module type that implements it, and each function a value of another module's function type that implements it, such as `http.HandlerFunc`, can be; for any other empty interface value, what the conversion, parameter, free variable, call or field that gives it gives, an interface's method whose value a function of a third-party package gave giving what that function's call carries and what the program hands that interface's methods; for a pointer to a variable that holds a function or an interface value, what that variable holds; for a list the program builds from a local array, a variadic call's among them, and hands on directly or through parameters, each value it stores into that list, where the list goes nowhere but to loads of its elements, `len`, `cap`, another module's code and module functions that use it so, which write nothing into it, and nothing for a nil list, a variadic call's with no argument in the list among them (`ownElements`, `onlyRead`), so a query's arguments run no function the program puts into another `[]any`; and, for any other slice, array, map, channel, struct or pointer to one, each function the program writes into a field, an element or a key of its type, a pointer to an interface variable among them, the exported fields alone of a type of another module (`typed`), whatever function the call itself hands it; a call of a third-party package's code runs what its receiver and arguments carry so, as the hooks the program stores into an exported field of the value whose method it calls, so `POST /api/v1/artifacts/{id}/versions` reads `doc_retired_clients` through the room load `srv.Apply` runs, and, where it calls a function that is no method, what the program hands the package's own state, an argument of such a call or a store into a field of its global (`globalFuncs`), and nothing the program hands another value of the package; each one a caller in the walk passes for a parameter, or a closure binds for a free variable, a declaration's own stores left to its routes, and, for a closure a store writes, each function its bindings can be; and, for a parameter or a free variable a store writes or an interface holds, a free variable that holds an interface, and for a method's receiver, each value the program passes for it at each call that names its function, each invoke of a method it implements (the receiver being each value of its function type the program converts to an interface) and, for a function it also uses as a value, each call through a value of its signature, or that its closures bind (`arguments`), and, for a parameter of a function of the argument's type the program hands the standard library, directly or through a parameter or a variable, each element of each slice, array, map or channel that call, or the call that gave the iterator it is handed to, is handed, and each key of each map among them, as a sort's comparison takes them, an iterator's yield excepted, which the library passes itself (`isYield`), and, for a parameter of a function the program hands a call of a third-party package's code, what that call's receiver and other arguments carry and, for a function that is no method, what the program hands the package's own state (`passed`) (`TestACallThroughAFieldRunsWhatTheProgramStoresThere`, `TestACallThroughAnAtomicPointerRunsWhatItsStoreGives`, `TestAFunctionAnotherModuleGivesIsFollowedOrFailsByName`, `TestARouteEntersEveryHandlerItReachesAndReadsTheMuxItServes`).
An interface call runs the method of each module type, or instance of a generic one, that implements the interface, whoever declares it, among the types of the packages the Dispatch command imports, as no other package's code runs in the server (`serverPackages`, `TestAnInvokeRunsOnlyTheServersTypes`), so the walk enters another route's handler as any function it reaches, as `GET /api/v2/projects/{key}/architecture` runs the handler of `GET /api/v1/projects/{key}/architecture`, and that handler's reads are this route's too, an over-read where the route only names it (`walkRoute`, `flows.successors`, `TestARouteEntersEveryHandlerItReachesAndReadsTheMuxItServes`).
A call through a shadow's `Definition` in asof's shadow table writes the statement the store binds at a cut, which the census writes itself for each route that reads at a cut (`shadowSites`, below), so the walk leaves those functions to that rule (`isShadowDefinition`, `TestAShadowsDefinitionIsTheCutRules`).
The census fails naming each call whose value it cannot trace: any interface another module's code gives, any function another module's function gives that is neither the standard library's nor a third-party package's, a parameter the standard library passes from no slice, array, map or channel the call hands it, a field of a standard-library type that no code of the program writes, which only that library's code fills, a value handed to a third-party package that it cannot follow (a pointer it cannot place, a pointer to a pointer to an interface variable, whose variable it cannot name, a value of a kind it does not read, such as a conversion between type parameters in a generic function's body), a context's key whose type it cannot read, and a store it cannot place into a slot of its type, a `sync/atomic` or `sync.Map` value or a context's key; and, where it does not hold the server's whole program (`cmd/dispatch` and every package it imports), each whose field, element type or global no code of the program writes; in that whole program such a slot, one no other module's code fills, is nil, as a hook only a test sets is, and runs nothing; a value it meets again while it resolves it is resolved again until what it can be stops growing (`flows.resolve`, `flows.err`).
The tables it names are those the migrations leave, read in file order from the files a `pgmigrate` baseline covers and not from the baseline, which builds the same tables for an empty database and, read in file order, would put back the columns of its cut over the files after it, the census failing naming a covered file the migrations do not hold (`schemaOf`, `TestABaselineStandsForTheFilesItCovers`), and the migration runner's own, `schema_migrations`, whose columns it reads from the store's create statement, so every statement that reads that table holds it as any table, a post's history read at a cut among them (asof's `postHistoryBegan`) (`censusSchema`, `TestEveryReadOfTheMigrationRunnersTableIsHeld`).
The census fails naming a migration that does not parse, since one it skipped would leave an older view, function or trigger in place of the one it replaces; it reads each statement of a `DO` block as a statement of the migration's own, and one the block writes at run time (`EXECUTE`) as the format string it runs writes it, and fails naming the file where that is no format string, where it names a relation, column, function or trigger by an argument of the format, and where a statement the migration runs calls a function whose body changes the schema or is one the census cannot read (`doBlock`, `changer`, `TestTheMigrationsAreReadWholeOrFailByName`).
A view the migrations create, plain or materialized, is read by the definition the last `CREATE [OR REPLACE] VIEW` leaves, under the name a rename gives it, until a `DROP VIEW` or a `DROP ... CASCADE` of a relation it reads; a rename of a relation it reads is followed in its definition, since Postgres binds the definition to the relation itself, and the census fails naming a view that also defines a common table expression of the renamed relation's name (`renameRelation`).
A statement's read of a view is a read of its definition's query, walked apart from the statement's own common table expressions, so it holds each table that query reads as the query reads it, through each view and each function the query reads too (below), a materialized view holding its own rows whole beside them, since they are a snapshot of their own; and a view named as a word of a text that does not parse, mentioned in an unread part or completed at run time holds each such table whole (`named`), as a read of `graph_edges` holds the tables each arm of its union reads, `graph_tuples` and the block and ref tables among them, and the tables the functions its arms call read, and one of `merge_window_current_file_lists` holds `pull_request_window_files` and `merge_window_base_force_pushes` (`TestAViewReadHoldsTheTablesItsDefinitionReads`).
A function the migrations leave in `public`, created, replaced, renamed and dropped, is read by its body: a `BEGIN ATOMIC` or `RETURN` body from its own parse, which follows a rename of a relation it reads as a view's definition does, a `LANGUAGE sql` body by parsing its string, and a `plpgsql` body by PL/pgSQL's parser (pg_query's), each statement, expression and assignment it runs, the last two binding their names each time the function runs, so they read the relations of those names the migrations leave, and a temporary table the body creates being its own (`createFunction`, `plpgsqlBody`).
A call of one, in a text that parses, as a word a parenthesis follows in one that does not, or through a view, holds whole each table its body reads, through each function it calls, each view it reads and each write it makes, to any depth, as `access.SessionClause`'s call of `session_clause_visible` holds `session_projects`, `route_roster_session_projects` and `projects`; a text that calls one is a statement though it holds no verb and clause, as an access clause a statement is handed is (`looksSQL`).
A write of a table, an `INSERT`, an `UPDATE`, a `DELETE`, a `MERGE`, a `TRUNCATE` or a `COPY FROM` (a `CopyFrom` call, pgx's or the store's, whose table the census reads from the call's `pgx.Identifier` literal, failing naming one it cannot read and a `CopyFrom` method value, a `CopyFrom` that passes its own table on sending nothing of its own), fires each trigger on the table whose events hold the write's, and holds whole each table its `WHEN` condition and its function read, a transition table its `REFERENCING` clause names being the trigger's table and the names of a locking clause (`FOR UPDATE OF`) the `FROM` list's (`resolve`, `writtenTables`, `copyFrom`, `TestACallOfAMigratedFunctionReadsWhatItsBodyReads`).
The census fails naming each statement that calls a function whose body it cannot read (written in another language, one that does not parse, or one that runs a statement it writes at run time), whose body reads a name no migration creates, or that writes a table whose trigger runs a function no migration creates (`unnamedRelations`).
The census fails naming each position and each name a statement reads as a table that is neither a table nor a view of the migrations (`unnamedRelations`, `TestEachExemptionIsHeldToItsStatement`), but these, each reason read in the statement's own texts (its text, variants, own texts and reading) or in a definition whose code every walk that reaches the statement's function reaches, the walks being the routes' and the route layers' reaching every one, and a module literal's code being its function's or, for a literal in a global's initializer, that of each function that reads the global, through each global whose initializer reads it (`walkCover`, `moduleLiterals`, `TestAPositionIsReachedByTheWalksOfItsFunction`, `TestALiteralIsSentByTheCodeThatReadsIt`), since a fragment of a `WITH` list one function writes is read where another fragment of the same statement names it, and each route that holds the statement then holds the definition's reads: an unqualified name its own texts define as a common table expression, its query's parenthesis after a part or a format's verb where the code writes it there (`cteDefinition`), or that another statement's texts or a module literal's string expression define so; an unqualified name each writing of which in the statement's texts lies in a module literal written there verbatim, where every walk that reaches each such literal's code reaches such a definition, since the name is sent only where that code runs (`literalCarriers`); an unqualified name a module literal's expression defines that no module literal writes as a relation outside an expression that defines it, so it names no relation of Dispatch's database; an unqualified name a run-time part completes, `start…end`, where such a text defines a common table expression whose name starts with `start` and ends with `end`, or one whose start a part completes with the same end (`cteStart`); an unqualified name its own texts hand, as a string literal, to a part the census leaves unread, the call that writes the common table expression of that name, as `refs.standingWalkSQL` writes `standing`; an alias its own texts write after a part, unqualified or after `public.` and a part, or that a module literal written verbatim in them begins with after the space the code writes it after, read as a table only where the census renders the part before it empty, which no run sends; the census's own stand-ins, each as a whole name, `census_unread_N` unqualified or in `public` and `census_outer` unqualified, whose part where a table is named `unreadStatements` fails naming, a stand-in within a name being read as the completion it stands in (`completionOf`, `TestAStandInWithinANameIsReadAsItsCompletion`); a PostgreSQL system catalog (`pg_catalog`'s, `information_schema`'s and an unqualified `pg_` name, which every search path reads first); a relation of the `events` database, telemetry's ClickHouse store; and an unqualified `broker_schema_migrations`, the broker's version table, which `pgmigrate` reads on the broker's database: none holds a row of Dispatch's database a request reads.
A route that serves other routes through a mux of their layers, the read of several records (`GET /api/v1/reference-reads`, `GET /api/v2/reference-reads`) mounting each route `referenceReadRoutes` lists, holds each member's reads at each path it is mounted at, those a member makes at a cut among them (`routeReads`, `servedMuxes`, `readsField`); the census reads the mux from the function that builds it, any function that uses the server's `routeLayers` or `routeHandler` but `routeHandler` itself and the router, which mounts with `routeHandler` every row of a range over the server's route table (`routes`), called in the range or given to a variable the function writes nowhere else, in a mux its caller gives it, the mount a statement of the range's body that no condition holds, no statement before it can skip and none writes the row, the handler the `routeHandler` call or a variable the body gives it once and uses for its mounts alone (`routerMounts`, `writes`), the package list it ranges over and the server field it is stored in; the router's mount of that variable in a mux a local variable holds, under a condition on the row, serves from the server field that mux is stored in each route the condition admits, as `agentReads` serves the seven `GET` routes `goingAgentReadRoute` names to the worker socket, the census reading a condition of comparisons of the row's `Method` or `Pattern` with a constant and of calls, on one of them, of a function that answers a constant by a switch over constant cases (`rowFilter`, `switchAnswer`); a mux field that no route reads serves no route where each function of the program that reads it uses what it loads only as the receiver of `ServeHTTP`, serving a request with it and handing it on to no other code (`servesOnly`), as `agentReads`, which only the worker socket's `serveRead` reads, to serve its request, and the generator's log names it with the functions that read it; and it fails naming a builder or a conditional mount it cannot read so, a server that lacks either method, a member that itself serves a mux, a serving route it does not hold, a mux field no function of the program reads, and a mux field no route reads that a function uses otherwise, through which a route could serve its routes (`routeMuxes`, `completeRoutes`, `TestAMuxOfRoutesIsReadByItsList`, `TestARouteHoldsWhatItReadsAtACutAndWhatItsMembersRead`, `TestEachPathOfARouteHoldsItsReadsAndMembers`).
Besides that rendering, each statement is read as each text it can take (`renderer`): a local variable as each value its assignments give it, the result it takes of a call that gives several among them, alone and with what `+=` appends, and so a parameter a call binds that the body writes, the texts the call binds as its first value, unread where the body writes it in a way the census cannot read (a range, its address taken, several values from anything but one call) (`written`, `TestAParameterTheBodyAppendsToIsReadWithItsAppends`); a module global as each text its initializer can take; a field of a struct local that a module function returns as that field in each composite literal the function's `return` statements give, every field of one value read from the same literal, the values with the fewest literals chosen first (`structChoices`, `TestStructChoicesTakeTheFewestLiteralsFirst`); a conversion of a string as the string it converts, a method's receiver among them (`TestAQuotedPartIsNoFilter`); a call of `fmt.Sprintf` as its format with each verb the text of the argument it formats, one text of each argument at a time, an explicit index (`%[2]s`) among them, as `accessrule.PersonSeesProjectSQL` writes its rule (`sprintfText`, `TestASprintfReadsEachArgumentItsVerbsIndex`); a call of pgx's `Identifier.Sanitize` on a literal every part of which the census reads as the name it writes, each part double-quoted as pgx quotes it, so `pgmigrate`'s reads of the version table its runner hands it read `schema_migrations` (`sanitized`, `TestASanitizedIdentifierIsTheNameItQuotes`); and a call of a module function, or of a function literal a local variable is given once (`TestCallReadsALocalFunctionLiteral`), as each value its `return` statements give, its parameters bound to the call's arguments one text at a time (`paramChoices`), three calls deep and at most 32 texts to a part; a part past either is read as before.
A field of any other struct value is read as each composite literal of its type gives it, unless a statement assigns that field, and a string field also as `""` where a literal names no such field or, read over every literal of the type, a value of it is zero: a literal that names no field, a variable declared without a value, or `new`'s (`TestStructFieldTableReadsEachLiteral`, `TestAFieldTheChosenLiteralDoesNotNameIsEmpty`, `TestAZeroValuedStructGivesItsFieldsEmpty`); a literal that names its fields by position closes none (`TestACallOfAnotherModuleFillsIsNoClosedSet`).
A type a value of which goes by reference to, or comes from, a call the census cannot follow has no field the literals close, since the call can give any field any value (`TestAStructACallTheCensusDoesNotReadFillsIsNoClosedSet`, `TestACallOfAnotherModuleFillsIsNoClosedSet`): a call of another module's function, but a standard-library one that only holds, hands back, orders, compares or prints the values it is given (`carriers`; `errors` is none, since `errors.As` sets its target), of a method of an interface another module declares, or of a function value of a type that a function of another module the module names as a value has (`externalFuncValues`); a call of a module function, of a method of an interface the module declares or of any other function value, whose parameter takes the value as an empty interface (`any`), which it can hand to any call; and an instance of a generic function or type of the module, its type parameters inferred from the arguments or written, where the generic code hands a value of the type parameter that instance gives the type on to such a call, itself or through an instance of other generic code it makes with that parameter, by reference, or as itself where the instance gives a reference type (`typeParamEscapes`, `TestATypeParameterACallTheCensusDoesNotReadFillsIsNoClosedSet`).
A statement a text of whose reading still reads a table the census cannot name is read again: each parameter of its function, or of a function literal, as each text the calls pass, through callers that pass on their own parameters up to three calls up, where no call passes a text whose unread part stands where a table is named, a call written in a function nothing in the module calls or names passing none it cannot read and making no call path through the callers it then passes, since it never runs (`paramTexts`, `neverRuns`, `TestTableParameterReadsEachCallersText`, `TestACallNothingRunsPassesNoText`), each call path, and each struct value whose fields it passes, read on its own with the arguments it passes together (`bindParams`, `TestEachCallPathBindsItsArgumentsTogether`, `TestOneStructValueBindsItsFieldsTogether`), with at most 4096 texts to a part and to the statement (`wideVariants`), that reading taking the place of the first; and, where a text of it still reads such a table, with each part that names a table and is an expression of the statement as each text that part takes alone and its other parts as its texts hold them, again for each part those texts then leave where a table is named (a part after a table part that takes `""`), up to three times (`partRounds`, `TestAPartAnEmptyTableLeavesWhereATableIsNamedIsReadToo`), and with each text that names a table, at most 4096, that each other part that is an expression of the statement takes alone, so the tables such a part joins are read (the part rule, `partTexts`, `TestAPartThatNamesATableIsReadAlone`, `TestThePartRuleReadsEachOtherPart`); those texts take the place of the texts they read again, and a part that is no expression of the statement stays unread.
A name the statement's own text defines as a common table expression reads no table (`TestANameTheStatementDefinesReadsNoTable`), and a fragment of a `WITH` list is read with the comma that continues the list after it (`TestAFragmentIsReadInTheTextsItTakes`).
A name where a table is named that a part the census cannot read completes (`meaning_⟨kind⟩`, or `⟨schema⟩people`, whose part starts it), or that ends a text and is neither a schema table nor a common table expression the text defines (`from meaning_`, the code writing the rest after it), is read as each schema table whose name starts with what precedes the part and ends with what follows it, held whole (the completion rule, `completions`, `TestANameARunTimePartCompletesReadsEachTableItCanName`, `TestAStandInWithinANameIsReadAsItsCompletion`, after a comma or `USING` too, `TestATablePartAfterACommaOrUsingIsRead`); a text that ends a schema table's whole name is read as that table alone, not as the longer names it starts.
A text of a statement's last reading that does not parse, but a format string, whose call sends its result in its place, holds whole and unclassified each schema table whose name stands as a word of its SQL, wherever it stands (after a comma or `USING`, double-quoted, or after a quote or a comment the text leaves open, too), but in a string literal, a comment or a part the census could not read (`sqlCode`), a table that a parsing text holds keyed among them, and each table a function the migrations leave reads whose name stands there before a parenthesis (`callsIn`); the record names the unparsed rule with how many texts and the parser's error on the first; the generator's log lists each such position, so a later parser fix can be judged (the unparsed rule, `unparsedTexts`, `TestATextThatDoesNotParseHoldsItsTablesWhole`, `TestAStatementNoTextOfWhichParsesHoldsItsTablesWhole`).
Each name such a text reads where `FROM` or `JOIN` names a relation that is no table or view, no common table expression the text defines, no function's call, no name a part completes and no system catalog's, the `FROM` of `IS DISTINCT FROM` and of `EXTRACT`'s, `SUBSTRING`'s, `TRIM`'s, `OVERLAY`'s and `POSITION`'s arguments naming none, is a name the census fails naming unless a reason above passes it (`unparsedRelations`, `TestAnUnparsedTextNamesOnlyRelationsTheCensusKnows`); a name such a text reads elsewhere, after a comma or `USING`, is held only where it names a schema table.
The census sorts each statement with such a name into one of three classes by what its text reaches (`dbReach`, `unnamedRelations`, `TestATextThatReachesADatabaseCallIsSQL`, `TestEachExemptionIsHeldToItsStatement`).
A text the census shows reaches a database call is SQL whatever it looks like, and each of its names is held to the reasons above, so an SQL literal handed to a query, shaped as prose and naming a relation no migration creates, fails naming it.
At a database call only the parameter the call's signature takes as SQL is SQL: a text that reaches the call only through its variadic `args ...any`, with a static type of no methods, is a bind parameter, which pgx and `database/sql` send as a value, so it reaches no database call that way, while a value with methods, which can write the SQL (pgx's `QueryRewriter`), stays the call's SQL; and a text a `context.Context` carries into the call's context parameter, which pgx and `database/sql` read for cancellation, a deadline and their own keys' values, reaches none that way either (`bindParameter`, `TestATextInADatabaseCallsContextIsNoSQL`).
A text the census follows everywhere it can go, to no database call, passes all its names, and a function, trigger or view whose reads it cannot hold, as a route's description in prose does: no database is handed the text, so no request reads rows through it.
A text the census can neither show reaches a database call nor show reaches none, as a log line handed to a logger a module method returns is, passes only a name after `FROM` or `JOIN` that SQL cannot follow as the text does, the relation and any alias (or a star for its descendant tables) followed by a word that goes on with no `FROM` list and no statement (`relationEnd`, `unfollowed`), and fails naming each other name: this rests on SQL's grammar, not on where the text goes, since Postgres parses no text that goes on so there, so no request reads rows through that name whatever the text reaches.
A statement of that class whose names the grammar leaves undecided passes only by a reviewed entry of the generator (`undecidedTexts`), keyed by the tested main it was read at, its file and line there and the exact text the census renders for it, with the reason a reviewer found no request runs that text as SQL, an entry of another tested main applying to no run (`reviewedAt`); the census fails naming each undecided statement no entry names, with its text, an entry whose text changed or whose position is gone, and an entry that names a text it shows reaches a database call, which no entry may pass.
The census follows a text through the module's source to a call of a database package (`database/sql`'s, pgx's) or of a package that imports one, or of a method of an interface a database package declares, or the module declares over a database package's types (`implementers`): through concatenation and conversion, a variable, each read of a struct field it is written to, a slice, array or map that holds it, a module function's parameter and each call of a function that returns it, and a call of a package outside the module that imports no database package, through its results, its receiver, the variable whose address a call of a method with a pointer receiver takes among them, and each argument that can hold the text after it; a package's imports are followed by the path of the package each loads, which differs from the source's for a package the standard library vendors, in the order of those paths, and its failure names the database package such a call's package imports.
`database/sql/driver` declares the interfaces a driver implements and the `Valuer` and `Scanner` a value does and opens no connection, so a package that imports it runs a statement only on a driver's connection it holds; it counts as a database package but for the reviewed packages that import it for their values alone, each with the reason it holds no connection (`driverValues`, `TestAReviewedPackageImportsTheDriverPackageForValuesAlone`): `github.com/google/uuid`, which `authelia.com/provider/oauth2` imports, so a text the census follows into the token checks of `internal/ciphertoken` reaches no database call there.
A text that a function returns as one of several results reaches, at a call that assigns or declares each result to a variable of its own, only that result's variable, and a variable, field or parameter of a boolean or numeric type holds no text, since a name SQL reads is a string, which no such value holds whole (`results`, `holdsNoText`, `TestATextGoesOnlyWhereAValueCanHoldIt`); for each text found reaching a database call, the failure names the variables, fields and parameters it went through (`reached`).
It stops following the text at a function value, a method of an interface a module type implements, or that a database package's type implements though neither such a package nor the module declares it (`io.Writer`'s `Write`, whose call can run any of its implementers), the results of a method an interface can call, a channel, a variable or field of a package it did not load with its source, a package whose imports it did not load, and past 200000 steps, and goes on along every other way, so a database call any way finds decides; it follows a variable's or a function's uses by file name and offset, not in the order the files loaded in, which `go/packages` leaves to its goroutines, so two runs reach alike (`usesOf`, `TestAReachIsTheSameWhateverOrderTheFilesLoadIn`); its failure names, for each statement whose text it found reaching one or could not rule one out for, where it found the call or first stopped, and why (`reasons`); a struct encoded whole by reflection (`encoding/json`, `fmt`) hands on its encoding, not the text, and a package outside the module that keeps the text in its own state gives it back by no call the census follows, so neither is followed.
The census fails, naming each statement, and each of its parts that names a table and why, where a text of its last reading, whether it parses or not, still reads a table it cannot name, a part after `FROM`, `JOIN`, `INTO`, `UPDATE`, `USING`, `COPY` or a comma that continues a `FROM` list, schema-qualified with `public.` or not (`unreadTablePart`, `TestASchemaQualifiedTablePartIsRead`, `TestATablePartAfterACommaOrUsingIsRead`), and no rebuild holds it (`unreadStatements`, `TestAnyTextThatReadsAnUnreadTableFails`); the target of an `INSERT` that no `ON CONFLICT` meets is no such part, since a plain `INSERT` reads none of its target's rows, so the attach of a project's `meaning_vectors` partition, whose name the server reads at run time, holds its read of `meaning_vectors_default` alone, while a `MERGE`'s target, a `SELECT INTO`'s and one an `ON CONFLICT` meets stay unread (`plainInsertTarget`, `TestAPlainInsertsUnreadTargetReadsNoTable`).
A route whose read class answers `as_of` (the kind `asOfAnswers`, on which the as_of gate runs the handler at a cut, `routesAtCut`, `TestARouteReadsAtACutWhereItsReadClassAnswersAsOf`) has the store bind each statement it sends at that cut (`asof.Bind`), the shadow of each shadowed table the statement names in front of it, so each of its reads of a shadowed table but an `INSERT`'s is read again as that shadow's: a statement the census writes, which reads the table by the read's own keys, prefix columns and constants and is bound as the store binds it, holds each table the shadow reads, the events of an issue by its key among them, and the migration runner's rows a shadow tests the time of (`schema_migrations` by `version`: the migration that began the post history, which decides which body a comment or a message had at the cut, and the one that added a project's default repository; the columns read from the store's create statement, `migrationVersionsTable`), keyed where a filter on a column the shadow copies row for row carries into its read (`cteBase`, `classifyRead`, `TestAWholeStatementsFilterKeysTheReadACTECopies`; a text of B's code, which can be a fragment of its statement, carries no such filter), and the census fails naming the read where the shadow reads a table it holds no columns of (`shadowSites`, `TestAReadAtACutReadsItsTablesShadow`); the record names the shadow rule and the shadowed tables at each such position.
`access.PersonClause`, `refs.StaleSQL` and `refs.standingWalkSQL` are never read into a caller's text (`opaque`): their own statements are read where they are written.
A part the census cannot read stands, before the parse (`unreadParts`), as a name inside a single-quoted literal, past comments, dollar-quoted strings and double-quoted names, a literal that then filters no column, so its site is held by its other keys (`quoted`, `sqlConst`, `TestAQuotedPartIsNoFilter`, `TestAPartAfterACommentOrADollarQuoteIsNotQuoted`), as the start of a name where a suffix follows it, as a table or column name beside a dot, as a common table expression's definition where one stands in a `WITH` list (after `WITH`, before another definition, or after a definition the list ended and before the statement's `SELECT`, past further unread parts, with the `WITH` itself where the part is first in parentheses or in the text), as `WHEN` arms where a `CASE`'s arms stand, after `CASE` or a simple `CASE`'s operand and before its `ELSE` or `END` (`caseOperandBefore`), as a name where one is named (after `FROM`, `JOIN`, `INTO`, `UPDATE` or `WITH`, or first in an `INSERT`'s column list or a conflict target), as an alias and its dot where a name follows it at once, as `(select 1)` where it is a common table expression's body after `AS [NOT] MATERIALIZED`, as `select 1` where it is an arm of a `UNION`, `EXCEPT` or `INTERSECT`, or starts the query in the parentheses of `FROM`, `JOIN`, `LATERAL`, `EXISTS` or a common table expression's `AS [NOT] MATERIALIZED`, alone there or before a clause of that query, as a name where it is first in the column list of an alias or last in that of a common table expression, or first in the text before a join, as a list after `IN` or a row after `VALUES`, as one assignment where it is an `UPDATE`'s `SET` list (the rows an `UPDATE` changes are its `WHERE`'s, whatever it sets), as a parameter where it starts the select list after `DISTINCT ON`'s expressions, as nothing where it follows a finished operand (a condition, join or clause the code appends, after a closing parenthesis, a quote, a quoted name or a word an operand does not follow), and otherwise as a parameter, a `$` written before it included; its reads are those of the code that renders it, which the census reads there.
A text is read first as a statement and then as a fragment of a `WITH` list, where a part first in the text takes no `WITH` and a part that ends the text after a definition the list ended is a definition too (`TestUnreadPartsStandWhereTheyStand`).
A text that does not parse whole is read as a fragment of a statement: the body of a `SELECT` or of its `WHERE`, a predicate an `AND` or `OR` continues, closed where the code closes its parentheses, a list of common table expressions or the rest of one, a `WITH` list whose `SELECT` the code appends, a `FROM` list, a join to the enclosing statement's tables, `LATERAL` among them, or the arms of a `CASE`; a column of an alias that no scope of the text names is the enclosing statement's, a table other than any the fragment reads (`parseText`, `bound`).
Each text that parses is classified, and a statement's sites are the union of theirs; each table that no parsing text reads and that one of the statement's own texts (each module call left unread, since a callee's statements are read where they are written) mentions, where that text does not parse or in an unread part where it does, is `whole-unclassified` (`classify`).
A value assigned to a local variable is left to the statement that renders it only where each of its texts is inside a text of that statement that parses (`renderedStatements`), so a fragment dropped there loses no read.
The two arms of a `UNION`, `INTERSECT` or `EXCEPT` are each read as a `SELECT`; a function in `FROM` names its alias, as a subquery does, and a call of one the migrations leave reads what its body reads (above); and a `MERGE` holds its target and a source table whole, besides the triggers it fires.
A key column is one an equality of the statement's top-level `AND` chain, in its `WHERE` or a join's condition, sets equal to a parameter, another table's column, or a `COALESCE` of those; an outer join's condition keys only its nullable side, and an `ON CONFLICT` target keys its table only where each value inserted into it is a parameter or another table's column.
A column of a common table expression that copies, in each arm of its query, a parameter or a column of a table that arm reads keyed (a recursive arm's step keyed by that very column counts), or such a column of another common table expression, and a subquery whose one target is a column of a table its own read keys, count as another table's column: their values are values of rows the closure selects, which it carries to its fixpoint, as a walk's steps are (`cteColumnCopied`).
A copy from a read the census holds whole, a computed column (`depth + 1`, a concatenation) and a subquery over an unkeyed read bind nothing, and the read they would key stays whole (`TestClassifyBindsOnlyValuesTheClosureSelects`).
An unread `UPDATE` `SET` list stands as one assignment: the rows an `UPDATE` changes are its `WHERE`'s, whatever it sets.
To regenerate it at a new tested main, check out that commit and, at the root of `packages/envoy`, run `go run ./cmd/identifier-read-census -out cmd/dispatch/testdata/identifier-refusals/mixed-build-reads.json -review <file>`, then commit the census; it loads every internal package, so run it in CI or a build Job, not on a shared machine.
`-review` writes each site beside the statement text it classified and the texts it can take, and, for a statement none of whose texts parses, the parser's error (`parse_error`), for reading a site's rule.
A read of the items an id prefix names (`refs/prefix.go`, `ResolvePrefix`) is rebuilt by hand in the census from its source, since the census renders it only in part or as a fragment that names the alias of the statement it is sent in (`rebuilds` in `cmd/identifier-read-census`).
`refs.IssueComponentChainOn`'s `comp_chain` is rebuilt as reading no table: it reads the walk the statement it is sent in defines, whose name each caller gives (`subjects_chain` in `api/issue_queries.go`, `census_chain` in `graphcensus/issue_resolved.go`), and the walk's own reads are held where the walk is written.
`api.searchBM25ConditionFirst`'s scan is rebuilt as reading no table: it reads the `condition_⟨kind⟩` common table expression the read's `WITH` defines and the body scan each caller gives, under a gate over the `condition_candidates` common table expression, and the tables those read are held where each is written.
Each rebuild records its file and the text the census renders for its statement, by which the census finds the statement wherever its file puts it, so the census holds the rebuild at any tested main whose code renders that text, whatever lines move above it (`rebuildOf`, `TestARebuildIsFoundByItsStatementsText`).
A statement whose text changed takes no rebuild and is classified as any other, so the census fails naming each rebuild that no statement of its file renders, a walk's unreached start taking none and an inlined fragment taking its rebuild where its text is the rebuild's (`unusedRebuilds`, `TestUnusedRebuildFailsByName`).
Such a read takes the uuids or block ids whose text starts with the prefix, lowercased (`uuidRange`, `refs/prefix.go:618-650` at `ccd91893`): its site names the column as a `prefix`, and the check holds each row whose value, lowercased, starts with one of the request's values at their fixpoint, lowercased (`famMiscPrefixHeld`).
A value that parses as a uuid also counts in its canonical spelling, as `B` reads a document by its id cast to a uuid (`documentRefKey`, `api/id_prefix.go:321` at `ccd91893`), and a block's address, `owner#block`, also counts as its owner, as `B` reads the document of a node's address by `split_part(id, '#', 1)` (`refs/reasoning_nodes.go:188`).
The `part_of` walk (`refs.standingWalkSQL`, read by `StaleSQL`, `StandingIssueSQL` and `StandingDocumentSQL`) is rebuilt too: each step reads `graph_tuples` keyed by `from_id`, the walk's start or the far end of a tuple a step read, which the closure carries to its fixpoint, and `StaleSQL` reads the lens at the walk's foot from `graph_nodes` by its `id` with `kind = 'lens'` and the document of the foot's address from `artifacts` by its `ref_key`.
A walk's start must be one the closure reaches: the census follows each function that passes its own parameter on as a walk's start (`walkStartParams`), and where a call passes anything but a parameter or a column of a row the statement reads (`reachableStart`), such as an address it concatenates, that call reads `graph_tuples` whole.
A write answer's attempt `state` and `kept` that the two sides give differently, in any comparison, bind only as each side's own `message_deliveries` row in its request effects explains them (`identifierOwnDeliveryConfig`): a broadcast answers once its messages commit and delivers behind its answer, so the answer reads each attempt as it then stands.
Each side's state must be `pending` or its own row's settled state, its `kept` must be true for `queued` alone, and the two rows must have settled alike; the copy of the answer its `request_keys` row stores takes the same judgement at the same place and in its bytes, and the rows themselves still compare exactly.
Where a comparison holds the case's R4 permission at `$.error`, a refusal whose text the two sides may word differently (`B`-to-`H`, and `W`-to-`H`, which applies the case's R4 permissions), the copy of each side's answer that its keyed write stored is judged under that permission at the `request_keys` row's `after.response.json.error` and `after.response.raw` (`identifierStoredErrorConfig`).
Each side's stored error and bytes must be its own answer's exactly, and the two errors must pass the permission; a permission the comparison already holds there (`r4PermitStoredErrors`) stays, and any other value at those paths stays a difference.
The family `keyed/w-created-replays` (complete mode only, shard `keyed`) compares replays of keys `W` created: `W` writes a 204 key, a bare-array key, a kept refusal key (409 `NOT_REMOVABLE`) and a kept object key twice each on one database and replays one copy of each without and with the preference, then stops, and `B` migrates the same database and replays the other copy the same two ways.
Each `W` replay is compared with `B`'s of the same preference as a repeat of a `W`-created key, so `WB-4d` judges the 204 and array replays, and the kept refusal and object take no entry: `B` must replay them byte for byte as `W` does.
The binder pairs the two keys, each stack's fixture tokens, and each value at which the two copies' stored answers differ, so each side's replay must answer its own copy's value there.
The family `keyed/legacy-refusal-replay` repeats each refusal `W` stored under a key, in a request capture of its own on each side: `W` repeats it once it stored it, before any build migrates the database (`famReplayRig.replay`), and on the database `H` migrated from `W`'s, in complete mode `B` repeats it first and `H` then.
`B` must give the stored status and bytes under the key, and its repeat is compared with `W`'s as a repeat of a `W`-created key under the compatibility list's entries for the case and no other rule (`famReplayCompareWToB`).
`H` gives the stored answer with each lone-CR source slot of its error, and of a structured refusal's refusal, changes reason and findings, shown as the placeholder words, or, where its pre-claim rule meets the request's own value and no ended going run reaches the stored answer first, its own refusal (`famReplayCase.refusedFirst`).
Each repeat's capture compares the default tables, and the table guard holds every other table unchanged; each repeat must leave no row but its credential's use stamp, move no probe and send no call (`famReplayEffectProblems`), in production mode on `P` alone.
The `B`-to-`H` comparison takes both answers whole with their request effects, under R4 permissions that hold `B`'s member to the stored one and `H`'s to its exact correction, each only at the error and at a structured refusal's refusal, changes reason, and finding `document`, `node`, `where` or `detail` whose stored text holds a lone-CR source slot (`famReplayStoredPermissions`); on a `/api/v1` route that names a successor and whose refusal on `B` does not link the unfilled successor itself (`identifierRefusedBeforeHandler`), where a path or query value the successor fills holds a lone CR, alone or after a backslash, it also holds `H`'s `Link` to exactly the route's unfilled successor `Link` that `identifierV1RefusalLink` derives (`famReplayUnfilledLink`), and every other repeat's `Link` compares exactly; where `H` refuses first, it compares the two captures alone (`famReplayCompareBToH`).
The family `reads` reads each form of each read entry on `W`, `B` and the head role, each on a stack and database of its own that only the family writes to, `W` only where it mounts the entry's route (the inventory's `warningBuild` of `reads`), and each of a form's clean and CR reads in a request capture of its own inside the form's window (`actRowObserveRead`).
It compares each read `W`-to-`B` under the compatibility list's entries for the case and `B`-to-`H` under no rule, each with its rows, probes and calls, and in production mode, which runs no `B`, `W`'s read with `P`'s as refusal-build does (`actRowCompareReads`); a route `W` does not mount is not compared with `W`, by that reason (`w-route-absent`).
The families `reply-controls`, `delivery-acceptance-controls` and `own-session-subscriber-controls` send each step they compare, the LF and CRLF spellings, the compat forms and the ordinary writes with their replays, on `W`, `B` and `H` stacks of their own in a request capture of its own that compares the tables its route writes (`actorSendObserved`).
Each such step is compared `W`-to-`B` under the compatibility list's entries for the case and `B`-to-`H` as refusal-build compares a form, each answer with its rows, probes and calls (`actorCompareSteps`, `actorCompareStep`).
In `reply-controls` and `delivery-acceptance-controls`, each step that answers a write of its own, the first ordinary write and the repeat under a key of its own, is compared `W`-to-`B` under the `write_recipients` its stack's own seeds predict (`identifierWToBFixture.Predicted`): from the post its seed sent as the cookie's person, on an issue or as a direct message with its target, body and whether the session took it as its turn, and from the route's class (`actorReplyPrediction`, `actorAcceptPrediction`, `TestActorReplyStepsTakeTheRecipientsTheirSeedsPredict`, `TestActorAcceptStepsTakeTheRecipientsTheirRoutesPredict`).
A step that sends again the key of an earlier step on the same stack is compared `W`-to-`B` as a repeat of a key `B` created, whose fixture recipients are the audience `B`'s write of that earlier step stored: that step's prediction, each predicted event bound to the one row of its kind that step's own window appended (`actorRepeatedStep`, `actorCompareRepeat`, `actorStoredAudience`), beside the direct message the step replies to (`WB-5`); on a route that re-reads its post on a replay at `B`, as the list the harness pins at `ccd91893` names it, its `Vary` is the one `B`'s key row stored for the earlier step (`WB-4b`, `identifierKeyedRereadRoutesAtB`, `actorRereadRoutes`, `actorStoredHeaders`).
Before a repeat uses that list, the harness reads the keyed reread routes in `B`'s source tree once per tree (`identifierKeyedRereadRoutes`), and fails by name on each route the tree adds to the list or drops from it (`identifierKeyedRereadDrift`).
An actor-row case's binder binds each value its seeds created to the other side's in seed order, and each time a seeded row holds that the case records (`recordSeedTime`) as found before the window, wherever a request effect holds exactly the two.
Such times are a document's `created_at` that `artifact.removed` carries, a cleared claim's time that `issue.released` carries as `previous_claim.at`, and a comment's `created_at` that `comment.edited` carries, in the event row and in each of its notifications.
A plain issue patch's seeds, and an accepted suggestion's (`POST /api/v1/comments/{id}/accept`, and `PUT /api/v2/comments/{id}/state` with `accepted`), also record the issue's first event and its spec's head version, which the write's rewrite of the issue's search rows names (`search_text_versions.event_id`, `search_coverage_issues.inputs`, `recordIssueSearchSeeds`).
A design gate publish binds its answer's `published_at` to the publication row of the case's own issue on each side (`design_gate_publications.published_at`, the `clock_timestamp()` of that row's insert), held to that side's own window; `W` writes no such row and answers no such member.
The field-row design gate publish (`PUT /api/v1/issues/{key}/design-gates`, `fieldRowBuildDesignGates`) binds its answer's `published_at` the same way, to the publication row of the issue each side's own answer names, read on that side's own database and held to that side's own window (`fieldRowBindDesignGatePublishAfterComparison`).
A document delete's seeds wait, after the issue create, until the related-terms refresh its related check started for the case's new project has committed or logged its failure since the check began (`awaitProjectTermStats`, `awaitTermStats`), for at most `identifierTermStatsBound`, logging the wait on a `term-stats-wait:` line and failing by the project's name, and at once where the check's reason does not show whether it started the refresh: the refresh drops each queue row of the project its snapshot sees, so the document's own `search_term_queue` row, which the delete removes in its window, then stands before the window on every build.
An act-row document delete (`DELETE /api/v1/artifacts/{id}` and `/api/v2/artifacts/{id}`) takes the same wait after its issue seed (`actRowBuildWrite`).
Its empty document's seed also records the `artifact.created` event that its upload appended (`actRowSeedEmptyIssueDoc`, `actRowCaseRecord.ArtifactEventID`), and the case binder binds it to the other side's (`actRowBindCasePathIDs`): the document's graph node names that event as its cause (`source_event`) until the delete states the node gone, so the node's before image in the window binds through it.
A targeted message's seed records the envelope its attempt 1 went in, which a reply keeps in that attempt's row as it settles it (`message_deliveries.envelope_id`, `recordTargetedMessage`), as a mention's seed records its attempt's (`comment_deliveries.envelope_id`).
`reply-controls` binds the envelope that each stack's own seed read from its item's attempt 1 once that attempt settled, which the first reply keeps in the row it settles, to the other stack's (`actorReplyBindEnvelope`): each build's listener mints it for the seed's send, and a stack whose attempt settled with none, as `W`'s to an unheld role does, binds nothing, so its row still differs (`TestActorReplyBindsEachStacksSeededEnvelope`).
`reply-controls` also compares the Inbox rows of the replied-to thread (`user_threads`, `actorReplyExtraTables`): a reply in an issue's thread moves the row of each person who wrote there through its insert's trigger at `W`, `B` and `H`, and each step logs the rows its capture compared as `reply-thread-rows:`; a capture without that table fails the table guard naming it, and with it a reply's write outside the set still does (`TestActorReplyComparesTheThreadRowsItsReplyMoves`).
Every entry runs its ordinary, LF and CRLF forms before each of its lone-CR forms, whatever order its builder lists them in (`registerIdentifierWritingBuilder`, `identifierCleanFormsFirst`, `TestIdentifierBuildersRunCleanFormsFirst`): `B` accepts a lone-CR form that `H` refuses, so one run first could leave `B`'s stack holding state the whole stack shares (a word a Define recorded, a session's graph node, a person's agent pin, a content-addressed text tree or stored file, the `delivery_settings` row, the GitHub App installation token its process caches) that `H`'s stack lacks, and the `B`-to-`H` comparison of a clean form after it would read that history as a difference; a row `H`'s window adds that `B`'s does not still fails the case.
An entry whose accepted lone-CR forms leave state that a later entry's request reads on the same stack runs its `warning-build` and `refusal-build` on fresh `W`, `B` and `H` stacks of its own without the GitHub App (`registerIdentifierOwnStackEntries`, `startEntryStack`), each started as a shared stack is, on a database that outlives it for the `W`-to-`B` reads, and stopped as the entry ends.
`PUT /api/v1/projects/{key}/legion/daemon` is one: every later write of a Legion setting on a stack reads each configured project's daemon (`legion/intake.go` `SettingsChanged`), and `W` and `B` keep the projects its lone-CR forms configure, which `H` refuses.
An entry of class `unread-at-base` records a field `B` reads on no branch of its route, so no build refuses it (the inventory's `provenanceLegend.class`): it has no control and no compat form, and each of its lone-CR forms is a case classed as an ordinary form (`classifyIdentifierForm`).
`B` and `H` must answer such a form with the entry's ordinary status, so a head that refuses it fails the case, and `refusal-build` compares its `W` answer with `B`'s and `B`'s with `H`'s, as it does an ordinary form's.
The two body-actor entries of `DELETE /api/v1/artifacts/{id}` and `DELETE /api/v2/artifacts/{id}` are such entries: at `B` `removeArtifact` reads the acting person first and the body's actor on no branch, and their builder sends every form on a person cookie to a document made with no content, since `B` and `H` refuse any credential without the person scope and remove no other document.
An entry's `ordinary.code` names the refusal of the route's own that `B` and `H` answer the ordinary form with, which the keyed family's fresh-key clean retry must also carry, so a key's own `409` (`KEY_IN_FLIGHT`, `KEY_COMMITTED`) does not pass for it.
The restore entries of `POST /api/v1/artifacts/{id}/restores` and `POST /api/v2/artifacts/{id}/restores` carry one: `B` and `H` answer every restore `409 RESTORE_NOT_AVAILABLE` and write nothing, `B` after its actor read warns of the lone CR, so their control records that refusal (`control.warningCode`) and `W`, which serves no restore, gives no answer to compare; their builders send each form against a live document.
An entry's `control.base` gives, by form, the status and code `B`'s main answers a control form that `W` accepts and `B` refuses, as the broadcast `session_ids` entries give `interior` `B`'s `400 BROADCAST_INPUT`, and `refusal-build`'s and `main-control`'s `B` checks want that answer for the form (`identifierBaseAnswerProblem`); the parser refuses a base on an entry of another class than `refuses`, for a form outside its control forms, for its `control.form`, which the families that send one form for an entry send to `B` expecting `W`'s answer, and one that is no refusal (`identifierInventoryBaseProblem`, `TestIdentifierInventoryBaseSaysBsAnswer`).
In complete mode, each builder finishes its fixture writes before the core quiesces and captures `W`'s, `B`'s or `H`'s actual request; each capture adds a settle and two snapshots of the compared set and the table guard's fingerprints around the request.
The collection keeps whole added, deleted and changed table rows (both old and new columns), probe-counter deltas, and the newly observed listener, broker, GitHub, blob and NATS calls, agent-stream stop frames and agent-relay frames.
HTTP records retain method, decoded and escaped path, request URI, raw and decoded query, Host, parsed headers, exact payload and response status.
NATS records retain the stored message's stream, sequence, time, subject, parsed headers and exact Data.
Headers are parsed boundary values, not original wire framing.
An `agent-stream` record retains the subject, parsed headers and exact Data of a frame Dispatch sent on an agent's control subject that the stack's interrupt responders took, before they answered it; an `agent-relay` record retains the session, the event and the exact data of a frame the hook stack's agent view received.
Nothing Dispatch writes marks a relay frame's delivery: the publish hook answers, and writes its access line, once each process serving the database has handed the frame to every attached view's queue, and the view writes its queue to its socket on a goroutine of its own.
So each snapshot of a hook stack waits until no frame has reached its agent view for 300 ms, and fails where the view ended without opening again; a window across which the view opened again reads as a changed `agent_relay_views` counter.
Each such snapshot is also a mark: where more session frames reach the view after it than the processes serving the database logged answered publishes (status 200) since, a frame published before the snapshot arrived after it was read, and the case that took the snapshot fails, naming it, or, once that case has ended, the test that started the stack fails naming the case.
The settle before a window waits from the lead before the viewer's person's sign-in confirmation lapses until the view's heartbeat has refreshed it, so the refresh's write falls outside the window.
Each call log's calls pair one to one before they are compared: a notification or an agent-stream frame with the other side's of the same subject, its tokens written through the bound pairs, in order within the subject, and on `notifications.legion.wake` within the reports of the same kind and role, session or topic, since each wake report is a goroutine's own publish (`identifierNotificationPairKey`), and any other call with the call at its place in its log.
A call the other side's log has no partner for, a call past the other side's last call among them, is a difference of its own, at `effect:<log>-calls-left[<i>]` or `effect:<log>-calls-right[<i>]`.
A paired notification's stream position binds within its source's own order, as the reads a request makes at once do below: the outbox, the listener, the wake reporter and the announcer publish to one stream at once, so only the interleaving of the sources is set aside (`publishOrders`).
Every notification of every window is the source's whose form its envelope's `event_id` takes in its own side's build's code, the outbox's `dispatch-<events.id>` (`outbox/publisher.go` `envelope`), on a wake subject (`bus.IsLegionWakeSubject`) the wake reporter's, the listener's sixteen bytes in lowercase hex (`contracts.MessageEnvelope` for its sends and publishes, its GitHub webhook route's `id.New`), or, on `notifications.dispatch.server.started` alone, the announcer's `dispatch-server-started-<commit>-<seq>` (`startup.Envelope`) of a `server_build_announcements` row its window published (`identifierPublishSource`); a notification of no such form fails, named, whether or not any position differs (`assignPublishes`).
The wake reporter's form is its side's build's alone: at `W` sixteen bytes in lowercase hex under the dedupe key `legion.wake.` and that event id (`cmd/listener/wake.go` at `W`), and at `B` and `H` the first 32 hex characters of the SHA-256 of the envelope's own dedupe key (`keyedEventID`), so a wake of one build's form in the other's window is the listener's.
Each wake report runs on a goroutine of its own, so its place is counted among its own report's copies alone: its shared copy comes before its project copy (`storeWakeCopies`), and every other order of a wake is set aside.
Where the two sides' positions of a pair differ, the pair binds only where both are of one source and at the same place among their side's notifications of that source, and a notification outside its window's range of stream sequences and a sequence of that range that no notification or two hold each fail, named, with no position of that side bound.
A pair of announcements binds the second its row was announced and its build's short commit, in `issued_at`, `payload_summary`, `payload` and the bytes that carry them, to each side's own row only where each side's notification is whole the envelope the harness makes of the row its window published (as `started.go` `Envelope` does) and that row's commit is the build of the side's own process (`bindAnnouncement`); its whole commit binds through the build pair as any whole id does.
A `W`-to-`B` comparison binds that pair, the commit each side's process serves, where each side's `/healthz` reports the commit the harness built for it (`bindOwnBuilds`), so `dispatch-server-started-<commit>-<seq>` binds wherever it stands whole, in the envelope's ids and its `Nats-Msg-Id`.
Before they pair, the reads a request makes at once are put in an order its producer does not choose (`identifierRouteConcurrentCalls`): a broadcast's registry reads as a set; and an issue comment's write-recipient interests reads, which its answer makes one after another while the mention sender's goroutine reads the mention's target (`GET /v1/roles/` or `/v1/registry/`) and sends to it (`POST /v1/messages/send` or `/v1/messages/publish`), after that goroutine's calls, each sequence in its own order, so only their interleaving is set aside and an extra call or a pair out of the order its code fixes still fails, as does a call of neither goroutine's kinds (`identifierCommentSendsApart`, the same code at `B` and `H`; `W` makes no such read); a message's write sends before it answers, so its reads keep their one order.
A person's Rewrite of an ask reads the same way: the run it starts before it answers reads the asking session's registry entry on a goroutine of its own while the answer reads the write-recipient interests one after another, so the registry read may fall anywhere among those reads, which keep their order (`identifierAskRewriteRunApart`, the same code at `B` and `H`).
That order is set aside only where the two sides' logs hold the same calls by kind and count (`SameKinds`): `W` makes no such interests read, so where no compatibility entry takes the other build's, the two logs keep their one order and each read `W` lacks fails where it falls.
Where an issue comment's mention leaves a resolve error, the mention sender settles the attempt failed detached from the request, which the answer's `write_recipients` reads as it stands, so the case holds the answer's interests read of the issue's legacy subject at the listener proxy until that settle's `comment.delivery` receipt is stored, within the listener call window (`r4NativeHoldMentionAnswer`, `identifierListenerProxy.HoldInterestsUntil`): `B`'s and `H`'s answers then always name the attempt failed, and a held read that never came, or a receipt not stored in time, fails the case by name.
In an R4 window that launched exactly one Dispatch process, counted from the processes' own registration lines (`identifierWindowProcesses`), that process's start rate reading, which it starts on a goroutine of its own as it starts (`startup_github_loops.go`, `runRateReading`), sends its first pass while the pass the window holds makes its GitHub calls: the reading's own calls, each by its method, escaped path and raw query exactly as its start path sends them (`GET /installation/repositories?per_page=1`, `GET /repos/<owner>/<repo>/actions/workflows?per_page=1`, `GET /rate_limit`), form one sequence, which takes each call after those before it, once, and after a call of each shared identity; every other GitHub call but a shared call or a token mint is the pass's; and each sequence compares in its own order, so only their interleaving is set aside and an extra call of either, a call out of its sequence's order, or a call on one of the named paths with another method or query still fails (`identifierStartReadingApart`, the same code at `B` and `H`).
The reading's installation list and App read (`GET /app/installations?per_page=100&page=1`, `GET /app`) are shared: a pass sends the same calls, its own cold-cache installation list (`delivery/github_prs.go:450`, `cireconcile/apps.go:49`) or App read (`prclose/records.go:214`), which no front tells from the reading's, so those calls leave both sequences and compare as a group of their own, by count and content in their order; the installation's repository list those passes read next (`GET /installation/repositories?per_page=100&page=1`, `delivery/github_prs.go:499`, `cireconcile/apps.go:57`) is the pass's.
The token mints (`POST /app/installations/<id>/access_tokens`), which either sequence may send, form a group of their own: token minting collapses no concurrent callers, so a side holds at least one mint the stand-in answered and at most one for each of its two goroutines that carried an installation token, and none where neither did; answered mints past the fewer side's count must each be their side's first mint again but for their receipt time and their App JSON Web Token, which must verify under the key of the issuer and key id the side's first mint names and be live across the side's window (`identifierSameMint`), and leave the pairing and the side's request count, and the rest compare by content in their order (`identifierPairMints`); the front logs the token and the expiry each mint's answer carried (`r4ServeGitHubFront`).
Each side's installation tokens are judged on that side alone, since each goroutine that finds no live token mints its own and one side's race can hand one token to both goroutines while the other's hands each its own: a call carrying a token must carry one that a mint of its side answered before it in its log, of installation 1, which every stand-in lists, whose expiry the front logged and had not passed when the front received the call (`identifierTokenOwn`), and it then compares with its token as one placeholder on both sides (`identifierWithOwnToken`), so a call carrying the other side's token, one no mint answered, another installation's or an expired one fails.
A mint the stand-in refused answers no token, so it is held to no bound and compares as a call does, by count and content, after the answered mints in its order (`identifierMintAnswered`).
A refused mint forgets the installation's grant, so the other goroutine's next mint reads it first (`GET /app/installations/1`) where the two interleave so, and whether a side sends that read depends on its race alone.
Such a grant read leaves its side's log and its request count only where its side's own calls explain it: it reads installation 1, its front logged the stand-in's 200 answer naming that installation (`answered_grant`), no more such reads than the refused mints of the installation come before it in its log, and a mint of the installation follows it (`identifierGrantReadOwn`); any other grant read, or a call on its path with another method or query, fails.
Each read it leaves out is a binding of kind `mint-race-grant-read` named by its side's log and place, with the refused mint it is counted against and the mint after it, and the R4 summary logs each one (`logR4GrantReads`).
A native `github/` case's stand-in mints tokens that last an hour, as GitHub's do, past the five minutes before expiry within which the client mints again, so each process keeps its token as it would GitHub's (`r4NativeTokenLifetime`); `permanent-jobs` reads its unlisted proxy on a process started for that read, after that process's start reading and between windows, whose start reading's mint the stand-in refuses too, so the read mints, and the case requires that read's mint refused with 422.
A window that launched no process, or more than one, keeps its GitHub calls in one order, so a periodic reading inside it still fails, beside `r4WindowReachesRateReading`.
A value binds only through the answer comparison's already verified ID and timestamp bindings, the clock rule, or a recomputation from its own side's inputs, each held to its own side whether or not the two values differ: a keyed write's `request_digest` from the request its side sent, where the two requests differ only by bound pairs; its stored `ETag` from the answer it stored, by the case's `DeriveETag`; a call's `Content-Length` from its own body; `artifact_versions.doc_update_row` from the `xmin` of its side's head `doc_updates` row, read beside the row; `near_copy_checks.build_commit` from its stack's build; at `B` and `H`, a wake report's `event_id`, which its `source_event_id` must equal, from its own `dedupe_key` by that build's `keyedEventID` (`cmd/listener/role_keep.go`), where the two sides' dedupe keys compare under the binder (`bindKeyedWake`); `near_copy_checks.read_ms` and `related_checks.keyword_ms`, `meaning_ms` and `total_ms` as whole milliseconds from zero to the length of its own request's operation window, the harness's readings of the clock the Dispatch process reads just before the request and just after its answer, with a null stage time compared exactly; a time inside a Yjs update by the clock rule, as inside a nested JSON text, and an element's `blockId` inside one, a version 4 UUID that pmdoc mints, bound one to one as each side's generated id.
A notification's `source_event_id` and `trace_id`, but for a keyed wake report's, bind as draws of its envelope only where its `event_id` binds from a delivery row, each has `id.New`'s form and no other call or row of its side holds it, and a blob call's `Amz-Sdk-Invocation-Id` binds one to one per paired operation where it is a UUID under the call's valid signature and only one operation's attempts carry it.
A keyed wake report's `trace_id`, the one value of the report that `B`'s and `H`'s listener draws, binds as that report's draw only where its `event_id` binds by `keyedEventID` as above, both have `id.New`'s form and each side's capture holds it in that report's own copies alone, the notifications on a wake subject with its `event_id`; `W`'s listener draws each id of a wake itself, so a `W` side's wake binds by neither rule.
In a `W`-to-`B` comparison, the `trace_id` of each wake report of `W`'s form binds to that of the report of `B`'s form that reports the same thing, its first copy's subject and its payload but for its `at`, where each window holds exactly one report that reports it, both have `id.New`'s form and differ, and each side's capture holds its draw in that report's own copies alone (`bindWakeTraces`).
On `POST /api/v2/messages/{id}/deliveries` and `POST /api/v2/comments/{id}/deliveries` a Retry sends the delivery's message again under its first send's key, so a target with no entry owes the same agent wake at both sends: `W` stores a fresh report at each, and `B`'s stream keeps only the first under its one key (`agentWakeID`).
Where `B`'s window holds no wake there, `WB-15` takes out the one agent wake report, of kind `agent_message` as each build names it (`identifierAgentWakeKind`), of the delivery's target in `W`'s window, lowering `W`'s stream head by one, only where `B`'s stream held at the window's close exactly one report on `notifications.legion.wake` whose `Nats-Msg-Id` is `legion.wake.agent.<session>.agent.<session>.<idempotency key>`, built from `B`'s own delivery row and, for a comment, the mode its `comment_mentions` row records, at or below `B`'s stream head at the window's opening (`wtobWB15DeliveryRetry`).
A window in which the listener answered a send with a wake owed, a 404 `no live session` or a 200 with state `stopped` and recipient_state `gone` (`identifierSendOwesWake`), waits before its wakes settle until the stream has acknowledged the publish of each owed wake's agent report on the shared wake subject, as stored or as a duplicate, for at most `identifierOwedWakeBound` and no longer than its span's bound, and fails, named, where one is not (`awaitOwedWakes`, `identifierWakesUnacked`).
Its delta carries each wake publish of the window with the stream's reply and each stored copy of an owed wake (`WakePublishes`, `StoredWakes`), which no comparison reads.
A copy that `B`'s or `H`'s listener holds 9 s for its session's own consumer owes its wake only after the hold, so a capture waits for it after its closing snapshot, under the same hold, in a gap that must hold those wakes and nothing else, and fails naming any other row, publish, call or probe move, a second wake of one copy or an owed wake that does not come (`heldWakeGap`, `identifierWakeGapProblems`).
The gap's wakes go on the delta's `held-wake` log: `B`-to-`H` pairs them by identity and compares each whole envelope as it does the window's own wakes, `W`'s gap must be empty, and WB-29 names that `W`-to-`B` absence (`TestIdentifierCaptureGapCarriesTheHeldCopyWake`).
The delta records when the gap ended (`GapEnd`), and a time on the `held-wake` log binds from the window's start to that end, while every other log, row and access line keeps the window's own bound (`identifierGapEnd`).
An R4 case waits for the wakes of the copies its broadcast holds in a slice that its probe span leaves out, held to the same rule, and fails naming anything else the slice holds (`r4AwaitHeldWakeSlice`).
The slice reads every table, and holds the stack's own `duty_holds`, `duty_passes` and `server_processes` rows, which its processes renew on schedules of their own, to the rule a window holds them to: only a renewal of the stack's own hold, a pass of its own timer or its own heartbeat passes, and any other insert, delete, column change or holder fails, named (`r4SliceRows`, `identifierOwnRowChanges`).
So that a delivery's wake does not hang on how long its stack has run since it registered the target, a v1 delivery case registers its target again just before its window and requires the registry to read it live, and a v2 delivery case has its target reaped before its seeds (`identifierDeliveryTargetStep`).
That reap first waits until the target's consumer stands, for at most `identifierConsumerRestartBound`, since the target's relay deletes that consumer and creates it again each time it restarts it holding frames the target never answers (`identifierAwaitConsumer`).
It then rewrites the target's record at its revision with only `updated_at` moved past the listener's gone horizon, waits for the listener's own reaper to delete the record, write the resume floor and then delete the consumer, for at most `reapBound`, logs both waits and the relay's restarts on a `target-lapse` line, and requires the registry read with `include=unresponsive` to answer 404 (`lapseListenerSession`, `lapseDeliveryTarget`).
A delete advisory of the consumer before the floor is a relay restart's, and the consumer counts as deleted only where a read at the floor or at a delete advisory after it finds none (`identifierReapWatch`).
The seeds then send to the target unregistered, and the case waits for the seeded send's wake to be acknowledged before its window opens (`awaitSeededWake`).
What a request's own credential writes binds to that side's own credential.
The one `dpop_proofs` row each side's request inserted pairs with the other side's where their `htu` values are equal once every pair the binder already holds is put for its counterpart, as the raw comparison reads a string carrying bound ids, since an `htu` holds the request's path and the path can carry a generated id of each side's own; an `htu` that differs anywhere outside a bound pair names another request, and no signature pairs a proof.
The pair's `jti` values, with its `htu` values where they differ, are the row's identity, and its `expires_at` binds as the expiry of that own proof, which the capture holds it to.
A string carries a bound id where the id stands whole in it, between bytes that are no letter, digit or underscore, and a percent escape of such a byte bounds the id as the byte itself does (`identifierEmbeddedTokens`).
So the id in a path segment that escapes a ref's slashes, `dispatch:%2F%2Flens%2F<id>` in an `htu` and in a keyed write's sent path, binds through its pair, while an id right after an escaped letter or digit (`%41`) stands inside a word and binds through nothing.
The `agent_tokens` and `agent_read_tokens` rows both sides' requests changed pair by owner and name, as the fixture tokens bind, with their `id`, `prefix` and `token_hash` bound together.
A token's `last_used_at` binds as each side's own use, unchanged or moved into its own capture window, and a token row whose only change is a `last_used_at` that moved on one side alone leaves the comparison with a binding recorded: Dispatch stamps a use only where the token's earlier last use is null or more than a minute old, so each side's own earlier value decides whether its use must move it, and the capture holds each side to that rule.
A `B` or `H` process serves a token it kept from a lookup for up to 5 s with no lookup and no stamp (`identity.IdentityCacheTTL`), and a lookup that found the use not due keeps it at most a minute after that use, so a use must move only where the earlier one is more than a minute and those 5 s before the window opened (`identifierTokenUseOwed`, `identifierIdentityCacheTTL`).
That rule holds only for a request the build authenticated, which the window reads from the access lines the Dispatch processes the harness launched on its database wrote: every launch is recorded with its output (`identifierRecordLaunch`), and a window marks each output's length and the count of requests the harness had sent to the database together as it opens (`identifierAccessMarkOf`), so its lines split into those written before it opened and since (`identifierAccessLinesAround`).
The harness records every request it sends to a database's processes, right before sending it, with the time and by its User-Agent and whatever credential it carried: a direct send carries a User-Agent no other request to its database carries (`nextUserAgent`), and a request a client's proxy forwards (`famClientForward`) carries the client's own fixed User-Agent, unchanged, since the product sees it.
The lines of one User-Agent written since the window opened tie as a group to its requests, exactly one line for each request of that User-Agent in the window, after it up to the reading, or still in flight when it opened: those the harness recorded before the opening, less the lines of that User-Agent written before it (`identifierAccessCountOf`), as a client's earlier attempt held in a build on the same database writes its line only after the window opened.
Lines are waited for until each User-Agent's lines reach that count or the bound within which a sent request's own line is awaited has passed (`identifierAccessLineBound`), and the rule reads the requests and the lines of that last reading (`identifierAwaitAccessSpan`); fewer lines then, or more, fail the case naming the User-Agent, both counts and the recorded times, as does a line written before the opening that no recorded request explains, a counted request with no recorded time, and two tokens among the requests one User-Agent's lines can be, whose lines tie to neither.
Where no tied line names the token's owner, as `caller_kind` `token` with the owner as `caller` or as the `credential` `token:<owner>` a named session kept, the build never resolved the token (an anonymous line, a route it does not mount) and its `last_used_at` must not move (`identifierTokenAuthenticated`, `identifierAccessOf`).
A `B` or `H` answer to a request with a personal token names the token's `expires_at` (`Dispatch-Token-Expires`), and a keyed write stores that header with its answer; each stack notes the expiry of each fixture token's own row as it mints it (`noteTokenExpiry`), and the header and its stored copy bind where each side names the expiry of the fixture token of one name (`identifierTokenExpiryBinding`, `storedTokenExpiry`), and stay a difference otherwise.
In `W`-to-`B`, `WB-54` holds `B`'s header to the expiry of `B`'s row of the token the request's `Authorization` presented, read by the token's hash as the request is sent (`identifierSentRequest.Token`, `presentedToken`), whatever credential kind carried the token, an approval's personal token in the request's own headers included; on an answer to a request whose `Authorization` presents no personal token the header stays a difference.
The copy `B`'s `request_keys` row keeps with its answer passes under `WB-54` only as one line equal to that expiry, where `W`'s row keeps none: in a request's effects (`wtobWB54StoredRule`), in a refused write's kept row (`wtobWB54StoredLine`), and in an R4 table, where the expiry is that of the token `B`'s answer sent under the row's key presented (`wtobWB54Observation`); a replay of a key `W` kept carries the gate's expiry, since `W`'s kept headers hold none to copy over it.
An answer's `expires_at`, in a mint, an edit or a token list, binds to its own side's row (`actRowBindOwnRowTS`), and a token row the window added binds its `expires_at` to its database's own `created_at + interval '90 days'`, which the snapshot reads beside the row (`bindTokenExpiry`, `identifierTokenLifetimeEnd`).
Each role stack's GitHub stand-in serves under a random path of its own, which the URL Dispatch calls holds: a captured call keeps its request line without it (`githubtest.Path`), and the two stacks' own paths bind one to one as a value each run draws, so a stored or answered text that names its own stand-in binds through the pair (`identifierBindStandInPaths`); an own path on one side alone fails by name.
An R4 stack's Dispatch reaches its stand-in only through a front, a prepared stack its case's one front (`r4CaseGitHubFrontOf`) and a native stack a front of its own (`r4StartGitHubFront`), which adds the own path only on its hop to the stand-in, so the R4 comparison binds no own path and fails by name where any text of an observation holds the own path of a stand-in the process has served (`identifierR4OwnPathDifferences`, `githubtest.OwnPaths`).
An R4 observation keeps on each native listener registration's answer the request it answered (`r4ListenerSubscribeSent`), so the compatibility list sees its route.
A scheduled architecture pass logs one line for each enabled source and one as it finishes, each naming the pass by its `pass_at`, wherever its tick falls in its process's stream; an R4 observation keeps those lines of a stream in the stream's `|scheduled-pass` stream, each with its process's life from its output's first line to its read (`identifierSplitScheduledPasses`), and they pair by message, project, repo and order, each `pass_at` and time inside its own process's life and the `pass_at`s bound one to one; a line one side lacks, a time outside its process's life, and a `pass_at` that pairs one pass with two fail by name (`compareScheduledPasses`).
A token table the token-use rule leaves with no row leaves the comparison too, as a window's end leaves out a table with no changed row, so the other side's window, which changed no row of that table, holds no such table to compare.
An `events.next_attempt_at` the window wrote as it backed off the event, or a `comment_fallback_copies.next_attempt_at` the fallback pass wrote as it backed off the copy, raising its `attempt_count`, binds on each side as its own write time, which the clock rule holds inside that side's window, plus its build's back-off of the row's own attempt, `retry.Delay`, one second doubled per attempt up to five minutes with no jitter, the same at `W`, `B` and `H` (`identifierOutboxBackoff`, `identifierBackedOffTables`).
A `write_suggestions.suggested_id` of a row the window added binds, where its case names on each side the items the related-item check ranks level (`LevelSuggestions`), only as each side's least id of its own items: the check orders its rows of one kind by `own`, `r`, `updated_at` and then `id`, and an issue comment's `updated_at` is its issue's (`bindLevelSuggestion`).
A `route_roster.expires_at` the window wrote binds on each side as its own write time plus the TTL its side's settings give (`bindRosterExpiry`): an answered row's own `sent_at`, which must lie in the window, plus `DISPATCH_TEST_ROUTE_ROSTER_TTL`, or the build's 5 s where the settings name none, exactly; a silence's write time, which the row does not keep and which must lie in the window, plus the fixed 5 s silence TTL.
A `document_edit_notices.due_at` the window wrote binds on each side as its own write time, which must lie in the window, plus the quiet its side's settings give (`bindEditNoticeDue`): `DISPATCH_TEST_EDIT_NOTICE_QUIET`, or the build's 30 s where the settings name none, the same at `W`, `B` and `H`; a null `due_at`, a held notice's, and one the window left as it found it compare as any column does.
A `github_rate_limits.until` the window moved binds, where its case names the Retry-After its stand-in answered on each side (`RateLimitWaits`), as that row's own `updated_at` plus that wait, exactly, on each side, since the ledger writes both from one `now()` (`bindRateLimitUntil`); `response/workflow-page-rate-limit-429` names its 60 s.
A listing of a workflow's runs binds the `created=<since>..<until>` range its query, raw query and request URI carry to each side's own code (`bindRunsListing`): `until` is the clock, cut to the second, in the window and no later than the time the side's GitHub front received the call (`received_at`, which the front keeps and the clock rule binds), and `since` is `until` less 72 days for a sweep, `until` less 7 days for the watermark's floor, or, for a process's first recent listing, the pass's start less the period and an hour, that start in the window and no later than `until`; both sides' ranges must be of one form, and every other byte compares exactly.
Each rule reads the settings each side's stack ran with, which its case records on the window (`Settings`, `r4PreparedWindowSettings`) and every request capture records from its stack's own (`finishInventoryEffectCapture`), and binds only where both windows carry them.
A time a native `github/` case gives as GitHub's, a run's time its stand-in answers or a seeded pull request's, cut to the second (`r4NativeGitHubStandIn.fixture`), binds in a window's row to the other side's time of the same name, both from before the window (`r4NativeBindFixtureTimes`); any other time there stays held to its window.
A `people` row whose change on its side holds a sign-in refresh that passed that side's check (`identifierSignInRefreshesOf`, carried on the delta) is compared without its `refresh_token` and `confirmed_at`, and so is the other side's row of the same person where it leaves the two unchanged: Dispatch refreshes a person's confirmation on a cookie request once that side's own `confirmed_at`, set by its own stack's sign-in and refreshes, is an hour old on its own database's clock (`identity.Membership.Confirm`), so each side refreshes at times of its own.
Every other column of such a row stays compared, and a row whose change is then nothing leaves the comparison with a binding recorded (`leaveOutSignInRefreshes`).
An `events.owed_seq` a window wrote is judged on its own side and then left out of the cross-side comparison (`judgeOwedSeqs`): the outbox's batch record writes the owner's `last_seq` that the batch read, only while the event is unpublished and under the outbox's hold (`outbox/publisher.go`, the same statement at `W`, `B` and `H`), so the value follows when the batch ran; on each side it must be null, or lie between the event's own `seq`, which its append writes as its owner's `last_seq` (`events/broker.go`), and its owner's `last_seq` after the window (`OwnerSeqs`, carried on the delta), and a value outside them fails though the sides agree.
The owner's `last_seq` after the window is the after snapshot's row of the owner, or, for an artifact or a project whose table the snapshot reads no rows of, the `artifacts.last_seq` or `projects.last_seq` the capture reads by the owner's key beside its rows (`identifierReadOwnerSeqs`); a value whose owner's `last_seq` the capture does not hold fails.
Every other column of such a row stays compared, a row whose change is then nothing leaves the comparison with a binding recorded, and only an event that names no owner, which has no bounds, is compared whole.
It adds no R4 permission to the request effects and no effect exemption, and every other value difference stays a difference.
A counter column, which its writer moves by an amount from the value it finds (`identifierCounterColumns`: `search_coverage_counts.items`, `search_term_totals.items`, `search_term_stats.ndoc`, `projects.next_number`, `comment_watermarks.seq`, `user_threads.version`, and `embeddings.attempt_count` and `confirmed_failures`), compares by its change in the window, an added row counting from zero; the row's other columns compare by value after the window, and its image before the window, each side's own history, is not compared.
A transaction id or snapshot (`identifierXidColumns`: the `xid` of `question_document_revisions`, `question_owner_revisions`, `question_project_revisions`, `question_version_revisions` and `search_term_queue`, and `search_term_totals.snapshot`) is not compared across sides: each capture reads `pg_current_snapshot()` as its snapshot begins and as it ends, and a value the window wrote must be a transaction that started after its side's before snapshot and committed by its after snapshot, a value the request found one committed before the window.
`search_coverage_issues.inputs` binds by its parts: the issue's `created_at`, written as seconds since the epoch, is a time and binds by the clock rule; the embedding's and the spec version's `xmin` bind by that transaction rule; their ids are equal or bound; the content hash and the title are equal.
A row of a table with no primary key is keyed by the SHA-256 of its decoded columns, which the comparison recomputes from each side's row, failing a key that is not its row's; such rows pair one to one by their columns once each side's own transaction values are set aside, so two rows of one side that differ only by such a value tie, and a tie or a row that matches none fails; each sequence or id number such a row holds, as `comment_list_marks.seq`, binds pairwise as a keyed row's key does.
Rows of one side alike once every generated value is set aside that each hold a distinct `seq` pair in that order (`identifierSortKeylessBySeq`): a reply writes two `comment_list_marks`, its own and the one of the comment it answers, which stand in the order its transaction's triggers raised them, and a pairing whose order disagrees with the comment ids the binder holds fails at those ids.
A `comment_list_marks` row a window deleted, its image before the window alone, pairs instead by the table's unique index, its list's issue key or document id and its comment id, each as the binder pairs it or, paired on neither side, as itself (`identifierKeylessUniqueIndexes`, `store/migrations/20261213074229_comment_list_marks.up.sql:49-50` at `B` and `H`): its seq is its own side's history, the value its comment's last write before the window raised the list to, which binds one to one, and a deleted mark whose comment the binder pairs with another comment, or with none, pairs with no row and fails.
A keyed row whose key column holds a decimal integer, a number its table draws from a sequence of its own, binds its key pair one to one within that table and column, whatever pair of another kind holds the same number (`identifierIDBinder.keys`): a message delete's `meaning_vectors_owner_repairs` and `post_body_history` rows can hold the same number on each side, and a `search_term_queue` row the number of the request's own event.
A column that names that table's id, as `event_id` and `source_event` name an `events.id`, takes the same pair as a key part and as a value; a uuid or text key keeps one pair per value across every table.
A keyed row whose every key part is a number its database draws for its own rows (`identifierGeneratedKey`: `graph_tuples.seq`, `events.id`) pairs by its contents before its key is read as it stands, and a pair the binder holds wins over an equal key on the other side (`resolveR4RightRowKey`): two stacks draw those numbers apart, so after a lone-CR form `B` accepts and `H` refuses, `B`'s seq for one tuple can be `H`'s seq for another.
Two rows the contents pair whose keys are equal are recorded as a row pair; a row the contents pair with none keeps its own key, and each of its columns that differs, or the row where no key names one, is a difference.
In a `W`-to-`B` or a `W`-to-`H` comparison, an `events` row pairs with the other side's where the two differ only by members an entry of the `W`-to-`B` compatibility list names (`identifierWToBListedMembers`: `WB-10a`'s `published_destinations`, `WB-12d`'s `actor.act.session` and `payload.by.act.session`, `WB-12e`'s `actor`, `notify` and `payload.by`, `WB-16`'s `payload.needs`, `WB-17`'s `payload.rank_revision`, `WB-34`'s `payload.rank_order` and `WB-35`'s `payload.visibility`), so its `events.id` binds and the notifications that carry it bind through it; a row that differs by any other member pairs with no row.
In a `W`-to-`H` comparison the scope rule keeps a listed member whose value holds one of the case's lone-CR identifiers (`identifierLoneCRHeld`), so such a row pairs only where that member is equal too.
`WB-19`'s `artifact_versions.renderer_version` pairs version rows the same way, and its `text_trees.version` key column pairs a tree of version 8 on `W` with the same tree of version 10 on `B`.
Pairing permits no difference: each listed member that differs stays a difference for its entry to judge.
An entry also gives path rules, which judge a value at each location their pattern matches (one `[*]` matches one bracket of any content) in answer bodies, stored rows, calls and log lines, and take-outs, which remove the exact rows, calls, log lines or tables only one side holds, or only the named attributes of such log lines, and lower that side's counters by the same amount; a path rule that matches nothing, or a take-out that cannot account for its items exactly, is a difference naming the entry.
`legion_reads` compares as a table with no primary key (`identifierKeylessComparedTables`), its rows pairing one to one by their columns: one settings wake reads every configured project at once, and each side numbers the reads in the order they finish, so an equal id names no same read.
A column holding the build that wrote its row (`near_copy_checks.build_commit`, `issue_facts_computed.computed_build`, and in a `W`-to-`B` comparison `server_build_announcements.commit`) is never compared across sides: on each side it must be the commit that side's `/healthz` reports, and that commit must be the one the harness built for the side (`BuiltCommit`).
Where both answers name the processes serving their databases (`identifierObservedAnswer.FactsPasses`, which `mixed-build` fills from each process's own log, `famMiscFactsProcesses`), a window's `issue_facts_computed.computed_build` binds instead to the `/healthz` commit of the one process whose own log records one or more Legion facts passes inside that window (`dispatch duty: leased pass ran`, `lease=legion-facts`), where no other process serving that database records any and that commit is the one the harness built the process from (`identifierFactsPassBuild`): every `B` and `H` process runs the facts consumer, whichever takes its lease runs a pass, and the pass records its own process's build.
The binding settles only which process the value names: the two sides' counts of passes in their windows compare exactly, and a difference between them fails the case by name.
Two processes with passes, no pass, a value of a process with no pass in the window, a value that is no serving process's `/healthz` commit, and a `/healthz` commit that is not the built one each fail by name; every other column of the row compares as before.
Each compared `mixed-build` case logs, for each process serving each side's database, the facts passes and the intake's whole reads its own log records inside that side's window (`famMiscFactsLines`), so each pass is named with what woke it.
A `search_text_versions_spec` row's `fill_token` must be its own side's `search_text_versions_fill.token`, read by the snapshot that read the row; it is not compared across sides, and spec rows pair by their other columns.
A `legion_event_cursors.read_holder` and its `read_holds` are each side's own: no holder with 0, or a hand-back the side's own Dispatch log names for the row's project as the intake's held line (`streamSeq` and `handBack`), before the window for the image before it and inside the window for a holder the window wrote; a row holds a read on both sides or on neither.
Table storage is compared through row columns, not digest equality.
Stored `request_keys.response` and JSON payloads retain exact raw bytes beside their semantic JSON view.
The raw comparison permits only canonical scalar substitutions explained by already verified ID and timestamp bindings; whitespace, escape spelling, object ordering and trailing bytes otherwise remain exact.
A JSON text a string carries at a location an R4 permission names is held to that permission alone, as every other permitted value is (`nestedJSON`).
Private `private-request-effects-<case-hash>-<comparison>.json` files retain the paired compact effects and binding audit with mode `0600`.
They can contain synthetic credentials and fixture values; only protected digests and classes appear in public records.
Uncollected dimensions remain in `uncompared_areas`, and so do an R4 observation's unobserved logs; an answer comparison is not held to logs (`not_required_areas`).
Missing probes, partial body reads, query decoding failures and notification-read failures remain explicitly unexamined.
If collection cannot quiesce, read a snapshot or derive a delta, effects stay unexamined rather than equal: the case lists the side (the comparison's role, `W`, `B` or `H`, a `same-stack` comparison's `baseline` or `variant`, or a `b-on-h-database` comparison's `B-own` or `B-shared`), stage and error SHA-256 in `unexamined_areas`.
The error text itself, which can hold an identifier, is kept only in the private stores: beside the failed side's answer in the private answer store (`effects_error`), and as that side's `FailureError` in the comparison's private effects file where the difference inventory writes one.
A failed collection (a capture stage, an outbound body or query read, or the private effects write) is also a difference of its own, `kind=unexamined-effect` at `effect:<area>`, naming its side and stage, so it fails the case outside collect mode and is recorded in collect mode; a dimension the harness never collects (`not-collected`) stays an uncompared area alone.
Full snapshots and their probe closures live for one request only; `W` retains only its compact request delta until the form's `refusal-build` case has made its `W`-to-`B` and `W`-to-`H` comparisons, then releases it.
The process holds the real `block-index` duty lease with its other idle-duty leases, waiting out any active pass before fixture writes: the periodic object-node fill must not materialize older fixtures' graph nodes and tuples inside a later request's effect window.
No table, row or column is excluded.
The table guard holds each capture window as it holds every other ([Storage a case compares](#storage-a-case-compares)): a table outside the compared set that changed in the window fails the case, and is recorded with the comparator `table-guard`.
An uncompared area is never evidence of no difference, even when the answers compare equal and the case has no difference records.
`warning-build` runs `W` alone, so its cases are listed as not compared and point at the `refusal-build` case of the same form.

- `differences.jsonl` holds one record per unexplained `W`-to-`B` difference, plus each `B`-to-`H` difference for a NATS notification that pairs with no call on the other side or has an event id of no source's form: `case_id`, `mode`, `compat_list`, `comparison` (its number within the case and mode), `comparator` (`answers`, `r4-observations` or `table-guard`), `area` (`status`, `header`, `body`, `table`, `log`, `storage`, `effect`, `answer`, `paired-get`), `kind`, `location` and `location_group`, a fixed `detail`, `left` and `right` (`W` and `B`, or `B` and `H`), `message_sha256`, and for a `compat-rule` record its `message`.
  Each side gives `observed`, `present`, `type` and a `class`: `absent`, `literal` (an exact value such as `[]`, `null`, a count, an error code, an enum word, an event name, or a header token list, printed in `literal`), `generated` (a bound ID, timestamp, digest or ETag), `fixture-bound` (a lone-CR slot or a registered fixture value), `text`, or `structure`.
  A side that is not `literal` prints only its `length`, a 16-hex `sha256` and, for an object with plain member names, its `keys`.
  A side that holds one whole NATS call also has `nats`: its `subject`, `stream`, `sequence`, `msg_id` from `Nats-Msg-Id`, and the envelope's `event_id` and `dedupe_key`.
  A name holding a protected value or a carriage return, or using characters outside NATS names, gives only its `length` and `sha256`.
  A location keeps schema words, replaces each row key and each segment that is not a plain schema word by `#<sha256 prefix>`, and its `location_group` also folds array indexes, so records of many cases group.
  A compatibility-list rule that did not hold is recorded as `kind=compat-rule` naming its entry (such as `WB-10a`), with its location, its message digest and its message's text, `message`, in which each word holding a lone CR, raw or escaped, or a protected value is replaced by `#` and a 12-hex SHA-256 prefix of the word (`messageTextLocked`), so no rule failure is read by its digest alone.
  Any other difference no check describes structurally is recorded as `kind=unclassified`, with its location and message digest only.
  A table guard finding has `mode` `before-after`, `comparison` 0, `area` `storage`, `kind` `unlisted-table` and `location` `storage:<table>`, and its `left` and `right` are the table's rows before and after the window (roles `before` and `after`, `absent` for a table created or dropped in it); it counts among its case's and the summary's `unexplained_differences`.

- `comparisons.jsonl` holds one record per comparison, written as the comparison ends: `case_id`, `mode`, `comparison` (its number among the case's comparisons of that mode, so a `W`-to-`B` record's `case_id` and `comparison` are those of its `differences.jsonl` records), `control`, `comparator` (`answers` or `r4-observations`), `label`, `compared_areas`, `uncompared_areas`, `not_required_areas` and `bindings`.
  `mode` is `w-to-b`, `b-to-h`, `w-to-h` (`W` against `H`, or production's `P`), `same-stack` (two answers one stack gave, its `baseline` and its `variant`), or `b-on-h-database` (`B` on a database only `B` migrated, `B-own`, against `B` on the database it serves beside `H`, `B-shared`).
  A read case's clean and CR reads of one stack are compared in `same-stack` (`actRowObserveRead`), `claim-title/historical-replay` compares the `W` producer's replays with `H`'s in `w-to-h` and the `B` producer's in `b-to-h`, and each `mixed-build` case compares its two `B` answers in `b-on-h-database`.
  `label` is the compatibility-list case the comparison asked for, or else the case ID its case was given last before the comparison (`identifierInventoryLabel`): a family's own, or a `refusal-build` case's `<id>/<form>`, the case its `W`-to-`B` and `W`-to-`H` comparisons ask the list for, so its `B`-to-`H` comparison carries it too; it is `""` where the comparison has neither.
  The base areas are `status`, `headers`, `body`, `storage`, `effects`, `logs`, `probes` and `tables`, and `compared_areas` is each base area the comparison neither lists in `uncompared_areas` nor holds in `not_required_areas`.
  `uncompared_areas` is every area the comparison left out that it is held to: base areas, and explicit missing dimensions such as `listener.payload`, `nats.data`, `agent-stream.data` or `private-effects`, none of which is part of a base area or ever counts as compared.
  A comparison compares logs only where it names log lines, as an R4 observation's covered producers' are; an answer comparison reads general Dispatch log lines only for leak scans and warning counts, so it holds `logs` in `not_required_areas`, which no count of uncompared areas includes.
  An answer's request effects, observed on both sides, compare its rows, probes and calls, so they cover its `storage` and `effects` in an R4 comparison as in an answer comparison.
  Status, headers and body are compared only where an answer both sides hold is an HTTP answer: an answer whose status is 0 holds a request window alone (`r4ObserveWindow`), since no stack's `net/http` server sends a status below 100 (`identifierAnswerHoldsHTTP`).
  `bindings` lists each binding the comparison applied once, by its `kind`, `source` and `path`, an R4 take-out among them as `compat` with its entry and source, and each holds no value: a row key, a word that is no plain name, a request path or a protected value becomes `#<sha256 prefix>`.
  A comparison its configuration refuses before it compares anything (`W`-to-`B` list rules in `B`-to-`H`, `same-stack` or `b-on-h-database`, R4 permitted transformations in `W`-to-`B`) lists every area it is held to in `uncompared_areas` and none in `compared_areas`, and its refusal stays a difference that fails the case; an R4 answer whose own configuration is refused leaves every area an answer holds uncompared for the whole observation.
  A comparator control, a corrupted copy the comparison must find different (`r4NativeLogControls`, `r4OutputsLogControls`, `verifyR4APIHostComparatorCorruptions`, and the reply and publish-attempt controls of `identifier_refusals_r4_native_reply_e2e_test.go`), has `control` true and its `comparison` numbered among its case's controls of that mode; it is no comparison of its mode, so it adds to no comparison count, compared area or difference count, and none of its differences is recorded in `differences.jsonl`.

- `cases.jsonl` holds one record per case: `compared` (with `w_to_b_comparisons` and `unexplained_differences`) or `not-compared` with a `reason`: `not-built-at-head`, `unreachable-entry`, `did-not-run`, `ran-only-in-warning-build` (a `warning-build` form no `refusal-build` case ran), `w-answer-not-observed` (a `refusal-build` case whose form `warning-build` stored no answer for), `no-b-in-mode` (production, which compares `W` with `P` and runs no `B`), `failed-before-comparison` (a case that failed having made no comparison of any mode and recorded no `mixed-build` outcome, with its last step and any reason it named, which this reason takes the place of), `skipped`, `w-to-b-comparisons-compared-no-area` (a case none of whose `W`-to-`B` comparisons compared a base area), or `no-w-to-b-comparison-in-case` (with why, such as `warning-build` cases that run `W` alone, or a `mixed-build` case, which compares `B` with `B`).
  A test whose subtests are cases is not listed itself unless it made a comparison of its own, recorded a `mixed-build` outcome, or failed with no case under it failed, as a `mixed-build` entry does whose `w-seed` case runs under its name.
  A case is `compared` only where one of its `W`-to-`B` comparisons compared a base area.
  A case that made a `W`-to-`B` comparison lists `compared_areas`, each base area one of those comparisons compared, and its sorted `uncompared_areas`, each area one of them left out and none of them compared; since no comparison compares a missing dimension, each one any of them left out stays listed.
  Areas include `status`, `headers`, `body`, `storage`, `tables`, `logs`, `probes`, `effects` and explicit missing dimensions such as `listener.payload`, `nats.data` or `agent-stream.data`.
  An answer comparator without request-effect observations cannot compare tables, logs, or probes; an R4 comparator can, but reports each area missing observations on either side.
  A nil storage/effect snapshot or table/log/probe map means unobserved; an explicitly supplied empty map means an observed empty set.
  So a case whose logs-only comparison and answers-only comparison each compared what the other left out lists neither area, and a case that compared every area has no `uncompared_areas` field.
  A case that made a comparison of another mode also holds `modes`, by mode, each with its `comparisons`, `differences`, `compared_areas`, `uncompared_areas` and `unexamined_areas`, counted over that mode's comparisons alone as the case's own field of the same name is over its `W`-to-`B` ones, and a case that ran a comparator control holds `controls_by_mode`, its controls counted by mode.
  `differences` counts the differences of every comparison of that mode the case made; only the `B`-to-`H` notification records above go to `differences.jsonl`, and none is counted among `unexplained_differences` or difference groups.
  The inventory changes no verdict of theirs.
  A `mixed-build` case that reached its prior-state check also holds `mixed_build`: its `entry`, its `outcome`, `compared`, and where its databases held rows differently its `class`, `differing_rows_by_class`, its first 50 differing `rows`, each with its `table`, `key_sha256`, `side`, `class` and `reasons`, and any `unread_sides`; and its `selection`: the census's `census_base_commit`, the route's `sites`, and by side its `fixpoint_rounds` and `fixpoint_values`, the rows a whole-table read alone held counted by table (`whole_tables`), and every other held row with its `reasons`.
  Such a record counts its differing rows by the strongest read that held each, `differing_rows_by_hold` (`famMiscHoldOf`): `own` (its seed or its own writes), `token use` (a builder's use of a token), `continuation` (a step's background work), `count state` (a state row the binding pass holds for the count it derives, `famMiscCountStateReason`), `keyed` (a keyed, matched or conflict read, the viewer or `PersonClause`'s answers), `whole` (a classified whole-table read) or `unclassified` (a read the census could not classify, or of a route it does not hold).

- `summary.json`, written after every subtest and cleanup ends, holds the run's mode and commits, the comparison, difference and case counts, the not-compared counts by reason, every difference group with its count, case count and first 50 case IDs, and the SHA-256 of each JSONL file.
  Over the cases that made a `W`-to-`B` comparison it counts `cases_with_uncompared_areas`, `cases_by_uncompared_area` (each case once per area it lists) and `cases_by_area_compared` (each case once per base area one of its comparisons compared), and over `W`-to-`B` comparisons `comparisons_by_uncompared_area` (each comparison once per area it left out) and `comparisons_without_label` (each one whose `label` is `""`).
  `modes` holds the same counts for `b-to-h`, `w-to-h`, `same-stack` and `b-on-h-database` comparisons and the cases that made one, beside their `comparisons`, `differences` and `cases`, and `controls_by_mode` counts the comparator controls of each mode apart from all of them.
  `mixed_build` counts the run's `mixed-build` cases, each compared, in `cases_compared`, and each inventory entry's in `entries`; a shard's summary counts that shard's cases, and `modes` counts their `b-on-h-database` comparisons and differences.
  `failed_before_comparison_by_family` counts the `failed-before-comparison` cases by family, the live test's subtest each runs under, such as `mixed-build` or `r4`; no count of a family it names is complete (`TestIdentifierInventoryCountsCasesThatFailBeforeComparison`).
  `compat_rule_failures` lists each text a compatibility-list rule failed with: its `rule`, `message_sha256`, `message`, `count` of records, `case_count`, first 50 `cases` and `cases_by_family` (`TestIdentifierInventoryListsEachCompatRuleFailureWithItsText`).
  The wrapper prints every one of these counts, the families not complete with their counts, and one line for each compat-rule failure with its rule, digest, records, cases, cases by family and text, as the live test's own log does; its `mixed-build` line counts that family's cases that failed before comparison and says it is not complete where any did.
  A run stopped before its last cleanup has no summary; each JSONL file keeps every record written before the stop.

No record prints a compared value other than an exact literal, and the comparator self-test (`TestIdentifierComparisonsRejectUnexplainedValues/difference-inventory-records-without-protected-values`) runs the layered scanner over every record file.

## Private answers

`IDENTIFIER_REFUSALS_PRIVATE_ANSWERS=<absolute dir>` keeps every comparison's answers byte for byte, in every mode, apart from the difference inventory, whose records keep digests alone and whose switch turns on collection.
The wrapper sets it to `<IDENTIFIER_REFUSALS_EVIDENCE_DIR>/private-answers` whenever the evidence directory is set, and complete mode refuses to run without one.
Each comparison `compareIdentifierAnswers`, `compareR4Observations`, `compareR4WToB`, `compareR4BToH` or `compareR4Triple` makes writes `private-answers-<sha256(case id)[:16]>-<mode>-<n>.json`, mode `0600`, where `<mode>` is `w-to-b`, `b-to-h`, `w-to-h`, `same-stack` or `b-on-h-database` and `<n>` counts the case's comparisons of that mode.
The case is the one the difference inventory attributes the comparison to, so a `w-to-b` file's `case_id` and `comparison` are those of its `differences.jsonl` records and of its `private-request-effects-<case-hash>-<n>.json` file.
A file holds `case_id`, `mode`, `comparison`, `comparator` (`answers` or `r4-observations`), and for `left` and `right` the side's `role` and its `answers` by name (`answer`, or each R4 answer's own name): `method`, `status`, every header with each name's values in order, `transfer_encoding`, the `body` bytes in base64, so a lone CR, a line feed and a byte that is not UTF-8 survive, `window`, `build_commit`, the request the side sent (`sent`) where the harness kept it, a `HEAD`'s `paired_get` in the same form, and where the answer carries request effects (an R4 window's included), its `calls` by call log as captured, each byte member (a payload's `raw`, `raw_query`, `request_uri`) in base64, and its `tables`, each row as its request found and left it.
The difference inventory's private request effects keep a `W`-to-`B` comparison's rows alone, so `tables` is the only record of `H`'s rows.
A comparison whose answers the store cannot write differs (`kind=private-answers`), so a run never lacks the record of a comparison it made.
The files hold fixture values and synthetic credentials, and stay in the evidence directory, never in a public record.
Each `W` stack's stop keeps the whole stderr of each of its processes, a relaunch's replaced ones and the legacy `W` seeding's among them, in `private-stderr-<role>-<n>.log`, mode `0600`, so a registry row a later window prunes names the process that registered it.
The keyed seeder keeps the stderr of the `W` process it kills the same way, in `private-stderr-W-aux-abandoned-status-change-<n>.log`.
Each native listener keeps its whole output, scanned as [Synthetic evidence output format](#synthetic-evidence-output-format) says, in `private-stderr-listener-<label>-<n>.log` once the test that started it has ended, where `<label>` is its stack's role or an R4 stack's own name, so a listener that stopped answering leaves its log.
`TestIdentifierComparisonsRejectUnexplainedValues/difference-inventory-records-without-protected-values/private-answers-keep-every-comparison's-answers-byte-for-byte` and `.../private-store-keeps-each-w-process's-whole-stderr` read them back.

## Recovery exercise

`dispatch-identifier-refusals-recovery.sh` runs from a checkout of the reviewed head `H` once `H` is pushed.
Its harness fetches `H` and the warning release `W` (`6cece6d2631cdcae657df24b08c873a9acc6e08d`) by commit from GitHub, builds each one's `cmd/dispatch`, and records each binary's `go version -m` and SHA-256.
It never builds, copies or extracts the recovery image's executable.

The Job's one pod holds four containers on one loopback network:

- `postgres`: the pinned `pgvector-textsearch` image, started with the command line that `.github/scripts/postgres-service-settings.sh --command` prints, as every CI Postgres service is.

- `recovery-dispatch`: the recovery image with its own user and environment.
  Its command waits for the harness, then runs `envoy-dispatch versions` and `envoy-dispatch` against the isolated database, with header identity, NATS disabled and no `DISPATCH_TEST_*` setting.

- `harness`: the pinned Bun image with the Go toolchain, which runs the test.

- `go-toolchain`: copies the pinned Go toolchain for the harness.

The test seeds one isolated database (`storetest.Empty`), which it drops at its end:

- `W` writes legacy keys: an object answer (an issue create whose label holds a lone CR, which `W` accepts and stores), a 204, an array, two recovery keys (an upload whose name holds a lone CR, and a comment), a re-read and an abandoned status change.

- `H` migrates the same database, and the test asserts that every `W` request key row and stored identifier is unchanged.
  `H` then writes object, 204 and array keys under each `Prefer` setting, recovery, re-read and finished status-change keys, and an abandoned status change.
  Current `H` stores bare 204 and array answers, with recipient metadata in the private space-bearing stored-successor header, rather than a canonical public envelope.
  Preferred responses are negotiated from that stored value.
  The wire-answer migration repairs older canonical rows; that independent migration is not an identifier or R4 exception.
  Each first object answer of `H`, and of the image, holds exactly the members its stored rows give it: an issue create's answer also holds `needs` and `rank_revision` (the issue's delivery-rank revision, 0 for an issue with no revision row), which `W`'s does not.
  The finished status change's table guard spans the request and the settle after it, and leaves out, beside the tables the case compares, those an accepted status change writes (`recoveryStatusChangeWrites`): its route's, and those of the system comments it leaves, their references, nodes and tuples included.

- Before `H` stops, and before every window of `H` and of the image opens (`recoveryOpenWindow`), the test waits, up to 155 s, until no loop that runs under no lease the test holds owes work a later pass of it would take up (`recoveryOwedWork`): no document edit notice due, no event past the suggestion outcome cursor and no suggestion not swept, no registry row that the prune would delete within a minute, no meaning-vector owner repair queued, no comment or message delivery attempt still pending, no event, observation or delivery change past the Legion facts cursors, no check state mark due (`check_states_owed`, which only `H`'s check states settler deletes), no row of `doc_compaction_owed`, `reference_excerpt_owed`, `reference_excerpt_backoff`, the `refs_*_forms_owed` queues or `delivery_changes_pending`, and no pass of the display tree fill at `H`'s display tree version left to run ([The display tree fill](#the-display-tree-fill)).
  The bound covers an edit notice's 30 s quiet and the suggestion outcome sweep, which judges an event or a suggestion only once it is a minute old, in passes at least a minute apart; a timeout names each work and how many rows it still owes, and fails the window before its request.
  So no such pass can write inside a window, or at the image's startup, for work an earlier request left.
  Before `H` stops, its background passes then settle.
  Once `H` has stopped, the test waits, up to 20 s, until no registry row is live (a heartbeat within 15 s, `processes.LiveWindow`), naming each row still live on a timeout: the rows of the processes the seeds kill stay, and a live row of another build would make the image's Legion facts pass stamp a roll.
  It then reads every table of schema `public` in one read-only repeatable-read transaction: every row, in primary key order, with a value over 4096 bytes kept as its digest, and the schema (each column's type, not null, default, identity and generation, and each constraint, index and trigger), with the database's `now()`.
  A partitioned table's rows are read through it, each with the name of the partition that holds it as its column `tableoid`, and a partition is read for its schema alone (`recoveryReadStartupTable`).
  The partitions of `text_trees` are read too, by the store's own reader (`store.TextTreePartitions`), each with its bound and the keys of its rows (`recoveryReadTreePartitions`).

- The recovery container runs `versions` once against that database; it reads `schema_migrations` and migrates nothing.
  A nonzero exit, or a `/healthz` commit other than `--recovery-commit`, fails the run.

- Once the image serves and its first background passes have settled, before the first recovery request, the test reads every table again (`recoveryJudgeStartup`).
  Every table must keep its schema exactly: no column, constraint, index or trigger added, removed or redefined.
  Every table must keep its rows but for what the image's boot code writes whatever the database holds (`recoveryStartupAllowances`): its `schema_migrations` rows, its own registry rows and the prune of registry rows whose heartbeat is over ten minutes old, the keyword fill's hold, passes of leases the test does not hold, its display tree build, dashboard build and build announcement, the stamps of its Legion facts pass, and the keyword fill's cursor row.
  Of `issue_facts_cursor`, only each row's `updated_at` and the `at` of `legion_observations_ahead` may move, forward and to a time between the two readings; no position and no other `at` may.
  Of `search_text_versions_fill`, only `holder` may change, to the holder of the keyword fill's hold, `reach` may move forward to no later than a second before the second reading, and `updated_at` forward to a time between the readings; `event_id`, `event_at`, `rules` and `token` may not.
  Each other table, each table the exercise compares among them, must keep every row.
  `schema_migrations` must gain exactly the migrations that the selection record's expectation names ([The selection record](#the-selection-record)).
  A difference fails the run, naming the table and the first refused row by its key's values, hashed where they are text, and the columns that changed.
  A table the image's startup creates fails it but for the tables that expectation names as `recovery_only`, a meaning vector partition that the image makes for a project that lacks one, and the partition of `text_trees` that its boot makes for its own display tree version (`recoveryStartupOwnTreePartition`), which are recorded and not compared.
  Each row the image stores in that partition is a row of `text_trees`, judged as every row it writes there is.
  A table the startup drops fails it by name, and so does each row of a dropped partition of `text_trees`, which `text_trees` no longer holds, but in the `forced-retention` case ([The display tree fill](#the-display-tree-fill)); a partition of `text_trees` whose bound changes fails it as well.

The `W` and `H` processes whose answers the image replays run without `DISPATCH_TEST_HOOKS`.
Only the second process that each abandoned status change starts, and kills after its first step, runs with it, because only then does `writeIssue` name the transaction that the seed waits to see queued behind its row lock.

Against the recovery image the test asserts:

- Each replay of each `W` and `H` key, with no `Prefer`, with `return=minimal` and with the recipients preference, so with a preference change on retry: exact status, headers and body bytes, trailing newline included.
  It compares against the stored answer, or against `H`'s own replay for the routes that rebuild their answer from the resource (the comment, the re-read and the finished status change).
  Date presence and buffered HTTP/1.1 Content-Length or chunked transfer encoding are checked independently from the expected body, not copied from the observed answer.

- Each replay writes nothing: the `captureEffectSnapshot` row digests of its default tables and of `artifacts`, `artifact_versions`, `comments`, `asks`, `ask_followers` and `architecture_sources` are equal before and after it, and no other table of schema `public` changes (the table guard, [Storage a case compares](#storage-a-case-compares)).

- Fresh object, 204 and array writes are each written once and replayed under every preference.

- Each abandoned status change resumes once, preserving existing step rows and key identity while adding exactly one attempt and one step.
  The full ordered changed entries, issue snapshots, moved values and recipient event values follow the pre-call sequence and independently read source events.
  Exactly two linked system comments and the expected ordered events are added, and later replays add none.
  Its table guard is the finished status change's.

- A fresh lone-CR label write is accepted and stored byte for byte, with one warning in the recovery log that does not hold the value.

- Historical identity: each request key row that the exercise does not resume, and each stored lone-CR identifier, is byte for byte what it was after `H`, and reads return the exact spellings.

- Negative controls reject changed or missing Date, length and transfer encoding, dropped bytes, leaked private headers, absent or non-null envelope values, unknown members, changed recipient and status-entry values, missing evidence, duplicate effects and a nonzero versions exit.
  The startup check's controls reject a changed, added or deleted row, an added or redefined column, an added trigger, a dropped table or the nullable `success_held_until` column added at the startup, and a migration more than the expectation's, one fewer or one recorded before gone.
  They reject a dropped partition of `text_trees` with its rows, a partition of another version than the image's, a changed partition bound, a tree moved to another partition and a tree added; they accept the partition of the image's own version, and judge a tree stored in it as a row of `text_trees`.
  They refuse a selection record that selects another commit, one with no `startup_expectation`, and one whose expectation lacks its `migrations` or its `recovery_only` list, and judge the startup by the expectation read from a record.
  They reject a moved Legion facts position, roll moment or events `at`, an observations-ahead `at` moved backward or past the second reading, a stamp before the first reading, a keyword fill `event_id`, `event_at`, `rules` or `token` changed, a `reach` within a second of the second reading or moved backward, a `holder` other than the fill hold's, and any change to `suggestion_outcome_cursor` or `write_suggestions`.
  The waits' controls name each work that still owes rows, with how many, and each registry row still live, and name nothing for a drained database or for a row that last beat 15 s ago.
  A window opened with a suggestion still owed is refused naming it, before its capture and its request, and opens once the suggestion is swept.
  The fill's controls refuse a period record that lacks either row, holds another boundary or period, or holds a row of another period, and a removal after which no pass was logged; they read a pass from its log line and no skipped pass; the negative control waits on every owed work but the fill's; and its judgement names the trees and the cursor a startup added at version 10, and nothing for a startup that added none or added trees of another version.
  The forced-retention controls refuse, by name, an extra row deleted, a predicted row kept, a row one build deleted and the other kept, a tree at version 10 deleted, a partition above the bound dropped, a prediction that keeps a partition at or below the bound or drops one above it, a planted difference between the image's answer and `B`'s, an answer that lacks the text it answers, a read not answered 200, a row no read answers and a bound that leaves the window unaged.
  They refuse by name the prediction of the row rule that held before `text_trees` was partitioned, which deletes `W`'s trees from a legacy partition whose upper bound is above the bound, and a retention that deletes the rows of a partition at or below the bound but leaves the partition, which every row check accepts.
  They find a replaced text in a body history, an event's JSON, a JSON text and the keyword index, and refuse by name a planted comment that holds it.
  The startup check allows the predicted partition, its rows and the cursors in that case alone, refuses them by name outside it, and refuses a partition and a tree the prediction keeps.
  `TestIdentifierRecoveryFillPassAgainstARealFill` holds them to a pass of the head's own fill on a database of its own: the fill is owed until that pass has run, a removal binds the rows to the pass's line and then refuses a removal with no pass since and a row that differs, keeping both rows, a forced pass writes nothing in the fill, and a process that starts while the lease is held runs no pass.
  With an older version's trees, in that version's partition, and its cursor planted, a process of a build with no version that beat just now keeps retention at that version.
  Once that process's row has aged, a pass drops exactly the partitions the prediction drops and deletes exactly the cursors below the bound, which the retention record's problems accept, and the lens catalogue's read answers every text of the rows that hold the dropped trees' texts.

The test holds the idle-duty leases (`identifierIdleDuties`, through `holdIdleDuties`) for the whole run, so `W`, `H` and the recovery image skip those background passes, all but the reference forms drain (`recoveryDrivenDuties`).
That drain stays free because the test waits for its queues to empty before each window, and the startup judge allows its passes as it allows those of any lease the test does not hold.
Before each effect snapshot it gives every project its meaning vector partition, where the database has `meaning_vectors`, and waits for live-document settlements to finish (`quiesce`).
Other background writers are not held: the leased fills, the parent-status fix, window reconcile, the merge window, the request key sweep, and any duty a later recovery image adds.
A write by one of them inside a snapshot window fails the run; it cannot pass one.

### The display tree fill

The display tree fill (`internal/dispatch/texttreefill`) runs one pass each aligned hour under its lease `text-tree-fill`, across every process that serves the database, and a pass at a display tree version reads every stored text with no tree at that version until the pass of that version is done.
`W` stores trees at version 8, and `H` and the image at version 10.
So `W`'s pass leaves `W`'s texts with no tree at version 10, and its record of the hour it ran in, the rows `text-tree-fill` and `text-tree-fill/3600000000000` of `duty_passes`, makes each tick of `H` in that hour skip its pass.
A real `H` runs that pass by its next hour at the latest, and leaves nothing of it to the image.
The test holds no lease of the fill while `W` runs, so `W`'s pass runs and leaves `W`'s trees of version 8, as production does.
Once `W` stops and before `H` starts, the test removes those two rows, so `H`'s first tick, which comes as `H` starts, runs that pass.
Before `H` stops, `recoveryOwedWork` holds the test until `H`'s pass is done: it names the fill of version 10 unfinished, and the rows of texts with no tree at version 10 that the pass reads, counted with the fill's own queries (`recoveryFillOwedRows`).
`text_trees` is partitioned by display tree version: `H`'s migration makes the table `W` filled the partition `text_trees_legacy` for every version below one more than the highest it holds, so `[MINVALUE, 9)`, and `H`'s boot makes `text_trees_v10` for `[10, 11)`, which the image's boot finds and leaves.
Outside `forced-retention`, the image's startup check adds no allowance for the fill: its pass may drop no partition of `text_trees` and change no row of `text_trees` or `text_tree_rebuild`, and only the allowances every startup has cover the rows of `duty_passes` that record the pass and the builds its retention records in `text_tree_builds`.

A removal takes the period from the last `dispatch duty: leased pass ran` line of `text-tree-fill` that a `W` or `H` process logged after the previous removal, in the process logs of the evidence directory.
It removes the two rows only where they are exactly the rows that pass recorded: both keys, each at the fill's period and that period's boundary, and no other row of the lease.
Otherwise it removes nothing and fails the run, naming each row that differs or is missing, or that no pass was logged after the previous removal.

`--fill-pass` (`IDENTIFIER_REFUSALS_RECOVERY_FILL_PASS` in the test) chooses what the image's first pass of the fill finds:

- `natural`, the default: the record of `H`'s last hour stays, so the image runs a pass only where it starts in a later hour than `H`'s last pass.

- `forced`: once `H` stops, the test removes the record of `H`'s last pass the same way, so the image's first tick runs a pass in any hour.
  That pass finds version 10 done and may drop no partition of `text_trees` and change no row of `text_trees` or `text_tree_rebuild`.
  In the exercise it runs minutes after `W` stopped, while a row of the `W` process the seeds killed has beaten within the legacy window (10 minutes, `store.OwnerLockLegacyWindow`), so its retention bound is 8, and no partition's upper bound is at or below it; `forced-retention` covers the retention that comes once the window has aged.

- `forced-retention`, with `--base-commit` naming `B`: the `forced` pass, once the legacy window has aged.
  Once `H` stops, the test waits until no registry row has beaten within the window, which no process beats meanwhile: then no row of a build that records no display tree version, as `W` records none, keeps retention at version 8.
  It waits for every build's rows, `H`'s among them, because the window and the registry's prune age are both ten minutes: each row the seeds' killed processes left is then one the image's first prune deletes, so none comes due for the prune inside a window of the image's, whose wait is bounded from its start.
  It fails naming any other work that came due while it waited.
  The image's pass then retains as it does in a recovery long after `W` stopped, main's own cache retention (`retain`, `texttreefill.go:883-901` at `B`): it drops each partition of `text_trees` whose upper bound is at or below the bound `retainBoundQuery` gives (`store.DropTextTreePartitionsBelow`), reading none of its rows, and deletes the `text_tree_rebuild` cursors below that bound.
  A lower-version tree inside a partition the bound keeps, such as `text_trees_legacy` before the bound reaches its upper bound, stays.
  Before the image starts, the test reads the bound that `retainBoundQuery`, run as the test's copy of it, answers for the image, and predicts the retention at that bound (`recoveryRetentionSelection`): the partitions it drops, here `text_trees_legacy` with `W`'s trees, every row they hold, and the cursors below the bound.
  It reads the rows that hold the texts of those trees, from every row the fill reads, and the display read that answers each (`Dispatch-Trees: 1`): a comment's and an ask's own read, a document version's, and the lens catalogue's, which answers each lens kind's words and its constraints' texts.
  Two of the dropped trees are of the bodies that `W`'s two edits of its seeded comment replaced ("W seeded comment initial." and "W seeded comment keyed edit."); only `post_body_history` and `comment_block_texts` keep those texts, and the display tree fill does not read them, so no display read is owed for them.
  For each dropped tree whose text no row the fill reads holds, the test finds every place in the database that holds the text, as table, column and JSON path (`recoveryUnheldTrees`).
  It then copies the database, which must hold the same partitions and rows, starts `B`, built from `--base-commit`, on the copy, and once `B`'s pass of the fill has run reads what `B` dropped and deleted and `B`'s answers to those reads.
  The startup check allows the image to drop exactly the predicted partitions, with their rows, and delete exactly the predicted cursors, in this case alone (`recoveryStartupRetainedAllowance`, `recoveryStartupContext.dropped`).
  The case passes only when the bound is 10 and the prediction drops a partition that holds a tree, the image and `B` each drop exactly the predicted partitions and delete exactly the predicted rows, every tree at version 10 is kept, each row that holds a dropped tree's text has a read, and the image answers each read with `B`'s status and body bytes, which hold every such text.
  Each other outcome fails the run by name (`recoveryRetentionProblems`): a prediction that drops or deletes from a partition whose upper bound is above the bound, or keeps one at or below it; a partition at or below the bound left undropped, or one above it dropped, by each build; a row kept or deleted, by table and key; the text of a dropped tree that no read answers held in a table the fill reads (`recoveryFillTables`, `treeSources` at `texttreefill.go:244-265`); a read's statuses; or the first JSON path where the image's answer differs from `B`'s.
  `recovery-retention.json` keeps the bound, the partitions of `text_trees` before the image starts with their bounds and rows, the partitions predicted and dropped by each build, the rows predicted and deleted by each build, by table and by version, each dropped tree no row the fill reads holds the text of with the places that hold it (`unheld_trees`), the reads and their digests, and each problem.

- `negative-control`: the test holds the fill's lease while `H` runs, so each tick of `H` skips its pass, leaves the fill out of `H`'s waits, and removes the record of `W`'s pass before the image starts.
  The test then fails on the trees the image's pass adds, naming how many it added at version 10 and the first, and the startup check fails naming them as well; the test fails too where the image adds none.
  The harness exits 1 even where the test passes, and every line of the launcher, its last line included, carries `NEGATIVE CONTROL, NEVER A PROOF`.

The proof is a `natural` run, a `forced` run and a `forced-retention` run at one head, beside the `negative-control` run: together they cover an image that starts in `H`'s last hour, one that starts in any later hour, and one that starts once `W` has long stopped.

### Image identity

`R` is of one of two kinds, which the selection record names as `selected.kind` ([The selection record](#the-selection-record)):

- `signed`, the default: an image that main's release workflow built and signed.
  The production check after the merge runs the exercise on such an image.

- `unsigned-candidate`: an image built before the merge from `B`'s exact commit with the unmodified release Dockerfile.
  A `workflow_dispatch` of `.github/workflows/release-envoy-listener.yaml` on a branch whose head is that commit builds it and publishes no release: its `docker` job builds `packages/envoy/docker/Dockerfile` for `linux/amd64` and `linux/arm64` with the one build argument `LEGION_COMMIT=<commit>`.
  Once that run has passed, `.github/workflows/image-candidate.yaml` pushes the image by digest, tagged with the commit, with no attestation.
  When `H` merges another main, `R` is built again from that main's commit, and the exercise runs again on the new image with a new record.
  With `--role recovery`, the launcher holds an unsigned candidate to `B`: it fetches `main` from `origin` into `origin/main` and, before any Job, refuses a `--recovery-commit` that is not `git merge-base <--head-commit> origin/main`, the main the head incorporates, naming the merge-base it found.
  A rehearsal image is built from another commit, so `--role rehearsal` has no such tie.

`--recovery-image` names the platform manifest that the pod pulls by digest.
`--image-evidence` is the record of the selected image: a JSON object whose `image`, `platform_digest`, `index_digest` (`""` without an index), `source_commit` and `role` equal the run's inputs.
For `--role recovery` with a signed image it holds non-empty `signature` and `provenance` records.
An unsigned candidate has neither, and the launcher requires no attestation record for it.
For `--role rehearsal` the record holds a non-empty `rehearsal_source` record, whatever the kind.
The launcher binds that record to the run and uploads it; it does not verify the signature itself.
With `--recovery-index-digest`, which an unsigned candidate needs, `--index-manifest` names the index's bytes: the launcher refuses bytes whose SHA-256 is not that digest, and an index whose `linux/amd64` members are not exactly the platform digest.
Once the recovery container runs, the launcher reads its `imageID` on the worker and refuses the run unless that digest is the platform digest or the verified index digest.
The test reads the commit that the image's `envoy-dispatch` reports on `/healthz`, the `LEGION_COMMIT` it was built with, and fails where it is not `--recovery-commit` (`recoveryStartSidecarAndCheckVersions`), the source commit that an unsigned candidate's record names; the harness also fails the run where the report's `healthz_commit` is not that commit.
With `--role rehearsal`, the drive holds the `/healthz` commit of each of the image's processes to the same commit, as it holds every role's (`verifyDispatchProcessHealth`).

### The selection record

`--selection-record` names the record that selected the image: the `selection-record.json` that the selection writes with its evidence.
It carries the image's startup expectation, so a run of another image needs no change to the test.
The launcher refuses a record that is not a JSON object, and names the first of these fields that is missing or does not fit:

- `selected.kind`: `signed` or `unsigned-candidate` ([Image identity](#image-identity)); a record that names no kind is of kind `signed`.

- `selected.tag`: the release's or the candidate's tag, a non-empty string.

- `selected.tag_commit`: `--recovery-commit`.

- `selected.amd64_platform_digest`: the digest of `--recovery-image`.

- `selected.index_digest`: `--recovery-index-digest`, or `""` without one.

- With `selected.kind` `unsigned-candidate`, the fields that name the build that made the image.
  The run then needs `--recovery-index-digest`.
  `selected.source_commit` is `--recovery-commit`.
  `selected.dockerfile` is `packages/envoy/docker/Dockerfile`.
  `selected.dockerfile_blob` is the git blob id of that file at the source commit, as `git rev-parse <commit>:packages/envoy/docker/Dockerfile` reads it in the launcher's checkout.
  `selected.build_args` is exactly `["LEGION_COMMIT=<source commit>"]`.
  `selected.release_run_id`, `selected.release_run_head_sha` and `selected.release_run_workflow_path` name the run that built the image: its id, its head, which is the source commit, and its workflow, `.github/workflows/release-envoy-listener.yaml`.
  `selected.candidate_run_id` is the id of the `image-candidate.yaml` run that pushed the image.
  Each run id is a positive whole number.

- `startup_expectation.migrations`: the file name, `<version>_<name>.up.sql`, of each migration that the image's boot applies to the database `H` migrated; `[]` where it applies none.

- `startup_expectation.recovery_only`: each table those migrations create; `[]` where they create none.

Each list names each entry once, and the two lists are the fields of the test's `recoveryStartupExpectation`.
The launcher, the test and the union read no other field of the record.
A selection writes `startup_expectation` into its record; the launcher refuses a record without it.

Before the Job starts, the launcher derives the migrations list from git: each `.up.sql` file under `packages/envoy/internal/dispatch/store/migrations/` at `--recovery-commit` that is not there at `--head-commit`.
It reads both commits in the checkout it runs from, fetches a commit the checkout lacks from `origin` (with `--depth 1` only in a shallow clone, so a complete clone stays complete), and refuses the run naming the commit where the fetch does not bring it.
It refuses a record whose `startup_expectation.migrations` is not that list, in any order, and names both lists.
It refuses a `recovery_only` that is not empty where that list is, and a `recovery_only` table that no file of that list creates: no file, read at `--recovery-commit`, holds `create table [if not exists] [public.]<name>` in any case.
It records the list as `derived_migrations` in `inputs.json`.

The launcher copies the record into the run byte for byte, and records its SHA-256 as `selection_record_sha256` and its kind as `recovery_kind` in `inputs.json` and in its last line.
The test reads the record from `IDENTIFIER_REFUSALS_RECOVERY_SELECTION_RECORD`, and fails naming that variable where the record is missing or unreadable, selects another commit than `--recovery-commit`, or holds no `startup_expectation` with both lists.
It holds the image's startup to that expectation (`recoveryJudgeStartup`), and writes the record's SHA-256 as `selection_record_sha256` in `recovery-exercise-report.json` and in `recovery-startup-state.json`; the harness fails the run where either is not the launcher's.

### The rehearsal drive

With `--role rehearsal`, and only with it, the launcher takes `--base-commit` (`B`), `--enforcement-commit` (the commit whose identifier refusals the image reverts), `--target-commit` (the main `T` the image reverts them from), `--p-commit` (the enforcing build the same after-merge check runs) and `--rehearsal-parts`; `--fill-pass forced-retention`, with `--role recovery` alone, also takes `--base-commit`, the `B` whose retention the image's is held to, which must be an ancestor of `--head-commit`.
The Job then also drives the rehearsal image itself, in a second container of that image, `rehearsal`, which runs the test binary the harness compiles from the head: `TestIdentifierRefusalsRehearsalLive` in mode `rehearsal`, beside its no-live-input controls.
Its target role, `Rehearsal`, runs the image's own `/usr/local/bin/envoy-dispatch` and `/usr/local/bin/envoy-listener` as the test's children, so each of its processes keeps the `/proc` executable, clock, database and health checks every role gets, and the test refuses the role where its executable is any other file.
`B` is the baseline, built from its own source, beside the issuer, broker, listener proxy, NATS, GitHub and S3 stand-ins every stack uses.
`W` and the pre-first-stage seed build only write fixtures and are compared with nothing.

Before the Job starts, the launcher reads from git the history the drive judges by, `rehearsal-history.json`: each first-parent commit after `B` up to `T` except the enforcement commit, with the files each changed, and the first-parent commits from `T` to `--recovery-commit`, the image's source, that revert the enforcement.
It refuses a `B` that is not an ancestor of `T` and a `T` that is not an ancestor of the image's source, and records the history's SHA-256 in `inputs.json`.

The drive:

- Lists the code of the enforcement commit that the image keeps: each call of the `lonecr` package and each SQL text that rewrites a lone CR in the image's source, by file, function, line, call expression and source line.
  Each stands beside the call of `B` with the same function and arguments it replaces (one of `B`'s own `pmdoc` lone-CR helpers moved to `lonecr`), beside the call of the enforcement commit it keeps, or beside neither.
  A kept call of the enforcement commit fails the run.

- Lists each later write: a function of the image's source that calls the kept package and whose text neither `B`'s source nor the enforcement commit's holds, so a commit after the enforcement added or changed it.
  A later write counts as driven only where an inventory row whose route reaches it, through the calls the image's source makes, passes; any other stays unmet and fails the run.

- Sends each refusal row of the inventory (class `refuses`) its lone-CR request, built by the row's registered builder.
  A row no commit after `B` changed must give `B`'s answer as the inventory records it: warning-only acceptance, a qualified row's later 403 or 404, or `B`'s own refusal, such as a blank follower id's 400 `FOLLOWER_INPUT`.
  A row a later commit changed, or whose route reaches a later write, is recorded with that commit, and its lone-CR request must answer with the status and code of the same request with an ordinary character in place of each lone CR, of the same request with each lone CR removed, and of `B` where `B` has the row.

- Runs every R4 case on `B` and the image, the image held to `B`'s stored and returned bytes with no R4 permission.
  A value the image converts is a kept protection: the case fails, naming the R4 rules the enforcement build applies there.

- Runs the nil-Envoy claim cases on the API-host harness built from the image's exact source, labelled `API-host harness against <commit>`, and judges them against `B`'s with no permission.
  It first reads again, from that source, the default normal startup gives an empty `ENVOY_URL`; where none holds, a normal start can leave Envoy nil, and those cases run the image's own command instead.
  It also runs the API-host harness of `--p-commit` on the same database, and records each lone-CR title and holder answer of the rehearsal beside `P`'s, each with the commit its harness ran, in `apihost/<suite>-vs-p.json`.
  A pair whose two answers are equal shows no revert: it fails by name with both answers.

`rehearsal-report.json` is the record: each row's requests, answers, `B`'s expectation or the changing commit, and verdict; the kept code beside the `B` calls it replaces; the later writes and the rows that drive them; the API-host harnesses; and the image binding, which names the image, its platform and index digests, its source commit, the container and the pod.
Each Dispatch process of the image's role leaves `processes/Rehearsal-<pid>.json`, with the executable its `/proc` entry names and that executable's SHA-256.
The test's results are provisional until the launcher reads the `rehearsal` container's `imageID` from the running pod, as it reads the recovery container's, and, once the Job ends, finds it the platform digest of `--recovery-image`, or `--recovery-index-digest`; it reads it while the pod runs because MultiKueue removes the worker's copy of the Job, and its pod, once the Job completes.
A run whose container status cannot be read, or whose `imageID` is neither, fails.

Neither container can read the other's state, so the two talk through files in the pod's shared `/coord`.
Once its builds are done, the harness writes the drive's budget to `/coord/rehearsal-start`: the Job's deadline less the seconds the harness has run and 300 s, since that deadline counts from before the harness starts.
The drive's wrapper runs the test binary with that budget as its `-test.timeout`, so a drive that runs too long ends itself, its log naming each test it was running, before the Job's deadline stops the pod.
The wrapper writes the test's exit status to `/coord/rehearsal.rc` as the test binary ends and, however the wrapper itself ends, its own status to `/coord/rehearsal.exit`.
The harness's wait ends on the rc; it fails by name when the exit record comes with no rc, and when neither has come 60 s after the budget.
On the pod's `TERM`, and once the harness has ended (`/coord/harness-done`), the wrapper sends the running test `SIGQUIT`, on which the Go runtime writes every goroutine's stack to the log and exits 2.
However the harness ends, on a pass, a failure or the Job's deadline, it waits up to 60 s for the exit record and copies the drive's `out` directory, `go-test.log`, `image-binding.json` and the three records into `rehearsal/` of the evidence; the pod's 150 s termination grace holds that wait, the recovery container's and the upload.
With every part the drive runs each R4 case in one test binary, one case at a time, so `--deadline` defaults to 28800 s, against 7200 s for every other run, and the `rehearsal` container gets 24Gi, against 8Gi with `--rehearsal-parts inventory`.
In the census at `3d119549` the R4 cases ran 5843 s and 7869 s of test time in its two R4 shards, and the test process alone held 16.25 GiB in `r4/refusal/id-ambiguous-deleted-by`.

`IDENTIFIER_REFUSALS_REHEARSAL_SOURCE_ONLY=1` runs the drive against a source-built target role, labelled `Rehearsal-source-only-control`, to show that its expectations reject a build that converts.
It never counts as an image run.
`--rehearsal-parts inventory` leaves the R4 cases and [the owner tree step](#the-owner-tree-step) out, and the run is no proof.

#### The owner tree step

Some lone-CR cases are reached by no request of the drive, since the GitHub stand-ins of neither harness model them or no request reaches them.
With every part, once the drive passes, the harness runs those cases as their owners' tree tests on the image's source tree (`--recovery-commit`) and on `B`'s tree, through `lib/owner-tree-tests.ts`.
The pinned list, `packages/envoy/cmd/dispatch/testdata/identifier-refusals/owner-tree-tests.json`, pins each test by its package under `packages/envoy` and its `-run` selector, with the files of its case's path from its input to the stored value.
Its `items` map each case Verification v18 names for the rehearsal tree to exactly one pinned test; the two reads of the window and the two writes of the log column are a case each:

| Case (`item`) | Package | Pinned test | Its subtests that run the case (`subtests`) |
| --- | --- | --- | --- |
| the window's head-row reads | `internal/dispatch/delivery` | `TestWindowReconcileRecordsAndLogsEachUnreadCause` | `^a_refused_(head_repair's_\|repair_while_the_head_row_and_facts_disagree$)` |
| the window's queue read | `internal/dispatch/delivery` | `TestWindowReconcileRecordsAndLogsEachUnreadCause` | `^(a_refused_queue_read's_\|a_read_of_the_merge_queue_GitHub_refuses$)` |
| the code-owners read | `internal/dispatch/delivery` | `TestWindowReconcileReadsTheCodeOwners` | all |
| the gate fault | `internal/dispatch/mergebot` | `TestMergeBotReadyStoresTheTextOfAFailedRereadWithLineFeeds` | all |
| the log column's write in EndStaging | `internal/dispatch/mergebot` | `TestMergeBotStagingStoresEachLoneCRInAFailedBuildsLogLineAsALineFeed` | all |
| the log column's write in RecordLandingDeparture | `internal/dispatch/mergebot/mergebotstore` | `TestRecordLandingDepartureStoresEachLoneCRInItsLogLineAsALineFeed` | all |
| the stack merge with no recorded request | `internal/dispatch/mergebot` | `TestMergeBotJustInTimeCheckStopsWhenAStackOutcomeIsUnknown` | all |
| the outside-merge refusal's merge commit id | `internal/dispatch/mergebot` | `TestMergeBotJournalsEachRefusalsKindAndTimes`, selector `…/^merged_outside_the_landing,_over_that_refusal_stored_raw_` | all it selects |
| the direct RefuseMerge retry over a reason seeded between migrations | `internal/dispatch/mergebot/mergebotstore` | `TestRefuseMergeStoresEachLoneCRAsALineFeedAndTakesARetryOfAReasonStoredRaw` | all |

The window's test runs two cases, so each of its items says which of its subtests run it; its selector also runs `a_refused_direct_read's_…`, the same owner's write of a refused direct read.

The list also names the files the step copies from the head checkout into both trees, which lack them: the pinned tests' files and their support, `lonecr`, the stand-ins' recorder and the database dumper.
Both trees get the same copies, and the step checks each copy's SHA-256 against the head's.
On each tree it runs each pinned test with `IDENTIFIER_TREE_DUMP_DIR`, so the test leaves the dump of its whole database and of each request its stand-ins recorded.
A pinned test that does not build, does not run, skips, runs no subtest its selector names or leaves no dump, on either tree, fails the step naming it, and so does a case none of whose subtests ended.
The tests assert `H`'s conversions, so on `B`'s tree and on a tree that reverts them their own failures are recorded and not judged; on `H`'s tree each must pass.

`TestIdentifierTreeDumpsCompareBToH`, from the head, judges the dumps of the image's source tree (`IDENTIFIER_TREE_DUMP_REHEARSAL`) against `B`'s (`IDENTIFIER_TREE_DUMP_B`) by the rehearsal's rule, with no R4 permission, reading the history from `IDENTIFIER_TREE_REHEARSAL_HISTORY`.
Where no commit of the history changes a file of the case's path other than a test file, the image's source tree must leave `B`'s dump, and any difference fails by name.
Where commits do, each difference is recorded with those commits.
On either path, a table column, or the bodies the code sent the stand-ins, that holds fewer lone CRs on the image's source tree than on `B`'s is a kept protection: it fails by name, with a value of `B`'s the tree lacks.
The judge's controls convert a lone CR that `B` keeps, which must fail as a kept protection on each path, and change another value, which must fail on `B`'s own path and be recorded where a commit changed it.
`TestIdentifierTreeRehearsalJudgeControls` holds the judge to the same controls on dumps it writes itself.
`TestIdentifierTreeListNamesTestsOfTheTree` holds the list to the cases and to the head's tree: each named case maps to exactly one pinned test and each pinned test runs a case, a test that runs two cases says which subtests run each, each pinned test is declared in a file the list copies, its selector picks it alone at the top level, and each file of its path exists.
A list that leaves a case unmapped, maps one to a test it does not pin, leaves a shared test's subtests unsaid, or names a test the tree lacks fails naming it.

Each run of the step also takes two controls of its own.
The first pinned test, taken out of its file in the tree under test, must fail naming it.
The judge must fail naming the test whose dump the step changed: on the image's source tree, one lone CR written as a line feed.
`owner-tree/owner-tree-result.json` binds every result to the head's, `B`'s and the tree's commits, with each copied file's SHA-256, each run's outcome and log digest, the judge's result and both controls'.
It is a tree result, bound to the image's source commit, and never a result of the image's executables.

Before the merge, the step runs once from source on `H`'s tree against `B`'s, judged by `H`'s rule, with `--side h` and a label that says it claims no image execution.
Its dump control changes the status of one answer a stand-in gave on `H`'s tree.
From a checkout of the head, with `B`'s checkout beside it and `LEGION_TEST_PG_DSN` naming a Postgres server:

```sh
LEGION_TEST_PG_DSN=<dsn> bun scripts/e2e/lib/owner-tree-tests.ts \
  --head . --head-commit <pushed head> --b <B checkout> --b-commit <B> \
  --tree . --tree-commit <pushed head> --side h \
  --label "source only, no image execution: H <pushed head> against B <B>" --out <output directory>
```

### Evidence and verdict

The harness uploads `<--out>/<run>/evidence.tar.gz`.
It holds the inputs, image record, selection record and index membership, source archive digests, both builds' `go version -m`, versions output, process logs and `go test -v` output.
`inputs.json`, in both archives, names the run's `recovery_role`, `fill_pass`, `recovery_kind`, `recovery_image`, `recovery_index_digest`, `recovery_commit`, `head_commit` and `selection_record_sha256`: it is the record of `R` that the union of the census shards reads ([Shards and the union](#shards-and-the-union)).
`recovery-raw-exchanges.json` retains original `W`/`H` requests and responses, dynamic `H` references, recovery answers and final historical GETs, with exact body bytes, transfer encoding and operation windows.
`recovery-request-keys.json` includes complete key rows, digests, leases and step rows.
`recovery-state-index.jsonl` binds each full before/after row snapshot to its file digest; `recovery-exercise-report.json` binds the asserted records to the raw exchanges.
`recovery-startup-state.json` keeps both readings around the image's startup, each with the partitions of `text_trees`, its expectation, the migrations it applied, the tables only its schema holds, the tables it dropped and each change found; the report binds its digest.
`recovery-fill-pass.json` keeps the run's `--fill-pass`, the commits and selection record that bind it to the run, and each step the test took on the display tree fill: its label, `removed`, `aged` or `held`, the database's `now()`, and for a removal the period, the log lines of the passes it binds the rows to and the rows it removed; the report binds its digest (`fill_pass_sha256`).
With `forced-retention`, `recovery-retention.json` keeps `B`'s commit and what [The display tree fill](#the-display-tree-fill) says it keeps; the report binds its digest (`retention_sha256`), and `B`'s build log, `go version -m` and SHA-256 sit beside `W`'s and `H`'s.
The launcher uploads `<--out>/<run>/submitter.tar.gz`: the Job, the pod status with the running `imageID`, the followed harness log and the Job's final conditions.
It follows the harness log again from the last line's timestamp when the stream ends while the harness still runs, and keeps its record in its scratch directory, naming that directory, when the upload fails.
Neither upload replaces an object.
The run passes only when both `TestIdentifierRefusalsRecoveryLive` and the no-live-input `TestIdentifierRecoveryOraclesRejectCorruption` print `--- PASS` with no `FAIL` or `SKIP`, all 79 original recovery-record bindings, full state evidence and the startup state validate, the Job completes, the running image is bound, and both uploads succeed.
It also needs `recovery-fill-pass.json` to bind the run and to hold exactly the steps of its `--fill-pass`, each removal of two rows at the period of a logged pass: the removal before `H` starts, and with `forced` the one before the image starts, which `forced-retention` takes once the window has aged.
With `forced-retention`, `recovery-retention.json` must bind `B`'s commit, list its `unheld_trees` and name no problem, and the image and `B` must each have dropped exactly the predicted partitions of `text_trees`, at least one, and deleted exactly the predicted rows, a tree among them.
A `negative-control` run never passes.
The last line names the run's `fill_pass` and `recovery_kind`.
With `--role rehearsal` it also needs `TestIdentifierRefusalsRehearsalLive` and its controls to print `--- PASS` with no `FAIL` or `SKIP`, `rehearsal-report.json` to bind the run's image, history and every inventory refusal row with no problem, each image process to have run the image's executable, and the `rehearsal` container's `imageID` to bind.
The record's kept-code census must also name the commits it searched (`B`, the enforcement commit and the image's source), the search it ran and a non-zero count of files it read in each tree, so an empty list of kept calls, which `B`'s own image standing in gives, still shows a census that ran; `lib/rehearsal-judge.ts` judges the record, and `lib/rehearsal-judge.test.ts` holds it to refuse an empty list without that proof.
With every part it also needs the owner tree step to exit 0, with no problem in `owner-tree/owner-tree-result.json`.
Its last line comes from [`lib/run-verdict.sh`](./lib/run-verdict.md#librun-verdictsh).
With `--role rehearsal`, every line and both archives carry `recovery route rehearsed, not actual future image proved`, and the test labels its target `rehearsal`, never `W`, `R` or `T`.

### Running it

In a Legion issue pod, pass neither kubeconfig: the pod's `kubectl` sends the Job calls to the MultiKueue manager and the pod calls to the worker that runs the Job.
Elsewhere, `--kubeconfig` names the manager and `--worker-kubeconfig` the worker.

```sh
bash scripts/e2e/dispatch-identifier-refusals-recovery.sh \
  --recovery-image <repository>@sha256:<platform digest> --recovery-commit <R commit> \
  --image-evidence <image-evidence.json> --selection-record <selection-record.json> \
  --recovery-index-digest sha256:<index digest> --index-manifest <index.json> \
  --head-commit <pushed head> --namespace builds-linux \
  --node-selector <class key>=<build class> \
  --label <session label>=<session id> --annotation <session title annotation>=<title> \
  --out gs://<bucket>/<output prefix> --dry-run
```

The same command without `--dry-run` submits the run.
The proof submits it four times at one head: as it stands, with `--fill-pass forced`, with `--fill-pass forced-retention --base-commit <B>`, and with `--fill-pass negative-control`, the one run of the four that must fail.
An unsigned candidate `R` takes the same command, with its own record as `--selection-record`, and always with `--recovery-index-digest` and `--index-manifest`.

A rehearsal before any `T` exists stands in `B`'s own image for the rehearsal image, its signed release image or the unsigned candidate built from `B`, with `B` for `T` and the image's source, and the pushed head for the enforcement commit and `P`; `--rehearsal-parts inventory` makes it a non-proof run of the inventory drive:

```sh
bash scripts/e2e/dispatch-identifier-refusals-recovery.sh --role rehearsal \
  --recovery-image <B's image repository>@sha256:<platform digest> \
  --recovery-index-digest sha256:<index digest> --index-manifest <index.json> \
  --recovery-commit <B> \
  --image-evidence <image-evidence.json> --selection-record <selection-record.json> \
  --base-commit <B> --target-commit <B> \
  --enforcement-commit <pushed head> --p-commit <pushed head> --head-commit <pushed head> \
  --rehearsal-parts inventory --namespace builds-linux --node-selector <class key>=<build class> \
  --out gs://<bucket>/<output prefix>
```
