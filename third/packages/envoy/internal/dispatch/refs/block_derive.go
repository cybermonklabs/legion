package refs

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"hash"
	"maps"
	"slices"
	"strings"
	"sync"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// ReadBlockIndexOver reads the stored index with this transaction's queued writes applied.
func ReadBlockIndexOver(ctx context.Context, q store.Queryer, artifactID string, queued BlockIndex) (BlockIndex, error) {
	if !queued.overlay {
		return ReadBlockIndex(ctx, q, artifactID)
	}
	if !queued.partial {
		return queued, nil
	}
	blocks, respellable, err := storedBlocks(ctx, q, artifactID)
	if err != nil {
		return BlockIndex{}, err
	}
	if blocks == nil {
		blocks = map[string]storedBlock{}
	}
	maps.Copy(blocks, queued.blocks)
	for id := range queued.blocks {
		delete(respellable, id)
	}
	if len(queued.respellable) > 0 {
		if respellable == nil {
			respellable = map[string]int{}
		}
		maps.Copy(respellable, queued.respellable)
	}
	for id := range queued.dropped {
		delete(blocks, id)
		delete(respellable, id)
	}
	queued.blocks, queued.respellable = blocks, respellable
	queued.partial, queued.derived = false, nil
	return queued, nil
}

type derivation struct {
	blocks         map[string]struct{}
	deleted        []string
	moved          map[string]struct{}
	underAsk       map[string]string
	rows           bool
	placesCompared bool
}

// DeriveBlockIndex streams stored rows and retains only the rows the version needs to change.
// The rendered offsets are immutable until every plan using the returned index has finished.
func DeriveBlockIndex(ctx context.Context, q store.Queryer, artifactID, markdown string, blocks []pmdoc.BlockOffset, queued BlockIndex) (BlockIndex, error) {
	index := BlockIndex{
		blocks: maps.Clone(queued.blocks), dropped: queued.dropped,
		respellable: maps.Clone(queued.respellable), links: queued.links,
		stand: queued.stand, placed: queued.placed, partial: true,
		derived: &derivation{blocks: map[string]struct{}{}},
		refKey:  queued.refKey,
	}
	if index.blocks == nil {
		index.blocks = map[string]storedBlock{}
	}
	if index.respellable == nil {
		index.respellable = map[string]int{}
	}
	if !queued.overlay {
		var err error
		if index.links, err = readBlockLinks(ctx, q, artifactID); err != nil {
			return BlockIndex{}, err
		}
		if index.stand, err = readBlockStand(ctx, q, artifactID); err != nil {
			return BlockIndex{}, err
		}
	}
	index.order, index.known.repeated = blockIDOrder(versionNodes{blocks: blocks}, make([]int32, 0, len(blocks)))
	index.known.blocks = blocks
	if err := index.deriveBlocks(ctx, q, artifactID, markdown, queued); err != nil {
		return BlockIndex{}, err
	}
	return index, nil
}

func (d *derivation) places(id string) {
	if d.moved == nil {
		d.moved = map[string]struct{}{}
	}
	d.moved[id] = struct{}{}
}

func (i BlockIndex) derives(id string) bool {
	if i.derived == nil {
		return true
	}
	_, found := i.derived.blocks[id]
	return found
}

func (i BlockIndex) holdsRows() bool {
	return len(i.blocks) > 0 || i.derived != nil && i.derived.rows
}

func (i BlockIndex) repeatedBlocks(blocks []pmdoc.BlockOffset) map[string]int {
	if i.derived != nil {
		return i.known.repeated
	}
	return repeatedBlockIDs(blocks)
}

