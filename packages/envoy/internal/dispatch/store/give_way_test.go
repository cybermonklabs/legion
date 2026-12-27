package store

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testwait"
)

// giveWayKey is UPKP, the maintenance key indexupkeep.KeyNamespace names, which this package's
// tests cannot import: indexupkeep imports store.
const giveWayKey int32 = 0x55504B50

// gaveWays records each backend a lock watch of a store opened with WithGiveWay told Gave of. Gave
// runs on the watch's goroutine, so the record takes a lock.
type gaveWays struct {
	mu   sync.Mutex
	gave []pgmigrate.GaveWay
}

func (g *gaveWays) record(w pgmigrate.GaveWay) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.gave = append(g.gave, w)
}

func (g *gaveWays) all() []pgmigrate.GaveWay {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.gave)
}

// giveWayRow is one row of a give-way test: a store opened with WithGiveWay, which gives way, or
// one opened without it, the control, which waits.
type giveWayRow struct {
	name   string
	giving bool
}

var giveWayRows = []giveWayRow{{"opened with WithGiveWay", true}, {"opened without it", false}}

// openGiveWayStore opens a second store on base's database, as a server opens its own: with
// WithGiveWay, telling gave, where gave is not nil. Both rows of a test wait under the same short
// bounds, so the give-way alone tells them apart: each lock wait 1 s, a migration run's retry
// budget 2 s, so one timed-out attempt spends it.
func openGiveWayStore(t *testing.T, base *Store, gave *gaveWays) *Store {
	t.Helper()
	var options []OpenOption
	if gave != nil {
		options = append(options, WithGiveWay(pgmigrate.GiveWay{Namespace: giveWayKey, Key: 0, ApplicationPrefix: MaintenanceApplicationPrefix, Gave: gave.record}))
	}
	s, err := Open(context.Background(), base.Pool.Config().ConnString(), options...)
	if err != nil {
		t.Fatalf("open the store: %v", err)
	}
	t.Cleanup(func() {
		testwait.Returns(t, "every connection of the give-way store's pool to come back, so the pool closes", s.Pool.Close)
	})
	s.locking.Timeout, s.locking.IndexBuildTimeout, s.locking.RetryBudget = time.Second, time.Second, 2*time.Second
	return withTestDeadline(t, s)
}

// maintenanceHolder is a session of the test's own that holds a statement up as a rebuild does.
type maintenanceHolder struct {
	pid          uint32
	backendStart time.Time
	// ended answers the error the holder's sleep ended with, once its transaction has rolled back.
	ended <-chan error
}

// holdUpAsMaintenance opens a session of the test's own on s's database named
// MaintenanceReindexApplication, which takes the maintenance key, opens a transaction, runs lock in
// it where lock is not empty, and runs pg_sleep(60), so it holds those locks and an open snapshot
// while a statement runs, as a rebuild does. It returns once that statement runs, which ends when
// the test does.
func holdUpAsMaintenance(t *testing.T, ctx context.Context, s *Store, lock string) maintenanceHolder {
	t.Helper()
	config := s.Pool.Config().ConnConfig.Copy()
	config.RuntimeParams["application_name"] = MaintenanceReindexApplication
	conn, err := pgx.ConnectConfig(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close(context.Background()) })
	if _, err := conn.Exec(ctx, `select pg_advisory_lock($1, 0)`, giveWayKey); err != nil {
		t.Fatalf("take the maintenance key: %v", err)
	}
	var h maintenanceHolder
	if err := conn.QueryRow(ctx, `select pid, backend_start from pg_stat_activity where pid = pg_backend_pid()`).Scan(&h.pid, &h.backendStart); err != nil {
		t.Fatal(err)
	}
	tx, err := conn.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if lock != "" {
		if _, err := tx.Exec(ctx, lock); err != nil {
			t.Fatalf("%s: %v", lock, err)
		}
	}
	sleeping, stop := context.WithCancel(context.Background())
	ended := make(chan error, 1)
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, err := tx.Exec(sleeping, `select pg_sleep(60)`)
		_ = tx.Rollback(context.Background())
		ended <- err
	}()
	// A pgx.Conn serves one goroutine at a time, so the sleep's goroutine is done with conn before
	// conn's Close, the cleanup registered above, which runs after this one.
	t.Cleanup(func() {
		stop()
		testwait.Receive(t, "the maintenance holder's sleep to end, before its connection closes", done)
	})
	h.ended = ended
	testwait.Until(t, "the maintenance holder's sleep to run", func() (bool, bool) {
		running := holderSleeps(t, ctx, s, h.pid)
		if !running {
			select {
			case err := <-ended:
				t.Fatalf("the maintenance holder's sleep ended (%v) before it was seen running", err)
			default:
			}
		}
		return running, running
	})
	return h
}

