package refs

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

type Member struct {
	Kind    string
	Address string
	RefKey  string
	Depth   int
	Via     model.ReferenceVia
}

type References struct {
	Members           []Member
	Links, LinkedFrom []model.ReferenceLink
}

var (
	documentBlockHeld = `left join lateral (` + movedTarget(`r.to_id`) + `
				where r.to_kind = 'block'
				offset 0
			) block_target on true`
	documentTarget   = `(r.to_kind in ('artifact', 'block') and (r.to_kind = 'artifact' or block_target.node_id is not null or block_target.ask_document is not null))`
	documentOfTarget = `case when r.to_kind = 'block' then coalesce(split_part(block_target.node_id, '#', 1), block_target.ask_document) else r.to_id end`
)

func movedTarget(toID string) string {
	return `
				select coalesce(probe.node_id, case when moved.kind = 'block' then moved.id end) as node_id,
				       case when moved.kind = 'ask' then moved.id end as ask_id,
				       case when moved.kind = 'ask' then (
				           select asked_in.ref_key from ` + store.RowByKey(`asks`, `moved_ask`, `id`, `moved.id::uuid`) + `
				           join artifacts asked_in on asked_in.id = moved_ask.block_artifact_id) end as ask_document
				from (select (select d.node_id from document_blocks d where d.node_id = ` + toID + ` limit 1) as node_id) probe
				left join lateral (
					select reach.kind, reach.id from moved_to_reach(` + toID + `) reach where probe.node_id is null offset 0
				) moved on true`
}

var itemBlockHeld = func() string {
	arms := make([]string, 0, len(itemKinds)+1)
	for _, item := range itemKinds {
		tables, _ := item.tables()
		arms = append(arms, `select '`+string(item)+`', b.`+tables.item+`::text from `+tables.blocks+` b
				where r.to_kind = '`+item.BlockKind()+`' and b.node_id = r.to_id and `+itemBlockCurrent)
	}
	arms = append(arms, `select 'comment', b.comment_id::text from `+store.RowByKey(`comment_blocks`, `b`, `node_id`, commentBlockSpelling(`r.to_id`))+`
				where r.to_kind = '`+ItemMessage.BlockKind()+`' and `+itemBlockCurrent)
	return `left join lateral (
				` + strings.Join(arms, `
				union all
				`) + `
				limit 1
			) item_block (kind, id) on true`
}()

var targetNode = `coalesce(item_block.kind, case r.to_kind when 'block' then 'artifact' when '` + string(ItemMessage) + `' then 'comment' else r.to_kind end),
				       coalesce(item_block.id, ` + documentOfTarget + `)`

func oneRowPerNode(leftOut, moved string) string {
	return `
		select f.node_kind, f.node_id, array_agg(distinct f.kind order by f.kind),
		       (min(array[f.via_kind, f.via_id]))[1], (min(array[f.via_kind, f.via_id]))[2], ` + moved + `, max(f.created_at)
		from far f
		where ` + leftOut + `
		group by f.node_kind, f.node_id`
}

const movedDocument = `case when f.node_kind = 'artifact' and bool_or(f.address) then block_moved_to(f.node_id) end`

var itemBlockTargets = KindsOf(ItemAsk.BlockKind(), ItemComment.BlockKind(), ItemMessage.BlockKind())

const closureSeen = "$2"

const closureLinkKinds = "$3"

const closureViewer = "$4"

type linkParameters struct{ issue, seen, kinds string }

var closureParameters = linkParameters{issue: "$1", seen: closureSeen, kinds: closureLinkKinds}

func linkCounts(at linkParameters, alias, address, declared string) string {
	shown := `when 'artifact' then ` + unhiddenKind(BlockNodeKind, address, at.seen)
	for _, item := range itemKinds {
		shown += `
					when '` + string(item) + `' then ` + unhiddenKind(item.BlockKind(), address, at.seen)
	}
	return textLink(alias, at.kinds) + `
				and (` + alias + `.kind = 'mentions' or ` + alias + `.from_kind <> 'artifact' or block_ref_listed(` + declared + `, ` + alias + `.to_id))
				and (` + alias + `.block_id = '' or case ` + alias + `.from_kind
					` + shown + ` end)`
}

