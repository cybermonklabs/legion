//go:build testhooks

package search_test

import (
	"context"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/search/searchkit"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
)

func TestASmallProjectIsReadExactlyWithNoGraph(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, project string
		bound         int64
	}{{"exact", "VEXA", 0}, {"control: no exact read", "VEXB", -1}} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			w := newVectorArmWorldWith(t, row.project, testserver.TestServerOptions{MeaningVectorExactWindows: row.bound})
			if err := w.database.EnsureMeaningVectorPartitions(context.Background()); err != nil {
				t.Fatal(err)
			}
			target := "/api/v1/search/results?" + url.Values{"q": {searchAtCutQuery}, "project": {row.project}}.Encode()
			comments, documents, shape, degraded := w.meaningMarked(t, target)
			found := slices.Equal(comments, []string{w.comment}) && slices.Equal(documents, []string{w.document}) &&
				shape == searchkit.SearchShapeMeaningScopedForTest+searchkit.SearchShapeVectorsForTest && degraded == ""
			skipped := len(comments) == 0 && len(documents) == 0 && shape == searchkit.SearchShapeMeaningScopedForTest+searchkit.SearchShapeVectorsForTest && degraded == contracts.SearchDegradedMeaningPartial
			if row.bound == 0 && !found || row.bound != 0 && !skipped {
				t.Errorf("the search answered the comments %v and documents %v with shape %q marked %q", comments, documents, shape, degraded)
			}
		})
	}
}

func TestAPrewarmReadsTheRowsAWalkReads(t *testing.T) {
	t.Parallel()
	w := newVectorArmWorld(t, "VROW")
	graphs(t, w.database)
	ctx := context.Background()
	apitest.DrainSearchItems(t, ctx, w.database)
	apitest.SeedExec(t, w.database, "read the shared buffers", `create extension if not exists pg_buffercache`)
	evict := func() {
		t.Helper()
		for _, table := range []string{"comments", "artifacts", "document_search", "embeddings", "issues", "graph_nodes", "search_items"} {
			evictRelations(t, w.database, `select i.indexrelid from pg_index i where i.indrelid = $1::regclass union all select $1::regclass::oid`, table)
		}
	}
	evict()
	for _, read := range searchkit.MeaningVectorResidencyPassForTest(searchkit.NewMeaningVectorResidency(), ctx, w.database, time.Minute) {
		if searchkit.MeaningSessionReadWindowsForTest(&read) != 0 || searchkit.MeaningSessionReadProbeBytesForTest(&read) != 0 {
			t.Fatalf("a graphs pass returned %+v, want no probed windows or bytes", read)
		}
	}
	apitest.SeedExec(t, w.database, "clear the residency", `truncate meaning_vectors_residency`)
	evict()
	residency := searchkit.NewMeaningVectorResidency()
	(*searchkit.MeaningVectorResidencyPrewarmForTest(residency)) = searchkit.MeaningVectorPrewarm{Scope: searchkit.MeaningPrewarmRerank, Sessions: 1}
	reads := searchkit.MeaningVectorResidencyPassForTest(residency, ctx, w.database, time.Minute)
	if len(reads) != 1 || searchkit.MeaningSessionReadWindowsForTest(&reads[0]) == 0 || searchkit.MeaningSessionReadProbeBytesForTest(&reads[0]) == 0 {
		t.Errorf("a rerank pass returned %+v, want probed windows and bytes", reads)
	}
}

