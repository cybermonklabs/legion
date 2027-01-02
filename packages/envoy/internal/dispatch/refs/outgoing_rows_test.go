package refs

import (
	"context"
	"reflect"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestOutgoingRowsMatchesOutgoingWithoutVersions(t *testing.T) {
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
<<<<<<< 8070ef8d88344ac37717fec3ff8ef5c2ddf6e889
	insertReference(t, tx, "artifact", sourceID, "invented_future", "x#y")
||||||| f9254d1281db75fc7a68718569b4eb9b6cb87b37
	insertReference(t, tx, "artifact", sourceID, "future", "x#y")
=======
	insertReference(t, tx, "artifact", sourceID, "future", "x#y")
	stateTheLinks(t, tx)
>>>>>>> abac30f31911fe080cf79f8e00c72be0b2c83342

	full, err := Outgoing(ctx, tx, model.Actor{}, sourceID)
	if err != nil {
		t.Fatalf("Outgoing: %v", err)
	}
	rows, err := OutgoingRows(ctx, tx, model.Actor{}, sourceID)
	if err != nil {
		t.Fatalf("OutgoingRows: %v", err)
	}
	want := make([]model.OutgoingReference, len(full))
	for i, edge := range full {
		want[i] = edge
		if edge.Artifact != nil {
			copied := *edge.Artifact
			copied.Versions = nil
			want[i].Artifact = &copied
		}
	}
	if !reflect.DeepEqual(rows, want) {
		t.Fatalf("OutgoingRows = %#v\nwant %#v", rows, want)
	}
	if len(rows) != 4 {
		t.Fatalf("len(OutgoingRows) = %d, want 4 (resolved artifact, missing artifact, live block, issue)", len(rows))
	}
}
