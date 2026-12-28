package store

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// LargeTableBytes is the largest table, as tableSize reads it, on which Dispatch builds an index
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

// indexBuildBudgetFloor is the least remainder of a run's small-build budget at which the step
// sends a build: the statement_timeout it sets to the remainder also bounds the three statements
// with which pgmigrate gives the session's settings back, and statement_timeout reads 0 as no bound.
const indexBuildBudgetFloor = 100 * time.Millisecond

// IndexBuildApplication is the application_name of the one session on which the background job
// builds an owed index or drops an INVALID leftover of one, set on that session alone and never on
// a pooled one. A migration run cancels such a session where one of its statements waits for a
// relation lock that session holds, and tries again a marked build or drop that deadlocks with it
// (pgmigrate.Locking.GiveWayTo), so no release waits for the job. The other build of a roll reads
// the same name, so it never changes, as migrationLockKey's doc says of its key.
const IndexBuildApplication = "dispatch-index-build"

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

// WithIndexBuildBudget gives each migration run of the store budget for its marked builds of tables
// at or below the store's bound. An open that migrates a deployed database passes
// SmallIndexBuildBudget, and a test process a shorter one from a test setting under
// DISPATCH_TEST_HOOKS=1, so its stalled small build spends it in seconds; every other open, and a
// Store literal, builds each such build in the step with no budget. A budget that is not positive
// is refused.
func WithIndexBuildBudget(budget time.Duration) OpenOption {
	return func(options *openOptions) {
		options.indexBuildBudget = budget
		options.hasIndexBuildBudget = true
	}
}

// WithRetiredIndexes retires the named indexes beside RetiredIndexes, each written
// schema.table.index: the store's owed set and its declarations (DeclaredIndexes) leave them out,
// and RetireIndexes deletes their declarations and drops each by its name, as it does a listed
// index. It is a test's own retirement of a marked build of its extra migrations.
func WithRetiredIndexes(indexes ...string) OpenOption {
	return func(options *openOptions) {
		options.retired = append(options.retired, indexes...)
	}
}

// CheckRetiredIndexes refuses an entry that is not written schema.table.index, as WithRetiredIndexes'
// Open does.
func CheckRetiredIndexes(entries ...string) error {
	_, err := parseRetiredIndexes(entries)
	return err
}

func parseRetiredIndexes(entries []string) ([]retiredIndex, error) {
	var retired []retiredIndex
	for _, entry := range entries {
		parts := strings.Split(entry, ".")
		if len(parts) != 3 || slices.Contains(parts, "") {
			return nil, fmt.Errorf("store.WithRetiredIndexes(%q): a retired index is written schema.table.index", entry)
		}
		retired = append(retired, retiredIndex{schema: parts[0], table: parts[1], name: parts[2]})
	}
	return retired, nil
}

// LargeTableBytes is the store's bound: the one WithLargeTableBytes gave Open, or LargeTableBytes,
// as in a store opened without it and in a Store literal.
func (s *Store) LargeTableBytes() int64 {
	return cmp.Or(s.largeTableBytes, LargeTableBytes)
}

// IndexBuildBudget is the budget each migration run of the store gives its marked builds of tables
// at or below the store's bound: the one WithIndexBuildBudget gave Open, or none, 0, as in a store
// opened without it and in a Store literal.
func (s *Store) IndexBuildBudget() time.Duration {
	return s.budget
}

func tableSize(ctx context.Context, q pgmigrate.Querier, table string) (bytes int64, kind string, err error) {
	err = q.QueryRow(ctx, `select case when c.relkind = 'p' then 0 else pg_total_relation_size(c.oid) end::bigint, c.relkind::text
		from pg_class c
		where c.oid = to_regclass($1)`, table).Scan(&bytes, &kind)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, "", nil
	}
	if err != nil {
		return 0, "", fmt.Errorf("read the size of %s: %w", table, err)
	}
	return bytes, kind, nil
}

// IndexName names an index by its schema and its name, held apart, so no quoted name that holds a
// dot stands for another.
type IndexName struct{ Schema, Index string }

// String writes the name as schema.index, for log lines only.
func (n IndexName) String() string { return n.Schema + "." + n.Index }

// OwableIndex is a marked build of a migration set whose index that set owes wherever its version
// is recorded and the catalog reads no index of its name on its table as built
// (pgmigrate.BuiltIndexSQL): the release does not retire it (RetiredIndexes). An index lives in
// its table's schema, and Schema is public where the migration names none, as the catalog spells
// it.
type OwableIndex struct {
	Migration            string
	Version              int
	Schema, Table, Index string
	Unique               bool
	statementTable       string
}

