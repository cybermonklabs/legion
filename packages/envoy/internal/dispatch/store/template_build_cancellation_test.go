package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/multitracer"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/lockwaittest"
)

const (
	callerControlChild  = "DISPATCH_TEMPLATE_CALLER_CONTROL"
	callerControlDBFile = "DISPATCH_TEMPLATE_CALLER_CONTROL_DB_FILE"
	callerControlGate   = int64(11750001)
)

type callerHoldKind int

const (
	callerHoldAdvisory callerHoldKind = iota
	callerHoldOldSnapshot
	callerHoldSearchWrite
)

type callerControlSpec struct {
	name                        string
	head                        bool
	useBaseline                 bool
	version                     int
	hold                        callerHoldKind
	absent                      []string
	requireCommittedAll         bool
	allowChecksumV1AfterRelease bool
	logOutlivedIndex            bool
	buildSet                    func(t *testing.T) []pgmigrate.Migration
	matchBlocked                func(rig *callerControlRig, sql string) (blockedVersion int, matched bool)
}

var (
	headMigrationControl = callerControlSpec{
		name:        "head_migration",
		head:        true,
		useBaseline: false,
		version:     latestVersion,
		hold:        callerHoldOldSnapshot,
		absent:      []string{"search_items_kind_written_at"},
		buildSet:    callerHeadSetWithAnIndexBuild,
		matchBlocked: func(rig *callerControlRig, sql string) (int, bool) {
			trimmed := strings.TrimSpace(sql)
			for _, migration := range rig.set {
				if migration.NonTransactional && trimmed != "" && strings.HasPrefix(strings.TrimSpace(migration.SQL), trimmed) {
					return migration.Version, true
				}
			}
			return 0, false
		},
	}
	headSearchControl = callerControlSpec{
		name:                "head_search",
		head:                true,
		useBaseline:         false,
		version:             latestVersion,
		hold:                callerHoldSearchWrite,
		requireCommittedAll: true,
		logOutlivedIndex:    true,
		buildSet:            func(t *testing.T) []pgmigrate.Migration { return migratedTemplates.migrations(t) },
		matchBlocked: func(_ *callerControlRig, sql string) (int, bool) {
			return 0, strings.TrimSpace(sql) == strings.TrimSpace(searchIndexes[0].Statement)
		},
	}
	baselineControl = callerControlSpec{
		name:        "baseline",
		useBaseline: true,
		version:     3,
		hold:        callerHoldAdvisory,
		absent:      []string{"caller_covered", "caller_later"},
		buildSet:    func(t *testing.T) []pgmigrate.Migration { return callerSyntheticSet(t, true, false) },
		matchBlocked: func(rig *callerControlRig, sql string) (int, bool) {
			return matchSyntheticMigration(rig, sql)
		},
	}
	checksumControl = callerControlSpec{
		name:                        "checksum",
		useBaseline:                 true,
		version:                     3,
		hold:                        callerHoldAdvisory,
		requireCommittedAll:         true,
		allowChecksumV1AfterRelease: true,
		buildSet:                    func(t *testing.T) []pgmigrate.Migration { return callerSyntheticSet(t, true, true) },
		matchBlocked: func(_ *callerControlRig, sql string) (int, bool) {
			return 0, strings.HasPrefix(strings.TrimSpace(sql), "update schema_migrations m set applied_checksum")
		},
	}
	filesControl = callerControlSpec{
		name:        "files",
		useBaseline: false,
		version:     3,
		hold:        callerHoldAdvisory,
		absent:      []string{"caller_waited", "caller_later"},
		buildSet:    func(t *testing.T) []pgmigrate.Migration { return callerSyntheticSet(t, false, false) },
		matchBlocked: func(rig *callerControlRig, sql string) (int, bool) {
			return matchSyntheticMigration(rig, sql)
		},
	}
)

func matchSyntheticMigration(rig *callerControlRig, sql string) (int, bool) {
	trimmed := strings.TrimSpace(sql)
	if trimmed == "" {
		return 0, false
	}
	for _, migration := range rig.set {
		if strings.HasPrefix(strings.TrimSpace(migration.SQL), trimmed) {
			return migration.Version, true
		}
	}
	return 0, false
}

func TestTemplateBuildCancellationHeadMigration(t *testing.T) {
	t.Parallel()
	callerCancellationControl(t, headMigrationControl)
}

