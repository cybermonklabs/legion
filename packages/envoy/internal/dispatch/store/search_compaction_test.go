package store

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testwait"
)

// 20261216004846 sets every bm25 index of search_items to manual compaction.
const searchItemsBM25ManualCompaction = 20261216004846

// bm25Compactions is each index of names's compaction storage parameter, "" where the index has
// none, which is pg_textsearch's default, inline, and absent where no index has the name.
func bm25Compactions(t *testing.T, db *Store, names []string) map[string]string {
	t.Helper()
	rows, err := db.Pool.Query(context.Background(), `select c.relname,
			coalesce((select option_value from pg_options_to_table(c.reloptions) where option_name = 'compaction'), '')
		from pg_class c where c.relname = any($1)`, names)
	if err != nil {
		t.Fatalf("read the indexes' compaction: %v", err)
	}
	compactions := map[string]string{}
	for rows.Next() {
		var name, compaction string
		if err := rows.Scan(&name, &compaction); err != nil {
			t.Fatal(err)
		}
		compactions[name] = compaction
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return compactions
}

// requireTextSearchSuperuser fails t where the test database's login is no superuser:
// pg_textsearch's debugging settings, which hold a maintenance lock still, are a superuser's to
// set. CI's login is a superuser, as the issue pods' test server's is.
func requireTextSearchSuperuser(t *testing.T, db *Store) {
	t.Helper()
	var super bool
	if err := db.Pool.QueryRow(context.Background(), `select rolsuper from pg_roles where rolname = current_user`).Scan(&super); err != nil {
		t.Fatal(err)
	}
	if !super {
		t.Fatal("the test database's login is no superuser, and only a superuser sets pg_textsearch's debugging settings this test holds a maintenance lock with; CI's login is a superuser")
	}
}

// seedSearchItemDocuments stores n documents of project SRCH of 12 KB each and drains them into
// search_items, so each bm25 index over documents' text holds them.
func seedSearchItemDocuments(t *testing.T, db *Store, n int) {
	t.Helper()
	seedSearchItemsProject(t, db)
	for i := range n {
		document := seedSearchItemsRow(t, db, "a document", `
			insert into artifacts (project_key, slug, name, kind, created_by)
			values ('SRCH', $1, $2, 'doc', $3) returning id::text`,
			fmt.Sprintf("compaction-note-%d-md", i), fmt.Sprintf("compaction-note-%d.md", i), searchItemsAlice)
		seedSearchItemsVersion(t, db, document, 1, batchMarkdown(12<<10, uint64(i), 1))
	}
	drainEverySearchItem(t, db)
}

// The migration sets each of the nine bm25 indexes of search_items, as the release before builds
// them, to manual compaction, and leaves the GIN and btree indexes as they were; an index built
// after it takes the option from its build statement. Before the migration none is manual, which
// is the control: the reading after it is the migration's work.
func TestTheManualCompactionMigrationLeavesEveryBM25IndexManual(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db := openMigratedTestStore(t, searchItemsBM25ManualCompaction-1)
	var config string
	if err := db.Pool.QueryRow(ctx, searchBM25ConfigLiteralSQL).Scan(&config); err != nil {
		t.Fatalf("read the bm25 text configuration: %v", err)
	}
	for _, index := range searchIndexes {
		statement := strings.ReplaceAll(index.Statement, ", compaction = 'manual'", "")
		statement = strings.ReplaceAll(statement, searchBM25ConfigMarker, config)
		if _, err := db.Pool.Exec(ctx, statement); err != nil {
			t.Fatalf("build %s as the release before builds it: %v", index.Name, err)
		}
	}
	bm25 := SearchBM25Indexes()
	if len(bm25) != 9 {
		t.Fatalf("SearchBM25Indexes is %v, want the nine bm25 indexes of search_items", bm25)
	}
	for name, compaction := range bm25Compactions(t, db, bm25) {
		if compaction != "" {
			t.Fatalf("control: %s's compaction is %q before the migration, want none (inline)", name, compaction)
		}
	}

	migrateAbove(t, db, searchItemsBM25ManualCompaction-1, searchItemsBM25ManualCompaction)
	after := bm25Compactions(t, db, bm25)
	for _, name := range bm25 {
		if after[name] != "manual" {
			t.Errorf("%s's compaction is %q after the migration, want manual", name, after[name])
		}
	}
	for name, compaction := range bm25Compactions(t, db, []string{"search_items_search", "search_items_kind_written_at"}) {
		if compaction != "" {
			t.Errorf("%s, no bm25 index, has compaction %q after the migration", name, compaction)
		}
	}

	if _, err := db.Pool.Exec(ctx, `drop index search_items_bm25_ask`); err != nil {
		t.Fatal(err)
	}
	if built, err := db.BuildSearchIndexes(ctx); err != nil || len(built) != 1 {
		t.Fatalf("BuildSearchIndexes built %v, %v; want search_items_bm25_ask alone", built, err)
	}
	if got := bm25Compactions(t, db, []string{"search_items_bm25_ask"})["search_items_bm25_ask"]; got != "manual" {
		t.Errorf("search_items_bm25_ask built after the migration has compaction %q, want manual from its build statement", got)
	}
}

// maintenanceLockHolder is a backend that holds a bm25 index's maintenance lock: a VACUUM of
// search_items whose session pauses pg_textsearch's segment graph snapshot, which VACUUM takes
// under each bm25 index's maintenance lock (src/access/vacuum.c), so it holds that lock for the
// pause.
type maintenanceLockHolder struct {
	conn *pgx.Conn
	done chan error
}

func holdMaintenanceLock(t *testing.T, db *Store, pause time.Duration) *maintenanceLockHolder {
	t.Helper()
	ctx := context.Background()
	conn, err := pgx.ConnectConfig(ctx, db.Pool.Config().ConnConfig.Copy())
	if err != nil {
		t.Fatalf("connect the holder: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	if _, err := conn.Exec(ctx, fmt.Sprintf(`set pg_textsearch.debug_segment_graph_snapshot_pause_ms = %d`, pause.Milliseconds())); err != nil {
		t.Fatalf("pause the holder's snapshots: %v", err)
	}
	holder := &maintenanceLockHolder{conn: conn, done: make(chan error, 1)}
	go func() {
		_, err := conn.Exec(ctx, `vacuum (index_cleanup on, parallel 0) search_items`)
		holder.done <- err
	}()
	return holder
}

// A step that finds another session holding its index's maintenance lock waits for it no longer
// than its lock_timeout and ends with 55P03, holding nothing, where it would otherwise wait out the
// whole hold. The holder pauses 4 s in the lock, so a step bounded by anything but its 100 ms
// lock_timeout ends past 1 s. The step's own backend names the lock it waits on: under
// log_lock_waits it reports the wait once deadlock_timeout, here 1 ms, has passed in it, and its
// connection takes the report at client_min_messages log, before the step's answer. A sample of
// pg_locks from another session can fall wholly outside a wait of 100 ms on a loaded machine. The
// report names the index's object in pg_am and not its subid; the step asks for no lock of that
// object before the maintenance lock (subid 3, tp_compact_index_step in pg_textsearch's
// src/access/compaction_api.c), so a wait on it is a wait on that lock, not on the index's
// relation lock, which VACUUM's ROW EXCLUSIVE leaves free.
func TestABM25StepRefusedByAHeldMaintenanceLockWaitsNoLongerThanItsLockTimeout(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db := openMigratedTestStore(t, latestVersion)
	requireTextSearchSuperuser(t, db)
	seedSearchItemDocuments(t, db, 3)
	var mu sync.Mutex
	var reports []string
	stepper := storeWithPool(t, db.Pool.Config().ConnString(), func(config *pgxpool.Config) {
		config.ConnConfig.RuntimeParams["log_lock_waits"] = "on"
		config.ConnConfig.RuntimeParams["deadlock_timeout"] = "1ms"
		config.ConnConfig.RuntimeParams["client_min_messages"] = "log"
		config.ConnConfig.OnNotice = func(_ *pgconn.PgConn, notice *pgconn.Notice) {
			mu.Lock()
			defer mu.Unlock()
			reports = append(reports, notice.Message)
		}
	})
	holder := holdMaintenanceLock(t, db, 4*time.Second)
	holderPID := int32(holder.conn.PgConn().PID())
	index := testwait.Until(t, "the VACUUM to hold a bm25 index's maintenance lock", func() (string, bool) {
		var name string
		err := db.Pool.QueryRow(ctx, `select l.objid::regclass::text from pg_locks l
			where l.pid = $1 and l.locktype = 'object' and l.classid = 'pg_am'::regclass and l.objsubid = 3 and l.granted`,
			holderPID).Scan(&name)
		return name, err == nil
	})
	var maintenanceLock string
	if err := db.Pool.QueryRow(ctx, `select format('ExclusiveLock on object %s of class %s of database %s',
			$1::regclass::oid, 'pg_am'::regclass::oid, oid) from pg_database where datname = current_database()`,
		index).Scan(&maintenanceLock); err != nil {
		t.Fatalf("name the maintenance lock of %s: %v", index, err)
	}
	// Connected first, so the step's time holds no connect.
	if _, err := stepper.Pool.Exec(ctx, `select 1`); err != nil {
		t.Fatalf("connect the step's pool: %v", err)
	}
	started := time.Now()
	_, err := stepper.CompactBM25Step(ctx, index, BM25Bounds{Statement: 2 * time.Second, Lock: 100 * time.Millisecond})
	took := time.Since(started)
	if _, cancelErr := db.Pool.Exec(ctx, `select pg_cancel_backend($1)`, holderPID); cancelErr != nil {
		t.Fatalf("end the holder: %v", cancelErr)
	}
	testwait.Receive(t, "the holder's VACUUM to end", holder.done)

	if !IsLockNotAvailable(err) {
		t.Fatalf("the step of %s beside a held maintenance lock answered %v, want 55P03 from its lock_timeout", index, err)
	}
	if took < 100*time.Millisecond || took >= time.Second {
		t.Errorf("the step of %s took %s beside a lock held for 4 s, want its 100 ms lock_timeout and not the hold", index, took)
	}
	mu.Lock()
	defer mu.Unlock()
	reported := func(what string) bool {
		return slices.ContainsFunc(reports, func(report string) bool {
			return strings.Contains(report, what+" "+maintenanceLock+" after")
		})
	}
	if !reported("still waiting for") || reported("acquired") {
		t.Errorf("the step of %s reported %q; want a wait for its maintenance lock, %s, and no grant of it, so its refusal came from that lock", index, reports, maintenanceLock)
	}
}

// cutRebuild starts REINDEX INDEX CONCURRENTLY of index on a connection of its own while hold holds
// what the rebuild waits for at phase, and cancels the rebuild's backend once its progress names
// phase, as a server's restart or an operator's cancel cuts one off.
func cutRebuild(t *testing.T, db *Store, index, phase string, hold func() func()) {
	t.Helper()
	ctx := context.Background()
	conn, err := pgx.ConnectConfig(ctx, db.Pool.Config().ConnConfig.Copy())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(context.Background()) }()
	release := hold()
	defer release()
	pid := int32(conn.PgConn().PID())
	done := make(chan error, 1)
	go func() {
		_, err := conn.Exec(ctx, "reindex index concurrently "+index)
		done <- err
	}()
	testwait.Eventually(t, fmt.Sprintf("the rebuild of %s to reach %q", index, phase), func() bool {
		var at string
		_ = db.Pool.QueryRow(ctx, `select coalesce(phase, '') from pg_stat_progress_create_index where pid = $1`, pid).Scan(&at)
		return strings.HasPrefix(at, phase)
	})
	if _, err := db.Pool.Exec(ctx, `select pg_cancel_backend($1)`, pid); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the cut rebuild to end", done); !TryEndedAtBound(err) {
		t.Fatalf("the cut rebuild of %s answered %v, want 57014", index, err)
	}
}

