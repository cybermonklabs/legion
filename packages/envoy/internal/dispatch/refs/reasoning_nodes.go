package refs

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var standingKinds []string

func init() { standingKinds = slices.Sorted(maps.Keys(standingText)) }

// StandingIssueSQL is the key of the issue the node whose kind and store id are the SQL kindExpr
// and idExpr stands under, as a scalar expression, null where it stands under none. kindExpr may
// be the kind the graph addresses the node by or the kind the store keys it by: a finding of a
// lens is a lens_block to one and a block to the other (graphstore.AddressKindSQL reads it).
//
// A node of a standing kind (standingKinds) stands where its current part_of tuple says, so the
// walk follows that tuple, the newest asserted one of each node, up through every node of those
// kinds - a lens on a lens, a finding under its lens, a risk under a pre-mortem - to the first
// node of any other kind, whose issue is the answer: an issue is its own, a document's is the
// issue it belongs to, a block's its document's, an ask's, a comment's or a message's the issue
// it belongs to, and an item's block its item's. A document's issue, and so its block's, is read
// off the row the artifacts table holds at the document's address (documentIssueSQL), so a
// document no row stands at, a removed one, stands under no issue here, and neither does anything
// whose walk ends at it. A walk that meets a node a second time stops there, so a chain a move
// closed into a loop answers no issue rather than reading forever. The walk reads each node's own
// tuples and no node's visibility: where a node stands is its own fact, and whether a reader may
// see the nodes it stands on is each of those nodes' own predicate's to say where a read answers
// them.
func StandingIssueSQL(kindExpr, idExpr string) string {
	return standingIssueSQL(kindExpr, idExpr, documentIssueSQL)
}

// GoneStandingIssueSQL is StandingIssueSQL as a write's test of whether it writes on a gone node
// reads it (api's findWrittenNode): where the walk ends at a document, or at a block of one, at
// whose address no artifacts row stands, it is the issue key that address spells
// (spelledDocumentIssueSQL) rather than null. A document's removal deletes its row, whichever build
// removed it, so a lens on a removed document, and every node under it, stands under the issue
// the document's address names to that test, gone with the document or stale behind it (StaleSQL),
// and so does the removed document's own node. No read binds it: every read leaves a gone or a
// stale node out, and a read of what stands under an issue reads StandingIssueSQL, under which a
// lens on a removed document that records no row, and so is not stale, stands under no issue.
func GoneStandingIssueSQL(kindExpr, idExpr string) string {
	return standingIssueSQL(kindExpr, idExpr, spelledDocumentIssueSQL)
}

func standingIssueSQL(kindExpr, idExpr string, documentIssue func(address string) string) string {
	address := graphstore.AddressKindSQL(`standing.kind`, `standing.id`)
	return `(` + standingWalkSQL(`standing`, kindExpr, idExpr, nil) + `
		select ` + issueOfSQL(`standing.kind`, `standing.id`, documentIssue) + `
		from standing
		where ` + address + ` not in (` + store.QuoteLiterals(standingKinds) + `)
		limit 1)`
}

// StandingDocumentSQL is the ref_key of the document the node whose kind and store id are the SQL
// kindExpr and idExpr stands on, as a scalar expression, null where it stands on none. It walks as
// StandingIssueSQL walks (standingWalkSQL), up through every node of a standing kind to the first
// node of any other kind, and answers that node's own id where it is a document, the ref_key the
// store keys it by, and the ref_key its id names before the `#` where it is a block of one
// (`<ref_key>#<block id>`); an issue, an ask, a comment, a message and a block of one of those
// answer null. It reads no artifacts row, so it answers the address a removed document held too.
// api's writes read the row at that address for its deleted mark (refuseDeletedStandingDocument):
// a new lens, finding or risk, and the state, the settle and a pointer of a node that exists.
func StandingDocumentSQL(kindExpr, idExpr string) string {
	address := graphstore.AddressKindSQL(`standing_document.kind`, `standing_document.id`)
	return `(` + standingWalkSQL(`standing_document`, kindExpr, idExpr, nil) + `
		select case ` + address + `
			when '` + graphstore.KindArtifact + `' then standing_document.id
			when '` + BlockNodeKind + `' then split_part(standing_document.id, '#', 1)
		end
		from standing_document
		where ` + address + ` not in (` + store.QuoteLiterals(standingKinds) + `)
		limit 1)`
}