const declaredTargets = `declared_targets (type, name, seq, targets) as materialized (
			select held.to_id, attribute.attributes->>'name', held.seq,
			       case when attribute.attributes ? 'targets'
			            then array(select jsonb_array_elements_text(attribute.attributes->'targets')) end
			from graph_tuples held
			join graph_nodes attribute on attribute.kind = held.from_kind and attribute.id = held.from_id and attribute.state <> 'gone'
			where held.kind = 'attribute_of' and held.to_kind = 'supertag' and held.from_kind = 'attribute' and held.asserted
			  and not exists (
				select 1 from graph_tuples later
				where later.from_kind = held.from_kind and later.from_id = held.from_id and later.kind = held.kind
				  and later.to_kind = held.to_kind and later.to_id = held.to_id and later.seq > held.seq
				offset 0
			  )
		)`

func declaredPointerTargets(alias, address string) string {
	return `(
				select declared.targets from ` + store.RowByKey(`document_blocks`, `source`, `node_id`, address) + `
				join declared_targets declared on declared.type = source.type and declared.name = ` + alias + `.kind
				order by declared.seq desc
				limit 1
			)`
}

func closureViewerParam() string { return closureViewer }

const askedNodes = `given (kind, id) as (select * from unnest($4::text[], $5::text[])),
		retiring (issue_key) as (
			select g.id from given g where g.kind = 'issue'
			union
			select a.issue_key from given g
			join artifacts a on a.ref_key = g.id
			join artifact_retirements r on r.artifact_id = a.id
			where g.kind = 'artifact' and a.issue_key is not null
		),
		asked (kind, id) as materialized (
			select g.kind, g.id from given g
			union select 'issue', i.issue_key from retiring i
			union select 'artifact', a.ref_key from retiring i
			join artifacts a on a.issue_key = i.issue_key
			join artifact_retirements r on r.artifact_id = a.id
		)`

func askedViewerParam() string { return "$6" }

const (
	linkTime   = `r.created_at`
	noLinkTime = `null::timestamptz`
)

const (
	everyKind = ``
	onPurpose = ` and r.kind <> 'mentions'`
)

var (
	linksOutQuery    = sync.OnceValue(func() string { return linksOut(noLinkTime, everyKind, false) })
	linksInQuery     = sync.OnceValue(func() string { return linksIn(nil, noLinkTime, everyKind, false) })
	heldLinksInQuery = sync.OnceValue(func() string { return linksIn(closureViewerParam, noLinkTime, everyKind, false) })

	timedLinksOutQuery    = sync.OnceValue(func() string { return linksOut(linkTime, everyKind, false) })
	timedLinksInQuery     = sync.OnceValue(func() string { return linksIn(nil, linkTime, everyKind, false) })
	heldTimedLinksInQuery = sync.OnceValue(func() string { return linksIn(closureViewerParam, linkTime, everyKind, false) })

	deliberateLinksOutQuery    = sync.OnceValue(func() string { return linksOut(noLinkTime, onPurpose, false) })
	deliberateLinksInQuery     = sync.OnceValue(func() string { return linksIn(nil, noLinkTime, onPurpose, false) })
	heldDeliberateLinksInQuery = sync.OnceValue(func() string { return linksIn(closureViewerParam, noLinkTime, onPurpose, false) })

	askedLinksOutQuery    = sync.OnceValue(func() string { return linksOut(linkTime, everyKind, true) })
	askedLinksInQuery     = sync.OnceValue(func() string { return linksIn(nil, linkTime, everyKind, true) })
	heldAskedLinksInQuery = sync.OnceValue(func() string { return linksIn(askedViewerParam, linkTime, everyKind, true) })
)

type closureStatements struct{ out, in, heldIn func() string }

