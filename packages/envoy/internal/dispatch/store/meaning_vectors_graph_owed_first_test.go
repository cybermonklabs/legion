package store

import (
	"context"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/pgmigrate"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/lockwaittest"
)

type indexGoesFirst struct {
	name, index string
	owe         func(t *testing.T, ctx context.Context, s *Store)
	age         func(t *testing.T, ctx context.Context, s *Store, fake *clocktest.Fake, to time.Duration)
	since       func(t *testing.T, ctx context.Context, s *Store, ago time.Duration)
	build       func(t *testing.T, ctx context.Context, s *Store)
}

func oweIndexFor(t *testing.T, ctx context.Context, s *Store, ago time.Duration) {
	t.Helper()
	if _, err := s.Pool.Exec(ctx, `update schema_migrations set applied_at = now() - $1::interval where version = 29991231000011`, ago); err != nil {
		t.Fatal(err)
	}
}

func missSearchIndexFor(t *testing.T, _ context.Context, s *Store, ago time.Duration) {
	t.Helper()
	missing := s.missingSince()
	missing.mu.Lock()
	defer missing.mu.Unlock()
	missing.first = map[string]time.Time{"search_items_kind_written_at": s.clk().Now().Add(-ago)}
}

func indexesThatGoFirst() []indexGoesFirst {
	return []indexGoesFirst{
		{"an owed index", "public.ib_t_k", func(t *testing.T, ctx context.Context, s *Store) {
			t.Helper()
			if err := s.Migrate(ctx); err != nil {
				t.Fatalf("migrate the extra set, recording ib_t_k owed: %v", err)
			}
		}, func(t *testing.T, ctx context.Context, s *Store, _ *clocktest.Fake, to time.Duration) {
			t.Helper()
			oweIndexFor(t, ctx, s, to)
		}, oweIndexFor, func(t *testing.T, ctx context.Context, s *Store) {
			t.Helper()
			if built, err := s.BuildOwedIndexes(ctx, nil, nil); err != nil || !slices.Equal(built, publicIndexes("ib_t_k")) {
				t.Fatalf("the owed index build after the pass built %v and answered %v, want ib_t_k", built, err)
			}
		}},
		{"a missing search index", "search_items_kind_written_at", func(t *testing.T, ctx context.Context, s *Store) {
			t.Helper()
			if _, err := s.Pool.Exec(ctx, `drop index search_items_kind_written_at`); err != nil {
				t.Fatal(err)
			}
		}, func(t *testing.T, _ context.Context, _ *Store, fake *clocktest.Fake, to time.Duration) {
			t.Helper()
			fake.Set(time.Unix(0, 0).UTC().Add(to))
		}, missSearchIndexFor, func(t *testing.T, ctx context.Context, s *Store) {
			t.Helper()
			requireTheSearchBuildBuilds(t, ctx, s)
		}},
	}
}

func openOwedFirstStore(t *testing.T, ctx context.Context) *Store {
	t.Helper()
	s := openTestStore(t)
	readyMeaningFill(t, ctx, s)
	if _, err := s.BuildSearchIndexes(ctx); err != nil {
		t.Fatalf("build the search indexes the fixture lacks: %v", err)
	}
	set, err := extendedMigrations(fstest.MapFS{
		"29991231000010_ib_t.up.sql":   {Data: []byte("create table ib_t (k integer); insert into ib_t select generate_series(1, 100)")},
		"29991231000011_ib_t_k.up.sql": {Data: markedBuildText("ib_t_k", "ib_t (k)")},
	})
	if err != nil {
		t.Fatal(err)
	}
	s.migrations = set
	s.markedBuildBytes = func(context.Context, pgmigrate.Querier, string) (int64, error) { return math.MaxInt64, nil }
	return s
}

func requireThePassDefersTo(t *testing.T, index string, built []string, err error, want ...string) {
	t.Helper()
	if !errors.Is(err, ErrIndexBuildDeferred) || !strings.Contains(err.Error(), index) || !slices.Equal(built, want) {
		t.Fatalf("the pass built %q and answered %v, want %q and ErrIndexBuildDeferred naming %s", built, err, want, index)
	}
}