// holderSleeps reads whether backend pid runs the maintenance holder's sleep.
func holderSleeps(t *testing.T, ctx context.Context, s *Store, pid uint32) bool {
	t.Helper()
	var running bool
	if err := s.Pool.QueryRow(ctx, `select exists(select 1 from pg_stat_activity
		where pid = $1 and state = 'active' and query = 'select pg_sleep(60)')`, pid).Scan(&running); err != nil {
		t.Fatal(err)
	}
	return running
}

// requireGaveWay holds the row's end to its kind. A store with the give-way answered err nil, and
// its watch cancelled the holder, whose sleep ended with SQLSTATE 57014, and told Gave of it once,
// as held up waiter's wait for lock. A store without it answered a *pgmigrate.LockTimeoutError
// whose wait the holder held up, and the holder sleeps on.
func requireGaveWay(t *testing.T, ctx context.Context, s *Store, row giveWayRow, err error, gave *gaveWays, h maintenanceHolder, waiter, lock string) {
	t.Helper()
	if !row.giving {
		var timedOut *pgmigrate.LockTimeoutError
		if !errors.As(err, &timedOut) {
			t.Fatalf("the store without the give-way answered %v, want a *pgmigrate.LockTimeoutError behind the holder", err)
		}
		if timedOut.Wait == nil || !slices.ContainsFunc(timedOut.Wait.Holders, func(s pgmigrate.Session) bool { return s.PID == h.pid }) {
			t.Fatalf("the timed-out wait is %+v, want one the holder's backend %d held up", timedOut.Wait, h.pid)
		}
		if !holderSleeps(t, ctx, s, h.pid) {
			t.Fatalf("the holder's backend %d no longer sleeps, want it left running", h.pid)
		}
		return
	}
	if err != nil {
		t.Fatalf("the store with the give-way answered %v behind the maintenance holder, want it done", err)
	}
	ended := testwait.Receive(t, "the maintenance holder's sleep to end", h.ended)
	var pgErr *pgconn.PgError
	if !errors.As(ended, &pgErr) || pgErr.Code != "57014" {
		t.Fatalf("the maintenance holder's sleep ended with %v, want SQLSTATE 57014, a cancel", ended)
	}
	got := gave.all()
	if len(got) != 1 {
		t.Fatalf("Gave was told of %+v, want the holder's backend %d once", got, h.pid)
	}
	w := got[0]
	if w.PID != h.pid || !w.BackendStart.Equal(h.backendStart) || w.Application != MaintenanceReindexApplication || w.Waiter != waiter || w.Lock != lock {
		t.Fatalf("Gave was told of %+v, want pid %d, backend_start %v, application %q, waiter %q, lock %q",
			w, h.pid, h.backendStart, MaintenanceReindexApplication, waiter, lock)
	}
}

// gaveWaysOf answers a record for a row with the give-way, nil for the control.
func gaveWaysOf(row giveWayRow) *gaveWays {
	if row.giving {
		return &gaveWays{}
	}
	return nil
}

