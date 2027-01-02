package store

import (
	"fmt"
	"slices"
	"strings"
)

var goingTables = []string{
	"going_events", "going_plan_landings", "going_plan_rows", "going_plans", "going_request_posts", "going_request_sources",
	"going_requests", "going_run_events", "going_run_steps", "going_runs",
}

const unnamedHolder = `t.kind = 'issue' and not exists (select from public.going_request_sources agent where agent.request_id = t.request_id and agent.kind = 'session')
  and case when t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null
    then exists (select from public.issues held where held.key = t.item_id and held.claimed_by ->> 'kind' = 'session')
    else t.target_project_keys is null or '` + NobodyTarget + `' = any(t.target_project_keys) end`

func closeUnplacedRows(classes RowSecurityList) {
	for _, name := range goingTables {
		table := classes[name]
		table.ClosedUnplaced = true
		if name == "going_request_sources" {
			table.NobodyWhen = unnamedHolder
		}
		classes[name] = table
	}
}

func (l RowSecurityList) runNotesSources(name string, read stampReader) string {
	run, noted := l[name].Parents[0], fmt.Sprintf("p.shape >= %d", GoingRunShapeWithSources)
	if read != nil {
		return read.exists(run, noted)
	}
	return "exists (select from public." + run.Table + " p where (" + run.On + ") and " + noted + ")"
}

func (l RowSecurityList) closedCopies(name string, read stampReader) string {
	edges := l[name].edges()
	var closed []string
	for _, edge := range edgesThatCopy(edges, true) {
		held := l.holdsNobody(edge)
		if held == "" || !l.gives(edge) || slices.ContainsFunc(edges, func(live RowSecurityParent) bool {
			return !live.Copy && live.Table == edge.Table && live.On == edge.On && live.Second == edge.Second
		}) {
			continue
		}
		exists := "exists (select from public." + edge.Table + " p where (" + edge.On + ") and (" + held + "))"
		if read != nil {
			exists = read.exists(edge, held)
		}
		closed = append(closed, exists)
	}
	return strings.Join(closed, " or ")
}
