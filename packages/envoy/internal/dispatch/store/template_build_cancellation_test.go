package store

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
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
)

const callerControlChild = "DISPATCH_TEMPLATE_CALLER_CONTROL"
const callerControlGate int64 = 11750001

func TestTemplateBuildCancellationHeadMigration(t *testing.T) {
	// Not parallel: this control builds a real head template on the shared PostgreSQL service.
	callerCancellationControl(t, "head_migration")
}

func TestTemplateBuildCancellationHeadSearch(t *testing.T) {
	// Not parallel: this control builds a real head template on the shared PostgreSQL service.
	callerCancellationControl(t, "head_search")
}

func TestTemplateBuildCancellationBaseline(t *testing.T) {
	// Not parallel: the real migration blocker and template build share the PostgreSQL service.
	callerCancellationControl(t, "baseline")
}

func TestTemplateBuildCancellationChecksum(t *testing.T) {
	// Not parallel: the real checksum blocker and template build share the PostgreSQL service.
	callerCancellationControl(t, "checksum")
}

func TestTemplateBuildCancellationFiles(t *testing.T) {
	// Not parallel: the real migration blocker and template build share the PostgreSQL service.
	callerCancellationControl(t, "files")
}

func callerCancellationControl(t *testing.T, branch string) {
	t.Helper()
	testDatabaseURL(t)
	if selected := os.Getenv(callerControlChild); selected != "" {
		if selected != branch {
			t.Fatalf("caller-control branch %q does not match %q", selected, branch)
		}
		callerCancellationChild(t, branch)
		return
	}
	stdout, stderr, err := testwait.RunChild(t, os.Args[0], testwait.Remaining(t, 0),
		"^"+t.Name()+"$", callerControlChild+"="+branch)
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 1 {
		t.Fatalf("the expected-failure child exited with %v, want exit 1:\n%s\n%s", err, stdout, stderr)
	}
	for _, marker := range []string{
		"CALLER-CONTROL " + branch + " blocked",
		"CALLER-CONTROL " + branch + " returned-with-blocker-held",
		"CALLER-CONTROL " + branch + " effects-checked",
		"CALLER-CONTROL " + branch + " cached-failure-no-rebuild",
		"CALLER-CONTROL " + branch + " released-and-checked",
		"CALLER-CONTROL " + branch + " complete",
		"--- FAIL: " + t.Name() + "/builder",
		"--- FAIL: " + t.Name() + "/dependent",
	} {
		if !strings.Contains(stdout, marker) {
			t.Fatalf("the child did not establish %q:\n%s\n%s", marker, stdout, stderr)
		}
	}
	prefix := map[string]string{
		"head_migration": "migrate the head template using the production baseline:",
		"head_search":    "build the search indexes on the head template:",
		"baseline":       "migrate the template through version 3 from the baseline:",
		"checksum":       "record applied checksums for the template through version 3:",
		"files":          "apply 0002_waited.up.sql:",
	}[branch]
	if !callerBuilderCanceled(stdout, t.Name(), prefix) {
		t.Fatalf("the builder did not report %s with cancellation on its failure line:\n%s\n%s", prefix, stdout, stderr)
	}
}

func callerBuilderCanceled(stdout, testName, prefix string) bool {
	inBuilder := false
	for line := range strings.Lines(stdout) {
		fields := strings.Fields(line)
		if len(fields) >= 3 && fields[0] == "===" {
			inBuilder = fields[2] == testName+"/builder"
			continue
		}
		if inBuilder && strings.Contains(line, ".go:") && strings.Contains(line, prefix) && strings.Contains(line, "context canceled") {
			return true
		}
	}
	return false
}

type callerControlRig struct {
	blocker, observer *pgx.Conn
	url               string
	set               []pgmigrate.Migration
	teardownEnd       time.Time
	setupErrors       chan error
	release           sync.Once
	gateHeld          bool
}