// TestTheMigrationRunnerGivesWay: a maintenance holder takes SHARE UPDATE EXCLUSIVE on a table, and
// Migrate runs a migration that alters it. On a store opened with WithGiveWay the run applies it,
// inside the 1 s lock_timeout of its first lock: the watch cancelled the holder and told Gave of it,
// the migration's file as the waiter. On a store opened without it, the control, the run gives up
// with a *pgmigrate.LockTimeoutError behind the holder, which sleeps on.
func TestTheMigrationRunnerGivesWay(t *testing.T) {
	t.Parallel()
	for _, row := range giveWayRows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			gave := gaveWaysOf(row)
			s := openGiveWayStore(t, openEmptyTestStore(t), gave)
			first := fstest.MapFS{"migrations/0001_gw_things.up.sql": {Data: []byte("create table gw_things (id int)")}}
			if err := s.migrate(ctx, first); err != nil {
				t.Fatal(err)
			}
			h := holdUpAsMaintenance(t, ctx, s, "lock table gw_things in share update exclusive mode")
			second := fstest.MapFS{
				"migrations/0001_gw_things.up.sql":   first["migrations/0001_gw_things.up.sql"],
				"migrations/0002_gw_things_c.up.sql": {Data: []byte("alter table gw_things add column c int")},
			}
			err := s.migrate(ctx, second)
			requireGaveWay(t, ctx, s, row, err, gave, h, "0002_gw_things_c.up.sql", "ShareUpdateExclusiveLock on gw_things")
		})
	}
}

// TestTheSearchIndexBuildGivesWayToAMaintenanceBackend: a maintenance holder holds an open
// snapshot, as a rebuild of a partial HNSW index does, which every concurrent build of the database
// waits for, and BuildSearchIndexes runs over a database whose search indexes are dropped. On a
// store opened with WithGiveWay it builds every one, its first build's wait for that snapshot
// inside its 1 s lock_timeout: the watch cancelled the holder and told Gave of it. On a store
// opened without it, the control, the build gives up with a *pgmigrate.LockTimeoutError behind the
// holder, which sleeps on.
func TestTheSearchIndexBuildGivesWayToAMaintenanceBackend(t *testing.T) {
	t.Parallel()
	for _, row := range giveWayRows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			gave := gaveWaysOf(row)
			s := openGiveWayStore(t, withoutSearchIndexes(t), gave)
			h := holdUpAsMaintenance(t, ctx, s, "")
			built, err := s.BuildSearchIndexes(ctx)
			requireGaveWay(t, ctx, s, row, err, gave, h, "search index "+searchIndexes[0].Name, "ShareLock on virtualxid")
			if row.giving && !slices.Equal(built, searchIndexBuildResults()) {
				t.Fatalf("the build returned %+v, want every search index built: %+v", built, searchIndexBuildResults())
			}
		})
	}
}

