# Part E: sessions, loans, the pool and the background keys

Read `local://c1-part-common.md` first; it applies here.

**Worktree and branch:** `/legion/scratch/tmp/c1-sessions`, branch `legion/INFRA-7303-c1-sessions`, scratch branch `legion/INFRA-7303-c1-sessions-scratch`.

**Paths (under `packages/envoy/internal/dispatch/` unless named whole):**
- sessions and loans: `store/connect.go`, `store/session_use.go`, `store/session_lock_sender.go` and its test, `store/session_lock_waits_test.go`, `store/loan.go`, `store/loan_test.go`, `store/loan_holders_test.go`, `store/nontransactional_test.go`, `store/request_time_test.go`, `store/store_test.go`;
- `store/store.go`: the migration's session key (`LockMigration`, `PollTry`, `Unlock`, `TryInExecMode`, `FreeSessionUnlockThenReset`) and `closeAndDrop`'s `ReportClosed`;
- `duty/session_lock.go`, `duty/session_lock_test.go`, `duty/export_test.go`, `duty/on_nil_clock_test.go` (`FreeSessionLock` and its forms give way to `FreeSessionUnlock` and `FreeSessionUnlockThenReset` over a registry unlock);
- `store/accessrule/access_rule.go` and its `BUILD.bazel`;
- `store/storetest/locks.go`, `store/storetest/aborttest/**`;
- the background keys: `store/migration_run_key.go`, `store/baseline_runner.go`, `store/clickhouse_key.go`, `store/machine_login_revocations.go`, `store/event_recipients_catch_up.go`;
- the pool: C1 changed `store/pool.go` in three places, and #22149 has since split it into seven files. Yours are the doc comment that names `duty.FreeSessionUnlock` and `duty.FreeSessionUnlockThenReset`, and the GitHub GraphQL slot, now in `store/pool_github_graphql.go`, which takes `advisorystore.LockGitHubGraphQLSlot` instead of its raw SQL. `QueueExec`'s new return value is part F's, not yours;
- `packages/envoy/cmd/dispatch/block_index_lease_test.go`, `shutdown_test.go`, `twobuild_excerpts_test.go`, `twobuild_upkeep_test.go`.

**Not yours in these files:** `store/testhooks.go` (part C), `store/statement_timeout.go`'s comment over the owner-key wait (part C) and its removal of `LockBatch.QueueReadAsOwner` (part G+H). `ExecSessionLockWait`: its last two callers are your GraphQL slot and part D's meaning-graph build; both stop calling it, and neither removes it now. Whichever of D and E lands second removes it with the tests of it in `store/lock_waits_test.go`; I tell you if that is you.

**Registry names your callers need that part A left out** (start from these): `LockClickHouseMigration`, `LockMachineLoginApprovals`, `LockMigrationRun`, `LockGitHubGraphQLSlot`, `LockDutyLease` if part A lacks it.

**What C1 does here, which stays:** every session lock of these files is a registry take, with its unlock from the same row; a failed session take closes the session (`duty.CloseSession`); a loan's lock is freed through its row's unlock before the connection goes back. Keys, modes and scopes as C1 has them.

**Size:** if this part proves too large to review as one, say so, with the split you propose: sessions and loans in one, the background keys in the other.

**Checks of your own, at your head on the build cluster:** the duty, accessrule, aborttest and storetest targets; the store tests of these files (every test in the files above, with one `store_test_shard_1 --test-arg '-test.run=^(...)$'`); `cmd/dispatch`'s tests you touch; and the api keyed-write guard. Then a control: in a local copy, free one loan's lock with a different row's unlock, and show that a test fails.

**Body:** **Change** names the sessions, loans and background keys that moved onto rows. **Not proven** names what no test here reaches.
