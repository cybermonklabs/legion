package docs

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestQueueVersionStoresTheStampItsPreparedSeedCarries(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	seed := mustPrepareSeed(t, "# A seeded document\n")
	// No document tree has this token. Storing it proves the ledger did not hash the tree again.
	const token = "prepared-stamp-sentinel"
	seed.rendered.seed.stamp.Token = new(token)
	actor := model.Actor{Kind: "user", ID: "alice"}
	var version model.Version
	if err := joinedWrite(service, func(ctx context.Context) error {
		markdown, err := service.SeedText(ctx, artifactID, seed, actor)
		if err != nil {
			return err
		}
		version, err = ledgerFrom(ctx).QueueVersion(ctx, artifactID, markdown, []model.Actor{actor}, nil)
		return err
	}); err != nil {
		t.Fatalf("seed and queue a version: %v", err)
	}
	var stored *string
	if err := service.store.Pool.QueryRow(context.Background(), `
		select document_token from artifact_versions where artifact_id = $1 and number = $2
	`, artifactID, version.Number).Scan(&stored); err != nil {
		t.Fatalf("read the stored token: %v", err)
	}
	if stored == nil || *stored != token {
		t.Fatalf("stored token = %v, want %q", stored, token)
	}
}
