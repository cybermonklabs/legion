package store

import (
	"context"
	"sync/atomic"
	"testing"
	"testing/fstest"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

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

func countingPool(counter *countingStatements) func(*pgxpool.Config) {
	return func(config *pgxpool.Config) { config.ConnConfig.Tracer = counter }
}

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

const wholeVersionRead = `select version, name, checksum, applied_checksum from "schema_migrations" order by version`

// TestAWalkReadsItsVersionTableWholeAsOftenWhateverItsLength is a walk that judges its version
// table whole once, not once for each migration (pgmigrate.Judged): a walk of five migrations,
// a marked index build and a non-transactional drop among them, reads the table whole as often as
// a walk of one.
func TestAWalkReadsItsVersionTableWholeAsOftenWhateverItsLength(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	five := fstest.MapFS{
		"migrations/0001_a.up.sql":         {Data: []byte("create table a (id int)")},
		"migrations/0002_a_id.up.sql":      {Data: []byte("-- pgmigrate:non-transactional\ncreate index concurrently if not exists a_id on a (id);")},
		"migrations/0003_b.up.sql":         {Data: []byte("create table b (id int)")},
		"migrations/0004_drop_a_id.up.sql": {Data: []byte("-- pgmigrate:non-transactional\ndrop index concurrently if exists a_id;")},
		"migrations/0005_c.up.sql":         {Data: []byte("create table c (id int)")},
	}
	one := fstest.MapFS{"migrations/0001_a.up.sql": five["migrations/0001_a.up.sql"]}
	reads := map[int]int64{}
	for _, set := range []fstest.MapFS{one, five} {
		counted := &countingStatements{text: wholeVersionRead}
		store := openIsolatedStoreWithPool(t, countingPool(counted))
		if err := store.migrate(ctx, set); err != nil {
			t.Fatalf("migrate the set of %d: %v", len(set), err)
		}
		if got := recordedVersionCount(t, store); got != len(set) {
			t.Fatalf("schema_migrations holds %d rows after the set of %d", got, len(set))
		}
		reads[len(set)] = counted.count.Load()
	}
	if reads[1] == 0 {
		t.Fatalf("the walk of one migration read schema_migrations whole no time: wholeVersionRead is not the statement the runner sends, so the counts prove nothing")
	}
	if reads[5] != reads[1] {
		t.Errorf("the walk of five migrations read schema_migrations whole %d times, the walk of one %d; want as often", reads[5], reads[1])
	}
}

func recordedVersionCount(t *testing.T, store *Store) int {
	t.Helper()
	var rows int
	if err := store.Pool.QueryRow(context.Background(), "select count(*) from schema_migrations").Scan(&rows); err != nil {
		t.Fatalf("count the recorded versions: %v", err)
	}
	return rows
}
