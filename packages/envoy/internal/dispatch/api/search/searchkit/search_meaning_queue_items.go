package searchkit

import (
	"cmp"
	"context"
	"maps"
	"math"
	"slices"
	"strconv"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	meaningWalkCost         = 10.0
	meaningExactCostPer1000 = 3.0
)

func (q *meaningQueue) readReach(ctx context.Context, tx pgx.Tx, role core.MeaningRole) ([]meaningSlice, error) {
	if q.fillUnread {
		return nil, errMeaningFillUnread
	}
	reading := tx
	if role == meaningConn0 {
		savepoint, err := tx.Begin(ctx)
		if err != nil {
			return nil, err
		}
		reading = savepoint
	}
	_, err := reading.Exec(ctx, store.StatementTimeoutSetting(q.timeLeft()))
	if err == nil {
		err = reading.SendBatch(ctx, meaningQueueLocks(q.readProjects, q.lockRelations())).Close()
	}
	var read []meaningSlice
	if err == nil {
		q.afterLocks(ctx, role)
		read, err = Of(q.s).readMeaningSlices(ctx, reading, q.arms, q.readProjects)
	}
	if role == meaningConn0 {
		if err == nil {
			err = reading.Commit(ctx)
		} else if undo := store.RollbackAndRelease(ctx, reading); undo != nil {
			return nil, undo
		}
	}
	return read, err
}

func (q *meaningQueue) build(read []meaningSlice, failed bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.built = true
	if failed {
		q.causes = append(q.causes, SearchCauseReachFailed)
	}
	filtered := q.parameters.filtered()
	passes := map[*meaningVectorArmKind]*meaningFilteredPassState{}
	exact := map[*meaningVectorArmKind][]meaningSlice{}
	for _, slice := range read {
		if slice.reach.State == store.MeaningReachMoving {
			q.causes = append(q.causes, SearchCauseGraphMissing)
		}
		if filtered && meaningFilteredArm(slice.arm) && slice.reach.State != store.MeaningReachExact {
			pass := passes[slice.arm]
			if pass == nil {
				pass = &meaningFilteredPassState{graph: slice.arm.graph.Key, budget: Of(q.s).meaningFilteredBudgetOf(slice.arm),
					slices: map[string]*meaningFilteredSlice{}}
				passes[slice.arm] = pass
			}
			pass.slices[slice.project] = &meaningFilteredSlice{pass: pass, reach: slice.reach}
			continue
		}
		switch {
		case slice.reach.State == store.MeaningReachExact:
			exact[slice.arm] = append(exact[slice.arm], slice)
		case filtered:
			q.queue(&meaningItem{kind: meaningKeptItem, arm: slice.arm, project: slice.project, copies: slice.reach.Copies, whole: slice})
		default:
			q.queueWhole(slice)
		}
	}
	for _, arm := range q.arms {
		for _, item := range meaningExactItems(exact[arm], int64(Of(q.s).meaningGraphKindOf(arm).ExactBound)) {
			q.queue(item)
		}
	}
	if len(passes) > 0 {
		q.filteredPlace = Of(q.s).MeaningSearchSlots().TryFilteredPlace()
	}
	for _, arm := range q.arms {
		switch pass := passes[arm]; {
		case pass == nil:
		case q.filteredPlace:
			q.filteredPasses = append(q.filteredPasses, pass)
			q.queue(&meaningItem{kind: meaningPassItem, arm: arm, pass: pass})
		default:
			q.queueFirstSearches(arm, pass)
		}
	}
	q.changed.Broadcast()
}

func (q *meaningQueue) queueWhole(slice meaningSlice) {
	item := &meaningItem{arm: slice.arm, project: slice.project, copies: slice.reach.Copies}
	switch slice.reach.State {
	case store.MeaningReachWalked:
		item.kind = meaningWalkItem
	case store.MeaningReachCold:
		if !slice.arm.exactWhenUnwalkable {
			q.causes = append(q.causes, SearchCauseGraphCold)
			return
		}
		item.kind, item.cold = meaningWalkItem, true
	case store.MeaningReachMoving:
		if !slice.arm.exactWhenUnwalkable && slice.reach.Copies > int64(Of(q.s).meaningGraphKindOf(slice.arm).ExactBound) {
			return
		}
		item.kind = meaningExactItem
	default:
		if q.aroundMissing(!slice.arm.exactWhenUnwalkable) {
			q.causes = append(q.causes, SearchCauseGraphMissing)
			return
		}
		item.kind = meaningExactItem
	}
	q.queue(item)
}

func (item *meaningItem) reads() []string {
	if item.projects == nil && item.project != "" {
		return []string{item.project}
	}
	return item.projects
}

