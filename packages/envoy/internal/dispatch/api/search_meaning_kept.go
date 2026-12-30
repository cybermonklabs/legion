package api

import (
	"math"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const meaningKeptOrWalked = 2

const meaningKeptPastBound = "null"

func meaningWalkBreakEvenRows(depth int, copies int64) int64 {
	return int64(math.Sqrt(float64(depth) * float64(copies)))
}

func (q *meaningQueue) readsKept(arm *meaningVectorArmKind) bool {
	return q.cutItems == nil && q.parameters.filtered() && slices.Contains(searchMeaningVectorArms, arm)
}

func (q *meaningQueue) queueKept(slice meaningSlice) {
	at := slices.IndexFunc(q.filteredPasses, func(pass *meaningFilteredPassState) bool { return pass.graph == slice.arm.graph.Key })
	if at < 0 {
		at = len(q.filteredPasses)
		q.filteredPasses = append(q.filteredPasses, &meaningFilteredPassState{graph: slice.arm.graph.Key})
	}
	q.queue(&meaningItem{kind: meaningKeptItem, arm: slice.arm, project: slice.project, copies: slice.reach.Copies, pass: q.filteredPasses[at], whole: slice})
}

func meaningKeptOutcome(answer meaningItemAnswer) meaningFilteredOutcome {
	switch {
	case !answer.flag:
		return meaningFilteredIndexesMissing
	case answer.rows == meaningKeptPastBound:
		return meaningFilteredRowBound
	}
	return meaningFilteredComplete
}

func (q *meaningQueue) endKept(item *meaningItem, outcome meaningFilteredOutcome, elapsed time.Duration) {
	item.pass.outcome = max(item.pass.outcome, outcome)
	item.pass.preparation = max(item.pass.preparation, elapsed)
	if outcome != meaningFilteredComplete {
		q.queueWhole(item.whole)
	}
}

func (a meaningItemArm) keptItems(filters meaningFilters, gate, project string) string {
	kind := searchIndexedKinds[a.arm.search]
	issue := a.arm == meaningVectorIssueArm
	when := func(filter meaningFilters, test string) []string {
		if filters&filter == 0 {
			return nil
		}
		return []string{test}
	}
	written := func(column string) []string {
		return slices.Concat(when(meaningFilterSince, column+" >= q.updated_since"), when(meaningFilterUntil, column+" < q.updated_to"))
	}
	ofIssue := when(meaningFilterStatus, "i.status = q.status_filter")
	if issue {
		ofIssue = append(ofIssue, written("i.updated_at")...)
	}
	where := func(tests ...string) string {
		return "\n   where " + strings.Join(append([]string{gate}, tests...), "\n     and ")
	}
	items := []string{"s.project_key = " + project, "s.kind = '" + kind + "'"}
	switch {
	case filters&meaningFilterAuthor != 0:
		tests := append(items, "(s.author ->> 'id') = q.author_filter")
		if len(ofIssue) != 0 {
			tests = append(tests, meaningVectorTestNeutral("exists (select from issues i where i.key = s.issue_key and "+strings.Join(ofIssue, " and ")+")"))
		}
		if !issue {
			for _, test := range written("s.written_at") {
				tests = append(tests, meaningVectorTestNeutral(test))
			}
		}
		return "select s.id\n    from search_items s, q" + where(tests...)
	case issue:
		return "select i.key as id\n    from issues i, q" + where(append([]string{"i.project_key = " + project}, ofIssue...)...)
	case filters&meaningFilterStatus != 0:
		tests := append(items, "s.issue_key = i.key")
		for _, test := range written("s.written_at") {
			tests = append(tests, meaningVectorTestNeutral(test))
		}
		return "select s.id\n    from issues i cross join q\n    cross join lateral (select s.id from search_items s where " + strings.Join(tests, " and ") + " offset 0) s" +
			where(append([]string{"i.project_key = " + project}, ofIssue...)...)
	}
	return "select s.id\n    from search_items s, q" + where(append(items, written("s.written_at")...)...) + "\n   order by s.written_at"
}

func (a meaningItemArm) keptStatement(filters meaningFilters) meaningItemStatement {
	k := a.arm
	first := a.seen + 4
	project, rows := searchParam(first), searchParam(first+1)+"::bigint"
	items := k.name + "_kept_items"
	gate := "(select current from " + k.name + "_kept_gate)"
	within := "(select count(*) from " + items + ") <= " + rows
	body := k.name + `_kept_gate as materialized (
  select ` + store.FilteredPassIndexesCurrentSQL + ` as current
),
` + items + ` as materialized (
  ` + a.keptItems(filters, gate, project) + `
   limit ` + rows + ` + 1
),
` + k.name + `_kept as materialized (
  select v.id as meaning_id, v.owner_id as meaning_owner, v.project_key as meaning_project,
         v.embedding <=> $9::vector::halfvec(1536) as meaning_distance
    from ` + items + ` s
    cross join lateral (
      select v.project_key, v.kind, v.id, v.owner_id, v.model, v.embedding
        from meaning_vectors v
       where v.kind = '` + k.kind + `' and v.owner_id = s.id and v.project_key = ` + project + ` and v.model = $11
      offset 0
    ) v` + k.reads + meaningVectorSourceRead(k.kind, "$11", "") + `, q
   where ` + within + `
     and ` + k.live(searchParam(a.seen)) + `
     and ` + k.readable + k.filters(a.window) + `
   order by meaning_distance
   ` + searchWindowLimit + `
),
`
	answer := "select " + gate + ", case when " + within + " then " + meaningItemRows(k.name+"_kept") + " else '" + meaningKeptPastBound + "' end"
	text := "/* meaning " + meaningItemMarker[meaningKeptItem] + " " + k.graph.Key + " */" + a.opener + body
	unread := searchParamsUnread(text+answer, first+1)
	return meaningItemStatement{sql: text + meaningArmsUnreadSQL(unread) + answer, first: first, unread: unread}
}