func (i *BlockIndex) deriveBlocks(ctx context.Context, q store.Queryer, artifactID, markdown string, queued BlockIndex) error {
	nodes, order := i.known, i.order
	blocks := nodes.blocks
	buffer := takeBlockPositions(2 * len(blocks))
	defer putBlockPositions(buffer)
	holders := blockHolders(nodes, buffer[:len(blocks)])
	ordinals := nodeOrdinals(nodes, buffer[len(blocks):])
	matched := make([]uint64, (len(blocks)+63)/64)
	i.derived.rows = len(queued.blocks) > 0
	i.derived.placesCompared = true
	var sums blockSummer
	if !queued.overlay || queued.partial {
		rows, err := q.Query(ctx, derivedBlocksWithParentsQuery, artifactID)
		if err != nil {
			return fmt.Errorf("stream the blocks of %s: %w", artifactID, err)
		}
		defer rows.Close()
		for rows.Next() {
			raw := rows.RawValues()
			id, state, parent, stood := raw[0], raw[1], raw[2], raw[3]
			if i.refKey == "" {
				i.refKey = string(raw[5])
			}
			if _, dropped := queued.dropped[string(id)]; dropped {
				continue
			}
			if _, overlaid := queued.blocks[string(id)]; overlaid {
				continue
			}
			i.derived.rows = true
			position, held := blockPositionOf(nodes, order, id)
			if !held {
				i.derived.deleted = append(i.derived.deleted, string(id))
				continue
			}
			matched[position/64] |= 1 << (position % 64)
			block := blocks[position]
			switch graph := raw[4]; {
			case !holdsBlockID(nodes, holders[position], parent) || !standsAt(stood, ordinals[position]):
				i.derived.places(block.ID)
			case len(graph) > 1 && graph[0] == 'a':
				if i.derived.underAsk == nil {
					i.derived.underAsk = map[string]string{}
				}
				i.derived.underAsk[block.ID] = string(graph[1:])
			case string(graph) != "1":
				i.derived.places(block.ID)
			}
			if sums.differs(markdown[block.From:block.To], state) {
				i.derived.blocks[block.ID] = struct{}{}
			}
		}
		if err := rows.Err(); err != nil {
			return fmt.Errorf("stream the blocks of %s: %w", artifactID, err)
		}
		rows.Close()
	}
	for id, previous := range queued.blocks {
		position, held := blockPositionOf(nodes, order, id)
		if !held {
			i.derived.deleted = append(i.derived.deleted, id)
			continue
		}
		matched[position/64] |= 1 << (position % 64)
		block := blocks[position]
		if previous.node == "" || string(sums.of(markdown[block.From:block.To])) != previous.sum {
			i.derived.blocks[id] = struct{}{}
		}
	}
	for at, position := range order {
		if at > 0 && blocks[order[at-1]].ID == blocks[position].ID {
			continue
		}
		if matched[position/64]&(1<<(position%64)) == 0 {
			i.derived.blocks[blocks[position].ID] = struct{}{}
		}
	}
	slices.Sort(i.derived.deleted)
	ids := slices.Sorted(maps.Keys(i.derived.blocks))
	ids = append(ids, i.derived.deleted...)
	if len(ids) > 0 && (!queued.overlay || queued.partial) {
		stored, respellable, err := storedBlocksOf(ctx, q, artifactID, ids)
		if err != nil {
			return err
		}
		for id := range queued.dropped {
			delete(stored, id)
			delete(respellable, id)
		}
		for id := range queued.blocks {
			delete(stored, id)
			delete(respellable, id)
		}
		maps.Copy(i.blocks, stored)
		maps.Copy(i.respellable, respellable)
	}
	return nil
}

var blockPositions struct {
	sync.Mutex
	held []int32
}

func takeBlockPositions(positions int) []int32 {
	blockPositions.Lock()
	if held := blockPositions.held; cap(held) >= positions {
		blockPositions.held = nil
		blockPositions.Unlock()
		return held[:positions]
	}
	blockPositions.Unlock()
	return make([]int32, positions)
}

func putBlockPositions(buffer []int32) {
	blockPositions.Lock()
	if cap(buffer) > cap(blockPositions.held) {
		blockPositions.held = buffer
	}
	blockPositions.Unlock()
}

func blockPositionOf[ID string | []byte](nodes versionNodes, order []int32, id ID) (int, bool) {
	at, found := slices.BinarySearchFunc(order, id, func(position int32, id ID) int {
		return compareIDBytes(nodes.blocks[position].ID, id)
	})
	if !found {
		return 0, false
	}
	return int(order[at]), true
}

func blockHolders(nodes versionNodes, holders []int32) []int32 {
	open := make([]int, 0, 8)
	for position, block := range nodes.blocks {
		holders[position] = -1
		if !nodes.node(position) {
			continue
		}
		for len(open) > 0 && nodes.blocks[open[len(open)-1]].To <= block.From {
			open = open[:len(open)-1]
		}
		if len(open) > 0 {
			holders[position] = int32(open[len(open)-1])
		}
		open = append(open, position)
	}
	return holders
}

func nodeOrdinals(nodes versionNodes, ordinals []int32) []int32 {
	var ordinal int32
	for position := range nodes.blocks {
		ordinals[position] = -1
		if nodes.node(position) {
			ordinals[position] = ordinal
			ordinal++
		}
	}
	return ordinals
}