// TestAMeaningVectorGraphBuildGivesWay: a session named as a maintenance rebuild holds an open
// snapshot, and BuildMeaningVectorIndexes builds a project's partition's graphs, one at a time,
// each lock wait bounded at 2 s. A pass starts no build while the maintenance key is held, so the
// session takes the key only once the first build waits for its snapshot, as a rebuild that started
// after that build was sent would hold it. On a store opened with WithGiveWay that build's watch
// cancels the session and tells Gave of it, and the build turns valid; the pass then starts no
// other build, since the session's key stays held. On a store opened without it, the control, the
// build gives up with a *pgmigrate.LockTimeoutError behind the session, which sleeps on.
func TestAMeaningVectorGraphBuildGivesWay(t *testing.T) {
	t.Parallel()
	for _, row := range giveWayRows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			gave := gaveWaysOf(row)
			s := openGiveWayStore(t, openLabelTestStore(t), gave)
			if err := s.EnsureMeaningVectorPartitions(ctx); err != nil {
				t.Fatal(err)
			}
			h, takeKey := holdSnapshotAsMaintenance(t, ctx, s)
			type answer struct {
				built []string
				err   error
			}
			done := make(chan answer, 1)
			go func() {
				built, err := s.BuildMeaningVectorIndexes(ctx, GraphBuildBudget{lockTimeout: 2 * time.Second})
				done <- answer{built, err}
			}()
			first := testwait.Until(t, "the first graph build to wait for the session's snapshot", func() (string, bool) {
				var index string
				err := s.Pool.QueryRow(ctx, `select c.relname from pg_stat_progress_create_index p join pg_class c on c.oid = p.index_relid
					where p.datname = current_database() and $1 = any(pg_blocking_pids(p.pid))`, h.pid).Scan(&index)
				if err != nil && !errors.Is(err, pgx.ErrNoRows) {
					t.Fatal(err)
				}
				return index, index != ""
			})
			takeKey()
			got := testwait.Receive(t, "the graph pass", done)
			requireGaveWay(t, ctx, s, row, got.err, gave, h, "meaning graph "+first, "ShareLock on virtualxid")
			if row.giving && !slices.Equal(got.built, []string{first}) {
				t.Fatalf("the pass built %q, want %s alone while the session holds the maintenance key", got.built, first)
			}
		})
	}
}

// holdSnapshotAsMaintenance opens a session of the test's own on s's database named
// MaintenanceReindexApplication, which opens a REPEATABLE READ transaction and reads in it, so it
// holds a snapshot and no key. It answers the session, as holdUpAsMaintenance does, and the
// function that has it take the maintenance key and run pg_sleep(60) in the same transaction, and
// returns once that runs, which ends when the test does.
func holdSnapshotAsMaintenance(t *testing.T, ctx context.Context, s *Store) (maintenanceHolder, func()) {
	t.Helper()
	config := s.Pool.Config().ConnConfig.Copy()
	config.RuntimeParams["application_name"] = MaintenanceReindexApplication
	conn, err := pgx.ConnectConfig(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close(context.Background()) })
	var h maintenanceHolder
	if err := conn.QueryRow(ctx, `select pid, backend_start from pg_stat_activity where pid = pg_backend_pid()`).Scan(&h.pid, &h.backendStart); err != nil {
		t.Fatal(err)
	}
	tx, err := conn.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `select 1`); err != nil {
		t.Fatal(err)
	}
	ended := make(chan error, 1)
	h.ended = ended
	return h, func() {
		t.Helper()
		if _, err := tx.Exec(ctx, `select pg_advisory_lock($1, 0)`, giveWayKey); err != nil {
			t.Fatalf("take the maintenance key: %v", err)
		}
		sleeping, stop := context.WithCancel(context.Background())
		done := make(chan struct{})
		go func() {
			defer close(done)
			_, err := tx.Exec(sleeping, `select pg_sleep(60)`)
			_ = tx.Rollback(context.Background())
			ended <- err
		}()
		t.Cleanup(func() {
			stop()
			testwait.Receive(t, "the maintenance holder's sleep to end, before its connection closes", done)
		})
		testwait.Until(t, "the maintenance holder's sleep to run", func() (bool, bool) {
			running := holderSleeps(t, ctx, s, h.pid)
			return running, running
		})
	}
}

