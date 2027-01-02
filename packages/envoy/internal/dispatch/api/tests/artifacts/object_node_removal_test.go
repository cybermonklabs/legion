//go:build testhooks

package artifacts_test

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func TestARemovedDocumentsNodeIsGoneAndItsAddressIsTakenAgain(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	issue := apitest.CreateInteractionIssue(t, handler, "RMV", "A document removed and made again", "The spec.\n")

	first := apitest.EmptyDocument(t, handler, issue.Key, "Scratch.md")
	created := artifactEvent(t, database, "artifact.created", first.ID)
	requireDocumentNode(t, database, first.RefKey, graphstore.StateLive, created)

	apitest.RemovedDocument(t, handler, first.ID)
	removed := artifactEvent(t, database, "artifact.removed", first.ID)
	requireDocumentNode(t, database, first.RefKey, graphstore.StateGone, removed)

	second := apitest.EmptyDocument(t, handler, issue.Key, "Scratch.md")
	if second.RefKey != first.RefKey {
		t.Fatalf("the second document took the address %q, want the removed one's %q, so this test proves nothing", second.RefKey, first.RefKey)
	}
	remade := artifactEvent(t, database, "artifact.created", second.ID)
	requireDocumentNode(t, database, second.RefKey, graphstore.StateLive, remade)

	history, err := graphstore.History(context.Background(), database.Pool, graphstore.KindArtifact, first.RefKey, graphstore.AttributeState)
	if err != nil {
		t.Fatalf("read the state history of %s: %v", first.RefKey, err)
	}
	var stated []string
	for _, tuple := range history {
		stated = append(stated, tuple.ToID)
		if tuple.SourceEvent != created && tuple.SourceEvent != removed && tuple.SourceEvent != remade {
			t.Errorf("a state tuple of %s names event %d, which is none of the three writes", first.RefKey, tuple.SourceEvent)
		}
	}
	if want := []string{graphstore.StateLive, graphstore.StateGone, graphstore.StateLive}; !apitest.EqualStrings(stated, want) {
		t.Errorf("the node of %s states %v over its life, want %v", first.RefKey, stated, want)
	}
}

func TestARemovalOfADocumentWithNoNodeDatesTheNodeAtItsCreation(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		created func(t *testing.T, database *store.Store) time.Time
	}{
		{"a row of the past", func(*testing.T, *store.Store) time.Time { return time.Date(2026, 11, 1, 9, 0, 0, 0, time.UTC) }},
		{"a row dated past the database's clock", func(t *testing.T, database *store.Store) time.Time {
			var ahead time.Time
			if err := database.Pool.QueryRow(context.Background(), `select clock_timestamp() + interval '1 hour'`).Scan(&ahead); err != nil {
				t.Fatalf("read the database's clock an hour on: %v", err)
			}
			return ahead.UTC().Truncate(time.Microsecond)
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			handler, database := testserver.NewTestHandlerWithStore(t)
			ctx := context.Background()
			issue := apitest.CreateInteractionIssue(t, handler, "RMN", "A document an earlier build made", "The spec.\n")
			document := apitest.EmptyDocument(t, handler, issue.Key, "Scratch.md")
			created := row.created(t, database)
			if _, err := database.Pool.Exec(ctx, `
				with tuples as (delete from graph_tuples where (from_kind = 'artifact' and from_id = $1) or (to_kind = 'artifact' and to_id = $1))
				delete from graph_nodes where kind = 'artifact' and id = $1
			`, document.RefKey); err != nil {
				t.Fatalf("take the document's node away: %v", err)
			}
			if _, err := database.Pool.Exec(ctx, `
				update artifacts set created_by = '{"kind":"user","id":"bob"}', created_at = $2 where id = $1
			`, document.ID, created); err != nil {
				t.Fatalf("make the document an earlier build's: %v", err)
			}

			apitest.RemovedDocument(t, handler, document.ID)
			removed := artifactEvent(t, database, "artifact.removed", document.ID)
			requireDocumentNode(t, database, document.RefKey, graphstore.StateGone, removed)
			node, _, err := graphstore.ReadNode[graphstore.NoAttributes](ctx, database.Pool, graphstore.KindArtifact, document.RefKey)
			if err != nil {
				t.Fatalf("read the node of %s: %v", document.RefKey, err)
			}
			if !node.MadeAt.Equal(created) || node.MadeBy.ID != "bob" {
				t.Errorf("the node of %s is made by %s at %s, want bob at the row's created_at %s", document.RefKey, node.MadeBy.ID, node.MadeAt, created)
			}
			history, err := graphstore.History(ctx, database.Pool, graphstore.KindArtifact, document.RefKey, graphstore.AttributeState)
			if err != nil || len(history) != 2 {
				t.Fatalf("read the state history of %s: %d tuple(s), %v; want live then gone", document.RefKey, len(history), err)
			}
			if live := history[0]; live.ToID != graphstore.StateLive || live.SourceEvent != graphstore.NoEvent || !live.At.Equal(created) || live.Who.ID != "bob" {
				t.Errorf("the first state tuple of %s is %+v, want live at the sentinel, at the row's created_at and by bob", document.RefKey, live)
			}
			if gone := history[1]; gone.Who.ID != "alice" || !gone.At.After(created) {
				t.Errorf("the gone tuple of %s is %+v, want it by alice, the person who removed it, past the row's created_at %s", document.RefKey, gone, created)
			}
		})
	}
}

