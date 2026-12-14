package graphstore

import (
	"strconv"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const tupleProjectRepairRows = `
	, ends as materialized (
		select seq, bool_or(is_from) as is_from, bool_or(is_to) as is_to
		from (
			select t.seq, true as is_from, false as is_to
			from scoped n cross join lateral (
				select seq from graph_tuples t where t.from_kind = n.kind and t.from_id = n.id offset 0
			) t
			union all
			select t.seq, false, true
			from scoped n cross join lateral (
				select seq from graph_tuples t
				where t.to_kind = n.kind and t.to_id = n.id and t.to_kind <> 'value' offset 0
			) t
			union all
			select t.seq, true, false
			from scoped n cross join lateral (
				select seq from graph_tuples t
				where t.from_kind in ('ask_block', 'comment_block', 'message_block')
				  and (split_part(split_part(t.from_id, '#', 1), '/', 1) || '/' ||
				       split_part(split_part(t.from_id, '#', 1), '/', 2)) = n.kind || '/' || n.id
				  and split_part(split_part(t.from_id, '#', 1), '/', 1) = n.kind
				  and split_part(split_part(t.from_id, '#', 1), '/', 2) = n.id offset 0
			) t
			union all
			select t.seq, false, true
			from scoped n cross join lateral (
				select seq from graph_tuples t
				where t.to_kind in ('ask_block', 'comment_block', 'message_block')
				  and (split_part(split_part(t.to_id, '#', 1), '/', 1) || '/' ||
				       split_part(split_part(t.to_id, '#', 1), '/', 2)) = n.kind || '/' || n.id
				  and split_part(split_part(t.to_id, '#', 1), '/', 1) = n.kind
				  and split_part(split_part(t.to_id, '#', 1), '/', 2) = n.id offset 0
			) t
		) matched group by seq
	), locked as materialized (
		select t.seq, t.from_kind, t.from_id, t.to_kind, t.to_id, e.is_from, e.is_to
		from ends e join graph_tuples t on t.seq = e.seq
		order by t.seq for no key update of t
	), repaired as materialized (
		select t.seq, t.is_from, t.is_to,
		       case when t.is_from then dispatch_rule_project_of_node(t.from_kind, t.from_id) end as from_project,
		       case when t.is_to then dispatch_rule_project_of_node(t.to_kind, t.to_id) end as to_project,
		       case when t.is_from then dispatch_rule_project_of_node_check(t.from_kind, t.from_id) end as from_check_project,
		       case when t.is_to then dispatch_rule_project_of_node_check(t.to_kind, t.to_id) end as to_check_project,
		       case when t.is_from then dispatch_rule_project_of_node_source(t.from_kind, t.from_id) end as from_source_project,
		       case when t.is_to then dispatch_rule_project_of_node_source(t.to_kind, t.to_id) end as to_source_project
		from locked t
	)
	update graph_tuples t
	set from_rule_project = case when r.is_from then r.from_project else t.from_rule_project end,
	    to_rule_project = case when r.is_to then r.to_project else t.to_rule_project end,
	    from_check_rule_project = case when r.is_from then r.from_check_project else t.from_check_rule_project end,
	    to_check_rule_project = case when r.is_to then r.to_check_project else t.to_check_rule_project end,
	    from_source_rule_project = case when r.is_from then r.from_source_project else t.from_source_rule_project end,
	    to_source_rule_project = case when r.is_to then r.to_source_project else t.to_source_rule_project end
	from repaired r where t.seq = r.seq
	  and ((r.is_from and (t.from_rule_project, t.from_check_rule_project, t.from_source_rule_project)
	          is distinct from (r.from_project, r.from_check_project, r.from_source_project))
	    or (r.is_to and (t.to_rule_project, t.to_check_rule_project, t.to_source_rule_project)
	          is distinct from (r.to_project, r.to_check_project, r.to_source_project)))
`

func tupleProjectRepair(scoped string) string {
	return `with scoped as materialized (` + scoped + `)` + tupleProjectRepairRows
}

func scopedGraphNodesLock(owners, candidates string) string {
	return `
	with active as materialized (
		select dispatch_rule_project_writing() as writing
	), locked_keys as (
		select owner.kind, owner.id from active, (` + owners + `) owner where active.writing
		union
		select child.kind, child.id from active, (` + candidates + `) owner
		cross join lateral (
			select kind, id from public.graph_nodes child
			where child.kind in ('ask_block', 'comment_block', 'message_block')
			  and (split_part(split_part(child.id, '#', 1), '/', 1) || '/' ||
			       split_part(split_part(child.id, '#', 1), '/', 2)) = owner.kind || '/' || owner.id
			  and split_part(split_part(child.id, '#', 1), '/', 1) = owner.kind
			  and split_part(split_part(child.id, '#', 1), '/', 2) = owner.id
			offset 0
		) child
		where active.writing
	)
	select 1 from public.graph_nodes held
	join locked_keys on locked_keys.kind = held.kind and locked_keys.id = held.id
	order by held.kind collate "C", held.id collate "C"
	for update of held`
}

func scopedGraphNodeInsertSource(first int, sourceExpr string) string {
	kindParam := "$" + strconv.Itoa(first)
	idParam := "$" + strconv.Itoa(first+1)
	projectParam := "$" + strconv.Itoa(first+9)
	partiesParam := "$" + strconv.Itoa(first+10)
	return `
	select kind, id, supertag, visibility, state, attributes, made_at, made_by, ` + sourceExpr + `,
	       project_key, string_to_array(parties, ' ')
	from (
		select ` + nodeColumns + `, is_tail,
		       lag(kind) over ordered as prev_kind, lag(id) over ordered as prev_id
		from (
			select node.*, false as is_tail
			from unnest(` + nodeArrays(first) + `) as node(` + nodeColumns + `)
			union all select null::text, null::text, null::text, null::text, null::text,
			                 null::jsonb, null::timestamptz, null::jsonb, null::bigint, null::text, null::text, true
		) raw
		window ordered as (order by kind collate "C", id collate "C")
		offset 0
	) bounded
	where case when public.dispatch_rule_project_lock_interval(
		` + kindParam + `::text[], ` + idParam + `::text[], ` + projectParam + `::text[], ` + partiesParam + `::text[],
		prev_kind, prev_id, kind, id
	) then not is_tail else false end`
}

func queueScopedGraphNodesLock(b *store.WriteBatch, owners, candidates string, arguments func() ([]any, error)) {
	store.QueueSwitchedToOwner(b, func(b *store.WriteBatch) {
		b.QueueBuilt("lock graph nodes and their dependent item blocks in key order",
			scopedGraphNodesLock(owners, candidates), arguments)
	})
}

const blockNodeProjectRepairRows = `
	, block_ends as materialized (
		select child.kind, child.id from scoped owner cross join lateral (
			select kind, id from graph_nodes child
			where child.kind in ('ask_block', 'comment_block', 'message_block')
			  and (split_part(split_part(child.id, '#', 1), '/', 1) || '/' ||
			       split_part(split_part(child.id, '#', 1), '/', 2)) = owner.kind || '/' || owner.id
			  and split_part(split_part(child.id, '#', 1), '/', 1) = owner.kind
			  and split_part(split_part(child.id, '#', 1), '/', 2) = owner.id
			offset 0
		) child
	), locked as materialized (
		select child.kind, child.id from block_ends named
		join graph_nodes child on child.kind = named.kind and child.id = named.id
		order by child.kind collate "C", child.id collate "C" for no key update of child
	), repaired as materialized (
		select kind, id, dispatch_rule_project_of_node(kind, id) as project,
		       dispatch_rule_project_of_node_source(kind, id) as source_project
		from locked
	)
	update graph_nodes child
	set rule_project = repaired.project, source_rule_project = repaired.source_project
	from repaired where child.kind = repaired.kind and child.id = repaired.id
	  and (child.rule_project, child.source_rule_project)
	      is distinct from (repaired.project, repaired.source_project)
`

func blockNodeProjectRepair(scoped string) string {
	return `with scoped as materialized (` + scoped + `)` + blockNodeProjectRepairRows
}

var markedProjectNodes = `
	select g.kind, g.id from unnest($1::text[], $2::text[], $5::text[], $6::text[]) as named(kind, id, project_key, parties)
	cross join lateral (
		select kind, id, project_key, parties, source_event from graph_nodes g
		where g.kind = named.kind and g.id = named.id offset 0
	) g
	where (named.project_key is not null or named.parties is not null)
	  and (g.project_key is not null or g.parties is not null) and dispatch_rule_project_writing()
	  and ($4::boolean or (g.source_event < 0 and (-g.source_event) / ` + strconv.Itoa(markSpan) + ` = $3::bigint
	       and ((-g.source_event) % ` + strconv.Itoa(markSpan) + `)::integer & ` + strconv.Itoa(markProject|markParties) + ` <> 0))
`

func queueTupleProjectRepair(b *store.WriteBatch, columns *[]any, mark int64, keptCause bool) {
	store.QueueSwitchedToOwner(b, func(b *store.WriteBatch) {
		var encoded []any
		arguments := func() ([]any, error) {
			if encoded == nil {
				args := *columns
				encoded = []any{args[0], args[1], mark, keptCause, args[2], args[3]}
			}
			return encoded, nil
		}
		b.QueueBuilt("repair the projects of a scoped node's item blocks", blockNodeProjectRepair(markedProjectNodes), arguments)
		b.QueueBuilt("repair the projects of a scoped node's tuples", tupleProjectRepair(markedProjectNodes), arguments)
	})
}
