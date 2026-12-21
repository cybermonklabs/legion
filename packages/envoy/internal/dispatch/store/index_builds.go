package store

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// LargeTableBytes is the largest table, as tableBytes reads it, on which Dispatch builds an index
// in the release path. The migration runner builds a marked build of a table at or below it in the
// step, and records one of a larger table as owed, for the background job to build; the boot
// builds the search indexes before it serves where search_items is at or below it, and leaves them
// to a background task where it is larger (cmd/dispatch's buildSearchIndexesAtBoot). A build over a
// table of this size does seconds of work (the ten builds of the search indexes took 6.3 s on a
// synthetic search_items of 63 MB), so at or below it a build's time is almost all its waits, which
// the step's budget bounds (SmallIndexBuildBudget). A store reads it through its own
// LargeTableBytes, which a test setting replaces (WithLargeTableBytes).
const LargeTableBytes int64 = 64 << 20

// SmallIndexBuildBudget is the one budget a migration run gives all its marked builds of tables at
// or below the store's bound, in a store opened with WithIndexBuildBudget. Each build's statement
// spends its wall time from it, its waits and its work alike, since telling the two apart would
// need a read of pg_locks while the build runs; at or below the bound a build's time is almost all
// its waits, so a build is recorded as owed sooner, never later. A small build still running at its
// end is cancelled and recorded as owed, with no retry and no failed run, and each later small
// build of the run is recorded as owed at once; the background job builds each, and first drops
// the INVALID index a cancelled build leaves.
const SmallIndexBuildBudget = 30 * time.Second

// IndexBuildApplication is the application_name of the one session on which the background job
// builds an owed index or drops an INVALID leftover of one, set on that session alone and never on
// a pooled one. A migration run cancels such a session where one of its statements waits for a
// relation lock that session holds, and tries again a marked build or drop that deadlocks with it
// (pgmigrate.Locking.GiveWayTo), so no release waits for the job. The other build of a roll reads
// the same name, so it never changes, as migrationLockKey's doc says of its key.
const IndexBuildApplication = "dispatch-index-build"

// MigrationRunLockKey is the advisory key a migration run holds in shared mode from the guard's
// read of its pending migrations until after its last migration: "MIGRRUNK" as a 64-bit key, which
// no hashtext key reaches, for the reason processes.registryLock gives. The run holds it on one
// idle connection it dials outside every pool, since a caller that holds a connection of the shared
// pool may take no second (poolguard.ErrNestedAcquire), and an idle session holds no snapshot, so
// no concurrent build waits for it. Two runs at once each hold it and never wait for each other.
// The background job reads it in pg_locks and starts no build and drops no index while any session
// holds it, so a build the step cancelled does not start again inside the same run; the migration
// key could not tell it so, since a run takes and frees that key once for each migration. The
// other build of a roll reads the same key, so it never changes.
const MigrationRunLockKey int64 = 0x4D49475252554E4B

// WithLargeTableBytes replaces LargeTableBytes as the store's bound (Store.LargeTableBytes), so a
// test's table of a few rows reads as large. cmd/dispatch passes it only from a test setting under
// DISPATCH_TEST_HOOKS=1, which no deployment sets. A bound that is not positive is refused.
func WithLargeTableBytes(bytes int64) OpenOption {
	return func(options *openOptions) {
		options.largeTableBytes = bytes
		options.hasLargeTableBytes = true
	}
}

// WithExtraMigrations joins the forward migrations and rollback scripts at the root of fsys, named
// as the embedded set's files are (<version>_<name>.up.sql and <version>_<name>.down.sql), to the
// embedded set, so a test process applies, and owes, marked builds of its own beside the release's.
// Open loads the joined set once for the store (extendedMigrations), and Migrate and MigrateThrough
// apply it; it refuses what pgmigrate.LoadBuilt refuses of fsys, and a file of a version an embedded
// file carries, a file of an embedded file's name among them. cmd/dispatch passes it only from a
// test setting under DISPATCH_TEST_HOOKS=1, which no deployment sets.
func WithExtraMigrations(fsys fs.FS) OpenOption {
	return func(options *openOptions) {
		options.extraMigrations = fsys
	}
}

// WithIndexBuildBudget gives each migration run of the store SmallIndexBuildBudget for its marked
// builds of tables at or below the store's bound. An open that migrates a deployed database passes
// it; every other open, and a Store literal, builds each such build in the step with no budget.
func WithIndexBuildBudget() OpenOption {
	return func(options *openOptions) {
		options.indexBuildBudget = SmallIndexBuildBudget
	}
}

// WithNoLongerOwedIndexes adds names to NoLongerOwedIndexes for this store alone, each an index's
// schema and name as the catalog spells them, unquoted, joined by a dot, so a test process stops
// owing a marked build of its own. cmd/dispatch passes it only from a test setting under
// DISPATCH_TEST_HOOKS=1, which no deployment sets.
func WithNoLongerOwedIndexes(names ...string) OpenOption {
	return func(options *openOptions) {
		options.noLongerOwed = append(options.noLongerOwed, names...)
	}
}

// LargeTableBytes is the store's bound: the one WithLargeTableBytes gave Open, or LargeTableBytes,
// as in a store opened without it and in a Store literal.
func (s *Store) LargeTableBytes() int64 {
	return cmp.Or(s.largeTableBytes, LargeTableBytes)
}

// tableBytes is the size of table as pg_total_relation_size reads it: its heap, its TOAST and
// every index it has. A partitioned table (relkind p) has no storage of its own, so its size is the
// sum over every relation of its tree (pg_partition_tree), each partition's indexes among them; a
// partition that is partitioned in turn sums its own tree. table is a name as SQL text writes it,
// qualified or not, which to_regclass reads under q's search_path; a name that resolves to no
// relation reads 0. Each size it reads takes ACCESS SHARE on its relation, so the read waits
// behind a holder of ACCESS EXCLUSIVE for as long as q's lock_timeout lets it.
func tableBytes(ctx context.Context, q pgmigrate.Querier, table string) (int64, error) {
	var bytes int64
	err := q.QueryRow(ctx, `select case when c.relkind = 'p'
			then (select coalesce(sum(pg_total_relation_size(t.relid)), 0) from pg_partition_tree(c.oid) t)
			else pg_total_relation_size(c.oid) end::bigint
		from pg_class c
		where c.oid = to_regclass($1)`, table).Scan(&bytes)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, nil
	}
	if err != nil {
		return 0, fmt.Errorf("read the size of %s: %w", table, err)
	}
	return bytes, nil
}
