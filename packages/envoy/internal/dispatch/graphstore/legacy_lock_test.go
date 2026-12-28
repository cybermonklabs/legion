package graphstore

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestLensKindLocksExcludeThePreviousRelease(t *testing.T) {
	t.Parallel()
	kind := LensKind{ID: "binding-lens", Words: "A lens whose writes exclude earlier builds.", Source: "legacy_lock_test.go", Reference: "TestLensKindLocksExcludeThePreviousRelease"}
	storetest.RequireLegacyLockBindings(t, []storetest.LegacyLock{
		{
			Name: "lens kind", Provenance: "854c264ee3aa8477c7c4077acd9e76796c06094d:packages/envoy/internal/dispatch/graphstore/lens_catalogue.go:AddLensKind",
			Previous: `select pg_advisory_xact_lock(hashtext('lens-kind:' || $1))`, Args: []any{kind.ID},
			Current: func(ctx context.Context, tx pgx.Tx) error {
				_, err := AddLensKind(ctx, tx, kind, time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC))
				return err
			},
			Bindings: storetest.LegacyHashtext | storetest.LegacyConcat | storetest.LegacyAdvisory,
		},
	})
}
