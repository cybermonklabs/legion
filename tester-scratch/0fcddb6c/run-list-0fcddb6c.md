# Run or carry at 0fcddb6c (#12926), Verification v50, spec v38

From c3bfefb3, where every check ran whole, the head changes three documents (fe67e31a) and three test files of internal/dispatch/outbox (498529d9, 0fcddb6c). No product code, no import, no BUILD file. Diffs: diffs/c3bf-0fcd.diff, diffs/4985-0fcd.diff.

| Part | Decision | Why |
|---|---|---|
| c-burst, its test | run at 0fcddb6c | it is one of the 78 cases of the outbox group, which runs whole |
| c-burst, the window-1 control | carry from c3bfefb3 | the test and the code it edits are unchanged |
| c-stream, in-process cases | carry from 498529d9 (10 of 10) | 0fcddb6c changes two files of the outbox's tests alone |
| c-stream, controls s1 to s3, real listeners, 2.10.29 label | carry from c3bfefb3 | nothing they build or read changed |
| c-import, label and three controls | carry from c3bfefb3 | no import and no BUILD file changed |
| c-order, the outbox's 78 cases, with main's tests of a session's form | run at 0fcddb6c | their package's test files changed |
| c-order, the three repaired tests ten times with -race | run at 0fcddb6c | they are what changed |
| c-order, controls 1 to 5 and 7 | run at 0fcddb6c | the tests they must fail changed |
| c-order, every other control, 27 in the two-build roll included | carry from c3bfefb3 | neither the code they edit nor the tests they fail changed (compared function by function) |
| c-order, bus 95, cmd/dispatch 20, natsgrant 3, duty 90, containment 2, infra 5 | carry from 498529d9 | they do not link the outbox's test files |
| c-order, the 2.10.29 label (outbox_natslive_test) | run at 0fcddb6c | its test binary holds the changed fixture file (List0fcd found this) |
| c-order, whole processes, real programs, roles, two processes, the roll | carry from c3bfefb3 | the programs are built from unchanged code |
| my planted stalls (sender, freeze, Release) | run at 0fcddb6c | they judge the repair itself |
| 60 ms inside Release, in all outbox, bus, cmd/dispatch and natsgrant cases | run at 0fcddb6c | it looks for other tests with the same gap |

My older control x09 is in no record at c3bfefb3 or here; it is not carried. An independent reader (List0fcd) read this list and the repair: no other carried result can change, and no race is left short of a stall of about 5 s.
