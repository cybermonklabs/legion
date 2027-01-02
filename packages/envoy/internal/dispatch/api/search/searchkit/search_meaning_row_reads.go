package searchkit

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

const (
	meaningUntestedReserve = 10
	meaningPartRows        = 750
)

func (q *meaningQueue) walksUntested(arm *meaningVectorArmKind) bool {
	return q.aroundUntested(!arm.testsDropMost && !q.parameters.filtered())
}

func (q *meaningQueue) walkLimit(item *meaningItem) int {
	depth := q.walkDepth(item.arm)
	if item.untested {
		return depth + depth/meaningUntestedReserve
	}
	return depth
}

func (k *meaningVectorArmKind) testsSQL(param func(int) string, tests string) (body, answer string) {
	return k.name + `_tested as materialized (
  select v.n
    from unnest(` + param(0) + `::text[], ` + param(1) + `::text[], ` + param(2) + `::text[]) with ordinality as v(project_key, id, owner_id, n)` + k.reads + tests + `
),
`, `select true, coalesce((select jsonb_agg(n) from ` + k.name + `_tested), '[]')::text`
}

func (k *meaningVectorArmKind) distancesSQL(param func(int) string) string {
	return `select true, coalesce((select jsonb_agg(jsonb_build_array(w.n, m.embedding <=> $9::vector::halfvec(1536)))
  from unnest(` + param(0) + `::text[], ` + param(1) + `::text[]) with ordinality as w(project_key, id, n)
  cross join lateral (select m.embedding from meaning_vectors m
                       where m.project_key = w.project_key and m.project_key = any(` + param(2) + `::text[])
                         and m.kind = '` + k.kind + `' and m.id = w.id
                      offset 0) m), '[]')::text`
}

type meaningRowKey struct{ project, id string }

func (row meaningRow) key() meaningRowKey { return meaningRowKey{project: row.project, id: row.ID} }

func (rows *meaningArmRows) recordTests(item *meaningItem, answer meaningItemAnswer) error {
	var places []int
	if err := json.Unmarshal([]byte(answer.rows), &places); err != nil {
		return fmt.Errorf("read the rows of a meaning %s item: %w", meaningItemMarker[item.kind], err)
	}
	passed := make(map[meaningRowKey]bool, len(item.rows))
	for _, row := range item.rows {
		passed[row.key()] = false
	}
	for _, place := range places {
		passed[item.rows[place-1].key()] = true
	}
	for project, walked := range rows.walks {
		walked = slices.DeleteFunc(walked, func(row meaningRow) bool {
			pass, tested := passed[row.key()]
			return tested && !pass
		})
		for index, row := range walked {
			walked[index].passed = row.passed || passed[row.key()]
		}
		rows.walks[project] = walked
	}
	return nil
}

func (rows *meaningArmRows) recordDistances(item *meaningItem, answer meaningItemAnswer) error {
	var read [][2]float64
	if err := json.Unmarshal([]byte(answer.rows), &read); err != nil {
		return fmt.Errorf("read the rows of a meaning %s item: %w", meaningItemMarker[item.kind], err)
	}
	distances := make(map[meaningRowKey]*float64, len(read))
	for _, row := range read {
		distances[item.rows[int(row[0])-1].key()] = &row[1]
	}
	for _, walked := range rows.walks {
		for index, row := range walked {
			if distance := distances[row.key()]; distance != nil {
				walked[index].exact = distance
			}
		}
	}
	return nil
}

func (q *meaningQueue) fillShortWalks(arm *meaningVectorArmKind, rows *meaningArmRows) bool {
	depth, queued := q.walkDepth(arm), false
	for _, project := range slices.Sorted(maps.Keys(rows.untested)) {
		walked, item := rows.walks[project], rows.untested[project]
		short := len(walked) < depth
		switch {
		case item.walked < q.walkLimit(item):
			if q.queueParts(meaningTestsItem, arm, untestedRows(walked)) {
				queued = true
				continue
			}
			delete(rows.untested, project)
			if short {
				queued = true
				q.queue(&meaningItem{kind: meaningShortItem, arm: arm, project: project, copies: item.copies, walked: len(walked)})
			}
		case short:
			queued = true
			delete(rows.untested, project)
			delete(rows.walks, project)
			q.queue(&meaningItem{kind: meaningWalkItem, arm: arm, project: project, copies: item.copies})
		}
	}
	return queued
}

func untestedRows(rows []meaningRow) []meaningRow {
	return slices.DeleteFunc(slices.Clone(rows), func(row meaningRow) bool { return row.passed })
}

func (q *meaningQueue) queueRowReads(arm *meaningVectorArmKind, walk []meaningRow) bool {
	if q.queueParts(meaningTestsItem, arm, untestedRows(walk)) {
		return true
	}
	return q.queueParts(meaningDistancesItem, arm, slices.DeleteFunc(slices.Clone(walk), func(row meaningRow) bool { return row.exact != nil }))
}

func (q *meaningQueue) queueParts(kind core.MeaningItemKind, arm *meaningVectorArmKind, rows []meaningRow) bool {
	for part := range slices.Chunk(rows, meaningPartRows) {
		q.queue(&meaningItem{kind: kind, arm: arm, rows: part})
	}
	return len(rows) > 0
}

func meaningRowColumns(rows []meaningRow) (projects, ids, owners []string) {
	projects, ids, owners = make([]string, len(rows)), make([]string, len(rows)), make([]string, len(rows))
	for index, row := range rows {
		projects[index], ids[index], owners[index] = row.project, row.ID, row.Owner
	}
	return projects, ids, owners
}

func meaningRowProjects(projects []string) []string {
	return append([]string{}, slices.Compact(slices.Sorted(slices.Values(projects)))...)
}
