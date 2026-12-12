package refs

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

const (
	ValueNodeType = "node_type"
	ValueRank     = "rank"
)

// planBlockFacts plans the canonical node_type and rank values of the blocks a pass covers
// (authoredCover over nodes, the version's unique blocks, with fits): the type the render gives
// each, and its zero-based ordinal, as a decimal integer, among the children of its parent in
// blocks, the version's whole render, covered or not and addressable or not, so a pass over part
// of a version states what a pass over all of it states. It reads the values each covered block
// and each current member of the document holds, through q, and answers an assertion of each value
// that differs and a retraction of each value a block the pass does not cover still holds, a
// removed, retyped or moved block's. No projection row and no live text is read. Its second result
// says the facts are complete: each requirement, check and plan task of the render, and each block
// holding one, has its facts planned, which a block the id or address bounds leave no node denies.
// omit leaves steps out for a test hook's control (AuthoredOmissions).
func planBlockFacts(ctx context.Context, q store.Queryer, record IndexedVersion, at time.Time, blocks, nodes []model.ArtifactBlock, fits []bool, omit AuthoredOmissions) ([]graphstore.UncausedTuple, bool, error) {
	cover := authoredCover(nodes, fits, !omit.Ancestors)
	holders := blockParents(blocks)
	type values struct{ typ, rank string }
	wanted := make(map[string]values)
	siblings := make(map[int]int)
	wrongRank := omit.WrongRank
	next := 0
	for position, block := range blocks {
		switch {
		case next < len(nodes) && block.ID == nodes[next].ID:
			ordinal := siblings[holders[position]]
			siblings[holders[position]]++
			if cover[next] {
				if wrongRank && slices.Contains(AcceptedBlockTypes, block.Type) {
					ordinal, wrongRank = ordinal+1, false
				}
				wanted[blockNodeAddress(record.RefKey, block.ID)] = values{block.Type, strconv.Itoa(ordinal)}
			}
			next++
		// Of the blocks uniqueBlocks drops, only a later holder of an id it keeps has an id it
		// could index; that holder is the kept block to every reader, so it takes no rank.
		case block.ID == "" || !text.Storable(block.ID) || len(block.ID) > text.MaxBlockIDBytes:
			siblings[holders[position]]++
		}
	}
	required := make([]bool, len(blocks))
	for position := len(blocks) - 1; position >= 0; position-- {
		if slices.Contains(AcceptedBlockTypes, blocks[position].Type) {
			required[position] = true
		}
		if required[position] && holders[position] >= 0 {
			required[holders[position]] = true
		}
	}
	complete := true
	for position, block := range blocks {
		if !required[position] {
			continue
		}
		if facts, planned := wanted[blockNodeAddress(record.RefKey, block.ID)]; !planned || facts.typ != block.Type {
			complete = false
			break
		}
	}
	addresses := make([]string, 0, len(wanted))
	for address := range wanted {
		addresses = append(addresses, address)
	}
	slices.Sort(addresses)
	rows, err := q.Query(ctx, `
		with candidates as (
			select unnest($2::text[]) as address
			union
			select member.from_id from (`+graphstore.CurrentTupleRead(`t.kind, t.from_kind, t.from_id`, `t.from_kind, t.from_id, t.asserted`,
		`t.to_kind = 'artifact' and t.to_id = $1 and t.kind = '`+TupleInDocument+`'`)+`) member
			where member.asserted and member.from_kind = 'block'
		)
		select c.address, v.kind, v.to_id, v.asserted from candidates c
		cross join lateral (
			select distinct on (t.kind) t.kind, t.to_id, t.asserted
			from graph_tuples t
			where t.from_kind = 'block' and t.from_id = c.address
			  and t.to_kind = 'value' and t.kind in ('node_type', 'rank')
			order by t.kind, t.seq desc
		) v
		order by c.address, v.kind
	`, record.RefKey, addresses)
	if err != nil {
		return nil, false, fmt.Errorf("read canonical facts of %s: %w", record.RefKey, err)
	}
	defer rows.Close()
	type key struct{ address, kind string }
	held := make(map[key]string)
	for rows.Next() {
		var address, kind, value string
		var asserted bool
		if err := rows.Scan(&address, &kind, &value, &asserted); err != nil {
			return nil, false, err
		}
		if asserted {
			held[key{address, kind}] = value
		}
	}
	if err := rows.Err(); err != nil {
		return nil, false, err
	}
	var tuples []graphstore.UncausedTuple
	for _, address := range addresses {
		facts := wanted[address]
		for _, fact := range []struct{ kind, value string }{{ValueNodeType, facts.typ}, {ValueRank, facts.rank}} {
			k := key{address, fact.kind}
			old, present := held[k]
			delete(held, k)
			if fact.kind == ValueNodeType && omit.NodeType || fact.kind == ValueRank && (omit.Rank || omit.AncestorRank && !slices.Contains(AcceptedBlockTypes, facts.typ)) {
				continue
			}
			if !present || old != fact.value {
				if present {
					tuples = append(tuples, graphstore.UncausedTuple{Tuple: valueTuple(address, fact.kind, old, at, record.Writer, false)})
				}
				tuples = append(tuples, graphstore.UncausedTuple{Tuple: valueTuple(address, fact.kind, fact.value, at, record.Writer, true)})
			}
		}
	}
	for k, value := range held {
		tuples = append(tuples, graphstore.UncausedTuple{Tuple: valueTuple(k.address, k.kind, value, at, record.Writer, false)})
	}
	return tuples, complete, nil
}

// CompleteFactsStatement claims for document $1 that the store states the complete canonical
// facts of version $2 (facts_version), for a pass of marking rule $3. The deferred accepting write
// queues it after its pass, while the row's version is null, and a complete rendered pass after
// its winning fence, at that version, where it also clears a mark of $3 or a lower rule, which a
// payment over an earlier claim leaves (migration 20261212234652). It claims nothing for a version
// another is newer than.
const CompleteFactsStatement = `
	update document_block_versions set facts_version = $2,
		store_owed_at = case when version = $2 and store_owed_rule <= $3 then null else store_owed_at end
	where artifact_id = $1::uuid and (version is null or version = $2)
	  and not exists (select 1 from artifact_versions where artifact_id = $1::uuid and number > $2 and markdown is not null)
`
