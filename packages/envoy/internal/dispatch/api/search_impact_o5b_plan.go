package api

import (
	"fmt"
	"strings"

	"github.com/sjawhar/envoy/internal/contracts"
)

// O5b's statements, built as O5's are (search_impact_plan.go): pure builders that read no
// corpus table. Each statement O5b adds opens with one marker of its own, which ends in " */",
// so no marker is a prefix of another or of one of O5's (impactMark*). O5's own statements keep
// O5's markers; a switch that is off leaves O5's statement in place.
const (
	o5bMarkCount            = "/* seedspeed-impact-o5b:count */\n"
	o5bMarkCountProjects    = "/* seedspeed-impact-o5b:count-projects */\n"
	o5bMarkAuthor           = "/* seedspeed-impact-o5b:author */\n"
	o5bMarkPostingBatch     = "/* seedspeed-impact-o5b:posting-batch */\n"
	o5bMarkQueryBestBatch   = "/* seedspeed-impact-o5b:query-best-batch */\n"
	o5bMarkFilterCandidates = "/* seedspeed-impact-o5b:filter-candidates */\n"
	o5bMarkFilterCount      = "/* seedspeed-impact-o5b:filter-count */\n"
	o5bMarkFilterBest       = "/* seedspeed-impact-o5b:filter-best */\n"
)

// o5bCountLimit is the count's sentinel, one past contracts.SearchCountCap, the limit O5's count
// statement (impactRead.countStatement) and its page totals (impactPlacedTotals) apply.
const o5bCountLimit = contracts.SearchCountCap + 1

// o5bFilterLimit is how many rows of one kind the filter change reads before it leaves the
// request to the other changes: one past the cutover O5 uses for its GIN branch.
const o5bFilterLimit = impactGINCutover + 1

// o5bAuthorSource is the author change's source: exactly the rows of O5's impactAuthorSource,
// a row with no project or a row whose node is author-only now, read through
// o5b_search_items_no_project and through graph_nodes_author_only and o5b_search_items_node
// rather than through the GIN index's every match. The two arms are disjoint, and graph_nodes
// holds one row for a node, so no row is read twice.
const o5bAuthorSource = `(select si.* from search_items si where si.project_key is null
	  union all
	  select si.* from graph_nodes g join search_items si on si.node_kind = g.kind and si.node_id = g.id
	   where g.visibility = 'author' and si.project_key is not null) s`

// o5bAuthorStatement is the author change's leg: O5's author-gin statement over o5bAuthorSource.
func (r impactRead) o5bAuthorStatement() string {
	return r.bestStatement(o5bMarkAuthor, o5bAuthorSource)
}

// o5bPostingBatchSQL is one posting read (impactPostingsSQL) for each list $1..$5 names, in one
// statement: each list's two seeks are impactPostingsSQL's, so each list gets the same 128 rows
// in the same order. The rows are ordered by the list's 1-based slot, then as each list orders
// them.
const o5bPostingBatchSQL = o5bMarkPostingBatch + `select c.slot, r.item, r.impact
	  from unnest($1::text[], $2::text[], $3::text[], $4::float8[], $5::text[]) with ordinality
	       as c(lexeme, project_key, kind, frontier, last_item, slot)
	  cross join lateral (select remaining.item, remaining.impact from (
	      (select p.item, p.impact from public.o5_impact_postings p
	        where p.lexeme = c.lexeme and p.project_key = c.project_key and p.kind = c.kind
	          and p.impact = c.frontier and p.item > c.last_item
	        order by p.item limit 128)
	      union all
	      (select p.item, p.impact from public.o5_impact_postings p
	        where p.lexeme = c.lexeme and p.project_key = c.project_key and p.kind = c.kind
	          and p.impact < c.frontier
	        order by p.impact desc, p.item limit 128)
	    ) remaining order by remaining.impact desc, remaining.item limit 128) r
	  order by c.slot, r.impact desc, r.item`

