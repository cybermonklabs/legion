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

// IndexBuildBudget is the budget each migration run of the store gives its marked builds of tables
// at or below the store's bound: the one WithIndexBuildBudget gave Open, or none, 0, as in a store
// opened without it and in a Store literal.
func (s *Store) IndexBuildBudget() time.Duration {
	return s.budget
}

func tableSize(ctx context.Context, q pgmigrate.Querier, table string) (bytes int64, kind string, err error) {
	err = q.QueryRow(ctx, `select case when c.relkind = 'p'
			then (select coalesce(sum(pg_total_relation_size(t.relid)), 0) from pg_partition_tree(c.oid) t)
			else pg_total_relation_size(c.oid) end::bigint, c.relkind::text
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

// OwableIndex is a marked build of a migration set whose index that set owes wherever its version
// is recorded and the catalog reads no index of its name on its table as built
// (pgmigrate.BuiltIndexSQL): no later migration of the set drops the index, and the release neither
// retires it (RetiredIndexes) nor lists it as no longer owed (NoLongerOwedIndexes). An index lives
// in its table's schema, and Schema is public where the migration names none, as the catalog
// spells it, so Schema + "." + Index is the form in which RetiredIndexes and NoLongerOwedIndexes
// name an index.
type OwableIndex struct {
	Migration            string
	Version              int
	Schema, Table, Index string
	Unique               bool
}

func (o OwableIndex) qualified() string { return o.Schema + "." + o.Index }

func (o OwableIndex) qualifiedTable() string { return o.Schema + "." + o.Table }

// OwableIndexes is each marked build of the store's set that the set owes (OwableIndex), in
// version order: the marked builds of the set Migrate applies, the embedded set or, in a test
// process, the embedded set joined by WithExtraMigrations' files, less those whose index
// RetiredIndexes retires, NoLongerOwedIndexes or WithNoLongerOwedIndexes lists, or a later
// migration of the set drops. It reads with pgmigrate.ReadStatements each marked build, and each
// later migration whose text, lower-cased, holds drop followed by index, by a comment or by white
// space alone, and the build's index name or a Unicode escape (u&), since no other text can drop
// it: a reading of the whole set costs a process about half a second of CPU and 66 MiB of
// allocations, which every process would spend as it starts, at the overdue check's first read. It
// reads once per store and answers a copy of that reading. A run of MigrateSet over a set of its
// own declares that set's builds by the same rule (applyMarkedBuild); the store's owed set stays
// this one.
func (s *Store) OwableIndexes() ([]OwableIndex, error) {
	s.owable.once.Do(func() {
		set, err := s.migrationSet()
		if err != nil {
			s.owable.err = err
			return
		}
		s.owable.indexes = owableIn(set, s.noLongerOwedIndexes())
	})
	return slices.Clone(s.owable.indexes), s.owable.err
}

func (s *Store) noLongerOwedIndexes() []string {
	return append(NoLongerOwedIndexes(), s.noLongerOwed...)
}

func owableIn(set []pgmigrate.Migration, noLongerOwed []string) []OwableIndex {
	texts := &setTexts{set: set}
	var owable []OwableIndex
	for i := range set {
		if index, owed := owableAt(texts, i, noLongerOwed); owed {
			owable = append(owable, index)
		}
	}
	return owable
}

func owableAt(texts *setTexts, i int, noLongerOwed []string) (OwableIndex, bool) {
	set := texts.set
	index, ok := indexBuildOf(set[i])
	if !ok {
		return OwableIndex{}, false
	}
	if IndexRetired(index.qualified()) || slices.Contains(noLongerOwed, index.qualified()) {
		return index, false
	}
	build := indexReadings.get(set[i].SQL, readIndexes).build
	name := pgmigrate.RelationName{Schema: build.Table.Schema, Name: build.Index.Name}
	for later := i + 1; later < len(set); later++ {
		if set[later].Baseline == nil && texts.dropsIndex(later, name) {
			return index, false
		}
	}
	return index, true
}

type setTexts struct {
	set   []pgmigrate.Migration
	texts []setText
}

type setText struct {
	read    bool
	lowered string
}

func (t *setTexts) dropsIndex(i int, index pgmigrate.RelationName) bool {
	if t.texts == nil {
		t.texts = make([]setText, len(t.set))
	}
	text := &t.texts[i]
	if !text.read {
		text.read = true
		if lowered := strings.ToLower(t.set[i].SQL); holdsIndexDrop(lowered) {
			text.lowered = lowered
		}
	}
	return text.lowered != "" &&
		(strings.Contains(text.lowered, strings.ToLower(index.Name)) || strings.Contains(text.lowered, "u&")) &&
		slices.ContainsFunc(indexReadings.get(t.set[i].SQL, readIndexes).drops, index.Same)
}

func holdsIndexDrop(lowered string) bool {
	for rest := lowered; ; {
		at := strings.Index(rest, "drop")
		if at < 0 {
			return false
		}
		rest = strings.TrimLeft(rest[at+len("drop"):], " \t\n\r\f\v")
		if strings.HasPrefix(rest, "index") || strings.HasPrefix(rest, "/*") || strings.HasPrefix(rest, "--") {
			return true
		}
	}
}

func indexBuildOf(migration pgmigrate.Migration) (OwableIndex, bool) {
	if !migration.NonTransactional {
		return OwableIndex{}, false
	}
	build := indexReadings.get(migration.SQL, readIndexes).build
	if build == nil || !build.Index.Known() || !build.Table.Known() {
		return OwableIndex{}, false
	}
	return OwableIndex{
		Migration: migration.Name,
		Version:   migration.Version,
		Schema:    cmp.Or(build.Table.Schema, migrationSchema),
		Table:     build.Table.Name,
		Index:     build.Index.Name,
		Unique:    build.Unique,
	}, true
}

type indexReading struct {
	build *pgmigrate.IndexBuildStatement
	drops []pgmigrate.RelationName
}

var indexReadings memo[indexReading]

func readIndexes(sql string) indexReading {
	statements, err := pgmigrate.ReadStatements(sql)
	if err != nil {
		return indexReading{}
	}
	var reading indexReading
	for _, statement := range statements {
		if drop, ok := statement.(pgmigrate.IndexDropStatement); ok {
			reading.drops = append(reading.drops, drop.Indexes...)
		}
	}
	if len(statements) == 1 {
		if build, ok := statements[0].(pgmigrate.IndexBuildStatement); ok {
			reading.build = &build
		}
	}
	return reading
}

const indexBuildDeclarations = `create table if not exists index_build_declarations (
	version bigint not null,
	schema text not null,
	table_name text not null,
	index_name text not null,
	unique_build boolean not null default false,
	owed_since timestamptz not null,
	primary key (schema, index_name)
)`

const declareIndexBuild = `insert into index_build_declarations (version, schema, table_name, index_name, unique_build, owed_since)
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
	if err := conn.QueryRow(ctx, "select count(*) from "+pgx.Identifier{versionTable}.Sanitize()+" where version = any($1::bigint[])",
		pgx.QueryExecModeExec, drops).Scan(&recorded); err != nil {
		return false, fmt.Errorf("migration %s: read whether the drops of its index are pending: %w", migration.Name, err)
	}
	return recorded < len(drops), nil
}

type indexBuildStep struct {
	budget time.Duration
	spent  time.Duration
	texts  *setTexts
}

type indexBuildStepKey struct{}

func withIndexBuildStep(ctx context.Context, step *indexBuildStep) context.Context {
	return context.WithValue(ctx, indexBuildStepKey{}, step)
}

func indexBuildStepOf(ctx context.Context) *indexBuildStep {
	step, _ := ctx.Value(indexBuildStepKey{}).(*indexBuildStep)
	return step
}

func (s *Store) takeRunKey(ctx context.Context) (*pgx.Conn, error) {
	poolConfig := s.Pool.Config()
	config := poolConfig.ConnConfig
	if poolConfig.BeforeConnect != nil {
		if err := poolConfig.BeforeConnect(ctx, config); err != nil {
			return nil, fmt.Errorf("sign in the connection of the migration run key: %w", err)
		}
	}
	conn, err := pgx.ConnectConfig(ctx, config)
	if err != nil {
		return nil, fmt.Errorf("connect for the migration run key: %w", err)
	}
	var taken bool
	if err := conn.QueryRow(ctx, "select pg_try_advisory_lock_shared($1)", pgx.QueryExecModeExec, MigrationRunLockKey).Scan(&taken); err != nil {
		s.closeRunKey(ctx, conn)
		return nil, fmt.Errorf("take the migration run key: %w", err)
	}
	if taken {
		return conn, nil
	}
	holders, err := runKeyHolders(ctx, conn)
	s.closeRunKey(ctx, conn)
	if err != nil {
		return nil, fmt.Errorf("migrations refused, none applied: a session holds the migration run key (store.MigrationRunLockKey) exclusively, and reading which failed: %w", err)
	}
	return nil, fmt.Errorf("migrations refused, none applied: the migration run key (store.MigrationRunLockKey) is held exclusively, which no runner does, by %s; end that session, and the next start migrates", holders)
}

func runKeyHolders(ctx context.Context, conn *pgx.Conn) (string, error) {
	rows, err := conn.Query(ctx, `select l.pid, coalesce(a.application_name, '')
		from pg_locks l left join pg_stat_activity a on a.pid = l.pid
		where l.locktype = 'advisory' and l.granted and l.mode = 'ExclusiveLock'
			and l.database = (select oid from pg_database where datname = current_database())
			and l.classid = ($1::bigint >> 32)::oid and l.objid = ($1::bigint & 4294967295)::oid and l.objsubid = 1
		order by l.pid`, pgx.QueryExecModeExec, MigrationRunLockKey)
	if err != nil {
		return "", err
	}
	var holders []string
	var pid int32
	var application string
	if _, err := pgx.ForEachRow(rows, []any{&pid, &application}, func() error {
		holders = append(holders, fmt.Sprintf("pid %d (application_name %q)", pid, application))
		return nil
	}); err != nil {
		return "", err
	}
	if len(holders) == 0 {
		return "a session that has freed it since", nil
	}
	return strings.Join(holders, ", "), nil
}

func (s *Store) freeRunKey(ctx context.Context, conn *pgx.Conn) error {
	defer s.closeRunKey(ctx, conn)
	freeing, cancel := context.WithTimeout(context.WithoutCancel(ctx), s.lockTimeout())
	defer cancel()
	var freed bool
	if err := conn.QueryRow(freeing, "select pg_advisory_unlock_shared($1)", pgx.QueryExecModeExec, MigrationRunLockKey).Scan(&freed); err != nil {
		return fmt.Errorf("the migration run key was not freed, so it is held until Postgres ends its closed connection's session: unlock: %w", err)
	}
	if !freed {
		return errors.New("the migration run key was not freed: pg_advisory_unlock_shared answered false, so whatever the closed session holds is held until Postgres ends that session")
	}
	return nil
}

func (s *Store) closeRunKey(ctx context.Context, conn *pgx.Conn) {
	closing, cancel := context.WithTimeout(context.WithoutCancel(ctx), s.lockTimeout())
	defer cancel()
	_ = conn.Close(closing)
}

func (s *Store) applyMarkedBuild(ctx context.Context, locking pgmigrate.Locking, conn *pgx.Conn, migrations []pgmigrate.Migration, migration pgmigrate.Migration, index OwableIndex, waits bool) error {
	declare := s.declares(ctx, migrations, migration)
	exception, err := windowIndexException(ctx, conn, migrations, migration)
	if err != nil {
		return err
	}
	if exception {
		return s.buildInStep(ctx, locking, conn, migration, index, declare, waits)
	}
	table := pgx.Identifier{index.Schema, index.Table}.Sanitize()
	bytes, kind, err := tableSize(ctx, conn, table)
	if err != nil {
		return stepReadError(locking, migration, err)
	}
	if kind == "p" {
		return partitionedBuildRefusal(migration, index, s.LargeTableBytes())
	}
	if s.markedBuildBytes != nil {
		if bytes, err = s.markedBuildBytes(ctx, conn, table); err != nil {
			return stepReadError(locking, migration, err)
		}
	}
	if limit := s.LargeTableBytes(); bytes > limit {
		if err := recordMarkedBuild(ctx, conn, migration, index, declare); err != nil {
			return err
		}
		slog.Info("dispatch: recorded an index build on a large table as owed; the background job builds it",
			"migration", migration.Name, "index", index.qualified(), "table", index.qualifiedTable(), "table_bytes", bytes, "limit_bytes", limit)
		return nil
	}
	if step := indexBuildStepOf(ctx); step != nil && step.budget > 0 {
		return s.buildUnderBudget(ctx, locking, step, conn, migration, index, declare)
	}
	return s.buildInStep(ctx, locking, conn, migration, index, declare, waits)
}

func partitionedBuildRefusal(migration pgmigrate.Migration, index OwableIndex, bound int64) *LargeTableRefusal {
	form := "create index concurrently"
	if index.Unique {
		form = "create unique index concurrently"
	}
	return &LargeTableRefusal{Migration: migration.Name, Statement: form, Table: index.qualifiedTable(), Index: index.qualified(), Limit: bound, Fix: fixPartitioned, atAnySize: true,
		why: "the step read the table right before the statement, partitioned, and PostgreSQL builds no index of a partitioned table concurrently (SQLSTATE 0A000), so neither the step nor the background job can build it, at any size"}
}

func (s *Store) declares(ctx context.Context, migrations []pgmigrate.Migration, migration pgmigrate.Migration) bool {
	i := slices.IndexFunc(migrations, func(m pgmigrate.Migration) bool { return m.Version == migration.Version })
	if i < 0 {
		return false
	}
	texts := &setTexts{set: migrations}
	if step := indexBuildStepOf(ctx); step != nil && step.texts != nil && len(step.texts.set) == len(migrations) && &step.texts.set[0] == &migrations[0] {
		texts = step.texts
	}
	_, owed := owableAt(texts, i, s.noLongerOwedIndexes())
	return owed
}

func stepReadError(locking pgmigrate.Locking, migration pgmigrate.Migration, err error) error {
	if ReadSQLState(err).Is(pgerrcode.LockNotAvailable) {
		return &pgmigrate.LockTimeoutError{Migration: migration.Name, Timeout: cmp.Or(locking.Timeout, pgmigrate.LockTimeout), Err: err}
	}
	return err
}

func (s *Store) buildInStep(ctx context.Context, locking pgmigrate.Locking, conn *pgx.Conn, migration pgmigrate.Migration, index OwableIndex, declare, waits bool) error {
	exec := locking.ExecNonTransactional
	if waits {
		exec = locking.ExecNonTransactionalWaiting
	}
	started := s.clk().Now()
	if err := exec(ctx, conn, migration, s.Pool.Config().BeforeConnect); err != nil {
		return err
	}
	took := s.clk().Now().Sub(started)
	if err := s.afterStatement(ctx, conn); err != nil {
		return err
	}
	if err := recordMarkedBuild(ctx, conn, migration, index, declare); err != nil {
		return err
	}
	logBuiltInStep(migration, index, took)
	return nil
}

var errIndexBuildBudgetSpent = errors.New("the step's index build budget is spent")

func (s *Store) buildUnderBudget(ctx context.Context, locking pgmigrate.Locking, step *indexBuildStep, conn *pgx.Conn, migration pgmigrate.Migration, index OwableIndex, declare bool) error {
	if step.spent >= step.budget {
		return s.recordOwedByTheBudget(ctx, conn, step, migration, index, declare)
	}
	leftover, err := leftoverStands(ctx, conn, index)
	if err != nil {
		return stepReadError(locking, migration, err)
	}
	if leftover {
		if err := recordMarkedBuild(ctx, conn, migration, index, declare); err != nil {
			return err
		}
		slog.Info("dispatch: recorded an index build as owed: an invalid index of its name stands; the background job drops it and builds it",
			"migration", migration.Name, "index", index.qualified(), "table", index.qualifiedTable())
		return nil
	}
	left := step.budget - step.spent
	bounded := locking
	bounded.IndexBuildTimeout = max(left.Truncate(time.Millisecond), time.Millisecond)
	started := s.clk().Now()
	end := started.Add(left)
	err = bounded.ExecNonTransactionalBefore(ctx, conn, migration, s.Pool.Config().BeforeConnect, func(ctx context.Context, conn *pgx.Conn) error {
		left := end.Sub(s.clk().Now()).Truncate(time.Millisecond)
		if left < indexBuildBudgetFloor {
			return errIndexBuildBudgetSpent
		}
		if _, err := conn.Exec(ctx, `select set_config('statement_timeout', $1, false)`, pgx.QueryExecModeExec, strconv.FormatInt(left.Milliseconds(), 10)+"ms"); err != nil {
			return fmt.Errorf("migration %s: bound the build by the budget's remainder, statement_timeout %s: %w", migration.Name, left, err)
		}
		return nil
	})
	took := s.clk().Now().Sub(started)
	step.spent += took
	var timedOut *pgmigrate.LockTimeoutError
	var deadlock *pgmigrate.GiveWayDeadlockError
	switch {
	case err == nil:
		if err := s.afterStatement(ctx, conn); err != nil {
			return err
		}
		if err := recordMarkedBuild(ctx, conn, migration, index, declare); err != nil {
			return err
		}
		logBuiltInStep(migration, index, took)
		return nil
	case errors.Is(err, errIndexBuildBudgetSpent), errors.As(err, &timedOut), errors.As(err, &deadlock), ReadSQLState(err).Is(pgerrcode.QueryCanceled):
		step.spent = step.budget
		return s.recordOwedByTheBudget(ctx, conn, step, migration, index, declare)
	}
	return err
}

func (s *Store) recordOwedByTheBudget(ctx context.Context, conn *pgx.Conn, step *indexBuildStep, migration pgmigrate.Migration, index OwableIndex, declare bool) error {
	if err := recordMarkedBuild(ctx, conn, migration, index, declare); err != nil {
		return err
	}
	slog.Info("dispatch: the step's index build budget is spent; recorded the index build as owed",
		"migration", migration.Name, "index", index.qualified(), "table", index.qualifiedTable(), "budget", step.budget)
	return nil
}

func leftoverStands(ctx context.Context, conn *pgx.Conn, index OwableIndex) (bool, error) {
	var stands bool
	if err := conn.QueryRow(ctx, `select exists (select from pg_index i join pg_class c on c.oid = i.indexrelid
		where i.indrelid = to_regclass($1) and c.relname = $2 and not i.indisvalid)`,
		pgx.QueryExecModeExec, pgx.Identifier{index.Schema, index.Table}.Sanitize(), index.Index).Scan(&stands); err != nil {
		return false, fmt.Errorf("read whether an INVALID index %s stands: %w", index.qualified(), err)
	}
	return stands, nil
}

func recordMarkedBuild(ctx context.Context, conn *pgx.Conn, migration pgmigrate.Migration, index OwableIndex, declare bool) error {
	if !declare {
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

func logBuiltInStep(migration pgmigrate.Migration, index OwableIndex, took time.Duration) {
	slog.Info("dispatch: built an index in the step",
		"migration", migration.Name, "index", index.qualified(), "table", index.qualifiedTable(), "took", took.Round(time.Millisecond))
}
