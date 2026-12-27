# Run or carry at 0f3a777d, the pushed head of #12926, Verification v45, spec v38

Head `0f3a777d0b5a63a5704f93331335b2ebb5d123ac`, tree `ad12d401ecf25c1765459956314caf2b5b3366a7`. It is two commits after `7d289647`:
- `21b101a7`: comments and documents, and one stricter count in an outbox test (`diffs/last-21b1.diff`).
- `0f3a777d`: three test files of internal/bus. Four tests lose their real-time limits (`diffs/last-0f3a.diff`).

No product code changed since 7d289647.

| Check | Decision | Why |
|---|---|---|
| c-stream | run whole | One of its cases changed: TestAnUpdateCarryingAllowBatchedTheServerLeavesUnansweredIsSentAgainUntilTheWaitEnds. Its 10 cases, the 2.10 label, S1 to S3 in process and S3 on the label. My control y1: the update is never sent again |
| c-import | run | It reads the imports of every Go file, and one import line came in |
| c-order: the three changed bus tests | run, five times each | They changed. My controls y2 to y4 show that each can still fail |
| c-order: TestABatchAnsweredAfterATakeOverMarksNothing, c25, x02 | carry from 21b101a7 | No outbox file changed since |
| c-order: every other case and control, the two-build roll, the old server, my whole-Dispatch cases, the real programs | carry from 7d289647 | No line that they execute changed |
| c-burst: pod test and window of 1 | carry from 7d289647 | The same. Its feedback pair stays open, for INFRA-7159 |

Every carry from 7d289647 counts only once that check has passed whole there.
