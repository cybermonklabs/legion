package main

import (
	"context"
	"fmt"
	"maps"
	"math"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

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
	if err := buildCopyMeaningGraphs(ctx, database); err != nil {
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

// TestTheCopyScrubsAnUpkeepRecordOnlyWhereItNamesAPrivatePartition copies a source whose private
// key AB begins the public key ABC, and whose index upkeep records ABC's partition with a failure
// naming ABC's graph, a public partition with a give-way whose statement names AB's partition
// quoted, and AB's partition itself. ABC's names spell AB's partition's name only as their prefix,
// so the copy keeps ABC's record as the source holds it; and no record of the copy spells AB's
// partition's name.
func TestTheCopyScrubsAnUpkeepRecordOnlyWhereItNamesAPrivatePartition(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	writeSmallCopySource(t, database, "AB", 1)
	const public, publicGraph = "public.meaning_vectors_p_abc", "public.meaning_vectors_p_abc_document_hnsw"
	publicHold := `{"reason": "failure", "index": "` + publicGraph + `"}`
	for _, row := range [][3]string{
		{public, publicGraph, publicHold},
		{"public.meaning_vectors_p_xyz", "public.meaning_vectors_p_xyz_document_hnsw",
			`{"reason": "give_way", "statement": "vacuum (index_cleanup on) public.\"meaning_vectors_p_ab\"", "pid": 4411}`},
		{"public.meaning_vectors_p_ab", "public.meaning_vectors_p_ab_document_hnsw", `{"reason": "failure", "index": "public.meaning_vectors_p_ab_document_hnsw"}`},
	} {
		if _, err := database.Pool.Exec(ctx, `insert into index_upkeep_tables (table_name, option_owned, first_seen_option_off, rebuilt, held)
			values ($1, true, false, array[$2], $3::jsonb)`, row[0], row[1], row[2]); err != nil {
			t.Fatalf("record %s's upkeep on the source: %v", row[0], err)
		}
	}

	if _, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), copyOptions{
		Multiple: 2, PrivateProjects: []string{"AB"}, SkipMigrate: true, RecoveryPoint: time.Now().UTC(),
	}); err != nil {
		t.Fatalf("copyDatabase: %v", err)
	}
	var kept bool
	if err := database.Pool.QueryRow(ctx, `select exists (select from index_upkeep_tables
		where table_name = $1 and rebuilt = array[$2] and held = $3::jsonb)`, public, publicGraph, publicHold).Scan(&kept); err != nil {
		t.Fatal(err)
	}
	if !kept {
		t.Errorf("the copy's index_upkeep_tables holds no record of %s with its graph %s and its hold %s as the source held them: a private key that begins a public key took the public partition's record", public, publicGraph, publicHold)
	}
	var spelled []string
	if err := database.Pool.QueryRow(ctx, `select coalesce(array_agg(r order by r), '{}') from (
		select concat_ws(' ', table_name, rebuilt::text, held::text) as r from index_upkeep_tables) s
		where lower(r) ~ 'meaning_vectors_p_ab([^a-z0-9]|$)'`).Scan(&spelled); err != nil {
		t.Fatal(err)
	}
	if len(spelled) > 0 {
		t.Errorf("the copy's index_upkeep_tables spells the private partition meaning_vectors_p_ab in %d records: %v", len(spelled), spelled)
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

func copyRepeatMarks(t *testing.T, ctx context.Context, pool *store.Pool) map[string]int64 {
	t.Helper()
	rows, err := pool.Query(ctx, `select m.tableoid::regclass::text || ' ' || m.kind, count(*) filter (where m.text_repeat)
		from meaning_vectors m where m.kind in ('document_block', 'comment_block') group by 1`)
	if err != nil {
		t.Fatalf("count the windows marked text_repeat: %v", err)
	}
	marks := map[string]int64{}
	var name string
	var n int64
	if _, err := pgx.ForEachRow(rows, []any{&name, &n}, func() error {
		marks[name] = n
		return nil
	}); err != nil {
		t.Fatalf("count the windows marked text_repeat: %v", err)
	}
	return marks
}

type copyGraphHeld struct {
	key, predicate string
	windows        []string
}

func copyGraphsHeld(t *testing.T, ctx context.Context, pool *store.Pool) map[string]copyGraphHeld {
	t.Helper()
	rows, err := pool.Query(ctx, `select x.indexrelid::regclass::text, x.indrelid::regclass::text,
			pg_get_indexdef(x.indexrelid, 1, true), coalesce(pg_get_expr(x.indpred, x.indrelid, true), 'true')
		from pg_index x join pg_class i on i.oid = x.indexrelid join pg_am a on a.oid = i.relam
		join pg_inherits h on h.inhrelid = x.indrelid
		where h.inhparent = 'public.meaning_vectors'::regclass and a.amname = 'hnsw'`)
	if err != nil {
		t.Fatalf("list the meaning graphs: %v", err)
	}
	type graph struct{ name, table, key, predicate string }
	graphs, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (graph, error) {
		var g graph
		err := row.Scan(&g.name, &g.table, &g.key, &g.predicate)
		return g, err
	})
	if err != nil {
		t.Fatalf("list the meaning graphs: %v", err)
	}
	held := map[string]copyGraphHeld{}
	for _, g := range graphs {
		rows, err := pool.Query(ctx, `select id from `+g.table+` where (`+g.key+`) is not null and (`+g.predicate+`) order by id`)
		if err != nil {
			t.Fatalf("read the windows %s holds: %v", g.name, err)
		}
		ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatalf("read the windows %s holds: %v", g.name, err)
		}
		held[g.name] = copyGraphHeld{key: g.key, predicate: g.predicate, windows: ids}
	}
	return held
}

