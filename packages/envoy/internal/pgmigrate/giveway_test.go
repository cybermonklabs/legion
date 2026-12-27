package pgmigrate

import (
	"context"
	"encoding/binary"
	"errors"
	neturl "net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/testpg"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	testMaintenanceKey         int32 = 0x55504B50
	testMaintenancePrefix            = "dispatch-maintenance:"
	testMaintenanceApplication       = testMaintenancePrefix + "reindex"
)

type gaveWays struct {
	mu   sync.Mutex
	gave []GaveWay
}

func (g *gaveWays) record(w GaveWay) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.gave = append(g.gave, w)
}

func (g *gaveWays) all() []GaveWay {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.gave)
}

func (g *gaveWays) giveWay() *GiveWay {
	return &GiveWay{Namespace: testMaintenanceKey, Key: 0, ApplicationPrefix: testMaintenancePrefix, Gave: g.record}
}

type holder struct {
	conn         *pgx.Conn
	tx           pgx.Tx
	pid          uint32
	backendStart time.Time
	ended        <-chan error
}

func holdUp(t *testing.T, ctx context.Context, url, application string, key bool, lock string, sleep bool) holder {
	t.Helper()
	config, err := pgx.ParseConfig(url)
	if err != nil {
		t.Fatal(err)
	}
	config.RuntimeParams["application_name"] = application
	conn, err := pgx.ConnectConfig(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close(context.Background()) })
	if key {
		if _, err := conn.Exec(ctx, `select pg_advisory_lock($1, 0)`, testMaintenanceKey); err != nil {
			t.Fatalf("take the maintenance key: %v", err)
		}
	}
	h := holder{conn: conn}
	if err := conn.QueryRow(ctx, `select pid, backend_start from pg_stat_activity where pid = pg_backend_pid()`).Scan(&h.pid, &h.backendStart); err != nil {
		t.Fatal(err)
	}
	if h.tx, err = conn.Begin(ctx); err != nil {
		t.Fatal(err)
	}
	if lock != "" {
		if _, err := h.tx.Exec(ctx, lock); err != nil {
			t.Fatalf("%s: %v", lock, err)
		}
	}
	if !sleep {
		return h
	}
	sleeping, stop := context.WithCancel(context.Background())
	ended := make(chan error, 1)
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, err := h.tx.Exec(sleeping, `select pg_sleep(60)`)
		_ = h.tx.Rollback(context.Background())
		ended <- err
	}()
	t.Cleanup(func() {
		stop()
		testwait.Receive(t, "the holder's sleep to end, before its connection closes", done)
	})
	h.ended = ended
	observer := connect(t, ctx, url)
	testwait.Until(t, "the holder's sleep to run", func() (bool, bool) {
		running := holderRuns(t, ctx, observer, h.pid)
		if !running {
			select {
			case err := <-ended:
				t.Fatalf("the holder's sleep ended (%v) before it was seen running", err)
			default:
			}
		}
		return running, running
	})
	return h
}

func orphan(t *testing.T, ctx context.Context, url string, h holder) {
	t.Helper()
	hijacked, err := h.conn.PgConn().Hijack()
	if err != nil {
		t.Fatal(err)
	}
	query := "select pg_sleep(60)"
	message := []byte{'Q'}
	message = binary.BigEndian.AppendUint32(message, uint32(4+len(query)+1))
	message = append(append(message, query...), 0)
	if _, err := hijacked.Conn.Write(message); err != nil {
		t.Fatal(err)
	}
	if err := hijacked.Conn.Close(); err != nil {
		t.Fatal(err)
	}
	observer := connect(t, ctx, url)
	t.Cleanup(func() { _, _ = observer.Exec(context.Background(), `select pg_terminate_backend($1)`, h.pid) })
	testwait.Until(t, "the orphaned backend's sleep to run", func() (bool, bool) {
		running := holderRuns(t, ctx, observer, h.pid)
		return running, running
	})
}

func holderRuns(t *testing.T, ctx context.Context, observer *pgx.Conn, pid uint32) bool {
	t.Helper()
	var running bool
	if err := observer.QueryRow(ctx, `select exists(select 1 from pg_stat_activity
		where pid = $1 and state = 'active' and query = 'select pg_sleep(60)')`, pid).Scan(&running); err != nil {
		t.Fatal(err)
	}
	return running
}

