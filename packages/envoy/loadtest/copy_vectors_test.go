package main

import (
	"context"
	"fmt"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/indexupkeep"
	"github.com/sjawhar/envoy/internal/dispatch/indexupkeep/namedtables"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func copyTestVector(seed int) string {
	xs := make([]float64, 1536)
	norm := 0.0
	for i := range xs {
		xs[i] = math.Sin(float64(seed*7919 + i + 1))
		norm += xs[i] * xs[i]
	}
	parts := make([]string, len(xs))
	for i, x := range xs {
		parts[i] = fmt.Sprintf("%g", x/math.Sqrt(norm))
	}
	return "[" + strings.Join(parts, ",") + "]"
}

func copyHNSWDistinctVectors(t *testing.T, ctx context.Context, database *store.Store) map[string]int64 {
	t.Helper()
	rows, err := database.Pool.Query(ctx, `
		select i.relname, pg_get_indexdef(i.oid), coalesce(pg_get_expr(x.indpred, x.indrelid), 'true')
		from pg_index x join pg_class i on i.oid = x.indexrelid join pg_am a on a.oid = i.relam
		where x.indrelid = 'public.embeddings'::regclass and a.amname = 'hnsw' order by 1`)
	if err != nil {
		t.Fatal(err)
	}
	type index struct{ name, def, pred string }
	var indexes []index
	for rows.Next() {
		var ix index
		if err := rows.Scan(&ix.name, &ix.def, &ix.pred); err != nil {
			t.Fatal(err)
		}
		indexes = append(indexes, ix)
	}
	rows.Close()
	if len(indexes) == 0 {
		t.Fatal("embeddings holds no HNSW index, so the test counts the vectors of none")
	}
	out := map[string]int64{}
	for _, ix := range indexes {
		if !strings.Contains(ix.def, "USING hnsw (embedding vector_cosine_ops)") {
			t.Fatalf("index %s is %s; this count reads an index of the vector itself under its cosine class", ix.name, ix.def)
		}
		var n int64
		if err := database.Pool.QueryRow(ctx, `select count(distinct l2_normalize(embedding)) from embeddings where `+ix.pred).Scan(&n); err != nil {
			t.Fatalf("count the distinct vectors of %s: %v", ix.name, err)
		}
		out[ix.name] = n
	}
	return out
}

// TestEachHNSWIndexOfTheCopyHoldsTheMultipleOfTheSourcesDistinctVectors writes vectors of every
// kind an HNSW index of embeddings admits, two issues sharing one, and copies at m = 3: each
// index, under its predicate and its class's normalisation, holds three times the source's
// distinct vectors.
func TestEachHNSWIndexOfTheCopyHoldsTheMultipleOfTheSourcesDistinctVectors(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	writeSmallCopySource(t, database, "VEC", 3)
	rows := []struct {
		kind, id string
		vector   int
	}{
		{"issue", "VEC-1", 1}, {"issue", "VEC-2", 2}, {"issue", "VEC-3", 2},
		{"ask_part", "VEC-1/ask#1", 3}, {"message_block", "VEC-1/message#1", 4}, {"document_block", "VEC-2/doc#1", 5},
	}
	for _, r := range rows {
		if _, err := database.Pool.Exec(ctx, `
			insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, model, embedding, project_key, embedded_at)
			values ($1, $2, 'text', 'h', 'h', 'm', $3::vector, 'VEC', now())
			on conflict (kind, id) do update set embedded_hash = embeddings.content_hash, model = 'm', embedding = excluded.embedding, embedded_at = now()`,
			r.kind, r.id, copyTestVector(r.vector)); err != nil {
			t.Fatalf("insert the %s embedding %s: %v", r.kind, r.id, err)
		}
	}
	source := copyHNSWDistinctVectors(t, ctx, database)
	if _, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), copyOptions{
		Multiple: 3, PrivateProjects: []string{}, SkipMigrate: true, RecoveryPoint: time.Now().UTC(),
	}); err != nil {
		t.Fatalf("copyDatabase: %v", err)
	}
	copied := copyHNSWDistinctVectors(t, ctx, database)
	for name, n := range source {
		if n == 0 {
			t.Errorf("the source holds no vector of %s, so the test proves nothing of it", name)
		}
		if copied[name] != 3*n {
			t.Errorf("index %s: the copy holds %d distinct vectors, want 3 times the source's %d", name, copied[name], n)
		}
	}
}

