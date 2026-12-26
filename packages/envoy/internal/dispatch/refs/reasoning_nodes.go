package refs

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var standingKinds []string

func init() { standingKinds = slices.Sorted(maps.Keys(standingText)) }

func StandingIssueSQL(kindExpr, idExpr string) string {
	return standingIssueSQL(kindExpr, idExpr, documentIssueSQL, nil)
}

func GoneStandingIssueSQL(kindExpr, idExpr string) string {
	return standingIssueSQL(kindExpr, idExpr, spelledDocumentIssueSQL, nil)
}

func standingIssueSQL(kindExpr, idExpr string, documentIssue func(address string) string, reader *placementReader) string {
	return `(` + standingWalkSQL(`standing`, kindExpr, idExpr, nil, reader) + `
		` + standingFootIssueSQL(documentIssue, reader) + `)`
}

func standingFootIssueSQL(documentIssue func(address string) string, reader *placementReader) string {
	address := graphstore.AddressKindSQL(`standing.kind`, `standing.id`)
	return `select ` + issueOfSQL(`standing.kind`, `standing.id`, documentIssue, reader) + `
		from standing
		where ` + address + ` not in (` + store.QuoteLiterals(standingKinds) + `)
		limit 1`
}

func standingTiesSQL(kindExpr, idExpr string, reader *placementReader) string {
	return standingWalkSQL(`standing`, kindExpr, idExpr, nil, reader) + `
		select (` + standingFootIssueSQL(documentIssueSQL, reader) + `) as standing_issue,
			array_agg(walked.kind) filter (where walked.id is not null) as tie_kinds,
			array_agg(walked.id) filter (where walked.id is not null) as tie_ids
		from standing walked`
}

func StandingDocumentSQL(kindExpr, idExpr string) string {
	address := graphstore.AddressKindSQL(`standing_document.kind`, `standing_document.id`)
	return `(` + standingWalkSQL(`standing_document`, kindExpr, idExpr, nil, nil) + `
		select case ` + address + `
			when '` + graphstore.KindArtifact + `' then standing_document.id
			when '` + BlockNodeKind + `' then split_part(standing_document.id, '#', 1)
		end
		from standing_document
		where ` + address + ` not in (` + store.QuoteLiterals(standingKinds) + `)
		limit 1)`
}

type walkColumn struct{ name, start, step string }

func standingWalkSQL(name, kindExpr, idExpr string, carried *walkColumn, reader *placementReader) string {
	columns, start, step := `kind, id`, ``, ``
	if carried != nil {
		columns, start, step = columns+`, `+carried.name, `, `+carried.start, `, `+carried.step
	}
	readable := ``
	if reader != nil {
		readable = ` and ` + VisibleEnd(AnyKind, name+`.kind`, name+`.id`, true, reader.seen)
		if reader.viewer != nil {
			readable += ` and ` + sourceReadable(graphstore.AddressKindSQL(name+`.kind`, name+`.id`), name+`.id`, reader.seen, true, reader.viewer)
		}
	}
	return `with recursive ` + name + ` (` + columns + `) as (
			select (` + kindExpr + `)::text, (` + idExpr + `)::text` + start + `
			union
			select placed.to_kind, placed.to_id` + step + `
			from ` + name + `
			cross join lateral (
				` + CurrentFarEndSQL(storedKindSQL(name+`.kind`), name+`.id`, graphstore.TuplePartOf) + `
			) placed
			where ` + graphstore.AddressKindSQL(name+`.kind`, name+`.id`) + ` in (` + store.QuoteLiterals(standingKinds) + `)` + readable + `
		)`
}

