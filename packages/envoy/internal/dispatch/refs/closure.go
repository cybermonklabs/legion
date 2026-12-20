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
	// Kind is the member's kind: graphstore.KindArtifact for a document, or graphstore.KindLens for
	// the lens a link to a document's own address reaches where that address moved to it, as the
	// pre-mortem conversion moves the address of the document it retires (api.ConvertPremortem).
	Kind string
	// Address is the member's dispatch:// address: the document's (ArtifactRef) or the lens's.
	Address string
	// RefKey is the ref_key of the document the link reaches: the member itself, or, for a lens,
	// the retired document whose address moved to it.
	RefKey string
	Depth  int
	Via    model.ReferenceVia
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

// documentTarget is true of a link row r whose target is a document, or a block a current
// version of its document holds, or a block address that no longer stands whose moved_to tuples
// reach one (graphstore.MovedTo) or reach an ask whose row stands; documentOfTarget is that
// document's ref_key, which never holds a '#', and r's own target for any other kind: for a block
// target, the document of the block the target resolved to, so a citation of a block that moved
// reaches the document it moved into (R8), and the document the row of an ask a move ends at
// names, so a citation of the heading of a section that cites an answered ask a person removed
// reaches the document that ask was decided in. documentBlockHeld is the join that answers what a
// block target resolves to (movedTarget), block_target, and documentTarget reads its answer rather
// than an `exists` probe of its own: under an OR the probe is no semijoin, so the planner may plan
// it as a hashed subplan and read all of document_blocks to build the hash. A lateral whose probe
// stops at its first row is a nested loop keyed through document_blocks_node_id, the hash index on
// exactly node_id, and it runs at all only for a block target, because its own to_kind test is a
// one-time filter the planner re-reads on each loop. Only a target that probe finds no row for is
// followed through moved_to_reach, the SQL function every resolver reads a move through, so a
// block that stands costs the probe alone.
//
// The lateral ends in `offset 0`, which keeps it a subquery of its own, and that is what keeps
// its to_kind test a one-time filter. Without it the planner pulls the lateral up into the left
// join, and the test becomes the join's Join Filter, which runs after the probe and after
// moved_to_reach: every link the statement reads is probed and followed, a document's, an
// issue's or a comment's as much as a block's. On production's database, for the issue with the
// most 503s, that was 20,170 calls of moved_to_reach for 217 links to blocks: 549 ms of the out
// statement's 746 ms under the generic plan. Taking the `offset 0` out as tidying puts that back;
// TestTheOutStatementResolvesOnlyALinkToABlockAsABlock fails on it.
var (
	documentBlockHeld = `left join lateral (` + movedTarget(`r.to_id`) + `
				where r.to_kind = 'block'
				offset 0
			) block_target on true`
	documentTarget   = `(r.to_kind in ('artifact', 'block') and (r.to_kind = 'artifact' or block_target.node_id is not null or block_target.ask_document is not null))`
	documentOfTarget = `case when r.to_kind = 'block' then coalesce(split_part(block_target.node_id, '#', 1), block_target.ask_document) else r.to_id end`
)

// movedTarget is the select list and FROM of what the block address toID resolves to, as
// (node_id, ask_id, ask_document): node_id is the block a document_blocks row holds at toID, else
// the block its moved_to tuples reach; where they reach an ask whose row stands instead, ask_id is
// that ask's id and ask_document the ref_key of the document its row names. Each is null where
// it resolves to none. The probe of document_blocks comes first, and moved_to_reach runs only
// where it found no row: its subquery's own test of the probe is a one-time filter, kept one by
// `offset 0`, which stops the planner pulling the subquery up into the join.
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

// itemBlockHeld is the join that reduces a link row r whose target is a block of an ask, a
// comment or a message to that item, while the block is one of the item's current ones
// (itemBlockCurrent): item_block is the item's kind and uuid, null for any other target and for
// a block its item has removed. Each arm reads its blocks table through its hash index on
// node_id, and only for its own block kind, whose to_kind test is a one-time filter.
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

