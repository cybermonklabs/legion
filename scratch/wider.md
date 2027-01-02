
- **All 17 `cmd/dispatch` targets that had hit a time limit**, on `ef06b0a9a6` and on `main` at `cb627055fe`, started together. This change: 16 pass (run `20270102T064952Z-ef06b0a9a673-fa29`). `main`: 13 pass (run `20270102T064951Z-cb627055feb4-3788`). `dispatch_issue_list_test` fails on both with the same time limit.
- **These failures follow the speed of the runner.** Rendering one API document, which uses no database, took a median of 637 ms in the first run and 1842 ms in the second. An earlier pair had the slow runner on this side, and then this side had the failures (`20270102T063356Z-a38c26cd0177-2b35`, against `20270102T062500Z-c397c9d72e4e-a7b7`).
- **A close costs the same.** `TestManagingParentResumeRefusals`, three times on each tree in turn on one machine: 16.36, 15.89 and 17.22 s on `main`, 16.50, 16.49 and 16.83 s here.
- **Stored rows across two builds, the store package and the route tests without search**: @REST@