func TestTemplateBuildCancellationHeadSearch(t *testing.T) {
	t.Parallel()
	callerCancellationControl(t, headSearchControl)
}

func TestTemplateBuildCancellationBaseline(t *testing.T) {
	t.Parallel()
	callerCancellationControl(t, baselineControl)
}

func TestTemplateBuildCancellationChecksum(t *testing.T) {
	t.Parallel()
	callerCancellationControl(t, checksumControl)
}

func TestTemplateBuildCancellationFiles(t *testing.T) {
	t.Parallel()
	callerCancellationControl(t, filesControl)
}

func callerCancellationControl(t *testing.T, spec callerControlSpec) {
	t.Helper()
	testDatabaseURL(t)
	if os.Getenv(callerControlChild) == "1" {
		callerCancellationChild(t, spec)
		return
	}
	started := time.Now()
	admin := adminDatabaseURL(t)
	dbFile := filepath.Join(t.TempDir(), "template-db")
	var childComplete bool
	// A killed child cannot run its cleanup; its parent still owns this recorded database.
	t.Cleanup(func() {
		if childComplete {
			return
		}
		raw, err := os.ReadFile(dbFile)
		if errors.Is(err, os.ErrNotExist) {
			return
		}
		if err != nil {
			t.Errorf("read the child's template database for cleanup: %v", err)
			return
		}
		if name := strings.TrimSpace(string(raw)); name != "" {
			if err := dropTemplates(admin, []string{name}, testdb.TeardownDeadline(started)); err != nil {
				t.Errorf("drop leaked template database %s from canceled or failed child: %v", name, err)
			}
		}
	})
	stdout, stderr, err := testwait.RunChild(t, os.Args[0], testwait.Remaining(t, 0),
		"^"+t.Name()+"$", callerControlChild+"=1", callerControlDBFile+"="+dbFile)
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 1 {
		t.Fatalf("the expected-failure child exited with %v, want exit 1:\n%s\n%s", err, stdout, stderr)
	}
	for _, forbidden := range []string{"WARNING: DATA RACE", "race detected during execution of test", "panic:"} {
		if strings.Contains(stdout, forbidden) || strings.Contains(stderr, forbidden) {
			t.Fatalf("the expected-failure child reported %q:\n%s\n%s", forbidden, stdout, stderr)
		}
	}
	allowedFail := map[string]bool{
		t.Name():                true,
		t.Name() + "/builder":   true,
		t.Name() + "/dependent": true,
	}
	for line := range strings.Lines(stdout) {
		trimmed := strings.TrimSpace(line)
		if rest, ok := strings.CutPrefix(trimmed, "--- FAIL:"); ok {
			fields := strings.Fields(rest)
			if len(fields) == 0 || !allowedFail[fields[0]] {
				t.Fatalf("the expected-failure child reported an unexpected test failure %q:\n%s\n%s", trimmed, stdout, stderr)
			}
		}
	}
	lastPos := -1
	for _, marker := range []string{
		"CALLER-CONTROL " + spec.name + " blocked",
		"CALLER-CONTROL " + spec.name + " returned-with-blocker-held",
		"CALLER-CONTROL " + spec.name + " effects-checked",
		"CALLER-CONTROL " + spec.name + " cached-failure-no-rebuild",
		"CALLER-CONTROL " + spec.name + " released-and-checked",
		"CALLER-CONTROL " + spec.name + " complete",
	} {
		pos := strings.Index(stdout, marker)
		if pos < 0 || pos <= lastPos {
			t.Fatalf("the child did not establish %q in order:\n%s\n%s", marker, stdout, stderr)
		}
		lastPos = pos
	}
	for _, subtest := range []string{"--- FAIL: " + t.Name() + "/builder", "--- FAIL: " + t.Name() + "/dependent"} {
		if !strings.Contains(stdout, subtest) {
			t.Fatalf("the child did not establish %q:\n%s\n%s", subtest, stdout, stderr)
		}
	}
	if !strings.Contains(stdout, "--- PASS: "+t.Name()+"/control ") {
		t.Fatalf("the child's independent control or teardown failed:\n%s\n%s", stdout, stderr)
	}
	childComplete = true
}

type callerControlRig struct {
	blocker, observer *pgx.Conn
	url               string
	set               []pgmigrate.Migration
	teardownEnd       time.Time
	setupErrors       chan error
	release           sync.Once
	releaseErr        error
	hold              callerHoldKind
}

