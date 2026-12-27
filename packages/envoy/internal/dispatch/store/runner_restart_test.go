package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
)

const restartRequestEnv = "DISPATCH_RUNNER_RESTART_REQUEST"

const (
	restartLockTimeout  = time.Second
	restartRetryBudget  = 10 * time.Second
	restartAttemptCount = 3
)

const restartThings = "create table things (id integer primary key, kind text not null); insert into things values (1, 'kept');"

type restartRequest struct {
	DatabaseURL string
	Directory   string
	HolderPID   int32
	Result      string
}

type restartWait struct {
	PID      int32
	LockType string
	Mode     string
}

type restartResult struct {
	PID              int
	Waits            []restartWait
	SQLState         string
	Migration        string
	NonTransactional bool
	Drop             bool
	FirstLock        bool
	RunDeadline      bool
	Timeout          time.Duration
}

type restartVersion struct {
	Version         int
	Name            string
	Checksum        string
	AppliedChecksum string
}

type restartCatalog struct {
	Tables string
	Rows   string
	Index  string
}

func TestRunnerRestartsAfterTerminalLockRefusal(t *testing.T) {
	t.Parallel()
	if path := os.Getenv(restartRequestEnv); path != "" {
		restartChild(t, path)
		return
	}
	admin := os.Getenv("DISPATCH_TEST_DATABASE_URL")
	if admin == "" {
		t.Fatal("DISPATCH_TEST_DATABASE_URL must name a test PostgreSQL server")
	}
	for _, row := range []struct {
		name             string
		base             string
		hold             string
		target           string
		nonTransactional bool
		drop             bool
		wait             restartWait
		refused          restartCatalog
		finished         restartCatalog
	}{
		{
			name:     "transactional",
			base:     restartThings,
			hold:     "insert into things values (2, 'held')",
			target:   "create table things_partial (id integer); alter table things add column note text default 'new';",
			wait:     restartWait{LockType: "relation", Mode: "AccessExclusiveLock"},
			refused:  restartCatalog{Tables: "schema_migrations,things", Rows: "(1,kept)"},
			finished: restartCatalog{Tables: "schema_migrations,things,things_partial", Rows: "(1,kept,new)"},
		},
		{
			name:             "concurrent_create",
			base:             restartThings,
			hold:             "insert into things values (2, 'held')",
			target:           "-- pgmigrate:non-transactional\ncreate index concurrently if not exists things_idx on things (kind);",
			nonTransactional: true,
			wait:             restartWait{LockType: "virtualxid", Mode: "ShareLock"},
			refused: restartCatalog{
				Tables: "schema_migrations,things", Rows: "(1,kept)",
				Index: "CREATE INDEX things_idx ON public.things USING btree (kind) valid=false ready=false live=true",
			},
			finished: restartCatalog{
				Tables: "schema_migrations,things", Rows: "(1,kept)",
				Index: "CREATE INDEX things_idx ON public.things USING btree (kind) valid=true ready=true live=true",
			},
		},
		{
			name:             "concurrent_drop",
			base:             restartThings + " create index things_idx on things (kind);",
			hold:             "select count(*) from things",
			target:           "-- pgmigrate:non-transactional\ndrop index concurrently if exists things_idx;",
			nonTransactional: true,
			drop:             true,
			wait:             restartWait{LockType: "virtualxid", Mode: "ShareLock"},
			refused: restartCatalog{
				Tables: "schema_migrations,things", Rows: "(1,kept)",
				Index: "CREATE INDEX things_idx ON public.things USING btree (kind) valid=false ready=true live=true",
			},
			finished: restartCatalog{Tables: "schema_migrations,things", Rows: "(1,kept)"},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			databaseURL := testdb.DatabaseOn(t, admin, "", "dispatch_runner_restart")
			directory := t.TempDir()
			set := os.DirFS(directory)
			if err := os.Mkdir(filepath.Join(directory, "migrations"), 0o700); err != nil {
				t.Fatal(err)
			}
			restartWriteMigration(t, directory, "0001_things.up.sql", row.base)
			setup := restartOpen(t, ctx, databaseURL)
			if err := setup.MigrateSet(ctx, set); err != nil {
				t.Fatalf("apply the starting migration: %v", err)
			}
			restartWriteMigration(t, directory, "0002_target.up.sql", row.target)
			migrations, err := pgmigrate.LoadBuilt(set, "migrations")
			if err != nil {
				t.Fatalf("load the migration identities: %v", err)
			}
			if len(migrations) != 2 {
				t.Fatalf("loaded %d migration identities, want the starting migration and target", len(migrations))
			}
			base, target := migrations[:1], migrations[1]

			holder := restartConnect(t, ctx, databaseURL)
			held, err := holder.Begin(ctx)
			if err != nil {
				t.Fatalf("begin the holder's transaction: %v", err)
			}
			if _, err := held.Exec(ctx, row.hold); err != nil {
				t.Fatalf("hold a lock on things: %v", err)
			}

			refused := restartRun(t, "refused", restartRequest{DatabaseURL: databaseURL, Directory: directory, HolderPID: int32(holder.PgConn().PID())})
			if refused.PID <= 0 || len(refused.Waits) != restartAttemptCount {
				t.Fatalf("the refused runner reported %+v, want one process and three real lock waits", refused)
			}
			for attempt, wait := range refused.Waits {
				if wait.PID <= 0 {
					t.Fatalf("attempt %d reported no applying backend PID", attempt+1)
				}
				t.Logf("attempt %d observed applying backend %d waiting behind holder %d", attempt+1, wait.PID, holder.PgConn().PID())
				refused.Waits[attempt].PID = 0
			}
			want := restartResult{
				PID: refused.PID, Waits: slices.Repeat([]restartWait{row.wait}, restartAttemptCount),
				SQLState: "55P03", Migration: target.Name, NonTransactional: row.nonTransactional, Drop: row.drop, Timeout: restartLockTimeout,
			}
			if !reflect.DeepEqual(refused, want) {
				t.Fatalf("the refused runner reported %+v, want %+v", refused, want)
			}
			observer := restartConnect(t, ctx, databaseURL)
			restartAssertState(t, ctx, observer, "after the refusal, while the holder still holds its lock", row.refused, base)

			if err := held.Rollback(ctx); err != nil {
				t.Fatalf("release the holder's lock: %v", err)
			}
			fresh := restartRun(t, "fresh", restartRequest{DatabaseURL: databaseURL, Directory: directory})
			if parent := os.Getpid(); fresh.PID <= 0 || refused.PID == parent || fresh.PID == parent || fresh.PID == refused.PID {
				t.Errorf("the parent ran as process %d, the refused runner as %d and the fresh one as %d, want three processes", parent, refused.PID, fresh.PID)
			}
			restartAssertState(t, ctx, observer, "after the fresh runner process", row.finished, migrations)
		})
	}
}

