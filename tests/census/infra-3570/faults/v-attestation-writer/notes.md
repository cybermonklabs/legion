# v-attestation-writer fault notes

- The joined test `TestOnlyTheIssueDaemonPublishesAnOutsideReview` and its Bazel part `//packages/envoy/internal/dispatch/api/tests/workflow:outside_review_publication_test` are on branch infra-3570/tests-12-attest at 89507802, on top of PR #22119's head 3d790208 (no PR of its own). These rows wait for #22119: patches 1 and 5 touch code that only #22119 adds, so they apply at that head and not at main.
- The test runs on real scratch Dispatch. The issue daemon and the reviewing project's daemon each take their part through the signed routes; each review's report, its handoff, its pull assignment and its stored launch binding are read back from Dispatch. After the first write and after the retry, the test snapshots every attestation and attestation-run row (full rows, all columns) and requires each refused write to leave them unchanged.
- Build cluster, run 20270102T133338Z-89507802c8d3-9324 at 89507802: the base passed twice (9.8 s and 9.7 s). Each fault 1-10 failed, and each Expect matched exactly once in its own test log and never in a base log. For faults 6-10 the first failing line is the "as written" read; the Expect names the later "as listed after the retry" read of the same record.
- The part's database-skips check accepts a `-run` filter only as an anchored alternation, `^(Name|...)$`; a bare `^Name$` fails the target although the test passes.
- -race outside Bazel passed.
- Product gaps: none.
