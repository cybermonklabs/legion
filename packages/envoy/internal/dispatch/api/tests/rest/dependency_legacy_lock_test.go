//go:build testhooks

package rest_test

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestDependencyLocksExcludeThePreviousRelease(t *testing.T) {
	t.Parallel()
	storetest.RequireLegacyLockBindings(t, []storetest.LegacyLock{
		{
			Name:       "project",
			Provenance: "854c264ee3aa8477c7c4077acd9e76796c06094d:packages/envoy/internal/dispatch/api/issue_parent.go:lockProjectIssueDependencies",
			Previous:   `select pg_advisory_xact_lock(hashtext('dispatch-issue-dependencies'), hashtext($1))`,
			Args:       []any{"MIXED"},
			Current: func(ctx context.Context, tx pgx.Tx) error {
				return core.LockProjectIssueDependenciesForTest(ctx, tx, "MIXED")
			},
			Bindings: storetest.LegacyHashtext | storetest.LegacyAdvisory,
		},
		{
			Name:       "deployment",
			Provenance: "854c264ee3aa8477c7c4077acd9e76796c06094d:packages/envoy/internal/dispatch/api/issue_parent.go:lockDeploymentIssueDependencies",
			Previous:   `select pg_advisory_xact_lock(hashtext('dispatch-issue-dependencies-deployment'), 0)`,
			Current:    core.LockDeploymentIssueDependencies,
			Bindings:   storetest.LegacyHashtext | storetest.LegacyAdvisory,
		},
	})
}
