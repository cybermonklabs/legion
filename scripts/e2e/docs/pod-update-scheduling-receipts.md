# pod-update-scheduling-receipts.ts

This Bun command owns the [kind proof](pod-update-scheduling-kind.md)'s single group-to-case inventory and case validator.
The shell entry point calls it before setup to parse selection, after each driver to validate its original exit status and log, and after successful checks to write receipts.
Offline verification uses the same inventory and validator and the [report evaluator and controls](pod-update-scheduling-report.md).
It reaches no cluster, registry or service and builds no driver.

Use the shell entry point for the public interface:

```sh
bash scripts/e2e/pod-update-scheduling-kind.sh --list-groups
bash scripts/e2e/pod-update-scheduling-kind.sh --verify-receipts <full-tested-SHA> <receipt.json>...
```

The helper's entry points are:

```sh
bun scripts/e2e/pod-update-scheduling-receipts.ts select [<proof-selector>...]
bun scripts/e2e/pod-update-scheduling-receipts.ts validate-case <case-id> <driver.status> <driver.log>
bun scripts/e2e/pod-update-scheduling-receipts.ts write <evidence-directory> <group> <tested-SHA> <head-image> [<base-image> <standing-image>]
```

`select` lists groups or verifies receipts directly for those modes.
For a run or a build it prints one `name=value` line for each of `mode`, `groups`, `cases`, `arms`, `base` and `standing`, with the names of a list separated by spaces.
The shell entry point reads those lines as data and refuses a name it does not know, so nothing the command prints runs as shell.
For run and build modes it emits shell assignments containing only inventory values.
Malformed selectors exit two; evidence or case failures exit one and name the receipt or log plus a rule kind.
`write` requires the evidence files already present and revalidates the whole group before atomically renaming its receipt into place.
It refuses an existing receipt.

## Receipt schema

Each receipt is one JSON object with these fields:

| Field | Value |
| --- | --- |
| `schema` | `1` |
| `group` | One name from `--list-groups` |
| `testedSha` | The full forty-hex tested commit SHA |
| `baseSha` | `b7563a8277b6f7c0f422231635dc920d5f053ce0` |
| `standingSha` | `9b6ba5cb924b896dee803de008261bf209a4629a` |
| `images` | Exactly one image entry for the head and each selected control revision |
| `cases` | Exactly the group's case entries, in inventory order |
| `report` | Required only for `head-main-unanswered` |

Each `images` entry holds `revision`, `digest` and `version`.
`digest` is `sha256:<64 lowercase hex>`.
`version` is an artifact reference to the captured image's `legion version` output, whose first line must name that revision.
The driver and broker always use the head image; base and partial daemon arms use the base image, standing uses the standing image, and holdgate uses the head image.

Each `cases` entry holds:

| Field | Value |
| --- | --- |
| `id` | `<arm>-<variant>`, exactly as assigned to its group |
| `test` | The selected Go test name |
| `armRevision` | The full source revision of the daemon arm |
| `driverImageDigest` | The head image's digest |
| `armImageDigest` | The selected daemon arm's image digest |
| `driverExecutableSha256` | The selected binary's SHA-256 before execution |
| `exitStatus` | The driver's original exit status, from zero through 255 |
| `artifacts.driverLog` | `driver.log` |
| `artifacts.exitStatus` | `driver.status`, holding the original status and a newline |
| `artifacts.driverExecutableHash` | `driver-executable.sha256`, holding the executable hash and a newline |
| `artifacts.daemonLog` | `daemon.jsonl` |
| `artifacts.podsLog` | `pods.log` |
| `artifacts.cohort` | `cohort.json` |

An artifact reference is `{ "path": "<relative-path>", "sha256": "<64 lowercase hex>" }`.
Paths are relative to the receipt, not the working directory.
Sibling evidence can use `..`, so retain the evidence tree's layout when copying a group.
The executable is removed with the build scratch tree; its retained hash file binds the receipt to the hash captured before the driver ran.
The per-case cohort retains the independently selected snapshots, enqueue rows, publication observations and runtime intervals collected by the fixture.
Every case's cohort must be a schema-one object with `source: "fixture"` and `claims`, `rounds` and `slowSteps` arrays of objects.
Its `provenance` records the driver's run environment:

| Field | Value |
| --- | --- |
| `arm` | `LEGION_E2E_ARM`, matching the inventory's arm |
| `variant` | `LEGION_E2E_CASE`, matching the inventory's variant |
| `revision` | `LEGION_E2E_REVISION`, matching the case's `armRevision` |
| `image` | `LEGION_E2E_IMAGE`, a nonempty image reference followed by `@` and the case's `armImageDigest` |
| `configuration` | The fixture's existing captured daemon settings, including `runtime.kubernetes.image` pinned to the case's `armImageDigest` |

