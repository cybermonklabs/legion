//go:build testhooks

package search_test

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/search/searchkit"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// notedPageReads opens database again with a pg_prewarm that notes each call in noted_reads.calls, with the graphs that were recorded warm at that moment, before it reads the pages.
func notedPageReads(t *testing.T, database *store.Store) *store.Store {
	t.Helper()
	if err := database.EnsureMeaningVectorPrewarm(testwait.Context(t)); err != nil {
		t.Fatal(err)
	}
	apitest.SeedExec(t, database, "note the calls of pg_prewarm",
		`create schema noted_reads;
		 create table noted_reads.calls (relation oid, mode text, blocks bigint, recorded bigint);
		 create function noted_reads.pg_prewarm(regclass, text, text, bigint, bigint) returns bigint language plpgsql as $$
		 begin
		   insert into noted_reads.calls values ($1, $2, $5 - $4 + 1, (select count(*) from public.meaning_vectors_residency));
		   return public.pg_prewarm($1, $2, $3, $4, $5);
		 end; $$`)
	return storetest.Reopened(t, database, func(config *pgxpool.Config) {
		config.ConnConfig.RuntimeParams["search_path"] = "noted_reads, public, pg_catalog"
	})
}

// hurriedClock is a clock on which a sleep ends at once and its time has passed.
type hurriedClock struct {
	clock.Clock
	mu  *sync.Mutex
	now *time.Time
}

func newHurriedClock() hurriedClock {
	now := time.Date(2027, 1, 2, 0, 0, 0, 0, time.UTC)
	return hurriedClock{clock.Real(), &sync.Mutex{}, &now}
}

func (c hurriedClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return *c.now
}

func (c hurriedClock) Sleep(ctx context.Context, d time.Duration) error {
	c.mu.Lock()
	*c.now = c.now.Add(d)
	c.mu.Unlock()
	return c.Clock.Sleep(ctx, time.Millisecond)
}

// keptInMemory runs the worker's prewarm with every graph recorded warm already, until wanted answers true for the relation.
func keptInMemory(t *testing.T, database *store.Store, prewarm searchkit.MeaningVectorPrewarm, what, relation string, wanted func(loads float64) bool) {
	t.Helper()
	searchkit.NewMeaningVectorResidency().Prewarm(testwait.Context(t), database, time.Minute)
	indexes, err := store.ReadMeaningVectorIndexes(testwait.Context(t), database.Pool)
	if err != nil || len(indexes) == 0 {
		t.Fatalf("the graphs read %v (error %v)", indexes, err)
	}
	for _, index := range indexes {
		if !index.Resident {
			t.Fatalf("before the worker starts the graph %s is not recorded warm", index.Index)
		}
	}
	noted := notedPageReads(t, database)
	residency := searchkit.NewMeaningVectorResidency()
	(*searchkit.MeaningVectorResidencyClockForTest(residency)) = newHurriedClock()
	ctx, cancel := context.WithCancel(testwait.Context(t))
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		searchkit.RunMeaningVectorPrewarm(ctx, noted, residency, prewarm)
	}()
	defer func() {
		cancel()
		<-stopped
	}()
	testwait.Until(t, what, func() (string, bool) {
		var loads float64
		var fewest *int64
		if err := database.Pool.QueryRow(testwait.Context(t), `select coalesce(sum(blocks) filter (where relation = `+relation+` and mode = 'read'), 0)::float8 / (pg_relation_size(`+relation+`) / 8192),
			min(recorded) from noted_reads.calls`).Scan(&loads, &fewest); err != nil {
			t.Fatal(err)
		}
		if fewest != nil && *fewest != int64(len(indexes)) {
			t.Fatalf("while pages were read only %d of %d graphs were recorded warm", *fewest, len(indexes))
		}
		return fmt.Sprintf("its pages were read %.1f times", loads), wanted(loads)
	})
}

// The pages of a graph that is recorded warm are read again, into the memory of the machine, and the graph stays recorded meanwhile.
//
// Negative control: a worker that reads only graphs that are not recorded reads none of them.
func TestARecordedGraphIsReadIntoMemoryAgain(t *testing.T) {
	t.Parallel()
	w := newVectorArmWorld(t, "VAGN")
	graphs(t, w.database)
	graph := store.MeaningGraphName(meaningVectorPartitionOf(t, w.database, "VAGN"), "document")
	keptInMemory(t, w.database, searchkit.MeaningVectorPrewarm{Scope: searchkit.MeaningPrewarmGraphs, Sessions: 1},
		"every page of the recorded graph to be read a second time", "'"+graph+"'::regclass", func(loads float64) bool { return loads >= 2 })
}

// A worker that starts with the scope rerank reads the full vectors although every graph was recorded warm under the scope graphs.
//
// Negative control: a worker that reads only graphs that are not recorded reads no vector.
func TestANewScopeIsReadAlthoughEveryGraphIsRecorded(t *testing.T) {
	t.Parallel()
	w := newVectorArmWorld(t, "VSCP")
	graphs(t, w.database)
	partition := meaningVectorPartitionOf(t, w.database, "VSCP")
	keptInMemory(t, w.database, searchkit.MeaningVectorPrewarm{Scope: searchkit.MeaningPrewarmRerank, Sessions: 1},
		"every page of the full vectors to be read", "(select reltoastrelid from pg_class where oid = '"+partition+"'::regclass)", func(loads float64) bool { return loads >= 1 })
}
