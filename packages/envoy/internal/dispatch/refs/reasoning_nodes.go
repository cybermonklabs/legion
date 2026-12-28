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

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var standingKinds []string

func init() { standingKinds = slices.Sorted(maps.Keys(standingText)) }

// StandingIssueSQL is the issue the node at kindExpr and idExpr stands under, or null where it
// stands on a check result that the reader may not read. viewerParam binds ViewerArg's answer.
func StandingIssueSQL(kindExpr, idExpr, viewerParam string) string {
	return standingIssueSQL(kindExpr, idExpr, documentIssueSQL, func() string { return viewerParam })
}

// GoneStandingIssueSQL is StandingIssueSQL for a node that is gone: a document that is gone too
// answers the issue its address spells.
func GoneStandingIssueSQL(kindExpr, idExpr, viewerParam string) string {
	return standingIssueSQL(kindExpr, idExpr, spelledDocumentIssueSQL, func() string { return viewerParam })
}

func standingIssueSQL(kindExpr, idExpr string, documentIssue func(address string) string, viewer func() string) string {
	address := graphstore.AddressKindSQL(`standing.kind`, `standing.id`)
	return `(` + standingWalkSQL(`standing`, kindExpr, idExpr, nil) + `
		select ` + issueOfSQL(`standing.kind`, `standing.id`, documentIssue, viewer) + `
		from standing
		where ` + address + ` not in (` + store.QuoteLiterals(standingKinds) + `)
		limit 1)`
}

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
		  and (select stale_row.id::text
		       from (select split_part(stale_foot.id, '#', 1) as ref_key offset 0) stale_key
		       join artifacts stale_row on stale_row.ref_key = stale_key.ref_key) is distinct from stale_lens.recorded)`
}

func staleOfKindSQL(kindExpr, idExpr string) string {
	return `(case when ` + graphstore.AddressKindSQL(kindExpr, idExpr) + ` in (` + store.QuoteLiterals(standingKinds) + `)
		then ` + StaleSQL(kindExpr, idExpr) + ` else false end)`
}

func GoneOrStaleRow(alias string) string {
	return `(` + alias + `.state = '` + graphstore.StateGone + `' or ` + staleOfKindSQL(alias+`.kind`, alias+`.id`) + `)`
}

func notStaleOfLiteralKind(kind, address string) string {
	if !slices.Contains(standingKinds, kind) {
		return "true"
	}
	return `not ` + StaleSQL(`'`+StoredKindOf(kind)+`'`, address)
}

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

<<<<<<< 030a732c870940460bf332a19f036df67f7bf48a
func issueOfSQL(kindExpr, idExpr string, documentIssue func(address string) string) string {
	uuidIssue := func(table, column, address string) string {
		return `(select owner_item.` + column + ` from (
			select ` + store.CanonicalUUID("raw.address") + ` as id
			from (select (` + address + `)::text as address offset 0) raw offset 0
		) owner_key
			join ` + table + ` owner_item on owner_item.id = owner_key.id)`
=======
func issueOfSQL(kindExpr, idExpr string, documentIssue func(address string) string, viewer func() string) string {
	owner := `split_part(` + idExpr + `, '#', 1)`
	ownerOf := func(issue, table, id, readable string) string {
		return `(select owner_item.` + issue + ` from (select ` + store.CanonicalUUID(id) + ` as id offset 0) owner_address
				join ` + table + ` owner_item on owner_item.id = owner_address.id` + readable + `)`
	}
	resultRead := ""
	if viewer != nil {
		resultRead = ` and ` + access.ResultClause("owner_item", viewer())
>>>>>>> 8755107a1ac37a2b25ead0a2c8a5f29127a73597
	}
	owner := `split_part(` + idExpr + `, '#', 1)`
	var items, blocks strings.Builder
	for _, item := range itemKinds {
		tables, _ := item.tables()
<<<<<<< 030a732c870940460bf332a19f036df67f7bf48a
		items.WriteString(` when '` + string(item) + `' then ` + uuidIssue(tables.items, "issue_key", idExpr))
		blocks.WriteString(` when ` + owner + ` like '` + string(item) + `/%' then ` +
			uuidIssue(tables.items, "issue_key", `split_part(`+owner+`, '/', 2)`))
=======
		items.WriteString(` when '` + string(item) + `' then ` + ownerOf(`issue_key`, tables.items, idExpr, ""))
		blocks.WriteString(` when ` + owner + ` like '` + string(item) + `/%' then ` +
			ownerOf(`issue_key`, tables.items, `split_part(`+owner+`, '/', 2)`, ""))
>>>>>>> 8755107a1ac37a2b25ead0a2c8a5f29127a73597
	}
	return `(case ` + kindExpr + `
			when '` + graphstore.KindIssue + `' then ` + idExpr + `
			when '` + graphstore.KindArtifact + `' then ` + documentIssue(idExpr) + `
<<<<<<< 030a732c870940460bf332a19f036df67f7bf48a
			when '` + ResultNodeKind + `' then ` + uuidIssue("check_results", "check_issue_key", idExpr) +
=======
			when '` + ResultNodeKind + `' then ` + ownerOf(`check_issue_key`, `check_results`, idExpr, resultRead) +
>>>>>>> 8755107a1ac37a2b25ead0a2c8a5f29127a73597
		items.String() + `
			else case when ` + kindExpr + ` in ` + blockNodeKinds + ` then case` + blocks.String() + `
				else ` + documentIssue(owner) + ` end end
		end)`
}