The runner supplies all four identity inputs to every case, including the archived controls.
The fixture requires them before starting the daemon.
Base and partial provenance uses the pinned base revision and image; standing uses its own pin; head and holdgate use the tested revision and head image.
Synthetic test evidence retains `synthetic: true` and uses those same arm-specific identities with synthetic image references.
Receipts and cohorts remain schema one, but cohorts without these observed identity fields are refused.
The configured image is read from `api.SettingsOf(r.cfg)`, independently of the environment image.
Both digests must match the case's verified arm image.
A missing, malformed or contradictory configured image is refused as `cohort-configured-image`, naming `provenance.configuration.runtime.kubernetes.image`.

`report` holds artifact references named `mainCohort`, `unansweredCohort`, `combinedCohort`, `reportOutput` and `controlsOutput`.
The first two must be the corresponding selected cases' cohort references.
The combined object is the main object with both claims arrays, both rounds arrays and both snapshots arrays concatenated, and `observedAt` taken from U.
The retained snapshots preserve U C's independent pre-answer eligibility and its later answered, settled state beside B's sole unanswered hold.
The retained report must exactly match a fresh `evaluate` result and its PASS line.
The retained controls output must exactly match a fresh run of all four controls and their PASS line.

## Verification rules

Verification accepts fourteen groups once each with their exact fifteen-case assignment, not merely fourteen names and fifteen globally known cases.
It rejects an absent, duplicated or unknown group and any missing, duplicated, unknown or misplaced case.
All tested SHAs must equal the supplied full SHA, both control pins must match, and every revision must use one image digest across the receipts.
Each image version must name its arm's revision.
Every referenced artifact must exist and match its SHA-256, and retained status and executable-hash files must match their receipt fields.

A head case requires status zero, its own Go test's `--- PASS: <test> (` at line start with an optional leading `\x16`, and `IMAGE-PROBE-STAND-IN runtime=*sandbox.Runtime`.
`head-pause` must also retain one `DECISION-TIMES` row that passes the report's clearance-bracket, independent active-turn and scheduler-boundary checks.
The writer and offline verifier also require its cohort to retain exactly that same round object, including its identity, member observations, clearance and decisions.
A valid driver row cannot excuse a missing, duplicated or contradictory cohort round, even when its artifact hash is recomputed.
Every active-turn observation requires ordered `startedAt`, `claimReadAt` and `at` timestamps.
`claimReadAt` records stored claim-read completion before the runtime probe; `at` records probe completion.
A claim read completed at or before the decision cannot contradict the original identity, member opening or working turn, even when the probe completes after the decision or deadline.
The shared report validator enforces this rule during case validation, receipt writing and offline verification.
A control requires a nonzero status, `OBSERVATIONS-COMPLETE`, the same image-probe marker, and every named behavioral failure for its arm.
Base and partial require Q's bound observation and a missing or late first C enqueue and decision failure; base also requires P's missing or late first C enqueue and pre-bound decision failure.
Both require `ok setup-margin/SCHED-1` and `ok setup-margin/SCHED-2`.
Partial additionally requires `ok P-answer-margin` and `ok Q-both-barriers`, and refuses `FAIL P-call-before-Q:` at Q's resume checkpoint.
`P-call-before-Q` has no positive line.
A later passing Q barrier does not excuse either failed P precondition.
Holdgate requires the unreadable-pod hold-crossing failure and `ok watch-before-bound/unread`, with no failed watch-window setup.
Standing requires C's ask and Q's decision failures beyond thirty seconds.
Standing also requires `ok setup-margin/SCHED-40`.
Base and partial require `ok C-turn-started/<issue>` and `ok C-turn-settled/<issue>` for `SCHED-1` and `SCHED-2`; standing requires them for `SCHED-40`.
The matching turn must end and its report settle before the bound, independently of membership, delivery or an accepted answer.
Each required setup key must have its exact positive line and no `FAIL <key>:` line, even if `OBSERVATIONS-COMPLETE` and all expected behavioral failures are present.
Base's expected `FAIL P-call-before-Q:` and `FAIL Q-both-barriers:` remain allowed.
Old controls may also fail `Q-sole-unanswered` and instrumentation checks that their daemon source does not implement.
A setup failure or an unmatched test cannot supply those observations.