type walkColumn struct{ name, start, step string }

func standingWalkSQL(name, kindExpr, idExpr string, carried *walkColumn) string {
	columns, start, step := `kind, id`, ``, ``
	if carried != nil {
		columns, start, step = columns+`, `+carried.name, `, `+carried.start, `, `+carried.step
	}
	return `with recursive ` + name + ` (` + columns + `) as (
			select (` + kindExpr + `)::text, (` + idExpr + `)::text` + start + `
			union
			select placed.to_kind, placed.to_id` + step + `
			from ` + name + `
			cross join lateral (
				` + CurrentFarEndSQL(storedKindSQL(name+`.kind`), name+`.id`, graphstore.TuplePartOf) + `
			) placed
			where ` + graphstore.AddressKindSQL(name+`.kind`, name+`.id`) + ` in (` + store.QuoteLiterals(standingKinds) + `)
		)`
}

// StaleSQL is the one test of a stale node (spec requirement r-proposed), true of the node of a
// standing kind whose kind and store id are the SQL kindExpr and idExpr: one whose part_of walk, up
// through every node of a standing kind as StandingIssueSQL walks it (standingWalkSQL), reaches a
// stale lens, the node itself among them. A lens is stale where it records a document's row
// (graphstore.AttributeArtifactID) and no row with that id stands at the address of the node it
// stands on - the document itself, or the document whose block it is, `<ref_key>#<block id>`: that
// row is gone, or another row stands at the address. So a lens on a removed document, the findings
// under it, the risks under it and every lens on one of those are stale, whatever build removed the
// document and whatever build made a row at its address since, since a row's id never moves and no
// build gives a new row an old one's. A lens on a retired document, on a deleted one, whose
// delete keeps its row, or on a block a version removed, is not stale: the row stands, so a lens
// on a deleted document stays live, with all that stands under it, through the delete and the
// restore. A lens that records no row - one on no document, or one the store holds from before
// the rule - is not stale either, and neither is a node of any other kind, whose walk stops at
// itself.
//
// Only the lens at the foot of the walk, the one that stands on no node of a standing kind, can
// record a row, so the test is of that one: the walk carries each node's child where the child is
// a lens, and the node it ends at names the lens beneath it (stale_foot.below). Each step reads
// the node's current part_of tuple through graph_tuples_current, the lens's recorded row is one
// probe of the graph_nodes primary key, and the row at its document's address one probe of the
// artifacts table's unique index on ref_key, so a lens on a document costs two tuple probes and two
// row probes, and a node deeper down one tuple probe more for each step. Both probes are written as
// subqueries of one row each - the lens's row as a lateral subquery that ends in `offset 0`, the
// address's row as a scalar one - so the planner keeps each a probe of its key rather than a join it
// may hash from a scan of every lens or every document, as it planned the two when they were joins.
// Every read of the lens, finding, risk and constraint kinds binds it through the kind's predicate
// (VisibleKind, VisibleKindRow, VisibleEnd, VisibleNode, VisibleRow), beside the state those reads
// hold to not gone, so a stale node answers as a gone one does: 404 NOT_FOUND by its address, as an
// address nobody holds answers, and in no list, chain or count.
func StaleSQL(kindExpr, idExpr string) string {
	foot := graphstore.AddressKindSQL(`stale_foot.kind`, `stale_foot.id`)
	below := walkColumn{name: `below`, start: `null::text`,
		step: `case when stale_walk.kind = '` + graphstore.KindLens + `' then stale_walk.id end`}
	return `exists (` + standingWalkSQL(`stale_walk`, kindExpr, idExpr, &below) + `
		select 1 from stale_walk stale_foot
		cross join lateral (
			select stale_lens.attributes->>'` + graphstore.AttributeArtifactID + `' as recorded
			from graph_nodes stale_lens
			where stale_lens.kind = '` + graphstore.KindLens + `' and stale_lens.id = stale_foot.below
			offset 0
		) stale_lens
		where ` + foot + ` not in (` + store.QuoteLiterals(standingKinds) + `)
		  and stale_lens.recorded is not null
		  and (select stale_row.id::text from artifacts stale_row
		       where stale_row.ref_key = split_part(stale_foot.id, '#', 1)) is distinct from stale_lens.recorded)`
}