// TestTheCopyMarksEachReplicasRepeatedWindows writes two projects, each with an issue whose spec
// document has three windows, the second repeating the first word for word and the third other
// text, and whose comment has two windows, the second repeating the first. The source's first graph
// build marks text_repeat on the second window of each owner, so its document and comment graphs
// leave those out. Copied at m = 3, each partition holds three times the source's windows marked
// text_repeat of each kind, and each of its graphs holds, by its own key and predicate, three times
// the windows the source's graph holds: no replica of a repeated window.
func TestTheCopyMarksEachReplicasRepeatedWindows(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	keys := []string{"RPTA", "RPTB"}
	for _, key := range keys {
		writeSmallCopySource(t, database, key, 1)
	}
	if _, err := database.Pool.Exec(ctx, `delete from embeddings where kind in ('document_block', 'comment_block')`); err != nil {
		t.Fatalf("take away the windows the source's writes owed: %v", err)
	}
	for i, key := range keys {
		if _, err := database.Pool.Exec(ctx, `
			insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, model, embedding, project_key, embedded_at)
			select w.kind, o.owner || w.block, 'text', w.hash, w.hash, 'm', $2::vector, $1, now()
			from (select 'document_block' as kind, a.id::text as owner from artifacts a join issues i on i.key = a.issue_key where i.project_key = $1
			      union all
			      select 'comment_block', 'comment/' || c.id from comments c join issues i on i.key = c.issue_key where i.project_key = $1) o
			join (values ('document_block', '#b1', 'said'), ('document_block', '#b2', 'said'), ('document_block', '#b3', 'other'),
			             ('comment_block', '#b1', 'said'), ('comment_block', '#b2', 'said')) w(kind, block, hash) on w.kind = o.kind`,
			key, copyTestVector(i+1)); err != nil {
			t.Fatalf("embed %s's windows: %v", key, err)
		}
	}
	if err := buildCopyMeaningGraphs(ctx, database); err != nil {
		t.Fatalf("make the source's partitions and graphs: %v", err)
	}
	sourceMarks, sourceGraphs := copyRepeatMarks(t, ctx, database.Pool), copyGraphsHeld(t, ctx, database.Pool)
	for _, key := range keys {
		var partition string
		if err := database.Pool.QueryRow(ctx, `select public.meaning_vectors_partition_name($1)`, key).Scan(&partition); err != nil {
			t.Fatal(err)
		}
		for name, want := range map[string]int64{partition + " document_block": 1, partition + " comment_block": 1} {
			if sourceMarks[name] != want {
				t.Fatalf("the source's %s holds %d windows marked text_repeat, want %d, its owner's second window, so the test reads none", name, sourceMarks[name], want)
			}
		}
		for name, want := range map[string]int{store.MeaningGraphName(partition, "document"): 2, store.MeaningGraphName(partition, "comment"): 1} {
			if got := sourceGraphs[name].windows; len(got) != want {
				t.Fatalf("the source's %s holds the windows %v, want %d, those its first build did not mark, so the test reads none", name, got, want)
			}
		}
	}

	if _, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), copyOptions{
		Multiple: copyTestMultiple, PrivateProjects: []string{}, SkipMigrate: true, RecoveryPoint: time.Now().UTC(),
	}); err != nil {
		t.Fatalf("copyDatabase: %v", err)
	}
	copyMarks, copyGraphs := copyRepeatMarks(t, ctx, database.Pool), copyGraphsHeld(t, ctx, database.Pool)
	for _, name := range slices.Sorted(maps.Keys(sourceMarks)) {
		if got, want := copyMarks[name], copyTestMultiple*sourceMarks[name]; got != want {
			t.Errorf("the copy's %s holds %d windows marked text_repeat, want %d, %d times the source's %d", name, got, want, copyTestMultiple, sourceMarks[name])
		}
	}
	for _, name := range slices.Sorted(maps.Keys(sourceGraphs)) {
		got, source := copyGraphs[name], sourceGraphs[name].windows
		if want := copyTestMultiple * len(source); len(got.windows) != want {
			var repeats []string
			for _, id := range got.windows {
				if strings.HasSuffix(id, "#b2") {
					repeats = append(repeats, id)
				}
			}
			t.Errorf("the copy's %s holds %d windows by its own key and predicate (%s is not null and %s), want %d, %d times the source's %d; %d of them repeat the first window of their owner, which production's graph leaves out: %v",
				name, len(got.windows), got.key, got.predicate, want, copyTestMultiple, len(source), len(repeats), repeats)
		}
	}
}

