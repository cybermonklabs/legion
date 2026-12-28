package main

import (
	"context"
	"fmt"
	"math"
	"strings"
	"testing"
	"time"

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
