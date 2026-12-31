//go:build testhooks

package docs

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

func (g *generatedReplay) indexSeed(t *testing.T, artifactID string, seed *pmdoc.Node) {
	t.Helper()
	ctx := context.Background()
	markdown, blocks, err := documentBlocks(seed)
	if err != nil {
		t.Fatalf("read the blocks of the seed of %s: %v", artifactID, err)
	}
	tx, err := g.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the index of version 1 of %s: %v", artifactID, err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var versionAt time.Time
	if err := tx.QueryRow(ctx, `select created_at from artifact_versions where artifact_id = $1 and number = 1`, artifactID).Scan(&versionAt); err != nil {
		t.Fatalf("read version 1 of %s: %v", artifactID, err)
	}
	if _, _, err := g.service.indexRenderedVersion(ctx, tx, artifactID, 1, versionAt, markdown, blockOffsetsOf(blocks), nil, nil, nil); err != nil {
		t.Fatalf("index version 1 of %s: %v", artifactID, err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the index of version 1 of %s: %v", artifactID, err)
	}
}

func (g *generatedReplay) holdRepeatedIDIndexed(t *testing.T, artifactID string, seed *pmdoc.Node) {
	t.Helper()
	seen := map[string]bool{}
	repeated := ""
	for _, block := range seed.Children {
		if id := block.ID(); id != "" && seen[id] && repeated == "" {
			repeated = id
		}
		seen[block.ID()] = true
	}
	if repeated == "" {
		t.Fatalf("the seed of %s holds no repeated block id for the index to hold", artifactID)
	}
	var indexed bool
	if err := g.database.Pool.QueryRow(context.Background(), `
		select exists (select 1 from document_blocks where artifact_id = $1 and block_id = $2)
	`, artifactID, repeated).Scan(&indexed); err != nil {
		t.Fatalf("read the index of %s: %v", artifactID, err)
	}
	if !indexed {
		t.Fatalf("the index of %s holds no row of the repeated block id %s before the first write", artifactID, repeated)
	}
}