func callerCancellationChild(t *testing.T, spec callerControlSpec) {
	t.Helper()
	parent := t
	t.Run("control", func(t *testing.T) {
		callerCancellationBody(t, parent, spec)
	})
}

func callerCancellationBody(t, parent *testing.T, spec callerControlSpec) {
	t.Helper()
	started := time.Now()
	admin := adminDatabaseURL(t)
	set := spec.buildSet(t)
	ladder := newTemplateLadder(func(*testing.T) []pgmigrate.Migration { return set })

	var bodyDone bool
	// This cleanup is registered before teardown so its marker certifies teardown too.
	t.Cleanup(func() {
		if bodyDone && !t.Failed() {
			fmt.Printf("CALLER-CONTROL %s complete\n", spec.name)
		}
	})
	t.Cleanup(func() {
		if err := ladder.dropAll(admin, testdb.TeardownDeadline(started)); err != nil {
			t.Errorf("drop the control's template databases: %v", err)
		}
	})
	if spec.head {
		ladder.migrateHead = func(ctx context.Context, database *Store) error {
			return migrateHeadSetOn(ctx, database, func() ([]pgmigrate.Migration, error) { return set, nil })
		}
	}
	ladder.useBaseline = spec.useBaseline

	var captures, opened atomic.Int32
	var operation atomic.Pointer[context.Context]
	var cancelOp atomic.Pointer[context.CancelFunc]
	ladder.buildContext = func() (context.Context, context.CancelFunc, clock.Deadline) {
		captures.Add(1)
		ctx, release, bound := templateBuildContext()
		controlled, cancel := context.WithCancel(ctx)
		operation.Store(&controlled)
		cancelOp.Store(&cancel)
		return controlled, func() { cancel(); release() }, bound
	}

	ready := make(chan *callerControlRig, 1)
	var rigPtr atomic.Pointer[callerControlRig]
	ladder.opened = func(bt *testing.T, database *Store) {
		opened.Add(1)
		if dbFile := os.Getenv(callerControlDBFile); dbFile != "" {
			if err := os.WriteFile(dbFile, []byte(database.Pool.Config().ConnConfig.Database+"\n"), 0o600); err != nil {
				bt.Fatalf("record the child's template database for parent cleanup: %v", err)
			}
		}
		rig := &callerControlRig{
			url: database.Pool.Config().ConnString(), set: ladder.migrations(bt),
			setupErrors: make(chan error, 1), teardownEnd: testdb.TeardownDeadline(started),
			hold: spec.hold,
		}
		var err error
		rig.blocker, err = pgx.Connect(context.Background(), rig.url)
		if err != nil {
			bt.Fatalf("open the independent blocker: %v", err)
		}
		rig.observer, err = pgx.Connect(context.Background(), rig.url)
		if err != nil {
			_ = rig.blocker.Close(context.Background())
			bt.Fatalf("open the independent observer: %v", err)
		}
		switch spec.hold {
		case callerHoldOldSnapshot:
			if _, err := rig.blocker.Exec(t.Context(), "begin isolation level repeatable read; select count(*) from pg_catalog.pg_class"); err != nil {
				_ = rig.observer.Close(context.Background())
				_ = rig.blocker.Close(context.Background())
				bt.Fatalf("hold an older snapshot for the actual embedded concurrent migration: %v", err)
			}
		case callerHoldSearchWrite:
			config := database.Pool.Config()
			trace := &callerSearchGate{statement: strings.TrimSpace(searchIndexes[0].Statement), hold: func() error {
				_, err := rig.blocker.Exec(t.Context(), "begin; lock table search_items in row exclusive mode")
				if err != nil {
					rig.setupErrors <- err
					if cancel := cancelOp.Load(); cancel != nil {
						(*cancel)()
					}
				}
				return err
			}}
			config.ConnConfig.Tracer = multitracer.New(config.ConnConfig.Tracer, trace)
			database.Pool.Close()
			pool, err := pgxpool.NewWithConfig(context.Background(), config)
			if err != nil {
				_ = rig.observer.Close(context.Background())
				_ = rig.blocker.Close(context.Background())
				bt.Fatalf("open the control's traced pool: %v", err)
			}
			database.Pool = NewPool(pool)
		case callerHoldAdvisory:
			if _, err := rig.blocker.Exec(t.Context(), "select pg_advisory_lock($1)", callerControlGate); err != nil {
				_ = rig.observer.Close(context.Background())
				_ = rig.blocker.Close(context.Background())
				bt.Fatalf("hold the migration's real database gate: %v", err)
			}
		}
		rigPtr.Store(rig)
		ready <- rig
	}

	finished := make(chan struct{})
	var builderPassed bool
	// Join the builder before the control returns, also after an observer's Fatalf: Go requires a
	// concurrent Run call to return before the test that started it does.
	t.Cleanup(func() {
		if cancel := cancelOp.Load(); cancel != nil {
			(*cancel)()
		}
		if rig := rigPtr.Load(); rig != nil {
			if err := rig.releaseBlocker(); err != nil {
				t.Errorf("%v", err)
			}
		}
		testwait.ReceiveInCleanup(t, "the canceled template builder to finish", finished)
		if rig := rigPtr.Load(); rig != nil {
			cleanup, cancel := context.WithDeadline(context.Background(), rig.teardownEnd)
			defer cancel()
			if err := errors.Join(rig.observer.Close(cleanup), rig.blocker.Close(cleanup)); err != nil {
				t.Errorf("close the control's observer and blocker: %v", err)
			}
		}
	})
	go func() {
		defer func() {
			select {
			case ready <- nil:
			default:
			}
			close(finished)
		}()
		builderPassed = parent.Run("builder", func(bt *testing.T) { ladder.template(bt, admin, spec.version) })
	}()

	rig := testwait.Receive(t, "the real template store to open or its builder to fail", ready)
	if rig == nil {
		t.Fatal("the template builder failed before its opened hook prepared the control")
	}
	pid, blockedVersion := callerAwaitBlocked(t, rig, spec, finished)
	recorded := callerVersionRows(t, rig)
	if blockedVersion != 0 && slices.ContainsFunc(recorded, func(row callerRecorded) bool { return row.Version == int64(blockedVersion) }) {
		t.Fatalf("the blocked migration %d was already recorded before cancellation", blockedVersion)
	}
	fmt.Printf("CALLER-CONTROL %s blocked\n", spec.name)
	select {
	case <-finished:
		t.Fatal("the builder ended before the operation was canceled")
	default:
	}
	(*cancelOp.Load())()
	op := *operation.Load()
	if !errors.Is(op.Err(), context.Canceled) {
		t.Fatalf("the controlled build operation ended with %v, want cancellation", op.Err())
	}
	testwait.Receive(t, "the canceled builder to return while the database blocker is still held", finished)
	if builderPassed {
		t.Fatal("the canceled builder published a successful template")
	}
	ladder.mu.Lock()
	builderErr := ladder.rungs[spec.version].err
	ladder.mu.Unlock()
	if !errors.Is(builderErr, context.Canceled) {
		t.Fatalf("the builder failed for %v, want the controlled operation's context.Canceled in its error chain", builderErr)
	}
	callerRequireHeld(t, rig, spec)
	fmt.Printf("CALLER-CONTROL %s returned-with-blocker-held\n", spec.name)
	callerCheckEffects(t, rig, spec, recorded, false)
	fmt.Printf("CALLER-CONTROL %s effects-checked\n", spec.name)

	ladder.mu.Lock()
	rung := ladder.rungs[spec.version]
	name, made := rung.name, slices.Clone(ladder.made)
	failed := rung.failed
	ladder.mu.Unlock()
	if !failed || name == "" || len(made) != 1 || captures.Load() != 1 || opened.Load() != 1 {
		t.Fatalf("failed build state: failed=%t name=%q made=%v captures=%d opens=%d", failed, name, made, captures.Load(), opened.Load())
	}
	select {
	case <-rung.built:
	default:
		t.Fatal("the failed rung's built channel is still open after its builder returned")
	}
	dependentPassed := parent.Run("dependent", func(dt *testing.T) { ladder.template(dt, admin, spec.version) })
	if dependentPassed {
		t.Fatal("the dependent accepted a failed rung")
	}
	ladder.mu.Lock()
	same := ladder.rungs[spec.version] == rung && rung.name == name && rung.failed && slices.Equal(ladder.made, made)
	ladder.mu.Unlock()
	if !same || captures.Load() != 1 || opened.Load() != 1 {
		t.Fatalf("the dependent rebuilt or changed the failed rung: same=%t captures=%d opens=%d", same, captures.Load(), opened.Load())
	}
	fmt.Printf("CALLER-CONTROL %s cached-failure-no-rebuild\n", spec.name)

	if err := rig.releaseBlocker(); err != nil {
		t.Fatal(err)
	}
	testwait.Until(t, "the blocked backend to end after the control releases its blocker", func() (bool, bool) {
		var exists bool
		if err := rig.observer.QueryRow(t.Context(), "select exists (select from pg_stat_activity where pid = $1)", pid).Scan(&exists); err != nil {
			t.Fatal(err)
		}
		return exists, !exists
	})
	callerCheckEffects(t, rig, spec, recorded, true)
	if spec.allowChecksumV1AfterRelease {
		var applied string
		if err := rig.observer.QueryRow(t.Context(), "select applied_checksum from schema_migrations where version = 1").Scan(&applied); err != nil {
			t.Fatal(err)
		}
		t.Logf("the already-sent autocommit checksum UPDATE after release records %q; no post-release rollback assertion", applied)
	}
	if spec.logOutlivedIndex {
		var present, valid bool
		if err := rig.observer.QueryRow(t.Context(), `select exists (select from pg_class where oid = to_regclass('search_items_kind_written_at')),
			coalesce((select indisvalid from pg_index where indexrelid = to_regclass('search_items_kind_written_at')), false)`).Scan(&present, &valid); err != nil {
			t.Fatal(err)
		}
		t.Logf("the already-sent outliving index after release: present=%t valid=%t; neither outcome is a cancellation assertion", present, valid)
	}
	fmt.Printf("CALLER-CONTROL %s released-and-checked\n", spec.name)
	bodyDone = true
}