var (
	closureLinks           = closureStatements{linksOutQuery, linksInQuery, heldLinksInQuery}
	timedClosureLinks      = closureStatements{timedLinksOutQuery, timedLinksInQuery, heldTimedLinksInQuery}
	deliberateClosureLinks = closureStatements{deliberateLinksOutQuery, deliberateLinksInQuery, heldDeliberateLinksInQuery}
)

func linksOut(created, kinds string, asked bool) string {
	ownItems := make([]string, 0, len(itemKinds))
	sources := []string{`select 'artifact', o.id, o.ref_key from own_documents o where o.visible`}
	for _, item := range itemKinds {
		tables, _ := item.tables()
		own := `own_` + tables.items
		ownItems = append(ownItems, own+` as (
			select x.id, `+unhiddenKind(string(item), `x.id::text`, closureSeen)+` as visible from `+tables.items+` x where x.issue_key = $1
		)`)
		sources = append(sources, `select '`+string(item)+`', o.id, '`+string(item)+`/' || o.id from `+own+` o where o.visible`)
	}
	const address = `s.address || '#' || r.block_id`
	askedCTE, askedNode := "", ""
	links := `select r.kind, r.to_kind, r.to_id, s.kind, s.id::text, r.created_at
			from sources s
			cross join lateral (
				select r.kind, ` + graphstore.FactKindSQL("r.to_kind", "r.to_id") + ` as to_kind, r.to_id, ` + created + ` as created_at from text_links r
				where r.from_kind = s.kind and r.from_id = s.id` + kinds + `
				and ` + linkCounts(closureParameters, "r", address, `block_pointer_targets(`+address+`, r.kind)`) + `
				offset 0
			) r`
	elsewhere := `(f.node_kind, f.node_id) not in (select x.kind, x.id from own x where x.id is not null)`
	if asked {
		askedCTE, links = askedNodes+`,
		`, askedLinksOut(created, kinds)
		askedNode = `
			  and (r.to_kind not in ` + blockNodeKinds + ` or (` + targetNode + `) in (select a.kind, a.id from asked a))`
		elsewhere = `true`
	}
	return `
		with ` + askedCTE + `own_documents as (
			select a.id, a.ref_key, ` + unhiddenKind("artifact", `a.ref_key`, closureSeen) + ` as visible
			from artifacts a where a.issue_key = $1
		),
		` + strings.Join(ownItems, `,
		`) + `,
		sources (kind, id, address) as (
			` + strings.Join(sources, `
			union all `) + `
		),
		own (kind, id) as (
			select 'issue', $1::text
			union all select 'artifact', o.ref_key from own_documents o
			union all select s.kind, s.id::text from sources s where s.kind <> 'artifact'
		),
		links (kind, to_kind, to_id, via_kind, via_id, created_at) as (
			` + links + `
		),
		far (node_kind, node_id, kind, via_kind, via_id, address, created_at) as (
			select ` + targetNode + `, r.kind, r.via_kind, r.via_id, r.to_kind = 'artifact', r.created_at
			from links r
			` + documentBlockHeld + `
			` + itemBlockHeld + `
			where (` + documentTarget + ` or r.to_kind not in ('artifact', 'block'))
			  and (r.to_kind not in ` + itemBlockKinds + ` or item_block.id is not null)
			  and (r.to_kind <> 'block' or ` + unhiddenKind(BlockNodeKind, `block_target.node_id`, closureSeen) +
		` and ` + unhiddenKind(string(ItemAsk), `block_target.ask_id`, closureSeen) + `)
			  and (r.to_kind not in ` + itemBlockKinds + ` or ` + VisibleEnd(itemBlockTargets, `r.to_kind`, `r.to_id`, true, closureSeen) + `)` + askedNode + `
		)` + oneRowPerNode(elsewhere, movedDocument)
}

const hashedOnce = ` is true`