func staleOfKindSQL(kindExpr, idExpr string) string {
	return `(case when ` + graphstore.AddressKindSQL(kindExpr, idExpr) + ` in (` + store.QuoteLiterals(standingKinds) + `)
		then ` + StaleSQL(kindExpr, idExpr) + ` else false end)`
}

// GoneOrStaleRow is whether the `graph_nodes` row a read holds aliased alias is one every read
// answers as gone: its state is gone, or it is a stale node of a standing kind (staleOfKindSQL,
// which reads nothing for a row of any other kind). The predicate of a gone row a reader may see
// binds it (VisibleGoneRow), and so does a write's test of whether it writes on a gone node (api's
// storedGone).
func GoneOrStaleRow(alias string) string {
	return `(` + alias + `.state = '` + graphstore.StateGone + `' or ` + staleOfKindSQL(alias+`.kind`, alias+`.id`) + `)`
}

func notStaleOfLiteralKind(kind, address string) string {
	if !slices.Contains(standingKinds, kind) {
		return "true"
	}
	return `not ` + StaleSQL(`'`+StoredKindOf(kind)+`'`, address)
}

// CurrentFarEndSQL is the read of the far end of the current tuple of kind out of the node whose
// kind and id, as the store keys them, are the SQL fromKind and fromID, for a relation that holds
// one far end at a time - a node's part_of, its authored_by - as the subquery of a lateral join:
// the newest tuple to each far end, kept while it asserts (graphstore.CurrentTupleRead), and of
// those the first by far end where the store holds several. It answers the far end's to_kind and
// to_id.
func CurrentFarEndSQL(fromKind, fromID, kind string) string {
	return `select newest.to_kind, newest.to_id from (
					` + graphstore.CurrentTupleRead(`t.to_kind, t.to_id`, `t.to_kind, t.to_id, t.seq, t.asserted`,
		`t.from_kind = `+fromKind+` and t.from_id = `+fromID+` and t.kind = '`+kind+`'
						and t.to_kind <> '`+graphstore.KindValue+`'`) + `
				) newest
				where newest.asserted
				order by newest.to_kind, newest.to_id
				limit 1`
}

func issueOfSQL(kindExpr, idExpr string, documentIssue func(address string) string) string {
	owner := `split_part(` + idExpr + `, '#', 1)`
	var items, blocks strings.Builder
	for _, item := range itemKinds {
		tables, _ := item.tables()
		items.WriteString(` when '` + string(item) + `' then (select owner_item.issue_key from ` + tables.items +
			` owner_item where owner_item.id::text = ` + idExpr + `)`)
		blocks.WriteString(` when ` + owner + ` like '` + string(item) + `/%' then (select owner_item.issue_key from ` + tables.items +
			` owner_item where owner_item.id::text = split_part(` + owner + `, '/', 2))`)
	}
	return `(case ` + kindExpr + `
			when '` + graphstore.KindIssue + `' then ` + idExpr + `
			when '` + graphstore.KindArtifact + `' then ` + documentIssue(idExpr) + `
			when '` + ResultNodeKind + `' then (select owner_result.check_issue_key from check_results owner_result where owner_result.id::text = ` + idExpr + `)` +
		items.String() + `
			else case when ` + kindExpr + ` in ` + blockNodeKinds + ` then case` + blocks.String() + `
				else ` + documentIssue(owner) + ` end end
		end)`
}

