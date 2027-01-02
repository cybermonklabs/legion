package main

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// mixItemLookup asks the copy's tables which of the listed values, one list for each of holes, it holds.
// Its from goes on after the lists, whose columns are l.v1, l.v2 and l.v3, and extra is what the
// request takes from the row it finds.
type mixItemLookup struct {
	list  string
	holes []string
	from  string
	extra string
}

const mixItemValuesApart = "\x00"

func (l mixItemLookup) sql() string {
	var lists, columns []string
	for i := range l.holes {
		lists = append(lists, fmt.Sprintf("$%d::text[]", i+1))
		columns = append(columns, fmt.Sprintf("v%d", i+1))
	}
	return `select l.` + strings.Join(columns, ", l.") + `, ` + cmp.Or(l.extra, "''") +
		` from unnest(` + strings.Join(lists, ", ") + `) l(` + strings.Join(columns, ", ") + `)` + l.from
}

func (l mixItemLookup) values(holes []string, item mixItem) []string {
	out := make([]string, len(l.holes))
	for i, hole := range l.holes {
		out[i] = item.values[slices.Index(holes, hole)]
	}
	return out
}

func mixItemArtifact(route, alias string) string {
	for _, suffix := range []string{"/text", "/blocks", "/spec-form", "/summary"} {
		if strings.HasSuffix(route, suffix) {
			return mixVisibleDocument(alias)
		}
	}
	return `not exists (select 1 from public.artifact_deletions d where d.artifact_id = ` + alias + `.id and d.deleted_at is not null)
		and not ` + refs.DocumentRetired(alias+".id") + ` and ` + alias + `.session_id is null and ` + alias + `.project_key in ` + mixReadable +
		` and ` + outsideProbeProjects(alias+".project_key")
}

var mixTextIDs = map[string]bool{"graph_nodes": true, "priority_nodes": true, "workflow_nodes": true}

func mixItemRow(route, hole, value string) string {
	table := mixPlainIDTable(route, hole)
	alias, conds := table.Table, []string{}
	readable := func(issue string) string {
		return mixIssueReadable(issue) + ` and ` + outsideProbeProjects("split_part("+issue+", '-', 1)")
	}
	switch table.Table {
	case "artifacts":
		conds = append(conds, mixItemArtifact(route, alias))
	case "asks":
		conds = append(conds, mixSharedTokenItem(alias))
	case "comments":
		conds = append(conds, alias+`.deleted_at is null`, mixSharedTokenItem(alias))
	case "messages":
		conds = append(conds, alias+`.deleted_at is null`, `(`+alias+`.issue_key is null or `+readable(alias+".issue_key")+`)`)
	case "handoffs":
		conds = append(conds, readable(alias+".issue_key"))
	case "check_results":
		alias = "r"
		conds = append(conds, mixSharedTokenResult)
	}
	if !mixTextIDs[table.Table] {
		value = store.CastableUUID(value)
	}
	conds = append([]string{alias + `.` + table.Column + ` = ` + value}, conds...)
	if table.Where != "" {
		conds = append(conds, table.Where)
	}
	if table.Issue != "" {
		conds = append(conds, table.Issue+` = l.v1`)
	}
	return ` cross join lateral (select 1 from public.` + table.Table + ` ` + alias + ` where ` + strings.Join(conds, " and ") + ` offset 0) held`
}

