package store

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/clock"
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

// tableSize is the size of table as pg_total_relation_size reads it, its heap, its TOAST and every
// index it has, and its relkind. A partitioned table (relkind p) has no storage of its own, so its
// size is the sum over every relation of its tree (pg_partition_tree), each partition's indexes
// among them; a partition that is partitioned in turn sums its own tree. table is a name as SQL
// text writes it, qualified or not, which to_regclass reads under q's search_path; a name that
// resolves to no relation reads 0 bytes and no relkind. Each size it reads takes ACCESS SHARE on
// its relation, so the read waits behind a holder of ACCESS EXCLUSIVE for as long as q's
// lock_timeout lets it.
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

// qualified is the index's schema and name, as the step's lines and RetiredIndexes name it.
func (o OwableIndex) qualified() string { return o.Schema + "." + o.Index }

// qualifiedTable is the table's schema and name, as the step's lines name it.
func (o OwableIndex) qualifiedTable() string { return o.Schema + "." + o.Table }

// OwableIndexes is each marked build of the store's set that the set owes (OwableIndex), in
// version order: the marked builds of the set Migrate applies, the embedded set or, in a test
// process, the embedded set joined by WithExtraMigrations' files, less those whose index
// RetiredIndexes retires, NoLongerOwedIndexes or WithNoLongerOwedIndexes lists, or a later
// migration of the set drops. It reads the set with pgmigrate.ReadStatements once per store and
// answers a copy of that reading. A run of MigrateSet over a set of its own declares that set's
// builds by the same rule (applyMarkedBuild); the store's owed set stays this one.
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

// noLongerOwedIndexes is NoLongerOwedIndexes with the names WithNoLongerOwedIndexes gave this store.
func (s *Store) noLongerOwedIndexes() []string {
	return append(NoLongerOwedIndexes(), s.noLongerOwed...)
}

// owableIn is each marked build of set that set owes (owableAt), in set's order.
func owableIn(set []pgmigrate.Migration, noLongerOwed []string) []OwableIndex {
	var owable []OwableIndex
	for i := range set {
		if index, owed := owableAt(set, i, noLongerOwed); owed {
			owable = append(owable, index)
		}
	}
	return owable
}

// owableAt is set[i] as an OwableIndex, where it is a marked build (indexBuildOf), and whether set
// owes it: noLongerOwed and RetiredIndexes leave out its index, and so does a drop index of a
// migration after it in set, set being in version order as pgmigrate.LoadBuilt reads it. A drop
// matches by the name as the statement reader keeps it, an unqualified drop the public schema's
// index, as the runner applies it. A baseline is the schema of the migrations it covers, not a
// later change, so it drops no index.
func owableAt(set []pgmigrate.Migration, i int, noLongerOwed []string) (OwableIndex, bool) {
	index, ok := indexBuildOf(set[i])
	if !ok {
		return OwableIndex{}, false
	}
	if IndexRetired(index.qualified()) || slices.Contains(noLongerOwed, index.qualified()) {
		return index, false
	}
	build := indexReadings.get(set[i].SQL, readIndexes).build
	name := pgmigrate.RelationName{Schema: build.Table.Schema, Name: build.Index.Name}
	for _, later := range set[i+1:] {
		if later.Baseline == nil && slices.ContainsFunc(indexReadings.get(later.SQL, readIndexes).drops, name.Same) {
			return index, false
		}
	}
	return index, true
}

// indexBuildOf is migration as an OwableIndex, where it is a marked migration whose one statement
// the statement reader reads as a build of a named index of a named table.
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

// indexReading is what the owable set reads of a migration's text with the statement reader: its
// one statement, where that is an index build, and each index a drop index of it names, those of
// its do bodies and its functions' bodies included. A text the reader refuses reads as neither:
// PostgreSQL refuses it too, so it drops nothing, and ExecNonTransactional refuses such a marked
// migration at its turn.
type indexReading struct {
	build *pgmigrate.IndexBuildStatement
	drops []pgmigrate.RelationName
}

// indexReadings keeps each text's indexReading, so the marked builds of a run, each of which reads
// whether its whole set owes it, and the store's owable set read each text once per process.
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

