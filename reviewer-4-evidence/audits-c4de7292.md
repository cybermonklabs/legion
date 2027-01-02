# #20257: both audits of 4c1ec4f8..c4de7292

reviewer-4, 2 January 2027, 11:18Z to 11:40Z. From the source. Nothing was run.

I read the range whole: no open finding of mine. The commit was not compiled at that time.

## Structure audit: "changes", one finding, which I rate smaller

- The store tests built their statements from a copy of inTurn, so no test would fail if the second condition left it.
  The code is right. implementer-4 replaces TestARecoveryKeepsTheReceiptThatItWaitedFor with a window test that uses
  the shipped helper; its control removes the second condition. Two sentences of ARCHITECTURE.md are corrected with it.
- Kept against the audit: the 1.3-second stall test. The architect asked for that proof.
- For a later change: one function for the three places that delete an unsent reservation; CheckPostNotSent also where
  beforeSend refuses (land_writes.go:64).

## Correctness audit: "changes", two findings

1. App id, third case. beginPublication (evaluator_state.go:296) marks an older build's run unconfirmed without the id,
   and a refusal by GitHub restores it without the id. Asked of implementer-4: store the id in that first write, with a test.
2. Deadlock after a stall of over an hour: the older build's deletion of an expired reservation (new table first) against
   the late cleanup or receipt of the stalled process (old table first). No value lost, no second run. By the letter of R2
   ("No write is refused") a miss. Put to the architect: dispatch://INFRA-10507/comment/2cc3aa6f-0bc8-4c99-a419-929cd4e378a8
   I recommended to pass it and to name it under "Not proven".

It went through every statement of both builds that writes one of the four tables, in pairs, and found no other case.

## To check next

- implementer-4's next commit: the id in beginPublication with its test, the window test, ARCHITECTURE.md.
- Its run ids and both controls, read from the cluster's own records.
- The join with g0102-5b: hand-solved parts, and what the group changes beside our code.
- tester-4's c-values-kept at the join; then the pushed head, ci, and the new description with "Not proven".
- Release 2 should update packages/dispatch/e2e/reset.ts:220,234 (from the audit, not checked).
