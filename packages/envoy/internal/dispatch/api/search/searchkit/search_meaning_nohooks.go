//go:build !testhooks

package searchkit

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type meaningConnTestHooks struct{}

func (*meaningConnTestHooks) beforeItem(context.Context, *meaningQueue, core.MeaningRole, *meaningItem) (queue func(*pgx.Batch)) {
	return func(*pgx.Batch) {}
}

func (*Server) aroundMeaningGraphKind(kind store.MeaningGraphKind) store.MeaningGraphKind {
	return kind
}

func (*Server) aroundMeaningFilteredBudget(_ string, budget core.MeaningFilteredBudget) core.MeaningFilteredBudget {
	return budget
}

func (*Server) aroundMeaningHelpers(count int) int { return count }

func (*meaningQueue) beforeArmsOpen(snapshot, settings string) (string, string) {
	return snapshot, settings
}

func (*meaningQueue) afterLocks(context.Context, core.MeaningRole) {}

func (*meaningQueue) aroundMissing(leftOut bool) bool { return leftOut }

func (*meaningQueue) aroundShared(_ core.MeaningRole, shared *[]*meaningItem) *[]*meaningItem {
	return shared
}

func (*meaningQueue) aroundColdTimeout(timeout, _ time.Duration) time.Duration { return timeout }

func (*meaningQueue) aroundItemSQL(sql string) string { return sql }

func (*meaningQueue) aroundUntested(untested bool) bool { return untested }

func (*meaningQueue) aroundWalkSettings(settings []core.MeaningSetting) []core.MeaningSetting {
	return settings
}

func (*meaningQueue) beforeFilteredItem(*meaningItem, time.Duration) {}

func (*meaningQueue) afterFilteredPass(*meaningFilteredPassState) {}
