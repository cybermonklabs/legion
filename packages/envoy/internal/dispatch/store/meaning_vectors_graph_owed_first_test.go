package store

import (
	"context"
	"errors"
	"math"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/lockwaittest"
)

type indexGoesFirst struct {
	name, index string
	owe         func(t *testing.T, ctx context.Context, s *Store)
	age         func(t *testing.T, ctx context.Context, s *Store, fake *clocktest.Fake, to time.Duration)
	build       func(t *testing.T, ctx context.Context, s *Store)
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
			if _, err := s.Pool.Exec(ctx, `update schema_migrations set applied_at = now() - $1::interval where version = 29991231000011`, to); err != nil {
				t.Fatal(err)
			}
		}, func(t *testing.T, ctx context.Context, s *Store) {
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
		}, func(t *testing.T, ctx context.Context, s *Store) {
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
// or a search index goes missing. The pass lets the first graph end, starts no second and answers
// ErrIndexBuildDeferred naming the index. That index's own build then finds every key free and
// builds it, and the next pass builds the second graph.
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