An anchored `FAIL ask-row/<token>: exactly one committed ask required; got 0` establishes a missing enqueue without requiring new production log markers.
A nonzero row count alone does not establish a missing or late enqueue.
For a late enqueue, the validator requires that token's `FAIL ask-deadline/<token>:` and its existing `CLAIM-TIMES` observation.
That observation must identify the selected issue's tester claim and retain a nonempty `committedRows` array with valid `rowAt` timestamps.
The earliest committed time must be strictly later than `max(openedAt, lastReady)` plus two minutes, compared at RFC 3339 nanosecond precision.
A timely first row followed by a late duplicate does not qualify.
This uses the fixture's complete committed history, not its production-log-derived `enqueues`, so an archived daemon's absent instrumentation cannot hide a timely row.
The live CLI, receipt writer and offline verifier use the same retained driver-log observation.
Positive head cases still fail when the fixture rejects duplicate committed asks and returns a nonzero status.

Verification parses every case's cohort and compares its observed arm and variant with the inventory, its revision with the case's verified arm revision, and both its environment and configured worker-image digests with the case's verified arm image.
It rejects malformed or contradictory cohort evidence even when the artifact hashes have been recomputed.
The main and U report still requires their exact combination, a passing report verdict and all four controls running cleanly.
No receipt success flag is trusted.
Only a complete accepted set prints `pod update scheduling kind e2e: PASS (verified complete proof receipts)`.
The SHA-256 references detect changed retained bytes; receipts are not signed attestations.

## Narrow behavioral test

```sh
bun test scripts/e2e/pod-update-scheduling-receipts.test.ts
bazel test --config=ci //scripts:bun_test_pod_update_scheduling_receipts
```

The test constructs explicitly synthetic evidence in its own temporary directory.
It accepts a complete set, rewrites every group through the receipt writer, and refuses missing or duplicated groups, misplaced cases, mixed revisions or digests, setup-only controls, missing PASS lines, changed statuses and missing or edited evidence.
For every case it changes each observed identity field independently while updating the artifact hash, and requires a provenance refusal rather than a hash refusal.
It checks malformed non-report cohorts, a gone cohort relabeled as pause, failed or missing setup margins, contradictory setup lines, partial P precondition failures and a missing partial runtime barrier.
It exercises U C's missing ask despite B's unanswered hold, preserves C's pre-answer eligibility after its later answer and report, and rejects an early U decision while B is the sole hold.
Missing readiness or bound evidence stays inconclusive; later completion neither excuses a missing due decision nor invalidates a timely decision.
Controls require C's later answer and settlement and B's sole unanswered-hold evidence; recombination refuses a combined cohort that drops those retained snapshots.
The test changes C's working observation, turn identity, zero or reversed start/end and report time independently and requires the report controls and receipts to refuse each otherwise valid input.
Pause refusals change the independent post-resume witness, decision state/session, pre-decision end or clearance bracket while keeping the surrounding successful case.
The pause report, case validator, receipt writer and verifier reject each such input; an end caused by replacement after the decision remains valid.
The positive pause fixture uses distinct earliest-member and B-member opening times and retains matching `SCHED-10` claim and round evidence.
A changed post-resume B opening or a member opening before the round fails the pause proof.
The tests retain a valid post-resume sample beside each contradictory pre-decision claim, session, pod, generation, process, round, member opening or turn start.
They place each contradictory sample both before and after the matching one.
All report and receipt checks must reject both orders.
The positive controls also retain an active observation that finishes after the original deadline beside an earlier timely decision, without extending that decision's window.
Eight independent controls retain a valid initial post-resume witness beside a changed member opening read before the decision, with the later probe completing either after the decision or after its deadline.
The report, driver validator, writer and verifier must each refuse both completion variants.
Missing, malformed or reversed claim-read timestamps are refused through those same paths.
Positive controls distinguish a matching pre-decision claim read followed by an inactive post-decision probe from a contradictory claim read, and permit a changed claim read completed after the decision even when observation began before it.
Separate cohort-only mutations retain a valid driver row while removing, duplicating or contradicting the cohort round; both the writer and verifier refuse them.
It changes the configured image independently for every report and non-report cohort, recomputes artifact hashes, and requires both verification and the writer to refuse the evidence.
Its live CLI, writer and offline controls distinguish missing and late first enqueues from timely duplicates, including a timely first row followed by a late second row.
The report CLI is exercised with the captured synthetic combination, a missing C enqueue, missing readiness and malformed JSON; the expected exit statuses are zero, one, two and one.
Expected base barrier failures and old controls' absent instrumentation remain accepted.
It also checks the report combination and controls, the default case order, every group's case selection, and selector refusal before setup tools can run.
It runs `--build-only` for one head group with stand-in `go` and `git` commands, and requires one driver build and no image or cluster tool.
The Bazel target is small, has a sixty-second deadline and one shard, and declares the shell entry point, the shell helpers it sources, the inventory helper and the report evaluator as inputs.