func callerHeadSetWithAnIndexBuild(t *testing.T) []pgmigrate.Migration {
	t.Helper()
	own, err := pgmigrate.LoadBuilt(fstest.MapFS{
		"migrations/29991231000001_caller_indexed.up.sql":       {Data: []byte("create table caller_indexed (id int);\n")},
		"migrations/29991231000002_caller_indexed_build.up.sql": {Data: []byte("-- pgmigrate:non-transactional\ncreate index concurrently if not exists caller_indexed_id on caller_indexed (id);\n")},
	}, "migrations")
	if err != nil {
		t.Fatalf("load the control's own index build: %v", err)
	}
	return slices.Concat(migratedTemplates.migrations(t), own)
}

func callerSyntheticSet(t *testing.T, withBaseline, withChecksumGate bool) []pgmigrate.Migration {
	t.Helper()
	gate := fmt.Sprintf("set local lock_timeout = 0; select pg_advisory_xact_lock(%d);\n", callerControlGate)
	set := fstest.MapFS{
		"migrations/0001_covered.up.sql": {Data: []byte("create table caller_covered (id int primary key);\n")},
		"migrations/0002_waited.up.sql":  {Data: []byte(gate + "create table caller_waited (id int primary key);\n")},
		"migrations/0003_later.up.sql":   {Data: []byte("create table caller_later (id int primary key);\n")},
	}
	if withBaseline {
		first, err := pgmigrate.LoadBuilt(fstest.MapFS{"migrations/0001_covered.up.sql": set["migrations/0001_covered.up.sql"]}, "migrations")
		if err != nil {
			t.Fatalf("load the baseline's ordinary input: %v", err)
		}
		covered := pgmigrate.CoveredRecord(first[0])
		body := gate + string(set["migrations/0001_covered.up.sql"].Data)
		if withChecksumGate {
			original := set["migrations/0001_covered.up.sql"].Data
			set["migrations/0001_covered.up.sql"] = &fstest.MapFile{Data: []byte("-- replaces: 0001_covered.up.sql sha256:" + pgmigrate.Checksum(original) + "\n" + string(original))}
			body = string(original)
			set["migrations/0003_later.up.sql"] = &fstest.MapFile{Data: []byte(fmt.Sprintf(`create function caller_checksum_gate() returns trigger language plpgsql as $$
			begin
				perform pg_advisory_xact_lock(%d);
				return new;
			end $$;
			create trigger caller_checksum_gate before update of applied_checksum on schema_migrations
				for each row execute function caller_checksum_gate();`, callerControlGate))}
		}
		delete(set, "migrations/0002_waited.up.sql")
		set["migrations/0002_baseline.up.sql"] = &fstest.MapFile{Data: []byte(baselineText([]pgmigrate.Covered{covered}, body))}
	}
	migrations, err := pgmigrate.LoadBuilt(set, "migrations")
	if err != nil {
		t.Fatalf("load the control's real migration set: %v", err)
	}
	return migrations
}

