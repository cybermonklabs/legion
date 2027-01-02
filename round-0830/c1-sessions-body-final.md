**Outcome:** Dispatch's sessions, lent connections and background keys take their advisory locks through the rows of the advisory-lock registry (`store/advisorystore`). Every key, mode and scope stays the one the running release takes, so the two releases still exclude each other.

**Why:** INFRA-7303 gives every advisory lock that Dispatch takes one row in the registry. This is part E of C1, as the cut in dispatch://INFRA-7303/comment/1cbba2d6-a0e6-4fda-9883-f8b423f0455d sets it out.

**Change:**
- The migration key: `withSessionKey` and `pollSessionKey` take the row's take. The poll tries with `PollTry`. The unlock is the row's `Unlock`, through `duty.FreeSessionUnlockThenReset`, which now sends the unlock in exec mode because the reset drops any cached statement. This covers the migration runner, the baseline runner's vacuum, the ClickHouse key (`LockClickHouseMigration`) and the workflow task attempt keys fill (`LockWorkflowTaskAttemptKeysFill`).
- The migration run's shared key takes `LockMigrationRun`. A failed take closes its session through `duty.CloseSession`, and a close reports the end of its holds to the registry.
- The try of a person's machine-login approvals is `LockMachineLoginApprovals(email, Tried)`. The recipients catch-up try is `TryRecipientsCatchUp`. A session's first use is `LockSessionFirstUse`, and the try of several first uses embeds `TrySessionFirstUses`. The session owners of a lost project are `LockSessionOwners(...).Exec`.
- The GitHub GraphQL slot (`store/pool_github_graphql.go`) takes `LockGitHubGraphQLSlot`. A failed take closes its session. The slot is freed with `duty.FreeSessionUnlock`.
- `store.Connect` traces its connection (`TraceConn`, `RefreshLiftedPrepares`). `duty.CloseSession` ends the holds that the registry recorded on the session that it closes.
- The registry adds `LockClickHouseMigration`, `LockGitHubGraphQLSlot`, `LockMigrationRun` and `LockWorkflowTaskAttemptKeysFill`. It moves `LockMachineLoginApprovals` from `take_locks_test.go` into `take.go`.
- Tests: the duty tests free through `FreeSessionUnlock` (`FreeSessionQueryOn` in `export_test.go`). New: `TestCloseSessionEndsTheHoldsOfTheSessionItCloses` and `TestAGraphQLSlotTakeThatFailsClosesItsSession`. aborttest's cancel proxy holds the registry's timed grant row. `cmd/dispatch`'s `holdUpkeepSessionLock` (`twobuild_upkeep_test.go`) frees its lock without `duty.FreeSessionLock`. The shutdown test keeps the output of a Dispatch that failed.
- Changelog fragment: `packages/envoy/.changes/unreleased/INFRA-7303-c1-sessions-Changed-20270102-054000.yaml`.
- Kept as main has it: the exclusive wait of `store.LockMachineLoginApprovals` stays `LockAdvisory`, the turn-aware wait that #22017 (INFRA-7423) added. Only its try moves onto the row.
- Left to part D, and removed by whichever of D and E lands second:
  - `ExecSessionLockWait` with its sender `session_lock_sender.go` and the tests of it: `session_lock_sender_test.go`, the ExecSessionLockWait cases of `session_lock_waits_test.go`, and `request_time_test.go`'s session-lock wait.
  - `keyUnlock` and the `duty.FreeSessionLock` family, with the family's test callers (`block_index_lease_test.go`, `twobuild_worker_leases_test.go`). Part D (#23014) removes `FreeLockAsNew` with its last caller.
  - In `store.go`: the `freeKeyThenClose`/`unlockKey` signatures, `closeAndDrop`'s `ReportClosed` and `deferredIndexKey`.
  - `loan_holders_test.go`'s index build case, and `TestAMeaningGraphBuildSessionWhoseTakeFailsIsClosed`.
- Part D's lines that this part carries, because they call this part's helper signatures: `workflow_task_attempt_keys_fill.go:42`, `key_fill_turn_test.go` (import, lines 69 and 303) and `key_fill_turn_generator_test.go` (import, line 135).
- Rebased onto `main` at `6f460253`, past #11493, which gave `block_index_lease_test.go` several leases on one connection and moved the test lease helpers out of `twobuild_excerpts_test.go` into `twobuild_worker_leases_test.go`: those two files keep `main`'s text here, and their `duty.FreeSessionLock` calls move with the family's removal.
- Not in this part:
  - `cmd/dispatch/merge_bot_results_runtime_test.go`'s lease, which part F (#22909) frees through the row.
  - C1's `store_test.go` `RecordTo` line is dropped, because `storetest`'s init already records for the store binary, and `RecordTo` exists only in a `testhooks` build.

