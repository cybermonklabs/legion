# pod-update-scheduling-kind.sh

This proof boots the whole daemon over real Postgres and runs issue pods through the configured Agent Sandbox factory under gVisor.
It measures enqueue and replacement-decision deadlines on the wall clock, not replacement completion time.
The scheduler ticks every half minute and alternates its two passes: the full walk at every second tick keeps its one-minute opening cadence, and the tick between two walks runs an ask-only settle pass.
Workspace reads, runtime replacements and each issue's finish of its standing replacement records run independently per issue, outside that scheduling loop.
A finish after which no record it left standing holds its issue has the scheduler run one more walk at once, outside the alternation, which decides the issue and hands no issue's records on: only the periodic walk hands records on.

```sh
LEGION_E2E_IMAGE=<worker-image>@sha256:<digest> bash scripts/e2e/pod-update-scheduling-kind.sh
```

Run on an amd64 Linux host with privileged Docker, Go, Git, kubectl, curl, jq, Bun, zstd and GNU tar with `--zstd`.
Set `TMPDIR` to the run's scratch volume; on a GitHub Actions runner the script also accepts `RUNNER_TEMP`.
`LEGION_E2E_KIND` can name an installed kind binary.
Otherwise the script installs the pinned kind used by `lib/kind-sandbox.sh` into its scratch directory.
`POD_UPDATE_SCHEDULING_EVIDENCE_DIR` optionally names the retained evidence directory.
The default is a fresh directory under `TMPDIR`.

## Grouped execution

No argument runs all fifteen cases in their fixed order and prints the complete-proof verdict.
`--group NAME` runs only that group's cases and prints `pod update scheduling kind group NAME: PASS in <seconds>s (evidence: <directory>)` on success.
That verdict is not a complete-proof pass.
Each group can run on a separate execution-route runner with the same tested commit and head image digest.
No case, assertion or wall-clock window changes with selection.

```sh
bash scripts/e2e/pod-update-scheduling-kind.sh --list-groups
LEGION_E2E_IMAGE=<worker-image>@sha256:<digest> bash scripts/e2e/pod-update-scheduling-kind.sh --group head-main-unanswered
bash scripts/e2e/pod-update-scheduling-kind.sh --build-only
bash scripts/e2e/pod-update-scheduling-kind.sh --group partial-main --build-only
bash scripts/e2e/pod-update-scheduling-kind.sh --verify-receipts <full-tested-SHA> <receipt.json>...
```

| Group | Cases, in group order |
| --- | --- |
| `head-main-unanswered` | `head-main`, `head-unanswered`, then their combined report and all four report controls |
| `head-records` | `head-records` |
| `head-gone` | `head-gone` |
| `head-fallback` | `head-fallback` |
| `head-restart` | `head-restart` |
| `head-nearbound` | `head-nearbound` |
| `head-noprocess` | `head-noprocess` |
| `head-unread` | `head-unread` |
| `head-split` | `head-split` |
| `head-pause` | `head-pause` |
| `base-main` | `base-main` |
| `partial-main` | `partial-main` |
| `holdgate-unread` | `holdgate-unread` |
| `standing-records` | `standing-records` |

The [receipt command](pod-update-scheduling-receipts.md) owns the group-to-case inventory, selector parsing, case validator and receipt verification.
`--list-groups` needs Bash, Bun and `dirname` alone and writes no evidence.
An unknown, empty, repeated or wrongly combined selector exits two before prerequisite checks, scratch creation or network access.
`--build-only` accepts either no group or one `--group NAME`, in either option order.
It builds only the selected arms' drivers, then exits before worker-image resolution, Docker, kind or kubectl setup.
It writes no receipt and prints no PASS verdict.
It still needs the driver build route's amd64 Linux host, Go, Git, Bun, tar and scratch space.
No driver build belongs in a shared issue pod.

## Receipts

A successful group writes `<evidence-directory>/<group>/receipt.json` only after its cases and required report checks pass.
A complete run writes all fourteen receipts.
A failed or interrupted run leaves no receipt for its selection.
An evidence directory containing a selected group's receipt is refused rather than reused.
Retain each evidence tree's relative layout when collecting receipts from different runners.

Each schema-one receipt records its group, full tested SHA, pinned base and standing SHAs, and exactly that group's cases.
Each case records its test, arm revision, driver and arm image digests, executable SHA-256, original driver exit status, and relative paths plus SHA-256 hashes for its driver log, status file, executable-hash file, daemon log, pod log and cohort.
Every cohort also records the arm and variant observed from the driver's environment, its source revision, its environment image and the loaded `provenance.configuration.runtime.kubernetes.image`.
Both worker-image references must be digest-pinned to the case's arm image.
The receipt writer parses and validates these fields for every selected case, not only the main and U report inputs.
The receipt also binds every selected image's revision, digest and captured version file.
`head-main-unanswered` additionally binds both captured cohorts, their combined cohort, the report output and all four controls' output.
The receipt stores no trusted pass flag.