// holdTransaction opens a transaction on a connection of its own and runs read in it, and answers
// what ends it.
func holdTransaction(t *testing.T, db *Store, options pgx.TxOptions, read string) func() func() {
	return func() func() {
		t.Helper()
		ctx := context.Background()
		conn, err := pgx.ConnectConfig(ctx, db.Pool.Config().ConnConfig.Copy())
		if err != nil {
			t.Fatal(err)
		}
		tx, err := conn.BeginTx(ctx, options)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(ctx, read); err != nil {
			t.Fatal(err)
		}
		return func() {
			_ = tx.Rollback(context.Background())
			_ = conn.Close(context.Background())
		}
	}
}

// indexesNamed is each index on search_items whose name begins with prefix, and whether it is valid.
func indexesNamed(t *testing.T, db *Store, prefix string) map[string]bool {
	t.Helper()
	rows, err := db.Pool.Query(context.Background(), `select c.relname, i.indisvalid from pg_index i join pg_class c on c.oid = i.indexrelid
		where i.indrelid = 'search_items'::regclass and c.relname like $1 || '%'`, prefix)
	if err != nil {
		t.Fatal(err)
	}
	named := map[string]bool{}
	for rows.Next() {
		var name string
		var valid bool
		if err := rows.Scan(&name, &valid); err != nil {
			t.Fatal(err)
		}
		named[name] = valid
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return named
}

// A rebuild cut off before its swap leaves its copy, <index>_ccnew, INVALID, and one cut off after
// it leaves the old index, renamed <index>_ccold, INVALID; both go on taking each insert into
// search_items. RebuildSearchIndex drops both before it rebuilds the index, so the index stands
// valid and manual and nothing of an earlier rebuild is left; the read of the leftovers names the
// index before and nothing after. search_items_bm25's own name begins the copies' of no other
// index, so a leftover of search_items_bm25_document is not read as one of search_items_bm25.
func TestARebuildDropsTheCopiesACutOffRebuildLeftAndRebuildsTheIndex(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db := openMigratedTestStore(t, latestVersion)
	seedSearchItemDocuments(t, db, 3)
	const index = "search_items_bm25_document"
	cutRebuild(t, db, index, "waiting for old snapshots",
		holdTransaction(t, db, pgx.TxOptions{IsoLevel: pgx.RepeatableRead}, `select count(*) from artifacts`))
	cutRebuild(t, db, index, "waiting for readers", holdTransaction(t, db, pgx.TxOptions{}, `select count(*) from search_items`))
	cut := indexesNamed(t, db, index)
	if valid, ok := cut[index+"_ccnew"]; !ok || valid {
		t.Fatalf("the rebuilds cut off left %v, want %s_ccnew INVALID", cut, index)
	}
	if valid, ok := cut[index+"_ccold"]; !ok || valid {
		t.Fatalf("the rebuilds cut off left %v, want %s_ccold INVALID", cut, index)
	}
	if leftovers, err := db.SearchIndexRebuildLeftovers(ctx); err != nil || len(leftovers) != 1 || leftovers[0] != index {
		t.Fatalf("SearchIndexRebuildLeftovers answered %v, %v; want %s alone", leftovers, err, index)
	}

	bounds := BM25Bounds{Statement: 2 * time.Second, Lock: 100 * time.Millisecond}
	if err := db.RebuildSearchIndex(ctx, index, bounds); err != nil {
		t.Fatalf("rebuild %s: %v", index, err)
	}
	if recent, err := db.SearchIndexesRebuiltWithin(ctx, time.Hour, bounds); err != nil || len(recent) != 1 || recent[0] != index {
		t.Errorf("SearchIndexesRebuiltWithin answered %v, %v after the rebuild; want %s, recorded on the database's clock", recent, err, index)
	}
	if after := indexesNamed(t, db, index); len(after) != 1 || !after[index] {
		t.Errorf("after the rebuild search_items holds %v, want %s valid alone", after, index)
	}
	if leftovers, err := db.SearchIndexRebuildLeftovers(ctx); err != nil || len(leftovers) != 0 {
		t.Errorf("SearchIndexRebuildLeftovers answered %v, %v after the rebuild; want none", leftovers, err)
	}
	if got := bm25Compactions(t, db, []string{index})[index]; got != "manual" {
		t.Errorf("the rebuilt %s has compaction %q, want manual", index, got)
	}
	if missing, err := db.MissingSearchIndexes(ctx); err != nil || missing != 0 {
		t.Errorf("MissingSearchIndexes answered %v, %v after the rebuild; want none", missing, err)
	}
}

// Debt counts at level 0 what lies past the more of a fresh build's segments and
// segments_per_level - 1, and above it what lies past segments_per_level - 1 a level: a rebuilt
// index's own segments and a merged index owe nothing, and a level that stopped merging owes each
// segment past its share.
func TestBM25DebtCountsWhatALevelHoldsPastItsShare(t *testing.T) {
	t.Parallel()
	const gb = SearchIndexBuildMemory
	for _, row := range []struct {
		name   string
		levels BM25Levels
		size   int64
		debt   int
	}{
		{"empty", BM25Levels{0, 0, 0}, 0, 0},
		{"a rebuild's twelve segments of a 12 GB index", BM25Levels{12, 0, 0}, 12 * gb, 0},
		{"merged: seven a level", BM25Levels{7, 7, 7}, gb, 0},
		{"a full level the next tick merges", BM25Levels{8, 0, 0}, gb, 1},
		{"level 0 that stopped merging", BM25Levels{20, 3, 0}, gb, 13},
		{"a rebuild's segments and level 0 past them", BM25Levels{15, 0, 0}, 12 * gb, 3},
		{"level 2 that stopped merging", BM25Levels{3, 5, 16}, gb, 9},
	} {
		if got := (BM25Index{Levels: row.levels, PerLevel: 8, Size: row.size}).Debt(gb); got != row.debt {
			t.Errorf("%s: Debt of %v at %d bytes = %d, want %d", row.name, row.levels, row.size, got, row.debt)
		}
	}
}

// SearchIndexBuildMemory is the memory the build's settings give a rebuild,
// pgmigrate.IndexBuildMaintenanceWorkMem, as Postgres reads it.
func TestSearchIndexBuildMemoryIsTheBuildsMaintenanceWorkMem(t *testing.T) {
	t.Parallel()
	db := openMigratedTestStore(t, latestVersion)
	var bytes int64
	if err := db.Pool.QueryRow(context.Background(), `select pg_size_bytes($1)`, pgmigrate.IndexBuildMaintenanceWorkMem).Scan(&bytes); err != nil {
		t.Fatal(err)
	}
	if bytes != SearchIndexBuildMemory {
		t.Errorf("pgmigrate.IndexBuildMaintenanceWorkMem %q is %d bytes, SearchIndexBuildMemory %d", pgmigrate.IndexBuildMaintenanceWorkMem, bytes, SearchIndexBuildMemory)
	}
}

// A step's transaction under BM25StepBounds runs a statement of 3 s, past the reads' 2 s, and
// Postgres ends one at 4.5 s, so the transaction stays under 5 s.
func TestABM25StepTransactionRunsToFourAndAHalfSeconds(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db := openMigratedTestStore(t, latestVersion)
	sleep := func(seconds int) func(pgx.Tx) error {
		return func(tx pgx.Tx) error {
			_, err := tx.Exec(ctx, fmt.Sprintf("select pg_sleep(%d)", seconds))
			return err
		}
	}
	if err := db.inBM25Pass(ctx, BM25StepBounds, sleep(3)); err != nil {
		t.Fatalf("a 3 s statement under BM25StepBounds: %v", err)
	}
	started := time.Now()
	err := db.inBM25Pass(ctx, BM25StepBounds, sleep(10))
	took := time.Since(started)
	if !TryEndedAtBound(err) || took < 4500*time.Millisecond || took >= 5*time.Second {
		t.Errorf("a 10 s statement under BM25StepBounds ended after %s with %v; want its statement_timeout at 4.5 s, the transaction under 5 s", took, err)
	}
}
