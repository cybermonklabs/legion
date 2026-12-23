package refs

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// Member is one member of an issue's references read: a document of its Links, one its own
// content links to, or the lens a linked document's address moved to, with that row's via. The
// read reads one hop, so Depth is always 1; the answer's members field keeps it for the clients
// that print it.
type Member struct {
	Kind    string
	Address string
	RefKey  string
	Depth   int
	Via     model.ReferenceVia
}

// References is an issue's references read: Links, every node the issue's own content links to;
// LinkedFrom, every node that links to the issue or to its own content; and Members, the
// documents of Links, each as the lens its address moved to where it moved to one (Closure). When
// Closure answers no error, Links and LinkedFrom are never nil, so the answer writes [] for a list
// with no row.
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
				           select asked_in.ref_key from asks moved_ask
				           join artifacts asked_in on asked_in.id = moved_ask.block_artifact_id
				           where moved_ask.id = moved.id::uuid) end as ask_document
				from (select (select d.node_id from document_blocks d where d.node_id = ` + toID + ` limit 1) as node_id) probe
				left join lateral (
					select reach.kind, reach.id from moved_to_reach(` + toID + `) reach where probe.node_id is null offset 0
				) moved on true`
}

var itemBlockHeld = func() string {
	arms := make([]string, len(itemKinds))
	for index, item := range itemKinds {
		tables, _ := item.tables()
		arms[index] = `select '` + string(item) + `', b.` + tables.item + `::text from ` + tables.blocks + ` b
				where r.to_kind = '` + item.BlockKind() + `' and b.node_id = r.to_id and ` + itemBlockCurrent
	}
	return `left join lateral (
				` + strings.Join(arms, `
				union all
				`) + `
				limit 1
			) item_block (kind, id) on true`
}()

var targetNode = `coalesce(item_block.kind, case when r.to_kind = 'block' then 'artifact' else r.to_kind end),
				       coalesce(item_block.id, ` + documentOfTarget + `)`

func oneRowPerNode(leftOut, moved string) string {
	return `
		select f.node_kind, f.node_id, array_agg(distinct f.kind order by f.kind),
		       (min(array[f.via_kind, f.via_id]))[1], (min(array[f.via_kind, f.via_id]))[2], ` + moved + `
		from far f
		where ` + leftOut + `
		group by f.node_kind, f.node_id`
}

const movedDocument = `case when f.node_kind = 'artifact' and bool_or(f.address) then block_moved_to(f.node_id) end`

var itemBlockTargets = KindsOf(ItemAsk.BlockKind(), ItemComment.BlockKind(), ItemMessage.BlockKind())

const closureSeen = "$2"

const closureLinkKinds = "$3"

func blockRefLinked(alias string) string {
	return `(` + alias + `.kind = 'mentions' or ` + alias + `.kind = any(` + closureLinkKinds + `::text[])) and ` +
		blockRefListed(alias, alias+`.to_id`)
}

var linksOutQuery = sync.OnceValue(func() string {
	ownItems := make([]string, 0, len(itemKinds))
	sources := []string{`select 'artifact', o.id::text from own_documents o where o.visible`}
	blockLinks := []string{`select 'artifact', o.id::text, r.kind, r.to_kind, r.to_id, r.counts
			from own_documents o
			cross join lateral (
				select r.kind, r.to_kind, r.to_id,
				       ` + blockRefLinked("r") + ` and ` + unhiddenKind(BlockNodeKind, `r.from_node`, closureSeen) + ` as counts
				from block_refs r
				where r.artifact_id = o.id
				offset 0
			) r
			where o.visible`}
	for _, item := range itemKinds {
		tables, _ := item.tables()
		own := `own_` + tables.items
		ownItems = append(ownItems, own+` as (
			select x.id, `+unhiddenKind(string(item), `x.id::text`, closureSeen)+` as visible from `+tables.items+` x where x.issue_key = $1
		)`)
		sources = append(sources, `select '`+string(item)+`', o.id::text from `+own+` o where o.visible`)
		if item.refsHoldBlockLinks() {
			continue
		}
		blockLinks = append(blockLinks, `select '`+string(item)+`', o.id::text, r.kind, r.to_kind, r.to_id, r.counts
			from `+own+` o
			cross join lateral (
				select r.kind, r.to_kind, r.to_id,
				       `+itemBlockCurrent+` and `+unhiddenKind(item.BlockKind(), `r.from_node`, closureSeen)+` as counts
				from `+tables.refs+` r left join `+tables.blocks+` b on b.`+tables.item+` = r.`+tables.item+` and b.block_id = r.block_id
				where r.`+tables.item+` = o.id
				offset 0
			) r
			where o.visible`)
	}
	return `
		with own_documents as (
			select a.id, a.ref_key, ` + unhiddenKind("artifact", `a.ref_key`, closureSeen) + ` as visible
			from artifacts a where a.issue_key = $1
		),
		` + strings.Join(ownItems, `,
		`) + `,
		sources (kind, id) as (
			` + strings.Join(sources, `
			union all `) + `
		),
		own (kind, id) as (
			select 'issue', $1::text
			union all select 'artifact', o.ref_key from own_documents o
			union all select s.kind, s.id from sources s where s.kind <> 'artifact'
		),
		block_links (from_kind, from_id, kind, to_kind, to_id, counts) as (
			` + strings.Join(blockLinks, `
			union all
			`) + `
		),
		links (kind, to_kind, to_id, via_kind, via_id) as (
			select r.kind, r.to_kind, r.to_id, s.kind, s.id
			from sources s
			cross join lateral (
				select r.kind, r.to_kind, r.to_id from refs r
				where r.from_kind = s.kind and r.from_id = s.id
				offset 0
			) r
			where not exists (
				select 1 from block_links h
				where r.kind = 'mentions' and h.from_kind = s.kind and h.from_id = s.id
				  and h.to_kind = r.to_kind and h.to_id = r.to_id
			)
			union all
			select b.kind, b.to_kind, b.to_id, b.from_kind, b.from_id from block_links b where b.counts
		),
		far (node_kind, node_id, kind, via_kind, via_id, address) as (
			select ` + targetNode + `, r.kind, r.via_kind, r.via_id, r.to_kind = 'artifact'
			from links r
			` + documentBlockHeld + `
			` + itemBlockHeld + `
			where (` + documentTarget + ` or r.to_kind not in ('artifact', 'block'))
			  and (r.to_kind not in ` + itemBlockKinds + ` or item_block.id is not null)
			  and (r.to_kind <> 'block' or ` + unhiddenKind(BlockNodeKind, `block_target.node_id`, closureSeen) +
		` and ` + unhiddenKind(string(ItemAsk), `block_target.ask_id`, closureSeen) + `)
			  and (r.to_kind not in ` + itemBlockKinds + ` or ` + VisibleEnd(itemBlockTargets, `r.to_kind`, `r.to_id`, true, closureSeen) + `)
		)` + oneRowPerNode(`not exists (select 1 from own x where x.kind = f.node_kind and x.id = f.node_id)`, movedDocument)
})

var linksInQuery = sync.OnceValue(func() string {
	ownItems := make([]string, 0, len(itemKinds))
	targets := []string{
		`select 'issue', $1::text where ` + unhiddenKind("issue", `$1::text`, closureSeen),
		`select 'artifact', o.ref_key from own_documents o where o.visible`,
		`select 'block', d.node_id from own_documents o join document_blocks d on d.artifact_id = o.id
			where o.visible and ` + unhiddenKind(BlockNodeKind, `d.node_id`, closureSeen),
	}
	ranges := []string{`select 'block', ` + nodeIDRange(`o.ref_key`) + `, 'artifact', o.ref_key from own_documents o where o.visible`}
	byKeys := func(columns, from, names string) string {
		return `select r.*, r.to_kind, r.to_id
			from keys k
			cross join lateral (
				select ` + columns + `
				from ` + from + `
				where r.to_kind = k.kind and r.to_id = any(k.ids)
				offset 0
			) r (` + names + `)`
	}
	byRange := func(columns, from, names string) string {
		return `select r.*, g.via_kind, g.via_id
			from ranges g
			cross join lateral (
				select ` + columns + `
				from ` + from + `
				where r.to_kind in ` + blockNodeKinds + ` and r.to_kind = g.kind
				  and r.to_id collate "C" >= g.low and r.to_id collate "C" < g.high
				offset 0
			) r (` + names + `)
			where exists (select 1 from targets t where t.kind = r.to_kind and t.id = r.to_id)`
	}
	const refsNames, blockNames = `from_kind, from_id, kind, to_kind, to_id`, `from_kind, from_id, kind, to_kind, to_id, counts`
	refsColumns := `r.from_kind, r.from_id, r.kind, r.to_kind, r.to_id`
	documentColumns := `'artifact', r.artifact_id::text, r.kind, r.to_kind, r.to_id,
					` + blockRefLinked("r") + ` and ` + unhiddenKind(BlockNodeKind, `r.from_node`, closureSeen)
	blockLinks := []string{
		byKeys(documentColumns, `block_refs r`, blockNames),
		byRange(documentColumns, `block_refs r`, blockNames),
	}
	for _, item := range itemKinds {
		tables, _ := item.tables()
		own := `own_` + tables.items
		ownItems = append(ownItems, own+` as (
			select x.id from `+tables.items+` x where x.issue_key = $1 and `+unhiddenKind(string(item), `x.id::text`, closureSeen)+`
		)`)
		targets = append(targets,
			`select '`+string(item)+`', o.id::text from `+own+` o`,
			`select '`+item.BlockKind()+`', b.node_id
			from `+own+` o
			cross join lateral (
				select b.node_id from `+tables.blocks+` b
				where b.`+tables.item+` = o.id and `+itemBlockCurrent+`
				offset 0
			) b
			where `+unhiddenKind(item.BlockKind(), `b.node_id`, closureSeen))
		ranges = append(ranges, `select '`+item.BlockKind()+`', `+nodeIDRange(`'`+string(item)+`/' || o.id::text`)+`, '`+string(item)+`', o.id::text from `+own+` o`)
		columns := `'` + string(item) + `', r.` + tables.item + `::text, r.kind, r.to_kind, r.to_id,
					` + itemBlockCurrent + ` and ` + unhiddenKind(item.BlockKind(), `r.from_node`, closureSeen)
		from := tables.refs + ` r left join ` + tables.blocks + ` b on b.` + tables.item + ` = r.` + tables.item + ` and b.block_id = r.block_id`
		blockLinks = append(blockLinks, byKeys(columns, from, blockNames), byRange(columns, from, blockNames))
	}
	return `
		with own_documents as (
			select a.id, a.ref_key, ` + unhiddenKind("artifact", `a.ref_key`, closureSeen) + ` as visible
			from artifacts a where a.issue_key = $1
		),
		` + strings.Join(ownItems, `,
		`) + `,
		targets (kind, id) as (
			` + strings.Join(targets, `
			union all
			`) + `
		),
		keys (kind, ids) as (
			select t.kind, array_agg(t.id) from targets t where t.kind not in ` + blockNodeKinds + ` group by t.kind
		),
		ranges (kind, low, high, via_kind, via_id) as (
			` + strings.Join(ranges, `
			union all
			`) + `
		),
		block_links (from_kind, from_id, kind, to_kind, to_id, counts, via_kind, via_id) as (
			` + strings.Join(blockLinks, `
			union all
			`) + `
		),
		links (from_kind, from_id, kind, via_kind, via_id) as (
			select r.from_kind, r.from_id, r.kind, r.via_kind, r.via_id
			from (
				` + byKeys(refsColumns, `refs r`, refsNames) + `
				union all
				` + byRange(refsColumns, `refs r`, refsNames) + `
			) r (from_kind, from_id, kind, to_kind, to_id, via_kind, via_id)
			where not exists (
				select 1 from block_links h
				where r.kind = 'mentions' and h.from_kind = r.from_kind and h.from_id = r.from_id
				  and h.to_kind = r.to_kind and h.to_id = r.to_id
			)
			union all
			select b.from_kind, b.from_id, b.kind, b.via_kind, b.via_id from block_links b where b.counts
		),
		far (node_kind, node_id, kind, via_kind, via_id) as (
			select r.node_kind, r.node_id, r.kind, r.via[1], r.via[2]
			from (
				select l.from_kind, case when l.from_kind = 'artifact' then src.ref_key else l.from_id end, l.kind, l.via
				from (
					select l.from_kind, l.from_id, l.kind, min(array[l.via_kind, l.via_id])
					from links l
					group by l.from_kind, l.from_id, l.kind
				) l (from_kind, from_id, kind, via)
				left join lateral (
					select a.ref_key from artifacts a where l.from_kind = 'artifact' and a.id::text = l.from_id limit 1
				) src on true
			) r (node_kind, node_id, kind, via)
			where r.node_id is not null
		)` + oneRowPerNode(`not exists (select 1 from targets x where x.kind not in `+blockNodeKinds+` and x.kind = f.node_kind and x.id = f.node_id)
		  and (f.node_kind not in `+blockNodeKinds+` or not exists (select 1 from targets b where b.kind = f.node_kind and b.id = f.node_id))`, `null::text`)
})

func nodeIDRange(prefix string) string {
	return prefix + ` || '#', ` + prefix + ` || '$'`
}

// ClosureTag starts every statement Closure sends, so that the query text pg_stat_activity shows
// for any statement of the read, the loaders' included, names it. A caller that sends statements
// of its own inside the read, as the route's budget sends its statement_timeout before each one
// (api's setStatementBudget), starts them with it too.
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
}

// Closure reads the references of the issue whose key is issueKey, one hop in each direction:
// Links, every node the issue's own content links to (linksOutQuery), and LinkedFrom, every node
// that links to the issue or to its own content (linksInQuery). It sends the out statement, then
// the in statement, then names the nodes of both through resolveNodes, the resolver the graph
// read names its nodes with, at most one statement for each kind of node. A row whose node
// resolveNodes does not name, a node gone since or of a kind this build does not know, is left
// out, as Edges leaves such an edge out. Each list is in the order of the node's kind, then its
// id. Members are the documents of Links, each at depth 1 with its row's via, by ref_key: a
// link to a block reaches the block's document while a current version of the document holds
// that block, and a link to a block that moved reaches the document of the block its moved_to
// tuples reach (graphstore.MovedTo), or, where a move ends at an ask, the document the ask's row
// names, the document it was decided in. A retired document's address names its issue while the
// document is not deleted (loadArtifactNodes), which each list holds in its place, once however
// many of its rows name it (related), so it is no member. Each member is of kind artifact at the
// document's own address, but for a link to a document's own address that moved to a lens - the
// pre-mortem conversion retires a document into one and moves its address there
// (api.ConvertPremortem): that member is the lens, of kind lens at the lens's address, with the
// document's ref_key, where who may see both the document and the lens, which resolveNodes reads
// with the rest. A document whose lens who may not see stays the document, as it reads to a
// reader who sees no move, so the read says nothing of that lens. Every statement it sends,
// through q, starts with ClosureTag. A link is a mention, or a typed block's pointer of a kind the
// installed schema declares while the graph read lists it (blockRefLinked): a decision's
// decided_by and from_ask, which block_refs holds beside them, are neither and are no link.
// origins are the server's, whose dashboard URLs are references, which a node's name is cut
// around (resolvedNode.name).
//
// It answers for who: a link whose source, or the block it is read at, who may not see is no
// link of the read, and a node who may not see is neither listed nor named as a via, so a node
// reserved for another author never shows in either list or among the members (VisibleKind,
// VisibleEnd, resolveNodes). Both statements bind unhiddenKind for every single-kind visibility
// test: the issue's own content, link target blocks and their asks, and source blocks from other
// issues. It reads the store's rows of the nodes a predicate may refuse.
func Closure(ctx context.Context, q store.Queryer, who model.Actor, issueKey string, origins text.Origins) (References, error) {
	tagged := taggedQueryer{q}
	args := closureArgs(issueKey, who)
	out, err := readLinkRows(ctx, tagged, linksOutQuery(), args)
	if err != nil {
		return References{}, fmt.Errorf("read the links out of %s's own content: %w", issueKey, err)
	}
	in, err := readLinkRows(ctx, tagged, linksInQuery(), args)
	if err != nil {
		return References{}, fmt.Errorf("read the links into %s and its own content: %w", issueKey, err)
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
	nodes, err := resolveNodes(ctx, tagged, who, true, lookups)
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
	return References{
		Members:    members,
		Links:      related(out, nodes, origins),
		LinkedFrom: related(in, nodes, origins),
	}, nil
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
		err := row.Scan(&link.kind, &link.id, &link.kinds, &link.via.Kind, &link.via.ID, &link.movedTo)
		return link, err
	})
}

func related(rows []linkRow, nodes map[[2]string]resolvedNode, origins text.Origins) []model.ReferenceLink {
	list := make([]model.ReferenceLink, 0, len(rows))
	listed := make(map[[2]string]int, len(rows))
	for _, row := range rows {
		node, found := nodes[[2]string{row.kind, row.id}]
		if !found {
			continue
		}
		key := [2]string{node.Kind, node.ID}
		if at, seen := listed[key]; seen {
			link := &list[at]
			kinds := slices.Concat(link.Kinds, row.kinds)
			slices.Sort(kinds)
			link.Kinds = slices.Compact(kinds)
			if cmp.Or(strings.Compare(row.via.Kind, link.Via.Kind), strings.Compare(row.via.ID, link.Via.ID)) < 0 {
				link.Via = row.via
			}
			continue
		}
		listed[key] = len(list)
		list = append(list, model.ReferenceLink{Node: node.GraphNode, Name: node.name(origins), Kinds: row.kinds, Via: row.via})
	}
	slices.SortFunc(list, func(left, right model.ReferenceLink) int {
		return cmp.Or(strings.Compare(left.Node.Kind, right.Node.Kind), strings.Compare(left.Node.ID, right.Node.ID))
	})
	return list
}
