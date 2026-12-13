# project-privacy.sh

Runs the canonical project-privacy process checks with separate positive and wrong-build arms.
Its registry, assertion ledger and evidence writer reject an incomplete run, including a successful client that reports no behavior.
Launcher checks run in `grade` and other checks in `builds`.
The runner's Bun regressions are not privacy-check results.

Run the exact command and complete required-case set from the check's Verification document.
The common interface is:

```sh
bash scripts/e2e/project-privacy.sh \
  --check "$PRIVACY_E2E_CHECK" \
  --head "$PRIVACY_E2E_HEAD" --base "$PRIVACY_E2E_BASE" \
  --evidence-dir "$PRIVACY_E2E_EVIDENCE_DIR" \
  --required-cases "$PRIVACY_E2E_REQUIRED_CASES"
```

`--help` lists the registered checks and their executors.
The daemon checks and `c-all-public` require the namespace-capable `grade` route.
The local stack's only projected-token closing confirmers are `session-watch=system:serviceaccount:harness:watch` and `store-fence=system:serviceaccount:harness:fence`.

`lib/project-privacy/catalog.json` holds the selected case identities and their negative-control specifications.
`behaviors.json` holds the source-defined full tables, state/requirement rows and implicit matrices beneath those identities.
`registry.ts` assigns every row an assertion identity and its concrete component client.
A selected top-level case owns its whole table, including children not repeated in the command.
Neither case selection nor client output can remove those rows.

The checkout must be clean at the full supplied head.
The driver verifies that the public remote serves that exact pushed object, and records advertised refs and submission provenance.
The comparison base must be a full commit object; it is recorded, not required to be an ancestor.
`TMPDIR`, builds, control overlays, generated credentials and evidence remain outside that checkout.
Each attempt gets a fresh UUID directory under `--evidence-dir`.
Positive and control arms each have their own `manifest.json`, `cases.jsonl`, `summary.json` and client log.
The attempt's manifest points to its arm directories, and its summary preserves the original failing exit status.

## Component-client interface

The driver invokes only the canonical check's component: `broker.sh`, `dispatch.sh`, `listener.sh` or `daemon.sh`, under `lib/project-privacy/`.
An absent client fails explicitly.
These clients implement the actual behaviors and protection-only overlays; the accounting code does not replace a component's decision.

First the driver runs `bash <client> --controls --check <check-id>`.
That command writes one JSON array, with no setup logs on stdout.
Each entry has `id`, `matches`, `protection`, `overlay`, `binary` and `obligations`.
Each element of `matches` has `case`, `row`, `assertion` and the registered `mismatch`.
Several matches are allowed only where one overlay removes one protection and so fails each of those assertions; the arm is caught only when every match fails for its mismatch.
`obligations` lists the canonical negative-control obligation IDs the control exercises.
The driver rejects an empty matrix, duplicate/unknown IDs, an unknown matching assertion or an omitted obligation.
Each source obligation's complete wrong behavior remains required; a matrix must split distinct protections rather than claim unrelated faults are equivalent.

For each positive or control arm it then runs `bash <client> --run-file <private-json>`.
The file contains the complete check registry, head/base inputs, attempt/arm identity, source provenance, arm work/evidence paths and `credentials_file`.
The client keeps generated credential values in that private JSON array, never in evidence.
The driver supplies isolated HOME/TMPDIR and no ambient broker, GitHub or cluster credential.
Stdout is a JSONL observation protocol; diagnostics go to stderr.
Only these messages are accepted:

- One `ready` object, with nonempty `processes`, `binaries`, `authentication`, `configuration` and `time_bounds`.
  Each process has `name`, actual `pid`, `/proc` `start_time` and bound `address`.
  Each Go binary has `name`, `path`, `source_root` and actual `sha256`.
  The changed control binary additionally has `overlay_file` and `overlay_sha256`; its replacement files remain outside the clean checkout.
  The driver checks actual process starts, executable hashes, source revisions, Go VCS stamps and overlay/replacement hashes.

- A `checkpoint` object after readiness, with a unique `id` and the same process, binary, authentication, configuration and time-bound fields.
  It records later process identities after a restart and elapsed observations without creating a case result.
  The manifest retains each checkpoint separately.

- An `assertion` object with `case`, `row`, `assertion`, nonempty sanitized `observation` and `outcome` (`passed`, `failed` or `skipped`).
  A failure also identifies its `category` (`behavior`, `build`, `startup`, `authentication`, `timeout` or `fixture`) and, for the intended wrong behavior, the registered `mismatch`.
  The registry supplies the expected predicate; a printed name or Go PASS line supplies none.

- A `terminal` request with `case` only.
  It supplies no outcome: the driver derives that from completed assertions and child results.
  Children must finish before their parent.
  Duplicate assertions/terminals, missing rows, skipped assertions and failed or absent children fail the arm.

A control establishes a catch only when its matching behavior assertion observes the intended mismatch.
The raw failing assertion stays failed in its ledger; `ok` in that control's summary means the intended counterexample was caught, not that a privacy case passed.
An unrelated failure, timeout, startup error or failed authentication cannot establish a catch.
A zero client exit without the complete ledger still fails.
The EXIT trap uses `run_end`/`run_verdict` and never turns teardown success into a passing run.
Before evidence may be uploaded, the runner scans every evidence file for the run-generated credentials and encoded forms; a hit or unsafe evidence file fails the run.

Runner unit/regression command:

```sh
bun test scripts/e2e/lib/project-privacy.test.ts
```

This command tests accounting failures and source inventories only.
It produces no formal privacy-check result.