func buildCopyMeaningGraphs(ctx context.Context, database *store.Store) error {
	if err := database.EnsureMeaningVectorPartitions(ctx); err != nil {
		return err
	}
	for {
		batch, err := database.FillMeaningVectorsBatch(ctx)
		if err != nil {
			return err
		}
		if batch.Done || batch.Paused {
			break
		}
	}
	_, err := database.BuildMeaningVectorIndexes(ctx, store.GraphBuildBudget{})
	return err
}

// A copy multiplies a source whose every embeddings row holds its vector, as a seed embedded
// before its template does: each replica keeps its source row's content hash beside its embedded
// hash and a vector of its own, so the copy's embedding queue holds no pending row and the
// copy's server embeds none of them again.
func TestTheCopysReplicasOfEmbeddedRowsAreNotPending(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	writeSmallCopySource(t, database, "EMB", 2)
	if _, err := database.Pool.Exec(ctx, `update embeddings set embedded_hash = content_hash, model = 'm', embedded_at = now(), embedding = $1::vector`, copyTestVector(1)); err != nil {
		t.Fatal(err)
	}
	count := func(where string) (n int) {
		t.Helper()
		if err := database.Pool.QueryRow(ctx, `select count(*) from embeddings where `+where).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	source := count("not dead")
	if source == 0 {
		t.Fatal("the source holds no embeddings row, so the test proves nothing")
	}
	if _, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), copyOptions{
		Multiple: 3, PrivateProjects: []string{}, SkipMigrate: true, RecoveryPoint: time.Now().UTC(),
	}); err != nil {
		t.Fatalf("copyDatabase: %v", err)
	}
	if copied, pending := count("not dead"), count("embedded_hash is distinct from content_hash and not dead"); copied != 3*source || pending != 0 {
		t.Errorf("the copy holds %d embeddings rows, %d of them pending, want 3 times the source's %d and none pending", copied, pending, source)
	}
}