// Each replica of an embeddings row holds a vector of its own: the source vector plus a small
// noise its replica number seeds, normalised again. So the copy's meaning indexes hold the multiple
// of the clone's distinct vectors, and each replica's neighbours stay those of its source: every
// replica's vector has length 1, differs from its source's and from every other replica's, and
// lies within a cosine distance of 0.01 of its source's.
func TestEachReplicaOfAnEmbeddingHoldsItsOwnVectorNearItsSource(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	writeSmallCopySource(t, database, "VEC", 1)
	parts := make([]string, 1536)
	for i := range parts {
		parts[i] = fmt.Sprintf("%g", math.Sin(float64(i+1))/math.Sqrt(768))
	}
	if _, err := database.Pool.Exec(ctx, `
		insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, model, embedding, project_key, embedded_at)
		values ('issue', 'VEC-1', 'text', 'h', 'h', 'm', $1::vector, 'VEC', now())
		on conflict (kind, id) do update set embedded_hash = embeddings.content_hash, model = 'm', embedding = excluded.embedding, embedded_at = now()`,
		"["+strings.Join(parts, ",")+"]"); err != nil {
		t.Fatalf("insert the source embedding: %v", err)
	}
	if _, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), copyOptions{
		Multiple: 3, PrivateProjects: []string{}, SkipMigrate: true, RecoveryPoint: time.Now().UTC(),
	}); err != nil {
		t.Fatalf("copyDatabase: %v", err)
	}
	rows, err := database.Pool.Query(ctx, `
		select r.id, r.embedding <=> s.embedding, vector_norm(r.embedding), r.embedding = s.embedding
		from embeddings r, embeddings s
		where s.kind = 'issue' and s.id = 'VEC-1' and r.kind = 'issue' and r.id like 'VEC-%' and r.id <> 'VEC-1'
		order by r.id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	replicas := 0
	for rows.Next() {
		var id string
		var distance, norm float64
		var same bool
		if err := rows.Scan(&id, &distance, &norm, &same); err != nil {
			t.Fatal(err)
		}
		replicas++
		if same || distance <= 0 || distance > 0.01 || math.Abs(norm-1) > 1e-4 {
			t.Errorf("replica %s: same as its source %t, cosine distance %g (want above 0 and at most 0.01), length %g (want 1)", id, same, distance, norm)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	var distinct int
	if err := database.Pool.QueryRow(ctx, `select count(distinct embedding::text) from embeddings where kind = 'issue' and id like 'VEC-%'`).Scan(&distinct); err != nil {
		t.Fatal(err)
	}
	if replicas != 2 || distinct != 3 {
		t.Errorf("the copy holds %d replicas of the embedding and %d distinct vectors, want 2 replicas and 3 vectors", replicas, distinct)
	}
}

func writeMeaningGraphsSource(t *testing.T, ctx context.Context, database *store.Store, keys ...string) {
	t.Helper()
	for i, key := range keys {
		writeSmallCopySource(t, database, key, 2)
		if _, err := database.Pool.Exec(ctx, `
			insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, model, embedding, project_key, embedded_at)
			select 'issue', i.key, 'text', 'h', 'h', 'm', $1::vector, i.project_key, now() from issues i where i.project_key = $2
			union all
			select 'comment_block', 'comment/' || c.id || '#b1', 'text', 'h', 'h', 'm', $1::vector, i.project_key, now()
			from comments c join issues i on i.key = c.issue_key where i.project_key = $2
			on conflict (kind, id) do update set embedded_hash = embeddings.content_hash, model = 'm', embedding = excluded.embedding, embedded_at = now()`,
			copyTestVector(i+1), key); err != nil {
			t.Fatalf("embed %s: %v", key, err)
		}
	}
	if err := copyBootWork["meaning_vectors"].run(t, ctx, database); err != nil {
		t.Fatalf("make the source's partitions and graphs: %v", err)
	}
	indexes, err := store.ReadMeaningVectorIndexes(ctx, database.Pool, keys)
	if err != nil {
		t.Fatal(err)
	}
	graphs := map[string]int{}
	for _, index := range indexes {
		graphs[index.Project]++
	}
	for _, key := range keys {
		if graphs[key] == 0 {
			t.Fatalf("the server built no graph of %s's partition, so the test reads none", key)
		}
	}
}

// TestTheCopysIndexUpkeepOwesNoRebuildOfProductionsGraphs copies a source whose index upkeep holds
// what production's holds once it keeps a partition's graphs: the partition's vacuum_index_cleanup
// off and the server's own, each graph's baseline counters above those the copy's instance counts
// from (a restored instance counts from 0), a want of a rebuild and 95 copies removed since the last
// one; and a record of a private project's partition, which names the project's key and which the
// copy does not hold. The copy keeps each table's record and drops each graph's, the wants and the
// removals: its record names no private key, its upkeep's first pass records each graph at the
// copy's own values, owes no cycle and forgets the private partition's record; and a removal of 10
// copies on the copy counts those 10 alone and wants no rebuild.
func TestTheCopysIndexUpkeepOwesNoRebuildOfProductionsGraphs(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	writeMeaningGraphsSource(t, ctx, database, "UPK")
	writeSmallCopySource(t, database, "UPKP", 1)
	const public, private = "public.meaning_vectors_p_upk", "public.meaning_vectors_p_upkp"
	pass := func() {
		t.Helper()
		upkeep, err := indexupkeep.New(indexupkeep.Options{Store: database, Config: indexupkeep.Config{
			Tables: []namedtables.Match{{Schema: "public", Name: "meaning_vectors_p_", Prefix: true}},
		}})
		if err != nil {
			t.Fatal(err)
		}
		upkeep.Pass(ctx)
	}
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := database.Pool.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	pass()
	var recorded int
	if err := database.Pool.QueryRow(ctx, `select count(*) from index_upkeep where table_name = $1`, public).Scan(&recorded); err != nil || recorded == 0 {
		t.Fatalf("the source's upkeep recorded %d graphs of %s (%v), so the test reads none", recorded, public, err)
	}
	exec(`alter table public.meaning_vectors_p_upk set (vacuum_index_cleanup = off)`)
	exec(`update index_upkeep_tables set option_owned = true`)
	exec(`update index_upkeep set tup_upd = tup_upd + 1000000, tup_del = tup_del + 1000000`)
	exec(`insert into index_upkeep_tables (table_name, option_owned, first_seen_option_off, rebuilt, held)
		select $2, true, false, array[g.index_name], jsonb_build_object('reason', 'failure', 'index', g.index_name)
		from (select replace(min(index_name), $1, $2) as index_name from index_upkeep where table_name = $1) g`, public, private)
	exec(`insert into meaning_vectors_hidden_copies (table_name, hidden_xid, kind, owner_id, copies) values ($1, pg_current_xact_id(), 'issue', 'UPK-1', 95)`, public)
	exec(`insert into index_upkeep_wants (table_name, wanted_xid, wanted_at) values ($1, pg_current_xact_id(), now())`, public)

	if _, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), copyOptions{
		Multiple: 2, PrivateProjects: []string{"UPKP"}, SkipMigrate: true, RecoveryPoint: time.Now().UTC(),
	}); err != nil {
		t.Fatalf("copyDatabase: %v", err)
	}
	var named int
	if err := database.Pool.QueryRow(ctx, `select count(*) from index_upkeep_tables
		where strpos(lower(concat_ws(' ', table_name, rebuilt::text, held::text)), 'upkp') > 0`).Scan(&named); err != nil || named != 0 {
		t.Errorf("%d rows of the copy's index_upkeep_tables name the private project UPKP (%v), want none", named, err)
	}

	pass()
	var due, gone []string
	if err := database.Pool.QueryRow(ctx, `select
		coalesce((select array_agg(table_name order by table_name) from index_upkeep_tables where cycle_due_at is not null), '{}'),
		coalesce((select array_agg(t.table_name order by t.table_name) from index_upkeep_tables t
			where not exists (select from pg_class c join pg_namespace n on n.oid = c.relnamespace
				where n.nspname || '.' || c.relname = t.table_name)), '{}')`).Scan(&due, &gone); err != nil {
		t.Fatal(err)
	}
	if len(due) > 0 {
		t.Errorf("the copy's first upkeep pass makes the cycles of %v due, want none: the copy's graphs owe no rebuild production's record holds", due)
	}
	if len(gone) > 0 {
		t.Errorf("after the copy's first upkeep pass its record holds %v, which name no table of the copy", gone)
	}
	var graphs, fresh int
	if err := database.Pool.QueryRow(ctx, `select count(*), count(u.index_name) filter (where not u.due_now)
		from pg_index i
		join pg_class ic on ic.oid = i.indexrelid
		join pg_am am on am.oid = ic.relam
		left join index_upkeep u on u.index_name = 'public.' || ic.relname and u.index_oid = ic.oid
		where i.indrelid = $1::text::regclass and am.amname = 'hnsw' and i.indisvalid`, public).Scan(&graphs, &fresh); err != nil {
		t.Fatal(err)
	}
	if graphs == 0 || fresh != graphs {
		t.Errorf("the copy's first upkeep pass records %d of %s's %d graphs at their OID and not due, want each", fresh, public, graphs)
	}

	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var wanted bool
	if err := tx.QueryRow(ctx, `select public.meaning_vectors_count_removal('UPK', 'issue', 'UPK-2', 10)`).Scan(&wanted); err != nil {
		_ = tx.Rollback(ctx)
		t.Fatalf("count a removal of 10 copies on the copy: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	var hidden int64
	var wants int
	if err := database.Pool.QueryRow(ctx, `select public.meaning_vectors_hidden_since_rebuild($1), (select count(*) from index_upkeep_wants)`, public).Scan(&hidden, &wants); err != nil {
		t.Fatal(err)
	}
	if wanted || hidden != 10 || wants != 0 {
		t.Errorf("a removal of 10 copies on the copy wants a rebuild %t, leaves %d copies counted and %d wants, want no rebuild, its own 10 copies and no want", wanted, hidden, wants)
	}
}

// TestTheCopysMeaningVectorPassesStartFromTheCopy copies a source whose server prewarmed its graphs,
// drained its repeat queue, finished its stale-copy sweep and observed a large shrink. The copy holds
// no record of the source's prewarm, which a restored instance's buffers do not hold, so its server
// reads every graph cold until its own prewarm records it, and then walks it; its repeat pass owes no
// owner, though the copy's own inserts of each replica's windows queued theirs; it holds none of the
// source's shrink observations; and its stale-copy sweep reads the progress the source left and
// deletes nothing.
func TestTheCopysMeaningVectorPassesStartFromTheCopy(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	writeMeaningGraphsSource(t, ctx, database, "MVP")
	resident := func() (graphs, warm int) {
		t.Helper()
		indexes, err := store.ReadMeaningVectorIndexes(ctx, database.Pool, []string{"MVP"})
		if err != nil {
			t.Fatal(err)
		}
		for _, index := range indexes {
			graphs++
			if index.Resident {
				warm++
			}
		}
		return graphs, warm
	}
	prewarm := func() {
		t.Helper()
		epoch, err := database.MeaningVectorResidencyEpoch(ctx)
		if err != nil {
			t.Fatal(err)
		}
		indexes, err := store.ReadMeaningVectorIndexes(ctx, database.Pool, []string{"MVP"})
		if err != nil {
			t.Fatal(err)
		}
		for _, index := range indexes {
			if recorded, err := database.RecordMeaningVectorResidency(ctx, index, epoch); err != nil || !recorded {
				t.Fatalf("record %s read into shared buffers: recorded %t, %v", index.Index, recorded, err)
			}
		}
	}
	for {
		marked, err := store.MarkMeaningVectorRepeats(ctx, database.Pool)
		if err != nil {
			t.Fatalf("the source's repeat pass: %v", err)
		}
		if marked == 0 {
			break
		}
	}
	for done := false; !done; {
		var err error
		if _, done, err = store.SweepStaleMeaningVectorCopies(ctx, database.Pool); err != nil {
			t.Fatalf("the source's stale-copy sweep: %v", err)
		}
	}
	prewarm()
	if graphs, warm := resident(); warm != graphs {
		t.Fatalf("the source's prewarm recorded %d of its %d graphs, so the test reads none", warm, graphs)
	}
	if _, err := database.Pool.Exec(ctx, `insert into meaning_vectors_shrink_seen (partition, kind, owner_id, removed, xid)
		values ('MVP', 'issue', 'MVP-1', 12, pg_current_xact_id())`); err != nil {
		t.Fatalf("observe a shrink on the source: %v", err)
	}

	if _, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), copyOptions{
		Multiple: 2, PrivateProjects: []string{}, SkipMigrate: true, RecoveryPoint: time.Now().UTC(),
	}); err != nil {
		t.Fatalf("copyDatabase: %v", err)
	}
	if epochs, rows := countTable(t, ctx, database.Pool, "meaning_vectors_residency_epochs"), countTable(t, ctx, database.Pool, "meaning_vectors_residency"); epochs+rows != 0 {
		t.Errorf("the copy holds %d residency epochs and %d residency rows, want none of the source's prewarm", epochs, rows)
	}
	if graphs, warm := resident(); warm != 0 {
		t.Errorf("the copy's server reads %d of its %d graphs as prewarmed before its own prewarm, want none", warm, graphs)
	}
	prewarm()
	if graphs, warm := resident(); warm != graphs {
		t.Errorf("the copy's server reads %d of its %d graphs as prewarmed after its own prewarm, want each", warm, graphs)
	}
	if marked, err := store.MarkMeaningVectorRepeats(ctx, database.Pool); err != nil || marked != 0 {
		t.Errorf("the copy's repeat pass marks %d owners (%v), want none owed", marked, err)
	}
	if seen := countTable(t, ctx, database.Pool, "meaning_vectors_shrink_seen"); seen != 0 {
		t.Errorf("the copy holds %d shrink observations, want none of the source's", seen)
	}
	if deleted, done, err := store.SweepStaleMeaningVectorCopies(ctx, database.Pool); err != nil || deleted != 0 || !done {
		t.Errorf("the copy's stale-copy sweep deletes %d copies, done %t (%v), want none deleted and the source's finished sweep", deleted, done, err)
	}
}