// TestAnIndexDropGivesWayToAMaintenanceBackend: a maintenance holder takes SHARE UPDATE EXCLUSIVE on
// a table, and the drop of one of its indexes runs as a retired index's drop does, through
// IndexBuildLocking's ExecIndexDrop. On a store opened with WithGiveWay the index is dropped, the
// drop's wait for the table inside its 1 s lock_timeout: the watch cancelled the holder and told
// Gave of it. On a store opened without it, the control, the drop gives up with a
// *pgmigrate.LockTimeoutError behind the holder, which sleeps on, and the index stands.
func TestAnIndexDropGivesWayToAMaintenanceBackend(t *testing.T) {
	t.Parallel()
	for _, row := range giveWayRows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			gave := gaveWaysOf(row)
			s := openGiveWayStore(t, openTestStore(t), gave)
			if _, err := s.Pool.Exec(ctx, `create table gw_retired (id int); create index gw_retired_id on gw_retired (id)`); err != nil {
				t.Fatal(err)
			}
			h := holdUpAsMaintenance(t, ctx, s, "lock table gw_retired in share update exclusive mode")
			drop := pgmigrate.IndexDrop{Name: "retire gw_retired_id", Schema: "public", Index: "gw_retired_id"}
			err := s.IndexBuildLocking().ExecIndexDrop(ctx, connectForTest(t, ctx, s), drop, nil)
			requireGaveWay(t, ctx, s, row, err, gave, h, drop.Name, "ShareUpdateExclusiveLock on gw_retired")
			var stands bool
			if err := s.Pool.QueryRow(ctx, `select to_regclass('public.gw_retired_id') is not null`).Scan(&stands); err != nil {
				t.Fatal(err)
			}
			if stands == row.giving {
				t.Fatalf("after the drop gw_retired_id stands: %t, want %t", stands, !row.giving)
			}
		})
	}
}

// TestAServerIndexBuildCarriesTheMaintenanceIdentity: while a search index build runs, its backend's
// application_name is dispatch-maintenance:index-build, so a repair gate leaves it out
// (MaintenanceBackend). Its connection never goes back to the pool: once the build has ended, every
// connection the pool of two can give, the one that ran the build's reads among them, carries the
// pool's own name, read before the build. A connection that went back would carry the build's.
func TestAServerIndexBuildCarriesTheMaintenanceIdentity(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	s := openTestStoreWithPool(t, poolOf(2))
	var own string
	if err := s.Pool.QueryRow(ctx, `select current_setting('application_name')`).Scan(&own); err != nil {
		t.Fatal(err)
	}
	if own == MaintenanceIndexBuildApplication {
		t.Fatalf("the pool's own name is %q, the build's, so the test cannot tell the two apart", own)
	}
	slow := slowSearchIndex(t, s, false)
	type answer struct {
		built []SearchIndexBuildResult
		err   error
	}
	answered := make(chan answer, 1)
	go func() {
		built, err := s.buildSearchIndexes(ctx, []SearchIndex{slow})
		answered <- answer{built, err}
	}()
	pid := awaitIndexBuildPhase(t, s, slow.Name, "building index")
	var name string
	var maintenance bool
	if err := connectForTest(t, ctx, s).QueryRow(ctx, `select a.application_name, `+MaintenanceBackend+`
		from pg_stat_activity a where a.pid = $1`, pid).Scan(&name, &maintenance); err != nil {
		t.Fatal(err)
	}
	if name != MaintenanceIndexBuildApplication || !maintenance {
		t.Errorf("the building backend %d is named %q (a maintenance backend: %t), want %q", pid, name, maintenance, MaintenanceIndexBuildApplication)
	}
	got := testwait.Receive(t, "the build's answer", answered)
	if got.err != nil || !slices.Equal(got.built, []SearchIndexBuildResult{{Name: slow.Name, Outcome: SearchIndexBuilt}}) {
		t.Fatalf("the build returned %+v, %v, want %s built", got.built, got.err, slow.Name)
	}
	var held []*pgxpool.Conn
	t.Cleanup(func() {
		for _, conn := range held {
			conn.Release()
		}
	})
	for range 2 {
		conn, err := s.Pool.Acquire(ctx)
		if err != nil {
			t.Fatal(err)
		}
		held = append(held, conn)
		var after string
		if err := conn.QueryRow(ctx, `select current_setting('application_name')`).Scan(&after); err != nil {
			t.Fatal(err)
		}
		if after != own {
			t.Errorf("after the build a connection of the pool is named %q, want the pool's own %q", after, own)
		}
	}
}
