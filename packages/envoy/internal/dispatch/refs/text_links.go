package refs

import (
	"strconv"
	"strings"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// LinkedTo is the condition that a row alias of text_links leads to the node of toKind and toID. The
// indexes of text_links hold a target in the order of its bytes, so no index serves a comparison in the
// database's own collation. toKind is the kind that the facts have for the target, as a literal or as an
// expression. text_links holds another one for some targets (graphstore.StoredLinkKind).
func LinkedTo(alias, toKind, toID string) string {
	stored := graphstore.StoredLinkKindSQL(toKind)
	if literal, quoted := strings.CutPrefix(toKind, `'`); quoted {
		stored = `'` + graphstore.StoredLinkKind(strings.TrimSuffix(literal, `'`)) + `'`
	}
	return alias + `.to_kind = ` + stored + ` and ` + alias + `.to_id collate "C" = ` + toID
}

// DecidesNow is the condition that the block at address is a decision of its document now. A question's
// row outlives the turn of its block into a decision, whose links are then the decision's. A block whose
// address is too long for a node is a decision where the index of the blocks says so.
func DecidesNow(address string) string {
	return `(exists (select 1 from (select node.supertag, node.state from ` + store.RowByKey(`graph_nodes`, `node`, `id`, address) + ` where node.kind = '` + BlockNodeKind + `' offset 0) decision
		where decision.supertag = '` + DecisionSupertag + `' and decision.state <> '` + graphstore.StateGone + `')
		or octet_length(` + address + `) > ` + strconv.Itoa(MaxBlockNodeBytes) + ` and exists (select 1 from ` + store.RowByKey(`document_blocks`, `decision`, `node_id`, address) + `
			where decision.type = '` + DecisionSupertag + `'))`
}

var (
	linkSources = linkSourcesWith(`case when l.from_kind = 'artifact' and l.kind = '` + graphstore.TupleShaped + `' then (
					select asked.id::text from asks asked where asked.block_artifact_id = l.from_id and block_id_key(asked.block_id) = block_id_key(l.block_id)
						and not ` + DecidesNow(`doc.ref_key || '#' || l.block_id`) + `) end`)
	linkSourcesAtBlocks = linkSourcesWith(`null::text`)
)

func linkSourcesWith(ask string) string {
	return `left join artifacts doc on l.from_kind = 'artifact' and doc.id = l.from_id
			cross join lateral (select
				case when l.block_id <> '' then case l.from_kind when 'artifact' then doc.ref_key else l.from_kind || '/' || l.from_id end || '#' || l.block_id end,
				` + ask + `
			offset 0) block (address, ask)`
}

const (
	linkEdgeColumns = `from_kind, from_id, kind, to_kind, to_id, created_at, source_seq`

	linkSourceKind = `case when l.block_id = '' then l.from_kind when block.ask is not null then '` + graphstore.KindAsk + `'
				when l.from_kind = 'artifact' then '` + BlockNodeKind + `' else l.from_kind || '_block' end`
	linkSourceID = `case when l.block_id = '' then l.from_id::text else coalesce(block.ask, block.address) end`

	linkAllowed = `(l.kind = 'mentions' or block_ref_listed(block_pointer_targets(block.address, l.kind), l.to_id))`
	linkListed  = `(l.from_kind <> 'artifact' or l.block_id = '' or not exists (select 1 from graph_nodes gone
				where gone.kind = '` + BlockNodeKind + `' and gone.id = block.address and gone.state = '` + graphstore.StateGone + `' offset 0))
			and ` + linkAllowed
)

var linkTargetKind = graphstore.FactKindSQL("l.to_kind", "l.to_id")

func linkEdges(where string) string {
	return `select ` + linkSourceKind + `, ` + linkSourceID + `,
			l.kind, ` + linkTargetKind + `, l.to_id, l.created_at, l.source_seq
			from text_links l
			` + linkSources + `
			where ` + where + ` and ` + linkListed
}

func textEdges(where string) string {
	return `select l.from_kind, l.from_id::text, 'mentions', ` + linkTargetKind + `, l.to_id,
			case l.from_kind when '` + graphstore.KindAsk + `' then max(l.created_at) else min(l.created_at) end,
			case l.from_kind when '` + graphstore.KindAsk + `' then max(l.source_seq) else min(l.source_seq) end
			from text_links l
			where ` + where + `
			group by l.from_kind, l.from_id, l.to_kind, l.to_id`
}

type textEnd struct{ where, at string }

func textsOf(query Query, id string, bind func(any) string) []textEnd {
	item, hasBlocks := itemRead(query)
	switch {
	case query.Kind == "artifact", hasBlocks:
		texts := []textEnd{{where: `l.from_kind = '` + query.Kind + `' and l.from_id = ` + id + `::uuid`, at: `block.address`}}
		if item == ItemAsk {
			texts = append(texts, textEnd{at: `null::text`, where: `l.from_kind = 'artifact' and l.kind = '` + graphstore.TupleShaped + `'
				and (l.from_id, l.block_id) in (select k.block_artifact_id, k.block_id from asks k where k.id = ` + id + `::uuid) and block.ask is not null`})
		}
		return texts
	case query.Kind == BlockNodeKind:
		document, block, found := strings.Cut(query.ID, "#")
		if !found {
			return nil
		}
		return []textEnd{{at: `null::text`, where: `l.from_kind = 'artifact' and l.from_id = (select a.id from artifacts a where a.ref_key = ` + bind(document) + `)
				and l.block_id = ` + bind(block) + ` and block.ask is null`}}
	}
	holder, text, block, found := ParseItemBlockNode(query.ID)
	if !found || holder.BlockKind() != query.Kind || uuid.Validate(text) != nil {
		return nil
	}
	return []textEnd{{at: `null::text`, where: `l.from_kind = '` + string(holder) + `' and l.from_id = ` + bind(text) + `::uuid and l.block_id = ` + bind(block)}}
}

func textLinksOut(text textEnd, blockKind, seen string) string {
	return `select l.kind, ` + linkTargetKind + `, l.to_id, l.created_at, l.source_seq, ` + text.at + `, null::text
			from text_links l
			` + linkSources + `
			where ` + text.where + ` and ` + linkListed + `
			and (l.block_id = '' or ` + gatedKind(blockKind, "block.address", seen) + `) and ` + gatedEnd(linkTargetKind, "l.to_id", true, seen)
}
