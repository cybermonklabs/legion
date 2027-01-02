**Verdict: approve.** I have no open finding.

I read the whole change, `a81f3478b34d...d25a01fdebef`, in steps as it grew. At this head I compared each of its added and removed lines with the head that I had read before, and read the merge of `main` with its one conflict. I ran `search_test` at this head. Every other result below is from a log or a record that I read.

Applied from the base at a81f3478b34d4d3633df8fcad93d7294aec41c52: AGENTS.md, CONTRIBUTING.md, packages/envoy/AGENTS.md, packages/envoy/cmd/dispatch/AGENTS.md, packages/envoy/infra/AGENTS.md, packages/contracts/AGENTS.md, packages/envoy/internal/dispatch/api/AGENTS.md, packages/envoy/internal/dispatch/store/README.md

## The requirements due here

- **Each stored value stays, and each build that may run still works:** TESTER
- **A read-only token stays read-only:** TESTER
- **No write is refused or waits over 3 s:** TESTER
- **The four parts of the task:** the word counts, the server process facts with the fence, the windows and the personal tokens are all done as the plan says, but for the departure below.
- **Documents:** the operator pages, the store's notes, the connection numbers (50 lease callers, 140 connections) and the changelog entries agree with the code. I found no page that still names `FENCE_NOT_CHECKED` or the old numbers.

## Results of the checks

- **`c-values-kept`:** TESTER
- **`ci` at this head** (run 53267753465, with `main` at `a81f3478b34d`): green, 1,318 tests, `go_vet_linux` and `go_vet_darwin` among them.
- **Tests of the changed packages:** TESTER store_test. `api/tests/search`, where the merge solved a test file by hand: all 83 targets pass at `d25a01fdebef`, the six shards of `search_test` among them (run `20270102T082600Z-d25a01fdebef-2814`, which I started). The eight targets that were red or moved at `c5aef536659d` pass here (run `20270102T081039Z-d25a01fdebef-cc5c`). The other 221 passed at `c5aef536659d`. After it come only one repaired test of this change and `main`, which touches no Go or SQL file of `store`, `docs`, `search` or `upkeep`.
- **Departure:** there is no column `mergeable_read_since`, because `main` ended that cutoff itself. Both architects agreed: dispatch://INFRA-10507/comment/efc72aba-deb8-4fdc-8c31-3b7471e2e0b9 and dispatch://INFRA-10507/comment/13662d13-162e-4ca9-99b5-ae72ecd97018.
- **Threads:** none.

## The audits

- **Deep review**, at `b3c1ea3d`, `3798c889` and `d89f558c`: no blocking finding. Three smaller ones are fixed in `980b765f`.
- **Structure audit**, at `b3c1ea3d` and `3798c889`: one blocking finding, which is fixed.
- **Later heads** only merge `main` and answer findings, so I read those steps myself and started no agents for them.

## Smaller, for the next change of this issue

Nothing here needs a push now.

- A few names of the old tables are left in tests and tools: `packages/dispatch/e2e/kept-edits.ts`, `issue_close_passes_test.go`, `apitest/object_node_address.go`, `sidebyside/comparison/fields.go` and `clock_test.go`. They go with the tables.
- `20261230200104_message_bridge` and the functions of the project keys still write to `embedding_window_states`. The task `second-wave` has to end that before it drops the table (dispatch://INFRA-10507/comment/a693ace1-cd6d-4eec-bff2-03de36bf353a).
- The new seed fills no `search_term_stats`, so an older build's timing tests find no words in a database that it made.