func TestARecordedGraphIsReadAgainOnlyOnceItsFileChanges(t *testing.T) {
	t.Parallel()
	w := newVectorArmWorld(t, "VRRD")
	graphs(t, w.database)
	ctx := context.Background()
	graph := store.MeaningGraphName(meaningVectorPartitionOf(t, w.database, "VRRD"), "document")
	residency := searchkit.NewMeaningVectorResidency()
	searchkit.MeaningVectorResidencyPassForTest(residency, ctx, w.database, time.Minute)
	if !graphRecorded(t, w.database, graph) {
		t.Fatalf("the first pass recorded no row of %s", graph)
	}
	for pass := 1; pass <= 2; pass++ {
		var blocks int64
		for _, read := range searchkit.MeaningVectorResidencyPassForTest(residency, ctx, w.database, time.Minute) {
			blocks += searchkit.MeaningSessionReadBlocksForTest(&read)
		}
		if blocks != 0 {
			t.Errorf("pass %d after the record read %d blocks of the recorded graph %s, want none", pass, blocks, graph)
		}
	}
	apitest.SeedExec(t, w.database, "rebuild the document graph in place", `reindex index `+graph)
	var blocks int64
	for _, read := range searchkit.MeaningVectorResidencyPassForTest(residency, ctx, w.database, time.Minute) {
		blocks += searchkit.MeaningSessionReadBlocksForTest(&read)
	}
	if blocks == 0 {
		t.Errorf("control: the pass after the rebuild read no block of %s", graph)
	}
}

func TestTheMissCheckSumsRecordedGraphsMissesByKindAndReadsNothing(t *testing.T) {
	t.Parallel()
	w := newVectorArmWorld(t, "VMIS")
	apitest.CreateInteractionIssue(t, w.handler, "VMSB", "Another project's subject", "Its text.")
	graphs(t, w.database)
	ctx := context.Background()
	apitest.SeedExec(t, w.database, "read the shared buffers", `create extension if not exists pg_buffercache`)
	partitions := []string{meaningVectorPartitionOf(t, w.database, "VMIS"), meaningVectorPartitionOf(t, w.database, "VMSB")}
	documents := []string{store.MeaningGraphName(partitions[0], "document"), store.MeaningGraphName(partitions[1], "document")}
	registry := metrics.New()
	residency := searchkit.NewMeaningVectorResidency()
	searchkit.RegisterMeaningGraphMisses(registry, residency)
	sample := func() string {
		t.Helper()
		text := string(registry.Text("envoy_dispatch_meaning_graph_misses"))
		for _, project := range []string{"vmis", "vmsb"} {
			if strings.Contains(strings.ToLower(text), project) {
				t.Errorf("the gauge names the project %s:\n%s", project, text)
			}
		}
		for line := range strings.Lines(text) {
			if value, found := strings.CutPrefix(line, `envoy_dispatch_meaning_graph_misses{kind="document"}`); found {
				return strings.TrimSpace(value)
			}
		}
		return ""
	}
	blocksRead := func(graph string) (blocks int64) {
		t.Helper()
		if err := w.database.Pool.QueryRow(ctx, `select idx_blks_read from pg_statio_all_indexes where indexrelid = $1::regclass`, graph).Scan(&blocks); err != nil {
			t.Fatal(err)
		}
		return blocks
	}
	searchkit.MeaningVectorResidencyPassForTest(residency, ctx, w.database, time.Minute)
	searchkit.MeaningVectorResidencyPassForTest(residency, ctx, w.database, time.Minute)
	if got := sample(); got != "0" {
		t.Fatalf("control: before any walk the document graphs' sample is %q, want 0", got)
	}
	var walked int64
	for i, graph := range documents {
		before := blocksRead(graph)
		evictRelations(t, w.database, `select $1::regclass::oid`, graph)
		tx, err := w.database.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(context.Background()) }()
		for _, statement := range []string{`set local enable_seqscan = off`, `set local enable_bitmapscan = off`, `set local enable_sort = off`,
			`select pg_stat_force_next_flush()`} {
			if _, err := tx.Exec(ctx, statement); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := tx.Exec(ctx, `select id from `+partitions[i]+` where kind = 'document_block'
			order by document_bits <~> (select document_bits from `+partitions[0]+` where document_bits is not null limit 1) limit 5`); err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		missed := blocksRead(graph) - before
		if missed <= 0 {
			t.Fatalf("control: a walk of the evicted graph %s missed %d blocks, want some", graph, missed)
		}
		walked += missed
	}
	var blocks int64
	for _, read := range searchkit.MeaningVectorResidencyPassForTest(residency, ctx, w.database, time.Minute) {
		blocks += searchkit.MeaningSessionReadBlocksForTest(&read)
	}
	if got := sample(); got != strconv.FormatInt(walked, 10) || blocks != 0 {
		t.Errorf("after a walk of both evicted document graphs the pass read %d blocks and the sample is %q, want none and the %d blocks both walks missed", blocks, got, walked)
	}
}

