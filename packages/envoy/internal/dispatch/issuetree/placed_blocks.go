package issuetree

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// PlacedBlock is a block of a document of the issue, with what decides where the tree draws it.
type PlacedBlock struct {
	NodeID, ArtifactID, BlockID, Type string
	// Nested is whether another block holds the block in the document's text.
	Nested bool
	// Serves is the node id of the requirement of a check that serves one alone. The tree draws the
	// check under it, unless another block holds the check.
	Serves string
	// UnderIssue is whether the blocks of the block's document stand under the issue, and not under
	// the document.
	UnderIssue bool
	parent     int
}

var placedBlockColumns = `p.position::int,d.node_id,d.artifact_id::text,d.block_id,d.type,d.parent_block_id is not null,
	coalesce(` + soleServedRequirement(`d.type='check' and `) + `,''),` + roleDocument + `,d.position is null`

var placedBlocks = `select ` + placedBlockColumns + `
	from ` + parentsInput + `
	join document_blocks d on p.kind='block' and d.node_id=p.id join artifacts a on a.id=d.artifact_id
	order by p.position`

var placedBlocksUnder = `select ` + placedBlockColumns + `
	from ` + parentsInput + `
	cross join lateral (select distinct * from (` + candidates + `) source where kind='block') k
	join document_blocks d on d.node_id=k.id join artifacts a on a.id=d.artifact_id
	order by p.position,k.order_key collate "C"`

// PlacedBlock reads the block whose node id is nodeID, where the reader sees it in the tree.
func (s *StoreSource) PlacedBlock(ctx context.Context, nodeID string) (PlacedBlock, bool, error) {
	positions := []Position{{Kind: "block", ID: nodeID}}
	if err := s.place(ctx, positions); err != nil {
		return PlacedBlock{}, false, err
	}
	blocks, err := s.readPlacedBlocks(ctx, placedBlocks, s.arguments(positions)[:6])
	if err != nil || len(blocks) == 0 {
		return PlacedBlock{}, false, err
	}
	return blocks[0], true, nil
}

// BlocksUnder reads the blocks that the tree draws right under each position, in the tree's order.
func (s *StoreSource) BlocksUnder(ctx context.Context, positions ...Position) ([][]PlacedBlock, error) {
	if err := s.place(ctx, positions); err != nil {
		return nil, err
	}
	blocks, err := s.readPlacedBlocks(ctx, placedBlocksUnder, s.arguments(positions))
	if err != nil {
		return nil, err
	}
	under := make([][]PlacedBlock, len(positions))
	for _, block := range blocks {
		under[block.parent-1] = append(under[block.parent-1], block)
	}
	return under, nil
}

func (s *StoreSource) readPlacedBlocks(ctx context.Context, statement string, args []any) ([]PlacedBlock, error) {
	rows, err := s.q.Query(ctx, statement, args...)
	if err != nil {
		return nil, fmt.Errorf("read the places of blocks in the tree: %w", err)
	}
	var blocks []PlacedBlock
	var block PlacedBlock
	var unplaced, owed bool
	if _, err := pgx.ForEachRow(rows, []any{&block.parent, &block.NodeID, &block.ArtifactID, &block.BlockID, &block.Type,
		&block.Nested, &block.Serves, &block.UnderIssue, &unplaced}, func() error {
		blocks = append(blocks, block)
		owed = owed || unplaced
		return nil
	}); err != nil {
		return nil, fmt.Errorf("read the places of blocks in the tree: %w", err)
	}
	if owed {
		return nil, ErrDocumentOrderOwed
	}
	return blocks, nil
}