func backendGone(t *testing.T, ctx context.Context, observer *pgx.Conn, pid uint32) bool {
	t.Helper()
	var gone bool
	if err := observer.QueryRow(ctx, `select not exists(select 1 from pg_stat_activity where pid = $1)`, pid).Scan(&gone); err != nil {
		t.Fatal(err)
	}
	return gone
}

func execIn(ctx context.Context, locking Locking, runner *pgx.Conn, migration Migration) error {
	tx, err := runner.Begin(ctx)
	if err != nil {
		return err
	}
	if err := locking.Exec(ctx, tx, migration, nil); err != nil {
		_ = tx.Rollback(context.Background())
		return err
	}
	return tx.Commit(ctx)
}

func requireCancelled(t *testing.T, h holder) {
	t.Helper()
	err := testwait.Receive(t, "the holder's sleep to end", h.ended)
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != queryCanceled {
		t.Fatalf("the holder's sleep ended with %v, want SQLSTATE %s, a cancel", err, queryCanceled)
	}
}

func requireGaveOnce(t *testing.T, gave []GaveWay, h holder, application, waiter, lock string) {
	t.Helper()
	if len(gave) != 1 {
		t.Fatalf("Gave was told of %+v, want the holder's backend %d once", gave, h.pid)
	}
	got := gave[0]
	if got.PID != h.pid || !got.BackendStart.Equal(h.backendStart) || got.Application != application || got.Waiter != waiter || got.Lock != lock {
		t.Fatalf("Gave was told of %+v, want pid %d, backend_start %v, application %q, waiter %q, lock %q",
			got, h.pid, h.backendStart, application, waiter, lock)
	}
}

func requireLeftAlone(t *testing.T, ctx context.Context, url string, err error, gave []GaveWay, h holder) {
	t.Helper()
	var timedOut *LockTimeoutError
	if !errors.As(err, &timedOut) {
		t.Fatalf("the statement answered %v, want a *LockTimeoutError behind the holder", err)
	}
	if timedOut.Wait == nil || !slices.ContainsFunc(timedOut.Wait.Holders, func(s Session) bool { return s.PID == h.pid }) {
		t.Fatalf("the timed-out wait is %+v, want one the holder's backend %d held up", timedOut.Wait, h.pid)
	}
	if len(gave) != 0 {
		t.Fatalf("Gave was told of %+v, want no backend", gave)
	}
	select {
	case err := <-h.ended:
		t.Fatalf("the holder's sleep ended (%v), want it left running", err)
	default:
	}
	if !holderRuns(t, ctx, connect(t, ctx, url), h.pid) {
		t.Fatalf("the holder's backend %d no longer runs its sleep, want it left running", h.pid)
	}
}

// TestAMigrationCancelsTheMaintenanceBackendThatHoldsItUp: a session named
// dispatch-maintenance:reindex holds the maintenance key and, in a transaction, SHARE UPDATE
// EXCLUSIVE on t while a statement runs, as a rebuild does. A migration that alters t, under a
// Locking with the GiveWay a server gives its runner, completes within 2 s, well inside its own
// 5 s lock_timeout, whose watch reads every 200 ms (80 ms for the first lock): the watch cancelled
// the holder, whose statement ends with SQLSTATE 57014, and told Gave of it once, with its pid,
// backend_start and name, the migration's name and the first lock's wait. The same holds where the
// holder's client has gone and its backend runs on alone, as a rebuild whose server stopped or was
// killed does: the cancel ends that backend. The controls are the three tests that follow, each
// leaving one part of the holder's test out.
func TestAMigrationCancelsTheMaintenanceBackendThatHoldsItUp(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		orphaned bool
	}{
		{"its server runs", false},
		{"its server has stopped", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			url := testpg.URL(t)
			runner := connect(t, ctx, url)
			if _, err := runner.Exec(ctx, `create table t (id int)`); err != nil {
				t.Fatal(err)
			}
			lock := "lock table t in share update exclusive mode"
			h := holdUp(t, ctx, url, testMaintenanceApplication, true, lock, !row.orphaned)
			if row.orphaned {
				orphan(t, ctx, url, h)
			}
			var gave gaveWays
			migration := Migration{Version: 1, Name: "0001_add_c.up.sql", SQL: "alter table t add column c int"}
			began := time.Now()
			err := execIn(ctx, Locking{Timeout: 5 * time.Second, GiveWay: gave.giveWay()}, runner, migration)
			took := time.Since(began)
			if err != nil {
				t.Fatalf("the migration behind the maintenance backend answered %v, want it applied", err)
			}
			if took > 2*time.Second {
				t.Errorf("the migration took %v behind the maintenance backend, want at most 2s", took)
			}
			if row.orphaned {
				observer := connect(t, ctx, url)
				testwait.Eventually(t, "the orphaned backend to end once cancelled", func() bool {
					return backendGone(t, ctx, observer, h.pid)
				})
			} else {
				requireCancelled(t, h)
			}
			requireGaveOnce(t, gave.all(), h, testMaintenanceApplication, migration.Name, "ShareUpdateExclusiveLock on t")
		})
	}
}

