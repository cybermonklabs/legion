package store

import (
	"context"
	"sync/atomic"
	"testing"
	"testing/fstest"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testwait"
)

// countingStatements counts, on every connection of a pool, the queries whose text is one of its
// own.
type countingStatements struct {
	text  string
	count atomic.Int64
}

func (c *countingStatements) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if data.SQL == c.text {
		c.count.Add(1)
	}
	return ctx
}

func (c *countingStatements) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// countingPool is openIsolatedStoreWithPool's configure for a pool whose connections count the
// queries of one text.
func countingPool(counter *countingStatements) func(*pgxpool.Config) {
	return func(config *pgxpool.Config) { config.ConnConfig.Tracer = counter }
}

// A boot judges and applies what its prepare did not read as recorded, and nothing else. The
// prepare reads every row of schema_migrations and judges each against the whole set, in one
// transaction under the runner's advisory key (prepareVersionTable, pgmigrate.ReconcileRecorded);
// a migration that judgment read as recorded is applied, so the runner takes no locked
// transaction or connection of its own for it. Before this, a boot of an already-migrated
// database took one for every migration of the set, on every boot of every process, and 339
// times over in the dispatch-memory suite, which starts a server per measured window.
//
// The three migrates below are the three cases: an empty database, where every migration is
// applied and judged; the same set again, where nothing is; and a set with one migration more,
// where that one alone is applied and judged, so the skip cannot be a boot that does nothing.
//
// Control: take the `recorded[migration.Version]` skip out of migrateThrough and the second
// migrate judges all five again (5, not 0), and the third all six (6, not 1), and this fails on
// the first of them.
func TestABootJudgesOnlyTheMigrationsItsPrepareDidNotReadAsRecorded(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	judged := &countingStatements{text: appliedCheck}
	store := openIsolatedStoreWithPool(t, countingPool(judged))
	set := fstest.MapFS{
		"migrations/0001_a.up.sql": {Data: []byte("create table a (id int)")},
		"migrations/0002_b.up.sql": {Data: []byte("create table b (id int)")},
		"migrations/0003_c.up.sql": {Data: []byte("create table c (id int)")},
		"migrations/0004_d.up.sql": {Data: []byte("create table d (id int)")},
		"migrations/0005_e.up.sql": {Data: []byte("create table e (id int)")},
	}

	if err := store.migrate(ctx, set); err != nil {
		t.Fatalf("the first migrate: %v", err)
	}
	if got := judged.count.Load(); got != int64(len(set)) {
		t.Fatalf("the first migrate judged %d migrations; want one for each of the %d it applied: appliedCheck is not the statement the runner sends, so the counts below prove nothing", got, len(set))
	}
	if got := recordedVersionCount(t, store); got != len(set) {
		t.Fatalf("schema_migrations holds %d rows after the first migrate; want %d", got, len(set))
	}

	judged.count.Store(0)
	if err := store.migrate(ctx, set); err != nil {
		t.Fatalf("the second migrate: %v", err)
	}
	if got := judged.count.Load(); got != 0 {
		t.Errorf("a boot of a database that records every migration judged %d of them; want none: the prepare read them all as recorded", got)
	}
	if got := recordedVersionCount(t, store); got != len(set) {
		t.Errorf("schema_migrations holds %d rows after the second migrate; want the same %d", got, len(set))
	}

	grown := fstest.MapFS{"migrations/0006_f.up.sql": {Data: []byte("create table f (id int)")}}
	for name, file := range set {
		grown[name] = file
	}
	judged.count.Store(0)
	if err := store.migrate(ctx, grown); err != nil {
		t.Fatalf("the migrate of the grown set: %v", err)
	}
	if got := judged.count.Load(); got != 1 {
		t.Errorf("the migrate of a set with one migration more judged %d of them; want the one it applies", got)
	}
	if got := recordedVersionCount(t, store); got != len(grown) {
		t.Errorf("schema_migrations holds %d rows after the grown set; want %d: the new migration was not applied", got, len(grown))
	}
	var made bool
	if err := store.Pool.QueryRow(ctx, "select to_regclass('f') is not null").Scan(&made); err != nil {
		t.Fatalf("look for what 0006 makes: %v", err)
	}
	if !made {
		t.Errorf("table f is not there: the boot skipped a migration its prepare did not read as recorded")
	}
}

