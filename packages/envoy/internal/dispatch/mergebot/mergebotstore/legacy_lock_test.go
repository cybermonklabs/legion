package mergebotstore

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestStagingStartLocksExcludeThePreviousRelease(t *testing.T) {
	t.Parallel()
	storetest.RequireLegacyLockBindings(t, []storetest.LegacyLock{
		{
			Name: "staging starts", Provenance: "854c264ee3aa8477c7c4077acd9e76796c06094d:packages/envoy/internal/dispatch/mergebot/mergebotstore/staging.go:StartStaging",
			Previous: `select pg_advisory_xact_lock(hashtextextended($1,0))`, Args: []any{"example/binding"},
			Current:  func(ctx context.Context, tx pgx.Tx) error { return lockStagingStarts(ctx, tx, "example/binding") },
			Bindings: storetest.LegacyExtended | storetest.LegacyAdvisory | storetest.LegacySeedOverload,
		},
	})
}
