package docs

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const deferredItems = deferBlockIndexBlocks + 1

func deferredList(items int) string {
	var body strings.Builder
	for item := 1; item < items; item++ {
		body.WriteString("- x\n")
	}
	body.WriteString("- The last item, which cites dispatch://CORE-2.\n")
	return body.String()
}

func writeDocumentThroughTheRequestPath(t *testing.T, service *Service, database *store.Store, slug, markdown string) string {
	t.Helper()
	return writeDocumentThroughTheRequestPathAs(t, service, database, "", slug, markdown)
}

func writeDocumentThroughTheRequestPathAs(t *testing.T, service *Service, database *store.Store, id, slug, markdown string) string {
	t.Helper()
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the document write: %v", err)
	}
	defer tx.Rollback(ctx)
	alice := model.Actor{Kind: "user", ID: "alice"}
	refKey := graphstore.ArtifactRefKey("CORE-1", "CORE", "", slug)
	createdAt, err := graphstore.StatementTime(ctx, tx, graphstore.KindArtifact, refKey)
	if err != nil {
		t.Fatalf("read the time of document %s: %v", slug, err)
	}
	documentNode := graphstore.PlanUncaused([]graphstore.Node{graphstore.ArtifactNode(refKey, "CORE", "", alice, createdAt)}, nil)
	if err := store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
		graphstore.QueueNodes(b, documentNode)
		return nil
	}); err != nil {
		t.Fatalf("write the node of document %s: %v", slug, err)
	}
	var artifactID string
	if err := tx.QueryRow(ctx, `
		insert into artifacts (id, issue_key, project_key, slug, name, kind, is_primary, created_by, created_at)
		values (coalesce(nullif($3, '')::uuid, gen_random_uuid()), 'CORE-1', 'CORE', $1, $1 || '.md', 'doc', false, '{"kind":"user","id":"alice"}', $2)
		returning id::text
	`, slug, createdAt, id).Scan(&artifactID); err != nil {
		t.Fatalf("create document %s: %v", slug, err)
	}
	joined, ledger := service.Join(ctx, tx)
	defer ledger.Discard()
	stored, err := service.SeedText(joined, artifactID, markdown, alice)
	if err != nil {
		t.Fatalf("seed %s: %v", slug, err)
	}
	if _, err := tx.Exec(ctx, `
		insert into artifact_versions (artifact_id, number, markdown, authors)
		values ($1, 1, $2, '[{"kind":"user","id":"alice"}]')
	`, artifactID, stored.Markdown); err != nil {
		t.Fatalf("write version 1 of %s: %v", slug, err)
	}
	_, write, err := service.IndexDocumentReferences(joined, artifactID, 1, stored.Markdown)
	if err != nil {
		t.Fatalf("index the references of %s: %v", slug, err)
	}
	payload, err := json.Marshal(map[string]any{"artifact": map[string]any{"id": artifactID}})
	if err != nil {
		t.Fatalf("encode the created event's payload: %v", err)
	}
	event, err := documentEvent(ctx, tx, "artifact.created", payload)
	if err != nil {
		t.Fatalf("record the document's event: %v", err)
	}
	if err := causeInWritePhase(joined, tx, documentNode, event); err != nil {
		t.Fatalf("append what the document's node write stated: %v", err)
	}
	if err := causeInWritePhase(joined, tx, write, event); err != nil {
		t.Fatalf("append what the write's block index stated: %v", err)
	}
	if err := ledger.Commit(ctx); err != nil {
		t.Fatalf("commit the document write: %v", err)
	}
	return artifactID
}

func causeInWritePhase(ctx context.Context, tx pgx.Tx, written graphstore.Uncaused, event int64) error {
	return write(ctx, tx, func(b *store.WriteBatch) error {
		graphstore.QueueCaused(b, written, event)
		return nil
	})
}

func countRows(t *testing.T, database *store.Store, table, artifactID string) int {
	t.Helper()
	var count int
	if err := database.Pool.QueryRow(context.Background(),
		`select count(*) from `+table+` where artifact_id = $1`, artifactID).Scan(&count); err != nil {
		t.Fatalf("count the rows of %s for %s: %v", table, artifactID, err)
	}
	return count
}

func countBlockLinks(t *testing.T, database *store.Store, artifactID string) int {
	t.Helper()
	var count int
	if err := database.Pool.QueryRow(context.Background(), `
		select count(*) from text_links where from_kind = 'artifact' and from_id = $1 and block_id <> ''
	`, artifactID).Scan(&count); err != nil {
		t.Fatalf("count the links of the blocks of %s: %v", artifactID, err)
	}
	return count
}

func countBlockNodes(t *testing.T, database *store.Store, artifactID string) int {
	t.Helper()
	var count int
	if err := database.Pool.QueryRow(context.Background(), `
		select count(*) from graph_nodes n
		join artifacts a on a.id = $1::uuid
		where n.kind = $2 and n.id like a.ref_key || '#%'
	`, artifactID, refs.BlockNodeKind).Scan(&count); err != nil {
		t.Fatalf("count the block nodes of %s: %v", artifactID, err)
	}
	return count
}

func documentRefs(t *testing.T, database *store.Store, document string) string {
	t.Helper()
	var held string
	if err := database.Pool.QueryRow(context.Background(), `
		select coalesce(string_agg(to_kind || ':' || to_id, ', ' order by to_kind, to_id), '')
		from (select distinct to_kind, to_id from text_links where from_kind = 'artifact' and from_id = $1) cited
	`, document).Scan(&held); err != nil {
		t.Fatalf("read the links of %s: %v", document, err)
	}
	return held
}