// o5bBatchSource is impactBatchSource for several walks at once: the items $10 and $11 name
// together, each of them once, with every author-only row left out as O5's walk leaves it out.
const o5bBatchSource = `(select si.* from unnest($10::text[], $11::text[]) c(kind, id)
	  join search_items si on si.kind = c.kind and si.id = c.id
	  where not exists(select from graph_nodes g where g.kind = si.node_kind
	    and g.id = si.node_id and g.visibility = 'author')) s`

// o5bQueryBestBatchStatement is O5's query-best statement for every walk of a round at once:
// the same arms, the same order and the same depth, numbered within each walk ($12, aligned with
// $10 and $11) instead of within each kind, since a walk is one project and one kind and its
// items belong to no other walk.
func (r impactRead) o5bQueryBestBatchStatement() string {
	return o5bMarkQueryBestBatch + r.kinds(o5bBatchSource, true) + `chosen as (
	  select k.kind, k.id, k.r, k.updated_at, c.walk,
	    row_number() over(partition by c.walk order by k.own desc, k.r desc, k.updated_at desc, k.id) as pos
	  from kinds k join unnest($10::text[], $11::text[], $12::int8[]) c(kind, id, walk)
	    on c.kind = k.kind and c.id = k.id)
	select walk, kind, id, r, updated_at from chosen where pos <= ` + fmt.Sprint(contracts.SearchKindDepth) + `
	order by walk, pos`
}

// o5bCountProjectsSQL lists the projects whose postings hold the lexeme $1, one index descent
// each (a loose scan of o5_impact_ordered), for a count over every project.
const o5bCountProjectsSQL = o5bMarkCountProjects + `with recursive o5b_projects(project_key) as (
	  (select p.project_key from public.o5_impact_postings p where p.lexeme = $1 order by p.project_key limit 1)
	  union all
	  select (select p.project_key from public.o5_impact_postings p
	           where p.lexeme = $1 and p.project_key > o.project_key order by p.project_key limit 1)
	    from o5b_projects o where o.project_key is not null)
	select project_key from o5b_projects where project_key is not null`

// o5bCountWalk is the count's walk of the postings of the lexeme $10: for each list (a project
// $11 and a kind $12) in turn, the rows after its cursor (the impact $13 and item $14: positive
// infinity and the empty item for a list not yet read) in o5_impact_ordered's order, at most $15
// in all. Each list reads impactPostingsSQL's two seeks, so a list's rows are a prefix of what
// follows its cursor, and the statement's limit ends the index scans once $15 rows are read.
const o5bCountWalk = `o5b_walk as materialized (
	  select c.slot, c.kind, w.item, w.impact
	    from unnest($11::text[], $12::text[], $13::float8[], $14::text[]) with ordinality
	         as c(project_key, kind, frontier, last_item, slot)
	    cross join lateral (
	      (select p.item, p.impact from public.o5_impact_postings p
	        where p.lexeme = $10 and p.project_key = c.project_key and p.kind = c.kind
	          and p.impact = c.frontier and p.item > c.last_item
	        order by p.item limit $15)
	      union all
	      (select p.item, p.impact from public.o5_impact_postings p
	        where p.lexeme = $10 and p.project_key = c.project_key and p.kind = c.kind
	          and p.impact < c.frontier
	        order by p.impact desc, p.item limit $15)
	      limit $15) w
	   limit $15),
	`

// o5bCountWalkSource is the walked rows as search_items rows, every row author-only now left
// out: o5bCountOtherRows counts those.
const o5bCountWalkSource = `select si.* from o5b_walk w join search_items si on si.kind = w.kind and si.id = w.item
	   where not exists(select from graph_nodes g where g.kind = si.node_kind
	     and g.id = si.node_id and g.visibility = 'author')`

// o5bCountOtherRows is every row no posting list reaches, which the first count statement reads
// once: a row with no project; a row with a project that is author-only now, whether or not it
// has postings; and a row with a project that is not author-only now and has no posting
// (o5b_unposted), such as a row made visible to every reader after its postings were written. With
// o5bCountWalkSource they are every row of search_items that can hold the walked lexeme, each
// once.
const o5bCountOtherRows = `
	  union all
	  select si.* from search_items si where si.project_key is null
	  union all
	  select si.* from graph_nodes g join search_items si on si.node_kind = g.kind and si.node_id = g.id
	   where g.visibility = 'author' and si.project_key is not null
	  union all
	  select si.* from public.o5b_unposted u join search_items si on si.kind = u.kind and si.id = u.item
	   where si.project_key is not null and not exists(select from graph_nodes g where g.kind = si.node_kind
	     and g.id = si.node_id and g.visibility = 'author')`

