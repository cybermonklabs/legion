package refs

import (
	"context"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/itemblocks"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// ListedBlock is a block of a comment or an ask as its index holds it. From and To are
// where it stands in the item's body, in bytes. Both are 0 for a part of an ask, which has no body.
type ListedBlock struct {
	ID, Type, Hash string
	From, To       int
}

// ItemBlockList is the blocks that the index holds of one item, in order. Indexed is false where
// they are not the blocks of the item's text: its index is owed, its text changed since, or the item
// is gone.
type ItemBlockList struct {
	ItemID  string
	Indexed bool
	Blocks  []ListedBlock
}

// ListItemBlocks is the blocks of each of ids, which name items of kind (a message is a comment),
// in the order of ids. It finds the blocks of a body as the blocks routes do (itemblocks.PlaceIndexed), so it reads no
// Markdown.
func ListItemBlocks(ctx context.Context, q store.Queryer, kind ItemKind, ids []string) ([]ItemBlockList, error) {
	tables, err := kind.tables()
	if err != nil {
		return nil, err
	}
	written := "a.body"
	if kind == ItemAsk {
		written = askPartColumns()
	}
	rows, err := q.Query(ctx, `
		select `+written+`, a.id::text, s.owed_at is not null, s.body_sha256, b.ids, b.types, b.hashes
		from `+tables.items+` a left join `+tables.state+` s on s.`+tables.item+` = a.id
		cross join lateral (
			select array_agg(block_id order by position) as ids, array_agg(type order by position) as types,
			       array_agg(text_sha256 order by position) as hashes
			from `+tables.blocks+` where `+tables.item+` = a.id and position is not null
		) b
		where a.id = any($1::uuid[])
	`, ids)
	if err != nil {
		return nil, fmt.Errorf("list the blocks of %d items of kind %s: %w", len(ids), kind, err)
	}
	found, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (ItemBlockList, error) { return scanItemBlockList(row, kind) })
	if err != nil {
		return nil, fmt.Errorf("list the blocks of %d items of kind %s: %w", len(ids), kind, err)
	}
	listed := make(map[string]ItemBlockList, len(found))
	for _, item := range found {
		listed[item.ItemID] = item
	}
	lists := make([]ItemBlockList, len(ids))
	for index, id := range ids {
		lists[index] = listed[id]
		lists[index].ItemID = id
	}
	return lists, nil
}

func scanItemBlockList(row pgx.Row, kind ItemKind) (ItemBlockList, error) {
	var list ItemBlockList
	var owed bool
	var sum *string
	var ids, types, hashes []string
	index := []any{&list.ItemID, &owed, &sum, &ids, &types, &hashes}
	var spans []itemblocks.Span
	if kind == ItemAsk {
		read, err := scanAskForParts(row, "", index...)
		if err != nil {
			return ItemBlockList{}, err
		}
		parts := AskParts(read.ask)
		spans = make([]itemblocks.Span, len(parts))
		list.Indexed = !owed && sum != nil && *sum == askPartsSum(parts) &&
			slices.EqualFunc(parts, hashes, func(part itemblocks.Block, hash string) bool { return part.Hash == hash })
	} else {
		var body string
		if err := row.Scan(append([]any{&body}, index...)...); err != nil {
			return ItemBlockList{}, err
		}
		spans, list.Indexed = itemblocks.PlaceIndexed(body, owed, sum, hashes)
	}
	if !list.Indexed {
		return list, nil
	}
	for at, span := range spans {
		list.Blocks = append(list.Blocks, ListedBlock{ID: ids[at], Type: types[at], Hash: hashes[at], From: span.From, To: span.To})
	}
	return list, nil
}
