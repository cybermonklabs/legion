package searchkit

import (
	"cmp"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
)

const (
	meaningUntestedExactRows = searchWindowCandidates + searchWindowCandidates/10
	meaningRowsPart          = 350
)

func meaningVectorInRow(kind string) bool { return kind == "issue" || kind == "ask_part" }

func meaningVectorRead(kind, row string) string {
	if meaningVectorInRow(kind) {
		return "coalesce(" + row + ".item_vector, " + row + ".embedding)"
	}
	return row + ".embedding"
}

func (q *meaningQueue) cutsFirst(arm *meaningVectorArmKind) bool {
	return q.aroundCutFirst(arm.cutFirst && !q.parameters.filtered())
}

func (k *meaningVectorArmKind) rowsSQL(param func(int) string, tests string) (body, answer string) {
	// The cut can move after a part is read, so a part shows each of its rows and shownOf takes the nearest of an item.
	projection := strings.Replace(k.projection, "distinct on ("+k.name+"_candidates.id) ", "", 1)
	return k.name + `_candidates as (
  select ` + k.selection + `, coalesce(v.distance, (select ` + meaningVectorRead(k.kind, "c") + ` <=> $9::vector::halfvec(1536) from meaning_vectors c
           where c.project_key = v.project_key and c.project_key = any(` + param(4) + `::text[]) and c.kind = '` + k.kind + `' and c.id = v.id)) as distance, v.n
    from unnest(` + param(0) + `::text[], ` + param(1) + `::text[], ` + param(2) + `::text[], ` + param(3) + `::float8[]) with ordinality as v(project_key, id, owner_id, distance, n)` + k.reads + tests + `
),
` + projection, `select true, jsonb_build_object('passed', (select jsonb_agg(jsonb_build_array(n, distance)) from ` + k.name + `_candidates),
  'shown', (select jsonb_agg(to_jsonb(a)) from ` + k.name + ` a(` + meaningArmColumnNames + `)))::text`
}

func (item *meaningItem) rowColumns() []any {
	projects, ids, owners := make([]string, len(item.rows)), make([]string, len(item.rows)), make([]string, len(item.rows))
	distances := make([]*float64, len(item.rows))
	for index, row := range item.rows {
		projects[index], ids[index], owners[index], distances[index] = row.project, row.ID, row.Owner, row.Exact
	}
	return []any{projects, ids, owners, distances, slices.Compact(slices.Sorted(slices.Values(projects)))}
}

type meaningShownRow struct {
	ID       string  `json:"id"`
	WindowID *string `json:"window_id"`
	Nearness float64 `json:"r"`
	text     json.RawMessage
}

func (r meaningShownRow) window() string {
	if r.WindowID == nil {
		return r.ID
	}
	return *r.WindowID
}

func (rows *meaningArmRows) recordRows(item *meaningItem, answer meaningItemAnswer) error {
	var read struct {
		Passed [][2]float64      `json:"passed"`
		Shown  []json.RawMessage `json:"shown"`
	}
	if err := json.Unmarshal([]byte(answer.rows), &read); err != nil {
		return fmt.Errorf("read the rows of a meaning %s item: %w", meaningItemMarker[item.kind], err)
	}
	for _, row := range item.rows {
		rows.read[row.stored()] = nil
	}
	for _, passed := range read.Passed {
		rows.read[item.rows[int(passed[0])-1].stored()] = &passed[1]
	}
	for _, text := range read.Shown {
		shown := meaningShownRow{text: text}
		if err := json.Unmarshal(text, &shown); err != nil {
			return fmt.Errorf("read a row of a meaning %s item: %w", meaningItemMarker[item.kind], err)
		}
		rows.shown[shown.window()] = shown
	}
	return nil
}

func (r meaningRow) stored() [2]string { return [2]string{r.project, r.ID} }

func (rows *meaningArmRows) failed(row meaningRow) bool {
	distance, read := rows.read[row.stored()]
	return read && distance == nil
}

func (rows *meaningArmRows) unread(chosen, besides []meaningRow) []meaningRow {
	queued := map[[2]string]bool{}
	for _, row := range besides {
		queued[row.stored()] = true
	}
	return slices.DeleteFunc(slices.Clone(chosen), func(row meaningRow) bool {
		_, read := rows.read[row.stored()]
		return read || queued[row.stored()]
	})
}

