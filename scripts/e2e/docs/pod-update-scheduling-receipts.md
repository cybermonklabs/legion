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
| `report` | Required only for `head-main-holding` |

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

`report` holds artifact references named `mainCohort`, `holdingCohort`, `combinedCohort`, `reportOutput` and `controlsOutput`.
The first two must be the corresponding selected cases' cohort references.
The combined object is the main object with both claims arrays and both rounds arrays concatenated, and `observedAt` taken from H.
The retained report must exactly match a fresh `evaluate` result and its PASS line.
The retained controls output must exactly match a fresh run of all four controls and their PASS line.

## Verification rules

Verification accepts fourteen groups once each with their exact fifteen-case assignment, not merely fourteen names and fifteen globally known cases.
It rejects an absent, duplicated or unknown group and any missing, duplicated, unknown or misplaced case.
All tested SHAs must equal the supplied full SHA, both control pins must match, and every revision must use one image digest across the receipts.
Each image version must name its arm's revision.
Every referenced artifact must exist and match its SHA-256, and retained status and executable-hash files must match their receipt fields.

A head case requires status zero, its own Go test's `--- PASS: <test> (` at line start with an optional leading `\x16`, and `IMAGE-PROBE-STAND-IN runtime=*sandbox.Runtime`.
A control requires a nonzero status, `OBSERVATIONS-COMPLETE`, the same image-probe marker, and every named behavioral failure for its arm.
Base and partial require Q's bound observation and enqueue and decision failures; base also requires P's enqueue and pre-bound decision failures.
Holdgate requires H's hold-crossing failure.
Standing requires C's ask and Q's decision failures beyond thirty seconds.
A setup failure or an unmatched test cannot supply those observations.

Verification also requires the combined cohort to equal the two retained cohorts' combination, both cohort provenances to name the tested SHA, the report verdict to pass, and all four controls to run cleanly.
No receipt success flag is trusted.
Only a complete accepted set prints `pod update scheduling kind e2e: PASS (verified complete proof receipts)`.
The SHA-256 references detect changed retained bytes; receipts are not signed attestations.

## Narrow behavioral test

```sh
bun test scripts/e2e/pod-update-scheduling-receipts.test.ts
bazel test --config=ci //scripts:bun_test_pod_update_scheduling_receipts
```

The test constructs explicitly synthetic evidence in its own temporary directory.
It accepts a complete set and refuses missing or duplicated groups, misplaced cases, mixed revisions or digests, setup-only controls, missing PASS lines, changed statuses and missing or edited evidence.
It also checks the report combination and controls, the default case order, every group's case selection, and selector refusal before setup tools can run.
It runs `--build-only` for one head group with stand-in `go` and `git` commands, and requires one driver build and no image or cluster tool.
The Bazel target is small, has a sixty-second deadline and one shard, and declares the shell entry point, the shell helpers it sources, the inventory helper and the report evaluator as inputs.