func documentIssueSQL(address string) string {
	return `(select owner_document.issue_key from (select (` + address + `)::text as ref_key offset 0) owner_key
		join artifacts owner_document on owner_document.ref_key = owner_key.ref_key)`
}

func spelledDocumentIssueSQL(address string) string {
	return `(select case when owner_document.id is null then split_part(addressed.ref_key, '/', 1) else owner_document.issue_key end
				from (select ` + address + ` as ref_key offset 0) addressed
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

func FindingTextSQL(alias string) string {
	return `coalesce((
			select case when said.asserted then said.to_id end
			from graph_tuples said
			where said.from_kind = ` + alias + `.kind and said.from_id = ` + alias + `.id
				and said.kind = '` + graphstore.AttributeText + `' and said.to_kind = '` + graphstore.KindValue + `'
			order by said.seq desc
			limit 1), '')`
}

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

func StandingTextSQL(alias, param string) string {
	var cases strings.Builder
	for _, kind := range standingKinds {
		cases.WriteString(` when '` + kind + `' then ` + standingText[kind](alias, param))
	}
	return `(case ` + graphstore.AddressKindSQL(alias+`.kind`, alias+`.id`) + cases.String() + ` end)`
}

func StandingKinds() []string { return slices.Clone(standingKinds) }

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
	node                  resolvedNode
	parentKind, parentID  string
	pinned                *model.NodeParent
	version               int
	parentSeen, issueSeen bool
}

func pinnedParentSQL(kindExpr, idExpr string) string {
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
			case when pinned_key.kind = '` + BlockNodeKind + `' then pinned_block.block_id end as block_id, pinned_at.version
		from (
			select case when ` + kindExpr + ` = '` + graphstore.KindArtifact + `' then ` + idExpr + `
				else split_part(` + idExpr + `, '#', 1) end as ref_key,
				(` + kindExpr + `)::text as kind, (` + idExpr + `)::text as id
			offset 0
		) pinned_key
		join artifacts pinned_document on pinned_document.ref_key = pinned_key.ref_key
		cross join lateral (
			select substr(pinned_key.id, length(pinned_document.ref_key) + 2) as block_id
			offset 0
		) pinned_block
		cross join lateral (
			select case
				when pinned_key.kind = '` + graphstore.KindArtifact + `'
					or exists (select 1 from document_blocks held_block where held_block.node_id = pinned_key.id)
				then case when exists (select 1 from artifact_retirements r where r.artifact_id = pinned_document.id) then ` + last + ` end
				else (select ` + indexedBelowSQL("pinned_document.id", "pinned_removed.version") + `
					from (select ` + removedAtSQL("pinned_document.id", "pinned_block.block_id") + ` as version offset 0) pinned_removed)
			end as version
		) pinned_at
		where pinned_key.kind in ('` + graphstore.KindArtifact + `', '` + BlockNodeKind + `')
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
		named = itemBlockParent(p.itemIssue, *p.itemProject, *p.itemSlug, nodeID, model.NamedDocument{})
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

var _ = declareNodeKind(graphstore.KindLens, authoredKind(loadReasoningNodes).withAccess(storeSourceReadable(graphstore.KindLens)))
var _ = declareNodeKind(graphstore.KindLensBlock, authoredKind(loadReasoningNodes).storedAsBlock().withAccess(storeSourceReadable(graphstore.KindLensBlock)))
var _ = declareNodeKind(graphstore.KindRisk, authoredKind(loadReasoningNodes).withAccess(storeSourceReadable(graphstore.KindRisk)))

func loadReasoningNodes(ctx context.Context, q store.Queryer, who model.Actor, kind string, _ bool, _ nodeScopes, ids []string, nodes map[[2]string]resolvedNode) error {
	kind = registeredKind(kind)
	args := []any{StoredKindOf(kind), ids, graphstore.StateGone, VisibilityArg(who)}
	viewer, err := readerArgument(binder(&args), who)
	if err != nil {
		return err
	}
	readable, issue := heldAccessFor(viewer, kind, "held.id", false), standingIssueSQL(`placed.to_kind`, `placed.to_id`, documentIssueSQL, viewer)
	rows, err := q.Query(ctx, `
		select held.id, held.made_by, held.made_at, state, visibility, held.project_key, `+standingText[kind]("held", "$4")+`,
		       case when placed_parent.state_held is distinct from $3 or pinned.version is not null then placed.to_kind end,
		       case when placed_parent.state_held is distinct from $3 or pinned.version is not null then placed.to_id end,
<<<<<<< 030a732c870940460bf332a19f036df67f7bf48a
		       placement_issue.issue_key, `+pinnedParentColumns("pinned")+`,
		       coalesce(`+VisibleNode("placed.to_kind", "placed.to_id", "$4")+`, false),
		       placement_issue.issue_key is null or `+VisibleKind("issue", "placement_issue.issue_key", "$4")+`
=======
		       `+issue+`, `+pinnedParentColumns("pinned")+`
>>>>>>> 8755107a1ac37a2b25ead0a2c8a5f29127a73597
		from graph_nodes held
		left join lateral (
			`+CurrentFarEndSQL(`held.kind`, `held.id`, graphstore.TuplePartOf)+`
		) placed on true
		left join lateral (
			select parent_row.state as state_held
			from (select `+storedKindSQL(`placed.to_kind`)+` as kind, placed.to_id as id offset 0) parent_key
			join graph_nodes parent_row on parent_row.kind = parent_key.kind and parent_row.id = parent_key.id
			offset 0
		) placed_parent on true
		left join lateral (
			`+pinnedParentSQL(`placed.to_kind`, `placed.to_id`)+`
		) pinned on true
<<<<<<< 030a732c870940460bf332a19f036df67f7bf48a
		left join lateral (
			select `+StandingIssueSQL(`placed.to_kind`, `placed.to_id`)+` as issue_key offset 0
		) placement_issue on true
		where `+heldNodesWhere(kind),
		StoredKindOf(kind), ids, graphstore.StateGone, VisibilityArg(who))
=======
		where `+heldNodesWhere(kind)+readable, args...)
>>>>>>> 8755107a1ac37a2b25ead0a2c8a5f29127a73597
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
		var parentSeen, issueSeen bool
		if err := rows.Scan(append([]any{&node.ID, &madeBy, &madeAt, &node.State, &node.Visibility, &project, &body,
			&parentKind, &parentID, &node.IssueKey}, append(pinned.targets(), &parentSeen, &issueSeen)...)...); err != nil {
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
		one := placedNode{node: resolvedNode{GraphNode: node, text: body}, parentSeen: parentSeen, issueSeen: issueSeen}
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
		if parents, err = resolveNodes(ctx, q, who, true, noScopes, lookups); err != nil {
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
		projectNodeParent(&node.GraphNode, one.parentSeen, one.issueSeen)
		nodes[[2]string{node.Kind, node.ID}] = node
	}
	return nil
}
