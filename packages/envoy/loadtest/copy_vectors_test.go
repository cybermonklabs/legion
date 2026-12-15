package main

import (
	"context"
	"fmt"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// Each replica of an embeddings row holds a vector of its own: the source vector plus a small
// noise its replica number seeds, normalised again. So the copy's meaning indexes hold the multiple
// of the clone's distinct vectors, and each replica's neighbours stay those of its source: every
// replica's vector has length 1, differs from its source's and from every other replica's, and
// lies within a cosine distance of 0.01 of its source's.
func TestEachReplicaOfAnEmbeddingHoldsItsOwnVectorNearItsSource(t *testing.T) {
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