func documentIssueSQL(address string) string {
	return `(select owner_document.issue_key from artifacts owner_document where owner_document.ref_key = ` + address + `)`
}

func spelledDocumentIssueSQL(address string) string {
	return `(select case when owner_document.id is null then split_part(addressed.ref_key, '/', 1) else owner_document.issue_key end
				from (select ` + address + ` as ref_key) addressed
				left join artifacts owner_document on owner_document.ref_key = addressed.ref_key)`
}

var standingText = map[string]func(alias, param string) string{
	graphstore.KindLens: func(alias, param string) string {
		return `coalesce(nullif(` + alias + `.attributes->>'` + graphstore.AttributeVerdict + `', ''), (
			` + LensKindSQL(alias, `kind_node.attributes->>'`+graphstore.AttributeWords+`'`, param) + `), '')`
	},
	graphstore.KindLensBlock: func(alias, _ string) string { return FindingTextSQL(alias) },
	graphstore.KindRisk: func(alias, _ string) string {
		return `coalesce(` + alias + `.attributes->>'` + graphstore.AttributeHeading + `', '')`
	},
	graphstore.KindConstraint: func(alias, _ string) string {
		return `coalesce(` + alias + `.attributes->>'` + graphstore.AttributeStandard + `', ` +
			alias + `.attributes->>'` + graphstore.AttributeMeasurement + `', '')`
	},
}

// FindingTextSQL is the text of the finding whose graph_nodes row alias names: the newest value of
// its `text` tuple (graphstore.AttributeText), a value tuple of its block node and no attribute of
// its row, and the empty string where that tuple was retracted or the finding holds none. It is
// the one reading of a finding's text, which every read of one takes (standingText) and the
// background display tree fill takes too (texttreefill), so the fill stores the tree of the text
// the reads answer.
func FindingTextSQL(alias string) string {
	return `coalesce((
			select case when said.asserted then said.to_id end
			from graph_tuples said
			where said.from_kind = ` + alias + `.kind and said.from_id = ` + alias + `.id
				and said.kind = '` + graphstore.AttributeText + `' and said.to_kind = '` + graphstore.KindValue + `'
			order by said.seq desc
			limit 1), '')`
}

// LensKindSQL is the read of the kind of the lens whose graph_nodes row alias names, for the
// reader bound at param: the lens_kind node its current has_kind tuple names, where the store
// holds that node, not gone, and the reader may see it through its kind's predicate, the first by
// id where the lens names several. It answers columns, written over that node's row, kind_node,
// as a scalar subquery or a lateral join reads it. Every read of a lens's kind is this one - the
// lens read's kind of each lens, and a lens's text where it holds no verdict (standingText) - so
// no two reads give one lens two kinds, or the words of a kind that is gone.
func LensKindSQL(alias, columns, param string) string {
	return `select ` + columns + `
			from (
				` + graphstore.CurrentTupleRead(`t.to_kind, t.to_id`, `t.to_kind, t.to_id, t.asserted`,
		`t.from_kind = `+alias+`.kind and t.from_id = `+alias+`.id and t.kind = '`+graphstore.TupleHasKind+`'
					and t.to_kind <> '`+graphstore.KindValue+`'`) + `
			) chosen
			join graph_nodes kind_node on kind_node.kind = chosen.to_kind and kind_node.id = chosen.to_id
			where chosen.asserted and chosen.to_kind = '` + graphstore.KindLensKind + `' and kind_node.state <> '` + graphstore.StateGone + `'
				and ` + VisibleKindRow(graphstore.KindLensKind, "kind_node", param) + `
			order by chosen.to_id
			limit 1`
}

// StandingTextSQL is the text of the node of a standing kind whose graph_nodes row alias names,
// for the reader bound at param, whichever of those kinds it is (standingText), read off the row's
// own kind and id (graphstore.AddressKindSQL), and null for a row of any other kind: what a read
// listing nodes of several kinds at once - a person's page - shows of each.
func StandingTextSQL(alias, param string) string {
	var cases strings.Builder
	for _, kind := range standingKinds {
		cases.WriteString(` when '` + kind + `' then ` + standingText[kind](alias, param))
	}
	return `(case ` + graphstore.AddressKindSQL(alias+`.kind`, alias+`.id`) + cases.String() + ` end)`
}