// o5bCountTail answers the statement's visible rows that are not the issues the query names by
// key, those issues, and for each list it read (its slot), the rows it read and the last of
// them in index order, the list's new cursor.
const o5bCountTail = `o5b_walked as (
	  select slot, count(*) as walked,
	         (array_agg(impact order by impact, item desc))[1] as frontier,
	         (array_agg(item order by impact, item desc))[1] as last_item
	    from o5b_walk group by slot)
	select (select count(*) from kinds where not own), (select count(*) from kinds where own),
	       coalesce((select array_agg(slot order by slot) from o5b_walked), '{}'::int8[]),
	       coalesce((select array_agg(walked order by slot) from o5b_walked), '{}'::int8[]),
	       coalesce((select array_agg(frontier order by slot) from o5b_walked), '{}'::float8[]),
	       coalesce((select array_agg(last_item order by slot) from o5b_walked), '{}'::text[])`

// o5bCountStatement is one statement of the count change's walk, over the same arms, filters,
// live joins and visibility as O5's count (impactRead.countStatement). The first statement of a
// request also reads o5bCountOtherRows; every later one reads walked rows alone. Its arguments
// are r.args, then the lexeme, the lists' projects, kinds, frontiers and last items, and the
// most rows it reads.
func (r impactRead) o5bCountStatement(first bool) string {
	source := o5bCountWalkSource
	if first {
		source += o5bCountOtherRows
	}
	kinds := strings.TrimPrefix(r.kinds(`(`+source+`) s`, false), r.prefix)
	return o5bMarkCount + r.prefix + o5bCountWalk + kinds + o5bCountTail
}

// o5bFilterDriver is which filter the filter change reads its rows by.
type o5bFilterDriver int

const (
	o5bFilterByTime o5bFilterDriver = iota
	o5bFilterByStatus
)

// o5bFilterDrivers are the filters this request sets that the filter change can read by, the
// time window first.
func (r impactRead) o5bFilterDrivers() []o5bFilterDriver {
	var drivers []o5bFilterDriver
	if r.parameters.since != nil || r.parameters.until != nil {
		drivers = append(drivers, o5bFilterByTime)
	}
	if r.parameters.status != "" {
		drivers = append(drivers, o5bFilterByStatus)
	}
	return drivers
}

// o5bTimeWindow is the time filter over written, as searchRowFilters applies it: from
// updated_since ($6) and before updated_to ($7), each where the request sets it.
func (r impactRead) o5bTimeWindow(written string) string {
	var terms []string
	if r.parameters.since != nil {
		terms = append(terms, written+" >= $6")
	}
	if r.parameters.until != nil {
		terms = append(terms, written+" < $7")
	}
	return strings.Join(terms, " and ")
}