func StaleSQL(kindExpr, idExpr string) string {
	foot := graphstore.AddressKindSQL(`stale_foot.kind`, `stale_foot.id`)
	below := walkColumn{name: `below`, start: `null::text`,
		step: `case when stale_walk.kind = '` + graphstore.KindLens + `' then stale_walk.id end`}
	return `exists (` + standingWalkSQL(`stale_walk`, kindExpr, idExpr, &below, nil) + `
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

func issueOfSQL(kindExpr, idExpr string, documentIssue func(address string) string, reader *placementReader) string {
	owner := `split_part(` + idExpr + `, '#', 1)`
	if reader != nil {
		documentIssue = reader.documentIssue
	}
	var items, blocks strings.Builder
	for _, item := range itemKinds {
		tables, _ := item.tables()
		owners, readable := "", ""
		if reader != nil {
			var rule string
			owners, rule = itemRule(item, "owner_item", reader.seen, reader.viewer)
			readable = ` and ` + rule
		}
		items.WriteString(` when '` + string(item) + `' then (select owner_item.issue_key from ` + tables.items +
			` owner_item` + owners + ` where owner_item.id::text = ` + idExpr + readable + `)`)
		blocks.WriteString(` when ` + owner + ` like '` + string(item) + `/%' then (select owner_item.issue_key from ` + tables.items +
			` owner_item` + owners + ` where owner_item.id::text = split_part(` + owner + `, '/', 2)` + readable + `)`)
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

type placementReader struct {
	seen          string
	viewer        func() string
	riskPlacement string
}

func (r *placementReader) riskBlock(kindExpr, idExpr string) string {
	if r == nil || r.riskPlacement == "" {
		return `false`
	}
	return `(` + r.riskPlacement + ` and ` + documentBlockAddress(kindExpr, idExpr) + `)`
}

func (r *placementReader) parentHeld(kindExpr, idExpr string) string {
	if r.riskPlacement == "" {
		return tiedParentHeld(kindExpr, idExpr, r.seen, r.viewer)
	}
	return `(case when ` + r.riskBlock(kindExpr, idExpr) + ` then ` +
		unhiddenKind(BlockNodeKind, idExpr, r.seen) + ` and ` + placedBlockReadable(idExpr, r.seen, r.viewer) + `
		else ` + tiedParentHeld(kindExpr, idExpr, r.seen, r.viewer) + ` end)`
}

func (r *placementReader) documentIssue(address string) string {
	return `(select owner_document.issue_key from artifacts owner_document where owner_document.ref_key = ` + address + `
		and ` + documentReadable("owner_document", r.seen, r.viewer) + `)`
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

func addressedKindSQL(kindExpr, idExpr string) string {
	var items strings.Builder
	for _, item := range itemKinds {
		items.WriteString(`
			when ` + idExpr + ` like '` + string(item) + `/%#%' then '` + item.BlockKind() + `'`)
	}
	return `(case when ` + kindExpr + ` <> '` + BlockNodeKind + `' then ` + kindExpr + `
			when ` + graphstore.FindingIDSQL(idExpr) + ` then '` + graphstore.KindLensBlock + `'` + items.String() + `
			else ` + kindExpr + ` end)`
}

var tiedParentKinds = sync.OnceValue(func() []string {
	return slices.DeleteFunc(slices.Clone(nodeKinds), func(kind string) bool { return slices.Contains(standingKinds, kind) })
})

func tiedParentHeld(kindExpr, idExpr, seen string, viewer func() string) string {
	addressed := addressedKindSQL(kindExpr, idExpr)
	return `(` + addressed + ` in (` + store.QuoteLiterals(standingKinds) + `) or ` +
		nameReadable(tiedParentKinds(), addressed, idExpr, seen, true, viewer) + `)`
}

func standingTies(kinds, ids []string) []nodeName {
	if len(ids) == 0 {
		return nil
	}
	ties := make([]nodeName, len(ids))
	for index, id := range ids {
		ties[index] = nodeName{standingAddressKind(kinds[index], id), id}
	}
	return ties
}

type placedNode struct {
	node                 resolvedNode
	parentKind, parentID string
	pinned               *model.NodeParent
	version              int
}

func removedBlockPinSQL(document, block string) string {
	return indexedBelowSQL(document, removedAtSQL(document, block))
}

func pinnedParentSQL(kindExpr, idExpr string, reader *placementReader) string {
	held, pinnedReadable := "", ""
	heldAt := `held_block.node_id = ` + idExpr
	if reader != nil {
		held = ` and ` + documentBlockReadable("held_block", reader.seen, reader.viewer)
		pinnedReadable = `
			and ` + documentReadable("pinned_document", reader.seen, reader.viewer)
		if reader.riskPlacement != "" {
			riskBlock := reader.riskBlock(kindExpr, idExpr)
			heldAt = `(case when ` + riskBlock + ` then ` + blockHeldAt("held_block", idExpr) + ` else ` + heldAt + ` end)`
			pinnedReadable += `
			and (not ` + riskBlock + ` or ` + unhiddenKind(BlockNodeKind, idExpr, reader.seen) + `)`
		}
	}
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
					or exists (select 1 from document_blocks held_block where ` + heldAt + held + `)
				then case when exists (select 1 from artifact_retirements r where r.artifact_id = pinned_document.id) then ` + last + ` end
				else ` + removedBlockPinSQL("pinned_document.id", block) + `
			end as version
		) pinned_at
		where ` + kindExpr + ` in ('` + graphstore.KindArtifact + `', '` + BlockNodeKind + `')
			and pinned_document.ref_key = case when ` + kindExpr + ` = '` + graphstore.KindArtifact + `' then ` + idExpr + `
				else split_part(` + idExpr + `, '#', 1) end
			and pinned_at.version is not null` + pinnedReadable + items.String()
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
	err := q.QueryRow(ctx, `select `+pinnedParentColumns("pinned")+` from (`+pinnedParentSQL(`$1::text`, `$2::text`, nil)+`) pinned`,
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

var _ = declareNodeKind(graphstore.KindLens, authoredKind(loadReasoningNodes).
	asSource(referencedByStoreNodeTest(graphstore.KindLens), storeSourceReadable(graphstore.KindLens)))
var _ = declareNodeKind(graphstore.KindLensBlock, authoredKind(loadReasoningNodes).storedAsBlock().
	asSource(referencedByStoreNodeTest(graphstore.KindLensBlock), storeSourceReadable(graphstore.KindLensBlock)))
var _ = declareNodeKind(graphstore.KindRisk, authoredKind(loadReasoningNodes).
	asSource(referencedByStoreNodeTest(graphstore.KindRisk), storeSourceReadable(graphstore.KindRisk)))

var placedReasoningKinds = []string{graphstore.KindLens, graphstore.KindLensBlock, graphstore.KindRisk}

func loadReasoningNodes(ctx context.Context, q store.Queryer, who model.Actor, kind string, _ bool, _ nodeScopes, ids []string, nodes map[[2]string]resolvedNode) error {
	return loadPlacedReasoningNodes(ctx, q, who, kind, ids, nil, nil, nodes)
}

func placementJoins(alias string, reader *placementReader) string {
	return `left join lateral (
			` + CurrentFarEndSQL(alias+`.kind`, alias+`.id`, graphstore.TuplePartOf) + `
		) placed on true
		left join lateral (
			select parent_row.state as state_held from graph_nodes parent_row
			where parent_row.kind = ` + storedKindSQL(`placed.to_kind`) + ` and parent_row.id = placed.to_id
			offset 0
		) placed_parent on true
		left join lateral (
			` + pinnedParentSQL(`placed.to_kind`, `placed.to_id`, reader) + `
		) pinned on true`
}

func placementKept(gone string) string {
	return `placed_parent.state_held is distinct from ` + gone + ` or pinned.version is not null`
}

func placedOnBlock(gone string) string {
	return `(pinned.version is null and (` + placementKept(gone) + `) and ` + documentBlockAddress(`placed.to_kind`, `placed.to_id`) + `)`
}

func loadPlacedReasoningNodes(ctx context.Context, q store.Queryer, who model.Actor, kind string, ids []string, placement *placedParents, reader *model.Viewer, nodes map[[2]string]resolvedNode) error {
	args := []any{StoredKindOf(kind), ids, graphstore.StateGone, VisibilityArg(who)}
	viewer, err := readerArgument(binder(&args), who)
	if err != nil {
		return err
	}
	placing := &placementReader{seen: "$4", viewer: viewer}
	if kind == graphstore.KindRisk {
		placing.riskPlacement = `true`
	}
	readable := heldAccessFor(viewer, kind, "held.id", "$4", false)
	rows, err := q.Query(ctx, `
		select held.id, held.made_by, held.made_at, state, visibility, held.project_key, `+standingText[kind]("held", "$4")+`,
		       case when placed_kept.kept then placed.to_kind end,
		       case when placed_kept.kept then placed.to_id end,
		       standing_ties.standing_issue, standing_ties.tie_kinds, standing_ties.tie_ids,
		       coalesce(`+placing.riskBlock(`placed.to_kind`, `placed.to_id`)+`, false), `+pinnedParentColumns("pinned")+`
		from graph_nodes held
		`+placementJoins("held", placing)+`
		cross join lateral (
			select pinned.version is not null
				or (placed_parent.state_held is distinct from $3 and `+placing.parentHeld(`placed.to_kind`, `placed.to_id`)+`) as kept
			offset 0
		) placed_kept
		left join lateral (
			`+standingTiesSQL(`placed.to_kind`, `placed.to_id`, placing)+`
		) standing_ties on true
		where `+heldNodesWhere(kind)+readable, args...)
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
		var tieKinds, tieIDs []string
		var riskBlockPlacement bool
		var pinned pinnedParent
		if err := rows.Scan(append([]any{&node.ID, &madeBy, &madeAt, &node.State, &node.Visibility, &project, &body,
			&parentKind, &parentID, &node.IssueKey, &tieKinds, &tieIDs, &riskBlockPlacement}, pinned.targets()...)...); err != nil {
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
		one := placedNode{node: resolvedNode{GraphNode: node, text: body, keyTies: standingTies(tieKinds, tieIDs), riskBlockPlacement: riskBlockPlacement}}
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
	return placeReasoningNodes(ctx, q, who, kind, placed, placement, reader, nodes)
}

func heldNodesWhere(kind string) string {
	where := `held.kind = $1 and held.id = any($2) and held.state <> $3`
	if kind == graphstore.KindLensBlock {
		where += ` and ` + graphstore.FindingIDSQL("held.id")
	}
	return where + ` and ` + VisibleKindRow(kind, "held", "$4")
}

func placeReasoningNodes(ctx context.Context, q store.Queryer, who model.Actor, kind string, placed []placedNode, placement *placedParents, reader *model.Viewer, nodes map[[2]string]resolvedNode) error {
	var lookups []edgeRow
	for _, one := range placed {
		if one.parentKind == "" || one.pinned != nil || slices.Contains(standingKinds, one.parentKind) {
			continue
		}
		if placement != nil && one.parentKind == BlockNodeKind && !slices.Contains(*placement, one.parentID) {
			continue
		}
		lookups = append(lookups, edgeRow{otherKind: one.parentKind, otherID: one.parentID})
	}
	var parents map[[2]string]resolvedNode
	if len(lookups) > 0 {
		registry := nodeRegistry
		if placement != nil || reader != nil || kind == graphstore.KindRisk {
			scope := &listScope{viewer: reader, riskPlacement: kind == graphstore.KindRisk}
			if placement != nil {
				blocks := placement.blocks()
				scope.moved = &blocks
			}
			registry = scope.registry()
		}
		var err error
		if parents, err = loadNodes(ctx, q, who, true, noScopes, lookups, registry); err != nil {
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

func readPlacedParents(ctx context.Context, q store.Queryer, who model.Actor, viewer model.Viewer, issue string, keys []inEdgeKey, kinds []string) (map[string]placedParents, error) {
	query := Query{Direction: "in", Kind: "issue", ID: issue, onlyEdges: keys, viewer: &viewer}
	rows, args, seen, reader, err := edgeRowsStatement(who, query)
	if err != nil {
		return nil, err
	}
	placing := &placementReader{seen: seen, viewer: reader}
	if slices.Contains(kinds, graphstore.KindRisk) {
		placing.riskPlacement = `e.other_kind = '` + graphstore.KindRisk + `'`
	}
	statement := `select e.other_kind, array_agg(distinct placed.to_id)
		from (` + rows + `) as e
		join graph_nodes held on held.kind = ` + storedKindSQL(`e.other_kind`) + ` and held.id = e.other_id
		` + placementJoins("held", placing) + `
		where e.other_kind in (` + store.QuoteLiterals(kinds) + `) and held.state <> '` + graphstore.StateGone + `'
			and ` + VisibleRow("held", seen) + ` and ` + placedOnBlock(`'`+graphstore.StateGone+`'`) + `
			and ` + placing.parentHeld(`placed.to_kind`, `placed.to_id`) + `
		group by e.other_kind`
	scanned, err := q.Query(ctx, statement, plannedWithValues(args)...)
	if err != nil {
		return nil, fmt.Errorf("read the placements of %s's reasoning nodes for %s: %w", issue, who.ID, err)
	}
	defer scanned.Close()
	placed := make(map[string]placedParents, len(kinds))
	for _, kind := range kinds {
		placed[kind] = nil
	}
	for scanned.Next() {
		var kind string
		var parents []string
		if err := scanned.Scan(&kind, &parents); err != nil {
			return nil, fmt.Errorf("scan the placements of %s's reasoning nodes: %w", issue, err)
		}
		placed[kind] = parents
	}
	if err := scanned.Err(); err != nil {
		return nil, fmt.Errorf("read the placements of %s's reasoning nodes for %s: %w", issue, who.ID, err)
	}
	return placed, nil
}