func askedLinksOut(created, kinds string) string {
	parts := []string{`select 'block', ` + nodeIDRange(`a.id`) + ` from asked a where a.kind = 'artifact'`}
	ownTexts := []string{`select 'artifact', o.id from own_documents o where o.visible`}
	seenText := `case r.from_kind`
	for _, item := range itemKinds {
		tables, _ := item.tables()
		parts = append(parts, `select '`+graphstore.StoredLinkKind(item.BlockKind())+`', `+nodeIDRange(`'`+string(item)+`/' || a.id`)+` from asked a where a.kind = '`+string(item)+`'`)
		ownTexts = append(ownTexts, `select '`+string(item)+`', x.id from `+tables.items+` x where x.issue_key = $1`)
		seenText += ` when '` + string(item) + `' then ` + unhiddenKind(string(item), `r.from_id::text`, closureSeen)
	}
	parts = append(parts, `select '`+ItemMessage.BlockKind()+`', `+nodeIDRange(`'`+string(ItemMessage)+`/' || a.id`)+` from asked a where a.kind = '`+string(ItemComment)+`'`)
	columns := `select r.from_kind, r.from_id, r.block_id, r.kind, ` + graphstore.FactKindSQL("r.to_kind", "r.to_id") + ` as to_kind, r.to_id, ` + created + ` as created_at from text_links r`
	return `select r.kind, r.to_kind, r.to_id, r.from_kind, r.from_id::text, r.created_at
			from (
				select r.*, case r.from_kind when 'artifact' then (select o.ref_key from own_documents o where o.id = r.from_id)
					else r.from_kind || '/' || r.from_id end || '#' || r.block_id as address
				from (
					select r.* from (
						select ` + graphstore.StoredLinkKindSQL("a.kind") + ` as kind, a.id from asked a
						union all select '` + string(ItemMessage) + `', a.id from asked a where a.kind = '` + string(ItemComment) + `'
					) a
					cross join lateral (` + columns + `
						where r.to_kind = a.kind and r.to_id collate "C" = a.id` + kinds + `
						offset 0
					) r
					union all
					select r.* from (
						` + strings.Join(parts, `
						union all `) + `
						offset 0
					) part (kind, low, high)
					cross join lateral (` + columns + `
						where r.to_kind in ` + blockNodeKinds + ` and r.to_kind = part.kind
						  and r.to_id collate "C" >= part.low and r.to_id collate "C" < part.high` + kinds + `
						offset 0
					) r
				) r
				where ((r.from_kind, r.from_id) in (
					` + strings.Join(ownTexts, `
					union all `) + `
				))` + hashedOnce + `
				offset 0
			) r
			where ` + linkCounts(closureParameters, "r", `r.address`, `block_pointer_targets(r.address, r.kind)`) + ` and ` + seenText + ` else true end`
}

const citingBlock = `holder.ref_key || '#' || r.block_id`