func TestTheRowsPrewarmReadsEveryWindowInBatches(t *testing.T) {
	t.Parallel()
	w := newVectorArmWorld(t, "VBAT")
	ctx := context.Background()
	graphs(t, w.database)
	partition := func() int64 {
		t.Helper()
		var windows int64
		if err := w.database.Pool.QueryRow(ctx, `select count(*) from meaning_vectors where project_key = 'VBAT' and kind in ($1, $2)`,
			refs.DocumentWindowKind, refs.ItemComment.WindowKind()).Scan(&windows); err != nil {
			t.Fatal(err)
		}
		return windows
	}
	windows := func() (read int64) {
		t.Helper()
		apitest.SeedExec(t, w.database, "clear the residency", `truncate meaning_vectors_residency`)
		residency := searchkit.NewMeaningVectorResidency()
		(*searchkit.MeaningVectorResidencyPrewarmForTest(residency)) = searchkit.MeaningVectorPrewarm{Scope: searchkit.MeaningPrewarmRerank, Sessions: 1}
		for _, session := range searchkit.MeaningVectorResidencyPassForTest(residency, ctx, w.database, time.Minute) {
			read += searchkit.MeaningSessionReadWindowsForTest(&session)
		}
		return read
	}
	if read := windows(); read != partition() || read >= searchkit.MeaningVectorRowsBatchForTest {
		t.Fatalf("control: the rows prewarm read %d windows of a partition of %d, want all in one batch", read, partition())
	}
	apitest.SeedExec(t, w.database, "add more comment windows than one batch holds",
		`insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, embedding, model, embedded_at)
		 select 'comment_block', 'comment/' || $1 || '#x' || g, 'window', 'h' || g, 'h' || g,
		        (select array_agg(case when d = 1 then 0.5 when d = 2 + g % 1000 then 0.5 else 0 end order by d) from generate_series(1, 1536) d)::vector,
		        $2, now()
		   from generate_series(1, $3::int) g`, w.comment, w.embedder.Identity(), searchkit.MeaningVectorRowsBatchForTest+500)
	total := partition()
	if total <= searchkit.MeaningVectorRowsBatchForTest {
		t.Fatalf("the partition holds %d windows, not more than one batch of %d", total, searchkit.MeaningVectorRowsBatchForTest)
	}
	if read := windows(); read != total {
		t.Errorf("the rows prewarm read %d windows of a partition of %d", read, total)
	}
}

