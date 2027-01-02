package graphstore

import (
	"strconv"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var conversationAboveDepth = strconv.Itoa(model.IssueDepthCap)

func issueAndAboveSQL(key string) string {
	return `(with recursive above as (
			select first.key, first.parent_key, 0 as depth
			from issues first where first.key = ` + key + `
			union
			select i.key, i.parent_key, a.depth + 1
			from issues i join above a on i.key = a.parent_key
			where a.depth < ` + conversationAboveDepth + `
		)
		select key from above)`
}

var conversationServesSQL = `
	select linked.kind, linked.id, linked.link, linked.to_kind, linked.to_id
	from unnest($1::text[], $2::text[], $3::text[], $4::text[], $5::text[], $6::text[]) with ordinality
		as linked(kind, id, link, to_kind, to_id, issue, position)
	cross join lateral (
		select coalesce(nullif(linked.issue, ''), (
			select o.to_id from graph_tuples o
			where o.from_kind = linked.kind and o.from_id = linked.id and o.kind = '` + TupleOfIssue + `'
			  and o.to_kind = '` + KindIssue + `' and o.asserted
			order by o.seq desc limit 1)) as key
	) issue
	where not exists (
		select 1 from graph_nodes q
		where q.kind = '` + KindRequirement + `' and q.id = linked.to_id and q.state <> '` + StateGone + `'
		  and exists (
			select 1 from graph_tuples o
			where o.from_kind = '` + KindRequirement + `' and o.from_id = q.id and o.kind = '` + TupleOfIssue + `'
			  and o.to_kind = '` + KindIssue + `' and o.asserted
			  and o.to_id = any(array` + issueAndAboveSQL("issue.key") + `)))
	order by linked.position
	limit 1`

func splitConversationLinks(links []conversationLink) (sources, serves []conversationLink) {
	for _, link := range links {
		if link.link == TupleServes {
			serves = append(serves, link)
			continue
		}
		sources = append(sources, link)
	}
	return sources, serves
}

func queueConversationServes(b *store.WriteBatch, links []conversationLink) {
	const what = "read the requirements the write's checks serve"
	b.Queue(what, conversationServesSQL, conversationLinkArgs(links)...).QueryRow(func(row pgx.Row) error {
		return conversationLinkRefusal(what, row)
	})
}