// Another boot can record a nontransactional migration after this run's prepare read the table.
// Drive that post-prepare state directly: an ordinary boot now skips versions its prepare found
// recorded, so a second migrate would not exercise applyNonTransactionalMigration's give-back.
// The pool holds one connection, and the next operation must get that same pgx connection without
// a new dial. Counting the build's own SQL proves it ran once, not again on the recorded path.
//
// Control: replace the applied branch's give-back with return nil, letting freeKeyThenClose end
// the connection, and the next acquisition fails the warm-reuse assertion below.
func TestARecordedNonTransactionalMigrationReturnsItsConnectionWarm(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	const statement = "-- pgmigrate:non-transactional\ncreate index concurrently if not exists recorded_warm_id on recorded_warm (id);"
	executed := &countingStatements{text: statement}
	store := openIsolatedStoreWithPool(t, func(config *pgxpool.Config) {
		config.MaxConns = 1
		countingPool(executed)(config)
	})
	store.locking.Deadline = clock.DeadlineAt(testwait.GiveUpAt(t))
	set := fstest.MapFS{
		"migrations/0001_recorded_warm.up.sql": {Data: []byte(statement)},
	}
	migrations, err := pgmigrate.Load(set, "migrations")
	if err != nil {
		t.Fatalf("load the set: %v", err)
	}
	migration := migrations[0]
	if _, err := store.Pool.Exec(ctx, "create table recorded_warm (id integer)"); err != nil {
		t.Fatalf("create the index's table: %v", err)
	}
	recorded, err := store.prepareVersionTable(ctx, migrations)
	if err != nil {
		t.Fatalf("prepare the version table: %v", err)
	}
	if len(recorded) != 0 {
		t.Fatalf("prepare found versions %v recorded; want none before the other boot applies the migration", recorded)
	}
	// Apply and record exactly as the other boot would, after this run's prepare has finished.
	if err := store.applyMigration(ctx, migrations, migration); err != nil {
		t.Fatalf("apply the migration after prepare: %v", err)
	}
	if got := executed.count.Load(); got != 1 {
		t.Fatalf("the first apply sent the build's SQL %d times; want once, so the later count proves it is not executed twice", got)
	}

	pooled, err := store.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire the connection to keep warm: %v", err)
	}
	warm := pooled.Conn()
	var name, checksum, appliedChecksum string
	err = pooled.QueryRow(ctx, "select name, checksum, applied_checksum from schema_migrations where version = $1::bigint", migration.Version).
		Scan(&name, &checksum, &appliedChecksum)
	pooled.Release()
	if err != nil {
		t.Fatalf("read the recorded identity: %v", err)
	}
	identity := migration.RecordedIdentity()
	if name != identity.Name || checksum != identity.Checksum || appliedChecksum != migration.Checksum {
		t.Fatalf("the recorded identity is (%q, %q, %q); want (%q, %q, %q)", name, checksum, appliedChecksum, identity.Name, identity.Checksum, migration.Checksum)
	}
	made := store.Pool.Stat().NewConnsCount()

	if err := store.applyNonTransactionalMigration(ctx, store.locking, migrations, migration); err != nil {
		t.Fatalf("find the nontransactional migration already recorded: %v", err)
	}
	next, err := store.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire for the next operation: %v", err)
	}
	defer next.Release()
	if got := store.Pool.Stat().NewConnsCount(); next.Conn() != warm || got != made {
		t.Fatalf("the next operation got connection %p instead of %p, with new connections %d -> %d; want the recorded migration's connection returned warm", next.Conn(), warm, made, got)
	}
	if got := executed.count.Load(); got != 1 {
		t.Errorf("the build's SQL ran %d times; want the first apply alone, not a second execution of the recorded migration", got)
	}
	var rows int
	if err := next.QueryRow(ctx, "select count(*) from schema_migrations").Scan(&rows); err != nil {
		t.Fatalf("read the versions on the reused connection: %v", err)
	}
	if rows != 1 {
		t.Errorf("schema_migrations holds %d rows on the reused connection; want the one already recorded", rows)
	}
}

// recordedVersionCount is how many versions schema_migrations records.
func recordedVersionCount(t *testing.T, store *Store) int {
	t.Helper()
	var rows int
	if err := store.Pool.QueryRow(context.Background(), "select count(*) from schema_migrations").Scan(&rows); err != nil {
		t.Fatalf("count the recorded versions: %v", err)
	}
	return rows
}
