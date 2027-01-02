package refs

import (
	"context"
	"encoding/json"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/itemblocks"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// readIndexBefore and queueBefore read and write the index of a comment or a question as the release before
// does, which has its parts in the old tables. It serves beside this one while it rolls out.
func readIndexBefore(ctx context.Context, tx store.Queryer, kind ItemKind, itemID string) (ItemIndex, error) {
	tables, err := kind.tables()
	if err != nil {
		return ItemIndex{}, err
	}
	index := ItemIndex{state: itemState{nextBlock: 1}, stored: []itemblocks.Stored{}}
	var sum *string
	if err := tx.QueryRow(ctx, `
		select coalesce(s.revision, 0), coalesce(s.next_block, 1), s.body_sha256, i.edited_at is not null
		from `+tables.items+` i left join `+tables.state+` s on s.`+tables.item+` = i.id where i.id = $1::uuid`, itemID).
		Scan(&index.state.revision, &index.state.nextBlock, &sum, &index.state.edited); err != nil {
		return ItemIndex{}, err
	}
	if index.state.indexed = index.state.revision > 0; !index.state.indexed {
		return index, nil
	}
	index.state.bodySHA256 = *sum
	rows, err := tx.Query(ctx, `
		select block_id, type, text_sha256, coalesce(position, -1), excerpt from `+tables.blocks+` where `+tables.item+` = $1::uuid
		order by position nulls last, removed_at desc, length(block_id), block_id`, itemID)
	if err != nil {
		return ItemIndex{}, err
	}
	index.excerpts = map[string]string{}
	var block itemblocks.Stored
	var excerpt string
	if _, err := pgx.ForEachRow(rows, []any{&block.ID, &block.Type, &block.Hash, &block.Position, &excerpt}, func() error {
		index.stored = append(index.stored, block)
		if block.Position >= 0 {
			index.excerpts[block.ID] = excerpt
		}
		return nil
	}); err != nil {
		return ItemIndex{}, err
	}
	index.held, index.refs, index.refsRead, err = heldItemBlockLinks(ctx, tx, tables.kind, tables, itemID)
	return index, err
}

func (i ItemIndexing) queueBefore(b *store.WriteBatch) {
	tables, revision := i.tables, i.revision
	b.Queue("", `insert into `+tables.state+` (`+tables.item+`) values ($1::uuid) on conflict do nothing`, i.itemID)
	b.Queue("", `select 1 from `+tables.state+` where `+tables.item+` = $1::uuid for no key update`, i.itemID)
	if i.changed {
		b.Queue("", `update `+tables.blocks+` set position = null, removed_at = $2 where `+tables.item+` = $1::uuid and block_id = any($3)`, i.itemID, i.at, i.removed)
		ids, positions, types, sums, excerpts := itemBlockColumns(i.written)
		maker, makerValue, makerUpdate := "", "", ""
		if tables.kind == ItemAsk {
			maker, makerValue, makerUpdate = ", made_by", ", b.made_by::jsonb", ", made_by = excluded.made_by"
		}
		b.Queue("", `
			insert into `+tables.blocks+` (`+tables.item+`, block_id, node_id, position, type, text_sha256, excerpt, made_at, changed_revision, changed_at`+maker+`)
			select $1::uuid, b.id, '`+string(i.kind)+`/' || $1::uuid::text || '#' || b.id, b.position, b.type, b.sum, b.excerpt, $2, $3, $4`+makerValue+`
			from unnest($5::text[], $6::int[], $7::text[], $8::text[], $9::text[], $10::text[]) as b (id, position, type, sum, excerpt, made_by)
			on conflict (`+tables.item+`, block_id) do update set position = excluded.position, type = excluded.type, text_sha256 = excluded.text_sha256,
				excerpt = excluded.excerpt, changed_revision = excluded.changed_revision, changed_at = excluded.changed_at, removed_at = null`+makerUpdate,
			i.itemID, i.madeAt, revision, i.at, ids, positions, types, sums, excerpts, i.makersBefore())
		ids, positions, types, _, excerpts = itemBlockColumns(i.kept)
		b.Queue("", `
			update `+tables.blocks+` b set position = k.position, type = k.type, excerpt = k.excerpt
			from unnest($2::text[], $3::int[], $4::text[], $5::text[]) as k (id, position, type, excerpt)
			where b.`+tables.item+` = $1::uuid and b.block_id = k.id`, i.itemID, ids, positions, types, excerpts)
		var textIDs []string
		var texts []*string
		for index := range i.written {
			textIDs, texts = append(textIDs, i.written[index].id), append(texts, &i.written[index].text)
		}
		for _, id := range i.removed {
			textIDs, texts = append(textIDs, id), append(texts, nil)
		}
		b.Queue("", `
			insert into `+tables.texts+` (`+tables.item+`, block_id, revision, text)
			select $1::uuid, t.id, $2, t.text from unnest($3::text[], $4::text[]) as t (id, text)
			on conflict (`+tables.item+`, block_id, revision) do update set text = excluded.text`, i.itemID, revision, textIDs, texts)
	}
	i.queueBlockRefs(b)
	b.Queue("", `delete from refs_forms_owed where kind = $1 and id = $2::uuid`, string(i.kind), i.itemID)
	b.Queue("", `update `+tables.state+` set revision = $2, next_block = $3, body_sha256 = $4, owed_at = null,
		windows_owed_at = coalesce(windows_owed_at, now()) where `+tables.item+` = $1::uuid`, i.itemID, revision, i.nextBlock, i.bodySHA256)
}

func (i ItemIndexing) makersBefore() []*string {
	makers := make([]*string, len(i.written))
	for index, row := range i.written {
		if row.nodeType == AskAnswerPart && i.answeredBy != nil {
			encoded, _ := json.Marshal(model.Actor{Kind: "user", ID: *i.answeredBy})
			maker := string(encoded)
			makers[index] = &maker
		}
	}
	return makers
}

func tombstoneBefore(b *store.WriteBatch, tables itemTables, itemID string) {
	b.Queue("", `update `+tables.blocks+` set excerpt = '' where `+tables.item+` = $1::uuid and excerpt <> ''`, itemID)
	b.Queue("", `update `+tables.texts+` set text = null where `+tables.item+` = $1::uuid and text is not null`, itemID)
}

// itemBlockColumns is rows as the parallel arrays an unnest reads.
func itemBlockColumns(rows []itemBlockRow) (ids []string, positions []int32, types, sums, excerpts []string) {
	for _, row := range rows {
		ids = append(ids, row.id)
		positions = append(positions, int32(row.position))
		types = append(types, row.nodeType)
		sums = append(sums, row.sum)
		excerpts = append(excerpts, row.excerpt)
	}
	return ids, positions, types, sums, excerpts
}
