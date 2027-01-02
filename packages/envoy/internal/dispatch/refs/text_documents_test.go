package refs

import (
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// PostgreSQL plans a statement anew in its first five runs on a connection, and in each later one where the
// plan that it could keep looks dearer.
func TestTheDocumentOfATextIsReadByAPlanThatTheConnectionKeeps(t *testing.T) {
	t.Parallel()
	conn, err := storetest.Open(t).Pool.Acquire(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	caller := model.Actor{Kind: "user", ID: "alice", Credential: &model.Credential{Scopes: model.Scopes}}
	for _, kind := range []string{"ask", "comment", "message"} {
		var statement string
		for range 8 {
			batch := &pgx.Batch{}
			if err := QueueTextDocuments(t.Context(), batch, caller, []TextSource{{Kind: kind, ID: uuid.NewString()}}, map[TextSource]string{}); err != nil {
				t.Fatal(err)
			}
			statement = batch.QueuedQueries[0].SQL
			if err := conn.SendBatch(t.Context(), batch).Close(); err != nil {
				t.Fatalf("read the document of one %s: %v", kind, err)
			}
		}
		var kept, fresh int
		if err := conn.QueryRow(t.Context(), `select generic_plans, custom_plans from pg_prepared_statements where statement = $1`, statement).Scan(&kept, &fresh); err != nil {
			t.Fatalf("read how the document of one %s was planned: %v", kind, err)
		}
		if fresh > 5 || kept == 0 {
			t.Errorf("after 8 more reads of the document of one %s, the connection has planned the statement anew %d times and kept its plan %d times, want 5 and the rest", kind, fresh, kept)
		}
	}
}