// StandingKinds is every kind of node that stands on another through its part_of tuple alone, as
// the graph addresses each (standingKinds): a constraint, a lens, a finding of a lens and a risk.
func StandingKinds() []string { return slices.Clone(standingKinds) }

// StoreRef is the `dispatch://` address of a node the store addresses by its own id alone - an
// interaction, a lens, a finding of a lens, a risk, a constraint, a kind of the lens catalogue -
// from its kind, as the graph addresses it, and its store id: `dispatch://<kind>/<id>`, and for a
// finding, whose id names its lens (graphstore.ParseFindingID), its lens's address with the block
// id as a document block's reference writes one (`dispatch://lens/<uuid>#b-<id>`).
func StoreRef(kind, id string) string {
	if kind == graphstore.KindLensBlock {
		lens, block, _ := graphstore.ParseFindingID(id)
		return BlockRef(StoreRef(graphstore.KindLens, lens), block)
	}
	return "dispatch://" + kind + "/" + id
}

func standingAddressKind(kind, id string) string {
	if kind != BlockNodeKind {
		return kind
	}
	if addressed := graphstore.AddressKind(kind, id); addressed != kind {
		return addressed
	}
	if item, _, _, ok := ParseItemBlockNode(id); ok {
		return item.BlockKind()
	}
	return kind
}

type placedNode struct {
	node                 resolvedNode
	parentKind, parentID string
	pinned               *model.NodeParent
	version              int
}

func pinnedParentSQL(kindExpr, idExpr string) string {
	block := `substr(` + idExpr + `, length(pinned_document.ref_key) + 2)`
	last := `(select max(last_version.number) from artifact_versions last_version where last_version.artifact_id = pinned_document.id)`
	var items strings.Builder
	for _, item := range revisedItemKinds() {
		tables, _ := item.tables()
		items.WriteString(`
		union all
		select null::uuid, null::text, null::text, null::text, null::text, null::text, null::boolean,
			pinned_item.issue_key, coalesce(pinned_issue.project_key, pinned_on.project_key, ''), coalesce(pinned_on.slug, ''),
			null::text, pinned_removal.revision - 1
		from ` + tables.blocks + ` pinned_item_block
		join ` + tables.items + ` pinned_item on pinned_item.id = pinned_item_block.` + tables.item + `
		left join issues pinned_issue on pinned_issue.key = pinned_item.issue_key
		left join artifacts pinned_on on pinned_on.id = pinned_item.artifact_id
		cross join lateral (
			select ` + itemRemovedAtSQL(tables, `pinned_item_block.`+tables.item, `pinned_item_block.block_id`) + ` as revision
		) pinned_removal
		where ` + kindExpr + ` in ('` + BlockNodeKind + `', '` + item.BlockKind() + `')
			and pinned_item_block.node_id = ` + idExpr + ` and pinned_item_block.position is null
			and pinned_removal.revision > 1`)
	}
	return `select pinned_document.id, pinned_document.issue_key, pinned_document.project_key, pinned_document.session_id,
			pinned_document.slug, pinned_document.kind, pinned_document.is_primary,
			null::text as item_issue_key, null::text as item_project, null::text as item_slug,
			case when ` + kindExpr + ` = '` + BlockNodeKind + `' then ` + block + ` end as block_id, pinned_at.version
		from artifacts pinned_document
		cross join lateral (
			select case
				when ` + kindExpr + ` = '` + graphstore.KindArtifact + `'
					or exists (select 1 from document_blocks held_block where held_block.node_id = ` + idExpr + `)
				then case when exists (select 1 from artifact_retirements r where r.artifact_id = pinned_document.id) then ` + last + ` end
				else ` + indexedBelowSQL("pinned_document.id", removedAtSQL("pinned_document.id", block)) + `
			end as version
		) pinned_at
		where ` + kindExpr + ` in ('` + graphstore.KindArtifact + `', '` + BlockNodeKind + `')
			and pinned_document.ref_key = case when ` + kindExpr + ` = '` + graphstore.KindArtifact + `' then ` + idExpr + `
				else split_part(` + idExpr + `, '#', 1) end
			and pinned_at.version is not null` + items.String()
}

