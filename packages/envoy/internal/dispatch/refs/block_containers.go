package refs

import (
	"context"
	"fmt"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func OutermostContainers(ctx context.Context, q store.Queryer, blocks []DocumentBlock) (Outermost, error) {
	return outermostContainers(ctx, q, blocks, nil)
}

// OutermostContainersAt reads the text of each container at version. The block index can hold a later text of a
// container than of a block in it, and the text of the block does not stand in that one.
func OutermostContainersAt(ctx context.Context, q store.Queryer, blocks []DocumentBlock, version int) (Outermost, error) {
	return outermostContainers(ctx, q, blocks, &version)
}

func outermostContainers(ctx context.Context, q store.Queryer, blocks []DocumentBlock, version *int) (Outermost, error) {
	if len(blocks) == 0 {
		return Outermost{}, nil
	}
	artifactIDs, blockIDs := make([]string, len(blocks)), make([]string, len(blocks))
	for index, block := range blocks {
		artifactIDs[index], blockIDs[index] = block.ArtifactID, block.BlockID
	}
	rows, err := q.Query(ctx, `
		with recursive chain (ordinality, artifact_id, block_id, parent_block_id, projected, depth) as (
			select asked.ordinality, d.artifact_id, d.block_id, d.parent_block_id, d.node_address is not null, 0
			from unnest($1::uuid[], $2::text[]) with ordinality as asked (artifact_id, block_id)
			join document_blocks d on d.artifact_id = asked.artifact_id and d.block_id = asked.block_id
			union all
			select chain.ordinality, d.artifact_id, d.block_id, d.parent_block_id, d.node_address is not null, chain.depth + 1
			from chain
			cross join lateral (
				select d.artifact_id, d.block_id, d.parent_block_id, d.node_address from document_blocks d
				where d.artifact_id = chain.artifact_id and d.block_id = chain.parent_block_id
				limit 1
			) d
		) cycle block_id set looped using path,
		outermost as (
			select chain.ordinality, chain.artifact_id,
			       min(chain.block_id) filter (where chain.depth > 0 and chain.parent_block_id is null) as block_id
			from chain
			group by chain.ordinality, chain.artifact_id
			having bool_and(chain.projected)
			   and bool_or(chain.depth > 0 and chain.parent_block_id is null)
		)
		select array_agg(outermost.ordinality), outermost.artifact_id::text, outermost.block_id, (
			select t.text from document_block_history t
			where t.artifact_id = outermost.artifact_id and t.block_id = outermost.block_id
			  and ($3::integer is null or t.version <= $3)
			order by t.version desc limit 1
		)
		from outermost
		group by outermost.artifact_id, outermost.block_id`,
		artifactIDs, blockIDs, version)
	if err != nil {
		return Outermost{}, fmt.Errorf("read the outermost containers of document blocks: %w", err)
	}
	defer rows.Close()
	answer := Outermost{Holders: make(map[DocumentBlock]DocumentBlock, len(blocks)), Texts: map[DocumentBlock]string{}}
	for rows.Next() {
		var ordinalities []int64
		var holder DocumentBlock
		var text *string
		if err := rows.Scan(&ordinalities, &holder.ArtifactID, &holder.BlockID, &text); err != nil {
			return Outermost{}, fmt.Errorf("read the outermost containers of document blocks: %w", err)
		}
		if text == nil {
			continue
		}
		answer.Texts[holder] = *text
		for _, ordinality := range ordinalities {
			answer.Holders[blocks[ordinality-1]] = holder
		}
	}
	if err := rows.Err(); err != nil {
		return Outermost{}, fmt.Errorf("read the outermost containers of document blocks: %w", err)
	}
	return answer, nil
}

type Outermost struct {
	Holders map[DocumentBlock]DocumentBlock
	Texts   map[DocumentBlock]string
}

func (o Outermost) Of(block DocumentBlock) (text string, held bool) {
	holder, held := o.Holders[block]
	return o.Texts[holder], held
}

func OutermostContainerAt(ctx context.Context, q store.Queryer, block DocumentBlock, version int) (text string, held, stated bool, err error) {
	var outermost *string
	if err := q.QueryRow(ctx, `
		with recursive pinned as (
			select v.created_at as at, a.ref_key, a.ref_key || '#' as blocks
			from artifact_versions v
			join artifacts a on a.id = v.artifact_id
			where v.artifact_id = $1::uuid and v.number = $3
		), chain (depth, to_kind, to_id) as (
			select 1, held.to_kind, held.to_id
			from pinned
			cross join lateral (`+partOfAsOf(`pinned.blocks || $2`)+`) held
			union all
			select chain.depth + 1, held.to_kind, held.to_id
			from chain
			cross join pinned
			cross join lateral (`+partOfAsOf(`chain.to_id`)+`) held
			where chain.to_kind = $4 and starts_with(chain.to_id, pinned.blocks)
		) cycle to_id set looped using path,
		outermost as (
			select substr(chain.to_id, length(pinned.blocks) + 1) as block_id
			from chain
			cross join pinned
			where chain.to_kind = $4
			  and exists (select 1 from chain reached where reached.to_kind = $6 and reached.to_id = pinned.ref_key)
			order by chain.depth desc
			limit 1
		)
		select exists (
		           select 1 from graph_tuples t
		           where t.from_kind = $4 and t.from_id = (select blocks from pinned) || $2 and t.kind = $5
		             and t.at <= (select at from pinned)
		       ),
		       (
		           select t.text from document_block_history t
		           where t.artifact_id = $1::uuid and t.block_id = (select block_id from outermost) and t.version <= $3
		           order by t.version desc limit 1
		       )
	`, block.ArtifactID, block.BlockID, version, BlockNodeKind, graphstore.TuplePartOf, "artifact",
	).Scan(&stated, &outermost); err != nil {
		return "", false, false, fmt.Errorf("read the outermost container of block %q of %s at version %d: %w", block.BlockID, block.ArtifactID, version, err)
	}
	if !stated || outermost == nil {
		return "", false, stated, nil
	}
	return *outermost, true, true, nil
}

func partOfAsOf(address string) string {
	return `
				select newest.to_kind, newest.to_id from (
					select distinct on (t.kind, t.to_kind, t.to_id) t.to_kind, t.to_id, t.asserted, t.at, t.seq
					from graph_tuples t
					where t.from_kind = $4 and t.from_id = ` + address + ` and t.kind = $5 and t.at <= pinned.at
					order by t.kind, t.to_kind, t.to_id, t.at desc, t.seq desc
				) newest
				where newest.asserted
				order by newest.at desc, newest.seq desc
				limit 1
			`
}

func FencePrefix(whole string) string {
	whole = strings.TrimSuffix(whole, "\r")
	end := strings.LastIndexByte(whole, '\n')
	if end < 0 {
		return ""
	}
	last := whole[end+1:]
	fence := strings.TrimLeft(last, " >")
	if fence == "" || strings.Trim(fence, ":") != "" {
		return ""
	}
	opening, _, _ := strings.Cut(whole, "\n")
	if _, _, typed := pmdoc.ParseTypedDirectiveOpen(strings.TrimRight(opening, "\r")); !typed {
		return ""
	}
	return last[:len(last)-len(fence)]
}

func WithoutPrefix(whole, prefix string) string {
	if prefix == "" {
		return whole
	}
	first, rest, found := strings.Cut(whole, "\n")
	if !found {
		return whole
	}
	var written strings.Builder
	written.Grow(len(whole))
	written.WriteString(whole[:len(first)+1])
	for line := range strings.Lines(rest) {
		written.WriteString(line[carriedSegments(prefix, line):])
	}
	return written.String()
}

func carriedSegments(prefix, line string) int {
	at, on := 0, 0
	for at < len(prefix) {
		if prefix[at] == '>' {
			if on == len(line) || line[on] != '>' {
				return on
			}
			at, on = at+1, on+1
			if at < len(prefix) && prefix[at] == ' ' {
				at++
			}
			if on < len(line) && line[on] == ' ' {
				on++
			}
			continue
		}
		spaces := spacesAt(prefix, at)
		if spacesAt(line, on) < spaces {
			return on
		}
		at, on = at+spaces, on+spaces
	}
	return on
}

func spacesAt(text string, at int) int {
	return len(text[at:]) - len(strings.TrimLeft(text[at:], " "))
}