func holdsBlockID(nodes versionNodes, holder int32, parent []byte) bool {
	if holder < 0 {
		return len(parent) == 0
	}
	return len(parent) > 0 && compareIDBytes(nodes.id(int(holder)), parent) == 0
}

func standsAt(position []byte, ordinal int32) bool {
	if len(position) == 0 {
		return false
	}
	var stood int64
	for _, digit := range position {
		if digit < '0' || digit > '9' {
			return false
		}
		stood = stood*10 + int64(digit-'0')
	}
	return stood == int64(ordinal)
}

var derivedBlocksWithParentsQuery = `
	select b.block_id,
	       b.text_sha256 || case when b.node_kind is not null and b.node_address is not null then '1' else '0' end,
	       b.parent_block_id, b.position::text,
	       (select case when coalesce(bool_or(current.wanted), false)
	                              and count(*) filter (where not current.wanted) = 0 then '1'
	                     when count(*) = 1 and bool_and(current.to_kind = '` + graphstore.KindAsk + `')
	                       then 'a' || max(current.to_id)
	                     else '0' end
	        from (
	            select held.to_kind = case when b.parent_block_id is null then 'artifact' else '` + BlockNodeKind + `' end
	                   and held.to_id = case when b.parent_block_id is null then a.ref_key
	                                        else a.ref_key || '#' || b.parent_block_id end as wanted,
	                   held.to_kind, held.to_id
	            from (` + graphstore.CurrentTupleRead(`t.to_kind, t.to_id`, `t.to_kind, t.to_id, t.asserted`,
	`t.from_kind = '`+BlockNodeKind+`' and t.from_id = a.ref_key || '#' || b.block_id
	 and t.kind = '`+graphstore.TuplePartOf+`' and t.to_kind <> '`+graphstore.KindValue+`'`) + `
	            ) held where held.asserted
	        ) current), a.ref_key
	from document_blocks b join artifacts a on a.id = b.artifact_id
	where b.artifact_id = $1
`

func compareIDBytes[ID string | []byte](id string, stored ID) int {
	for at := range min(len(id), len(stored)) {
		if id[at] != stored[at] {
			return cmp.Compare(id[at], stored[at])
		}
	}
	return cmp.Compare(len(id), len(stored))
}

func blockIDOrder(nodes versionNodes, order []int32) ([]int32, map[string]int) {
	blocks := nodes.blocks
	for position, block := range blocks {
		if blockIDIndexable(block.ID) {
			order = append(order, int32(position))
		}
	}
	slices.SortFunc(order, func(a, b int32) int {
		return cmp.Or(strings.Compare(blocks[a].ID, blocks[b].ID), cmp.Compare(a, b))
	})
	var repeated map[string]int
	for position := 1; position < len(order); position++ {
		id := blocks[order[position]].ID
		if blocks[order[position-1]].ID != id {
			continue
		}
		if repeated == nil {
			repeated = map[string]int{}
		}
		if _, held := repeated[id]; !held {
			repeated[id] = int(order[position-1])
		}
	}
	return order, repeated
}

func droppedWith(dropped map[string]struct{}, deleted []string, held map[string]storedBlock) map[string]struct{} {
	if len(dropped) == 0 && len(deleted) == 0 {
		return nil
	}
	with := make(map[string]struct{}, len(dropped)+len(deleted))
	for id := range dropped {
		if _, restored := held[id]; !restored {
			with[id] = struct{}{}
		}
	}
	for _, id := range deleted {
		with[id] = struct{}{}
	}
	return with
}

type blockSummer struct {
	hasher hash.Hash
	buf    [4096]byte
	raw    [sha256.Size]byte
	sum    blockSumHex
}

func (s *blockSummer) of(body string) []byte {
	if s.hasher == nil {
		s.hasher = sha256.New()
	} else {
		s.hasher.Reset()
	}
	for at := 0; at < len(body); at += len(s.buf) {
		n := copy(s.buf[:], body[at:])
		_, _ = s.hasher.Write(s.buf[:n])
	}
	s.hasher.Sum(s.raw[:0])
	hex.Encode(s.sum[:], s.raw[:])
	return s.sum[:]
}

func (s *blockSummer) differs(body string, state []byte) bool {
	return len(state) != len(blockSumHex{})+1 || state[len(blockSumHex{})] != '1' || !bytes.Equal(s.of(body), state[:len(blockSumHex{})])
}