func restartRun(t *testing.T, phase string, request restartRequest) restartResult {
	t.Helper()
	path := filepath.Join(request.Directory, phase+"-request.json")
	request.Result = filepath.Join(request.Directory, phase+"-result.json")
	restartWriteJSON(t, path, request)
	executable, err := os.Executable()
	if err != nil {
		t.Fatalf("find this test binary: %v", err)
	}
	root, _, _ := strings.Cut(t.Name(), "/")
	guard := testwait.Remaining(t, testwait.Margin())
	t.Logf("starting the %s runner process: %q -test.run=%q -test.v -test.timeout=%s", phase, executable, "^"+root+"$", guard)
	stdout, stderr, err := testwait.RunChild(t, executable, guard, "^"+root+"$",
		"TEST_TOTAL_SHARDS=", restartRequestEnv+"="+path)
	stdout = strings.ReplaceAll(stdout, request.DatabaseURL, "<test database URL>")
	stderr = strings.ReplaceAll(stderr, request.DatabaseURL, "<test database URL>")
	t.Logf("the %s runner process ended with %v: stdout %q, stderr %q", phase, err, stdout, stderr)
	if err != nil {
		t.Fatalf("the %s runner process failed: %v", phase, err)
	}
	var result restartResult
	restartReadJSON(t, request.Result, &result)
	return result
}