type callerSearchGate struct {
	once      sync.Once
	statement string
	hold      func() error
}

func (g *callerSearchGate) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if strings.TrimSpace(data.SQL) == g.statement {
		g.once.Do(func() { _ = g.hold() })
	}
	return ctx
}

func (*callerSearchGate) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func callerAwaitBlocked(t *testing.T, rig *callerControlRig, spec callerControlSpec, finished <-chan struct{}) (int32, int) {
	t.Helper()
	type pending struct {
		pid            int32
		blockedVersion int
		sql            string
	}
	wait := testwait.Until(t, "the actual migration SQL to wait behind the independent blocker", func() (pending, bool) {
		select {
		case <-finished:
			t.Fatal("the template builder returned before the real database blocker held its SQL")
		default:
		}
		select {
		case err := <-rig.setupErrors:
			t.Fatalf("install the real search-index blocker: %v", err)
		default:
		}
		// Find the blocked PID first, then read its query in a second statement: Postgres captures
		// pg_stat_activity once per transaction while pg_blocking_pids/pg_locks read live state, so
		// reading query in the same statement can observe the previous query just before the wait.
		var pid int32
		err := rig.observer.QueryRow(t.Context(), `select pid from pg_stat_activity
			where datname = current_database() and `+lockwaittest.Waiting+`
			and $1::integer = any(pg_blocking_pids(pid))
			order by pid limit 1`, int32(rig.blocker.PgConn().PID())).Scan(&pid)
		if errors.Is(err, pgx.ErrNoRows) {
			return pending{}, false
		}
		if err != nil {
			t.Fatalf("read the blocked PID in Postgres: %v", err)
		}
		var sql string
		err = rig.observer.QueryRow(t.Context(), `select query from pg_stat_activity
			where pid = $1 and `+lockwaittest.Waiting+`
			and $2::integer = any(pg_blocking_pids(pid))`, pid, int32(rig.blocker.PgConn().PID())).Scan(&sql)
		if errors.Is(err, pgx.ErrNoRows) {
			return pending{pid: pid}, false
		}
		if err != nil {
			t.Fatalf("read the actual SQL blocked in Postgres: %v", err)
		}
		version, matched := spec.matchBlocked(rig, sql)
		return pending{pid: pid, blockedVersion: version, sql: sql}, matched
	})
	return wait.pid, wait.blockedVersion
}

