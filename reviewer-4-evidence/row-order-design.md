# #20257: the design without the journal's lock

reviewer-4, 2 January 2027, 10:56Z to 11:06Z. From the source and from PostgreSQL's known behaviour. Nothing was run.
Decision: dispatch://INFRA-10507/comment/28f121d7-663c-4552-b553-a32f1543cec5
My answer: dispatch://INFRA-10507/comment/3324cb7c-92bd-44d2-bae5-6ca47dea9e2c

The new build locks an attempt's row in merge_window_post_attempts before it changes the row in check_run_post_attempts.

## Agreed with implementer-4 (11:02Z) and tester-4 (11:03Z)

- Function check_run_attempts_in_turn(ids bigint[]) returns bigint[], called in one statement:
  where id = any((select check_run_attempts_in_turn(array(select a.id ... where <cond>)))::bigint[]) and (<cond>)
- 14 places. land_writes.go:59 has no old row.
- and unresolved is added to the confirmation and the refusal.

## To check in the commit

1. No Go code names merge_window_post_attempts or merge_window_verdicts.
2. The full condition stays in the outer where. The wrapper any((select ...)::bigint[]) stays. <cond> names no outer table.
3. The start of a post has no "and unresolved".
4. All 14 places use the helper, and a test finds one that does not.
5. Execute right: revoke from PUBLIC; a grant to dispatch_app if one of the writes runs under that role (store/README.md:791).
6. check_run_journal_lock, its triggers, the idle second and the row in the lock register are gone, with their texts in
   ARCHITECTURE.md, families.go, order.go, the key fixture and the migration's header.
7. The header says that the release that drops the pair gives the function a body that only returns ids.
8. The down file drops the function.
9. The pair test with the older build's delete from check_run_post_attempts takes the budget's lock (tester-4 does).
10. The control without the helper is red.