// indexBuildDeclarations creates the table in which the step declares each marked build it records,
// built or owed: its version, its index's schema, table and name, whether the build is unique, and
// owed_since, the moment from which the index is owed. The step writes owed_since in the version's
// own transaction, so it is that version's applied_at, and keeps it apart from that row, which a
// down file or a hand delete can remove while a build's overdue check must still read the
// declaration's age. A row records what a build declared and no state of the build: the catalog
// decides at each read whether the index is built, so a hand build, a restore or a clone cannot
// leave the table wrong; unique_build lets a build whose set lacks the declaring migration read a
// valid index that is not unique as not built, as the declaring build's runner refuses it. Its
// shape is a contract between the two builds of a roll, as schema_migrations' is
// (prepareVersionTable): each statement names its columns, and a column added later is nullable or
// has a default.
const indexBuildDeclarations = `create table if not exists index_build_declarations (
	version bigint not null,
	schema text not null,
	table_name text not null,
	index_name text not null,
	unique_build boolean not null default false,
	owed_since timestamptz not null,
	primary key (schema, index_name)
)`

// declareIndexBuild inserts a marked build's row of index_build_declarations, owed since now(), the
// start of the transaction that records its version; a row another run, of this build or another,
// declared stands as it is.
const declareIndexBuild = `insert into index_build_declarations (version, schema, table_name, index_name, unique_build, owed_since)
	values ($1::bigint, $2, $3, $4, $5, now()) on conflict do nothing`

// windowIndexBuilds are the marked builds of the embeddings window's two indexes, and
// windowIndexDrops the transactional migrations that drop those indexes with no if exists, which
// fail where the index is absent. While a drop is pending, the step builds the two indexes
// whatever embeddings' size and with no budget (windowIndexException).
var (
	windowIndexBuilds = []int{20261118011208, 20261118011258}
	windowIndexDrops  = []int{20261124011837, 20261124011838}
)

// windowIndexException says whether migration is one of windowIndexBuilds in a run where a migration
// of windowIndexDrops that migrations holds is pending: one schema_migrations, read on conn, does not
// record.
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

// indexBuildStep is what the marked builds of one migration run share (migrateSet): runKey, the
// connection that holds MigrationRunLockKey and idles while each migration runs, on which the
// budget's timer cancels a build; budget, the store's, zero for none; spent, what the run's small
// builds have spent of it, on the store's clock; and readAhead, the run's one read of the set's
// later migrations (readIndexesAfter). The run hands it to each marked build on its context
// (withIndexBuildStep), through RetryLockTimeouts' attempts. A marked build applied outside a run,
// as the store's test templates apply their sets (applyMigration), finds none and builds as a run
// with no budget does.
type indexBuildStep struct {
	runKey    *pgx.Conn
	budget    time.Duration
	spent     time.Duration
	readAhead sync.Once
}

type indexBuildStepKey struct{}

func withIndexBuildStep(ctx context.Context, step *indexBuildStep) context.Context {
	return context.WithValue(ctx, indexBuildStepKey{}, step)
}

// indexBuildStepOf is the step of the run ctx carries, nil outside a run.
func indexBuildStepOf(ctx context.Context) *indexBuildStep {
	step, _ := ctx.Value(indexBuildStepKey{}).(*indexBuildStep)
	return step
}

// takeRunKey dials one connection outside every pool, with the shared pool's connection
// configuration and its sign-in (BeforeConnect), as pgmigrate's lock watch dials its own, since a
// caller that holds a connection of the shared pool may take no second (poolguard.ErrNestedAcquire),
// and takes MigrationRunLockKey on it, session-level, with pg_try_advisory_lock_shared, which a
// second run's try takes beside it, so two runs at once never wait for each other. The connection
// then idles, holding no snapshot, until freeRunKey frees the key and closes it. A try that
// answers false means that a session holds the key exclusively, which no runner does: the run
// fails before it applies anything, naming each such holder's pid and application_name. A try that
// fails closes the connection, which ends whatever it took.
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

// runKeyHolders names each session of the current database that holds MigrationRunLockKey
// exclusively, by its pid and application_name, or says that none does any longer.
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