func callerCancellationChild(t *testing.T, branch string) {
	t.Helper()
	started := time.Now()
	admin := adminDatabaseURL(t)
	set := callerControlSet(t, branch)
	ladder := newTemplateLadder(func(*testing.T) []pgmigrate.Migration { return set })
	t.Cleanup(func() {
		if err := ladder.dropAll(admin, testdb.TeardownDeadline(started)); err != nil {
			t.Errorf("drop the control's template databases: %v", err)
		}
	})
	version := 3
	if strings.HasPrefix(branch, "head_") {
		version = latestVersion
		ladder.migrations = migratedTemplates.migrations
		ladder.migrateHead = migratedTemplates.migrateHead
	}
	ladder.useBaseline = branch == "baseline" || branch == "checksum"

	var captures, opened atomic.Int32
	var operation context.Context
	var cancelOperation context.CancelFunc
	ladder.buildContext = func() (context.Context, context.CancelFunc, clock.Deadline) {
		captures.Add(1)
		ctx, release, bound := templateBuildContext()
		controlled, cancel := context.WithCancel(ctx)
		operation, cancelOperation = controlled, cancel
		return controlled, func() { cancel(); release() }, bound
	}
	ready := make(chan *callerControlRig, 1)
	ladder.opened = func(bt *testing.T, database *Store) {
		opened.Add(1)
		rig := &callerControlRig{
			url: database.Pool.Config().ConnString(), set: ladder.migrations(bt),
			setupErrors: make(chan error, 1), teardownEnd: testdb.TeardownDeadline(started),
		}
		var err error
		rig.blocker, err = pgx.Connect(context.Background(), rig.url)
		if err != nil {
			bt.Fatalf("open the independent blocker: %v", err)
		}
		t.Cleanup(func() { _ = rig.blocker.Close(context.Background()) })
		rig.observer, err = pgx.Connect(context.Background(), rig.url)
		if err != nil {
			bt.Fatalf("open the independent observer: %v", err)
		}
		t.Cleanup(func() { _ = rig.observer.Close(context.Background()) })
		switch branch {
		case "head_migration":
			if _, err := rig.blocker.Exec(t.Context(), "begin isolation level repeatable read; select count(*) from pg_catalog.pg_class"); err != nil {
				bt.Fatalf("hold an older snapshot for the actual embedded concurrent migration: %v", err)
			}
		case "head_search":
			config := database.Pool.Config()
			trace := &callerSearchGate{statement: strings.TrimSpace(searchIndexes[0].Statement), hold: func() error {
				_, err := rig.blocker.Exec(t.Context(), "begin; lock table search_items in row exclusive mode")
				if err != nil {
					rig.setupErrors <- err
					cancelOperation()
				}
				return err
			}}
			config.ConnConfig.Tracer = multitracer.New(config.ConnConfig.Tracer, trace)
			database.Pool.Close()
			pool, err := pgxpool.NewWithConfig(context.Background(), config)
			if err != nil {
				bt.Fatalf("open the control's traced pool: %v", err)
			}
			database.Pool = NewPool(pool)
		default:
			if _, err := rig.blocker.Exec(t.Context(), "select pg_advisory_lock($1)", callerControlGate); err != nil {
				bt.Fatalf("hold the migration's real database gate: %v", err)
			}
			rig.gateHeld = true
		}
		ready <- rig
	}

	finished := make(chan struct{})
	var builderPassed bool
	go func() {
		builderPassed = t.Run("builder", func(bt *testing.T) { ladder.template(bt, admin, version) })
		close(finished)
	}()
	opening := make(chan *callerControlRig, 1)
	go func() {
		select {
		case rig := <-ready:
			opening <- rig
		case <-finished:
			select {
			case rig := <-ready:
				opening <- rig
			default:
				opening <- nil
			}
		}
	}()
	rig := testwait.Receive(t, "the real template store to open or its builder to fail", opening)
	if rig == nil {
		t.Fatal("the template builder failed before its opened hook prepared the control")
	}
	t.Cleanup(func() { callerRelease(t, rig) })
	pid, blockedVersion := callerAwaitBlocked(t, rig, branch, finished)
	fmt.Printf("CALLER-CONTROL %s blocked\n", branch)
	select {
	case <-finished:
		t.Fatal("the builder ended before the operation was canceled")
	default:
	}
	cancelOperation()
	if !errors.Is(operation.Err(), context.Canceled) {
		t.Fatalf("the controlled build operation ended with %v, want cancellation", operation.Err())
	}
	testwait.Receive(t, "the canceled builder to return while the database blocker is still held", finished)
	if builderPassed {
		t.Fatal("the canceled builder published a successful template")
	}
	callerRequireHeld(t, rig, branch)
	fmt.Printf("CALLER-CONTROL %s returned-with-blocker-held\n", branch)
	callerCheckEffects(t, rig, branch, blockedVersion)
	fmt.Printf("CALLER-CONTROL %s effects-checked\n", branch)

	ladder.mu.Lock()
	rung := ladder.rungs[version]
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
	dependentPassed := t.Run("dependent", func(dt *testing.T) { ladder.template(dt, admin, version) })
	if dependentPassed {
		t.Fatal("the dependent accepted a failed rung")
	}
	ladder.mu.Lock()
	same := ladder.rungs[version] == rung && rung.name == name && rung.failed && slices.Equal(ladder.made, made)
	ladder.mu.Unlock()
	if !same || captures.Load() != 1 || opened.Load() != 1 {
		t.Fatalf("the dependent rebuilt or changed the failed rung: same=%t captures=%d opens=%d", same, captures.Load(), opened.Load())
	}
	fmt.Printf("CALLER-CONTROL %s cached-failure-no-rebuild\n", branch)

	callerRelease(t, rig)
	testwait.Until(t, "the blocked backend to end after the control releases its blocker", func() (bool, bool) {
		var exists bool
		if err := rig.observer.QueryRow(t.Context(), "select exists (select from pg_stat_activity where pid = $1)", pid).Scan(&exists); err != nil {
			t.Fatal(err)
		}
		return exists, !exists
	})
	if branch != "checksum" {
		callerCheckEffects(t, rig, branch, blockedVersion)
	} else {
		var applied string
		if err := rig.observer.QueryRow(t.Context(), "select applied_checksum from schema_migrations where version = 1").Scan(&applied); err != nil {
			t.Fatal(err)
		}
		t.Logf("the already-sent autocommit checksum UPDATE after release records %q; no post-release rollback assertion", applied)
		callerCheckCompletion(t, rig, branch)
	}
	if branch == "head_search" {
		var present, valid bool
		if err := rig.observer.QueryRow(t.Context(), `select exists (select from pg_class where oid = to_regclass('search_items_kind_written_at')),
			coalesce((select indisvalid from pg_index where indexrelid = to_regclass('search_items_kind_written_at')), false)`).Scan(&present, &valid); err != nil {
			t.Fatal(err)
		}
		t.Logf("the already-sent outliving index after release: present=%t valid=%t; neither outcome is a cancellation assertion", present, valid)
	}
	fmt.Printf("CALLER-CONTROL %s released-and-checked\n", branch)
	fmt.Printf("CALLER-CONTROL %s complete\n", branch)
}

