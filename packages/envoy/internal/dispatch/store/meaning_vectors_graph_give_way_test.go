//go:build testhooks

package store

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/multitracer"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/testwait"
)

// TestAMigrationCancelsTheGraphInItsWayAndNoOther: two graphs of two partitions build at once,
// each in its last wait, behind a snapshot that a session of the test's own holds, and a third waits
// for their memory. A migration of the first graph's table applies inside the runner's bounds. That
// build alone ends, the third does not start in the memory it freed, and the second turns valid once
// the snapshot goes. The next pass builds the other two.
func TestAMigrationCancelsTheGraphInItsWayAndNoOther(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database := openTestStore(t)
	readyMeaningFill(t, ctx, database)
	inTheWay := graphTestBuild(t, ctx, database, "gw_in_the_way", 20, 450, "")
	beside := graphTestBuild(t, ctx, database, "gw_beside", 20, 400, "")
	waiting := graphTestBuild(t, ctx, database, "gw_waiting", 20, 200, "")
	budget := GraphBuildBudget{MemoryBytes: 1000 << 20, CPUs: 2, lockTimeout: time.Minute}
	pass := func() ([]string, error) {
		return database.runMeaningGraphBuilds(ctx, budget, awaiting(inTheWay, beside, waiting))
	}
	release, _ := holdSnapshot(t, database)
	type answer struct {
		built []string
		err   error
	}
	answered := make(chan answer, 1)
	go func() {
		built, err := pass()
		answered <- answer{built, err}
	}()
	awaitIndexBuildPhase(t, database, inTheWay.Index.Index, "waiting for old snapshots")
	awaitIndexBuildPhase(t, database, beside.Index.Index, "waiting for old snapshots")
	migrateBesideOtherTask(t, database, "alter table gw_in_the_way add column give_way_test integer")
	if err := release(); err != nil {
		t.Fatal(err)
	}
	got := testwait.Receive(t, "the pass to end after the give-way", answered)
	if !errors.Is(got.err, ErrIndexBuildGaveWay) || !slices.Equal(got.built, []string{beside.Index.Index}) {
		t.Fatalf("the pass built %v and answered %v, want %s built and the give-way", got.built, got.err, beside.Index.Index)
	}
	if oid, _ := graphIndex(t, ctx, database, waiting); oid != 0 {
		t.Errorf("%s started after a graph of its pass gave way", waiting.Index.Index)
	}
	trace := &tracedStatements{}
	gate := newOwedBoundaryGate(func(query pgx.TraceQueryStartData) bool {
		return slices.Contains(query.Args, any("450MB"))
	})
	defer gate.open()
	retry := storeWithPool(t, database.Pool.Config().ConnString(), func(config *pgxpool.Config) {
		config.ConnConfig.Tracer = multitracer.New(trace, gate)
	})
	want := []string{inTheWay.Index.Index, waiting.Index.Index}
	secondFinished := make(chan struct{})
	retryCtx := context.WithValue(ctx, graphTestRetryResultKey{}, secondFinished)
	retried := make(chan answer, 1)
	go func() {
		built, err := retry.runMeaningGraphBuilds(retryCtx, budget, awaiting(inTheWay, beside, waiting))
		retried <- answer{built, err}
	}()
	testwait.Receive(t, "the retry of the first graph to reach its hold", gate.arrived)
	testwait.Receive(t, "the retry to consume the second graph's completion", secondFinished)
	gate.open()
	result := testwait.Receive(t, "both retried graph builds to return", retried)
	built, err := result.built, result.err
	t.Logf("forced graph completion order: %v", built)
	slices.Sort(built)
	if err != nil || !slices.Equal(built, want) {
		t.Fatalf("the next pass built %v and answered %v, want %s and %s", built, err, inTheWay.Index.Index, waiting.Index.Index)
	}
	// Each launch records its first try synchronously, before scheduling its worker.
	statements, _ := trace.take()
	var started []string
	for _, statement := range statements {
		if strings.Contains(statement.SQL, "insert into public.index_build_declarations") && len(statement.Args) == 2 {
			name, ok := statement.Args[1].(string)
			if !ok {
				t.Fatalf("the next pass's graph declaration name has type %T, want string", statement.Args[1])
			}
			started = append(started, name)
		}
	}
	if !slices.Equal(started, want) {
		t.Fatalf("the next pass started %v, want %v in that order", started, want)
	}
}

