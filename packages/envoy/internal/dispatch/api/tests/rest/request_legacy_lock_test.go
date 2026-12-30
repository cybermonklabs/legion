//go:build testhooks

package rest_test

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestRequestLocksExcludeEarlierBuilds(t *testing.T) {
	t.Parallel()
	const previous = "854c264ee3aa8477c7c4077acd9e76796c06094d:packages/envoy/internal/dispatch/api/"
	const main = "69fb9505be6f08b24993bef3f2ac4f61ff609cd4:packages/envoy/internal/dispatch/api/"
	storetest.RequireLegacyLockBindings(t, []storetest.LegacyLock{
		{
			Name: "agent artifacts", Provenance: previous + "agent_artifacts.go:lockAgentArtifacts",
			Previous: `select pg_advisory_xact_lock(hashtext('agent-artifacts:' || $1))`, Args: []any{"ses_binding"},
			Current: func(ctx context.Context, tx pgx.Tx) error {
				return core.LockAgentArtifactsForTest(ctx, tx, "ses_binding")
			},
			Bindings: storetest.LegacyHashtext | storetest.LegacyConcat | storetest.LegacyAdvisory,
		},
		{
			Name: "spec terms", Provenance: previous + "spec_terms.go:lockSpecTerms",
			Previous: `select pg_advisory_xact_lock(hashtext('spec-terms:' || $1))`, Args: []any{"BIND-1"},
			Current:  func(ctx context.Context, tx pgx.Tx) error { return core.LockSpecTermsForTest(ctx, tx, "BIND-1") },
			Bindings: storetest.LegacyHashtext | storetest.LegacyConcat | storetest.LegacyAdvisory,
		},
		{
			Name: "session moves", Provenance: main + "session_moves.go:lockSessionMoves",
			Previous: `select pg_advisory_xact_lock(hashtextextended('session-moves:' || $1, 0))`, Args: []any{"ses_binding"},
			Current:  func(ctx context.Context, tx pgx.Tx) error { return api.LockSessionMovesForTest(ctx, tx, "ses_binding") },
			Bindings: storetest.LegacyExtended | storetest.LegacyConcat | storetest.LegacyAdvisory | storetest.LegacySeedOverload,
		},
		{
			Name: "person marks exclusive", Provenance: previous + "state.go:lockPersonMarks",
			Previous: `select pg_advisory_xact_lock($1, hashtext($2::text))`, Args: []any{int32(0x4D41524B), "marks@example.test"},
			Current: func(ctx context.Context, tx pgx.Tx) error {
				return core.LockPersonMarks(ctx, tx, "marks@example.test", core.MarksAlone)
			},
			Bindings: storetest.LegacyHashtext | storetest.LegacyAdvisory | storetest.LegacyTextCast,
		},
		{
			Name: "person marks prior writer current reader", Provenance: previous + "state.go:lockPersonMarks exclusive",
			Previous: `select pg_advisory_xact_lock($1, hashtext($2::text))`, Args: []any{int32(0x4D41524B), "marks@example.test"},
			Current: func(ctx context.Context, tx pgx.Tx) error {
				return core.LockPersonMarks(ctx, tx, "marks@example.test", core.MarksBesideTheInbox)
			},
			Bindings: storetest.LegacyHashtext | storetest.LegacyAdvisory | storetest.LegacyTextCast,
		},
		{
			Name: "person marks prior reader current writer", Provenance: previous + "state.go:lockPersonMarks shared",
			Previous: `select pg_advisory_xact_lock_shared($1, hashtext($2::text))`, Args: []any{int32(0x4D41524B), "marks@example.test"},
			Current: func(ctx context.Context, tx pgx.Tx) error {
				return core.LockPersonMarks(ctx, tx, "marks@example.test", core.MarksAlone)
			},
			Bindings: storetest.LegacyHashtext | storetest.LegacyAdvisory | storetest.LegacyTextCast,
		},
	})
}