func (q *meaningQueue) mergeCutFirst(arm *meaningVectorArmKind, rows *meaningArmRows) bool {
	if q.walkAgain(arm, rows) || q.readExactAgain(arm, rows) {
		return false
	}
	walk := q.nearestWalked(arm, rows, nil)
	for index, row := range walk {
		walk[index].Exact = cmp.Or(row.Exact, rows.read[row.stored()])
	}
	nearest := walk
	if !slices.ContainsFunc(walk, func(row meaningRow) bool { return row.Exact == nil }) {
		nearest = slices.Concat(walk, nearestExact(rows.exact))
		slices.SortFunc(nearest, func(a, b meaningRow) int { return cmp.Or(cmp.Compare(*a.Exact, *b.Exact), meaningRowOrder(a, b)) })
		nearest = nearest[:min(len(nearest), searchWindowCandidates)]
	}
	chosen := rows.unread(nearest, nil)
	// A graph hands its rows up in relaxed order, so the row that takes the place of a failed one
	// behind the cut can be nearer than the cut.
	var behind []meaningRow
	for _, project := range slices.Sorted(maps.Keys(rows.untested)) {
		if arm.exactWhenShort {
			behind = append(behind, rows.unread(rows.walks[project], nearest)...)
		}
	}
	if queued := q.queueRows(arm, chosen); q.queueRows(arm, behind) || queued {
		return false
	}
	rows.answer = rows.shownOf(nearest)
	return true
}

func (q *meaningQueue) queueRows(arm *meaningVectorArmKind, unread []meaningRow) bool {
	for part := range slices.Chunk(unread, meaningRowsPart) {
		q.queue(&meaningItem{kind: meaningRowsItem, arm: arm, rows: part})
	}
	return len(unread) > 0
}

func (q *meaningQueue) walkAgain(arm *meaningVectorArmKind, rows *meaningArmRows) bool {
	queued := false
	for _, project := range slices.Sorted(maps.Keys(rows.untested)) {
		item, walked := rows.untested[project], rows.walks[project]
		passed := slices.DeleteFunc(slices.Clone(walked), rows.failed)
		if !arm.exactWhenShort {
			rows.walks[project], item.failed = passed, item.failed || len(passed) < len(walked)
			if !item.failed || item.walked < q.walkDepth(arm) {
				continue
			}
		}
		if len(rows.unread(passed, nil)) > 0 {
			continue
		}
		delete(rows.untested, project)
		again := &meaningItem{kind: meaningWalkItem, tested: true, arm: arm, project: project, copies: item.copies}
		switch {
		case item.walked < q.walkDepth(arm):
			rows.walks[project] = passed
			again.kind, again.walked = meaningShortItem, len(passed)
		case !item.failed && len(passed) == len(walked):
			continue
		default:
			delete(rows.walks, project)
		}
		q.queue(again)
		queued = true
	}
	return queued
}

func (q *meaningQueue) readExactAgain(arm *meaningVectorArmKind, rows *meaningArmRows) bool {
	rows.exact = slices.DeleteFunc(rows.exact, rows.failed)
	if len(rows.filled) == 0 {
		return false
	}
	end := slices.MinFunc(rows.filled, func(a, b *meaningItem) int { return cmp.Compare(a.last(), b.last()) }).last()
	nearest := nearestExact(rows.exact)
	if len(nearest) == searchWindowCandidates && nearest[len(nearest)-1].Distance < end {
		return false
	}
	for _, item := range rows.filled {
		rows.exact = slices.DeleteFunc(rows.exact, func(row meaningRow) bool { return slices.Contains(item.reads(), row.project) })
		q.queue(&meaningItem{kind: meaningExactItem, tested: true, arm: arm, project: item.project, projects: item.projects, copies: item.copies})
	}
	rows.filled = nil
	return true
}

func (item *meaningItem) last() float64 { return slices.MaxFunc(item.rows, meaningRowOrder).Distance }

func (rows *meaningArmRows) shownOf(nearest []meaningRow) string {
	best := map[string]meaningShownRow{}
	for _, row := range nearest {
		shown, ok := rows.shown[row.ID]
		if !ok {
			continue
		}
		before, again := best[shown.ID]
		if !again || cmp.Or(cmp.Compare(shown.Nearness, before.Nearness), cmp.Compare(before.window(), shown.window())) > 0 {
			best[shown.ID] = shown
		}
	}
	var texts []string
	for _, id := range slices.Sorted(maps.Keys(best)) {
		texts = append(texts, string(best[id].text))
	}
	return "[" + strings.Join(texts, ",") + "]"
}