// targetNode is the kind and the id of the node the target of a link row r counts as, beside
// documentBlockHeld and itemBlockHeld: a document's block is its document, by the ref_key
// documentOfTarget names, and a block of an item its item; any other target is itself.
var targetNode = `coalesce(item_block.kind, case when r.to_kind = 'block' then 'artifact' else r.to_kind end),
				       coalesce(item_block.id, ` + documentOfTarget + `)`

// oneRowPerNode ends both statements of the read. far holds a row for each link of the out
// statement, and for each source and kind of the in statement's links (linksInQuery): the node at
// its far end (node_kind, node_id), its kind, and its via at the near end, the lowest of its links'
// in the in statement. It keeps each row of far for which leftOut, the statement's test of far's
// row f, holds, which leaves out the issue and its own content, and keeps one row for each other
// node: the distinct kinds of its links in order; its lowest via, the least pair of via kind and
// via id as arrays compare, element by element in the database's order; and moved, the SQL of the
// lens the node's address moved to over the node's rows of far (movedDocument), or null::text for
// a statement that reads no move.
//
// The out statement leaves its own nodes out by an anti-join, `not exists` over own, the relation
// that holds them as (kind, id), and the in statement by a hashed NOT IN over targets
// (linksInQuery says why); neither tests each row against an array of that relation's rows, as
// the read did before, `not (row(f.node_kind, f.node_id) = any(array(...)))` over
// `select row(o.kind, o.id) from own o` in the out statement and over
// `select row(t.kind, t.id) from targets t` in the in statement.
// Postgres pushed the array's test into each arm of the links, and it does not hash an array an
// InitPlan reads, so it compared each link with every row of own in turn. On a copy of a
// dispatch:local database seeded at production's size (block_refs 876,018 rows), for an issue
// with 2,041 own targets, the in statement read 5,000 links in 3.44-3.48 s, past the route's 2 s
// budget, and its plan spent 2.58 s of 2.67 s in that test; with an anti-join, hashed or merged,
// it read them in 0.27-0.36 s. On the large issue of api's
// TestTheReferencesReadAnswersAnIssueLinkedIntoByTenThousandBlocks, 2,042 own targets and 10,000
// links from 500 documents, the read with the array answered 503 at 2.01 s in a shared pod and 200
// in 931 ms on a 10-CPU build machine, so the time of one read is no proof: api's
// TestTheReferencesInStatementLeavesTheIssuesOwnNodesOutByAHashedRead holds the in statement's
// plan, and the first test holds how the rows the read's plans handle grow with the links
// (referencesGrowthBound).
//
// The in statement's targets hold only the own nodes that are no block, and it tests a row of a
// block kind by a probe of that block's own row (ownBlock); linksInQuery says why.
func oneRowPerNode(leftOut, moved string) string {
	return `
		select f.node_kind, f.node_id, array_agg(distinct f.kind order by f.kind),
		       (min(array[f.via_kind, f.via_id]))[1], (min(array[f.via_kind, f.via_id]))[2], ` + moved + `
		from far f
		where ` + leftOut + `
		group by f.node_kind, f.node_id`
}

// movedDocument is the lens the address of a document the out statement reaches moved to, over
// that document's rows of far (oneRowPerNode): where one of its links names the document's own
// address (far's address), the lens block_moved_to reads from that address - the moved_to the
// pre-mortem conversion appends to the lens it retires the document into - while the lens is not
// gone, and null for every other node. A link to a block of the document names no address of it,
// since the move is of the document's own address, so a document linked only at its blocks stays
// the document. The case calls the function for such a document alone. Whether who may see the
// lens is the lens's own predicate to say, which Closure binds by resolving the lens beside every
// other node (resolveNodes) rather than here: bound in this statement, its staleness test
// (StaleSQL) would be charged to every row the statement groups.
const movedDocument = `case when f.node_kind = 'artifact' and bool_or(f.address) then block_moved_to(f.node_id) end`

