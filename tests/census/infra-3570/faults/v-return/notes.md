# v-return fault notes

- The joined tests and their Bazel parts are on branch infra-3570/tests-12-return at 71e919d0 (no PR; new test files and their parts only). The same rows stand for v-return-combined with its own sha256.
- The eight older treatment rows are kept. Eight composed parts carry the check's story on real scratch Dispatch and the controlled runtime:
  - `TestComposedWorkflowReturnLifecycleLive`: failed-review, standalone-tester, acceptance-returns-tester, prerequisite-tester and standalone-planner.
  - `TestComposedWorkflowReturnRoundLinksLive`: prerequisite-tester and standalone-planner. Faults 2-5 share the first case and faults 6-7 the second, each failing at its own assertion.
  - `TestComposedWorkflowReturnSixRoundsLive/six-rounds`: one issue through six rounds. At each of three boundaries (before the third failure, after the third return, after both sixth-round passes) the test queues a marker role message and waits until the issue's notice and role-message rows, leased and deferred ones included, have drained before it reads the listener.
- Build cluster, run 20270102T133011Z-71e919d0b2a1-f714 at 71e919d0: all eight parts passed in 10.3-25.0 s (the six-round part 25.0 s). The archive keeps each target's undeclared outputs, including the worker logs of the six-round part.
- Each fault 1-11 has one control row. On the cluster each was red at its own Expect, and no Expect matched a base log:

| Fault | Part | Fails at |
|---|---|---|
| 1 (1.2) | failed_review | the first successor returns more than the failed work |
| 2 (2.2) | links_prerequisite_tester | the implementer leaves its blocked state after its prerequisite failed |
| 3 (3.2) | links_prerequisite_tester | no failure round names the failed prerequisite attempt |
| 4 (4.2) | links_prerequisite_tester | the prerequisite tester's successor links no failure round |
| 5 (5.2) | links_prerequisite_tester | the implementer's successor links no failure round |
| 6 (6.2) | links_standalone_planner | the planner's retry links no failure round |
| 7 (7.2) | links_standalone_planner | no failure round names the failed planner attempt |
| 8 (8.2) | acceptance_returns_tester | the first successor returns more than the named test |
| 9 (9.2) | six_rounds | the implementer after three failed rounds gets coordination=false |
| 10 | six_rounds | the architect receives a separate notice between the third-round boundary and the capture |
| 11 (11.2) | six_rounds | the fourth implementer attempt's real take?return=true is refused with HTTP 409 (three starts) |

- 11.2 observes the real `POST …/take?return=true` response through a proxy behind the test's Dispatch proxy; its Expect names the 409 and the three-start refusal, so another refusal does not match.
- -race outside Bazel passed for the six-round and both round-link cases.
- Product gaps: none.