// TestNoGraphStartsAfterAGraphOfItsPassGaveWay: the pass is held in the launch of its second graph
// while a migration cancels its first, so it has not yet read that give-way when the launch goes on:
// once where the second graph stands built, so the pass goes on to launch the third, once as the
// launch writes the second graph's row, before its build, and once after the launch, as the second
// build's session takes its settings, before its statement. None starts another build, the third
// graph gets no row, and the pass answers the give-way.
func TestNoGraphStartsAfterAGraphOfItsPassGaveWay(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		built bool
		at    func(second MeaningGraphBuild) func(pgx.TraceQueryStartData) bool
	}{
		{"between two launches", true, func(second MeaningGraphBuild) func(pgx.TraceQueryStartData) bool {
			return func(query pgx.TraceQueryStartData) bool {
				return strings.Contains(query.SQL, "from public.meaning_vectors_fill where singleton") && slices.Contains(query.Args, any(second.Partition))
			}
		}},
		{"between a launch and its build", false, func(second MeaningGraphBuild) func(pgx.TraceQueryStartData) bool {
			return func(query pgx.TraceQueryStartData) bool {
				return strings.Contains(query.SQL, "insert into public.index_build_declarations") && slices.Contains(query.Args, any(second.Index.Index))
			}
		}},
		{"between a launch and its statement", false, func(MeaningGraphBuild) func(pgx.TraceQueryStartData) bool {
			return func(query pgx.TraceQueryStartData) bool { return slices.Contains(query.Args, any("300MB")) }
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			database := openTestStore(t)
			readyMeaningFill(t, ctx, database)
			first := graphTestBuild(t, ctx, database, "gw_first", 20, 450, "")
			second := graphTestBuild(t, ctx, database, "gw_second", 20, 300, "")
			third := graphTestBuild(t, ctx, database, "gw_third", 20, 200, "")
			budget := GraphBuildBudget{MemoryBytes: 800 << 20, CPUs: 3, lockTimeout: time.Minute}
			if row.built {
				if built, err := database.runMeaningGraphBuilds(ctx, budget, awaiting(second)); err != nil || len(built) != 1 {
					t.Fatalf("build %s before the pass: %v, %v", second.Index.Index, built, err)
				}
			}
			before, _ := graphIndex(t, ctx, database, second)
			gate := newOwedBoundaryGate(row.at(second))
			defer gate.open()
			held := storeWithPool(t, database.Pool.Config().ConnString(), func(config *pgxpool.Config) {
				config.MaxConns, config.ConnConfig.Tracer = 12, gate
			})
			release, _ := holdSnapshot(t, database)
			type answer struct {
				built []string
				err   error
			}
			answered := make(chan answer, 1)
			go func() {
				built, err := held.runMeaningGraphBuilds(ctx, budget, awaiting(first, second, third))
				answered <- answer{built, err}
			}()
			testwait.Receive(t, "the second graph's launch to reach its hold", gate.arrived)
			pid := awaitIndexBuildPhase(t, database, first.Index.Index, "waiting for old snapshots")
			migrateBesideOtherTask(t, database, "alter table gw_first add column give_way_test integer")
			waitForGoneBackend(t, database, pid, "the first graph's session has not ended")
			if err := release(); err != nil {
				t.Fatal(err)
			}
			gate.open()
			got := testwait.Receive(t, "the pass to end after the give-way", answered)
			if !errors.Is(got.err, ErrIndexBuildGaveWay) || !ReadSQLState(got.err).Is(pgerrcode.QueryCanceled) || len(got.built) != 0 {
				t.Errorf("the pass built %v and answered %v, want nothing built and the give-way with SQLSTATE 57014", got.built, got.err)
			}
			if after, _ := graphIndex(t, ctx, database, second); after != before {
				t.Errorf("%s is index %d after the give-way, want it as it was, %d", second.Index.Index, after, before)
			}
			if oid, _ := graphIndex(t, ctx, database, third); oid != 0 {
				t.Errorf("%s was built after a graph of its pass gave way", third.Index.Index)
			}
			firstTryRow(t, database, second.Index.Index)
			requireNoFirstTry(t, database, third.Index.Index)
			want := []string{first.Index.Index, second.Index.Index, third.Index.Index}
			if row.built {
				want = []string{first.Index.Index, third.Index.Index}
			}
			built, err := database.runMeaningGraphBuilds(ctx, budget, awaiting(first, second, third))
			slices.Sort(built)
			if err != nil || !slices.Equal(built, want) {
				t.Errorf("the next pass built %v and answered %v, want %v", built, err, want)
			}
		})
	}
}

