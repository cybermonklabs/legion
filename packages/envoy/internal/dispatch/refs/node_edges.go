package refs

import (
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func nodeEdges(end, kind, id string) string {
	address := id
	if end == "to" {
		address = `(select ` + id + `::text)`
	}
	view := `graph_edges g where g.` + end + `_kind = '` + kind + `' and g.` + end + `_id = ` + address
	replaced, arms := keyedEdges(end, kind, id)
	if len(arms) == 0 {
		return view
	}
	return `(
			select g.from_kind, g.from_id, g.kind, g.to_kind, g.to_id, g.created_at, g.source_seq, g.dependency_kind
			from ` + view + ` and not (` + replaced + `)
			union all
			` + strings.Join(arms, `
			union all
			`) + `
		) g where true`
}

func keyedEdges(end, kind, id string) (replaced string, arms []string) {
	key, address := store.CanonicalUUID(id+`::text`), id
	if end == "to" {
		key, address = `(select `+key+`)`, `(select `+id+`::text)`
	}
	naming := func(from, table, relation, column string) string {
		return `select '` + from + `', x.id::text, '` + relation + `', '` + kind + `', x.` + column + `::text, x.created_at, null, null
			from ` + table + ` x where x.` + column + ` = ` + key
	}
	blocksOf := func(item ItemKind) string {
		tables, _ := item.tables()
		return `select '` + item.BlockKind() + `', b.node_id, 'part_of', '` + kind + `', b.` + tables.item + `::text, b.created_at, null, null
			from ` + tables.blocks + ` b where ` + itemBlockCurrent + ` and b.` + tables.item + ` = ` + key
	}
	switch end + " " + kind {
	case "from ask":
		// kept for one release: asks-arms
		return `g.kind in ('anchored_to', 'owned_by', 'followed_by')`, []string{
			placedEdges("ask", "asks", `coalesce(x.block_artifact_id, (x.anchor->>'artifact_id')::uuid)`, key),
			`select 'ask', f.ask_id::text, 'followed_by', 'session', f.session_id, f.since, null, null
			from ask_followers f where ` + rowNamesNoNode(`f.node_kind`) + ` and f.ask_id = ` + key,
			projectedEdges("asks", "ask", `t.from_id = `+address+` and t.kind in ('anchored_to', 'owned_by')`),
			projectedEdges("ask_followers", "ask", `t.from_id = `+address+` and t.kind = 'followed_by'`),
		}
	case "from comment":
		return `g.kind in ('anchored_to', 'owned_by', 'replies_to', 'answers')`, []string{
			placedEdges("comment", "comments", `(x.anchor->>'artifact_id')::uuid`, key),
			projectedEdges("comments", "comment", `t.from_id = `+address+` and t.kind in ('anchored_to', 'owned_by')`),
			`select 'comment', x.id::text, named.kind, named.to_kind, named.to_id, x.created_at, null, null
			from comments x cross join lateral (values
				('replies_to', 'comment', x.reply_to::text),
				('answers', 'comment', x.answers::text),
				('replies_to', 'ask', x.ask_id::text),
				('replies_to', case when x.replies_to_block like 'ask/%' then 'ask_block' else 'comment_block' end, x.replies_to_block)
			) named (kind, to_kind, to_id)
			where x.id = ` + key + ` and named.to_id is not null`,
		}
	case "from message":
		return `g.kind = 'replies_to'`, []string{
			`select 'message', x.id::text, 'replies_to', named.to_kind, named.to_id, x.created_at, null, null
			from messages x cross join lateral (values
				('message', x.in_reply_to::text),
				('message_block', x.replies_to_block)
			) named (to_kind, to_id)
			where x.id = ` + key + ` and named.to_id is not null`,
		}
	case "from artifact":
		return `g.kind = 'attached_to' or g.kind = 'part_of' and g.to_kind = 'issue'`, []string{
			`select 'artifact', x.id::text, 'attached_to', 'issue', x.issue_key, x.created_at, null, null
			from artifacts x where x.issue_key is not null and x.id = ` + key,
		}
	case "from component":
		return `g.kind in ('part_of', 'depends_on', 'needs')`, []string{
			`select 'component', c.project_key || '/' || c.id, 'part_of', 'component', c.project_key || '/' || c.parent, s.imported_at, null, null
			from ` + componentByAddress(`components`, `c`, id) + `
			join architecture_snapshots s on s.id = c.snapshot_id
			where c.parent is not null`,
			`select 'component', d.project_key || '/' || d.from_id, 'depends_on', 'component', d.project_key || '/' || d.to_id, s.imported_at, null, d.kind
			from ` + addressedComponent(`component_depends`, `d`, `from_id`, id) + `
			join components c on c.project_key = d.project_key and c.id = d.from_id
			join architecture_snapshots s on s.id = c.snapshot_id`,
		}
	case "to artifact":
		into := `t.to_kind = 'artifact' and t.to_id = ` + address + ` and t.kind = 'anchored_to'`
		return `g.kind = 'anchored_to' and g.from_kind in ('ask', 'comment')`, []string{
			// kept for one release: asks-arms
			anchoredEdges("ask", "asks", "dispatch_ask_anchor_keys", address),
			projectedEdges("asks", "ask", into),
			anchoredEdges("comment", "comments", "dispatch_comment_anchor_keys", address),
			projectedEdges("comments", "comment", into),
		}
	case "to ask":
		return `g.from_kind = 'comment' and g.kind = 'replies_to' or g.from_kind = 'ask_block' and g.kind = 'part_of'`, []string{
			naming("comment", "comments", "replies_to", "ask_id"),
			blocksOf(ItemAsk),
		}
	case "to comment":
		return `g.from_kind = 'comment' and g.kind in ('replies_to', 'answers') or g.from_kind = 'comment_block' and g.kind = 'part_of'`, []string{
			naming("comment", "comments", "replies_to", "reply_to"),
			naming("comment", "comments", "answers", "answers"),
			blocksOf(ItemComment),
		}
	case "to message":
		return `g.from_kind = 'message' and g.kind = 'replies_to' or g.from_kind = 'message_block' and g.kind = 'part_of'`, []string{
			naming("message", "messages", "replies_to", "in_reply_to"),
			blocksOf(ItemMessage),
		}
	case "to component":
		return `g.from_kind = 'component' and g.kind in ('part_of', 'depends_on', 'needs') or g.from_kind = 'issue' and g.kind = 'affects'`, []string{
			`select 'component', c.project_key || '/' || c.id, 'part_of', 'component', c.project_key || '/' || c.parent, s.imported_at, null, null
			from public.dispatch_component_child_keys(array[` + id + `::text]) found
			join components c on c.project_key = found.project_key and c.id = found.id
			join architecture_snapshots s on s.id = c.snapshot_id`,
			`select 'component', d.project_key || '/' || d.from_id, 'depends_on', 'component', d.project_key || '/' || d.to_id, s.imported_at, null, d.kind
			from public.dispatch_component_dependent_keys(array[` + id + `::text]) found
			join component_depends d on d.project_key = found.project_key and d.from_id = found.from_id and d.to_id = found.to_id
			join components c on c.project_key = d.project_key and c.id = d.from_id
			join architecture_snapshots s on s.id = c.snapshot_id`,
			`select 'issue', m.issue_key, 'affects', 'component', m.project_key || '/' || m.component_id, c.updated_at, null, null
			from public.dispatch_component_member_keys(array[` + id + `::text]) found
			join issue_component_members m on m.issue_key = found.issue_key and m.component_id = found.component_id
			join issue_components c on c.issue_key = m.issue_key`,
		}
	}
	return "", nil
}

func placedEdges(kind, table, anchored, key string) string {
	return `select '` + kind + `', x.id::text, place.kind, 'artifact', a.ref_key, x.created_at, null, null
			from (
				select x.id, x.created_at, x.artifact_id, ` + anchored + ` as anchored_id
				from ` + table + ` x where ` + rowNamesNoNode(`x.node_kind`) + ` and x.id = ` + key + ` offset 0
			) x
			cross join lateral (values ('anchored_to', x.anchored_id), ('owned_by', x.artifact_id)) place (kind, artifact_id)
			join artifacts a on a.id = place.artifact_id`
}

func anchoredEdges(kind, table, keys, address string) string {
	return `select '` + kind + `', x.id::text, 'anchored_to', 'artifact', ` + address + `, x.created_at, null, null
			from ` + table + ` x where ` + rowNamesNoNode(`x.node_kind`) + ` and x.id = any(array(select found.id
				from public.` + keys + `(array(select a.id from artifacts a where a.ref_key = ` + address + `)) found))`
}

func projectedEdges(table, fromKind, narrow string) string {
	return `select newest.from_kind, newest.from_id, newest.kind, newest.to_kind, newest.to_id, newest.at, newest.legacy_source_seq, null
			from (` + graphstore.CurrentTupleRead(blockRefTupleRelation, blockRefTupleRelation+`, t.at, t.legacy_source_seq, t.asserted`,
		`t.from_kind = '`+fromKind+`' and t.to_kind <> '`+graphstore.KindValue+`' and `+narrow) + `
			) newest
			where newest.asserted and ` + projectionCarries(table, fromKind, "newest") + `
				and exists (select 1 from graph_nodes live
					where live.kind = newest.from_kind and live.id = newest.from_id and live.state <> '` + graphstore.StateGone + `')`
}

func componentByAddress(table, alias, address string) string {
	return addressedComponent(table, alias, `id`, address)
}

func addressedComponent(table, alias, column, address string) string {
	return store.RowByKeys(table, alias, store.Key{Column: `project_key`, Value: `split_part(` + address + `, '/', 1)`},
		store.Key{Column: column, Value: `case when strpos(` + address + `, '/') > 0 then substr(` + address + `, strpos(` + address + `, '/') + 1) end`})
}