// o5bFilterPart is the rows of one kind that pass the filter driver reads by, each as the kind
// and id search_items keys it, at most o5bFilterLimit: by time, each kind's written time as its
// arm reads it (searchRowFilters, buildSearchKeywordLegsFrom), in that time's index order; by
// status, the items of the issues in that status, as each arm joins its issue.
func (r impactRead) o5bFilterPart(kind int, driver o5bFilterDriver) string {
	limit := fmt.Sprint(o5bFilterLimit)
	if driver == o5bFilterByStatus {
		switch kind {
		case searchIssueKind:
			return `select 'issue'::text as kind, i.key as id from issues i where i.status = $4 limit ` + limit
		case searchDocumentKind:
			return `select 'document'::text as kind, a.id::text as id from issues i join artifacts a on a.issue_key = i.key
	     where i.status = $4 and a.kind = 'doc' limit ` + limit
		case searchCommentKind:
			return `select 'comment'::text as kind, c.id::text as id from issues i join comments c on c.issue_key = i.key
	     where i.status = $4 limit ` + limit
		case searchAskKind:
			return `select 'ask'::text as kind, k.id::text as id from issues i join asks k on k.issue_key = i.key
	     where i.status = $4 limit ` + limit
		default:
			return `select 'message'::text as kind, m.id::text as id from issues i join messages m on m.issue_key = i.key
	     where i.status = $4 limit ` + limit
		}
	}
	var id, from, written, also string
	switch kind {
	case searchIssueKind:
		id, from, written = "i.key", "issues i", "i.updated_at"
	case searchDocumentKind:
		id, from, written, also = "si.id", "search_items si", "si.written_at", "si.kind = 'document' and "
	case searchCommentKind:
		id, from, written = "c.id::text", "comments c", "coalesce(c.edited_at, c.created_at)"
	case searchAskKind:
		id, from, written = "k.id::text", "asks k", "coalesce(k.edited_at, k.created_at)"
	default:
		id, from, written, also = "m.id::text", "messages m", "coalesce(m.edited_at, m.created_at)", "m.issue_key is not null and "
	}
	return `select '` + searchIndexedKinds[kind] + `'::text as kind, ` + id + ` as id from ` + from + `
	     where ` + also + r.o5bTimeWindow(written) + ` order by ` + written + ` desc limit ` + limit
}

// o5bFilterRows is every ranked kind's o5bFilterPart, as one union.
func (r impactRead) o5bFilterRows(driver o5bFilterDriver) string {
	var parts []string
	for kind := range searchIndexedKinds {
		if r.parameters.kinds.ranks(searchIndexedKinds[kind]) {
			parts = append(parts, `(`+r.o5bFilterPart(kind, driver)+`)`)
		}
	}
	if len(parts) == 0 {
		return `select null::text as kind, null::text as id where false`
	}
	return strings.Join(parts, "\n\t  union all ")
}

// o5bFilterCandidatesStatement counts the rows o5bFilterRows reads, which decides whether the
// filter change reads by driver: at most impactGINCutover, and no part has reached its limit.
func (r impactRead) o5bFilterCandidatesStatement(driver o5bFilterDriver) string {
	return o5bMarkFilterCandidates + r.q() + `select count(*) from (` + r.o5bFilterRows(driver) + `) f`
}

// o5bFilterSource is the rows the filter reads as search_items rows. On O5's posting branch
// (postings) it keeps the rows that branch can rank: a row with no project or author-only now,
// as author-gin reads them, and a row that a posting list of one of the query's words ($10) in
// one of the projects the walks read ($11) holds, as the walks read them.
func (r impactRead) o5bFilterSource(driver o5bFilterDriver, postings bool) string {
	where := ""
	if postings {
		where = `
	  where si.project_key is null
	     or exists(select from graph_nodes g where g.kind = si.node_kind and g.id = si.node_id and g.visibility = 'author')
	     or exists(select from public.o5_impact_postings p where p.kind = si.kind and p.item = si.id
	       and p.lexeme = any($10::text[]) and p.project_key = any($11::text[]))`
	}
	return `(select si.* from (` + r.o5bFilterRows(driver) + `) f
	  join search_items si on si.kind = f.kind and si.id = f.id` + where + `) s`
}

// o5bFilterCountStatement is O5's count (impactRead.countStatement) over the filtered rows.
func (r impactRead) o5bFilterCountStatement(driver o5bFilterDriver) string {
	return o5bMarkFilterCount + r.kinds(r.o5bFilterSource(driver, false), false) +
		`impact_counted as (select 1 from kinds limit 10001) select count(*) from impact_counted`
}

// o5bFilterBestStatement is O5's ranking statement (impactRead.bestStatement) over the filtered
// rows: every one of them, the best depth of each kind kept.
func (r impactRead) o5bFilterBestStatement(driver o5bFilterDriver, postings bool) string {
	return r.bestStatement(o5bMarkFilterBest, r.o5bFilterSource(driver, postings))
}
