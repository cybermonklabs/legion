package refs

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/doctext"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type respellCandidate struct {
	id, sum, excerpt string
	storedAt         int
}

type respelling struct {
	text     string
	was, now []outlined
	changed  []respellCandidate
}

type outlined struct {
	id, typ string
	depth   int
	empty   bool
	placed  bool
	number  *int32
	changed int
}

// KeptVersions answers the version of each block of ids that the next indexing of markdown, a
// rendering this build made with these blocks, leaves at its version because only its spelling
// differs (BlockIndexing.KeepRespelledWith). The ids of untyped blocks are not read, since a Markdown
// text carries none: such a block stands for the one of its type that the index holds in its place.
func KeptVersions(ctx context.Context, q store.Queryer, codec doctext.Codec, artifactID, markdown string, blocks []pmdoc.BlockOffset, ids []string) (map[string]int, error) {
	stored, err := storedBlocks(ctx, q, artifactID)
	if err != nil || len(stored) == 0 {
		return nil, err
	}
	nodes := versionNodes{blocks: blocks, repeated: repeatedBlockIDs(blocks)}
	var candidates []respellCandidate
	for position, block := range blocks {
		row, held := stored[block.ID]
		if held && slices.Contains(ids, block.ID) && nodes.node(position) && !HoldsBlockText(row.sum, markdown, block) {
			candidates = append(candidates, respellCandidate{id: block.ID})
		}
	}
	if len(candidates) == 0 {
		return nil, nil
	}
	stand, err := readBlockStand(ctx, q, artifactID)
	if err != nil {
		return nil, err
	}
	kept, err := respelledBlocks(ctx, q, codec, artifactID, respellings(BlockIndex{blocks: stored, stand: stand}, markdown, nodes, candidates, true), outsideFootnotes(markdown))
	if err != nil {
		return nil, err
	}
	versionOf := make(map[string]int, len(kept))
	for _, candidate := range kept {
		versionOf[candidate.id] = candidate.storedAt
	}
	return versionOf, nil
}

func (b *BlockIndexing) planRespellings(index BlockIndex, markdown string, nodes versionNodes) {
	b.respellings = respellings(index, markdown, nodes, b.candidates, false)
	b.candidates = nil
	if len(b.respellings) > 0 {
		b.footnotes = outsideFootnotes(markdown)
	}
}

func outsideFootnotes(markdown string) []string {
	if !strings.Contains(markdown, "[^") {
		return nil
	}
	return doctext.FootnoteLabels(markdown)
}

func respellings(index BlockIndex, markdown string, nodes versionNodes, candidates []respellCandidate, byPlace bool) []respelling {
	if len(candidates) == 0 || index.stand.latestIndexed == nil {
		return nil
	}
	moved := make(map[string]respellCandidate, len(candidates))
	for _, candidate := range candidates {
		moved[candidate.id] = candidate
	}
	blocks := map[string]*respelling{}
	var open *respelling
	depths := map[string]int{}
	var order []*respelling
	for position, parent := range storedParents(nodes) {
		if !nodes.node(position) || !nodes.fits(position) {
			continue
		}
		block := nodes.blocks[position]
		if parent == "" {
			open = &respelling{text: markdown[block.From:block.To]}
			clear(depths)
		} else {
			depths[block.ID] = depths[parent] + 1
		}
		open.now = append(open.now, outlined{
			id: block.ID, typ: block.Type, depth: depths[block.ID], empty: block.From == block.To,
			placed: byPlace && !pmdoc.IsTypedBlock(block.Type),
		})
		if candidate, changed := moved[block.ID]; changed {
			if len(open.changed) == 0 {
				top := open.now[0].id
				if open.now[0].placed {
					top, _ = index.top(candidate.id)
				}
				order, blocks[top] = append(order, open), open
			}
			open.changed = append(open.changed, candidate)
		}
	}
	index.outline(blocks)
	var found []respelling
	for _, block := range order {
		if block.choose(*index.stand.latestIndexed) {
			found = append(found, *block)
		}
	}
	return found
}

func (i BlockIndex) top(id string) (top string, depth int) {
	top = id
	for parent := i.blocks[id].parent; parent != "" && depth < len(i.blocks); parent = i.blocks[parent].parent {
		top, depth = parent, depth+1
	}
	return top, depth
}

func (i BlockIndex) outline(blocks map[string]*respelling) {
	for id, row := range i.blocks {
		top, depth := i.top(id)
		if block, moved := blocks[top]; moved {
			block.was = append(block.was, outlined{id: id, typ: row.typ, depth: depth, empty: row.sum == emptyTextSum, number: row.number, changed: row.changed})
		}
	}
}

var emptyTextSum = BlockTextSum("")

func (r *respelling) choose(latestIndexed int) bool {
	if !inTextOrder(r.was) || !r.was[0].standsFor(r.now[0]) || r.was[0].changed > latestIndexed {
		return false
	}
	was, now := placesOf(r.was), placesOf(r.now)
	chosen := r.changed[:0]
	for _, candidate := range r.changed {
		at, held := was[candidate.id]
		if !held {
			continue
		}
		candidate.storedAt = r.was[at].changed
		if candidate.storedAt > 0 && candidate.storedAt <= r.was[0].changed && slices.EqualFunc(within(r.was, at), within(r.now, now[candidate.id]), sameOutline) {
			chosen = append(chosen, candidate)
		}
	}
	r.changed = chosen
	return len(chosen) > 0
}

