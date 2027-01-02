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
	case meaningRowsItem:
		return q.rows[item.arm].recordRows(item, answer)
	}
	var objects []json.RawMessage
	if err := json.Unmarshal([]byte(answer.rows), &objects); err != nil {
		return fmt.Errorf("read the rows of a meaning %s item: %w", meaningItemMarker[item.kind], err)
	}
	rows := q.rows[item.arm]
	if rows == nil {
		rows = &meaningArmRows{walks: map[string][]meaningRow{}, untested: map[string]*meaningItem{}, read: map[string]bool{}, shown: map[string]meaningShownRow{}}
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
		if item.kind != meaningWalkItem {
			read[index].Exact = read[index].Distance
		}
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
		if len(read) < q.walkDepth(item.arm) {
			q.shortWalks.add(searchShortWalk{Kind: item.arm.graph.Key, Project: item.project, Rows: len(read)})
		}
		if item.untested {
			item.walked = len(read)
			rows.untested[item.project] = item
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
		if item.untested && len(read) == meaningUntestedExactRows {
			item.rows = read
			rows.filled = append(rows.filled, item)
		}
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
	if q.mergedAt.IsZero() {
		q.mergedAt = q.clock.Now()
	}
	q.merged = true
	for _, arm := range q.arms {
		rows := q.rows[arm]
		if rows == nil || rows.merged {
			continue
		}
		rows.merged = true
		if q.cutsFirst(arm) {
			rows.merged = q.mergeCutFirst(arm, rows)
			q.merged = q.merged && rows.merged
			continue
		}
		exact := nearestExact(rows.exact)
		walk, _ := q.nearestWalked(arm, rows)
		if len(walk)+len(exact) == 0 {
			continue
		}
		q.queue(&meaningItem{kind: meaningCandidatesItem, arm: arm, own: q.candidateArguments(walk, exact)})
	}
}

func nearestExact(rows []meaningRow) []meaningRow {
	exact := slices.Clone(rows)
	slices.SortFunc(exact, meaningRowOrder)
	exact = meaningRowsOnce(exact, nil)
	return exact[:min(len(exact), searchWindowCandidates)]
}

func (q *meaningQueue) nearestWalked(arm *meaningVectorArmKind, rows *meaningArmRows) (walk, tied []meaningRow) {
	for _, walked := range rows.walks {
		walk = append(walk, walked...)
	}
	slices.SortFunc(walk, meaningRowOrder)
	walk = meaningRowsOnce(walk, rows.exact)
	depth := min(len(walk), q.mergeDepth(arm))
	end := depth
	for end > 0 && end < len(walk) && walk[end].Distance == walk[depth-1].Distance {
		end++
	}
	return walk[:depth], walk[depth:end]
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

func (q *meaningQueue) candidateArguments(walk, exact []meaningRow) []any {
	walkProjects, walkIDs, walkOwners := make([]string, len(walk)), make([]string, len(walk)), make([]string, len(walk))
	for index, row := range walk {
		walkProjects[index], walkIDs[index], walkOwners[index] = row.project, row.ID, row.Owner
	}
	projects := slices.Compact(slices.Sorted(slices.Values(walkProjects)))
	exactProjects, exactIDs, exactOwners := make([]string, len(exact)), make([]string, len(exact)), make([]string, len(exact))
	distances := make([]float64, len(exact))
	for index, row := range exact {
		exactProjects[index], exactIDs[index], exactOwners[index], distances[index] = row.project, row.ID, row.Owner, row.Distance
	}
	return []any{walkProjects, walkIDs, walkOwners, append([]string{}, projects...), exactProjects, exactIDs, exactOwners, distances}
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