// Name is the index's schema and name.
func (o OwableIndex) Name() IndexName { return IndexName{Schema: o.Schema, Index: o.Index} }

func (o OwableIndex) qualifiedTable() string { return o.Schema + "." + o.Table }

func statementTableElsewhereSQL(statementTable, owedTable string) string {
	return `select format('%I.%I', n.nspname, c.relname) from pg_class c join pg_namespace n on n.oid = c.relnamespace
		where c.oid = to_regclass(` + statementTable + `) and c.oid is distinct from to_regclass(` + owedTable + `)`
}

func readStatementTableElsewhere(ctx context.Context, q pgmigrate.Querier, index OwableIndex) (string, error) {
	var elsewhere string
	err := q.QueryRow(ctx, statementTableElsewhereSQL("$1", "$2"), index.statementTable, pgx.Identifier{index.Schema, index.Table}.Sanitize()).Scan(&elsewhere)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("read the relation %s names on the session's search_path: %w", index.statementTable, err)
	}
	return elsewhere, nil
}

func (o OwableIndex) elsewhereRefusal(elsewhere string) error {
	return fmt.Errorf("its statement names the table %s, which the session's search_path resolves to %s, not to %s, the table of the index %s, so no build of it runs on a table its reads did not measure; give the connection a search_path on which %s is %s",
		o.statementTable, elsewhere, o.qualifiedTable(), o.Name(), o.statementTable, o.qualifiedTable())
}

// OwableIndexes is each marked build of the store's set that the set owes (OwableIndex), in
// version order: the marked builds of the set Migrate applies, the embedded set or, in a test
// process, the embedded set joined by WithExtraMigrations' files, less those whose index
// RetiredIndexes or WithRetiredIndexes retires. Nothing else takes an index out of the owed set,
// and the store reads no later migration's SQL to find a drop. It reads once per store
// and answers a copy of that reading. A run of MigrateSet over a set of its own declares that
// set's builds by the same rule (applyMarkedBuild); the store's owed set stays this one.
func (s *Store) OwableIndexes() ([]OwableIndex, error) {
	s.owable.once.Do(func() {
		set, err := s.migrationSet()
		if err != nil {
			s.owable.err = err
			return
		}
		for _, migration := range set {
			if index, owed := s.owableIndexOf(migration); owed {
				s.owable.indexes = append(s.owable.indexes, index)
			}
		}
	})
	return slices.Clone(s.owable.indexes), s.owable.err
}

func (s *Store) owableIndexOf(migration pgmigrate.Migration) (OwableIndex, bool) {
	index, ok := indexBuildOf(migration)
	return index, ok && !s.retires(index.Name())
}

func indexBuildOf(migration pgmigrate.Migration) (OwableIndex, bool) {
	if !migration.NonTransactional {
		return OwableIndex{}, false
	}
	build, ok := pgmigrate.ReadConcurrentIndexBuild(migration.SQL)
	if !ok {
		return OwableIndex{}, false
	}
	statementTable := pgx.Identifier{build.Table}
	if build.Schema != "" {
		statementTable = pgx.Identifier{build.Schema, build.Table}
	}
	return OwableIndex{
		Migration:      migration.Name,
		Version:        migration.Version,
		Schema:         cmp.Or(build.Schema, migrationSchema),
		Table:          build.Table,
		Index:          build.Index,
		Unique:         build.Unique,
		statementTable: statementTable.Sanitize(),
	}, true
}

const indexBuildDeclarations = `create table if not exists public.index_build_declarations (
	version bigint not null,
	schema text not null,
	table_name text not null,
	index_name text not null,
	unique_build boolean not null default false,
	owed_since timestamptz not null,
	primary key (schema, index_name)
)`

const declareIndexBuild = `insert into public.index_build_declarations (version, schema, table_name, index_name, unique_build, owed_since)
	values ($1::bigint, $2, $3, $4, $5, now()) on conflict do nothing`

var (
	windowIndexBuilds = []int{20261118011208, 20261118011258}
	windowIndexDrops  = []int{20261124011837, 20261124011838}
)

func windowIndexException(ctx context.Context, conn *pgx.Conn, migrations []pgmigrate.Migration, migration pgmigrate.Migration) (bool, error) {
	if !slices.Contains(windowIndexBuilds, migration.Version) {
		return false, nil
	}
	var drops []int64
	for _, m := range migrations {
		if slices.Contains(windowIndexDrops, m.Version) {
			drops = append(drops, int64(m.Version))
		}
	}
	if len(drops) == 0 {
		return false, nil
	}
	var recorded int
	if err := conn.QueryRow(ctx, "select count(*) from "+pgx.Identifier{migrationSchema, versionTable}.Sanitize()+" where version = any($1::bigint[])",
		pgx.QueryExecModeExec, drops).Scan(&recorded); err != nil {
		return false, fmt.Errorf("migration %s: read whether the drops of its index are pending: %w", migration.Name, err)
	}
	return recorded < len(drops), nil
}

