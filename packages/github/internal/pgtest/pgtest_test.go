package pgtest

import (
	"context"
	"fmt"
	"os"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// Its migration fails unless the template it runs in has JIT off by its own setting, so every clone
// test also checks the template.
var widgets = &Template{
	Prefix: "pgtest_widgets",
	Migrate: func(ctx context.Context, pool *pgxpool.Pool) error {
		if err := jitOffByDatabase(ctx, pool); err != nil {
			return fmt.Errorf("the template: %w", err)
		}
		_, err := pool.Exec(ctx, "create table widgets (id int primary key); insert into widgets values (1)")
		return err
	},
}

func TestMain(m *testing.M) {
	os.Exit(widgets.Main(m.Run))
}

// jitOffByDatabase answers nil only where JIT is off by the database's own setting: a server, role
// or session that turns it off would hide a database made without the setting.
func jitOffByDatabase(ctx context.Context, pool *pgxpool.Pool) error {
	var setting, source string
	if err := pool.QueryRow(ctx, "select setting, source from pg_settings where name = 'jit'").Scan(&setting, &source); err != nil {
		return err
	}
	if setting != "off" || source != "database" {
		return fmt.Errorf("jit = %s from %s, want off from the database's own setting", setting, source)
	}
	return nil
}

func TestEveryDatabaseRunsWithoutJIT(t *testing.T) {
	t.Parallel()
	for name, databaseURL := range map[string]string{
		"an empty database": Database(t, "pgtest_empty"),
		"a clone":           widgets.Clone(t),
	} {
		if err := jitOffByDatabase(context.Background(), Pool(t, databaseURL)); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestACloneRunsWithJITOff(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	first, second := Pool(t, widgets.Clone(t)), Pool(t, widgets.Clone(t))
	if err := jitOffByDatabase(ctx, first); err != nil {
		t.Fatalf("a clone: %v", err)
	}
	if _, err := first.Exec(ctx, "insert into widgets values (2)"); err != nil {
		t.Fatalf("write the first clone: %v", err)
	}
	var count int
	if err := second.QueryRow(ctx, "select count(*) from widgets").Scan(&count); err != nil {
		t.Fatalf("read the second clone: %v", err)
	}
	if count != 1 {
		t.Fatalf("the second clone holds %d widgets, want the template's 1: clones share a database", count)
	}
}

func TestATemplateMigratesOnceAndItsMainDropsItAndItsClones(t *testing.T) {
	t.Parallel()
	// Server skips this test, not only its subtest, when there is no server to run on.
	admin := Pool(t, Server(t))
	ctx := context.Background()
	var mu sync.Mutex
	migrations := 0
	lifecycle := &Template{Prefix: "pgtest_lifecycle", Migrate: func(context.Context, *pgxpool.Pool) error {
		mu.Lock()
		defer mu.Unlock()
		migrations++
		return nil
	}}
	var names []string
	code := lifecycle.Main(func() int {
		if !t.Run("clones", func(t *testing.T) {
			for range 3 {
				var name string
				if err := Pool(t, lifecycle.Clone(t)).QueryRow(ctx, "select current_database()").Scan(&name); err != nil {
					t.Fatal(err)
				}
				names = append(names, name)
			}
		}) {
			return 1
		}
		return 0
	})
	if code != 0 {
		t.Fatalf("the template's Main returned %d", code)
	}
	if migrations != 1 {
		t.Fatalf("three clones ran the migration %d times, want once", migrations)
	}
	names = append(names, lifecycle.name)
	var left []string
	if err := admin.QueryRow(ctx, "select coalesce(array_agg(datname), '{}') from pg_database where datname = any($1)", names).Scan(&left); err != nil {
		t.Fatal(err)
	}
	if len(left) != 0 {
		t.Fatalf("the databases %v outlived the Main that made them", left)
	}
}

// Not parallel: it measures the write-ahead log the server writes while it makes two databases, and
// the package's parallel tests wait while it runs. Other clients of a shared server only add to the
// log, so one attempt under the bound proves the copies wrote little.
func TestADatabaseIsAFileCopy(t *testing.T) {
	ctx := context.Background()
	admin := Pool(t, Server(t))
	var least int64 = -1
	for range 3 {
		var before string
		if err := admin.QueryRow(ctx, "select pg_current_wal_insert_lsn()::text").Scan(&before); err != nil {
			t.Fatal(err)
		}
		widgets.Clone(t)
		Database(t, "pgtest_walcount")
		var written int64
		if err := admin.QueryRow(ctx, "select pg_wal_lsn_diff(pg_current_wal_insert_lsn(), $1::pg_lsn)::bigint", before).Scan(&written); err != nil {
			t.Fatal(err)
		}
		if least < 0 || written < least {
			least = written
		}
		// A copy through the log writes every page of its source: 4.4 MB for template1 alone.
		if written <= 2<<20 {
			return
		}
	}
	t.Fatalf("making a clone and an empty database wrote at least %d bytes of log in each of 3 attempts, more than a file copy writes", least)
}

func TestADropEndsBeforeItsTestsAlarm(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 16, 6, 0, 0, 0, time.UTC)
	for _, row := range []struct {
		name        string
		deadline    time.Time
		hasDeadline bool
		want        time.Time
	}{
		{"a deadline ten minutes away", now.Add(10 * time.Minute), true, now.Add(10*time.Minute - dropMargin)},
		{"a deadline closer than the margin", now.Add(time.Second), true, now.Add(time.Second)},
		{"no deadline", time.Time{}, false, now.Add(dropBound)},
	} {
		if got := dropEnd(now, row.deadline, row.hasDeadline); !got.Equal(row.want) {
			t.Errorf("%s: the drop ends at %s, want %s", row.name, got, row.want)
		}
	}
}

func TestTheTemplateDropEndsBeforeCmdGoKillsTheBinary(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 12, 16, 6, 0, 0, 0, time.UTC)
	now := start.Add(9 * time.Minute)
	if got, want := templateDropEnd(start, 10*time.Minute, now), start.Add(10*time.Minute+time.Minute-dropMargin); !got.Equal(want) {
		t.Errorf("under -timeout 10m the template's drop ends at %s, want %s", got, want)
	}
	if got, want := templateDropEnd(start, 0, now), now.Add(dropBound); !got.Equal(want) {
		t.Errorf("under -timeout 0 the template's drop ends at %s, want %s", got, want)
	}
}

func TestADatabaseIsDroppedWhenItsTestEnds(t *testing.T) {
	t.Parallel()
	// Server skips this test, not only its subtest, when there is no server to run on.
	admin := Pool(t, Server(t))
	var names []string
	t.Run("holder", func(t *testing.T) {
		for _, databaseURL := range []string{Database(t, "pgtest_dropped"), widgets.Clone(t)} {
			pool := Pool(t, databaseURL)
			var name string
			if err := pool.QueryRow(context.Background(), "select current_database()").Scan(&name); err != nil {
				t.Fatal(err)
			}
			names = append(names, name)
		}
	})
	if len(names) != 2 {
		t.Fatalf("the holder made %d databases, want 2", len(names))
	}
	var left int
	if err := admin.QueryRow(context.Background(), "select count(*) from pg_database where datname = any($1)", names).Scan(&left); err != nil {
		t.Fatal(err)
	}
	if left != 0 {
		t.Fatalf("%d of the databases %v outlived the test that made them", left, names)
	}
}

func TestACloneOutsideItsTemplatesMainFailsItsTest(t *testing.T) {
	t.Parallel()
	stray := &Template{Prefix: "pgtest_stray", Migrate: widgets.Migrate}
	recorder := &fatalRecorder{TB: t}
	var done sync.WaitGroup
	done.Go(func() { stray.Clone(recorder) })
	done.Wait()
	if recorder.message == "" {
		t.Fatal("a Template whose Main is not running handed out a clone, whose template nothing would drop")
	}
}

func TestTheServerVariableIsRequiredUnderBazel(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name      string
		env       map[string]string
		wantDSN   string
		wantFatal bool
		wantSkip  bool
	}{
		{name: "set", env: map[string]string{DSNVariable: "postgres://127.0.0.1/postgres"}, wantDSN: "postgres://127.0.0.1/postgres"},
		{name: "unset under go test", env: map[string]string{}, wantSkip: true},
		{name: "unset under bazel test", env: map[string]string{"TEST_TARGET": "//packages/github/internal/pgtest:pgtest_test"}, wantFatal: true},
	} {
		dsn, problem, fatal := serverURL(func(key string) (string, bool) { value, ok := row.env[key]; return value, ok })
		if dsn != row.wantDSN || fatal != row.wantFatal || (problem != "") != (row.wantSkip || row.wantFatal) {
			t.Errorf("%s: serverURL = %q, problem %q, fatal %v", row.name, dsn, problem, fatal)
		}
		if problem != "" && !strings.Contains(problem, DSNVariable) {
			t.Errorf("%s: the problem does not name %s: %q", row.name, DSNVariable, problem)
		}
	}
}

// fatalRecorder keeps the first fatal message and ends the goroutine, as a test's Fatal does,
// without failing the test it wraps.
type fatalRecorder struct {
	testing.TB
	message string
}

func (r *fatalRecorder) Helper() {}

func (r *fatalRecorder) Fatal(args ...any) { r.stop(fmt.Sprint(args...)) }

func (r *fatalRecorder) Fatalf(format string, args ...any) { r.stop(fmt.Sprintf(format, args...)) }

func (r *fatalRecorder) stop(message string) {
	r.message = message
	runtime.Goexit()
}