// TestAGraphPassStopsForAnIndexThatComesToBeOwedWhileItRuns: a pass has two graphs to build, one at
// a time. While the first builds, held by a writer of its table, a migration records an index owed,
// or a search index goes missing, and by the graph's end that has been so for seven hours, past the
// limit. The pass lets the first graph end, starts no second and answers ErrIndexBuildDeferred
// naming the index. That index's own build then finds every key free and builds it, and the next
// pass builds the second graph.
func TestAGraphPassStopsForAnIndexThatComesToBeOwedWhileItRuns(t *testing.T) {
	t.Parallel()
	for _, row := range indexesThatGoFirst() {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			s := openOwedFirstStore(t, ctx)
			first := graphTestBuild(t, ctx, s, "gb_first", 200, 130, "")
			second := graphTestBuild(t, ctx, s, "gb_second", 200, 65, "")
			budget := GraphBuildBudget{OwedFirst: 6 * time.Hour}

			writer := connectForTest(t, ctx, s)
			if _, err := writer.Exec(ctx, `begin; insert into gb_first values (array[1, 2, 3]::vector(3), 'a')`); err != nil {
				t.Fatal(err)
			}
			type answer struct {
				built []string
				err   error
			}
			done := make(chan answer, 1)
			go func() {
				built, err := s.runMeaningGraphBuilds(ctx, budget, awaiting(first, second))
				done <- answer{built, err}
			}()
			testwait.UntilBeforeAnswer(t, "the first graph's build to wait for the writer", "the pass", done, func() (struct{}, bool) {
				var waiting bool
				err := s.Pool.QueryRow(ctx, `select exists (select from pg_stat_activity a where a.datname = current_database()
					and a.query ilike 'create index concurrently%gb_first_graph%' and a.`+lockwaittest.WaitingOn("virtualxid")+`)`).Scan(&waiting)
				return struct{}{}, err == nil && waiting
			})
			row.owe(t, ctx, s)
			row.since(t, ctx, s, 7*time.Hour)
			if _, err := writer.Exec(ctx, `rollback`); err != nil {
				t.Fatal(err)
			}
			got := testwait.Receive(t, "the pass once the writer ended", done)
			requireThePassDefersTo(t, row.index, got.built, got.err, first.Index.Index)
			if oid, _ := graphIndex(t, ctx, s, second); oid != 0 {
				t.Fatalf("the pass made %s while %s waits to be built", second.Index.Index, row.index)
			}
			row.build(t, ctx, s)
			if built, err := s.runMeaningGraphBuilds(ctx, budget, awaiting(first, second)); err != nil || !slices.Equal(built, []string{second.Index.Index}) {
				t.Fatalf("the pass once %s was built built %q and answered %v, want %s", row.index, built, err, second.Index.Index)
			}
		})
	}
}

// TestAnIndexThatNeverBuildsLetsEachPassBuildOneGraph: an index has been owed or missing for seven
// hours and is never built, and three graphs wait. Each pass builds one of them and then stops for
// the index, so three passes build the three. The same holds with a graph that always fails, which
// each pass starts first: a failed graph does not count as built, and the pass answers its failure.
func TestAnIndexThatNeverBuildsLetsEachPassBuildOneGraph(t *testing.T) {
	t.Parallel()
	for _, row := range indexesThatGoFirst() {
		for _, fails := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, a graph that always fails %t", row.name, fails), func(t *testing.T) {
				t.Parallel()
				ctx := testwait.Context(t)
				s := openOwedFirstStore(t, ctx)
				var graphs []MeaningGraphBuild
				if fails {
					broken := graphTestBuild(t, ctx, s, "gb_broken", 10, 250, "")
					broken.Index.Definition = "using hnsw (v no_such_ops)"
					graphs = append(graphs, broken)
				}
				waiting := []MeaningGraphBuild{
					graphTestBuild(t, ctx, s, "gb_one", 200, 200, ""),
					graphTestBuild(t, ctx, s, "gb_two", 200, 130, ""),
					graphTestBuild(t, ctx, s, "gb_three", 200, 65, ""),
				}
				graphs = append(graphs, waiting...)
				row.owe(t, ctx, s)
				row.since(t, ctx, s, 7*time.Hour)
				for i, next := range waiting {
					built, err := s.runMeaningGraphBuilds(ctx, GraphBuildBudget{OwedFirst: 6 * time.Hour}, awaiting(graphs...))
					switch {
					case !slices.Equal(built, []string{next.Index.Index}):
						t.Fatalf("pass %d built %q and answered %v, want %s alone", i+1, built, err, next.Index.Index)
					case fails:
						if err == nil || errors.Is(err, ErrIndexBuildDeferred) || !strings.Contains(err.Error(), "gb_broken_graph") {
							t.Errorf("pass %d answered %v, want the failure of gb_broken_graph alone", i+1, err)
						}
					case i < len(waiting)-1:
						requireThePassDefersTo(t, row.index, built, err, next.Index.Index)
					case err != nil:
						t.Errorf("the last pass answered %v, want no error with no graph left", err)
					}
				}
			})
		}
	}
}