func inTextOrder(rows []outlined) bool {
	if len(rows) > 1 && slices.ContainsFunc(rows, func(row outlined) bool { return row.number == nil }) {
		return false
	}
	slices.SortFunc(rows, func(a, b outlined) int { return cmp.Compare(*a.number, *b.number) })
	for next := 1; next < len(rows); next++ {
		if *rows[next-1].number == *rows[next].number {
			return false
		}
	}
	return len(rows) > 0 && rows[0].depth == 0
}

func placesOf(outline []outlined) map[string]int {
	places := make(map[string]int, len(outline))
	for at, block := range outline {
		places[block.id] = at
	}
	return places
}

func within(outline []outlined, at int) []outlined {
	end := at + 1
	for end < len(outline) && outline[end].depth > outline[at].depth {
		end++
	}
	inside := slices.Clone(outline[at:end])
	for index := range inside {
		inside[index].depth -= outline[at].depth
	}
	return inside
}

func (was outlined) standsFor(now outlined) bool {
	return was.id == now.id || now.placed && was.typ == now.typ
}

func sameOutline(was, now outlined) bool {
	return was.standsFor(now) && was.typ == now.typ && was.depth == now.depth
}

func respelledBlocks(ctx context.Context, q store.Queryer, codec doctext.Codec, artifactID string, blocks []respelling, footnotes []string) ([]respellCandidate, error) {
	recorded, err := recordedTexts(ctx, q, artifactID, blocks)
	if err != nil || len(recorded) == 0 {
		return nil, err
	}
	compared := blocks[:0]
	var pieces []doctext.Piece
	for _, block := range blocks {
		text, held := recorded[block.was[0].id]
		if !held {
			continue
		}
		compared = append(compared, block)
		place := doctext.Inside
		if block.now[0].typ == "frontmatter" {
			place = doctext.Opening
		}
		for _, markdown := range []string{text, block.text} {
			pieces = append(pieces, doctext.Piece{Markdown: markdown, Source: doctext.Stored, Place: place, Footnotes: footnotes})
		}
	}
	readings, err := codec.Read(ctx, pieces)
	if err != nil {
		return nil, fmt.Errorf("read the blocks of %s whose text moved: %w", artifactID, err)
	}
	var kept []respellCandidate
	for index, block := range compared {
		kept = append(kept, block.keeps(readings[2*index], readings[2*index+1])...)
	}
	return kept, nil
}

func recordedTexts(ctx context.Context, q store.Queryer, artifactID string, blocks []respelling) (map[string]string, error) {
	if len(blocks) == 0 {
		return nil, nil
	}
	ids := make([]string, len(blocks))
	recordedAt := make([]int, len(blocks))
	for index, block := range blocks {
		ids[index], recordedAt[index] = block.was[0].id, block.was[0].changed
	}
	rows, err := q.Query(ctx, `
		select c.id, t.text
		from unnest($2::text[], $3::integer[]) as c (id, version)
		cross join lateral (
			select t.present, t.text from document_block_history t
			where t.artifact_id = $1::uuid and t.block_id = c.id and t.version = c.version
			limit 1
		) t
		where t.present
	`, artifactID, ids, recordedAt)
	if err != nil {
		return nil, fmt.Errorf("read the recorded texts of the blocks of %s: %w", artifactID, err)
	}
	defer rows.Close()
	recorded := make(map[string]string, len(ids))
	for rows.Next() {
		var id, body string
		if err := rows.Scan(&id, &body); err != nil {
			return nil, fmt.Errorf("scan a recorded block text of %s: %w", artifactID, err)
		}
		recorded[id] = body
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the recorded texts of the blocks of %s: %w", artifactID, err)
	}
	return recorded, nil
}

func (r respelling) keeps(was, now doctext.Reading) []respellCandidate {
	if was.Refused != nil || now.Refused != nil {
		return nil
	}
	if r.changed[0].id == r.now[0].id && slices.EqualFunc(was.Blocks, now.Blocks, sameBlock) {
		return r.changed
	}
	before, after := nodesOf(r.was, was), nodesOf(r.now, now)
	var kept []respellCandidate
	for _, candidate := range r.changed {
		old, next := before[candidate.id], after[candidate.id]
		if old != nil && next != nil && sameBlock(old, next) {
			kept = append(kept, candidate)
		}
	}
	return kept
}

func sameBlock(a, b *pmdoc.Node) bool { return pmdoc.BlockSum(a) == pmdoc.BlockSum(b) }

func nodesOf(outline []outlined, reading doctext.Reading) map[string]*pmdoc.Node {
	nodes := make(map[string]*pmdoc.Node, len(outline))
	written := slices.DeleteFunc(slices.Clone(outline), func(block outlined) bool { return block.empty })
	table := ""
	for _, block := range reading.Source {
		if block.From == block.To || block.Type == "list_item" || table != "" && strings.HasPrefix(block.Path, table) {
			continue
		}
		if len(nodes) == len(written) || written[len(nodes)].typ != block.Type {
			return nil
		}
		nodes[written[len(nodes)].id] = block.Node(reading.Blocks)
		if block.Type == "table" {
			table = block.Path + "."
		}
	}
	if len(nodes) < len(written) {
		return nil
	}
	return nodes
}
