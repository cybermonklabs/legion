# Run or carry at 21b101a7, the pushed head of #12926, Verification v45, spec v38

Head `21b101a7b706a695d28f02072b2dcc1d0ce4d5af`, tree `2b79725a2d3713070f6e1ca496506c568b626302`. One commit after `7d289647`. The whole diff is `diffs/last-21b1.diff`: nine files. In Go files outside the tests it changes comments only. In the tests it changes one comment and the end of TestABatchAnsweredAfterATakeOverMarksNothing, which again counts the successor's single publishes.

| Check | Decision | Why |
|---|---|---|
| c-order: TestABatchAnsweredAfterATakeOverMarksNothing, control 25, my control x02 | run | The test changed |
| c-order: every other case and control, the two-build roll, the old server, my whole-Dispatch cases, the real programs | carry from 7d289647 | No line that they execute changed (every outbox test binary compiles the changed test file). x02's other test, TestABatchRecordedAfterItsProcessTookTheHoldAgainMarksNothing, is carried too. The run at 7d289647 is still going: this carry counts only once it has passed whole |
| c-burst: pod test and window of 1 | carry from 7d289647 | The same. Its feedback pair stays open, for INFRA-7159 |
| c-import | carry from 7d289647 | No import line changed, and no Go file came or went |
| c-stream | carry from aced53b6 (result 3129ca56) | The only file of internal/bus in the diff is `reply_path.go`, where a comment goes. The generation is 10 here and 9 on main at 2a8caa1454. The merge base with main is unchanged, 8c236b76 |

Every carry from 7d289647 counts only once that check has passed whole there. An independent reader (Carry21b1) challenged the carries: they stand.
