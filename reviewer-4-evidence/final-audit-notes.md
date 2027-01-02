**Smaller findings from the structure audit of `ed48b3d2..4c1ec4f8`. They can go into the next change.** No structure finding blocks. I checked each one in the source.

1. **The registry's `Guards` still says that the lock guards the posted check runs** (`store/advisorystore/families.go:385`). Its `ReachedBy` says that a write of a verdict does not take it.
2. **`CheckPublisher.Tables` has one legal value** since `WindowTables` is gone (`check_publisher.go:30-38`, `:62`). Only tests set it. The type, the variable, the field and the check can go.
3. **The test tracer `stallAfter` does nearly what `storetest.StatementGate` does** (`journal_tables_test.go:106-126`, `store/storetest/traced.go`).
4. **The merge bot deletes an unused reservation with its own SQL** (`mergebotgithub/land_writes.go:59`), a copy of `post_verdicts.go:186` and `:220`. A release function beside `ReserveCheckWrite` would serve all three. The copy is older than this change.