func heldUpMigration(t *testing.T, ctx context.Context, url string, locking Locking, application string, key bool) (holder, error) {
	t.Helper()
	return heldUpMigrationAs(t, ctx, url, url, locking, application, key)
}

func heldUpMigrationAs(t *testing.T, ctx context.Context, url, holderURL string, locking Locking, application string, key bool) (holder, error) {
	t.Helper()
	runner := connect(t, ctx, url)
	if _, err := runner.Exec(ctx, `create table t (id int); grant all on t to public`); err != nil {
		t.Fatal(err)
	}
	h := holdUp(t, ctx, holderURL, application, key, "lock table t in share update exclusive mode", true)
	locking.Timeout = time.Second
	return h, execIn(ctx, locking, runner, Migration{Version: 1, Name: "0001_add_c.up.sql", SQL: "alter table t add column c int"})
}

// TestAMigrationLeavesAHolderWithoutTheMaintenanceKey: the holder of
// TestAMigrationCancelsTheMaintenanceBackendThatHoldsItUp, named as a maintenance backend but
// without the key, is not signalled: the migration ends in a *LockTimeoutError behind it, Gave is
// told of nothing, and the holder runs on.
func TestAMigrationLeavesAHolderWithoutTheMaintenanceKey(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	url := testpg.URL(t)
	var gave gaveWays
	h, err := heldUpMigration(t, ctx, url, Locking{GiveWay: gave.giveWay()}, testMaintenanceApplication, false)
	requireLeftAlone(t, ctx, url, err, gave.all(), h)
}

// TestAMigrationLeavesAKeyHolderWithoutTheMaintenanceIdentity: a holder that takes the key under
// another name, as another program might, is not signalled: the migration ends in a
// *LockTimeoutError behind it, Gave is told of nothing, and the holder runs on.
func TestAMigrationLeavesAKeyHolderWithoutTheMaintenanceIdentity(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	url := testpg.URL(t)
	var gave gaveWays
	h, err := heldUpMigration(t, ctx, url, Locking{GiveWay: gave.giveWay()}, "another-program", true)
	requireLeftAlone(t, ctx, url, err, gave.all(), h)
}

// TestAMigrationLeavesAMaintenanceBackendOfAnotherLogin: a holder named as a maintenance backend
// that takes the key but signs in as another login, as another program on the same instance might,
// is not signalled, though the test's own login could signal it: the migration ends in a
// *LockTimeoutError behind it, Gave is told of nothing, and the holder runs on.
func TestAMigrationLeavesAMaintenanceBackendOfAnotherLogin(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	url := testpg.URL(t)
	parsed, err := neturl.Parse(url)
	if err != nil {
		t.Fatal("the test database's URL does not parse")
	}
	other := strings.TrimPrefix(parsed.Path, "/") + "_other"
	admin := connect(t, ctx, url)
	if _, err := admin.Exec(ctx, "create role "+other+" login password 'other'"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := admin.Exec(context.Background(), "drop owned by "+other+"; drop role "+other); err != nil {
			t.Errorf("drop the test's role: %v", err)
		}
	})
	parsed.User = neturl.UserPassword(other, "other")
	var gave gaveWays
	h, err := heldUpMigrationAs(t, ctx, url, parsed.String(), Locking{GiveWay: gave.giveWay()}, testMaintenanceApplication, true)
	requireLeftAlone(t, ctx, url, err, gave.all(), h)
}