// TestTheGraphPassCoordinatorGivesWay: the pass's coordinator holds a partition's lock while it
// marks the partition's repeats and while it analyzes it, both before the partition's first graph.
// Each is held at its work here by a function that sleeps. A migration of meaning_vectors applies
// inside the runner's bounds, and the pass answers the give-way with no graph started. Once the
// function no longer sleeps, the next pass builds the partition's graphs.
func TestTheGraphPassCoordinatorGivesWay(t *testing.T) {
	t.Parallel()
	const sleeps, passes = `create or replace function give_way_step(k text) returns text language plpgsql immutable
		as $$ begin perform pg_catalog.pg_sleep(60); return k; end $$`,
		`create or replace function give_way_step(k text) returns text language sql immutable as $$ select k $$`
	for _, step := range []struct {
		name, statement string
		partition       func(*testing.T, context.Context) (*Store, string)
	}{
		{"while it marks repeats", "%meaning_vectors_set_repeats%", func(t *testing.T, ctx context.Context) (*Store, string) {
			database := textRepeatFixture(t)
			otherTaskExec(t, database, passes)
			otherTaskExec(t, database, `create function give_way_mark() returns trigger language plpgsql
				as $$ begin perform give_way_step(new.id); return new; end $$`)
			otherTaskExec(t, database, `create trigger give_way_mark before update on meaning_vectors_p_labl
				for each row execute function give_way_mark()`)
			return database, "meaning_vectors_p_labl"
		}},
		{"while it analyzes", "analyze %", func(t *testing.T, ctx context.Context) (*Store, string) {
			database := openLabelTestStore(t)
			issue, _ := MeaningGraphKindOf("issue")
			partition := residencyPartition(t, database, "MVANL", map[string]int{"issue": int(issue.ExactBound) + 100})
			otherTaskExec(t, database, passes)
			otherTaskExec(t, database, "create index give_way_analyzed on "+partition+" (give_way_step(kind))")
			return database, partition
		}},
	} {
		t.Run(step.name, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			database, partition := step.partition(t, ctx)
			readyMeaningFill(t, ctx, database)
			otherTaskExec(t, database, sleeps)
			answered := make(chan error, 1)
			go func() {
				_, err := database.BuildMeaningVectorIndexes(ctx, GraphBuildBudget{})
				answered <- err
			}()
			testwait.UntilBeforeAnswer(t, "the coordinator to hold "+partition+" in its step", "BuildMeaningVectorIndexes", answered, func() (bool, bool) {
				var holds bool
				if err := database.Pool.QueryRow(ctx, `select exists (select from pg_stat_activity a join pg_locks l on l.pid = a.pid
					where a.datname = current_database() and a.application_name = $1 and a.query ilike $2 and a.wait_event = 'PgSleep'
					and l.relation = to_regclass($3) and l.granted)`, IndexBuildApplication, step.statement, "public."+partition).Scan(&holds); err != nil {
					t.Fatal(err)
				}
				return holds, holds
			})
			migrateBesideOtherTask(t, database, "alter table meaning_vectors add column give_way_test integer")
			if err := testwait.Receive(t, "the pass to give way", answered); !errors.Is(err, ErrIndexBuildGaveWay) || !ReadSQLState(err).Is(pgerrcode.QueryCanceled) {
				t.Fatalf("the pass whose coordinator a migration cancelled answered %v, want the give-way with SQLSTATE 57014", err)
			}
			var graphs int
			if err := database.Pool.QueryRow(ctx, `select count(*) from pg_index i join pg_class x on x.oid = i.indexrelid join pg_am a on a.oid = x.relam
				where i.indrelid = to_regclass($1) and a.amname = 'hnsw'`, "public."+partition).Scan(&graphs); err != nil || graphs != 0 {
				t.Fatalf("%s has %d graphs after its coordinator gave way (%v), want none started", partition, graphs, err)
			}
			otherTaskExec(t, database, passes)
			otherTaskExec(t, database, "truncate "+partition)
			built, err := database.BuildMeaningVectorIndexes(ctx, GraphBuildBudget{})
			if err != nil {
				t.Fatalf("the next pass: %v", err)
			}
			for _, kind := range MeaningGraphKinds {
				if graph := MeaningGraphName(partition, kind.Key); !slices.Contains(built, graph) {
					t.Errorf("the next pass built %v, want %s among them", built, graph)
				}
			}
		})
	}
}