func TestPrewarmCountersCountPassesWithoutInventingUnavailableReads(t *testing.T) {
	t.Parallel()
	w := newVectorArmWorld(t, "VUNK")
	ctx := context.Background()
	graphs(t, w.database)
	if err := w.database.EnsureMeaningVectorPrewarm(ctx); err != nil {
		t.Fatal(err)
	}
	apitest.SeedExec(t, w.database, "make backend I/O readings unavailable",
		`create schema prewarm_unavailable;
		 create function prewarm_unavailable.pg_stat_get_backend_io(integer)
		 returns table(read_bytes bigint, read_time double precision) language plpgsql as $$
		 begin raise exception 'backend I/O readings unavailable'; end; $$`)
	database := storetest.Reopened(t, w.database, func(config *pgxpool.Config) {
		config.ConnConfig.RuntimeParams["search_path"] = "prewarm_unavailable, public, pg_catalog"
	})
	for _, scope := range []searchkit.MeaningPrewarmScope{searchkit.MeaningPrewarmGraphs, searchkit.MeaningPrewarmRerank} {
		t.Run(scope.String(), func(t *testing.T) {
			apitest.SeedExec(t, w.database, "clear the residency", `truncate meaning_vectors_residency`)
			var windows int64
			if scope == searchkit.MeaningPrewarmRerank {
				if err := w.database.Pool.QueryRow(ctx, `select count(*) from meaning_vectors
					where project_key = 'VUNK' and kind in ('document_block', 'comment_block')`).Scan(&windows); err != nil {
					t.Fatal(err)
				}
				if windows == 0 {
					t.Fatal("the fixture holds no document or comment window")
				}
			}
			residency := searchkit.NewMeaningVectorResidency()
			(*searchkit.MeaningVectorResidencyPrewarmForTest(residency)) = searchkit.MeaningVectorPrewarm{Scope: scope, Sessions: 1}
			registry := metrics.New()
			searchkit.RegisterMeaningGraphMisses(registry, residency)
			reads := searchkit.MeaningVectorResidencyPassForTest(residency, ctx, database, time.Minute)
			if len(reads) != 1 || searchkit.MeaningSessionReadReadsUnavailableForTest(&reads[0]) == nil {
				t.Fatalf("a pass with unavailable backend I/O returned %+v, want one unavailable reading", reads)
			}
			if searchkit.MeaningSessionReadBlocksForTest(&reads[0]) == 0 || searchkit.MeaningSessionReadReadBytesForTest(&reads[0]) != 0 || searchkit.MeaningSessionReadReadTimeForTest(&reads[0]) != 0 || searchkit.MeaningSessionReadProbeBytesForTest(&reads[0]) != 0 || searchkit.MeaningSessionReadWindowsForTest(&reads[0]) != windows {
				t.Errorf("a pass with unavailable backend I/O returned %+v, want known blocks, %d windows and no invented backend bytes or time", reads[0], windows)
			}
			indexes, err := store.ReadMeaningVectorIndexes(ctx, w.database.Pool, nil)
			if err != nil || len(indexes) == 0 {
				t.Fatalf("the graphs read %v (error %v)", indexes, err)
			}
			for _, index := range indexes {
				if !index.Resident {
					t.Errorf("a pass with unavailable backend I/O did not record the graph %s", index.Index)
				}
			}
			samples := prewarmMetricSamples(t, registry, 1, scope.String())
			if samples[0].passes != 1 || samples[0].sequential != float64(searchkit.MeaningSessionReadBlocksForTest(&reads[0])*8192) ||
				samples[0].probe != 0 || samples[0].seconds != 0 {
				t.Errorf("the unavailable pass exported %+v, want one pass, %d measured sequential bytes and no probe bytes or read seconds",
					samples[0], searchkit.MeaningSessionReadBlocksForTest(&reads[0])*8192)
			}
		})
	}
}

func TestPrewarmCountersCountAPassThatCannotReadItsEpoch(t *testing.T) {
	t.Parallel()
	w := newVectorArmWorld(t, "VERR")
	residency := searchkit.NewMeaningVectorResidency()
	(*searchkit.MeaningVectorResidencyPrewarmForTest(residency)) = searchkit.MeaningVectorPrewarm{Scope: searchkit.MeaningPrewarmGraphs, Sessions: 2}
	registry := metrics.New()
	searchkit.RegisterMeaningGraphMisses(registry, residency)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	residency.Prewarm(ctx, w.database, time.Minute)
	for session, sample := range prewarmMetricSamples(t, registry, 2, "graphs") {
		if sample.passes != 1 || sample.sequential != 0 || sample.probe != 0 || sample.seconds != 0 {
			t.Errorf("session %d after a canceled pass exported %+v, want one pass with no bytes or read seconds", session, sample)
		}
	}
}