// itemBlockTargets is every kind itemBlockKinds names, a block of an ask, a comment or a message,
// as the graph addresses each: none is a standing kind, so the predicate over a link's target of
// one of them binds no staleness test (VisibleEnd, NodeKinds).
var itemBlockTargets = KindsOf(ItemAsk.BlockKind(), ItemComment.BlockKind(), ItemMessage.BlockKind())

// closureSeen is the parameter both statements of the read bind the acting credential at
// (VisibilityArg), which every predicate they render names; $1 is the issue's key.
const closureSeen = "$2"

// closureLinkKinds is the parameter both statements of the read bind the pointer kinds of the
// installed block schema at (pmdoc.LinkKinds), the kinds blockRefLinked admits beside a mention.
const closureLinkKinds = "$3"

// blockRefLinked is whether the block_refs row alias is a link of the references read: a
// mention, or a typed block's `block[]` pointer of a kind the installed block schema declares
// (closureLinkKinds) while the graph read lists it (blockRefListed), whether or not the row names
// its node. block_refs also holds a decision's ties that are neither: its decided_by, the
// `actor` attribute the server writes, to the person or the session who decided, and its
// from_ask, an `ask` attribute, to the ask it settles. block_ref_listed holds of both, since
// neither attribute declares targets, and graph_edges and the graph read list both (the census
// reads graph_edges' decided_by), so blockRefListed stays the view's rule and this read adds the
// test of the kind: the person who decided is no reference of the issue. The kinds are bound at
// each read and not spelled into the statement, which is rendered once, because the installed
// schema is the store's and is installed again whenever the store's changes
// (schemanodes.Installer).
func blockRefLinked(alias string) string {
	return `(` + alias + `.kind = 'mentions' or ` + alias + `.kind = any(` + closureLinkKinds + `::text[])) and ` +
		blockRefListed(alias, alias+`.to_id`)
}

