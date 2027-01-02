# Run or carry, for the merge of main into the branch of #20832

Before: `db28236ccc`. After: the merge (`main` at `cd01f1d739`, 48 commits). One conflict, an import in `store/store_test.go`, settled by keeping both imports.

| check | run or carry | reason |
|---|---|---|
| `c-kinds` | run: the 48 planted cases of my last pass (named in up24d15a/b/c, of the 86 that the program knows) and the 14 targets on the unchanged tree | The conflict was settled by hand in `store_test.go`, which reads the kinds of each test database. `main` also changed `store/storetest/beside.go`, `store.go`, `pool.go`, `advisorystore/take.go`, `duty/session_lock.go`, `packages/contracts/src` and `packages/envoy-client/src`, which the targets build, and `ci-required.py`, which the program asks what `ci` selects. |
| `c-merge-guide` | carry from `db28236ccc` | The guide (`guide.md`, a section of `store/README.md`) and the five files that it names are the same (`key_fill_guard.go`, `dispatch-build-pins.txt`, `cmd/dispatch/release_passes.go`, `busy_tables.txt`, `migration_lock_forms_test.go`). Its steps are SQL that I ran on PostgreSQL with psql-like connections, not with the program's migration runner. `main` adds no migration and no table. It changes how the runner takes and frees its advisory key, not its retries. |