func callerRequireHeld(t *testing.T, rig *callerControlRig, spec callerControlSpec) {
	t.Helper()
	var held bool
	if rig.hold == callerHoldAdvisory {
		if err := rig.observer.QueryRow(t.Context(), `select exists (select from pg_locks
			where pid = $1 and locktype = 'advisory' and granted)`, int32(rig.blocker.PgConn().PID())).Scan(&held); err != nil {
			t.Fatal(err)
		}
	} else if err := rig.observer.QueryRow(t.Context(), `select exists (select from pg_stat_activity
		where pid = $1 and xact_start is not null)`, int32(rig.blocker.PgConn().PID())).Scan(&held); err != nil {
		t.Fatal(err)
	}
	if !held {
		t.Fatalf("%s returned only after its database blocker was released", spec.name)
	}
}

func (rig *callerControlRig) releaseBlocker() error {
	rig.release.Do(func() {
		cleanup, cancel := context.WithDeadline(context.Background(), rig.teardownEnd)
		defer cancel()
		if rig.hold == callerHoldAdvisory {
			if _, err := rig.blocker.Exec(cleanup, "select pg_advisory_unlock_all()"); err != nil {
				rig.releaseErr = fmt.Errorf("release the control's advisory gate: %w", err)
			}
			return
		}
		if _, err := rig.blocker.Exec(cleanup, "rollback"); err != nil {
			rig.releaseErr = fmt.Errorf("release the control's old snapshot or writer: %w", err)
		}
	})
	return rig.releaseErr
}