// linksOutQuery is the out statement of the references read of the issue whose key is $1: every
// node the issue's own content links to, read from the links of that content by their source.
// The issue's own content is its documents and its items, those of each item kind (itemKinds:
// its comments, its messages and its asks), each read by the issue's key. Its links are each
// one's own refs rows, read by refs' primary key (from_kind, from_id), and the links the blocks of
// its documents and of each item whose own refs rows do not hold every mention its blocks hold
// (ItemKind.refsHoldBlockLinks, an ask's parts) hold. A comment's or a message's own refs rows hold
// every mention its blocks hold, so their block links need no read of their own. Each read is a
// lateral for one source, which `offset 0` keeps a nested loop keyed by that source: pulled up
// into a join, it could be planned as a hash or a merge join over a whole read of its table. Each
// item kind's items are read once by the issue's key (own_<its items table>), for its sources and
// for the read of its block links alike.
//
// Those block links are read once into block_links, with a counts column saying whether the link
// counts as a link of the read: every block_refs row of each own document, read by block_refs'
// primary key's document, listed or not and seen or not, counting while it is a mention or a
// declared pointer block_ref_listed lists (blockRefLinked) and the acting person may see the
// block, whether or not the row names its node; and every row of each such item's block links
// table (ask_block_refs), read by its primary key's item with its blocks table joined left as
// itemBlockLinks joins it so a link of a removed block is read too, counting while the block is one
// of the item's current ones (itemBlockCurrent) and the acting person may see it. The block links
// arm of links reads block_links where counts. A document's or such an item's own mention (refs row
// of kind 'mentions') of a target a block of that same source holds, listed or current or seen or
// not, counts as that block's link and not again (heldByABlock's rule), so a pointer's target takes
// the pointer's kind alone. The refs arm leaves those mentions out by an anti-join against
// block_links, which already holds every link those blocks hold, in place of a correlated probe of
// the block link tables for each mention. With heldByABlock's probe, on a copy of Dispatch at
// production's size, for one large issue of that copy, the out statement made 6,049
// probes of block_refs_to_source by (to_kind, to_id, artifact_id::text), about 4 buffers each,
// each at a random place of the index, and cold that node took 2,238 ms of the statement's
// 3,488 ms. api's TestTheReferencesOutStatementLeavesHeldMentionsOutByAnAntiJoin holds the out
// statement to an anti-join with no SubPlan scan of block_refs or ask_block_refs under both
// plan-cache modes.
//
// The far end of a link is reduced to its node (targetNode): a document's block to its document
// while a current version holds the block, or to the document of the block or the ask its moved_to
// tuples reach (documentTarget), and a block of an ask, a comment or a message to its item while
// the block is current (itemBlockHeld); a link to a block neither holds names nothing. A document
// is named by its ref_key, which a link stores. The issue and its own content are left out (own):
// the issue by its key, a document by its ref_key and every other source as sources names it. Its
// rows are one for each node, with the kinds of its links and its lowest via: a document of the
// issue by its uuid, the id its links are written under, an item by its uuid (oneRowPerNode). A
// document's row also carries the lens its own address moved to, where a link names that address
// (far's address, movedDocument).
//
// A link is read only where the acting person, whose credential is bound at $2 (closureSeen), may
// see its source and the block it is read at, as refs.Edges' out read binds them: a source is a
// document or an item of the issue they may see, each one's predicate read once, as a column of
// its own_ relation (visible), and a link a block holds is read only from a block they may see.
// Its target is held to the block the row's target resolves to and the ask a move of that block
// ends at, and to the block of an item it names, where it names one; the node at its far end, the
// document such a block counts as among them, is answered only where they may see it by
// resolveNodes, which binds that node kind's predicate. So a node reserved for another author is
// neither listed nor named as the via of a node that is. The statement is rendered at its first
// use and not as the variable is initialized, because the predicates it binds read the registry,
// which init fills after every variable of the package (nodeRegistry): rendered before that,
// every predicate of a kind would be `false` and the read empty.
var linksOutQuery = sync.OnceValue(func() string {
	ownItems := make([]string, 0, len(itemKinds))
	sources := []string{`select 'artifact', o.id::text from own_documents o where o.visible`}
	// blockLinks holds every link the blocks of each own source of a block-read kind hold
	// (documents, and items whose own refs rows do not hold their blocks' links), with whether
	// the link counts as a link of the read.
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

// linksInQuery is the in statement of the references read of the issue whose key is $1: every
// node that links to the issue or to its own content, read from the links into them by their
// target. It reads the issue's own targets that are no block once (targets): the issue node by its
// key, its documents by ref_key, and its asks, comments and messages, each item kind's items read
// once by the issue's key (own_<its items table>), as the out statement reads them. It reads no
// own block whole: a block of the issue's own content is tested, by its own row, only where a link
// read by a range ends at it (ownBlock), so the statement costs what the links into the issue and
// its content number, and not what its blocks number.
//
// Then it reads each link table twice, each read a lateral that `offset 0` keeps a nested loop
// keyed by its driver's row, as the out statement keeps its reads. The links into a target that is
// no block are read for each kind of target, `to_kind = <kind> and to_id = any(<the ids of that
// kind>)` (keys), through the table's index of targets (refs_to, block_refs_to_source,
// ask_block_refs_to, comment_block_refs_to, message_block_refs_to). The links into a block are
// read for each own document and each own item, by the range of the node ids of its blocks
// (ranges, nodeIDRange), written `collate "C"`, through the table's index of the links into
// blocks, which keys to_id in "C" and holds the block kinds of to_kind alone (refs_to_block_range,
// block_refs_to_block_range, ask_block_refs_to_block_range, comment_block_refs_to_block_range,
// message_block_refs_to_block_range, migrations 20261215080457 to 20261215080501); the read writes
// the block kinds as literals beside the range (blockNodeKinds), so the planner proves each index's
// predicate under a generic plan too, and keeps the links whose target is a block of the issue's
// own content (ownBlock), since a range also reads into a block no current version or revision
// holds. The range is written in "C" because production's database collation, en_US.UTF8, orders
// text ignoring punctuation, so the ids of a document's blocks are no range of it, and an index
// serves a range only in its own column's collation, which every index of targets keys to_id in
// the database's. The statement before read the links into blocks as it reads the others, by the
// list of every block id, a probe of the index of targets for each block: on a copy of production,
// for an issue with 200 own documents, about 5,761 own targets, those probes took about 115-125 ms
// of the statement's 190 ms.
//
// The links a block holds are read once into block_links: a document's block's from block_refs,
// counting while it is a mention or a declared pointer block_ref_listed lists (blockRefLinked),
// and an item's block's from its kind's block links table, counting while the block is one of the
// item's current ones (itemBlockCurrent, over the item's blocks table joined to the link as
// itemBlockLinks joins it, but left, so a link of a removed block is read too), each only while
// the acting person may see the block that holds it. A document's, an ask's, a comment's or a
// message's own mention (refs) of a target that one of its blocks holds a link to, listed or
// current or not, is that block's link and is not counted again: heldByABlock's rule, which the
// statement makes by an anti-join of the refs rows it read against block_links, which hold every
// link a block holds into the same targets, in place of a probe of the block link tables for each
// mention.
//
// Each link is then a row of its source as its table stores it (a document by its uuid, an item by
// its uuid), its kind, and its via: the node its target counts as, the id a link to that node
// stores, which is the target itself for a target that is no block, and for a block the document
// by its ref_key or the item by its uuid whose range read it. The rows are grouped by source and
// kind first, each group keeping its lowest via, and only then is each group's source reduced to
// its node: a source document named by its ref_key, read from artifacts by its id in a lateral
// that stops at its first row, as the out statement names a document, once for each source and
// kind where the read before named the source of each link. The issue and its own content are
// left out of the grouped rows (targets, ownBlock), and the rows are one for each node, with the
// kinds of its links and its lowest via (oneRowPerNode): the least of its groups' lowest vias,
// element by element as arrays compare, is the least of its links' vias, so the answer is the one
// a row for each link gives.
//
// A grouped row is left out by two tests, which together leave out the issue and every node of its
// own content, for any data. A row whose node is no block is left out by `(f.node_kind,
// f.node_id) not in (select own_node.kind, own_node.id from targets own_node where own_node.id is
// not null)`, which Postgres runs as a hashed subplan: it reads targets once into a hash table and
// probes it for each row. Postgres turns no NOT IN into a join, and it hashes the subplan when
// the subquery's estimated rows fit in hash memory (subselect.c), as an issue's own nodes do; the
// plan test holds that on the fixture. The `not exists` over targets the statement held before was
// turned into an anti-join, whose method the estimates chose: on a seeded issue of the shape of
// the issue with the 2nd most 503s (cmd/dispatch-seed at --scale 0.01), the generic plan merged it
// on the kind alone and filtered 20,050,770 pairs, 4.6 s of the statement's 6.0 s, where the
// hashed subplan reads each row once. Its `own_node.id is not null` makes NOT IN answer what `not
// exists` did, since a document's ref_key may be null and the node of a row of far is not
// (r.node_id is not null); own_node is an alias no other relation of the statement takes, so a
// plan names that scan by it. A row of a block kind is tested by ownBlock, `f.node_kind not in
// <the block kinds> or not ownBlock(...)`, which the OR runs only for a row its first arm does not
// keep. The block kinds are written as literals (blockNodeKinds), so a generic plan proves them as
// a custom plan does. A row of far is the node a link's source counts as: a document by its
// ref_key, an item, or the node a refs row's from_kind and from_id name. Every source the writers
// store is a document, an item or another node, never a block, so ownBlock runs for no row the
// writers store.
// TestTheInStatementReadsTheIssuesBlocksOnlyWhereItsLinksEndAt holds the exclusion to one read of
// targets and to no join with it, under both plans, and
// TestTheReferencesReadLeavesOutALinkFromABlockOfTheIssuesOwnContent holds a block of the issue's
// own content, as the source of a link into it, out of the answer.
//
// A target is read only where the acting person, whose credential is bound at $2 (closureSeen),
// may see it and the node it counts as: the issue itself where they may see it, a document or an
// item of the issue they may see, each one's predicate read once, as a column of own_documents
// (visible) or in its own_ relation, and a block of one they may see that they may see too
// (ownBlock), as refs.Edges' in read holds the node read and the blocks it reads at. A link a
// block holds counts only from a block they may see; the node at its near end, the source, is
// answered only where they may see it by resolveNodes, which binds that node kind's predicate. The
// statement is rendered at its first use, as linksOutQuery is.
var linksInQuery = sync.OnceValue(func() string {
	ownItems := make([]string, 0, len(itemKinds))
	targets := []string{
		`select 'issue', $1::text where ` + unhiddenKind("issue", `$1::text`, closureSeen),
		`select 'artifact', o.ref_key from own_documents o where o.visible`,
	}
	ranges := []string{`select 'block', ` + nodeIDRange(`o.ref_key`) + `, 'artifact', o.ref_key from own_documents o where o.visible`}
	// byKeys reads the links of from, its link table aliased r, that end at a target of a kind
	// keys lists, as the columns it selects, which names names; each row's via is its own target.
	// byRange reads the links of from that end at a block of the issue's own content, one range of
	// node ids for each document or item (ranges), each row tagged with the link table it is of;
	// its via is the document or the item that range is of. The ranged relation keeps the rows of
	// every range read whose target is a block of the issue's own content (ownBlock), tested once
	// over all of them, which `offset 0` keeps the planner from repeating in each read.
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
	const refsNames, blockNames = `from_kind, from_id, kind, to_kind, to_id`, `from_kind, from_id, kind, to_kind, to_id, counts`
	refsColumns := `r.from_kind, r.from_id, r.kind, r.to_kind, r.to_id`
	documentColumns := `'artifact', r.artifact_id::text, r.kind, r.to_kind, r.to_id,
					` + blockRefLinked("r") + ` and ` + unhiddenKind(BlockNodeKind, `r.from_node`, closureSeen)
	blockLinks := []string{byKeys(documentColumns, `block_refs r`, blockNames)}
	rangeReads := []string{
		byRange("refs", refsColumns+`, true`, `refs r`, blockNames),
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
					` + itemBlockCurrent + ` and ` + unhiddenKind(item.BlockKind(), `r.from_node`, closureSeen)
		from := tables.refs + ` r left join ` + tables.blocks + ` b on b.` + tables.item + ` = r.` + tables.item + ` and b.block_id = r.block_id`
		blockLinks = append(blockLinks, byKeys(columns, from, blockNames))
		rangeReads = append(rangeReads, byRange(tables.refs, columns, from, blockNames))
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
			select t.kind, array_agg(t.id) from targets t group by t.kind
		),
		ranges (kind, low, high, via_kind, via_id) as (
			` + strings.Join(ranges, `
			union all
			`) + `
		),
		ranged (link_table, from_kind, from_id, kind, to_kind, to_id, counts, via_kind, via_id) as (
			select r.* from (
				` + strings.Join(rangeReads, `
				union all
				`) + `
				offset 0
			) r (link_table, from_kind, from_id, kind, to_kind, to_id, counts, via_kind, via_id)
			where ` + ownBlock(`r.to_kind`, `r.to_id`) + `
		),
		block_links (from_kind, from_id, kind, to_kind, to_id, counts, via_kind, via_id) as (
			` + strings.Join(blockLinks, `
			union all
			`) + `
			union all
			select r.from_kind, r.from_id, r.kind, r.to_kind, r.to_id, r.counts, r.via_kind, r.via_id from ranged r where r.link_table <> 'refs'
		),
		links (from_kind, from_id, kind, via_kind, via_id) as (
			select r.from_kind, r.from_id, r.kind, r.via_kind, r.via_id
			from (
				` + byKeys(refsColumns, `refs r`, refsNames) + `
				union all
				select r.from_kind, r.from_id, r.kind, r.to_kind, r.to_id, r.via_kind, r.via_id from ranged r where r.link_table = 'refs'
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
		)` + oneRowPerNode(`(f.node_kind, f.node_id) not in (select own_node.kind, own_node.id from targets own_node where own_node.id is not null)
		  and (f.node_kind not in `+blockNodeKinds+` or not `+ownBlock(`f.node_kind`, `f.node_id`)+`)`, `null::text`)
})

// ownBlock is the in statement's test that the node of kind kindExpr whose id idExpr names is a
// block of the issue's own content: a current block of one of its documents or items, which the
// acting person may see, as they may see the document or the item that holds it. It reads that
// block's own row by its node id, through its blocks table's hash index on node_id
// (document_blocks_node_id, comment_blocks_node_id, message_blocks_node_id, ask_blocks_node_id),
// and the row of its document or item by its primary key, so it costs a probe for each row it
// tests. It answers false for a kind that is no block. Each probe ends in `offset 0`: Postgres
// turns an `exists` keyed on an outer column into a test of membership in a hashed subplan where
// it expects many rows to test, and that subplan reads every block of the table its join keeps,
// which in the seeded shapes of TestTheInStatementReadsTheIssuesBlocksOnlyWhereItsLinksEndAt was a
// Seq Scan of each blocks table; it does not turn one whose query holds an OFFSET. The document or
// the item is read in a lateral that ends in `offset 0` too, by the block's own key of it, since a
// generic plan, which cannot see how many documents or items $1 holds, otherwise joined the block
// to every document or item of the issue and kept the one it holds by a join filter: in that
// test's shape of the issue with the 2nd most 503s it filtered 231,686 pairs of blocks and
// documents and 67,200 of parts and asks.
//
// The statement held every such block as a row of targets before, and kept a link read by a range
// of node ids (byRange) where targets held its target: every own block was read, tested and
// hashed for each range read, whatever the links into them, and a generic plan could hash the
// links into a range instead and scan every row of targets for each range read. On production's
// database, for the issue with the 3rd most 503s, targets held 36,339 rows, 33,098 of them blocks,
// and building them and each range read's hash of them cost the statement about 190 ms of its
// 692 ms under the generic plan; on a seeded issue of 279 documents of 37 blocks and 2,476
// comments of 3, the generic plan scanned targets' 21,228 rows 270 times, 1,005 ms of the
// statement's 1,258 ms. The probe keeps the answer: the block it finds is one a row of targets
// held, read under the same tests.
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

// nodeIDRange is the two bounds of the range of node ids, in byte order (collate "C"), of the
// blocks of the document or the item whose node ids start with prefix and '#': prefix and '#', and
// prefix and '$', the byte after '#'. A document's block's node id is its ref_key, '#' and its
// block id (blockNodeAddress), and an item's block's is its kind, '/', its uuid, '#' and its block
// id (ItemIndexing.Block); neither a ref_key nor a kind or a uuid holds a '#', so the ids from the
// first bound up to the second, not including it, are exactly the ids that start with prefix and
// '#'.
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

// linkRow is one row of the out or the in statement: the node at the far end, as resolveNodes
// addresses it with byRefKey (a document by its ref_key), the kinds of its links, its via, and,
// for a document of the out statement whose own address one of its links names, the id of the
// lens that address moved to (movedDocument), nil for every other row.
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

// closureArgs is what both statements of the read bind: issueKey at $1, the acting credential
// who proves at closureSeen (VisibilityArg), and the pointer kinds of the installed block schema
// at closureLinkKinds (pmdoc.LinkKinds), read as the read starts.
func closureArgs(issueKey string, who model.Actor) []any {
	return []any{issueKey, VisibilityArg(who), pmdoc.LinkKinds()}
}

// readLinkRows runs statement, the out or the in statement, with args (closureArgs), and answers
// its rows.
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

// related is one link for each node of rows that nodes names, in the order of the node's kind,
// then its id, each named as resolvedNode.name names it under origins. Two rows can name one
// node: a retired document's address names its issue while it is not deleted
// (loadArtifactNodes), so content that links both the issue and that document, or two retired
// documents of one issue, reads as a row for each
// address, which the statement grouped by (oneRowPerNode). Such rows are one link, holding the
// kinds of both, each once and in order, and the lower of their vias, by kind and then id. It is
// never nil.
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
