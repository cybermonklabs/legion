package main

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// copyCompactionOwedSQL is migration 20261028195714's rule for the documents that owe a
// compaction: each holding more than one doc_updates row.
const copyCompactionOwedSQL = `select artifact_id::text from doc_updates group by artifact_id having count(*) > 1 order by 1`

func copyTestStrings(t *testing.T, ctx context.Context, pool *store.Pool, query string) []string {
	t.Helper()
	rows, err := pool.Query(ctx, query)
	if err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	out, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	return out
}

// TestTheCopyOwesACompactionOfEachDocumentWithUpdatesToFold writes a source whose one spec the
// server edits twice, so its document holds more than one doc_updates row and the server names it
// in doc_compaction_owed, and copies at multiple 3. The copy names, in doc_compaction_owed, each
// document holding more than one doc_updates row, the replicas' included, and no other: the
// compaction sweep then reads the copy's owed documents as it reads production's.
func TestTheCopyOwesACompactionOfEachDocumentWithUpdatesToFold(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	writeSmallCopySource(t, database, "CMP", 2)
	var spec string
	if err := database.Pool.QueryRow(ctx, `select id::text from artifacts where issue_key = 'CMP-1' and is_primary`).Scan(&spec); err != nil {
		t.Fatalf("read CMP-1's spec: %v", err)
	}
	t.Run("edit", func(t *testing.T) {
		handler := newCopyTestServer(t, database)
		copyTestPost(t, handler, "/api/v1/artifacts/"+spec+"/edits", `{"ops":[{"op":"replace","find":"Copied text.","with":"Edited text."}]}`)
		copyTestPost(t, handler, "/api/v1/artifacts/"+spec+"/edits", `{"ops":[{"op":"replace","find":"Edited text.","with":"Edited text again."}]}`)
	})
	clone := copyTestStrings(t, ctx, database.Pool, copyCompactionOwedSQL)
	if len(clone) == 0 {
		t.Fatal("no document of the source holds more than one doc_updates row, so the test reads nothing")
	}
	if owed := copyTestStrings(t, ctx, database.Pool, `select artifact_id::text from doc_compaction_owed order by 1`); !slices.Equal(owed, clone) {
		t.Fatalf("the source's doc_compaction_owed holds %v, want the server's own record of %v", owed, clone)
	}
	if _, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), copyOptions{
		Multiple: 3, PrivateProjects: []string{}, SkipMigrate: true, RecoveryPoint: time.Now().UTC(),
	}); err != nil {
		t.Fatalf("copyDatabase: %v", err)
	}
	want := copyTestStrings(t, ctx, database.Pool, copyCompactionOwedSQL)
	if len(want) != 3*len(clone) {
		t.Fatalf("after the copy %d documents hold more than one doc_updates row, want 3 times the clone's %d", len(want), len(clone))
	}
	owed := copyTestStrings(t, ctx, database.Pool, `select artifact_id::text from doc_compaction_owed order by 1`)
	for _, id := range want {
		if !slices.Contains(owed, id) {
			t.Errorf("document %s holds more than one doc_updates row after the copy, and doc_compaction_owed does not name it", id)
		}
	}
	for _, id := range owed {
		if !slices.Contains(want, id) {
			t.Errorf("doc_compaction_owed names document %s, which holds at most one doc_updates row after the copy", id)
		}
	}
}
