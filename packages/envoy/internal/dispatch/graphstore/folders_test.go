package graphstore

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestFolderNodeAttributesOwnCreateEventAndGraphEdgesExclusion(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	alice := model.Actor{Kind: "user", ID: "alice"}
	at := time.Date(2026, 12, 10, 12, 5, 0, 0, time.UTC)

	if _, err := database.Pool.Exec(ctx, `
		insert into projects (key, name, default_assignee) values ('FLD', 'Folders', 'alice');
		insert into issues (key, project_key, number, title, created_by, rank)
		values ('FLD-1', 'FLD', 1, 'Folder store model', '{"kind":"user","id":"alice"}', 'U');
		insert into artifacts (id, issue_key, project_key, slug, name, kind, created_by)
		values ('11111111-1111-4111-8111-111111111111', 'FLD-1', 'FLD', 'notes-md', 'notes.md', 'doc', '{"kind":"user","id":"alice"}');
	`); err != nil {
		t.Fatalf("seed project, issue and artifact: %v", err)
	}
	var createEventID int64
	if err := database.Pool.QueryRow(ctx, `
		insert into events (issue_key, seq, type, actor, payload, notify)
		values ('FLD-1', 1, 'artifact.created', '{"kind":"user","id":"alice"}',
		        '{"artifact":{"id":"11111111-1111-4111-8111-111111111111"}}'::jsonb, false)
		returning id
	`).Scan(&createEventID); err != nil {
		t.Fatalf("seed artifact.created event: %v", err)
	}
	var readEventID *int64
	if err := database.Pool.QueryRow(ctx, `
		select `+OwnCreateEventSQL("a")+` from artifacts a where a.id = '11111111-1111-4111-8111-111111111111'::uuid
	`).Scan(&readEventID); err != nil {
		t.Fatalf("read OwnCreateEventSQL: %v", err)
	}
	if readEventID == nil || *readEventID != createEventID {
		t.Fatalf("OwnCreateEventSQL = %v, want %d", readEventID, createEventID)
	}

	const folderID = "22222222-2222-4222-8222-222222222222"
	const runID = "33333333-3333-4333-8333-333333333333"
	folderNode := FolderNode(folderID, "FLD", "Architecture", alice, at)
	if folderNode.Changed {
		t.Fatal("FolderNode.Changed = true, want false so graph_edges never surfaces changed_by_run for a folder")
	}
	attrTuples, err := AttributeTuples(folderNode)
	if err != nil {
		t.Fatalf("AttributeTuples(folderNode): %v", err)
	}
	tuples := append(attrTuples,
		Tuple{FromKind: KindFolder, FromID: folderID, Kind: TupleFolderOf, ToKind: KindIssue, ToID: "FLD-1", At: at, Who: alice, Asserted: true},
		Tuple{FromKind: KindArtifact, FromID: "FLD-1/notes-md", Kind: TupleInFolder, ToKind: KindFolder, ToID: folderID, At: at, Who: alice, Asserted: true},
	)
	runCtx := store.WithRun(ctx, runID)
	if err := pgx.BeginFunc(runCtx, database.Pool, func(tx pgx.Tx) error {
		return Write(runCtx, tx, []Node{folderNode}, tuples)
	}); err != nil {
		t.Fatalf("write folder node and tuples: %v", err)
	}

	decoded, held, err := ReadAnyNode(ctx, database.Pool, KindFolder, folderID)
	if err != nil || !held {
		t.Fatalf("ReadAnyNode folder: held=%v err=%v", held, err)
	}
	attrs, ok := decoded.Attributes.(FolderAttributes)
	if !ok || attrs.Name != "Architecture" {
		t.Fatalf("decoded attributes = %#v, want FolderAttributes{Name: \"Architecture\"}", decoded.Attributes)
	}
	if got := AttributeStructsDeclaring(SupertagFolder); got != 1 {
		t.Fatalf("AttributeStructsDeclaring(%q) = %d, want 1", SupertagFolder, got)
	}

	var leakedEdges int
	if err := database.Pool.QueryRow(ctx, `
		select count(*) from graph_edges
		where from_kind = $1 or to_kind = $1 or kind in ($2, $3)
	`, KindFolder, TupleFolderOf, TupleInFolder).Scan(&leakedEdges); err != nil {
		t.Fatalf("query graph_edges for folder relations: %v", err)
	}
	if leakedEdges != 0 {
		t.Fatalf("graph_edges surfaced %d folder/placement edge(s), want 0", leakedEdges)
	}
}