func linksInto(at linkParameters, created, kinds string, asked bool) string {
	ownItems := make([]string, 0, len(itemKinds))
	targets := []string{
		`select 'issue', ` + at.issue + `::text where ` + unhiddenKind("issue", at.issue+`::text`, at.seen),
		`select 'artifact', o.ref_key from own_documents o where o.visible`,
	}
	ranges := []string{`select 'block', ` + nodeIDRange(`o.ref_key`) + `, 'artifact', o.ref_key from own_documents o where o.visible`}
	seenTarget := `case r.to_kind`
	for _, item := range itemKinds {
		tables, _ := item.tables()
		own := `own_` + tables.items
		seen := unhiddenKind(string(item), `x.id::text`, at.seen)
		if asked {
			seen = `true`
			seenTarget += ` when '` + string(item) + `' then ` + unhiddenKind(string(item), `r.to_id`, at.seen)
		}
		ownItems = append(ownItems, own+` as (
			select x.id from `+tables.items+` x where x.issue_key = `+at.issue+` and `+seen+`
		)`)
		targets = append(targets, `select '`+string(item)+`', o.id::text from `+own+` o`)
		ranges = append(ranges, `select '`+graphstore.StoredLinkKind(item.BlockKind())+`', `+nodeIDRange(`'`+string(item)+`/' || o.id::text`)+`, '`+string(item)+`', o.id::text from `+own+` o`)
	}
	ranges = append(ranges, `select '`+ItemMessage.BlockKind()+`', `+nodeIDRange(`'`+string(ItemMessage)+`/' || o.id::text`)+`, '`+string(ItemComment)+`', o.id::text from own_comments o`)
	linked := `
				select r.from_kind, r.from_id, r.kind, ` + graphstore.FactKindSQL("r.to_kind", "r.to_id") + ` as to_kind, r.to_id, ` + created + ` as created_at
				from text_links r
				left join artifacts holder on r.from_kind = 'artifact' and r.block_id <> '' and holder.id = r.from_id
				where ` + linkCounts(at, "r", `case r.from_kind when 'artifact' then holder.ref_key else r.from_kind || '/' || r.from_id end || '#' || r.block_id`,
		declaredPointerTargets("r", citingBlock)) + kinds
	links := `
			select r.from_kind, r.from_id, r.kind, case r.to_kind when '` + string(ItemMessage) + `' then '` + string(ItemComment) + `' else r.to_kind end, r.to_id, r.created_at
			from keys k
			cross join lateral (` + linked + ` and r.to_kind = k.kind and r.to_id collate "C" = any(k.ids)
				offset 0
			) r
			union all
			select r.from_kind, r.from_id, r.kind, r.via_kind, r.via_id, r.created_at
			from (
				select r.*, g.via_kind, g.via_id
				from ranges g
				cross join lateral (` + linked + ` and r.to_kind in ` + blockNodeKinds + ` and r.to_kind = g.kind
					and r.to_id collate "C" >= g.low and r.to_id collate "C" < g.high
					offset 0
				) r
				offset 0
			) r
			where ` + ownBlock(at, `r.to_kind`, `r.to_id`)
	askedCTE := ""
	if asked {
		seenTarget += ` when '` + string(ItemMessage) + `' then ` + unhiddenKind(string(ItemComment), `r.to_id`, at.seen)
		askedCTE = askedNodes + `,
		`
		links = `
			select r.from_kind, r.from_id, r.kind,
				case when r.to_kind = 'block' then 'artifact' when r.to_kind in ('` + string(ItemMessage) + `', '` + ItemMessage.BlockKind() + `') then '` + string(ItemComment) + `'
				     else regexp_replace(r.to_kind, '_block$', '') end,
				case when r.to_kind = 'block' then split_part(r.to_id, '#', 1)
				     when r.to_kind in ` + itemBlockKinds + ` then split_part(split_part(r.to_id, '#', 1), '/', 2) else r.to_id end,
				r.created_at
			from (
				select r.*
				from (
					select 'artifact', a.id from asked k join artifacts a on a.ref_key = k.id where k.kind = 'artifact'
					union all select k.kind, case when pg_input_is_valid(k.id, 'uuid') then k.id::uuid end from asked k where k.kind in ` + itemNodeKinds + `
					offset 0
				) source (kind, id)
				cross join lateral (
					select r.from_kind, r.from_id, r.block_id, r.kind, r.to_kind, r.to_id from text_links r
					where r.from_kind = source.kind and r.from_id = source.id
					  and ((r.to_kind, case when r.to_kind in ` + blockNodeKinds + ` then split_part(r.to_id, '#', 1) || '#' else r.to_id end)
						in (select t.kind, t.id from targets t union all select '` + string(ItemMessage) + `', o.id::text from own_comments o
							union all select g.kind, g.low from ranges g))` + hashedOnce + `
					offset 0
				) held
				cross join lateral (` + linked + ` and r.from_kind = held.from_kind and r.from_id = held.from_id
					and r.block_id = held.block_id and r.kind = held.kind and r.to_kind = held.to_kind and r.to_id = held.to_id
					offset 0
				) r
				offset 0
			) r
			where case when r.to_kind in ` + blockNodeKinds + ` then ` + ownBlock(at, `r.to_kind`, `r.to_id`) + ` else ` + seenTarget + ` else true end end`
	}
	return `
		with ` + askedCTE + `own_documents as (
			select a.id, a.ref_key, ` + unhiddenKind("artifact", `a.ref_key`, at.seen) + ` as visible
			from artifacts a where a.issue_key = ` + at.issue + `
		),
		` + strings.Join(ownItems, `,
		`) + `,
		targets (kind, id) as (
			` + strings.Join(targets, `
			union all
			`) + `
		),
		keys (kind, ids) as (
			select t.kind, array_agg(t.id order by t.id) from targets t group by t.kind
			union all
			select '` + string(ItemMessage) + `', array_agg(o.id::text order by o.id::text) from own_comments o
		),
		` + declaredTargets + `,
		ranges (kind, low, high, via_kind, via_id) as (
			` + strings.Join(ranges, `
			union all
			`) + `
		),
		links (from_kind, from_id, kind, via_kind, via_id, created_at) as (` + links + `
		)`
}

