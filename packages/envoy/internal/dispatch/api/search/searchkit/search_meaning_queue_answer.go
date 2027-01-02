package searchkit

import (
	"cmp"
	"encoding/json"
	"fmt"
	"maps"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

func (q *meaningQueue) record(item *meaningItem, answer meaningItemAnswer) error {
	switch item.kind {
	case meaningPassItem:
		return q.recordPass(item, answer)
	case meaningTestsItem:
		return q.rows[item.arm].recordTests(item, answer)
	case meaningDistancesItem:
		return q.rows[item.arm].recordDistances(item, answer)
	}
	var objects []json.RawMessage
	if err := json.Unmarshal([]byte(answer.rows), &objects); err != nil {
		return fmt.Errorf("read the rows of a meaning %s item: %w", meaningItemMarker[item.kind], err)
	}
	rows := q.rows[item.arm]
	if rows == nil {
		rows = &meaningArmRows{walks: map[string][]meaningRow{}, untested: map[string]*meaningItem{}}
		q.rows[item.arm] = rows
	}
	if item.kind == meaningCandidatesItem {
		rows.answer = answer.rows
		return nil
	}
	read := make([]meaningRow, len(objects))
	for index, object := range objects {
		if err := json.Unmarshal(object, &read[index]); err != nil {
			return fmt.Errorf("read a row of a meaning %s item: %w", meaningItemMarker[item.kind], err)
		}
		read[index].project = item.project
		if read[index].Project != nil {
			read[index].project = *read[index].Project
		}
		read[index].passed = !item.untested
	}
	switch item.kind {
	case meaningWalkItem:
		if !answer.flag || !answer.held {
			if !item.arm.exactWhenUnwalkable {
				q.causes = append(q.causes, SearchCauseGraphHeld)
				return nil
			}
			q.queue(&meaningItem{kind: meaningExactItem, arm: item.arm, project: item.project, copies: item.copies})
			return nil
		}
		rows.walks[item.project] = read
		q.walks = append(q.walks, searchWalk{Kind: item.arm.graph.Key, Project: item.project, Rows: len(read), Limit: q.walkLimit(item)})
		if item.untested {
			item.walked = len(read)
			if len(read) == q.walkLimit(item) || item.arm.exactWhenShort {
				rows.untested[item.project] = item
			}
			return nil
		}
		if item.filtered != nil && q.markFiltered(item, read) {
			q.causes = append(q.causes, SearchCauseFilterBudget)
			rows.marked = append(rows.marked, item.project)
		}
		if item.arm.exactWhenShort && len(read) < q.walkDepth(item.arm) {
			q.queue(&meaningItem{kind: meaningShortItem, arm: item.arm, project: item.project, copies: item.copies, walked: len(read)})
		}
	case meaningShortItem:
		if answer.flag {
			delete(rows.walks, item.project)
			rows.exact = append(rows.exact, read...)
			rows.exactProjects = append(rows.exactProjects, item.project)
		}
	case meaningExactItem:
		rows.exact = append(rows.exact, read...)
		rows.exactProjects = append(rows.exactProjects, item.reads()...)
	case meaningCodeItem:
		rows.walks[item.project] = read
	case meaningKeptItem:
		outcome := meaningKeptOutcome(answer)
		if outcome == core.MeaningFilteredComplete {
			rows.exact = append(rows.exact, read...)
			rows.exactProjects = append(rows.exactProjects, item.project)
		}
		q.endKept(item, outcome, answer.elapsed)
	}
	return nil
}

func meaningRowOrder(a, b meaningRow) int {
	return cmp.Or(cmp.Compare(a.Distance, b.Distance), cmp.Compare(a.project, b.project), cmp.Compare(a.ID, b.ID))
}

func (q *meaningQueue) merge() {
	merged := true
	for _, arm := range q.arms {
		if rows := q.rows[arm]; rows != nil && !rows.merged {
			rows.merged = q.mergeArm(arm, rows)
			merged = merged && rows.merged
		}
	}
	if merged {
		q.merged = true
		q.mergedAt = q.clock.Now()
	}
}

func (q *meaningQueue) mergeArm(arm *meaningVectorArmKind, rows *meaningArmRows) bool {
	depth := q.walkDepth(arm)
	if q.fillShortWalks(arm, rows) {
		return false
	}
	exact := slices.Clone(rows.exact)
	slices.SortFunc(exact, meaningRowOrder)
	exact = meaningRowsOnce(exact, nil)
	exact = exact[:min(len(exact), searchWindowCandidates)]
	var walk []meaningRow
	for _, walked := range rows.walks {
		walk = append(walk, walked[:min(len(walked), depth)]...)
	}
	slices.SortFunc(walk, meaningRowOrder)
	walk = meaningRowsOnce(walk, rows.exact)
	walk = walk[:min(len(walk), q.mergeDepth(arm))]
	if q.walksUntested(arm) && q.queueRowReads(arm, walk) {
		return false
	}
	if len(walk)+len(exact) > 0 {
		q.queue(&meaningItem{kind: meaningCandidatesItem, arm: arm, own: candidateArguments(walk, exact)})
	}
	return true
}

func meaningRowsOnce(rows, taken []meaningRow) []meaningRow {
	seen := map[string]bool{}
	for _, row := range taken {
		seen[row.ID] = true
	}
	return slices.DeleteFunc(slices.Clone(rows), func(row meaningRow) bool {
		duplicate := seen[row.ID]
		seen[row.ID] = true
		return duplicate
	})
}

func candidateArguments(walk, exact []meaningRow) []any {
	var unread, read []meaningRow
	distances := []float64{}
	for _, row := range walk {
		if row.exact == nil {
			unread = append(unread, row)
			continue
		}
		read, distances = append(read, row), append(distances, *row.exact)
	}
	for _, row := range exact {
		read, distances = append(read, row), append(distances, row.Distance)
	}
	walkProjects, walkIDs, walkOwners := meaningRowColumns(unread)
	projects, ids, owners := meaningRowColumns(read)
	return []any{walkProjects, walkIDs, walkOwners, meaningRowProjects(walkProjects), projects, ids, owners, distances}
}

func (q *meaningQueue) answers(arms []*meaningVectorArmKind) []any {
	q.mu.Lock()
	defer q.mu.Unlock()
	answers := make([]any, len(arms))
	for index, arm := range arms {
		answers[index] = "[]"
		if rows := q.rows[arm]; rows != nil && rows.answer != "" {
			answers[index] = rows.answer
		}
	}
	return answers
}

func (q *meaningQueue) reach() meaningVectorReach {
	q.mu.Lock()
	defer q.mu.Unlock()
	reach := meaningVectorReach{walked: map[int][]string{}, exact: map[int][]string{}}
	for arm, rows := range q.rows {
		for _, project := range slices.Sorted(maps.Keys(rows.walks)) {
			if !slices.Contains(rows.marked, project) {
				reach.walked[arm.search] = append(reach.walked[arm.search], project)
			}
		}
		reach.exact[arm.search] = slices.Compact(slices.Sorted(slices.Values(rows.exactProjects)))
	}
	return reach
}

func (q *meaningQueue) degraded() []string {
	q.mu.Lock()
	defer q.mu.Unlock()
	return slices.Clone(q.causes)
}