func revisedItemKinds() []ItemKind {
	var revised []ItemKind
	for _, item := range itemKinds {
		if tables, _ := item.tables(); tables.revisions() {
			revised = append(revised, item)
		}
	}
	return revised
}

// PinnedKinds is every kind of node, as a part_of tuple names it, that pinnedParentSQL reads, and
// so PinnedParent can name at a version or a revision: a document and its block, and the block of
// each item kind whose revisions are recorded (revisedItemKinds). For a node of any other kind
// PinnedParent answers nil.
func PinnedKinds() []string {
	kinds := []string{graphstore.KindArtifact, BlockNodeKind}
	for _, item := range revisedItemKinds() {
		kinds = append(kinds, item.BlockKind())
	}
	return kinds
}

func pinnedParentColumns(alias string) string {
	return documentColumns(alias) + `, ` + alias + `.item_issue_key, ` + alias + `.item_project, ` + alias + `.item_slug, ` +
		alias + `.block_id, ` + alias + `.version`
}

type pinnedParent struct {
	document                         documentParent
	itemIssue, itemProject, itemSlug *string
	block                            *string
	version                          *int
}

func (p *pinnedParent) targets() []any {
	return append(p.document.targets(), &p.itemIssue, &p.itemProject, &p.itemSlug, &p.block, &p.version)
}

func (p pinnedParent) parent(nodeID string) (*model.NodeParent, int) {
	if p.version == nil {
		return nil, 0
	}
	named := p.document.parent()
	switch {
	case p.itemProject != nil && p.itemSlug != nil:
		named = itemBlockParent(p.itemIssue, *p.itemProject, *p.itemSlug, nodeID)
	case named == nil:
		return nil, 0
	case p.block != nil:
		named = &model.NodeParent{Kind: BlockNodeKind, ID: nodeID, Ref: BlockRef(named.Ref, *p.block)}
	}
	if named.Ref != "" {
		named.Ref += "@v" + strconv.Itoa(*p.version)
	}
	return named, *p.version
}

// PinnedParent is the node of kind and id, as a part_of tuple names it, as a lens standing on it
// names it where a version, a retirement or a revision took it out of its issue
// (pinnedParentSQL), its address pinned to the version of its document or the revision of its
// item that last held it, and nil for any other node. The lens read names each lens on such a node
// by it, so the address a lens's on answers is the one the read of the node answers, and is the
// parent loadReasoningNodes names. It reads no predicate: its caller has read the node through
// one.
func PinnedParent(ctx context.Context, q store.Queryer, kind, id string) (*model.NodeParent, error) {
	var pinned pinnedParent
	err := q.QueryRow(ctx, `select `+pinnedParentColumns("pinned")+` from (`+pinnedParentSQL(`$1::text`, `$2::text`)+`) pinned`,
		kind, id).Scan(pinned.targets()...)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read the version a lens on %s %s names it at: %w", kind, id, err)
	}
	parent, _ := pinned.parent(id)
	return parent, nil
}

