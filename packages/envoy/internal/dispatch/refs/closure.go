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

func oneRowPerNode(leftOut, moved string, newest bool) string {
	return `
		select f.node_kind, f.node_id, array_agg(distinct f.kind order by f.kind),
		       (min(array[f.via_kind, f.via_id]))[1], (min(array[f.via_kind, f.via_id]))[2], ` + moved + newestColumn(newest, `max(f.created_at)`) + `
		from far f
		where ` + leftOut + `
		group by f.node_kind, f.node_id`
}

func newestColumn(newest bool, column string) string {
	if !newest {
		return ""
	}
	return ", " + column
}

const movedDocument = `case when f.node_kind = 'artifact' and bool_or(f.address) then block_moved_to(f.node_id) end`

var itemBlockTargets = KindsOf(ItemAsk.BlockKind(), ItemComment.BlockKind(), ItemMessage.BlockKind())

const closureSeen = "$2"

const closureLinkKinds = "$3"

const closureViewer = "$4"

func blockRefLinked(alias, declared string) string {
	return textLink(alias, closureLinkKinds) + ` and ` + blockRefListedAmong(alias, alias+`.to_id`, declared)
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
			  )
		)`

func declaredPointerTargets(alias string) string {
	return `(
				select declared.targets from document_blocks source
				join declared_targets declared on declared.type = source.type and declared.name = ` + alias + `.kind
				where source.node_id = ` + alias + `.from_node
				order by declared.seq desc
				limit 1
			)`
}

func closureViewerParam() string { return closureViewer }

var (
	linksOutQuery          = sync.OnceValue(func() string { return linksOut(false) })
	linksInQuery           = sync.OnceValue(func() string { return linksIn(nil, false) })
	heldLinksInQuery       = sync.OnceValue(func() string { return linksIn(closureViewerParam, false) })
	newestLinksOutQuery    = sync.OnceValue(func() string { return linksOut(true) })
	newestLinksInQuery     = sync.OnceValue(func() string { return linksIn(nil, true) })
	newestHeldLinksInQuery = sync.OnceValue(func() string { return linksIn(closureViewerParam, true) })
)

func linksOut(newest bool) string {
	stamp := func(column string) string { return newestColumn(newest, column) }
	ownItems := make([]string, 0, len(itemKinds))
	sources := []string{`select 'artifact', o.id::text from own_documents o where o.visible`}
	blockLinks := []string{`select 'artifact', o.id::text, r.kind, r.to_kind, r.to_id, r.counts` + stamp(`r.created_at`) + `
			from own_documents o
			cross join lateral (
				select r.kind, r.to_kind, r.to_id,
				       ` + blockRefLinked("r", declaredPointerTargets("r")) + ` and ` + unhiddenKind(BlockNodeKind, `r.from_node`, closureSeen) + ` as counts` + stamp(`r.created_at`) + `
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
		blockLinks = append(blockLinks, `select '`+string(item)+`', o.id::text, r.kind, r.to_kind, r.to_id, r.counts`+stamp(`r.created_at`)+`
			from `+own+` o
			cross join lateral (
				select r.kind, r.to_kind, r.to_id,
				       `+itemBlockCurrent+` and `+unhiddenKind(item.BlockKind(), `r.from_node`, closureSeen)+` as counts`+stamp(`r.created_at`)+`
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
		` + declaredTargets + `,
		block_links (from_kind, from_id, kind, to_kind, to_id, counts` + stamp(`created_at`) + `) as (
			` + strings.Join(blockLinks, `
			union all
			`) + `
		),
		links (kind, to_kind, to_id, via_kind, via_id` + stamp(`created_at`) + `) as (
			select r.kind, r.to_kind, r.to_id, s.kind, s.id` + stamp(`r.created_at`) + `
			from sources s
			cross join lateral (
				select r.kind, r.to_kind, r.to_id` + stamp(`r.created_at`) + ` from refs r
				where r.from_kind = s.kind and r.from_id = s.id
				offset 0
			) r
			where not exists (
				select 1 from block_links h
				where r.kind = 'mentions' and h.from_kind = s.kind and h.from_id = s.id
				  and h.to_kind = r.to_kind and h.to_id = r.to_id
			)
			union all
			select b.kind, b.to_kind, b.to_id, b.from_kind, b.from_id` + stamp(`b.created_at`) + ` from block_links b where b.counts
		),
		far (node_kind, node_id, kind, via_kind, via_id, address` + stamp(`created_at`) + `) as (
			select ` + targetNode + `, r.kind, r.via_kind, r.via_id, r.to_kind = 'artifact'` + stamp(`r.created_at`) + `
			from links r
			` + documentBlockHeld + `
			` + itemBlockHeld + `
			where (` + documentTarget + ` or r.to_kind not in ('artifact', 'block'))
			  and (r.to_kind not in ` + itemBlockKinds + ` or item_block.id is not null)
			  and (r.to_kind <> 'block' or ` + unhiddenKind(BlockNodeKind, `block_target.node_id`, closureSeen) +
		` and ` + unhiddenKind(string(ItemAsk), `block_target.ask_id`, closureSeen) + `)
			  and (r.to_kind not in ` + itemBlockKinds + ` or ` + VisibleEnd(itemBlockTargets, `r.to_kind`, `r.to_id`, true, closureSeen) + `)
		)` + oneRowPerNode(`not exists (select 1 from own x where x.kind = f.node_kind and x.id = f.node_id)`, movedDocument, newest)
}

func linksIn(viewer func() string, newest bool) string {
	stamp := func(column string) string { return newestColumn(newest, column) }
	ownItems := make([]string, 0, len(itemKinds))
	targets := []string{
		`select 'issue', $1::text where ` + unhiddenKind("issue", `$1::text`, closureSeen),
		`select 'artifact', o.ref_key from own_documents o where o.visible`,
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
	byRange := func(table, columns, from, names string) string {
		return `select '` + table + `', r.*, g.via_kind, g.via_id
			from ranges g
			cross join lateral (
				select ` + columns + `
				from ` + from + `
				where r.to_kind in ` + blockNodeKinds + ` and r.to_kind = g.kind
				  and r.to_id collate "C" >= g.low and r.to_id collate "C" < g.high
				offset 0
			) r (` + names + `)`
	}
	refsNames, blockNames := `from_kind, from_id, kind, to_kind, to_id`+stamp(`created_at`), `from_kind, from_id, kind, to_kind, to_id, counts`+stamp(`created_at`)
	refsColumns := `r.from_kind, r.from_id, r.kind, r.to_kind, r.to_id`
	documentColumns := `'artifact', r.artifact_id::text, r.kind, r.to_kind, r.to_id,
					` + blockRefLinked("r", declaredPointerTargets("r")) + ` and ` + unhiddenKind(BlockNodeKind, `r.from_node`, closureSeen) + stamp(`r.created_at`)
	blockLinks := []string{byKeys(documentColumns, `block_refs r`, blockNames)}
	rangeReads := []string{
		byRange("refs", refsColumns+`, true`+stamp(`r.created_at`), `refs r`, blockNames),
		byRange("block_refs", documentColumns, `block_refs r`, blockNames),
	}
	for _, item := range itemKinds {
		tables, _ := item.tables()
		own := `own_` + tables.items
		ownItems = append(ownItems, own+` as (
			select x.id from `+tables.items+` x where x.issue_key = $1 and `+unhiddenKind(string(item), `x.id::text`, closureSeen)+`
		)`)
		targets = append(targets, `select '`+string(item)+`', o.id::text from `+own+` o`)
		ranges = append(ranges, `select '`+item.BlockKind()+`', `+nodeIDRange(`'`+string(item)+`/' || o.id::text`)+`, '`+string(item)+`', o.id::text from `+own+` o`)
		columns := `'` + string(item) + `', r.` + tables.item + `::text, r.kind, r.to_kind, r.to_id,
					` + itemBlockCurrent + ` and ` + unhiddenKind(item.BlockKind(), `r.from_node`, closureSeen) + stamp(`r.created_at`)
		from := tables.refs + ` r left join ` + tables.blocks + ` b on b.` + tables.item + ` = r.` + tables.item + ` and b.block_id = r.block_id`
		blockLinks = append(blockLinks, byKeys(columns, from, blockNames))
		rangeReads = append(rangeReads, byRange(tables.refs, columns, from, blockNames))
	}
	readable := ""
	if viewer != nil {
		readable = ` and (r.node_kind = 'artifact' or ` + sourceReadable("r.node_kind", "r.node_id", true, viewer) + `)`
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
			select t.kind, array_agg(t.id order by t.id) from targets t group by t.kind
		),
		` + declaredTargets + `,
		ranges (kind, low, high, via_kind, via_id) as (
			` + strings.Join(ranges, `
			union all
			`) + `
		),
		ranged (link_table, from_kind, from_id, kind, to_kind, to_id, counts` + stamp(`created_at`) + `, via_kind, via_id) as (
			select r.* from (
				` + strings.Join(rangeReads, `
				union all
				`) + `
				offset 0
			) r (link_table, from_kind, from_id, kind, to_kind, to_id, counts` + stamp(`created_at`) + `, via_kind, via_id)
			where ` + ownBlock(`r.to_kind`, `r.to_id`) + `
		),
		block_links (from_kind, from_id, kind, to_kind, to_id, counts` + stamp(`created_at`) + `, via_kind, via_id) as (
			` + strings.Join(blockLinks, `
			union all
			`) + `
			union all
			select r.from_kind, r.from_id, r.kind, r.to_kind, r.to_id, r.counts` + stamp(`r.created_at`) + `, r.via_kind, r.via_id from ranged r where r.link_table <> 'refs'
		),
		links (from_kind, from_id, kind, via_kind, via_id` + stamp(`created_at`) + `) as (
			select r.from_kind, r.from_id, r.kind, r.via_kind, r.via_id` + stamp(`r.created_at`) + `
			from (
				` + byKeys(refsColumns+stamp(`r.created_at`), `refs r`, refsNames) + `
				union all
				select r.from_kind, r.from_id, r.kind, r.to_kind, r.to_id` + stamp(`r.created_at`) + `, r.via_kind, r.via_id from ranged r where r.link_table = 'refs'
			) r (from_kind, from_id, kind, to_kind, to_id` + stamp(`created_at`) + `, via_kind, via_id)
			where not exists (
				select 1 from block_links h
				where r.kind = 'mentions' and h.from_kind = r.from_kind and h.from_id = r.from_id
				  and h.to_kind = r.to_kind and h.to_id = r.to_id
			)
			union all
			select b.from_kind, b.from_id, b.kind, b.via_kind, b.via_id` + stamp(`b.created_at`) + ` from block_links b where b.counts
		),
		far (node_kind, node_id, kind, via_kind, via_id` + stamp(`created_at`) + `) as (
			select r.node_kind, r.node_id, r.kind, r.via[1], r.via[2]` + stamp(`r.created_at`) + `
			from (
				select l.from_kind, case when l.from_kind = 'artifact' then src.ref_key else l.from_id end, l.kind, l.via` + stamp(`l.created_at`) + `
				from (
					select l.from_kind, l.from_id, l.kind, min(array[l.via_kind, l.via_id])` + stamp(`max(l.created_at)`) + `
					from links l
					group by l.from_kind, l.from_id, l.kind
				) l (from_kind, from_id, kind, via` + stamp(`created_at`) + `)
				left join lateral (
					select a.ref_key from artifacts a where l.from_kind = 'artifact' and a.id::text = l.from_id` + documentAccess("a", viewer) + ` limit 1
				) src on true
			) r (node_kind, node_id, kind, via` + stamp(`created_at`) + `)
			where r.node_id is not null` + readable + `
		)` + oneRowPerNode(`(f.node_kind, f.node_id) not in (select own_node.kind, own_node.id from targets own_node where own_node.id is not null)
		  and (f.node_kind not in `+blockNodeKinds+` or not `+ownBlock(`f.node_kind`, `f.node_id`)+`)`, `null::text`, newest)
}

func ownBlock(kindExpr, idExpr string) string {
	arms := []string{`when '` + BlockNodeKind + `' then exists (
				select 1 from document_blocks d
				cross join lateral (select a.ref_key, a.issue_key from artifacts a where a.id = d.artifact_id offset 0) a
				where d.node_id = ` + idExpr + ` and a.issue_key = $1 and ` + unhiddenKind("artifact", `a.ref_key`, closureSeen) + `
				offset 0
			) and ` + unhiddenKind(BlockNodeKind, idExpr, closureSeen)}
	for _, item := range itemKinds {
		tables, _ := item.tables()
		arms = append(arms, `when '`+item.BlockKind()+`' then exists (
				select 1 from `+tables.blocks+` b
				cross join lateral (select x.id, x.issue_key from `+tables.items+` x where x.id = b.`+tables.item+` offset 0) x
				where b.node_id = `+idExpr+` and `+itemBlockCurrent+` and x.issue_key = $1 and `+unhiddenKind(string(item), `x.id::text`, closureSeen)+`
				offset 0
			) and `+unhiddenKind(item.BlockKind(), idExpr, closureSeen))
	}
	return `case ` + kindExpr + `
			` + strings.Join(arms, `
			`) + `
			else false end`
}

func nodeIDRange(prefix string) string {
	return prefix + ` || '#', ` + prefix + ` || '$'`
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

type linkStatements struct {
	out, in, heldIn func() string
	read            func(ctx context.Context, q store.Queryer, statement string, args []any) ([]linkRow, error)
}

var (
	closureStatements = linkStatements{out: linksOutQuery, in: linksInQuery, heldIn: heldLinksInQuery, read: readLinkRows}
	newestStatements  = linkStatements{out: newestLinksOutQuery, in: newestLinksInQuery, heldIn: newestHeldLinksInQuery, read: readNewestLinkRows}
)

// Directions selects the outgoing or incoming links when ordering reference rows.
type Directions uint8

const (
	LinksOut Directions = 1 << iota
	LinksIn
)

// UnnamedReferences is the links of an issue that Closure answers, in Closure's order,
// each with every field Closure answers but its name.
// A name is cut from the node's text (resolvedNode.name), so a read that answers some of the links
// names those alone (Name).
type UnnamedReferences struct {
	Links, LinkedFrom []model.ReferenceLink
	nodes             map[[2]string]resolvedNode
	origins           text.Origins
}

// Name sets in place the name Closure answers each of links with, each a link of read; links may
// be a window of read's own lists.
func (read UnnamedReferences) Name(links []model.ReferenceLink) {
	for index := range links {
		links[index].Name = read.nodes[[2]string{links[index].Node.Kind, links[index].Node.ID}].name(read.origins)
	}
}

func Closure(ctx context.Context, q store.Queryer, who model.Actor, issueKey string, origins text.Origins) (References, error) {
	read, err := readClosureNodes(ctx, q, who, issueKey, LinksOut|LinksIn, closureStatements)
	if err != nil {
		return References{}, err
	}
	members := []Member{}
	for _, row := range read.out {
		node, found := read.nodes[[2]string{row.kind, row.id}]
		if !found {
			continue
		}
		if row.movedTo != nil {
			if lens, seen := read.nodes[[2]string{graphstore.KindLens, *row.movedTo}]; seen {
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
		Links:      related(read.out, read.nodes, origins, nil),
		LinkedFrom: related(read.in, read.nodes, origins, nil),
	}, nil
}

// ClosureLinks is the links of Closure before their names. It resolves every node as Closure
// does, so a node that fails to resolve fails this read too.
func ClosureLinks(ctx context.Context, q store.Queryer, who model.Actor, issueKey string, origins text.Origins) (UnnamedReferences, error) {
	read, err := readClosureNodes(ctx, q, who, issueKey, LinksOut|LinksIn, closureStatements)
	if err != nil {
		return UnnamedReferences{}, err
	}
	return unnamedReferences(read, origins), nil
}

// NewestReferences is the links of ClosureLinks in both directions, each node beside the newest
// created_at of the links its row merges, which NewestFirst alone reads.
type NewestReferences struct {
	UnnamedReferences
	newestOut, newestIn map[[2]string]time.Time
}

// NewestClosureLinks is ClosureLinks of both directions, read in one closure by statements that also
// date each node by its newest link, whatever table holds the link, its kind and the node it maps to.
func NewestClosureLinks(ctx context.Context, q store.Queryer, who model.Actor, issueKey string, origins text.Origins) (NewestReferences, error) {
	read, err := readClosureNodes(ctx, q, who, issueKey, LinksOut|LinksIn, newestStatements)
	if err != nil {
		return NewestReferences{}, err
	}
	return NewestReferences{
		UnnamedReferences: unnamedReferences(read, origins),
		newestOut:         newestOf(read.out, read.nodes),
		newestIn:          newestOf(read.in, read.nodes),
	}, nil
}

// NewestFirst orders links, rows of read's list of direction, LinksOut or LinksIn, by the newest
// link each merges, newest first, and the rows of one time by node kind and then id, byte by byte.
func (read NewestReferences) NewestFirst(direction Directions, links []model.ReferenceLink) {
	newest := read.newestOut
	if direction == LinksIn {
		newest = read.newestIn
	}
	slices.SortFunc(links, func(left, right model.ReferenceLink) int {
		return cmp.Or(
			newest[[2]string{right.Node.Kind, right.Node.ID}].Compare(newest[[2]string{left.Node.Kind, left.Node.ID}]),
			strings.Compare(left.Node.Kind, right.Node.Kind),
			strings.Compare(left.Node.ID, right.Node.ID),
		)
	})
}

func newestOf(rows []linkRow, nodes map[[2]string]resolvedNode) map[[2]string]time.Time {
	newest := make(map[[2]string]time.Time, len(rows))
	for _, row := range rows {
		node, found := nodes[[2]string{row.kind, row.id}]
		if !found {
			continue
		}
		key := [2]string{node.Kind, node.ID}
		if at, dated := newest[key]; !dated || row.newest.After(at) {
			newest[key] = row.newest
		}
	}
	return newest
}

type closureNodes struct {
	out, in []linkRow
	nodes   map[[2]string]resolvedNode
}

func readClosureNodes(ctx context.Context, q store.Queryer, who model.Actor, issueKey string, directions Directions, statements linkStatements) (closureNodes, error) {
	tagged := taggedQueryer{q}
	var read closureNodes
	var err error
	if read.out, read.in, err = readDirectionRows(ctx, tagged, who, issueKey, directions, statements); err != nil {
		return closureNodes{}, err
	}
	lookups := make([]edgeRow, 0, len(read.out)+len(read.in))
	for _, rows := range [...][]linkRow{read.out, read.in} {
		for _, row := range rows {
			lookups = append(lookups, edgeRow{otherKind: row.kind, otherID: row.id})
			if row.movedTo != nil {
				lookups = append(lookups, edgeRow{otherKind: graphstore.KindLens, otherID: *row.movedTo})
			}
		}
	}
	if read.nodes, err = resolveNodes(ctx, tagged, who, true, allScopes, lookups); err != nil {
		return closureNodes{}, err
	}
	return read, nil
}

func readDirectionRows(ctx context.Context, q store.Queryer, who model.Actor, issueKey string, directions Directions, statements linkStatements) (out, in []linkRow, err error) {
	argument, err := readerAccess(who)
	if err != nil {
		return nil, nil, err
	}
	args := closureArgs(issueKey, who)
	if directions&LinksOut != 0 {
		if out, err = statements.read(ctx, q, statements.out(), args); err != nil {
			return nil, nil, fmt.Errorf("read the links out of %s's own content: %w", issueKey, err)
		}
	}
	if directions&LinksIn != 0 {
		inQuery := statements.in()
		if argument != nil {
			args, inQuery = append(args, argument), statements.heldIn()
		}
		if in, err = statements.read(ctx, q, inQuery, args); err != nil {
			return nil, nil, fmt.Errorf("read the links into %s and its own content: %w", issueKey, err)
		}
	}
	return out, in, nil
}

func unnamedReferences(read closureNodes, origins text.Origins) UnnamedReferences {
	named := make(map[[2]string]resolvedNode, len(read.out)+len(read.in))
	links := related(read.out, read.nodes, origins, named)
	linkedFrom := related(read.in, read.nodes, origins, named)
	return UnnamedReferences{Links: links, LinkedFrom: linkedFrom, nodes: named, origins: origins}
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

func readNewestLinkRows(ctx context.Context, q store.Queryer, statement string, args []any) ([]linkRow, error) {
	rows, err := q.Query(ctx, statement, args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (linkRow, error) {
		var link linkRow
		err := row.Scan(&link.kind, &link.id, &link.kinds, &link.via.Kind, &link.via.ID, &link.movedTo, &link.newest)
		return link, err
	})
}

func related(rows []linkRow, nodes map[[2]string]resolvedNode, origins text.Origins, deferred map[[2]string]resolvedNode) []model.ReferenceLink {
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
		link := model.ReferenceLink{Node: node.GraphNode, Kinds: row.kinds, Via: row.via}
		if deferred == nil {
			link.Name = node.name(origins)
		} else if _, recorded := deferred[key]; !recorded {
			deferred[key] = node
		}
		list = append(list, link)
	}
	slices.SortFunc(list, func(left, right model.ReferenceLink) int {
		return cmp.Or(strings.Compare(left.Node.Kind, right.Node.Kind), strings.Compare(left.Node.ID, right.Node.ID))
	})
	return list
}