// TestAGraphPassStopsForAnIndexThatComesToBeOwedBeforeItsFirstGraph: an index comes to be owed or
// missing after the pass has read that none is, while it lists its graphs. The pass builds no graph
// and answers ErrIndexBuildDeferred naming the index.
func TestAGraphPassStopsForAnIndexThatComesToBeOwedBeforeItsFirstGraph(t *testing.T) {
	t.Parallel()
	for _, row := range indexesThatGoFirst() {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			s := openOwedFirstStore(t, ctx)
			graph := graphTestBuild(t, ctx, s, "gb_next", 200, 65, "")
			built, err := s.runMeaningGraphBuilds(ctx, GraphBuildBudget{OwedFirst: 6 * time.Hour}, func(context.Context, *pgx.Conn) ([]MeaningGraphBuild, error) {
				row.owe(t, ctx, s)
				return []MeaningGraphBuild{graph}, nil
			})
			requireThePassDefersTo(t, row.index, built, err)
		})
	}
}

// TestAGraphPassReadsWhatIsOwedBeforeItTakesItsKey: while another session holds the graph pass's
// key, a pass that finds an index owed or missing names that index, so it has not tried the key. Had
// it taken the key first, that index's own build could find it held and wait for its next round. The
// control has nothing owed: the pass answers that the key is held.
func TestAGraphPassReadsWhatIsOwedBeforeItTakesItsKey(t *testing.T) {
	t.Parallel()
	for _, row := range indexesThatGoFirst() {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			s := openOwedFirstStore(t, ctx)
			graph := graphTestBuild(t, ctx, s, "gb_key", 200, 65, "")
			holder := connectForTest(t, ctx, s)
			if _, err := holder.Exec(ctx, `select pg_advisory_lock($1)`, meaningVectorsIndexLockKey); err != nil {
				t.Fatal(err)
			}
			budget := GraphBuildBudget{OwedFirst: 6 * time.Hour}
			if built, err := s.runMeaningGraphBuilds(ctx, budget, awaiting(graph)); !errors.Is(err, ErrMeaningVectorIndexBuildHeld) || len(built) != 0 {
				t.Fatalf("control: with nothing owed the pass built %q and answered %v, want nothing and ErrMeaningVectorIndexBuildHeld", built, err)
			}
			row.owe(t, ctx, s)
			built, err := s.runMeaningGraphBuilds(ctx, budget, awaiting(graph))
			requireThePassDefersTo(t, row.index, built, err)
		})
	}
}

