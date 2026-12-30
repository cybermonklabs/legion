//go:build testhooks

package search_test

import (
	"context"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestPrewarmReadTimeBefore(t *testing.T) {
	t.Parallel()
	w := newVectorArmWorld(t, "VIOT")
	ctx := context.Background()
	graphs(t, w.database)
	apitest.SeedExec(t, w.database, "read the shared buffers", `create extension if not exists pg_buffercache`)
	if err := w.database.EnsureMeaningVectorPrewarm(ctx); err != nil {
		t.Fatal(err)
	}
	indexes, err := store.ReadMeaningVectorIndexes(ctx, w.database.Pool, nil)
	if err != nil || len(indexes) == 0 {
		t.Fatalf("the graphs read %v (error %v)", indexes, err)
	}
	graphAt := slices.IndexFunc(indexes, func(index store.MeaningVectorIndex) bool { return index.Blocks > 0 })
	if graphAt < 0 {
		t.Fatal("the fixture built no graph with blocks to read")
	}
	graph := indexes[graphAt]
	apitest.SeedExec(t, w.database, "evict the graph", `select pg_buffercache_evict_relation($1::oid::regclass)`, graph.Graph.OID)
	database := storetest.Reopened(t, w.database, func(config *pgxpool.Config) {
		config.MaxConns = 1
		config.MinConns = 0
		config.MinIdleConns = 0
		config.ConnConfig.RuntimeParams["track_io_timing"] = "on"
	})
	before, err := database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	startBytes, startTime, err := store.ReadMeaningVectorPrewarmReads(ctx, before)
	before.Release()
	if err != nil {
		t.Fatal(err)
	}
	pass := *core.NewMeaningPrewarmPassForTest(core.MeaningPrewarmPassFieldsForTest{Budget: graph.Blocks, Queue: []core.MeaningPrewarmWorkForTest{*core.NewMeaningPrewarmWorkForTest(core.MeaningPrewarmWorkFieldsForTest{
		Relation: core.NewMeaningRelationWorkForTest(core.MeaningRelationWorkFieldsForTest{MeaningPrewarmRelation: store.MeaningPrewarmRelation{
			OID: graph.Graph.OID, Blocks: graph.Blocks, Name: graph.Index}, Open: map[int64]bool{}}),
	})}})
	read := core.MeaningPrewarmPassSessionForTest(&pass, ctx, database, 0)
	after, err := database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if after != nil {
			after.Release()
		}
	}()
	endBytes, endTime, err := store.ReadMeaningVectorPrewarmReads(ctx, after)
	if err != nil {
		t.Fatal(err)
	}
	if core.MeaningSessionReadReadsUnavailableForTest(&read) != nil || core.MeaningSessionReadBlocksForTest(&read) != graph.Blocks || core.MeaningSessionReadReadBytesForTest(&read) < graph.Blocks*8192 ||
		core.MeaningSessionReadReadBytesForTest(&read) > endBytes-startBytes || core.MeaningSessionReadReadTimeForTest(&read) <= 0 || core.MeaningSessionReadReadTimeForTest(&read) > endTime-startTime {
		t.Fatalf("a session reading %d evicted graph blocks returned %+v, want at least %d bytes and positive backend read time within the independently measured %d bytes and %s",
			graph.Blocks, read, graph.Blocks*8192, endBytes-startBytes, endTime-startTime)
	}
	t.Logf("PREWARM READ TIME %s: %d blocks in %d bytes", core.MeaningSessionReadReadTimeForTest(&read), core.MeaningSessionReadBlocksForTest(&read), core.MeaningSessionReadReadBytesForTest(&read))
	if _, err := after.Exec(ctx, `set track_io_timing = off`); err != nil {
		t.Fatal(err)
	}
	after.Release()
	after = nil
	pass = *core.NewMeaningPrewarmPassForTest(core.MeaningPrewarmPassFieldsForTest{Budget: graph.Blocks, Queue: []core.MeaningPrewarmWorkForTest{*core.NewMeaningPrewarmWorkForTest(core.MeaningPrewarmWorkFieldsForTest{
		Relation: core.NewMeaningRelationWorkForTest(core.MeaningRelationWorkFieldsForTest{MeaningPrewarmRelation: store.MeaningPrewarmRelation{
			OID: graph.Graph.OID, Blocks: graph.Blocks, Name: graph.Index}, Open: map[int64]bool{}}),
	})}})
	if read := core.MeaningPrewarmPassSessionForTest(&pass, ctx, database, 0); core.MeaningSessionReadReadsUnavailableForTest(&read) != nil || core.MeaningSessionReadBlocksForTest(&read) != graph.Blocks || core.MeaningSessionReadReadTimeForTest(&read) != 0 {
		t.Fatalf("a session with I/O timing off returned %+v, want measured blocks and zero backend read time", read)
	}
}