func loadReasoningNodes(ctx context.Context, q store.Queryer, who model.Actor, kind string, _ bool, ids []string, nodes map[[2]string]resolvedNode) error {
	rows, err := q.Query(ctx, `
		select held.id, held.made_by, held.made_at, state, visibility, held.project_key, `+standingText[kind]("held", "$4")+`,
		       case when placed_parent.state_held is distinct from $3 or pinned.version is not null then placed.to_kind end,
		       case when placed_parent.state_held is distinct from $3 or pinned.version is not null then placed.to_id end,
		       `+StandingIssueSQL(`placed.to_kind`, `placed.to_id`)+`, `+pinnedParentColumns("pinned")+`
		from graph_nodes held
		left join lateral (
			`+CurrentFarEndSQL(`held.kind`, `held.id`, graphstore.TuplePartOf)+`
		) placed on true
		left join lateral (
			select parent_row.state as state_held from graph_nodes parent_row
			where parent_row.kind = `+storedKindSQL(`placed.to_kind`)+` and parent_row.id = placed.to_id
			offset 0
		) placed_parent on true
		left join lateral (
			`+pinnedParentSQL(`placed.to_kind`, `placed.to_id`)+`
		) pinned on true
		where `+heldNodesWhere(kind),
		StoredKindOf(kind), ids, graphstore.StateGone, VisibilityArg(who))
	if err != nil {
		return fmt.Errorf("load %s nodes: %w", kind, err)
	}
	var placed []placedNode
	for rows.Next() {
		node := model.GraphNode{Kind: kind}
		var madeBy []byte
		var madeAt time.Time
		var project, parentKind, parentID *string
		var body string
		var pinned pinnedParent
		if err := rows.Scan(append([]any{&node.ID, &madeBy, &madeAt, &node.State, &node.Visibility, &project, &body,
			&parentKind, &parentID, &node.IssueKey}, pinned.targets()...)...); err != nil {
			rows.Close()
			return fmt.Errorf("scan %s node: %w", kind, err)
		}
		node.Ref = StoreRef(kind, node.ID)
		if project != nil {
			node.Project = *project
		}
		if kind == graphstore.KindLensBlock {
			_, node.BlockID, _ = graphstore.ParseFindingID(node.ID)
		}
		if err := setMadeAndChanged(&node, madeBy, madeAt, nil, nil, storedActors); err != nil {
			rows.Close()
			return err
		}
		one := placedNode{node: resolvedNode{GraphNode: node, text: body}}
		if parentKind != nil && parentID != nil {
			one.parentKind, one.parentID = standingAddressKind(*parentKind, *parentID), *parentID
			one.pinned, one.version = pinned.parent(*parentID)
		}
		placed = append(placed, one)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return fmt.Errorf("load %s nodes: %w", kind, err)
	}
	return placeReasoningNodes(ctx, q, who, placed, nodes)
}

func heldNodesWhere(kind string) string {
	where := `held.kind = $1 and held.id = any($2) and held.state <> $3`
	if kind == graphstore.KindLensBlock {
		where += ` and ` + graphstore.FindingIDSQL("held.id")
	}
	return where + ` and ` + VisibleKindRow(kind, "held", "$4")
}

func placeReasoningNodes(ctx context.Context, q store.Queryer, who model.Actor, placed []placedNode, nodes map[[2]string]resolvedNode) error {
	var lookups []edgeRow
	for _, one := range placed {
		if one.parentKind != "" && one.pinned == nil && !slices.Contains(standingKinds, one.parentKind) {
			lookups = append(lookups, edgeRow{otherKind: one.parentKind, otherID: one.parentID})
		}
	}
	var parents map[[2]string]resolvedNode
	if len(lookups) > 0 {
		var err error
		if parents, err = resolveNodes(ctx, q, who, true, lookups); err != nil {
			return err
		}
	}
	for _, one := range placed {
		node := one.node
		switch {
		case one.parentKind == "":
		case one.pinned != nil:
			node.Parent, node.ParentVersion = one.pinned, &one.version
		case slices.Contains(standingKinds, one.parentKind):
			node.Parent = &model.NodeParent{Kind: one.parentKind, ID: one.parentID, Ref: StoreRef(one.parentKind, one.parentID)}
		default:
			if parent, found := parents[[2]string{one.parentKind, one.parentID}]; found {
				node.Parent = &model.NodeParent{Kind: parent.Kind, ID: parent.ID, Ref: parent.Ref}
			}
		}
		nodes[[2]string{node.Kind, node.ID}] = node
	}
	return nil
}