**Proven by:**
- At the head `f1d39ca6` (this part rebased onto `main` `6f460253`):
  - `20270102T075919Z-f1d39ca6f590-63f2`: `go build` of `./internal/dispatch/... ./cmd/...` untagged and with `-tags testhooks`; `go vet -tags testhooks` of duty, store, accessrule, advisorystore, storetest, aborttest and cmd/dispatch; untagged `go vet` of duty, store, accessrule, advisorystore and aborttest; `go vet -tags testhooks,twobuild,upkeepbuild ./cmd/dispatch`; gofmt; and the loan control below, which shows the failure again.
  - `20270102T075924Z-f1d39ca6f590-180e`: 18 of 18 tests passed: both dead-code checks, `//:gazelle_test`, the 8 `advisorystore_test` shards, `store_generated_sql_test`, `duty_test`, `duty_alone_test`, `accessrule_test`, `storetest_test`, `aborttest_test` and `store_migration_files_test`.
  - `20270102T081655Z-f1d39ca6f590-82e0`: `store_test_shard_1`, filtered to the tests of this part's store files: 111 ran, all passed.
  - KEYED_RUN_LINE
- At the earlier head `9eb65dbecd3f` (the same change on `main` `fcfeb0d9`):
- `20270102T064427Z-9eb65dbecd3f-88bf` passed:
  - `go build` of `./internal/dispatch/... ./cmd/...`, untagged and with `-tags testhooks`.
  - `go vet -tags testhooks` of duty, store, accessrule, advisorystore, storetest, aborttest and cmd/dispatch.
  - Untagged `go vet` of duty, store, accessrule, advisorystore and aborttest.
  - `go vet -tags testhooks,twobuild,upkeepbuild ./cmd/dispatch`.
  - gofmt of every changed Go file.
- Loan control, in the same run. `TestEachHolderOfALentConnectionGivesItBackAsNew` passes as committed. It fails once `withSessionKey` frees its loan with another row's unlock (`advisorystore.LockClickHouseMigration().Unlock()` in place of `lock.Unlock()`): its two session-key cases end their connection ("the next begin runs on backend 171 after 2 dials, want 166 after 1"), and the runner logs at ERROR that the migration lock was not released.
- `20270102T070423Z-9eb65dbecd3f-fe8c`, the registry search: one CALL line is left in this part's files, `store/store.go:622` (`keyUnlock`), which part D still calls.
- `20270102T070700Z-9eb65dbecd3f-2f99`: 18 targets passed:
  - dead-code `unused_test` and `deadcode_test`, and `//:gazelle_test`.
  - `advisorystore_test` (8 shards) and `store_generated_sql_test`.
  - `duty_test` and `duty_alone_test`.
  - `accessrule_test`, `storetest_test` and `aborttest_test`.
  - `dispatch_upkeep_cold_start_kept_triggers_test`.
  - `dispatch_upkeep_removal_issue_test` failed in the rollback-floor build's migration 20261227152200_ci_merged_head_runs_pull_request (42P01). It fails the same way at main fcfeb0d9 (`20270102T073758Z-fcfeb0d916bf-fb37`), so the failure is main's; INFRA-7173's record lists it among the failing upkeep removal tests.
- `20270102T071818Z-9eb65dbecd3f-d0c1`: the keyed-write walk, `routes:keyed_writes_1_test` to `keyed_writes_24_test`, 24 of 24 passed.
- `20270102T072759Z-9eb65dbecd3f-6594`: `store_test_shard_1`, filtered to the tests of this part's store files. 111 of them ran there, and all passed.

**Not proven:**
- The twobuild, basebuild and memory tests of the cmd/dispatch lease helpers (`holdExcerptWorkerLeases`, `holdWorkerLeases`, `holdPassLeases`) were not run.
- `TestMigrationSetTakesNumbersThenTimestamps` and `TestTouchedTablesOfEveryMigrationAreTablesTheSetCreates`, which the filter named, run in `//packages/envoy/internal/dispatch/store:store_migration_files_test`, not in `store_test_shard_1`, so the run above did not run them. They check the set of migrations, which this part does not change; that small target runs in this pull request's CI.

Checks: `dispatch results --issue INFRA-7303`, head `f1d39ca6f590ef801d6907869bf46d1ec72c00ce`.