`--verify-receipts` is offline and needs only Bash, Bun and `dirname`; it reads the supplied full Git commit SHA without querying a registry or service.
It requires every listed group exactly once with exactly its prescribed cases.
It rejects mixed tested SHAs, changed control pins, mixed image digests for any revision, mismatched version files, absent or edited artifacts, changed statuses, malformed cohorts, observed identities that contradict the inventory or receipt, and logs that fail the same validator used during execution.
In particular, a head driver needs its own anchored Go test PASS line, and a setup-only negative control cannot pass.
Verification recombines the two captured cohorts, compares the combined cohort exactly, requires the report evaluator to pass, reruns all four controls and compares their retained output.
Only successful verification of all fourteen groups prints `pod update scheduling kind e2e: PASS (verified complete proof receipts)`.
Receipts bind retained evidence; they are not signatures or a substitute for requiring every selected runner job to succeed.

## Execution route

Kind's node container requires privilege.
Run it on an amd64 Linux VM with a privileged Docker daemon, as [Running end-to-end proofs](running-proofs.md#proof-scripts) says.
A GKE build or grade worker cannot run this proof: those workers reject privileged containers.
Do not run kind, Docker, the driver builds or the proof in a shared issue pod.
`LEGION_E2E_IMAGE` names, by digest, the worker image built from the tested commit.
Where it is unset, the script resolves the checkout's worker image by digest, from its `test-<full commit SHA>` tag or else its `sha-<12 hex of HEAD>` tag (`lib/kind-sandbox.sh`), and fails naming the commit if neither resolves.
To publish a missing test image, run `gh workflow run release.yaml --repo cybermonklabs/legion --ref main -f source_commit=<full-commit-sha>` with that commit.
Its successful run triggers the test-image publisher; this route also builds the Envoy and loadtest images.
The image's own `legion version` is checked against that head before the builds, and its output is retained as `worker-image-version.txt`.
An older compatible image or a merge-ref image is not accepted.
Each arm's daemon launches its pods on the worker image of its own revision, since a launcher speaks the daemon it was built with: the head and holdgate arms on the head's image, the base and partial controls on `b7563a82`'s, and the standing control on `9b6ba5cb`'s.
For selected base or partial cases, the script resolves the base image by digest the same way; for a selected standing case, it resolves the standing image.
Each resolution fails naming the commit if neither tag resolves.
The script checks each selected control image's `legion version` against its revision, retains it as `worker-image-version-<12 hex>.txt`, and loads the head image plus those selected control images into the cluster.
The base and partial controls share one image, so they still differ only in the scheduler.
The driver container runs the head's image, which only hosts the arm's test binary, and so does the fake broker, which only the head and holdgate trees configure their pods for: the script lays the broker fixture over neither control tree.
Before each case deletes its Sandboxes, the script keeps that case's pod and launcher logs as `<arm>-<case>/pods.log`; the cluster's tokens are the run's placeholders.

The script supplies `LEGION_E2E_ARM`, `LEGION_E2E_CASE`, `LEGION_E2E_REVISION` and `LEGION_E2E_IMAGE` to the driver.
The fixture requires all four and copies them into `cohort.json` as `provenance.arm`, `provenance.variant`, `provenance.revision` and `provenance.image`.
It also records `api.SettingsOf(r.cfg)` as `provenance.configuration`, including the worker image loaded for the Sandbox runtime.
The receipt verifier rejects a missing, malformed or contradictory configured worker image even when the environment image is correct and artifact hashes have been recomputed.
An external driver that invokes the test binary directly must supply the selected arm and variant as well as that arm's full revision and digest-pinned worker-image reference.
`LEGION_E2E_CASE` is `main` or `records` for those tests, and the selected hold variant for `TestPodUpdateSchedulingHoldsLive`.
Grouped runners that invoke this script need no new caller-supplied setting.
Existing cohorts without the observed arm, variant or configured worker image cannot verify as complete proof receipts.

## Real parts and substitutions

The driver calls `startDaemonLoggingFor`, which calls `run`, the function used by `legion start`.
Three package-private, nil-default test seams substitute the agent command, stand in for the worker-image probe and decorate the configured runtime.
They do not replace the configured factory.
The worker-image probe needs a model route for the roles' models, which a kind cluster lacks.
Each control arm's pods run its own revision's image (above), and the agent command and the probe stand-in come from the driver, not from any image.
The probe is not on the pod-update path, and the roles run the Bun stub agent, so no Oh My Pi runs in any pod.
Boot still builds the actual Sandbox runtime and binds its launch-round, replacement-record, memory and volume hooks.
The probe stand-in refuses the boot unless it is handed that concrete runtime, and the wrapper is applied to that runtime after the stand-in.
The wrapper delegates the optional pod, workspace and act-reading interfaces, and the repository-cache gate and sweep, so every case runs the cache checks of round opening and replacement and the sweep's cache reconciliation against the fixture's real repository cache.
The cache delegation is in `pod_update_scheduling_cache_gate_test.go`, which the script, like the broker fixture, lays over neither the base nor the standing tree, whose daemons have no cache gate.
Only the no-process-hold variant deliberately omits `IssuePodReplacer`.

The driver binds the daemon on `0.0.0.0`, because the shared start helper `startDaemonLoggingFor` reads `/healthz` on loopback.
It writes the script's `LEGION_E2E_STREAM_HOST` as `advertise_host` and into `daemon_url`, so pods reach the worker stream and the HTTP API at the driver's address.
The loader validates that final file, and the driver refuses a loaded configuration that drops either the bind or `advertise_host`.

Postgres, the outbox, supervisor machines, NATS, the runtime, Agent Sandbox's controller, gVisor pods, launchers, worker shims and clocks are real.
The driver independently reads the API server to confirm each issue pod's UID and `gvisor` RuntimeClass.
The small public repository `octocat/Hello-World` is cloned by actual workspace provisioning.
Dispatch and the Envoy HTTP listener are stand-ins using the existing daemon fixtures.
App credentials and the served leak check are stand-ins too.
The head and hold-gate daemons refuse `dispatch_url` on the shared Dispatch bearer, so they run on `dispatch_token_broker` as every kind proof's daemon does: `runtime.kubernetes.agent_secrets` is the run's [`lib/kind-broker.sh`](lib/kind-broker.md#libkind-brokersh) broker, and the daemon trades its own Dispatch token at the driver's broker stand-in.
`pod_update_scheduling_broker_test.go` makes that change, and the script lays it over no control's tree, since the base and standing daemons boot on the shared bearer.
The daemon's GitHub reads go to a stand-in too: it names the repository and its default branch, answers the branch's head with `octocat/Hello-World`'s master commit, and answers 404 for the repository role file each launch reads at that commit, so each launch composes Legion's own role text.
Agents are Bun programs in the real pods; they use the actual registration, ready, activity and ready-for-update routes and speak the shim's stdio RPC protocol.
They call no model or external API.
Their control endpoint changes agent behavior, never invokes reconciliation.

The split-pod fixture seeds only the temporary in-flight claim/process identity state that a normal single-current-pod Sandbox cannot keep standing for twelve minutes.
Both source pods are real, independently read from Kubernetes.
The wrapper delegates physical drift and process reads before translating the process identity to the in-flight claim.
It manufactures no successful read and does not replace the split decision.
The test checks that no pause, unanswered claim, turn, background report or unreadable pod masks that hold.
After the fixture settles the locator back to one real pod, ordinary daemon startup scheduling must decide the round.

The test database uses the existing `recordOutboxWrites` trigger, with a capture timestamp, to retain committed asks after normal outbox deletion.
This capture is fixture-only.
No production history table, service or audit hook is added.

## Main timing case

P and Q each have ready A and B and queued C whose launch the fixture delays through a supported launch path.
Grace is ten minutes and the orphan sweep uses its production one-minute interval.
The walk opens breaking-drift rounds and asks A and B.
Both answer; A ends and reports settled while B keeps its turn open as the setup barrier.
Every ask the driver checks must have one committed row and one publication, to its claim's own role topic and naming its round.
The driver lists every publication of the claim's ask rows, whatever its topic, so an ask sent to another topic fails that check.
It knows a publication of an ask row by its key, which names the row's id, alone as the control trees' daemons write it or followed by that row's own `created_at` as the head's daemon writes it.

The runtime's next orphan reconciliation then blocks for at least twenty minutes.
P's C launches into the round's actual pod and must become ready at least four minutes before the effective bound.
Only after that does P's B end its turn and report settled.
C must receive its ask within two minutes of `max(openedAt, LastReady)`.
The fixture selects C from its independent ready-session snapshot before inspecting membership or ask events.
The head must record C in the round; archived controls must not wait for missing membership, asks or accepted answers.
On the head, only delivery and B's settled report permit C to answer, end its turn and report settled, at least two minutes before the bound.
Archived arms end C's independently observed working turn and report as soon as B settles, without waiting for membership, an ask or an accepted answer.
P's agent retries a refused answer on later plan polls until one is accepted, without withholding its turn end or settled reports.
Each answer instruction names the ready session and generation that it addresses.
A successor keeps the claim's turn and report instructions but receives no predecessor answer.
Every refused answer remains in the driver failures and the cohort's `answerOutcomes`, even after a later accepted answer.
The driver verifies that no hold remains from the claims themselves.
P's decision must follow C's accepted answer and the end of its independently observed turn, with background work settled, and precede its bound.
A later corroborating post-end background report need not precede that decision.

The wrapper holds P's actual replacement call after that decision, without taking the runtime's pod turn.
Its test barrier ignores the call's one-minute cancellation deadline, but respects the fixture's lifetime.
On release it delegates with the original context, which may already have expired.
The eventual replacement may therefore be a later ordinary scheduling retry, not the first call.
Where it is, P's round is decided again after its bound, so its report row names it `dueAtBound` rather than `endedBeforeBound`, with its held replacement operation as a hold, and a decision while that replacement was in flight fails the report.
The driver requires the in-flight replacement record to remain standing and exactly one runtime call while the barrier stands.
`ReadAct` is not blocked or hidden, so recovery that incorrectly forgets an active operation is detected.

Q's C launches at an independent wall-clock checkpoint even when P never reaches its call on the base.
On the fixed checkout P's actual call must already be held.
Q's C must be ready at least two minutes before its bound, and the head must record it in the round.
Then B ends and reports; C receives its ask, ends its turn and reports settled but never answers.
Archived Q settles C independently of membership and delivery, while retaining the missing-ask failure and every deadline observation.
The driver reads the claims to establish C's missing answer as the sole remaining hold.
No decision may precede Q's bound.
A decision is required by bound plus two minutes while both barriers remain blocked.
Each P and Q decision is judged on its time: the decision line, or, for a build that writes none, the start of the issue's first runtime replacement call (`decided-before-bound/SCHED-1`, `decided-by-deadline/SCHED-2`).
All P and Q deadlines are collected before any requirement failure ends the test.
The driver prints `Q-BOUND-OBSERVED` even when the negative control never asks C or decides P.

After Q's deadline, P's call is released independently of the twenty-minute orphan barrier.
Eventual completion is checked separately and receives no two-minute completion limit.
The completed orphan pass must log a step of at least 1,200 seconds.
P's separately logged operation duration must span Q's bound plus two minutes.

## Standing-records case

`records` proves that other issues' standing replacement records delay neither an ask nor a decision at the bound.
The replacement calls of two other issues' rounds fail before they reach the cluster, so each round's record stands, and each read of whether their act was made fails at once.
Once Q's round is recorded open, each such read waits until Q's effective bound plus three minutes and then fails, as reads of an API server that does not answer would.
The wrapper holds reads of those two issues only and never takes the runtime's pod turn.
Q's A and B are asked and answer; B holds its turn open, as in the main case, so the round cannot end while queued C has no ready session.
Q's C launches once the wrapper records a held read in flight, must be ready at least two minutes before Q's bound, and then B ends its turn; C ends its turn and reports settled without answering, so it is Q's only hold.
The fixture selects C independently before reading membership or asks, requires membership on the head, and does not wait for missing membership or asks in archived controls.
The archived standing arm ends C's observed turn and reports once B settles, without waiting for the ask deadline.

Each of Q's asks must come within two minutes of `max(openedAt, LastReady)`, and Q's decision within two minutes of its bound, judged as in the main case.
Neither standing issue may be decided in any round, nor get a runtime replacement call, after the failed call that left its record standing, since every read of its act fails and that record stands to the end of the case.
For each standing issue the wrapper must have held one read from before Q's bound to the hold's end, and the daemon must log a finish of its records over that read with its start, its end and its seconds, which must agree with the time between them within one second.
The `within-30s` checks pass on time and fail only for a miss of more than 30 seconds: they judge the `standing` control.

## Other cases

Each case uses a fresh database and a new daemon process, with no manual reconcile calls.
The script removes its fixture namespace's Sandboxes and claims between cases.

| Case | Required observation |
| --- | --- |
| `unanswered` (U) | A answers and settles, B settles without answering, then delayed queued C becomes ready at least four minutes before the bound; C's pre-answer snapshot stays selected, its ask is timely despite B's missing answer, and C answers and settles at least two minutes before the bound; B is then the sole pre-bound hold, and the decision is due within two minutes of the effective bound. |
| `pause` | A project pause starts with more than two minutes of grace remaining and crosses bound plus two minutes without a decision or replacement; an independently observed active turn prevents pre-bound completion; after overdue resume, isolated from launch decisions, the scheduler rereads claims and holds and decides within two minutes without changing the original opening or bound. |
| `noprocess` | Supported lifecycle actions remove both usable recorded process paths while the actual pod stays readable; the wrapper exposes read-by-issue but no replacement-by-issue; no decision crosses the no-process hold; restoring a usable recorded wait on that real pod clears the hold without new grace. |
| `fallback` | The separate runtime variant exposes valid issue-level replacement; an answered, settled round with no process must decide and actually replace by issue rather than invent a hold. |
| `split` | Two in-flight claim pod records refer to independently readable real pods, with no other hold; the watch starts before the bound, and the split holds from then past bound plus two minutes; settling to one pod permits the real scheduling decision within two minutes. |
| `unread` | The wrapper fails a real pod's read while every other input is valid; no decision or replacement crosses it past bound plus two minutes; restoring the read gives the decision two minutes, not a fresh grace. |
| `gone` | The real runtime confirms the fixture pod is gone; the existing round ends without a replacement call. |
| `restart` | Committed asks remain queued while publication is blocked; daemon restart retains the stored round and row IDs; two scheduling opportunities insert no duplicate; release publishes once on the correct role topic. |
| `nearbound` | Delayed queued C launches during the final minute and must become ready in the round's pod in that minute, before the bound (`nearbound-C-ready`); the driver prints readiness and the effective bound and requires the bound decision without extending grace. |

Before an intentional daemon stop in the restart and split cases, each live agent acknowledges an explicit quiet plan after finishing its earlier HTTP posts.
Only then does the fixture stop the daemon; after boot serves again, it releases that plan.
Unexpected transport errors and non-2xx responses fail the stand-in, except that an update-answer refusal is recorded at the control endpoint and permits the planned turn end and report.

Fixed-bound variants observe continuously so an early crossing followed by recovery still fails.
Each such watch must start before the bound (`watch-before-bound/<variant>`): a watch that starts after it never sees the hold at the bound.
Their setup checks reject unrelated holds rather than treating absence of replacement as proof of the intended hold.

The no-process fixture clears its hold by returning the existing `AwaitingPodRound` response for an independently read, real pod locator on the next launch.
That restores the usable recorded path the scheduler already supports.
It avoids changing the existing launch hook: an ordinary launch with no process after the bound could itself replace the pod before the scheduler observes a restored process.
The physical pod read and subsequent replacement remain real.

In U, A and B receive their asks when the round opens.
A answers and reports settled; B reports settled without answering.
C's independent ready-session snapshot is captured before its membership or ask is inspected.
The fixture explicitly opens C's turn and independently observes its nonzero start and working state before allowing its answer.
Its settlement snapshot must retain the same session and turn start, a matching nonzero end and a background report at or after that end.
After C's timely ask, answer and settled report, the fixture snapshots all claims to establish B's missing answer as the sole hold.
On the head, C must be ready at least four minutes before U's effective bound, and its answer and settled report must arrive at least two minutes before that bound.
A fixture that misses either margin is invalid setup, not a product failure.
Controls retain the readiness margin and independent observations even when the required answer or report fails.
The report retains both moments: C's later answer cannot erase its earlier ask eligibility, and B's hold never excuses C's missing ask.

The pause case follows the daemon's effective bound (`opened + grace` on pinned `main`), not a separate pause-clock formula.
Pause while more than two minutes remain before that bound and maintain the pause past bound plus two minutes.
Record the original opening, effective bound, pause time and resume time independently.
No replacement decision or replacement may cross the pause.

Keep an independently observed real claim in an active turn in the round's pod across pause and resume, through the scheduler decision or its deadline.
The claim must not be failed, passed over, awaiting a pod or already settled.
Capture its session, pod, turn and round-opening evidence before pause and after resume.
Each observation stamps `claimReadAt` immediately after the stored claim read, before machine reads and the real runtime probe.
Its timestamps must satisfy `startedAt <= claimReadAt <= at`, where `at` records probe completion.
Every claim read completed at or before the decision must retain the original identity, member opening and working turn, even when its later probe completes after the decision or deadline.
Every full observation completed at or before the decision must also retain live activity.
The decision's sole unanswered entry must name that session in `working` state.
An independently observed turn end at or before the decision fails; a valid replacement may end the turn afterward.
B's witness opening must match B's own pre-pause opening and be no earlier than the round's earliest member opening.
The scheduler decision retains the earliest member opening and its bound; independently stamped member openings need not be equal.
The active turn prevents completion before the bound but must no longer hold replacement once the round is correctly overdue.

Isolate post-resume launches before they enter a machine decision, through the scheduler decision or its deadline.
That fixture barrier must hold no machine mutex, walk turn or registered replacement operation and must create no replacement hold.
Resume while overdue and require the changed scheduling path to reread current claims and holds.
Once pause is the last applicable hold to clear, require the scheduler's replacement decision within two minutes.
While the resume request runs separately, the fixture reads the atomic project-pause gate directly.
The last held sample's read-start and the first clear sample's read-end bound every possible clearance instant independently of the scheduler and HTTP response.
The decision must be at or after the first clear sample and no later than two minutes after the last held sample.
An ambiguous bracket is refused rather than extending the window to the response time.
Record that decision's origin and effective bound beside the independent active-turn observation.
A launch-path replacement, runtime call or completion alone cannot satisfy the assertion.
Before resume, a separate fixture barrier is installed only at the wrapper's actual `ReplacePod` call, after the scheduler's decision.
It takes no machine mutex, scheduling turn or runtime pod turn and changes no scheduler hold.
The barrier preserves the old process until an independent post-clearance active observation is captured or the original clearance deadline is reached.
An independent timer releases it at that original deadline even while a claim or runtime observation is still waiting.
A late observation of the same uninterrupted active turn can establish activity through an earlier timely decision.
Observation latency neither extends the decision deadline nor creates a scheduler failure.
Release is unconditional on success, assertion failure or an early fixture return, and delegation retains the call's original context.
Release fixture barriers after observing the decision or deadline, on either outcome.
The narrow `TestSchedulingPauseBarrierReleasesWhileObservationIsBlocked` control enters that actual runtime wrapper barrier and blocks an independent observation.
The timer must reach the replacement delegate with the original cancelled call context before the observation returns.
`TestSchedulingPauseBarrierReleasesOnEveryFixtureExit` also exercises early witness release, context cancellation and cleanup.

Keep the original opening and effective bound.
The recorded pre-pause remaining grace must exceed the two-minute post-resume observation window.
This active-turn setup prevents a restarted or pause-extended grace from passing by early completion: the claim would still hold a round that was not yet overdue.
Reject changed opening or bound evidence and a missing scheduler decision by the deadline.
The unreadable-pod gate-bypass control remains separate.
Stopped roles need not run before that overdue decision.
A breaking-drift replacement after resume can discard unpublished work on a pod-owned disk; kept volumes and ordinary-drift workspace rules retain their existing behavior.
This is a source-level consequence, not a reproduced loss or a work-preservation guarantee.

## Driver controls

The complete proof builds five static e2e-tagged test binaries, one at a time.
A grouped proof builds only the selected arms' binaries.
The partial arm needs the base archive and both its boot-seam and scheduling mutations, but not a base binary.
The holdgate arm needs only a checkout copy.
The cases run head-main and head-records first, then the other head cases shortest first, then the base, partial, holdgate and standing controls, so a setup fault every case shares shows in the first case's log.

- `head`: the checkout's working source.

- `base`: an archive of exactly `b7563a8277b6f7c0f422231635dc920d5f053ce0`, overlaid with only the current fixture and its three nil-default boot seams, not a scheduler fix.
  Revision-specific adapters change only fixture setup and compile-time interfaces needed for the supported delayed launch; the archived daemon's production scheduling remains unchanged.
  Runtime wrapper methods keep the archived interface signatures and delegate to that arm's real runtime.

- `partial`: the same exact base, with unchanged `reconcilePodUpdates` moved to its own loop but replacement calls still inline.

- `holdgate`: a scratch copy of the checkout with the unreadable-pod decision gate bypassed at the new scheduling entry point.
  The mutant keeps the real unread observation, valid process and other hold inputs, and downstream replacement checks intact.

- `standing`: an archive of exactly `9b6ba5cb924b896dee803de008261bf209a4629a`, this change before its finish of standing records left the walk's turn, overlaid with only the current fixture.
  Its revision-specific adapters likewise change fixture setup and compile-time interfaces only, never the archived production scheduling.
  The copied App token stand-in uses the archived `ReadToken` signature with its repository list and forwards that list to `outboxTokens.ReadToken`.

Every control is judged on the times it reached: a committed ask row, a runtime replacement call or a decision line against its deadline.
A log line an old build does not write fails no control on its own.
The base must fail on missing or late P and Q C enqueues, read from the committed ask rows, on P's decision before its bound and on Q's decision deadline, both read from the runtime replacement calls, while still collecting Q's observation.
The partial fix must fail Q's enqueue and decision deadlines while P blocks its independent loop inline.
A missing enqueue requires the fixture's anchored `FAIL ask-row/<token>: exactly one committed ask required; got 0`.
A duplicate-row failure alone cannot qualify as missing or late.
A late enqueue requires `FAIL ask-deadline/<token>:` plus that claim's existing `CLAIM-TIMES` committed-row history.
The earliest `rowAt` must be after `max(openedAt, lastReady)` plus two minutes.
A timely first enqueue disqualifies the control even if a later duplicate misses the deadline.
The validator reads all committed rows, without relying on production enqueue logs that an archived daemon does not write.
Base and partial must each establish `ok setup-margin/SCHED-1` and `ok setup-margin/SCHED-2`.
Partial must also establish `ok P-answer-margin` and `ok Q-both-barriers`, and must not print `FAIL P-call-before-Q:` at Q's earlier resume checkpoint.
`P-call-before-Q` has no positive line, and a later passing Q barrier cannot repair that failed precondition.
Holdgate must establish `ok watch-before-bound/unread`; a failed or missing watch window cannot qualify its hold-crossing failure.
Standing must establish `ok setup-margin/SCHED-40`.
Base and partial also require `ok C-turn-started/<issue>` and `ok C-turn-settled/<issue>` for both `SCHED-1` and `SCHED-2`; standing requires both for `SCHED-40`.
These independent observations establish C's working turn and matching end/report before the bound, so a fixture-created running-turn hold cannot qualify a control.
An explicit failure of any setup key required by that arm rejects the control even if it also prints the positive line.
Base's expected `P-call-before-Q` and `Q-both-barriers` failures remain allowed, as do old controls' `Q-sole-unanswered` and absent-instrumentation failures.
The unreadable-pod mutant must fail at `hold-crossed/unread`, not at setup or a timeout.
The runtime's final replacement checks remain real in that mutant.
The standing control holds every walk and ask pass in a held read, so it must miss C's ask deadline and Q's decision deadline by more than 30 seconds each (`within-30s/ask/…-sched-40-tester`, `within-30s/call/SCHED-40`).
Every mutation refuses a missing or ambiguous anchor and touches scratch copies only.
A control that fails to build, boot or meet its setup margins is invalid and never counts as the expected behavioral failure.
Existing tests are not changed or weakened.

The script runs `report` on the captured main and U cohorts, where it must PASS, and then the report's four controls on the same cohort, not on invented successful asks.
It concatenates both cohorts' claims, rounds and snapshots, preserving U's pre-answer C evidence and its later C-settled/B-unanswered evidence.
See [pod-update-scheduling-report.ts](pod-update-scheduling-report.md).

## Structured production log contract

The daemon emits the following JSON log records.
Times are UTC RFC 3339 with subsecond precision, and durations are numeric seconds.
Machine timestamps are compared with independent Postgres snapshots at `timestamptz` microsecond precision; all deadline inequalities remain exact.
The fixture reads the actual records; its own observations do not stand in for missing logs.

### Ask enqueue

`supervise: pod update ask enqueued` records each committed claim ask.
Its fields are `issue`, `round`, `pod`, `claim`, `role`, `session`, `enqueuedAt`, `roundOpenedAt` and `lastReady`.
`claim` is the full token, including for an own-role claim.
Identity and opening/readiness times must match the independent snapshot.
The enqueue time must agree with the committed fixture row within two seconds.
Log only after commit, never for a refused or no-op enqueue.
An ask is written only for a claim whose stored state records the round.
A claim that starts or resumes in the pod of an open round is first sent the round's open, by the walk or by the ask-only pass, and is asked at the first pass after its machine records the round and its agent is ready.

### Replacement decision

`supervise: pod update replacement decided` records `issue`, `round`, `pod`, `decidedAt`, `roundOpenedAt`, `effectiveBound`, `atTheBound` and `unanswered`.
`unanswered` is an array of objects with `claim`, `role`, `session`, `state`, `lastReady` and `deliveryState`.
Delivery states are `unasked`, `queued`, `delivered` or `unknown`, read from the claim plus queued rows.
A delivered claim mark remains `delivered` even when the queued-row lookup fails; claims without that mark are `unknown`, not `unasked`, after a failed lookup.
`deliveryStateError` records that lookup's error, or `null` after a successful read.
The lookup failure also keeps its error log and does not hold an otherwise-authorized replacement.
A preserved hold emits no replacement decision.
The line is emitted only after the operation's cache check finds the replacement repository's cache ready and the fresh replacement gates pass, before workspace and runtime work, never for an asynchronous dispatch alone.
A cache hold and a probe emit none.
A launch that replaces the round's pod itself writes this line and the operation line with `atLaunch` set to `true`, and decides after its read of the workspace, not before it.
The proof judges the scheduler, so it leaves out each line that carries `atLaunch`.

### Completed orphan sweep

`supervise: orphan sweep completed` records `startedAt`, `completedAt`, `seconds`, `claimsSeconds`, `orphansSeconds`, `replacementHoldsSeconds`, `pluginRefreshSeconds` and `backstopSeconds`.
Each completed pass names every step's duration, including zero work.
Pod-update scheduling and the repository cache pass are not part of this pass, so it has no field for either.
The cache pass logs its own line, `supervise: repository cache pass completed`.
The twenty-minute barrier must be attributed to `orphansSeconds`.

### Completed scheduling pass

`supervise: pod update scheduling pass completed` records each pass once, with `mode` (`walk` or `asks`), `startedAt`, `completedAt`, `seconds`, `claimsSeconds` and `activeOperations`.
A `walk` pass adds `walkSeconds` and `dispatchSeconds`, and an `asks` pass adds `asksSeconds`; neither carries a step field of the other mode.
The durations measure the pass's actual claim read, full walk, ask-only settlement and asynchronous dispatch work, including zero work.
Each is nonnegative, and their sum exceeds `seconds` by no more than two seconds.
They include no asynchronous replacement time.
`activeOperations` is read once the pass's work is done, from the same bookkeeping that keeps recovery away from live operations, so it counts each issue whose replacement runs and each issue whose standing records are being finished.

### Completed replacement operation

`supervise: pod update replacement operation completed` records `issue`, `round`, `pod`, operation identity `operation`, `startedAt`, `completedAt`, numeric `seconds` and `outcome`.
`startedAt` is the decision for a decided replacement, so the line covers its workspace read, and the probe's start for a probe.
An operation that a gate or a cache hold stops before any read writes no line.
`outcome` is `completed`, `refused`, `released`, `error`, `kept`, `unrecorded`, `cache-wait` or `cancelled`, and an `error` field carries the error where there is one.
The outcome `error` covers a runtime call that failed, a store that refused to finish the replacement's record, and a probe whose context ended, its last cache check included.
`released` is a call that the project release's hold refused: the record is forgotten, nothing was replaced, and the round stays open.
`kept` is a replacement or a probe whose read of the workspace kept the pod and whose keep was recorded, and `unrecorded` a replacement whose record, or a keep whose record, the store refused, which leaves the round open; neither names an operation, so `operation` is empty.
`cache-wait` is a decided replacement that found the replacement pod's repository cache not ready, or its repository unread, after its read and before it wrote a record, or a probe whose read ended without keeping the pod and whose check at that end still found the cache held: it names no operation, and the next walk decides the round again.
`cancelled` is a probe that found the cache ready before its read ended, or at its check when the read ended: it dropped the read, which keeps nothing, and asked for a walk, which decides the round on a read of its own.
A cache found not ready by the runtime's last check inside the call is `refused`, with the operation of the record it forgets.
A record that another act's finish took is `completed`: the pod was replaced, and that finish ended the round as its act.
Emit once per actual operation, including a deliberately held call that expires, and once per keep, probe or refused record, separately from sweep timing.

### Completed standing-records finish

`supervise: pod update standing records finish completed` records `issue`, the number of its standing `records` the finish was handed, `startedAt`, `completedAt` and numeric `seconds`.
Emit once per finish, whatever it decided of each record: that is how long the issue stayed out of the walk's decisions and the controller's requests.

A launch into a round's pod after its bound retains the existing launch behavior; this proof makes no work-preservation claim for it.

## Commands and evidence

Run the checks on the execution routes described above:

```sh
bash -n scripts/e2e/pod-update-scheduling-kind.sh
shellcheck --norc --severity=error --format=gcc -- scripts/e2e/pod-update-scheduling-kind.sh
CGO_ENABLED=0 go -C packages/daemon test -c -tags e2e -o "$TMPDIR/pod-update-scheduling.test" ./internal/daemon
LEGION_E2E_IMAGE=<worker-image>@sha256:<digest> bash scripts/e2e/pod-update-scheduling-kind.sh
bun scripts/e2e/pod-update-scheduling-report.ts report <evidence-directory>/cohort.json
bun scripts/e2e/pod-update-scheduling-report.ts controls <evidence-directory>/cohort.json
```

The syntax, ShellCheck and compile commands should exit zero with no diagnostic.
A successful complete runtime proof ends with `pod update scheduling kind e2e: PASS in <seconds>s (evidence: <directory>)` and exits zero.
It prints that line through `lib/run-verdict.sh`, only for a run that reached its last check, so a run a signal ends reads FAIL.
A head case holds only when its driver exits zero and prints its test's own `--- PASS` line at line start, optionally preceded by the Go output marker `\x16`: a driver that skipped, or whose `-test.run` matched no test, exits zero too.
The receipt command applies that same case validator during live execution and offline verification.
A failed control must still print its named missing-ask, decision or hold-crossing failures, not a setup or timeout failure.
`OBSERVATIONS-COMPLETE` records completed deadline collection; the validator separately requires the control arm's setup margins, answer margin and runtime-barrier evidence.
Each case's driver log carries `IMAGE-PROBE-STAND-IN runtime=*sandbox.Runtime`, which the image-probe stand-in prints when boot hands it the Sandbox runtime.
The script fails a case whose driver log lacks that line.
The evidence keeps each case's driver output, actual daemon JSON log, independent claim snapshots, captured enqueue rows and publication times, runtime-call intervals, the cohort report input and the output of the report and its controls.
On failure it also keeps the cluster dump.
The script deletes its cluster, containers, archive trees, binaries and caches on exit.
The script sets `GOFLAGS=-modcacherw` so Go leaves the module cache writable for the EXIT trap to remove.