// ReferencingItems is the opening of a statement, its common tables down to
// referencing_items (kind, id, referenced_at): each item outside the issue that links to it, to its
// content or to a block of that, once, with the time of its newest link. issue, seen and kinds are
// the placeholders of the issue's key, of VisibilityArg and of pmdoc.LinkKinds. The links are the ones
// that Closure reads, without those to a node that the reader may not see. The caller tests what the
// reader may see of the items themselves.
func ReferencingItems(issue, seen, kinds string) string {
	return linksInto(linkParameters{issue: issue, seen: seen, kinds: kinds}, linkTime, everyKind, false) + `,
		referencing_items (kind, id, referenced_at) as (
			select l.from_kind, l.from_id::text, max(l.created_at)
			from links l
			where (l.from_kind, l.from_id::text) not in (
				select 'artifact', o.id::text from own_documents o
				union all
				select t.kind, t.id from targets t where t.kind <> 'artifact'
			)
			group by l.from_kind, l.from_id
		)`
}

func linksIn(viewer func() string, created, kinds string, asked bool) string {
	readable := ""
	if viewer != nil {
		readable = ` and (r.node_kind = 'artifact' or ` + sourceReadable("r.node_kind", "r.node_id", true, viewer) + `)`
	}
	return linksInto(closureParameters, created, kinds, asked) + `,
		far (node_kind, node_id, kind, via_kind, via_id, created_at) as (
			select r.node_kind, r.node_id, r.kind, r.via[1], r.via[2], r.created_at
			from (
				select l.from_kind, case when l.from_kind = 'artifact' then src.ref_key else l.from_id::text end, l.kind, l.via, l.created_at
				from (
					select l.from_kind, l.from_id, l.kind, min(array[l.via_kind, l.via_id]), max(l.created_at)
					from links l
					group by l.from_kind, l.from_id, l.kind
				) l (from_kind, from_id, kind, via, created_at)
				left join lateral (
					select a.ref_key from artifacts a where l.from_kind = 'artifact' and a.id = l.from_id` + documentAccess("a", viewer) + ` limit 1
				) src on true
				offset 0
			) r (node_kind, node_id, kind, via, created_at)
			where r.node_id is not null` + readable + `
		)` + oneRowPerNode(`(f.node_kind, f.node_id) not in (select own_node.kind, own_node.id from targets own_node where own_node.id is not null)
		  and (f.node_kind not in `+blockNodeKinds+` or not `+ownBlock(closureParameters, `f.node_kind`, `f.node_id`)+`)`, `null::text`)
}

