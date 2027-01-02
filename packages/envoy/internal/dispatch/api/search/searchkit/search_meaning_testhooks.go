//go:build testhooks

package searchkit

import (
	"context"
	"slices"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// meaningConnTestHooks holds the number by which a test tells a helper's connection from the others.
// The search's own connection has the number 0.
type meaningConnTestHooks struct{ number int }

var meaningConnsNumbered atomic.Int64

func (h *meaningConnTestHooks) beforeItem(ctx context.Context, q *meaningQueue, role core.MeaningRole, item *meaningItem) (queue func(*pgx.Batch)) {
	if q.s.Hooks.BeforeMeaningItem == nil {
		return func(*pgx.Batch) {}
	}
	if role != meaningConn0 && h.number == 0 {
		h.number = int(meaningConnsNumbered.Add(1))
	}
	seen := core.MeaningItemSeen{Conn: h.number, Role: role, Kind: item.kind, Graph: item.arm.graph.Key, Projects: item.reads(),
		Cold: item.cold, Filtered: item.filteredPath()}
	if seen.Cold || seen.Filtered != 0 {
		q.mu.Lock()
		seen.Share = q.shareLocked(q.clock.Now())
		q.mu.Unlock()
	}
	extra := q.s.Hooks.BeforeMeaningItem(ctx, seen)
	return func(batch *pgx.Batch) {
		for _, sql := range extra {
			batch.Queue(sql)
		}
	}
}

func (s *Server) aroundMeaningGraphKind(kind store.MeaningGraphKind) store.MeaningGraphKind {
	switch {
	case s.Hooks.ForceMeaningVectorWalk, s.Hooks.MeaningVectorExactWindows < 0:
		kind.ExactBound = 0
	case s.Hooks.MeaningVectorExactWindows > 0:
		kind.ExactBound = int(s.Hooks.MeaningVectorExactWindows)
	}
	if s.Hooks.MeaningGraphTuning != nil {
		kind = s.Hooks.MeaningGraphTuning(kind)
	}
	return kind
}

func (s *Server) aroundMeaningFilteredBudget(graph string, budget core.MeaningFilteredBudget) core.MeaningFilteredBudget {
	if s.Hooks.MeaningFilteredTuning == nil {
		return budget
	}
	return s.Hooks.MeaningFilteredTuning(graph, budget)
}

func (s *Server) aroundSearchSeen(seen searchSeen) searchSeen {
	if s.Hooks.SearchSeenUnlimited {
		seen.projects = append(slices.Clone(seen.projects), "*")
	}
	return seen
}

func (s *Server) aroundMeaningHelpers(count int) int {
	switch {
	case s.Hooks.MeaningArmsInline:
		return 0
	case s.Hooks.MeaningQueueHelpers != 0:
		return max(s.Hooks.MeaningQueueHelpers, 0)
	}
	return count
}

func (q *meaningQueue) beforeArmsOpen(snapshot, settings string) (string, string) {
	if q.s.Hooks.BeforeMeaningArmsOpen == nil {
		return snapshot, settings
	}
	return q.s.Hooks.BeforeMeaningArmsOpen(snapshot, settings)
}

func (q *meaningQueue) afterLocks(ctx context.Context, role core.MeaningRole) {
	if role == meaningFirstHelper && q.s.Hooks.AfterMeaningQueueLocks != nil {
		q.s.Hooks.AfterMeaningQueueLocks(ctx)
	}
}

func (q *meaningQueue) aroundMissing(leftOut bool) bool {
	return leftOut || q.s.Hooks.MeaningMissingLeftOut
}

func (q *meaningQueue) aroundShared(role core.MeaningRole, shared *[]*meaningItem) *[]*meaningItem {
	if role == meaningFirstHelper && q.s.Hooks.MeaningFirstHelperOffShared ||
		role == meaningConn0 && q.s.Hooks.MeaningConn0OffShared && q.held > 0 {
		return new([]*meaningItem)
	}
	return shared
}

func (q *meaningQueue) aroundColdTimeout(timeout, left time.Duration) time.Duration {
	if q.s.Hooks.MeaningColdUnderTimeLeft {
		return left
	}
	return timeout
}

func (q *meaningQueue) aroundItemSQL(sql string) string {
	if q.s.Hooks.MeaningItemRewrite == nil {
		return sql
	}
	return q.s.Hooks.MeaningItemRewrite(sql)
}

func (q *meaningQueue) aroundWalkSettings(settings []core.MeaningSetting) []core.MeaningSetting {
	return append(settings, q.s.Hooks.MeaningWalkSettings...)
}

func (q *meaningQueue) beforeFilteredItem(item *meaningItem, allowance time.Duration) {
	if path := item.filteredPath(); path != 0 && q.s.Hooks.MeaningFilteredSeen != nil {
		q.s.Hooks.MeaningFilteredSeen(core.MeaningFilteredEvent{Graph: item.arm.graph.Key, Project: item.project, Path: path, Started: true, Allowance: allowance})
	}
}

func (q *meaningQueue) afterFilteredPass(pass *meaningFilteredPassState) {
	if q.s.Hooks.MeaningFilteredSeen != nil {
		q.s.Hooks.MeaningFilteredSeen(core.MeaningFilteredEvent{Graph: pass.graph, Path: meaningFilteredPass, Preparation: pass.preparation, Outcome: pass.outcome})
	}
}
