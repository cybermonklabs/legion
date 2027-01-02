package graphcensus

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestTheObjectBatchDistinguishesReplacedRowsWithTheSameCreationTime(t *testing.T) {
	database := storetest.Open(t)
	ctx := context.Background()
	at := time.Date(2026, 11, 1, 9, 0, 0, 0, time.UTC)
	seedIdentityIssue(t, database, at, model.Actor{Kind: "user", ID: "alice"})
	first := insertIdentityDocument(t, database, "alice", at)
	insertCreateEvent(t, database, 1, first)
	kind := objectKindOf(t, graphstore.KindArtifact)
	batch, err := readObjectNodes(ctx, database, kind, "", backfillBatch)
	if err != nil || len(batch) != 1 {
		t.Fatalf("read the first row: %d node(s), %v; want 1", len(batch), err)
	}
	if _, err := database.Pool.Exec(ctx, `delete from artifacts where id = $1`, first); err != nil {
		t.Fatal(err)
	}
	second := insertIdentityDocument(t, database, "carol", at)
	insertCreateEvent(t, database, 2, second)
	written, err := writeObjectBatch(ctx, database, kind, batch)
	if err != nil {
		t.Fatal(err)
	}
	if written.Nodes != 0 {
		t.Errorf("the stale batch wrote %d node(s) for a different document UUID with the same created_at; want none", written.Nodes)
	}
	if node, held, err := graphstore.ReadNode[graphstore.NoAttributes](ctx, database.Pool, graphstore.KindArtifact, "IDEN-1/notes-md"); err != nil || held {
		t.Errorf("the stale batch left node %+v (held %t, %v), want no node describing the removed row", node, held, err)
	}
}

func TestObjectRowStandsReadsTheRowOfItsKind(t *testing.T) {
	database := storetest.Open(t)
	ctx := context.Background()
	at := time.Date(2026, 11, 1, 9, 0, 0, 0, time.UTC)
	seedIdentityIssue(t, database, at, model.Actor{Kind: "user", ID: "alice"})
	insertIdentityDocument(t, database, "alice", at)
	for _, row := range []struct {
		kind, id string
		want     bool
	}{
		{graphstore.KindIssue, "IDEN-1", true},
		{graphstore.KindIssue, "IDEN-2", false},
		{graphstore.KindArtifact, "IDEN-1/notes-md", true},
		{graphstore.KindArtifact, "IDEN-1", false},
		{graphstore.KindPerson, "alice", false},
	} {
		stands, err := ObjectRowStands(ctx, database.Pool, row.kind, row.id)
		if err != nil || stands != row.want {
			t.Errorf("ObjectRowStands(%s, %q) = %t, %v; want %t and no error", row.kind, row.id, stands, err, row.want)
		}
	}
}