func ownBlock(at linkParameters, kindExpr, idExpr string) string {
	arms := []string{`when '` + BlockNodeKind + `' then exists (
				select 1 from document_blocks d
				cross join lateral (select a.ref_key, a.issue_key from artifacts a where a.id = d.artifact_id offset 0) a
				where d.node_id = ` + idExpr + ` and a.issue_key = ` + at.issue + ` and ` + unhiddenKind("artifact", `a.ref_key`, at.seen) + `
				offset 0
			) and ` + unhiddenKind(BlockNodeKind, idExpr, at.seen)}
	arm := func(kind string, item ItemKind, node string) {
		tables, _ := item.tables()
		block := tables.blocks + ` b`
		if kind == ItemMessage.BlockKind() {
			block = store.RowByKey(tables.blocks, `b`, `node_id`, node)
		}
		arms = append(arms, `when '`+kind+`' then exists (
				select 1 from `+block+`
				cross join lateral (select x.id, x.issue_key from `+tables.items+` x where x.id = b.`+tables.item+` offset 0) x
				where b.node_id = `+node+` and `+itemBlockCurrent+` and x.issue_key = `+at.issue+` and `+unhiddenKind(string(item), `x.id::text`, at.seen)+`
				offset 0
			) and `+unhiddenKind(item.BlockKind(), node, at.seen))
	}
	for _, item := range itemKinds {
		arm(item.BlockKind(), item, idExpr)
	}
	arm(ItemMessage.BlockKind(), ItemComment, commentBlockSpelling(idExpr))
	return `case ` + kindExpr + `
			` + strings.Join(arms, `
			`) + `
			else false end`
}

func nodeIDRange(prefix string) string {
	low, high := nodeIDBounds(prefix)
	return low + `, ` + high
}

func nodeIDBounds(prefix string) (low, high string) {
	return prefix + ` || '#'`, prefix + ` || '$'`
}

const ClosureTag = "/* refs.Closure */\n"

type taggedQueryer struct{ store.Queryer }

func (q taggedQueryer) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	return q.Queryer.Query(ctx, ClosureTag+sql, args...)
}

func (q taggedQueryer) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	return q.Queryer.QueryRow(ctx, ClosureTag+sql, args...)
}

type linkRow struct {
	kind, id string
	kinds    []string
	via      model.ReferenceVia
	movedTo  *string
	newest   time.Time
}

func Closure(ctx context.Context, q store.Queryer, who model.Actor, issueKey string, origins text.Origins) (References, error) {
	tagged := taggedQueryer{q}
	out, in, err := readClosureLinks(ctx, tagged, who, issueKey, closureLinks)
	if err != nil {
		return References{}, err
	}
	lookups := make([]edgeRow, 0, len(out)+len(in))
	for _, rows := range [...][]linkRow{out, in} {
		for _, row := range rows {
			lookups = append(lookups, edgeRow{otherKind: row.kind, otherID: row.id})
			if row.movedTo != nil {
				lookups = append(lookups, edgeRow{otherKind: graphstore.KindLens, otherID: *row.movedTo})
			}
		}
	}
	nodes, err := resolveNodes(ctx, tagged, who, true, allScopes, lookups)
	if err != nil {
		return References{}, err
	}
	members := []Member{}
	for _, row := range out {
		node, found := nodes[[2]string{row.kind, row.id}]
		if !found {
			continue
		}
		if row.movedTo != nil {
			if lens, seen := nodes[[2]string{graphstore.KindLens, *row.movedTo}]; seen {
				members = append(members, Member{Kind: graphstore.KindLens, Address: lens.Ref, RefKey: row.id, Depth: 1, Via: row.via})
				continue
			}
		}
		if node.Kind == graphstore.KindArtifact {
			members = append(members, Member{Kind: graphstore.KindArtifact, Address: node.Ref, RefKey: node.refKey, Depth: 1, Via: row.via})
		}
	}
	slices.SortFunc(members, func(left, right Member) int { return strings.Compare(left.RefKey, right.RefKey) })
	nodeOf := func(lookup [2]string) (nodeIdentity, bool) {
		node, found := nodes[lookup]
		return nodeIdentity{kind: node.Kind, id: node.ID, project: node.Project, direct: node.direct}, found
	}
	return References{
		Members:    members,
		Links:      related(mergeLinks(out, nodeOf), nodes, origins),
		LinkedFrom: related(mergeLinks(in, citing(nodeOf)), nodes, origins),
	}, nil
}