func mixItemLookups(e *mixEntry) []mixItemLookup {
	if e.correlation == correlateReferenced {
		_, table := holeResolver(e.Route, "id")
		return []mixItemLookup{{list: "addresses of the " + table.Table, holes: []string{"id"}, extra: "named.owner", from: mixReferencedOwner(table.Table)}}
	}
	holes := routeHoles(e.Route)
	has := func(hole string) bool { return slices.Contains(holes, hole) }
	artifact := mixLookUp("artifacts", "a", `a.id = `+store.CastableUUID("l.v1")+` and `+mixItemArtifact(e.Route, "a"))
	var out []mixItemLookup
	owner, _ := holeResolver(e.Route, "key")
	switch {
	case !has("key"):
	case owner == resolveIssue:
		out = append(out, mixItemLookup{list: "issues", holes: []string{"key"}, from: mixLookUp("issues", "i", `i.key = l.v1 and `+mixSharedTokenIssue)})
	default:
		out = append(out, mixItemLookup{list: "projects", holes: []string{"key"},
			from: mixLookUp("projects", "p", `p.key = l.v1 and p.key in `+mixReadable+` and `+outsideProbeProjects("p.key"))})
	}
	switch {
	case has("slug"):
		of := `a.issue_key = l.v1`
		if owner == resolveProject {
			of = `a.issue_key is null and a.project_key = l.v1`
		}
		named := mixItemLookup{list: "documents by slug", holes: []string{"key", "slug"},
			from: mixLookUp("artifacts", "a", of+` and a.slug = l.v2 and `+mixItemArtifact(e.Route, "a"))}
		if has("number") {
			named.list, named.holes = "document versions by slug", append(named.holes, "number")
			named.from += mixLookUp("artifact_versions", "v", `v.artifact_id = a.id and v.number::text = l.v3`)
		}
		out = append(out, named)
	case has("phase"):
		out = append(out, mixItemLookup{list: "handoffs by phase", holes: []string{"key", "phase"}, from: mixLookUp("handoffs", "h", `h.issue_key = l.v1 and h.phase = l.v2`)})
	case has("id") && has("number"):
		out = append(out, mixItemLookup{list: "document versions", holes: []string{"id", "number"},
			from: artifact + mixLookUp("artifact_versions", "v", `v.artifact_id = a.id and v.number::text = l.v2`)})
	case has("block_id"):
		out = append(out, mixItemLookup{list: "document blocks", holes: []string{"id", "block_id"},
			from: artifact + mixLookUp("document_block_texts", "b", `b.artifact_id = a.id and b.block_id = l.v2`)})
	case e.correlation == correlateHandoffs:
		out = append(out, mixItemLookup{list: "handoffs", holes: []string{"key"}, extra: "named.ids",
			from: fmt.Sprintf(` cross join lateral (select string_agg(h.id::text, ',') as ids from (select h.id from public.handoffs h
				where h.issue_key = l.v1 order by md5(h.id::text) limit %d) h having count(*) > 0) named`, mixHandoffIDsMax)})
	case e.correlation == correlateChange:
		out = append(out, mixItemLookup{list: "documents of two versions", holes: []string{"id"}, extra: "newest.number",
			from: artifact + ` cross join lateral (select max(v.number)::text as number from public.artifact_versions v where v.artifact_id = a.id having max(v.number) >= 2) newest`})
	case e.correlation == correlateOwned:
		out = append(out, mixItemLookup{list: "rows of issues", holes: []string{"key", "id"}, from: mixItemRow(e.Route, "id", "l.v2")})
	case has("id"):
		out = append(out, mixItemLookup{list: "rows", holes: []string{"id"}, from: mixItemRow(e.Route, "id", "l.v1")})
	}
	return out
}

func (s *mixSetup) withinSpan(key string) bool {
	project, number, err := splitIssueKey(key)
	return err == nil && number <= s.spans[project]
}

func (s *mixSetup) itemWithinSpans(route string, item mixItem) bool {
	for i, hole := range routeHoles(route) {
		if resolver, _ := holeResolver(route, hole); resolver == resolveIssue && !s.withinSpan(item.values[i]) {
			return false
		}
	}
	return true
}

func loadMixItemRows(ctx context.Context, conn *pgx.Conn, p *mixPools, s *mixSetup) error {
	p.itemRows = map[string]map[string]string{}
	lookups, listed := map[string]mixItemLookup{}, map[string]map[string][]string{}
	for _, e := range slices.Concat(s.itemEntries(), s.referencedEntries()) {
		route := s.itemRoute(e)
		if route == nil || e.Kind == kindWrite || itemGap(e) != "" {
			continue
		}
		for _, lookup := range mixItemLookups(e) {
			sql := lookup.sql()
			if listed[sql] == nil {
				lookups[sql], listed[sql] = lookup, map[string][]string{}
			}
			for _, item := range route.Items {
				if s.itemWithinSpans(e.Route, item) {
					values := lookup.values(route.Holes, item)
					listed[sql][strings.Join(values, mixItemValuesApart)] = values
				}
			}
		}
	}
	for _, sql := range sortedKeys(lookups) {
		lookup, held := lookups[sql], map[string]string{}
		p.itemRows[sql] = held
		if len(listed[sql]) == 0 {
			continue
		}
		columns, args := make([][]string, len(lookup.holes)), make([]any, len(lookup.holes))
		for _, name := range sortedKeys(listed[sql]) {
			for i, value := range listed[sql][name] {
				columns[i] = append(columns[i], value)
			}
		}
		for i, column := range columns {
			args[i] = column
		}
		done := s.listing("the file's items among the " + lookup.list)
		rows, err := conn.Query(ctx, s.listText.of(sql), args...)
		if err != nil {
			return fmt.Errorf("the %s of -%s: %w", lookup.list, mixItemsFlag, err)
		}
		found, into := make([]string, len(lookup.holes)+1), make([]any, len(lookup.holes)+1)
		for i := range found {
			into[i] = &found[i]
		}
		if _, err := pgx.ForEachRow(rows, into, func() error {
			held[strings.Join(found[:len(lookup.holes)], mixItemValuesApart)] = found[len(lookup.holes)]
			return nil
		}); err != nil {
			return fmt.Errorf("the %s of -%s: %w", lookup.list, mixItemsFlag, err)
		}
		done(len(held))
	}
	return nil
}