type indexBuildStep struct {
	budget time.Duration
	spent  time.Duration
}

type markedBuild struct {
	migration pgmigrate.Migration
	index     OwableIndex
	declare   bool
}

func (s *Store) applyMarkedBuild(ctx context.Context, locking pgmigrate.Locking, conn *pgx.Conn, migrations []pgmigrate.Migration, step *indexBuildStep, build markedBuild) (bool, error) {
	migration, index := build.migration, build.index
	elsewhere, err := readStatementTableElsewhere(ctx, conn, index)
	if err != nil {
		return false, fmt.Errorf("migration %s: %w", migration.Name, err)
	}
	if elsewhere != "" {
		return false, fmt.Errorf("migration %s refused, with nothing built or recorded: %w", migration.Name, index.elsewhereRefusal(elsewhere))
	}
	exception, err := windowIndexException(ctx, conn, migrations, migration)
	if err != nil {
		return false, err
	}
	if exception {
		return s.buildInStep(ctx, locking, conn, migrations, build)
	}
	bytes, kind, err := tableSize(ctx, conn, index.statementTable)
	if err != nil {
		return false, stepReadError(locking, migration, err)
	}
	if kind == "p" {
		return false, partitionedBuildRefusal(migration, index)
	}
	if s.markedBuildBytes != nil {
		if bytes, err = s.markedBuildBytes(ctx, conn, index.statementTable); err != nil {
			return false, stepReadError(locking, migration, err)
		}
	}
	if limit := s.LargeTableBytes(); bytes > limit && migration.Version < 0 {
		return recordMarkedBuild(ctx, conn, migrations, build, "dispatch: recorded an index build on a large table as owed; the background job builds it",
			"table_bytes", bytes, "limit_bytes", limit)
	}
	if step != nil && step.budget > 0 {
		return s.buildUnderBudget(ctx, locking, step, conn, migrations, build)
	}
	return s.buildInStep(ctx, locking, conn, migrations, build)
}

// PartitionedIndexBuildError is the step's refusal of a marked build whose table it reads right
// before the statement as partitioned: PostgreSQL builds no index of a partitioned table
// concurrently (SQLSTATE 0A000), so neither the step nor the background job can build it, at any
// size. The migration is not recorded.
type PartitionedIndexBuildError struct {
	Migration, Statement, Table, Index string
}

func (e *PartitionedIndexBuildError) Error() string {
	return fmt.Sprintf("migration %s: %s %s on %s refused: the table is partitioned, and PostgreSQL builds no index of a partitioned table concurrently, so neither the step nor the background job can build it; fix: a background task of the store that builds the index on each partition, as api.RunMeaningVectorIndexBuild builds each partition's HNSW index (no task builds any other index of a partitioned table today, so such a task is new work)",
		e.Migration, e.Statement, e.Index, e.Table)
}

func partitionedBuildRefusal(migration pgmigrate.Migration, index OwableIndex) *PartitionedIndexBuildError {
	form := "create index concurrently"
	if index.Unique {
		form = "create unique index concurrently"
	}
	return &PartitionedIndexBuildError{Migration: migration.Name, Statement: form, Table: index.qualifiedTable(), Index: index.Name().String()}
}

func stepReadError(locking pgmigrate.Locking, migration pgmigrate.Migration, err error) error {
	if ReadSQLState(err).Is(pgerrcode.LockNotAvailable) {
		return &pgmigrate.LockTimeoutError{Migration: migration.Name, Timeout: cmp.Or(locking.Timeout, pgmigrate.LockTimeout), Err: err}
	}
	return err
}

const builtInTheStepLine = "dispatch: built an index in the step"

func (s *Store) buildInStep(ctx context.Context, locking pgmigrate.Locking, conn *pgx.Conn, migrations []pgmigrate.Migration, build markedBuild) (bool, error) {
	started := s.clk().Now()
	if err := locking.ExecNonTransactional(ctx, conn, build.migration, s.Pool.Config().BeforeConnect); err != nil {
		return false, err
	}
	took := s.clk().Now().Sub(started)
	if err := s.afterStatement(ctx, conn); err != nil {
		return false, err
	}
	return recordMarkedBuild(ctx, conn, migrations, build, builtInTheStepLine, "took", took.Round(time.Millisecond))
}

var errIndexBuildBudgetSpent = errors.New("the step's index build budget is spent")