// TestAnIndexOwedPastTheLimitHoldsNoGraphBack: with an index owed or missing from the start, a pass
// prepares and builds nothing, also an hour before the limit. From the limit on the pass builds its
// graph though the index is still not built, so one that never builds does not stop the graphs.
// Once every index stands, a search index that goes missing again has the whole limit again.
func TestAnIndexOwedPastTheLimitHoldsNoGraphBack(t *testing.T) {
	t.Parallel()
	const limit = 6 * time.Hour
	for _, row := range indexesThatGoFirst() {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			s := openOwedFirstStore(t, ctx)
			fake := clocktest.New(time.Unix(0, 0).UTC())
			row.owe(t, ctx, s)
			late := graphTestBuild(t, ctx, s, "gb_late", 200, 65, "")
			again := graphTestBuild(t, ctx, s, "gb_again", 200, 65, "")
			s.locking.Clock = fake
			prepared := 0
			pass := func(graph MeaningGraphBuild) ([]string, error) {
				return s.runMeaningGraphBuilds(ctx, GraphBuildBudget{OwedFirst: limit}, func(context.Context, *pgx.Conn) ([]MeaningGraphBuild, error) {
					prepared++
					return []MeaningGraphBuild{graph}, nil
				})
			}
			for _, age := range []time.Duration{0, limit - time.Hour} {
				row.age(t, ctx, s, fake, age)
				built, err := pass(late)
				requireThePassDefersTo(t, row.index, built, err)
			}
			if prepared != 0 {
				t.Errorf("the passes that had to wait prepared their graphs %d times, want 0", prepared)
			}
			row.age(t, ctx, s, fake, limit)
			if built, err := pass(late); err != nil || !slices.Equal(built, []string{late.Index.Index}) {
				t.Fatalf("at the limit the pass built %q and answered %v, want %s", built, err, late.Index.Index)
			}
			if row.index != "search_items_kind_written_at" {
				return
			}
			row.build(t, ctx, s)
			if built, err := pass(late); err != nil || len(built) != 0 {
				t.Fatalf("a pass with every index built and its graph standing built %q and answered %v, want nothing", built, err)
			}
			row.owe(t, ctx, s)
			built, err := pass(again)
			requireThePassDefersTo(t, row.index, built, err)
		})
	}
}

// TestEachMissingSearchIndexHasItsOwnLimit: two search indexes go missing six hours apart. When the
// first has reached the limit, a pass still stops for the second and names it alone. The second is
// there for one pass and then goes missing again, so it has the whole limit again. Once both are
// past the limit, a pass builds one graph and then stops for both. A copy of the store on other
// bounds knows the same times: it stops for the same index, and what it sees counts for the store.
func TestEachMissingSearchIndexHasItsOwnLimit(t *testing.T) {
	t.Parallel()
	const limit, first, second = 6 * time.Hour, "search_items_kind_written_at", "search_items_project_kind_written_at"
	ctx := testwait.Context(t)
	s := openOwedFirstStore(t, ctx)
	waiting := []MeaningGraphBuild{graphTestBuild(t, ctx, s, "gb_one", 200, 130, ""), graphTestBuild(t, ctx, s, "gb_two", 200, 65, "")}
	began := time.Unix(0, 0).UTC()
	fake := clocktest.New(began)
	s.locking.Clock = fake
	at := func(age time.Duration) { fake.Set(began.Add(age)) }
	takeAway := func(index string) {
		t.Helper()
		execFixture(t, ctx, s, "take a search index away", `alter index `+index+` rename to `+index+`_away`)
	}
	pass := func(on *Store, graphs ...MeaningGraphBuild) ([]string, error) {
		return on.runMeaningGraphBuilds(ctx, GraphBuildBudget{OwedFirst: limit}, awaiting(graphs...))
	}
	other := s.onBounds(fake, time.Minute, time.Minute)
	defersToTheSecondAlone := func() {
		t.Helper()
		for _, on := range []*Store{s, other} {
			built, err := pass(on, waiting...)
			requireThePassDefersTo(t, second, built, err)
			if strings.Contains(err.Error(), first) {
				t.Fatalf("the pass answered %v, want it to name %s alone, because %s is past the limit", err, second, first)
			}
		}
	}

	takeAway(first)
	built, err := pass(s, waiting...)
	requireThePassDefersTo(t, first, built, err)
	at(limit)
	takeAway(second)
	defersToTheSecondAlone()
	at(2*limit - time.Minute)
	defersToTheSecondAlone()
	execFixture(t, ctx, s, "bring the second search index back", `alter index `+second+`_away rename to `+second)
	if built, err := pass(other); err != nil || len(built) != 0 {
		t.Fatalf("with %s alone missing and past the limit a pass with no graph built %q and answered %v, want nothing", first, built, err)
	}
	at(2 * limit)
	takeAway(second)
	defersToTheSecondAlone()
	at(3 * limit)
	built, err = pass(s, waiting...)
	for _, index := range []string{first, second} {
		requireThePassDefersTo(t, index, built, err, waiting[0].Index.Index)
	}
}