// A prewarm session records a graph on the connection it read it with. The pool here has one
// connection, so a session that asked for a second to record would wait until the pass's 20 s end
// it, as every session of a small pool would wait for the others'.
func TestAPrewarmSessionRecordsItsGraphsOnItsOwnConnection(t *testing.T) {
	t.Parallel()
	w := newVectorArmWorld(t, "VONE")
	graphs(t, w.database)
	searchkit.NewMeaningVectorResidency().Prewarm(context.Background(), storetest.SingleConnection(t, w.database), 20*time.Second)
	indexes, err := store.ReadMeaningVectorIndexes(context.Background(), w.database.Pool, nil)
	if err != nil || len(indexes) == 0 {
		t.Fatalf("the graphs read %v (error %v)", indexes, err)
	}
	for _, index := range indexes {
		if !index.Resident {
			t.Errorf("a pass on a pool of one connection did not record the graph %s", index.Index)
		}
	}
}

func TestAPrewarmSessionReturnsItsMeasuredReadTime(t *testing.T) {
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
	evictRelations(t, w.database, `select $1::oid`, relation)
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
	pass := *searchkit.NewMeaningPrewarmPassForTest(searchkit.MeaningPrewarmPassFieldsForTest{Budget: blocks, Queue: []searchkit.MeaningPrewarmWorkForTest{*searchkit.NewMeaningPrewarmWorkForTest(searchkit.MeaningPrewarmWorkFieldsForTest{
		Relation: searchkit.NewMeaningRelationWorkForTest(searchkit.MeaningRelationWorkFieldsForTest{MeaningPrewarmRelation: store.MeaningPrewarmRelation{
			OID: relation, Blocks: blocks, Name: "prewarm_reads"}, Open: map[int64]bool{}}),
	})}})
	read := searchkit.MeaningPrewarmPassSessionForTest(&pass, ctx, database, 0)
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
	if searchkit.MeaningSessionReadReadsUnavailableForTest(&read) != nil || searchkit.MeaningSessionReadBlocksForTest(&read) != blocks || searchkit.MeaningSessionReadReadBytesForTest(&read) < blocks*8192 ||
		searchkit.MeaningSessionReadReadBytesForTest(&read) > endBytes-startBytes || searchkit.MeaningSessionReadReadTimeForTest(&read) <= 0 || searchkit.MeaningSessionReadReadTimeForTest(&read) > endTime-startTime {
		t.Fatalf("a session reading %d evicted blocks returned %+v, want at least %d bytes and positive backend read time within the independently measured %d bytes and %s",
			blocks, read, blocks*8192, endBytes-startBytes, endTime-startTime)
	}
	if _, err := after.Exec(ctx, `set track_io_timing = off`); err != nil {
		t.Fatal(err)
	}
	after.Release()
	after = nil
	evictRelations(t, w.database, `select $1::oid`, relation)
	pass = *searchkit.NewMeaningPrewarmPassForTest(searchkit.MeaningPrewarmPassFieldsForTest{Budget: blocks, Queue: []searchkit.MeaningPrewarmWorkForTest{*searchkit.NewMeaningPrewarmWorkForTest(searchkit.MeaningPrewarmWorkFieldsForTest{
		Relation: searchkit.NewMeaningRelationWorkForTest(searchkit.MeaningRelationWorkFieldsForTest{MeaningPrewarmRelation: store.MeaningPrewarmRelation{
			OID: relation, Blocks: blocks, Name: "prewarm_reads"}, Open: map[int64]bool{}}),
	})}})
	if read := searchkit.MeaningPrewarmPassSessionForTest(&pass, ctx, database, 0); searchkit.MeaningSessionReadReadsUnavailableForTest(&read) != nil || searchkit.MeaningSessionReadBlocksForTest(&read) != blocks || searchkit.MeaningSessionReadReadTimeForTest(&read) != 0 {
		t.Fatalf("a session with I/O timing off returned %+v, want measured blocks and zero backend read time", read)
	}
}
