//go:build !testhooks

package store

import (
	"context"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/pgmigrate"

	"github.com/sjawhar/envoy/internal/dispatch/platform/ownerrule"
)

func observerStatements() []string { return nil }

type requestObservation struct{}

func newRequestObservation() requestObservation { return requestObservation{} }

func (requestObservation) observer(*viewerSettings, *txRole) txObserver { return txObserver{} }

type txObserver struct{}

func (txObserver) see(context.Context, string, []any) {}

func (txObserver) seeBatch(context.Context, *pgx.Batch) {}

func (requestObservation) observeBatch(context.Context, *viewerSettings, []*pgx.QueuedQuery) {}

// NoteMountedRoute does nothing: only a build with the test hooks has an observer of mounted routes.
func NoteMountedRoute(string) {}

func observeRequestViewer(_ context.Context, tx pgx.Tx, _ string) (pgx.Tx, error) { return tx, nil }

func observeViewedBatch(context.Context, string) ([]*pgx.QueuedQuery, func(pgx.BatchResults) (pgx.BatchResults, error)) {
	return nil, func(results pgx.BatchResults) (pgx.BatchResults, error) { return results, nil }
}

func observedSteps(_ context.Context, steps BeforeCommit) BeforeCommit { return steps }

type openHooks struct{}

func (*openHooks) check(failed error) error { return failed }

func (*openHooks) sizes(sizes effectivePoolSizes) effectivePoolSizes { return sizes }

func (*openHooks) configure(*pgxpool.Config) {}

func (*openHooks) forStore() storeHooks { return storeHooks{} }

type GeneratorMarks struct{}

type storeHooks struct{}

func (*storeHooks) largeTable(bound int64) int64 { return bound }

func (*storeHooks) migrationsFor(embedded []pgmigrate.Migration) []pgmigrate.Migration {
	return embedded
}

func (*storeHooks) retiredFor(listed []retiredIndex) []retiredIndex { return listed }

func (*storeHooks) alsoRetires(IndexName) bool { return false }

func (*storeHooks) beforeBaselineRun(context.Context) {}

func (*storeHooks) afterBaselineRecord(context.Context) {}

func (*storeHooks) afterStatement(_ context.Context, _ *pgx.Conn, failed error) error { return failed }

func (*storeHooks) afterFailedOwedBuild(context.Context, IndexName) {}

func (*storeHooks) beforeRetirementCheck(context.Context, string) {}

func (*storeHooks) afterRetirementDrop(context.Context, string) {}

func (*storeHooks) beforeRetirementCommit(context.Context, string) {}

func (*storeHooks) afterSearchIndexStatement(_ context.Context, _ string, failed error) error {
	return failed
}

func (*storeHooks) readRoleFor(role string) string { return role }

func (*storeHooks) beforeStepCommit(context.Context, pgx.Tx) {}

type dbSamplerHooks struct{}

func (*dbSamplerHooks) afterLoad() {}

func afterUndeclaredRule(context.Context, string, ownerrule.Rule) {}

func sessionStepRows(_ context.Context, rows int) int { return rows }

func afterSessionStep(context.Context, SessionTuplesState) error { return nil }

func keepEntryBeforeDirectPosts(string, RowSecurityTable) {}