// freeRunKey frees MigrationRunLockKey on conn with pg_advisory_unlock_shared, then closes conn
// whatever the unlock answers, as freeKeyThenClose frees the migration key: the unlock is what has
// the key free when the run returns, since a close frees it only once Postgres has ended the
// session, which pgx's Close does not wait for. The unlock runs on a context that ctx's end does
// not reach, bounded by the store's lockTimeout on the wall clock as closeAndDrop's close is, so a
// cancelled run frees the key too. An unlock that does not free it is an error of the run.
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

// closeRunKey closes conn, the run key's connection, on a context that ctx's end does not reach,
// bounded by the store's lockTimeout on the wall clock, as closeAndDrop closes a pooled one.
func (s *Store) closeRunKey(ctx context.Context, conn *pgx.Conn) {
	closing, cancel := context.WithTimeout(context.WithoutCancel(ctx), s.lockTimeout())
	defer cancel()
	_ = conn.Close(closing)
}

// applyMarkedBuild runs migration, a pending marked build of index, on conn, which holds the
// migration key under the run's pinned settings (PinSession), and records its version, declaring
// the build where the set it runs, migrations, owes it (declares). The build of the embeddings
// window's exception (windowIndexException) is built in the step, with no size read and no budget.
// Every other reads its table's size and relkind (tableSize) on conn under the run's Timeout. A
// partitioned table is refused whatever its size (partitionedBuildRefusal), so its build is never
// recorded owed. Above the store's bound (LargeTableBytes) the build is recorded as owed with no
// statement run; at or below it, it is built under the step's budget where the run has one
// (buildUnderBudget), and in the step otherwise (buildInStep), where waits, an optional index's
// build (deferredIndexVersion), waits for its locks with no lock timeout. A read that waits past the
// Timeout is a lock timeout of the migration, which the run's retries try again (stepReadError).
func (s *Store) applyMarkedBuild(ctx context.Context, locking pgmigrate.Locking, conn *pgx.Conn, migrations []pgmigrate.Migration, migration pgmigrate.Migration, index OwableIndex, waits bool) error {
	if step := indexBuildStepOf(ctx); step != nil {
		step.readAhead.Do(func() { readIndexesAfter(migrations, migration) })
	}
	declare := s.declares(migrations, migration)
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

// partitionedBuildRefusal is the refusal of migration, a marked build of index whose table the
// step read as partitioned right before the build: PostgreSQL builds no index of a partitioned table
// concurrently (SQLSTATE 0A000), so the background job could never build it either, and the guard
// refuses it at any size, CI's test databases included.
func partitionedBuildRefusal(migration pgmigrate.Migration, index OwableIndex, bound int64) *LargeTableRefusal {
	form := "create index concurrently"
	if index.Unique {
		form = "create unique index concurrently"
	}
	return &LargeTableRefusal{Migration: migration.Name, Statement: form, Table: index.qualifiedTable(), Index: index.qualified(), Limit: bound, Fix: fixPartitioned, atAnySize: true,
		why: "the step read the table right before the statement, partitioned, and PostgreSQL builds no index of a partitioned table concurrently (SQLSTATE 0A000), so neither the step nor the background job can build it, at any size"}
}

// declares says whether migrations, the set a run applies, owes migration's build (owableAt, with
// the store's lists of indexes no longer owed), so that its record declares it.
func (s *Store) declares(migrations []pgmigrate.Migration, migration pgmigrate.Migration) bool {
	i := slices.IndexFunc(migrations, func(m pgmigrate.Migration) bool { return m.Version == migration.Version })
	if i < 0 {
		return false
	}
	_, owed := owableAt(migrations, i, s.noLongerOwedIndexes())
	return owed
}

// readIndexesAfter reads each migration of set after migration, but a baseline, into indexReadings
// (onProcessors): a run's first marked build reads every later migration of its set to tell
// whether one drops its index (owableAt), and read one after another they hold the run up while
// the database waits.
func readIndexesAfter(set []pgmigrate.Migration, migration pgmigrate.Migration) {
	later := set[slices.IndexFunc(set, func(m pgmigrate.Migration) bool { return m.Version == migration.Version })+1:]
	onProcessors(len(later), func(i int) {
		if later[i].Baseline == nil {
			indexReadings.get(later[i].SQL, readIndexes)
		}
	})
}

// stepReadError is err, a read of the step's on the migration's connection, as the run's retries
// read it: one that Postgres cancelled at its lock_timeout (55P03), the run's Timeout, waiting behind
// a holder of ACCESS EXCLUSIVE, comes back as a *pgmigrate.LockTimeoutError of the migration, which
// RetryLockTimeouts tries again within the run's retry budget; any other as it is.
func stepReadError(locking pgmigrate.Locking, migration pgmigrate.Migration, err error) error {
	if ReadSQLState(err).Is(pgerrcode.LockNotAvailable) {
		return &pgmigrate.LockTimeoutError{Migration: migration.Name, Timeout: cmp.Or(locking.Timeout, pgmigrate.LockTimeout), Err: err}
	}
	return err
}

// buildInStep builds index as the runner builds a marked build with no budget: under locking,
// within RetryLockTimeouts' retries of the migration (applyMigrationWith), each lock wait under its
// IndexBuildTimeout, an INVALID leftover of the index's own name dropped first; where waits, the
// build itself waits with no lock timeout (pgmigrate.Locking.ExecNonTransactionalWaiting). It then
// records the version, declaring the build where declare, and logs the built line.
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

// buildUnderBudget applies a small build under the run's budget. Once the budget is spent, it
// records the build as owed at once. Where an INVALID index of the build's own name stands on its
// table, it records the build as owed at once too and spends nothing: the leftover's drop writes no
// pg_stat_progress_create_index row, so the budget's timer could not cut it, and the build would
// wait again after it. Otherwise it builds once, with no retry, under a copy of locking whose
// IndexBuildTimeout is what is left of the budget, in whole milliseconds and at least one, beside
// a timer at the budget's end that cancels the build's backend (armBudgetTimer), and spends the
// build's time from the budget. A lock timeout, a deadlock with the background job's build
// (*pgmigrate.GiveWayDeadlockError) or the timer's cancel (57014) ends the budget and records the
// build as owed; any other error fails the run. Where the timer sent its cancel, the signal can
// reach the build's backend after the build has returned, so the version's record that it fails
// with 57014 is tried once more (recordAfterBudget).
func (s *Store) buildUnderBudget(ctx context.Context, locking pgmigrate.Locking, step *indexBuildStep, conn *pgx.Conn, migration pgmigrate.Migration, index OwableIndex, declare bool) error {
	if step.spent >= step.budget {
		return s.recordOwedByTheBudget(ctx, conn, step, migration, index, declare, false)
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
	timer := s.armBudgetTimer(ctx, step.runKey, conn.PgConn().PID(), left)
	started := s.clk().Now()
	err = bounded.ExecNonTransactional(ctx, conn, migration, s.Pool.Config().BeforeConnect)
	sent := timer.stop()
	took := s.clk().Now().Sub(started)
	step.spent += took
	var timedOut *pgmigrate.LockTimeoutError
	var deadlock *pgmigrate.GiveWayDeadlockError
	switch {
	case err == nil:
		if err := s.afterStatement(ctx, conn); err != nil {
			return err
		}
		if err := recordAfterBudget(ctx, conn, migration, index, declare, sent); err != nil {
			return err
		}
		logBuiltInStep(migration, index, took)
		return nil
	case errors.As(err, &timedOut), errors.As(err, &deadlock), sent && ReadSQLState(err).Is(pgerrcode.QueryCanceled):
		step.spent = step.budget
		return s.recordOwedByTheBudget(ctx, conn, step, migration, index, declare, sent)
	}
	return err
}

// recordOwedByTheBudget records a small build as owed once the step's budget is spent, and logs the
// budget's line.
func (s *Store) recordOwedByTheBudget(ctx context.Context, conn *pgx.Conn, step *indexBuildStep, migration pgmigrate.Migration, index OwableIndex, declare, sent bool) error {
	if err := recordAfterBudget(ctx, conn, migration, index, declare, sent); err != nil {
		return err
	}
	slog.Info("dispatch: the step's index build budget is spent; recorded the index build as owed",
		"migration", migration.Name, "index", index.qualified(), "table", index.qualifiedTable(), "budget", step.budget)
	return nil
}

// leftoverStands says whether an INVALID index of index's own name stands on index's own table, as a
// build that failed or was cancelled leaves it; one of that name on another table is no leftover.
func leftoverStands(ctx context.Context, conn *pgx.Conn, index OwableIndex) (bool, error) {
	var stands bool
	if err := conn.QueryRow(ctx, `select exists (select from pg_index i join pg_class c on c.oid = i.indexrelid
		where i.indrelid = to_regclass($1) and c.relname = $2 and not i.indisvalid)`,
		pgx.QueryExecModeExec, pgx.Identifier{index.Schema, index.Table}.Sanitize(), index.Index).Scan(&stands); err != nil {
		return false, fmt.Errorf("read whether an INVALID index %s stands: %w", index.qualified(), err)
	}
	return stands, nil
}

// budgetCancel cancels the concurrent build of backend $1 where pg_stat_progress_create_index lists
// it in the current database, and answers whether it signalled it.
const budgetCancel = `select coalesce(bool_or(pg_cancel_backend(p.pid)), false) from pg_stat_progress_create_index p
	where p.pid = $1 and p.datid = (select oid from pg_database where datname = current_database())`

// budgetTimer is the timer at the end of the step's budget that cancels a small build (armBudgetTimer).
type budgetTimer struct {
	timer clock.Timer
	// done is closed once the timer's func has returned.
	done chan struct{}
	// sent says that the func signalled the build; the func writes it before done closes.
	sent bool
}

// armBudgetTimer arms a timer on the store's clock that, after left, sends budgetCancel for the
// build of backend pid on runKey, the run key's connection, which idles while the build runs. Its
// statement runs on a context that ctx's end does not reach, bounded by the store's lockTimeout; a
// failure is logged at WARN, and the build then runs on to its end.
func (s *Store) armBudgetTimer(ctx context.Context, runKey *pgx.Conn, pid uint32, left time.Duration) *budgetTimer {
	t := &budgetTimer{done: make(chan struct{})}
	t.timer = s.clk().AfterFunc(left, func() {
		defer close(t.done)
		cancelling, cancel := context.WithTimeout(context.WithoutCancel(ctx), s.lockTimeout())
		defer cancel()
		if err := runKey.QueryRow(cancelling, budgetCancel, pgx.QueryExecModeExec, pid).Scan(&t.sent); err != nil {
			slog.Warn("dispatch: the step's index build budget ended, and the cancel of its build failed, so the build runs on to its end",
				"pid", pid, "error", err)
		}
	})
	return t
}

// stop stops t, or, where its func has started, waits for that func to return, since a pgx.Conn
// serves one caller at a time and the run's next statement on the run key's connection must meet
// none of the timer's; it answers whether the func signalled the build.
func (t *budgetTimer) stop() bool {
	if !t.timer.Stop() {
		<-t.done
	}
	return t.sent
}

// recordMarkedBuild records migration's version on conn and, where declare, inserts index's row into
// index_build_declarations in the same transaction (declareIndexBuild).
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

// recordAfterBudget is recordMarkedBuild after a build under the budget, tried once more where the
// budget's timer sent its cancel and the record failed with 57014: the signal reached the backend
// after the build had returned, and no second one follows it. No test can order a signal against
// the next statement.
func recordAfterBudget(ctx context.Context, conn *pgx.Conn, migration pgmigrate.Migration, index OwableIndex, declare, sent bool) error {
	err := recordMarkedBuild(ctx, conn, migration, index, declare)
	if sent && ReadSQLState(err).Is(pgerrcode.QueryCanceled) {
		err = recordMarkedBuild(ctx, conn, migration, index, declare)
	}
	return err
}

// logBuiltInStep logs a marked build the step built.
func logBuiltInStep(migration pgmigrate.Migration, index OwableIndex, took time.Duration) {
	slog.Info("dispatch: built an index in the step",
		"migration", migration.Name, "index", index.qualified(), "table", index.qualifiedTable(), "took", took.Round(time.Millisecond))
}