func restartChild(t *testing.T, path string) {
	t.Helper()
	var request restartRequest
	restartReadJSON(t, path, &request)
	ctx, cancel := context.WithCancel(testwait.Context(t))
	defer cancel()
	runner := restartOpen(t, ctx, request.DatabaseURL)
	result := restartResult{PID: os.Getpid()}
	if request.HolderPID != 0 {
		restartRefuse(t, ctx, runner, request, &result)
	} else if err := runner.MigrateSet(ctx, os.DirFS(request.Directory)); err != nil {
		t.Fatalf("migrate in a fresh process: %v", err)
	}
	testwait.Returns(t, "the runner's store to close", runner.Pool.Close)
	restartWriteJSON(t, request.Result, result)
}

func restartRefuse(t *testing.T, ctx context.Context, runner *Store, request restartRequest, result *restartResult) {
	t.Helper()
	fake := clocktest.New(time.Unix(0, 0).UTC())
	runner.locking.Clock = fake
	runner.locking.Timeout = restartLockTimeout
	runner.locking.IndexBuildTimeout = restartLockTimeout
	runner.locking.RetryBudget = restartRetryBudget
	observer := restartConnect(t, ctx, request.DatabaseURL)
	running, stop := context.WithCancel(ctx)
	returned := make(chan error, 1)
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		returned <- runner.MigrateSet(running, os.DirFS(request.Directory))
	}()
	t.Cleanup(func() {
		stop()
		testwait.ReceiveInCleanup(t, "the refused migration invocation to return", finished)
	})
	for attempt := 1; attempt <= restartAttemptCount; attempt++ {
		result.Waits = append(result.Waits, testwait.UntilBeforeAnswer(t,
			fmt.Sprintf("the runner's attempt %d to wait behind backend %d", attempt, request.HolderPID), "MigrateSet", returned,
			func() (restartWait, bool) { return restartRunnerWait(t, ctx, observer, request.HolderPID) }))
		if attempt == restartAttemptCount {
			break
		}
		pause := pgmigrate.LockTimeoutRetryPause << (attempt - 1)
		due := fake.Now().Add(pause)
		testwait.UntilBeforeAnswer(t, fmt.Sprintf("the runner's pause after attempt %d", attempt), "MigrateSet", returned,
			func() ([]time.Time, bool) {
				armed := fake.Armed()
				return armed, slices.ContainsFunc(armed, due.Equal)
			})
		fake.Advance(pause)
	}
	err := testwait.Receive(t, "MigrateSet to give up after its last attempt", returned)
	var timedOut *pgmigrate.LockTimeoutError
	var refusal *pgconn.PgError
	if !errors.As(err, &timedOut) || !errors.As(err, &refusal) {
		t.Fatalf("MigrateSet = %v, want a *pgmigrate.LockTimeoutError that wraps the server's error", err)
	}
	result.SQLState = refusal.Code
	result.Migration = timedOut.Migration
	result.NonTransactional = timedOut.NonTransactional
	result.Drop = timedOut.Drop
	result.FirstLock = timedOut.FirstLock
	result.RunDeadline = timedOut.RunDeadline
	result.Timeout = timedOut.Timeout
}

