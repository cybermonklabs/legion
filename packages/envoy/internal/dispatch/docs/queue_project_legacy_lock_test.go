package docs

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestDocumentQueueAndProjectLocksExcludeThePreviousRelease(t *testing.T) {
	t.Parallel()
	const provenance = "854c264ee3aa8477c7c4077acd9e76796c06094d:packages/envoy/internal/dispatch/docs/"
	storetest.RequireLegacyLockBindings(t, []storetest.LegacyLock{
		{
			Name: "conditional edit queue", Provenance: provenance + "conditional_edit_queue.go:conditionalEditQueueLock",
			Previous: `select pg_advisory_xact_lock($1, hashtext($2))`, Args: []any{int32(0x51554555), "queue-binding"},
			Current:  func(ctx context.Context, tx pgx.Tx) error { return lockConditionalEditQueue(ctx, tx, "queue-binding") },
			Bindings: storetest.LegacyHashtext | storetest.LegacyAdvisory,
		},
		{
			Name: "project artifacts", Provenance: provenance + "new_document.go:LockProjectArtifacts",
			Previous: `select pg_advisory_xact_lock(hashtext('project-artifacts:' || $1))`, Args: []any{"BIND"},
			Current:  func(ctx context.Context, tx pgx.Tx) error { return LockProjectArtifacts(ctx, tx, "BIND") },
			Bindings: storetest.LegacyHashtext | storetest.LegacyConcat | storetest.LegacyAdvisory,
		},
	})
}
