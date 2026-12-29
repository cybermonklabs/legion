# et-adds repair ledger

Workspace: `/legion/scratch/tmp/et/ws/adds`.
Production comparison: `8a9a52b2f0fc0abe6c6c142f3fe7961a11ec60b4`.
Tests-first comparison: `b7b5ab532975cabd172bbcfd535304c46a2c2426`.
et-seams comparison: `9884860aaac6a1217b1eb8f901d35ff8d0f3c8b4`.

Accepted scope: repair et-adds under docs/pmdoc/api, preserve inherited changes and the frozen guard oracle, prepare only focused remote checks and reached controls. No builds, tests, vet, lint, formatting, commits, pushes, Jobs, queue edits, or changes to ws/row-docs in this session. Parent owns remote execution and integration.

Read the four assigned skills and every assigned guide. Read the test-writing reference before editing the counter fixture. Dispatch search and INFRA-7364 issue read succeeded. Memory graph dossier for INFRA-7364 returned no documents. The assignment and existing Dispatch plan task supply the accepted work; the parent owns its record.

Reuse lookup: checked `/legion/scratch/tmp/et/ws/adds/.codegraph/legion-warm.lock`; no live lease. The workspace has no `.codegraph` index. No index built. Narrow source reads traced `guardCoverage.collect`, `applyGuardedBatch`, `runBatchWithFootnotes`, `readReplacementWith`, `readKept`, `blockIDOfText`, and existing table insert fixtures. Existing counters, service helpers, coverage collector, and oracle remain the verification surface.

Observed RED evidence: `/legion/scratch/tmp/legion-remote-test-20261229T113131Z-753a0ceebfb9-450c.log` reports the frozen guard test failed after 13.63 seconds; its seed/details are omitted by the old proof driver's truncation. Both row-counter cases failed before a parse assertion because `"r"` matches two places. Other counter cases passed at head. pmdoc and 35 API cases passed in that run. Parent asked to recover the exact head guard failure, or run the frozen oracle with full output if its mktemp output was not archived.

Ruling: make the row cell quote unique in the counter fixture, preserving every parse count and stored-text assertion — the original quote also matches `Intro.`, so it never reaches the behavior this case must measure — if wrong, the focused head run will report a row refusal or parse discrepancy.

Applied: rename the shared fixture cell and matching row anchor from `r` to `row-cell`, including expected stored text. Frozen `guard_coverage_hooks_test.go` unchanged. No production edits yet.

Remote verification pending. No pass claimed.

Parent confirmed that the old driver discarded the oracle failure detail and queued a full-output rerun at `753a0ceebfb94ca3482825d468755fe4e6e93609`. Latest instruction: finish the handoff after the private-index check; do not wait only for that remote result or change production from runtime alone.

Prepared focused `run.sh`, the fixture patch/source, and a tests-first patch that adds only the corrected counter test to pinned et-seams. Final private-index application check exited 0: first-commit.patch applies to et-seams; repair.patch applies to pinned et-adds; controls 4, 6, 7, and 8 each apply after repair. No runtime check was run.

The obsolete first-commit rollback depended on `guard_coverage_test.go` and stale BUILD context. The replacement avoids that rollback and reuses the counters already present in et-seams. Full output and limits are in `report.md`.

Self-review: only mechanical fixture text substitution in the working copy; every assertion preserved. No simplification applied. Proof runner source reviewed without running or linting it. No extra worker started.

Read-only propagation check found the same ambiguous fixture in ws/row-docs. Parent must apply the fixture substitution there while retaining that branch's existing edits. No other working tree changed.