// TestAZeroLockingCancelsNoMaintenanceBackend: a Locking with no GiveWay, as the broker's runner and
// every Locking but a Dispatch store's has, leaves the maintenance backend of
// TestAMigrationCancelsTheMaintenanceBackendThatHoldsItUp running: the migration ends in a
// *LockTimeoutError behind it.
func TestAZeroLockingCancelsNoMaintenanceBackend(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	url := testpg.URL(t)
	h, err := heldUpMigration(t, ctx, url, Locking{}, testMaintenanceApplication, true)
	requireLeftAlone(t, ctx, url, err, nil, h)
}

// TestAConcurrentBuildCancelsTheMaintenanceBackendItWaitsBehind: a concurrent index build on another
// table waits, as every concurrent build does, for each transaction whose snapshot is older than
// its own, the maintenance holder's among them, on that holder's virtual transaction ID. Under a
// Locking with the GiveWay and an IndexBuildTimeout of 5 s, whose watch reads every 200 ms, the
// build completes inside that bound and the index is valid: the watch cancelled the holder and told
// Gave of it once, with the build's name and its wait.
func TestAConcurrentBuildCancelsTheMaintenanceBackendItWaitsBehind(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	url := testpg.URL(t)
	conn := connect(t, ctx, url)
	if _, err := conn.Exec(ctx, `create table t (id int); create table other (kind text)`); err != nil {
		t.Fatal(err)
	}
	h := holdUp(t, ctx, url, testMaintenanceApplication, true, "lock table t in share update exclusive mode", true)
	var gave gaveWays
	locking := Locking{IndexBuildTimeout: 5 * time.Second, GiveWay: gave.giveWay()}
	build := IndexBuild{Name: "build other_kind", Schema: "public", Table: "other", Index: "other_kind", Definition: "(kind)"}
	began := time.Now()
	err := locking.ExecIndexBuildOutlivingCancel(ctx, conn, build, nil, nil)
	took := time.Since(began)
	if err != nil {
		t.Fatalf("the build behind the maintenance backend answered %v, want the index built", err)
	}
	if took >= locking.IndexBuildTimeout {
		t.Errorf("the build took %v behind the maintenance backend, want less than its %v lock_timeout", took, locking.IndexBuildTimeout)
	}
	if got := indexState(t, ctx, conn, "other_kind"); !got.Valid {
		t.Fatalf("other_kind is %+v, want it valid", got)
	}
	requireCancelled(t, h)
	requireGaveOnce(t, gave.all(), h, testMaintenanceApplication, build.Name, "ShareLock on virtualxid")
}

// TestAWatchTellsGaveOfEachMaintenanceBackendOnce: a maintenance backend that a cancel does not end,
// here one idle in its transaction, which Postgres does not interrupt, holds the migration up past
// its 1 s lock_timeout, through about 25 readings of the watch, each of which signals it; Gave is
// told of it once.
func TestAWatchTellsGaveOfEachMaintenanceBackendOnce(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	url := testpg.URL(t)
	runner := connect(t, ctx, url)
	if _, err := runner.Exec(ctx, `create table t (id int)`); err != nil {
		t.Fatal(err)
	}
	h := holdUp(t, ctx, url, testMaintenanceApplication, true, "lock table t in share update exclusive mode", false)
	var gave gaveWays
	migration := Migration{Version: 1, Name: "0001_add_c.up.sql", SQL: "alter table t add column c int"}
	err := execIn(ctx, Locking{Timeout: time.Second, GiveWay: gave.giveWay()}, runner, migration)
	var timedOut *LockTimeoutError
	if !errors.As(err, &timedOut) {
		t.Fatalf("the migration behind the idle holder answered %v, want a *LockTimeoutError", err)
	}
	requireGaveOnce(t, gave.all(), h, testMaintenanceApplication, migration.Name, "ShareUpdateExclusiveLock on t")
}