func TestPrewarmReadTimeAfter(t *testing.T) {
	t.Parallel()
	w := newVectorArmWorld(t, "VIOT")
	ctx := context.Background()
	apitest.SeedExec(t, w.database, "read the shared buffers", `create extension if not exists pg_buffercache`)
	if err := w.database.EnsureMeaningVectorPrewarm(ctx); err != nil {
		t.Fatal(err)
	}
	apitest.SeedExec(t, w.database, "make a relation of many reads", `create table prewarm_reads (line text storage plain) with (autovacuum_enabled = off)`)
	apitest.SeedExec(t, w.database, "fill the relation", `insert into prewarm_reads select repeat('x', 3900) from generate_series(1, 4000)`)
	var relation uint32
	var blocks int64
	if err := w.database.Pool.QueryRow(ctx, `select 'prewarm_reads'::regclass::oid, pg_relation_size('prewarm_reads') / 8192`).Scan(&relation, &blocks); err != nil {
		t.Fatal(err)
	}
	evict := func() {
		t.Helper()
		apitest.SeedExec(t, w.database, "evict the relation", `select pg_buffercache_evict_relation($1::oid::regclass)`, relation)
	}
	evict()
	database := storetest.Reopened(t, w.database, func(config *pgxpool.Config) {
		config.MaxConns = 1
		config.MinConns = 0
		config.MinIdleConns = 0
		config.ConnConfig.RuntimeParams["track_io_timing"] = "on"
	})
	before, err := database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	startBytes, startTime, err := store.ReadMeaningVectorPrewarmReads(ctx, before)
	before.Release()
	if err != nil {
		t.Fatal(err)
	}
	pass := *core.NewMeaningPrewarmPassForTest(core.MeaningPrewarmPassFieldsForTest{Budget: blocks, Queue: []core.MeaningPrewarmWorkForTest{*core.NewMeaningPrewarmWorkForTest(core.MeaningPrewarmWorkFieldsForTest{
		Relation: core.NewMeaningRelationWorkForTest(core.MeaningRelationWorkFieldsForTest{MeaningPrewarmRelation: store.MeaningPrewarmRelation{
			OID: relation, Blocks: blocks, Name: "prewarm_reads"}, Open: map[int64]bool{}}),
	})}})
	read := core.MeaningPrewarmPassSessionForTest(&pass, ctx, database, 0)
	after, err := database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if after != nil {
			after.Release()
		}
	}()
	endBytes, endTime, err := store.ReadMeaningVectorPrewarmReads(ctx, after)
	if err != nil {
		t.Fatal(err)
	}
	if core.MeaningSessionReadReadsUnavailableForTest(&read) != nil || core.MeaningSessionReadBlocksForTest(&read) != blocks || core.MeaningSessionReadReadBytesForTest(&read) < blocks*8192 ||
		core.MeaningSessionReadReadBytesForTest(&read) > endBytes-startBytes || core.MeaningSessionReadReadTimeForTest(&read) <= 0 || core.MeaningSessionReadReadTimeForTest(&read) > endTime-startTime {
		t.Fatalf("a session reading %d evicted blocks returned %+v, want at least %d bytes and positive backend read time within the independently measured %d bytes and %s",
			blocks, read, blocks*8192, endBytes-startBytes, endTime-startTime)
	}
	t.Logf("PREWARM READ TIME %s: %d blocks in %d bytes", core.MeaningSessionReadReadTimeForTest(&read), core.MeaningSessionReadBlocksForTest(&read), core.MeaningSessionReadReadBytesForTest(&read))
	if _, err := after.Exec(ctx, `set track_io_timing = off`); err != nil {
		t.Fatal(err)
	}
	after.Release()
	after = nil
	evict()
	pass = *core.NewMeaningPrewarmPassForTest(core.MeaningPrewarmPassFieldsForTest{Budget: blocks, Queue: []core.MeaningPrewarmWorkForTest{*core.NewMeaningPrewarmWorkForTest(core.MeaningPrewarmWorkFieldsForTest{
		Relation: core.NewMeaningRelationWorkForTest(core.MeaningRelationWorkFieldsForTest{MeaningPrewarmRelation: store.MeaningPrewarmRelation{
			OID: relation, Blocks: blocks, Name: "prewarm_reads"}, Open: map[int64]bool{}}),
	})}})
	if read := core.MeaningPrewarmPassSessionForTest(&pass, ctx, database, 0); core.MeaningSessionReadReadsUnavailableForTest(&read) != nil || core.MeaningSessionReadBlocksForTest(&read) != blocks || core.MeaningSessionReadReadTimeForTest(&read) != 0 {
		t.Fatalf("a session with I/O timing off returned %+v, want measured blocks and zero backend read time", read)
	}
}