func callerControlSet(t *testing.T, branch string) []pgmigrate.Migration {
	t.Helper()
	if strings.HasPrefix(branch, "head_") {
		return migratedTemplates.migrations(t)
	}
	gate := fmt.Sprintf("set local lock_timeout = 0; select pg_advisory_xact_lock(%d);\n", callerControlGate)
	set := fstest.MapFS{
		"migrations/0001_covered.up.sql": {Data: []byte("create table caller_covered (id int primary key);\n")},
		"migrations/0002_waited.up.sql":  {Data: []byte(gate + "create table caller_waited (id int primary key);\n")},
		"migrations/0003_later.up.sql":   {Data: []byte("create table caller_later (id int primary key);\n")},
	}
	if branch == "baseline" || branch == "checksum" {
		first, err := pgmigrate.LoadBuilt(fstest.MapFS{"migrations/0001_covered.up.sql": set["migrations/0001_covered.up.sql"]}, "migrations")
		if err != nil {
			t.Fatalf("load the baseline's ordinary input: %v", err)
		}
		covered := pgmigrate.CoveredRecord(first[0])
		body := gate + string(set["migrations/0001_covered.up.sql"].Data)
		if branch == "checksum" {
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

func callerAwaitBlocked(t *testing.T, rig *callerControlRig, branch string, finished <-chan struct{}) (int32, int) {
	t.Helper()
	type pending struct {
		pid int32
		sql string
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
		var p pending
		err := rig.observer.QueryRow(t.Context(), `select a.pid, a.query from pg_stat_activity a
			where a.datname = current_database() and $1::integer = any(pg_blocking_pids(a.pid))
			and exists (select from pg_locks l where l.pid = a.pid and not l.granted)
			order by a.pid limit 1`, int32(rig.blocker.PgConn().PID())).Scan(&p.pid, &p.sql)
		if errors.Is(err, pgx.ErrNoRows) {
			return p, false
		}
		if err != nil {
			t.Fatalf("read the actual SQL blocked in Postgres: %v", err)
		}
		return p, true
	})
	if branch == "head_search" {
		if strings.TrimSpace(wait.sql) != strings.TrimSpace(searchIndexes[0].Statement) {
			t.Fatalf("the blocked SQL is %q, want the first real search-index CREATE", wait.sql)
		}
		return wait.pid, 0
	}
	if branch == "checksum" {
		if !strings.HasPrefix(strings.TrimSpace(wait.sql), "update schema_migrations m set applied_checksum") {
			t.Fatalf("the blocked SQL is %q, want the real ladder checksum UPDATE", wait.sql)
		}
		return wait.pid, 0
	}
	for _, migration := range rig.set {
		if strings.HasPrefix(strings.TrimSpace(migration.SQL), strings.TrimSpace(wait.sql)) {
			if branch == "head_migration" && !migration.NonTransactional {
				t.Fatal("the head control did not reach an actual embedded concurrent migration")
			}
			return wait.pid, migration.Version
		}
	}
	t.Fatalf("the blocked SQL is not one of the real set's migration statements: %q", wait.sql)
	return 0, 0
}

func callerRequireHeld(t *testing.T, rig *callerControlRig, branch string) {
	t.Helper()
	var held bool
	if rig.gateHeld {
		if err := rig.observer.QueryRow(t.Context(), `select exists (select from pg_locks
			where pid = $1 and locktype = 'advisory' and granted)`, int32(rig.blocker.PgConn().PID())).Scan(&held); err != nil {
			t.Fatal(err)
		}
	} else if err := rig.observer.QueryRow(t.Context(), `select exists (select from pg_stat_activity
		where pid = $1 and xact_start is not null)`, int32(rig.blocker.PgConn().PID())).Scan(&held); err != nil {
		t.Fatal(err)
	}
	if !held {
		t.Fatalf("%s returned only after its database blocker was released", branch)
	}
}

func callerRelease(t *testing.T, rig *callerControlRig) {
	t.Helper()
	rig.release.Do(func() {
		cleanup, cancel := context.WithDeadline(context.Background(), rig.teardownEnd)
		defer cancel()
		if rig.gateHeld {
			if _, err := rig.blocker.Exec(cleanup, "select pg_advisory_unlock_all()"); err != nil {
				t.Errorf("release the control's advisory gate: %v", err)
			}
			return
		}
		if _, err := rig.blocker.Exec(cleanup, "rollback"); err != nil {
			t.Errorf("release the control's old snapshot or writer: %v", err)
		}
	})
}

func callerCheckCompletion(t *testing.T, rig *callerControlRig, branch string) {
	t.Helper()
	var accepting bool
	if err := rig.observer.QueryRow(t.Context(), "select datallowconn from pg_database where datname = current_database()").Scan(&accepting); err != nil || !accepting {
		t.Fatalf("the failed build ran its final success-only ALTER: accepting=%t, %v", accepting, err)
	}
	if branch == "checksum" || branch == "head_search" {
		want := []int64{1, 2, 3}
		if branch == "head_search" {
			want = make([]int64, 0, len(rig.set))
			for _, migration := range rig.set {
				want = append(want, int64(migration.Version))
			}
		}
		var versions []int64
		if err := rig.observer.QueryRow(t.Context(), "select array_agg(version order by version) from schema_migrations").Scan(&versions); err != nil || !slices.Equal(versions, want) {
			t.Fatalf("committed versions are %v, want %v with no later records: %v", versions, want, err)
		}
	}
}

func callerCheckEffects(t *testing.T, rig *callerControlRig, branch string, blockedVersion int) {
	t.Helper()
	callerCheckCompletion(t, rig, branch)
	if branch == "checksum" {
		var applied string
		if err := rig.observer.QueryRow(t.Context(), "select applied_checksum from schema_migrations where version = 1").Scan(&applied); err != nil {
			t.Fatal(err)
		}
		want := rig.set[1].Baseline.Covers[0].Applied
		if applied != want || applied == rig.set[0].AppliedChecksum() {
			t.Fatalf("the canceled checksum UPDATE changed version 1 to %q, want the baseline's earlier applied text %q", applied, want)
		}
		return
	}
	if branch == "head_search" {
		for _, index := range searchIndexes[1:] {
			var exists bool
			if err := rig.observer.QueryRow(t.Context(), "select to_regclass($1) is not null", index.Name).Scan(&exists); err != nil || exists {
				t.Fatalf("a later search-index effect appeared for %s: exists=%t, %v", index.Name, exists, err)
			}
		}
		return
	}
	var later int
	from := blockedVersion
	if branch == "baseline" {
		from = 1
	}
	if err := rig.observer.QueryRow(t.Context(), "select count(*) from schema_migrations where version >= $1", from).Scan(&later); err != nil || later != 0 {
		t.Fatalf("the canceled migration left %d current/later version records from %d, want none: %v", later, from, err)
	}
	var absent []string
	switch branch {
	case "head_migration":
		absent = []string{"search_items_kind_written_at"}
	case "baseline":
		absent = []string{"caller_covered", "caller_later"}
	case "files":
		absent = []string{"caller_waited", "caller_later"}
	}
	for _, name := range absent {
		var exists bool
		if err := rig.observer.QueryRow(t.Context(), "select to_regclass($1) is not null", name).Scan(&exists); err != nil || exists {
			t.Fatalf("the canceled build left the later effect %s: exists=%t, %v", name, exists, err)
		}
	}
}
