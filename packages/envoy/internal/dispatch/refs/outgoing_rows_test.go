package refs

import (
	"context"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestOutgoingRowsNamesEachCitedItemOnceInOrderWithItsDocument(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin fixture transaction: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	createReferenceProject(t, tx, "CORE")
	createReferenceIssue(t, tx, "CORE-1", "CORE")
	sourceID, _ := createReferenceArtifact(t, tx, "CORE-1", "CORE", "source")
	targetID, targetKey := createReferenceArtifact(t, tx, "", "CORE", "target")
	for number := 1; number <= 3; number++ {
		if _, err := tx.Exec(ctx, `
			insert into artifact_versions (artifact_id, number, markdown, authors, named)
			values ($1::uuid, $2::int, '# v' || $2::int::text, '[{"kind":"user","id":"alice"}]'::jsonb, $3)
		`, targetID, number, number == 1); err != nil {
			t.Fatalf("insert target version %d: %v", number, err)
		}
	}
	liveBlockNode := targetKey + "#live"
	if _, err := tx.Exec(ctx, `
		insert into document_blocks (artifact_id, block_id, node_id, type, text_sha256, excerpt, changed_version, changed_at)
		values ($1::uuid, 'live', $2, 'requirement', 'sha-live', 'Live block.', 3, now())
	`, targetID, liveBlockNode); err != nil {
		t.Fatalf("insert live block: %v", err)
	}

	insertReference(t, tx, "artifact", sourceID, "artifact", targetKey)
	insertReference(t, tx, "artifact", sourceID, "artifact", "CORE-1/missing")
	insertReference(t, tx, "artifact", sourceID, "block", liveBlockNode)
	insertReference(t, tx, "artifact", sourceID, "block", targetKey+"#gone")
	insertReference(t, tx, "artifact", sourceID, "issue", "CORE-1")
	insertReference(t, tx, "artifact", sourceID, "future", "x#y")

	rows, err := OutgoingRows(ctx, tx, model.Actor{}, sourceID)
	if err != nil {
		t.Fatalf("OutgoingRows: %v", err)
	}
	type cited struct{ kind, id, document, refKey, slug, project string }
	got := make([]cited, 0, len(rows))
	for _, row := range rows {
		names := cited{kind: row.Kind, id: row.ToID}
		if row.Artifact != nil {
			names.document, names.refKey, names.slug, names.project = row.Artifact.ID, row.Artifact.RefKey, row.Artifact.Slug, row.Artifact.Project
			if row.Artifact.Kind != "doc" || row.Artifact.CreatedBy.ID != "alice" || row.Artifact.Versions != nil {
				t.Errorf("the document of %s %s = %#v, want alice's doc with no versions", row.Kind, row.ToID, row.Artifact)
			}
		}
		got = append(got, names)
	}
	want := []cited{
		{kind: "artifact", id: "CORE-1/missing"},
		{kind: "artifact", id: targetKey, document: targetID, refKey: targetKey, slug: "target", project: "CORE"},
		{kind: "block", id: liveBlockNode, document: targetID, refKey: targetKey, slug: "target", project: "CORE"},
		{kind: "issue", id: "CORE-1"},
	}
	if !slices.Equal(got, want) {
		t.Fatalf("OutgoingRows names %v\nwant %v", got, want)
	}
}