func requireDocumentNode(t *testing.T, database *store.Store, refKey, state string, event int64) {
	t.Helper()
	ctx := context.Background()
	node, held, err := graphstore.ReadNode[graphstore.NoAttributes](ctx, database.Pool, graphstore.KindArtifact, refKey)
	if err != nil || !held {
		t.Fatalf("the store holds no node of %s (held %t, %v)", refKey, held, err)
	}
	if node.State != state || node.SourceEvent != event {
		t.Errorf("the node of %s is %s and caused by event %d, want %s and event %d", refKey, node.State, node.SourceEvent, state, event)
	}
	history, err := graphstore.History(ctx, database.Pool, graphstore.KindArtifact, refKey, graphstore.AttributeState)
	if err != nil || len(history) == 0 {
		t.Fatalf("read the state history of %s: %d tuple(s), %v", refKey, len(history), err)
	}
	if newest := history[len(history)-1]; newest.ToID != state || newest.SourceEvent != event {
		t.Errorf("the newest state tuple of %s states %s under event %d, want %s under event %d", refKey, newest.ToID, newest.SourceEvent, state, event)
	}
}

func artifactEvent(t *testing.T, database *store.Store, eventType, artifactID string) int64 {
	t.Helper()
	var id int64
	if err := database.Pool.QueryRow(context.Background(), `
		select id from events where type = $1 and payload->'artifact'->>'id' = $2 order by id desc limit 1
	`, eventType, artifactID).Scan(&id); err != nil {
		t.Fatalf("read the %s event of %s: %v", eventType, artifactID, err)
	}
	return id
}

func TestADeletedDocumentsNodeStaysLiveThroughItsDeleteAndItsRestore(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{
		DocumentsTestOptions: apitest.DocumentsTestOptions{DocumentDeleteFile: apitest.DocumentDeleteOn(t)},
	})
	issue := apitest.CreateInteractionIssue(t, handler, "MARK", "A document deleted and restored", "The spec.\n").Key
	document := apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue, "notes.md", "# Notes\n\nWritten in.\n").Artifact
	created := artifactEvent(t, database, "artifact.created", document.ID)
	requireDocumentNode(t, database, document.RefKey, "live", created)

	apitest.RemovedDocument(t, handler, document.ID)
	requireDeletedBy(t, database, document.ID, "user", "alice")
	requireDocumentNode(t, database, document.RefKey, "live", created)
	apitest.RestoredDocument(t, handler, document.ID)
	requireDocumentNode(t, database, document.RefKey, "live", created)

	history, err := graphstore.History(t.Context(), database.Pool, graphstore.KindArtifact, document.RefKey, graphstore.AttributeState)
	if err != nil || len(history) != 1 {
		t.Fatalf("artifact state history after delete and restore: %v, err=%v, want the one original state", history, err)
	}
}