func callerCheckCompletion(t *testing.T, rig *callerControlRig, spec callerControlSpec) {
	t.Helper()
	var accepting bool
	if err := rig.observer.QueryRow(t.Context(), "select datallowconn from pg_database where datname = current_database()").Scan(&accepting); err != nil || !accepting {
		t.Fatalf("the failed build ran its final success-only ALTER: accepting=%t, %v", accepting, err)
	}
	if spec.requireCommittedAll {
		want := make([]int64, 0, len(rig.set))
		for _, migration := range rig.set {
			want = append(want, int64(migration.Version))
			if migration.Baseline != nil {
				for _, file := range migration.Baseline.Covers {
					want = append(want, int64(file.Version))
				}
			}
		}
		slices.Sort(want)
		want = slices.Compact(want)
		var versions []int64
		if err := rig.observer.QueryRow(t.Context(), "select array_agg(version order by version) from schema_migrations").Scan(&versions); err != nil || !slices.Equal(versions, want) {
			t.Fatalf("committed versions are %v, want %v with no later records: %v", versions, want, err)
		}
	}
}

// Replacing a migration row without changing its version must fail the cancellation check too.
type callerRecorded struct {
	Version int64
	Row     string
}

func callerVersionRows(t *testing.T, rig *callerControlRig) []callerRecorded {
	t.Helper()
	rows, err := rig.observer.Query(t.Context(), "select version, to_jsonb(m)::text from schema_migrations m order by version")
	if err != nil {
		t.Fatalf("read the control's recorded migrations: %v", err)
	}
	recorded, err := pgx.CollectRows(rows, pgx.RowToStructByPos[callerRecorded])
	if err != nil {
		t.Fatalf("collect the control's recorded migrations: %v", err)
	}
	return recorded
}

func callerWithoutChecksumV1(t *testing.T, rows []callerRecorded) []callerRecorded {
	t.Helper()
	normalized := make([]callerRecorded, len(rows))
	for i, row := range rows {
		if row.Version != 1 {
			normalized[i] = row
			continue
		}
		var fields map[string]any
		if err := json.Unmarshal([]byte(row.Row), &fields); err != nil {
			t.Fatalf("decode recorded row for version 1: %v", err)
		}
		delete(fields, "applied_checksum")
		encoded, err := json.Marshal(fields)
		if err != nil {
			t.Fatalf("encode normalized row for version 1: %v", err)
		}
		normalized[i] = callerRecorded{Version: row.Version, Row: string(encoded)}
	}
	return normalized
}

func callerCheckEffects(t *testing.T, rig *callerControlRig, spec callerControlSpec, recorded []callerRecorded, released bool) {
	t.Helper()
	callerCheckCompletion(t, rig, spec)
	current := callerVersionRows(t, rig)
	if released && spec.allowChecksumV1AfterRelease {
		if !slices.Equal(callerWithoutChecksumV1(t, current), callerWithoutChecksumV1(t, recorded)) {
			t.Fatalf("the canceled checksum build changed recorded migrations outside version 1's applied_checksum: before=%+v after=%+v", recorded, current)
		}
	} else if !slices.Equal(current, recorded) {
		t.Fatalf("the canceled build changed its recorded migrations: before=%+v after=%+v", recorded, current)
	}
	if !released && spec.allowChecksumV1AfterRelease {
		var applied string
		if err := rig.observer.QueryRow(t.Context(), "select applied_checksum from schema_migrations where version = 1").Scan(&applied); err != nil {
			t.Fatal(err)
		}
		want := rig.set[1].Baseline.Covers[0].Applied
		if applied != want || applied == rig.set[0].AppliedChecksum() {
			t.Fatalf("the canceled checksum UPDATE changed version 1 to %q, want the baseline's earlier applied text %q", applied, want)
		}
	}
	if spec.logOutlivedIndex {
		for _, index := range searchIndexes[1:] {
			var exists bool
			if err := rig.observer.QueryRow(t.Context(), "select to_regclass($1) is not null", index.Name).Scan(&exists); err != nil || exists {
				t.Fatalf("a later search-index effect appeared for %s: exists=%t, %v", index.Name, exists, err)
			}
		}
	}
	for _, name := range spec.absent {
		var exists bool
		if err := rig.observer.QueryRow(t.Context(), "select to_regclass($1) is not null", name).Scan(&exists); err != nil || exists {
			t.Fatalf("the canceled build left the later effect %s: exists=%t, %v", name, exists, err)
		}
	}
}
