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

func issueOfSQL(kindExpr, idExpr string, documentIssue func(address string) string, viewer func() string) string {
	owner := `split_part(` + idExpr + `, '#', 1)`
	resultRead := ""
	if viewer != nil {
		resultRead = ` and ` + access.ResultClause("owner_result", viewer())
	}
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
			when '` + ResultNodeKind + `' then (select owner_result.check_issue_key from check_results owner_result where owner_result.id::text = ` + idExpr + resultRead + `)` +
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

func pinnedParentSQL(kindExpr, idExpr string, viewer func() string) string {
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
			and pinned_removal.revision > 1` + heldAccessFor(viewer, item.BlockKind(), "pinned_item_block.node_id", false))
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
			and pinned_at.version is not null` + documentAccess("pinned_document", viewer) + items.String()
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

func currentParentSQL(kindExpr, idExpr, credential string, results bool, viewer func() string) string {
	const noDocument = `null::uuid, null::text, null::text, null::text, null::text, null::text, null::boolean`
	const retired = `parent_retirement.retired is not null and parent_deletion.deleted_at is null and parent_document.issue_key is not null`
	arms := []string{
		`select null::uuid as id, null::text as issue_key, null::text as project_key, null::text as session_id, null::text as slug,
			null::text as kind, null::boolean as is_primary, null::text as node_issue_key, null::text as node_project,
			null::text as node_slug, null::text as block_id, '` + graphstore.KindIssue + `'::text as node_kind, parent_issue.key as node_id
		from issues parent_issue
		where ` + kindExpr + ` = '` + graphstore.KindIssue + `' and parent_issue.key = ` + idExpr + `
			and ` + VisibleKind(graphstore.KindIssue, "parent_issue.key", credential) + heldAccessFor(viewer, graphstore.KindIssue, "parent_issue.key", false),
		`select parent_document.id, parent_document.issue_key, parent_document.project_key, parent_document.session_id,
			parent_document.slug, parent_document.kind, parent_document.is_primary, null, null, null, null,
			case when ` + retired + ` then '` + graphstore.KindIssue + `' else '` + graphstore.KindArtifact + `' end,
			case when ` + retired + ` then parent_document.issue_key else parent_document.id::text end
		from artifacts parent_document
		left join lateral (
			select true as retired from artifact_retirements r where r.artifact_id = parent_document.id limit 1
		) parent_retirement on true
		left join lateral (
			select d.deleted_at from artifact_deletions d where d.artifact_id = parent_document.id limit 1
		) parent_deletion on true
		where ` + kindExpr + ` = '` + graphstore.KindArtifact + `' and parent_document.ref_key = ` + idExpr + `
			and ` + VisibleKind(graphstore.KindArtifact, "parent_document.ref_key", credential) + documentAccess("parent_document", viewer) + `
			and (not (` + retired + `) or ` + VisibleKind(graphstore.KindIssue, "parent_document.issue_key", credential) +
			heldAccessFor(viewer, graphstore.KindIssue, "parent_document.issue_key", false) + `)`,
		`select parent_document.id, parent_document.issue_key, parent_document.project_key, parent_document.session_id,
			parent_document.slug, parent_document.kind, parent_document.is_primary, null, null, null,
			parent_block.block_id, '` + BlockNodeKind + `', parent_block.node_id
		from document_blocks parent_block
		cross join lateral (
			select a.id, a.issue_key, a.project_key, a.session_id, a.slug, a.kind, a.is_primary from artifacts a
			where a.id = parent_block.artifact_id
				and not exists (select 1 from artifact_deletions deletion where deletion.artifact_id = a.id and deletion.deleted_at is not null)
			limit 1
		) parent_document
		where ` + kindExpr + ` = '` + BlockNodeKind + `' and parent_block.node_id = ` + idExpr + `
			and ` + VisibleKind(BlockNodeKind, "parent_block.node_id", credential) + documentAccess("parent_document", viewer),
	}
	for _, item := range []ItemKind{ItemAsk, ItemComment} {
		tables, _ := item.tables()
		arms = append(arms, `select `+noDocument+`, parent_item.issue_key, coalesce(parent_item_issue.project_key, parent_item_on.project_key, ''),
			coalesce(parent_item_on.slug, ''), null, '`+string(item)+`', parent_item.id::text
		from `+tables.items+` parent_item
		left join lateral (select i.project_key from issues i where i.key = parent_item.issue_key limit 1) parent_item_issue on true
		left join lateral (select a.project_key, a.slug from artifacts a where a.id = parent_item.artifact_id limit 1) parent_item_on on true
		where `+kindExpr+` = '`+string(item)+`' and parent_item.id::text = `+idExpr+`
			and `+VisibleKind(string(item), "parent_item.id::text", credential)+heldAccessFor(viewer, string(item), "parent_item.id::text", false),
			`select `+noDocument+`, parent_item.issue_key, coalesce(parent_item_issue.project_key, parent_item_on.project_key, ''),
			coalesce(parent_item_on.slug, ''), null, '`+BlockNodeKind+`', parent_item_block.node_id
		from `+tables.blocks+` parent_item_block
		join `+tables.items+` parent_item on parent_item.id = parent_item_block.`+tables.item+`
		left join issues parent_item_issue on parent_item_issue.key = parent_item.issue_key
		left join artifacts parent_item_on on parent_item_on.id = parent_item.artifact_id
		where `+kindExpr+` in ('`+BlockNodeKind+`', '`+item.BlockKind()+`') and parent_item_block.node_id = `+idExpr+`
			and parent_item_block.position is not null
			and `+VisibleKind(item.BlockKind(), "parent_item_block.node_id", credential)+heldAccessFor(viewer, item.BlockKind(), "parent_item_block.node_id", false))
	}
	arms = append(arms, `select `+noDocument+`, parent_item.issue_key, coalesce(parent_item_issue.project_key, ''), '', null,
			'`+string(ItemMessage)+`', parent_item.id::text
		from messages parent_item
		left join lateral (select i.project_key from issues i where i.key = parent_item.issue_key limit 1) parent_item_issue on true
		where `+kindExpr+` = '`+string(ItemMessage)+`' and parent_item.id::text = `+idExpr+`
			and `+VisibleKind(string(ItemMessage), "parent_item.id::text", credential)+heldAccessFor(viewer, string(ItemMessage), "parent_item.id::text", false),
		`select `+noDocument+`, parent_item.issue_key, coalesce(parent_item_issue.project_key, ''), '', null,
			'`+BlockNodeKind+`', parent_item_block.node_id
		from message_blocks parent_item_block
		join messages parent_item on parent_item.id = parent_item_block.message_id
		left join issues parent_item_issue on parent_item_issue.key = parent_item.issue_key
		where `+kindExpr+` in ('`+BlockNodeKind+`', '`+ItemMessage.BlockKind()+`') and parent_item_block.node_id = `+idExpr+`
			and parent_item_block.position is not null and parent_item.issue_key is not null
			and `+VisibleKind(ItemMessage.BlockKind(), "parent_item_block.node_id", credential)+heldAccessFor(viewer, ItemMessage.BlockKind(), "parent_item_block.node_id", false))
	if results {
		arms = append(arms, `select `+noDocument+`, null, null, null, null, '`+ResultNodeKind+`', parent_result.id::text
		from check_results parent_result
		where `+kindExpr+` = '`+ResultNodeKind+`' and parent_result.id::text = `+idExpr+`
			and `+VisibleKind(ResultNodeKind, "parent_result.id::text", credential)+`
			and `+VisibleKind(graphstore.KindIssue, "parent_result.check_issue_key", credential)+heldAccessFor(viewer, ResultNodeKind, "parent_result.id::text", false))
	}
	arms = append(arms, `select `+noDocument+`, null, parent_component.project_key, null, null,
			'component', parent_component.project_key || '/' || parent_component.id
		from components parent_component
		where `+kindExpr+` = 'component' and parent_component.project_key || '/' || parent_component.id = `+idExpr+`
			and `+VisibleKind("component", "parent_component.project_key || '/' || parent_component.id", credential)+
		heldAccessFor(viewer, "component", "parent_component.project_key || '/' || parent_component.id", false),
		`select `+noDocument+`, null, null, null, null, parent_node.kind, parent_node.id
		from graph_nodes parent_node
		where `+kindExpr+` in (`+store.QuoteLiterals(storeLoadedKinds)+`) and parent_node.kind = `+kindExpr+`
			and parent_node.id = `+idExpr+` and parent_node.state <> '`+graphstore.StateGone+`'
			and `+VisibleRow("parent_node", credential)+storeLoadedAccess(viewer, "parent_node.kind", "parent_node.id"))
	for _, kind := range []string{graphstore.KindLensKind, graphstore.KindInteraction} {
		arms = append(arms, `select `+noDocument+`, null, null, null, null, parent_node.kind, parent_node.id
		from graph_nodes parent_node
		where `+kindExpr+` = '`+kind+`' and parent_node.kind = '`+kind+`' and parent_node.id = `+idExpr+`
			and parent_node.state <> '`+graphstore.StateGone+`' and `+VisibleKindRow(kind, "parent_node", credential)+heldAccessFor(viewer, kind, "parent_node.id", false))
	}
	return strings.Join(arms, `
		union all
		`)
}

var storeLoadedKinds = []string{graphstore.KindPerson, graphstore.KindSession, graphstore.KindRole, graphstore.KindPage}

func storeLoadedAccess(viewer func() string, kindExpr, idExpr string) string {
	if viewer == nil {
		return ""
	}
	var sql strings.Builder
	sql.WriteString(` and (case ` + kindExpr)
	for _, kind := range storeLoadedKinds {
		sql.WriteString(` when '` + kind + `' then ` + nodeRegistry[kind].access(idExpr, false, viewer))
	}
	sql.WriteString(` else false end)`)
	return sql.String()
}

func currentParentColumns(alias string) string {
	return documentColumns(alias) + `, ` + alias + `.node_issue_key, ` + alias + `.node_project, ` + alias + `.node_slug, ` +
		alias + `.block_id, ` + alias + `.node_kind, ` + alias + `.node_id`
}

type currentParent struct {
	document             documentParent
	issue, project, slug *string
	block, kind, id      *string
}

func (p *currentParent) targets() []any {
	return append(p.document.targets(), &p.issue, &p.project, &p.slug, &p.block, &p.kind, &p.id)
}

func (p currentParent) parent() *model.NodeParent {
	if p.kind == nil {
		return nil
	}
	switch kind := *p.kind; {
	case kind == graphstore.KindIssue:
		return &model.NodeParent{Kind: kind, ID: *p.id, Ref: "dispatch://" + *p.id}
	case kind == graphstore.KindArtifact:
		parent := p.document.parent()
		parent.NamedDocument = model.NamedDocument{}
		return parent
	case kind == BlockNodeKind && p.project == nil:
		return &model.NodeParent{Kind: BlockNodeKind, ID: *p.id, Ref: BlockRef(p.document.parent().Ref, *p.block)}
	case kind == BlockNodeKind:
		return itemBlockParent(p.issue, *p.project, *p.slug, *p.id, model.NamedDocument{})
	case kind == "component":
		return &model.NodeParent{Kind: kind, ID: *p.id, Ref: componentRef(*p.project, strings.TrimPrefix(*p.id, *p.project+"/"))}
	case slices.Contains(storeLoadedKinds, kind):
		return &model.NodeParent{Kind: kind, ID: *p.id}
	case kind == ResultNodeKind || kind == graphstore.KindLensKind || kind == graphstore.KindInteraction:
		return &model.NodeParent{Kind: kind, ID: *p.id, Ref: StoreRef(kind, *p.id)}
	}
	return itemParentNamed(*p.kind, p.issue, *p.project, *p.slug, *p.id, model.NamedDocument{})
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

var _ = declareNodeKind(graphstore.KindLens, authoredKind(loadReasoningNodes).withAccess(storeSourceReadable(graphstore.KindLens)))
var _ = declareNodeKind(graphstore.KindLensBlock, authoredKind(loadReasoningNodes).storedAsBlock().withAccess(storeSourceReadable(graphstore.KindLensBlock)))
var _ = declareNodeKind(graphstore.KindRisk, authoredKind(loadReasoningNodes).withAccess(storeSourceReadable(graphstore.KindRisk)))

func loadReasoningNodes(read nodeRead, kind string, _ bool, ids []string, nodes map[[2]string]resolvedNode) error {
	kind = registeredKind(kind)
	args := []any{StoredKindOf(kind), ids, graphstore.StateGone, read.credential}
	viewer, err := readerArgument(binder(&args), read.who)
	if err != nil {
		return err
	}
	readable := heldAccessFor(viewer, kind, "held.id", false)
	issue := standingIssueSQL(`placed.to_kind`, `placed.to_id`, documentIssueSQL, viewer)
	parent := currentParentSQL(`placed.to_kind`, `placed.to_id`, "$4", allowsResultNodes(read.ctx), viewer)
	return read.query(kind, `
		select held.id, held.made_by, held.made_at, state, visibility, held.project_key, `+standingText[kind]("held", "$4")+`,
		       case when placed_parent.state_held is distinct from $3 or pinned.version is not null then placed.to_kind end,
		       case when placed_parent.state_held is distinct from $3 or pinned.version is not null then placed.to_id end,
		       `+issue+`, `+pinnedParentColumns("pinned")+`, `+currentParentColumns("current_parent")+`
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
			`+pinnedParentSQL(`placed.to_kind`, `placed.to_id`, viewer)+`
		) pinned on true
		left join lateral (
			`+parent+`
		) current_parent on true
		where `+heldNodesWhere(kind)+readable,
		func(rows pgx.Rows) error { return scanReasoningNodes(rows, kind, nodes) }, args...)
}

func scanReasoningNodes(rows pgx.Rows, kind string, nodes map[[2]string]resolvedNode) error {
	for rows.Next() {
		node := model.GraphNode{Kind: kind}
		var madeBy []byte
		var madeAt time.Time
		var project, parentKind, parentID *string
		var body string
		var pinned pinnedParent
		var current currentParent
		targets := append([]any{&node.ID, &madeBy, &madeAt, &node.State, &node.Visibility, &project, &body,
			&parentKind, &parentID, &node.IssueKey}, pinned.targets()...)
		if err := rows.Scan(append(targets, current.targets()...)...); err != nil {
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
			return err
		}
		if parentKind != nil && parentID != nil {
			placedKind := graphstore.AddressKind(*parentKind, *parentID)
			pinnedAt, version := pinned.parent(*parentID)
			switch {
			case pinnedAt != nil:
				node.Parent, node.ParentVersion = pinnedAt, &version
			case slices.Contains(standingKinds, placedKind):
				node.Parent = &model.NodeParent{Kind: placedKind, ID: *parentID, Ref: StoreRef(placedKind, *parentID)}
			default:
				node.Parent = current.parent()
			}
		}
		nodes[[2]string{kind, node.ID}] = resolvedNode{GraphNode: node, text: body}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("load %s nodes: %w", kind, err)
	}
	return nil
}

func heldNodesWhere(kind string) string {
	where := `held.kind = $1 and held.id = any($2) and held.state <> $3`
	if kind == graphstore.KindLensBlock {
		where += ` and ` + graphstore.FindingIDSQL("held.id")
	}
	return where + ` and ` + VisibleKindRow(kind, "held", "$4")
}