// TestOnlyAnEarlyCancelOfTheCoordinatorIsAGiveWay: a plain statement of the coordinator that ends in
// SQLSTATE 57014 before the statement_timeout in force gave way to the session that cancelled it. One
// that ends at that bound, the session's own or one that its transaction set, did not, nor did one
// that ends in another error.
func TestOnlyAnEarlyCancelOfTheCoordinatorIsAGiveWay(t *testing.T) {
	t.Parallel()
	const bound = 100 * time.Millisecond
	database := openTestStore(t)
	for _, row := range []struct {
		name, session string
		bound         time.Duration
		run           func(context.Context, *pgx.Conn) error
		state         string
		cancelled     bool
	}{
		{"cancelled with no bound", "set statement_timeout = 0", 0, sleepFor(""), pgerrcode.QueryCanceled, true},
		{"cancelled before the session's bound", "set statement_timeout = '10min'", 0, sleepFor(""), pgerrcode.QueryCanceled, true},
		{"cancelled before its transaction's bound", "set statement_timeout = 0", 10 * time.Minute, sleepFor("10min"), pgerrcode.QueryCanceled, true},
		{"at the session's bound", fmt.Sprintf("set statement_timeout = %d", bound.Milliseconds()), 0, sleepFor(""), pgerrcode.QueryCanceled, false},
		{"at its transaction's bound", "set statement_timeout = 0", bound, sleepFor(fmt.Sprint(bound.Milliseconds())), pgerrcode.QueryCanceled, false},
		{"another error", "set statement_timeout = 0", 0, func(ctx context.Context, conn *pgx.Conn) error {
			_, err := conn.Exec(ctx, "select 1 / 0")
			return err
		}, pgerrcode.DivisionByZero, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			conn := connectForTest(t, ctx, database)
			otherTaskConnExec(t, conn, row.session)
			answered := make(chan error, 1)
			go func() {
				answered <- coordinatorStatement(ctx, conn, row.bound, func() error { return row.run(ctx, conn) })
			}()
			if row.cancelled {
				testwait.UntilBeforeAnswer(t, "the statement to sleep", "coordinatorStatement", answered, func() (bool, bool) {
					var cancelled bool
					if err := database.Pool.QueryRow(ctx, `select coalesce((select pg_cancel_backend(pid) from pg_stat_activity
						where pid = $1 and wait_event = 'PgSleep'), false)`, conn.PgConn().PID()).Scan(&cancelled); err != nil {
						t.Fatal(err)
					}
					return cancelled, cancelled
				})
			}
			err := testwait.Receive(t, "the statement to end", answered)
			if !ReadSQLState(err).Is(row.state) || errors.Is(err, ErrIndexBuildGaveWay) != row.cancelled {
				t.Fatalf("the statement answered %v, want SQLSTATE %s, and the give-way %t", err, row.state, row.cancelled)
			}
		})
	}
}

func sleepFor(localBound string) func(context.Context, *pgx.Conn) error {
	return func(ctx context.Context, conn *pgx.Conn) error {
		return pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
			if localBound != "" {
				if _, err := tx.Exec(ctx, "select set_config('statement_timeout', $1, true)", localBound); err != nil {
					return err
				}
			}
			_, err := tx.Exec(ctx, "select pg_sleep(60)")
			return err
		})
	}
}
