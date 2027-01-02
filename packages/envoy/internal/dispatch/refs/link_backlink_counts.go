package refs

import "github.com/sjawhar/envoy/internal/dispatch/graphstore"

func linkBacklinkArm(target backlinkTarget, excludeKinds []string) string {
	exclude := ""
	if len(excludeKinds) > 0 {
		exclude = ` and not (l.kind = any($4))`
	}
	sources := linkSources
	if target.kind == graphstore.KindAsk || target.kind == ItemAsk.BlockKind() {
		sources = linkSourcesAtBlocks
	}
	named := ""
	if target.blocks == "" && graphstore.StoredLinkKind(target.kind) != target.kind {
		named = ` and ` + graphstore.FactKindSQL(`l.to_kind`, `l.to_id`) + ` = '` + target.kind + `'`
	}
	into := func(toIDIs string) string {
		return `select ` + target.countedAt(`l.to_id`) + ` as to_id, ` + linkSourceKind + ` as kind, ` + linkSourceID + ` as id, block.address,
			case l.from_kind when '` + string(ItemComment) + `' then l.from_id end as comment
			from text_links l
			` + sources + `
			where l.to_kind = '` + graphstore.StoredLinkKind(target.kind) + `' and l.to_id collate "C"` + toIDIs + named + ` and l.from_kind = any($2)` + exclude + ` and ` + linkAllowed
	}
	links := into(target.addressed())
	if target.blocks != "" {
		counted, keyed := target.currentBlockOfItem()
		links = `select part.item as to_id, r.kind, r.id, r.address, r.comment from (
				select ` + counted + ` as item, ` + target.partAddress() + ` as linked from ` + target.blocks + ` part where ` + keyed + `
				offset 0
			) part
			cross join lateral (` + into(` = part.linked`) + ` offset 0) r`
	}
	refused := refusedBlocks(BlockNodeKind, `node.state = '`+graphstore.StateGone+`' or `)
	for _, item := range itemKinds {
		refused += `
			union all
			` + refusedBlocks(item.BlockKind(), "")
	}
	return `select linked.to_id from (
		with links as materialized (` + links + `),
		direct_posts as materialized (` + directPostsAmong(`select distinct links.comment from links where links.comment is not null`) + `),
		refused (id) as materialized (` + refused + `)
		select links.to_id from links
		where (links.comment is null or links.comment not in (select direct.id from direct_posts direct))
			and (links.address is null or links.address not in (select refused.id from refused))
			and (links.kind in ` + blockNodeKinds + ` or ` + VisibleEnd(refsSources, `links.kind`, `links.id`, false, backlinkSeen) + `)
	) linked`
}

func refusedBlocks(kind, gone string) string {
	return `select node.id from graph_nodes node
			where node.kind = '` + StoredKindOf(kind) + `' and node.id = any (array(select links.address from links where links.address is not null))
				and (` + gone + MayBeRefusedRow(kind, "node") + ` and not ` + VisibleKindRow(kind, "node", backlinkSeen) + `)`
}