func (s *Store) buildUnderBudget(ctx context.Context, locking pgmigrate.Locking, step *indexBuildStep, conn *pgx.Conn, migrations []pgmigrate.Migration, build markedBuild) (bool, error) {
	if step.spent >= step.budget {
		return recordOwedByTheBudget(ctx, conn, step, migrations, build)
	}
	left := step.budget - step.spent
	bounded := locking
	bounded.IndexBuildTimeout = max(left.Truncate(time.Millisecond), time.Millisecond)
	started := s.clk().Now()
	end := started.Add(left)
	err := bounded.ExecNonTransactionalWith(ctx, conn, build.migration, s.Pool.Config().BeforeConnect, pgmigrate.ExecOptions{
		DeferLeftover: true,
		Before: func(ctx context.Context, conn *pgx.Conn) error {
			left := end.Sub(s.clk().Now()).Truncate(time.Millisecond)
			if left < indexBuildBudgetFloor {
				return errIndexBuildBudgetSpent
			}
			if _, err := conn.Exec(ctx, `select set_config('statement_timeout', $1, false)`, pgx.QueryExecModeExec, strconv.FormatInt(left.Milliseconds(), 10)+"ms"); err != nil {
				return fmt.Errorf("migration %s: bound the build by the budget's remainder, statement_timeout %s: %w", build.migration.Name, left, err)
			}
			return nil
		},
	})
	took := s.clk().Now().Sub(started)
	if errors.Is(err, pgmigrate.ErrIndexBuildLeftover) {
		return recordMarkedBuild(ctx, conn, migrations, build, "dispatch: recorded an index build as owed: an invalid index of its name stands; the background job drops it and builds it")
	}
	step.spent += took
	var timedOut *pgmigrate.LockTimeoutError
	var deadlock *pgmigrate.GiveWayDeadlockError
	switch {
	case err == nil:
		if err := s.afterStatement(ctx, conn); err != nil {
			return false, err
		}
		return recordMarkedBuild(ctx, conn, migrations, build, builtInTheStepLine, "took", took.Round(time.Millisecond))
	case errors.Is(err, errIndexBuildBudgetSpent), errors.As(err, &timedOut), errors.As(err, &deadlock), ReadSQLState(err).Is(pgerrcode.QueryCanceled):
		step.spent = step.budget
		return recordOwedByTheBudget(ctx, conn, step, migrations, build)
	}
	return false, err
}

func recordOwedByTheBudget(ctx context.Context, conn *pgx.Conn, step *indexBuildStep, migrations []pgmigrate.Migration, build markedBuild) (bool, error) {
	return recordMarkedBuild(ctx, conn, migrations, build, "dispatch: the step's index build budget is spent; recorded the index build as owed", "budget", step.budget)
}

func recordMarkedBuild(ctx context.Context, conn *pgx.Conn, migrations []pgmigrate.Migration, build markedBuild, line string, attrs ...any) (bool, error) {
	err := recordMarkedVersion(ctx, conn, build)
	about := []any{"migration", build.migration.Name, "index", build.index.Name().String(), "table", build.index.qualifiedTable()}
	if versionRecordedFirst(err) {
		applied, fixes, checkErr := pgmigrate.RecheckRecorded(ctx, conn, versionTable, migrations, build.migration)
		if checkErr != nil {
			return false, fmt.Errorf("check migration: %w", checkErr)
		}
		pgmigrate.LogFixes(versionTable, fixes)
		if applied {
			slog.Info("dispatch: another process recorded the migration's version first; the run takes it as recorded", about...)
			return false, nil
		}
	}
	if err != nil {
		return false, err
	}
	slog.Info(line, append(about, attrs...)...)
	return true, nil
}

func recordMarkedVersion(ctx context.Context, conn *pgx.Conn, build markedBuild) error {
	migration, index := build.migration, build.index
	if !build.declare {
		return pgmigrate.Record(ctx, conn, versionTable, migration)
	}
	return pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
		if err := pgmigrate.Record(ctx, tx, versionTable, migration); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, declareIndexBuild, pgx.QueryExecModeExec, migration.Version, index.Schema, index.Table, index.Index, index.Unique); err != nil {
			return fmt.Errorf("declare the index build of migration %s: %w", migration.Name, err)
		}
		return nil
	})
}

func versionRecordedFirst(err error) bool {
	pgErr := ReadSQLState(err).PgError()
	return pgErr != nil && pgErr.Code == pgerrcode.UniqueViolation && pgErr.SchemaName == migrationSchema &&
		pgErr.TableName == versionTable && pgErr.ConstraintName == versionTable+"_pkey"
}