func (s *mixSetup) itemIssues() []string {
	if s.opt.items == nil || !plannedQuery(s, drawQuestion) {
		return nil
	}
	var keys []string
	if route := s.opt.items.routes[mixIssueItems]; route != nil {
		for _, item := range route.Items {
			if s.withinSpan(item.values[0]) {
				keys = append(keys, item.values[0])
			}
		}
	}
	return keys
}

// takesWrite tells whether the copy's issue key takes a write of e: one that is open where the write
// needs it, that the shared token reads, and that no close of the run waits for.
func (s *mixSetup) takesWrite(e *mixEntry, key string) bool {
	return !s.pools.heldForClose(mixTarget{key: key}) && (s.pools.visibleIssues == nil || s.pools.visibleIssues[key]) &&
		(s.pools.openIssues == nil || !mixOpenIssueWrites[e.Method+" "+e.Route] || s.pools.openIssues[key])
}

func (s *mixSetup) replicaIssue(source string, replica int) string {
	project, number, _ := splitIssueKey(source)
	return fmt.Sprintf("%s-%d", project, number+replica*s.spans[project])
}

func (s *mixSetup) writtenReplica(e *mixEntry, source string, from int) (replica int, taken bool) {
	for k := range s.copy.Multiple {
		replica = (from + k) % s.copy.Multiple
		if s.takesWrite(e, s.replicaIssue(source, replica)) {
			return replica, true
		}
	}
	return from, false
}

// itemHeld tells which of the file's items the copy holds for a request of e, and what the request takes
// from the copy beside them. A setup that reads no row of the copy takes each that the copy's record allows.
func (s *mixSetup) itemHeld(e *mixEntry) func(mixItem) (extra string, held bool) {
	holes := routeHoles(e.Route)
	resolvers := make([]string, len(holes))
	for i, hole := range holes {
		resolvers[i], _ = holeResolver(e.Route, hole)
	}
	var lookups []mixItemLookup
	var rows []map[string]string
	if !s.pools.dry && e.Kind != kindWrite {
		lookups = mixItemLookups(e)
		for _, lookup := range lookups {
			rows = append(rows, s.pools.itemRows[lookup.sql()])
		}
	}
	return func(item mixItem) (extra string, held bool) {
		if !s.itemWithinSpans(e.Route, item) {
			return "", false
		}
		if s.pools.dry {
			for i, resolver := range resolvers {
				if resolver == resolveProject && s.spans[item.values[i]] == 0 {
					return "", false
				}
			}
			switch e.correlation {
			case correlateHandoffs:
				extra = "00000000-0000-4000-c000-000000000001"
			case correlateChange:
				extra = "2"
			}
			return extra, true
		}
		if e.Kind == kindWrite {
			_, held = s.writtenReplica(e, item.values[slices.Index(holes, "key")], 0)
			return "", held
		}
		switch e.correlation {
		case correlateRepo:
			held = slices.Contains(s.pools.repos, [2]string{item.values[slices.Index(holes, "owner")], item.values[slices.Index(holes, "repo")]})
			return "", held
		case correlateForwardMerge:
			repo := item.values[slices.Index(holes, "owner")] + "/" + item.values[slices.Index(holes, "repo")]
			held = slices.ContainsFunc(s.pools.forwardMerges, func(m mixForwardMerge) bool { return m.repo == repo })
			return "", held
		}
		for i, resolver := range resolvers {
			if resolver == resolveLogin && !slices.Contains(s.pools.commenters, item.values[i]) {
				return "", false
			}
		}
		for i, lookup := range lookups {
			found, ok := rows[i][strings.Join(lookup.values(holes, item), mixItemValuesApart)]
			if !ok {
				return "", false
			}
			extra = cmp.Or(found, extra)
		}
		if page, ok := s.eventPageOf(e, item); ok {
			extra = page.extra()
		}
		return extra, true
	}
}