func meaningExactItems(slicesRead []meaningSlice, bound int64) []*meaningItem {
	largest := slices.SortedStableFunc(slices.Values(slicesRead), func(a, b meaningSlice) int { return cmp.Compare(b.reach.Copies, a.reach.Copies) })
	var items []*meaningItem
	for _, slice := range largest {
		if ZZStatements > 0 {
			if len(items) < ZZStatements {
				items = append(items, &meaningItem{kind: meaningExactItem, arm: slice.arm})
			}
			least := slices.MinFunc(items, func(a, b *meaningItem) int {
				return cmp.Or(cmp.Compare(a.copies, b.copies), cmp.Compare(len(a.projects), len(b.projects)))
			})
			least.projects = append(least.projects, slice.project)
			least.copies += slice.reach.Copies
			continue
		}
		at := slices.IndexFunc(items, func(item *meaningItem) bool { return item.copies+slice.reach.Copies <= bound })
		if at < 0 {
			at = len(items)
			items = append(items, &meaningItem{kind: meaningExactItem, arm: slice.arm})
		}
		items[at].projects = append(items[at].projects, slice.project)
		items[at].copies += slice.reach.Copies
	}
	return items
}

func (q *meaningQueue) queue(item *meaningItem) {
	item.untested = !item.tested && (item.kind == meaningWalkItem || item.kind == meaningExactItem) && q.cutsFirst(item.arm)
	item.cost = q.cost(item)
	at, _ := slices.BinarySearchFunc(q.shared, item.cost, func(queued *meaningItem, cost float64) int {
		if queued.cost >= cost {
			return -1
		}
		return 1
	})
	q.shared = slices.Insert(q.shared, at, item)
}

func (q *meaningQueue) cost(item *meaningItem) float64 {
	switch {
	case item.kind == meaningCandidatesItem, item.kind == meaningRowsItem, item.kind == meaningKeptItem, !item.arm.exactWhenUnwalkable:
		return math.MaxFloat64
	case item.kind == meaningWalkItem:
		return meaningWalkCost
	}
	return float64(item.copies) / 1000 * meaningExactCostPer1000
}

func (q *meaningQueue) walkDepth(arm *meaningVectorArmKind) int {
	kind := Of(q.s).meaningGraphKindOf(arm)
	if q.onePro {
		return kind.OneProjectDepth
	}
	return kind.L
}

func (q *meaningQueue) mergeDepth(arm *meaningVectorArmKind) int {
	kind := Of(q.s).meaningGraphKindOf(arm)
	if q.onePro {
		return kind.OneProjectDepth
	}
	return kind.D
}

func (q *meaningQueue) walkSearch(arm *meaningVectorArmKind) string {
	return strconv.Itoa(min(q.walkDepth(arm), meaningWalkSearchTop))
}

const meaningWalkSearchTop = 1000

const meaningWalkSearchRestored = "400"

func (q *meaningQueue) statement(item *meaningItem) meaningItemStatement {
	if item.kind == meaningPassItem || item.kind == meaningCodeItem || item.kind == meaningKeptItem {
		return meaningFilteredSQL(item.arm, item.kind, q.window, q.form, meaningFiltersOf(q.parameters))
	}
	kind := item.kind
	switch {
	case item.untested && kind == meaningWalkItem:
		kind = meaningUntestedWalkItem
	case item.untested:
		kind = meaningUntestedExactItem
	}
	return meaningItemSQL(item.arm, kind, q.window, q.form)
}

func (q *meaningQueue) itemArguments(statement meaningItemStatement, item *meaningItem) []any {
	q.mu.Lock()
	arguments := slices.Clone(q.arguments)
	vector := q.vector
	q.mu.Unlock()
	switch item.kind {
	case meaningWalkItem:
		arguments = append(arguments, item.project, meaningWalkVector(item.arm.graph, vector), q.walkDepth(item.arm))
	case meaningExactItem:
		arguments = append(arguments, item.reads())
		if item.untested {
			arguments = append(arguments, meaningUntestedExactRows)
		}
	case meaningRowsItem:
		arguments = append(arguments, item.rowColumns()...)
	case meaningShortItem:
		arguments = append(arguments, item.reads(), item.walked)
	case meaningCandidatesItem:
		arguments = append(arguments, item.own...)
	case meaningPassItem:
		arguments = append(arguments, item.pass.projects(), item.pass.budget.PassRows,
			max(item.pass.budget.ExactWindows, int64(q.walkDepth(item.arm))))
	case meaningCodeItem:
		arguments = append(arguments, item.project, meaningWalkVector(item.arm.graph, vector),
			slices.Sorted(maps.Keys(item.filtered.counted)), q.walkDepth(item.arm))
	case meaningKeptItem:
		arguments = append(arguments, item.project, MeaningWalkBreakEvenVectors(q.walkDepth(item.arm), item.copies))
	}
	for _, unread := range statement.unread {
		if unread <= len(arguments) {
			arguments[unread-1] = nil
		}
	}
	return arguments
}