func restartRunnerWait(t *testing.T, ctx context.Context, observer *pgx.Conn, holder int32) (restartWait, bool) {
	t.Helper()
	var wait restartWait
	err := observer.QueryRow(ctx, `select w.pid, w.locktype, w.mode
		from pg_locks k join pg_locks w on w.pid = k.pid and not w.granted
		where k.locktype = 'advisory' and k.granted
			and k.database = (select oid from pg_database where datname = current_database())
			and k.classid = ($1::bigint >> 32)::oid and k.objid = ($1::bigint & 4294967295)::oid and k.objsubid = 1
			and $2::integer = any(pg_blocking_pids(w.pid))`, migrationLockKey, holder).Scan(&wait.PID, &wait.LockType, &wait.Mode)
	if errors.Is(err, pgx.ErrNoRows) {
		return wait, false
	}
	if err != nil {
		t.Fatalf("read the lock the runner's backend waits for: %v", err)
	}
	return wait, true
}

func restartAssertState(t *testing.T, ctx context.Context, observer *pgx.Conn, when string, want restartCatalog, recorded []pgmigrate.Migration) {
	t.Helper()
	var got restartCatalog
	if err := observer.QueryRow(ctx, `select
		(select string_agg(relname, ',' order by relname) from pg_class
			where relnamespace = 'public'::regnamespace and relkind = 'r'),
		(select string_agg(t::text, ';' order by id) from public.things t),
		coalesce((select format('%s valid=%s ready=%s live=%s', pg_get_indexdef(indexrelid),
				indisvalid::text, indisready::text, indislive::text)
			from pg_index where indexrelid = to_regclass('public.things_idx')), '')`).Scan(&got.Tables, &got.Rows, &got.Index); err != nil {
		t.Fatalf("read the catalog %s: %v", when, err)
	}
	if got != want {
		t.Errorf("%s the catalog is %+v, want %+v", when, got, want)
	}
	rows, err := observer.Query(ctx, "select version, name, checksum, applied_checksum from public.schema_migrations order by version")
	if err != nil {
		t.Fatalf("read the recorded versions %s: %v", when, err)
	}
	versions, err := pgx.CollectRows(rows, pgx.RowToStructByPos[restartVersion])
	if err != nil {
		t.Fatalf("read the recorded versions %s: %v", when, err)
	}
	wantVersions := make([]restartVersion, len(recorded))
	for i, migration := range recorded {
		wantVersions[i] = restartVersion{Version: migration.Version, Name: migration.Name, Checksum: migration.Checksum, AppliedChecksum: migration.AppliedChecksum()}
	}
	if !slices.Equal(versions, wantVersions) {
		t.Errorf("%s schema_migrations records %+v, want exactly %+v", when, versions, wantVersions)
	}
}

func restartOpen(t *testing.T, ctx context.Context, databaseURL string) *Store {
	t.Helper()
	runner, err := Open(ctx, databaseURL, WithPoolBudget(MinBudget()))
	if err != nil {
		t.Fatalf("open the runner's store: %v", err)
	}
	runner.SetLockingDeadlineForTest(pgmigrate.DeadlineForTest(testwait.GiveUpAt(t)))
	t.Cleanup(func() { testwait.Returns(t, "the runner's store to close", runner.Pool.Close) })
	return runner
}

func restartConnect(t *testing.T, ctx context.Context, databaseURL string) *pgx.Conn {
	t.Helper()
	conn, err := pgx.Connect(ctx, databaseURL)
	if err != nil {
		t.Fatalf("connect to the test database: %v", err)
	}
	t.Cleanup(func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := conn.Close(cleanup); err != nil {
			t.Errorf("close the test connection: %v", err)
		}
	})
	return conn
}

func restartWriteMigration(t *testing.T, directory, name, sql string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(directory, "migrations", name), []byte(sql), 0o600); err != nil {
		t.Fatal(err)
	}
}

func restartWriteJSON(t *testing.T, path string, value any) {
	t.Helper()
	encoded, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, encoded, 0o600); err != nil {
		t.Fatal(err)
	}
}

func restartReadJSON(t *testing.T, path string, value any) {
	t.Helper()
	encoded, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(encoded, value); err != nil {
		t.Fatalf("decode %s: %v", filepath.Base(path), err)
	}
}