func readClosureLinks(ctx context.Context, q store.Queryer, who model.Actor, issueKey string, links closureStatements) (out, in []linkRow, err error) {
	argument, err := readerAccess(who)
	if err != nil {
		return nil, nil, err
	}
	args := closureArgs(issueKey, who)
	if out, err = readLinkRows(ctx, q, links.out(), args); err != nil {
		return nil, nil, fmt.Errorf("read the links out of %s's own content: %w", issueKey, err)
	}
	inQuery := links.in
	if argument != nil {
		args, inQuery = append(args, argument), links.heldIn
	}
	if in, err = readLinkRows(ctx, q, inQuery(), args); err != nil {
		return nil, nil, fmt.Errorf("read the links into %s and its own content: %w", issueKey, err)
	}
	return out, in, nil
}

func closureArgs(issueKey string, who model.Actor) []any {
	return []any{issueKey, VisibilityArg(who), pmdoc.LinkKinds()}
}

func readLinkRows(ctx context.Context, q store.Queryer, statement string, args []any) ([]linkRow, error) {
	rows, err := q.Query(ctx, statement, args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (linkRow, error) {
		var link linkRow
		var newest pgtype.Timestamptz
		err := row.Scan(&link.kind, &link.id, &link.kinds, &link.via.Kind, &link.via.ID, &link.movedTo, &newest)
		link.newest = newest.Time
		return link, err
	})
}

func related(links []mergedLink, nodes map[[2]string]resolvedNode, origins text.Origins) []model.ReferenceLink {
	list := make([]model.ReferenceLink, len(links))
	for index, link := range links {
		list[index] = link.named(nodes[link.lookup], origins)
	}
	return list
}

type nodeIdentity struct {
	kind, id, project string
	direct            bool
}

type mergedLink struct {
	node   nodeIdentity
	lookup [2]string
	kinds  []string
	via    model.ReferenceVia
	newest time.Time
}

func (link mergedLink) named(node resolvedNode, origins text.Origins) model.ReferenceLink {
	return model.ReferenceLink{Node: node.GraphNode, Name: node.name(origins), Kinds: link.kinds, Via: link.via}
}

func citing(nodeOf func(lookup [2]string) (nodeIdentity, bool)) func(lookup [2]string) (nodeIdentity, bool) {
	return func(lookup [2]string) (nodeIdentity, bool) {
		node, found := nodeOf(lookup)
		return node, found && !node.direct
	}
}

func mergeLinks(rows []linkRow, nodeOf func(lookup [2]string) (nodeIdentity, bool)) []mergedLink {
	list := make([]mergedLink, 0, len(rows))
	listed := make(map[[2]string]int, len(rows))
	for _, row := range rows {
		lookup := [2]string{row.kind, row.id}
		node, found := nodeOf(lookup)
		if !found {
			continue
		}
		key := [2]string{node.kind, node.id}
		at, seen := listed[key]
		if !seen {
			listed[key] = len(list)
			list = append(list, mergedLink{node: node, lookup: lookup, kinds: row.kinds, via: row.via, newest: row.newest})
			continue
		}
		link := &list[at]
		kinds := slices.Concat(link.kinds, row.kinds)
		slices.Sort(kinds)
		link.kinds = slices.Compact(kinds)
		if cmp.Or(strings.Compare(row.via.Kind, link.via.Kind), strings.Compare(row.via.ID, link.via.ID)) < 0 {
			link.via = row.via
		}
		if row.newest.After(link.newest) {
			link.newest = row.newest
		}
	}
	slices.SortFunc(list, func(left, right mergedLink) int {
		return cmp.Or(strings.Compare(left.node.kind, right.node.kind), strings.Compare(left.node.id, right.node.id))
	})
	return list
}
