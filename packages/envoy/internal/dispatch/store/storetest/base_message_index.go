package storetest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/itemblocks"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/text/mentions"
)

// The block index of a message that a base build writes and release 1 no longer does: release 1
// indexes, windows and deletes a moved post as its comment, and the mirror carries what it writes
// to the message side. A test of the moved posts that needs the base's own write of a message's
// index - the one the mirror carries the other way - writes it by SQL here, as the base's message
// arm of refs wrote it: its block state, its blocks and their links, its windows, and what its
// delete clears. Each write answers its error rather than failing the test, since it runs in the
// caller's transaction, which a test that stopped here would leave holding its connection.

// BaseMessageWriter is what the base's writes of a message's index run on: a transaction or a
// pool.
type BaseMessageWriter interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// BaseMessageMention is one link a block of a base message holds, as the base's index records it
// in message_block_refs: the block holding it, the link's kind and its target.
type BaseMessageMention struct {
	BlockID, Kind, ToKind, ToID string
}

// baseBlockExcerptRunes is how many runes of a block's text the base stored as its excerpt
// (refs.BlockExcerptRunes).
const baseBlockExcerptRunes = 480

// IndexBaseMessage writes in w the block index a base build writes of message id for the body its
// row holds, at `at`, as the base's message route and its block-index reconciliation write it:
// the body split into blocks (itemblocks.Split), each given the id it held or the next number
// (itemblocks.Align), a new or changed block written with `at` as its made_at and its changed_at,
// a kept one moved, a removed one given no position and `at` as its removed_at, the links of
// mentions written in message_block_refs, and the state row recording the body's sum, owing no
// index and owing the windows the base's window arm then writes (WindowBaseMessage). It settles
// what the base's write settles for the message in the same writes: its row of the whole
// grammar's queue (refs_grammar_owed), which the base's reconciliation of the message's own
// references settles, and its rows of the forms' queues, refs_forms_owed first and then the
// queues a delete from it relays into. A body equal to the one last indexed writes no block.
func IndexBaseMessage(ctx context.Context, w BaseMessageWriter, id string, at time.Time, origins text.Origins, mentions ...BaseMessageMention) error {
	var body string
	if err := w.QueryRow(ctx, `select body from messages where id = $1::uuid`, id).Scan(&body); err != nil {
		return fmt.Errorf("read the body of base message %s: %w", id, err)
	}
	stored, counter, err := storedBaseBlocks(ctx, w, id)
	if err != nil {
		return err
	}
	var sum *string
	if err := w.QueryRow(ctx, `select body_sha256 from message_block_state where message_id = $1::uuid`, id).Scan(&sum); err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return fmt.Errorf("read the block state of base message %s: %w", id, err)
	}
	next := itemblocks.Split(body)
	ids, _ := itemblocks.Align(stored, next, counter, nil)
	bodySum := itemblocks.BodySHA256(body)
	first := sum == nil
	exec := func(what, statement string, args ...any) error {
		if _, err := w.Exec(ctx, statement, args...); err != nil {
			return fmt.Errorf("%s of base message %s: %w", what, id, err)
		}
		return nil
	}
	if err := exec("create the block state", `insert into message_block_state (message_id) values ($1::uuid) on conflict do nothing`, id); err != nil {
		return err
	}
	if first || *sum != bodySum {
		byID := map[string]itemblocks.Stored{}
		for _, block := range stored {
			byID[block.ID] = block
		}
		var written, kept []int
		for position, block := range next {
			previous, held := byID[ids[position]]
			delete(byID, ids[position])
			if held && previous.Position >= 0 && previous.Hash == block.Hash {
				kept = append(kept, position)
				continue
			}
			written = append(written, position)
		}
		var removed []string
		for _, block := range stored {
			if _, untaken := byID[block.ID]; untaken && block.Position >= 0 {
				removed = append(removed, block.ID)
			}
		}
		if len(removed) > 0 {
			if err := exec("remove the blocks it no longer holds", `
				update message_blocks set position = null, removed_at = $2
				where message_id = $1::uuid and block_id = any($3)`, id, at, removed); err != nil {
				return err
			}
		}
		for _, position := range written {
			block := next[position]
			if err := exec("record a block", `
				insert into message_blocks (message_id, block_id, node_id, position, type, text_sha256, excerpt, made_at, changed_at)
				values ($1::uuid, $2, 'message/' || $1::uuid::text || '#' || $2, $3, $4, $5, $6, $7, $7)
				on conflict (message_id, block_id) do update set
					position = excluded.position, type = excluded.type, text_sha256 = excluded.text_sha256,
					excerpt = excluded.excerpt, changed_at = excluded.changed_at, removed_at = null`,
				id, ids[position], position, block.Type, block.Hash, baseBlockExcerpt(block.Text, origins), at); err != nil {
				return err
			}
		}
		for _, position := range kept {
			block := next[position]
			if err := exec("move an unchanged block", `
				update message_blocks set position = $3, type = $4, excerpt = $5
				where message_id = $1::uuid and block_id = $2`, id, ids[position], position, block.Type, baseBlockExcerpt(block.Text, origins)); err != nil {
				return err
			}
		}
	}
	if !first {
		blockIDs, kinds, toKinds, toIDs := baseMentionColumns(mentions)
		if err := exec("delete the block mentions it dropped", `
			delete from message_block_refs r
			where r.message_id = $1::uuid and not exists (
				select 1 from unnest($2::text[], $3::text[], $4::text[], $5::text[]) as p (block_id, kind, to_kind, to_id)
				where p.block_id = r.block_id and p.kind = r.kind and p.to_kind = r.to_kind and p.to_id = r.to_id)`,
			id, blockIDs, kinds, toKinds, toIDs); err != nil {
			return err
		}
	}
	if len(mentions) > 0 {
		blockIDs, kinds, toKinds, toIDs := baseMentionColumns(mentions)
		if err := exec("record the block mentions", `
			insert into message_block_refs (message_id, block_id, from_node, to_kind, to_id, kind, created_at, source_seq)
			select $1::uuid, p.block_id, 'message/' || $1::uuid::text || '#' || p.block_id, p.to_kind, p.to_id, p.kind,
			       coalesce(case when $7::boolean then r.created_at end, $6::timestamptz), case when $7::boolean then r.source_seq end
			from unnest($2::text[], $3::text[], $4::text[], $5::text[]) as p (block_id, kind, to_kind, to_id)
			left join refs r on r.from_kind = 'message' and r.from_id = $1::uuid::text and r.to_kind = p.to_kind and r.to_id = p.to_id
			on conflict (message_id, block_id, to_kind, to_id, kind) do nothing`,
			id, blockIDs, kinds, toKinds, toIDs, at, first); err != nil {
			return err
		}
	}
	if err := exec("record the blocks indexed", `
		with grammar as (delete from refs_grammar_owed where kind = 'message' and id = $1::uuid),
		     forms as (delete from refs_forms_owed where kind = 'message' and id = $1::uuid)
		update message_block_state set body_sha256 = $2, owed_at = null, windows_owed_at = coalesce(windows_owed_at, now())
		where message_id = $1::uuid`, id, bodySum); err != nil {
		return err
	}
	return exec("settle the relayed forms queues", `
		with seed as (delete from refs_decisions_forms_seed_owed where kind = 'message' and id = $1::uuid),
		     decisions as (delete from refs_decisions_forms_owed where kind = 'message' and id = $1::uuid),
		     store as (delete from refs_store_forms_owed where kind = 'message' and id = $1::uuid)
		delete from refs_result_forms_owed where kind = 'message' and id = $1::uuid`, id)
}

// WindowBaseMessage writes in w the windows of message id that a base build's window arm writes
// from the blocks its index holds: its body's blocks under the title of its issue, or under none
// for a message of no issue, each window enqueued to be embedded (embeddings_enqueue_window), the
// windows it no longer holds deleted, its window state stamped with the sum its blocks are indexed
// at, and the marker that owed them cleared.
func WindowBaseMessage(ctx context.Context, w BaseMessageWriter, id string) error {
	var body, title string
	if err := w.QueryRow(ctx, `
		select m.body, coalesce(i.title, '') from messages m left join issues i on i.key = m.issue_key where m.id = $1::uuid`,
		id).Scan(&body, &title); err != nil {
		return fmt.Errorf("read the text of base message %s: %w", id, err)
	}
	next := itemblocks.Split(body)
	rows, err := w.Query(ctx, `
		select block_id from message_blocks where message_id = $1::uuid and position is not null order by position`, id)
	if err != nil {
		return fmt.Errorf("read the blocks of base message %s: %w", id, err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return fmt.Errorf("read the blocks of base message %s: %w", id, err)
	}
	if len(ids) != len(next) {
		return fmt.Errorf("base message %s holds %d current blocks and its body splits into %d: index it first (IndexBaseMessage)", id, len(ids), len(next))
	}
	blocks := make([]itemblocks.WindowBlock, len(next))
	for index, block := range next {
		blocks[index] = itemblocks.WindowBlock{ID: ids[index], Type: block.Type, Text: block.Text}
	}
	return writeBaseWindows(ctx, w, id, itemblocks.Windows(title, blocks))
}

// TombstoneBaseMessage writes in w what a base build's delete of message id clears beside the
// index of its emptied body (IndexBaseMessage, run first): each block's stored excerpt and every
// window of the message, with its window state stamped and its marker cleared.
func TombstoneBaseMessage(ctx context.Context, w BaseMessageWriter, id string) error {
	if _, err := w.Exec(ctx, `
		update message_blocks set excerpt = '' where message_id = $1::uuid and excerpt <> ''`, id); err != nil {
		return fmt.Errorf("clear the stored excerpts of base message %s: %w", id, err)
	}
	return writeBaseWindows(ctx, w, id, nil)
}

// writeBaseWindows is the one statement a base build's window write of message id sends: the
// windows given, of kind message_block under the owner key message/<id>.
func writeBaseWindows(ctx context.Context, w BaseMessageWriter, id string, windows []itemblocks.Window) error {
	type row struct {
		Suffix string   `json:"suffix"`
		Text   string   `json:"text"`
		Covers []string `json:"covers"`
	}
	owner := "message/" + id
	rows := make([]row, len(windows))
	ids := make([]string, len(windows))
	for index, window := range windows {
		rows[index] = row{Suffix: window.IDSuffix, Text: window.Text, Covers: window.Covers}
		ids[index] = owner + "#" + window.IDSuffix
	}
	payload, err := json.Marshal(rows)
	if err != nil {
		return fmt.Errorf("encode the windows of base message %s: %w", id, err)
	}
	if _, err := w.Exec(ctx, `
		with state as (
			update message_block_state s set windows_owed_at = null
			where s.message_id = $4::uuid returning coalesce(s.body_sha256, '') as block_state
		),
		stamped as (
			insert into embedding_window_states (kind, owner_key, block_state, written_at)
			select 'message_block', $1::text, state.block_state, now() from state
			on conflict (kind, owner_key) do update set block_state = excluded.block_state, written_at = excluded.written_at
		),
		dropped as (
			delete from embeddings where kind = 'message_block' and split_part(id, '#', 1) = $1 and id <> all($3::text[])
		)
		select embeddings_enqueue_window('message_block', $1 || '#' || w.suffix, w.text, w.covers)
		from jsonb_to_recordset($2::jsonb) as w (suffix text, text text, covers text[])`,
		owner, payload, ids, id); err != nil {
		return fmt.Errorf("write the windows of base message %s: %w", id, err)
	}
	return nil
}

// storedBaseBlocks is every block message id ever held, as the base's index read them - current
// ones first in body order, then removed ones, the most recently removed first - and the next
// block number past the highest it holds.
func storedBaseBlocks(ctx context.Context, w BaseMessageWriter, id string) ([]itemblocks.Stored, int, error) {
	rows, err := w.Query(ctx, `
		select block_id, type, text_sha256, coalesce(position, -1) from message_blocks
		where message_id = $1::uuid
		order by position nulls last, removed_at desc, length(block_id), block_id`, id)
	if err != nil {
		return nil, 0, fmt.Errorf("read the blocks of base message %s: %w", id, err)
	}
	stored, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (itemblocks.Stored, error) {
		var block itemblocks.Stored
		err := row.Scan(&block.ID, &block.Type, &block.Hash, &block.Position)
		return block, err
	})
	if err != nil {
		return nil, 0, fmt.Errorf("read the blocks of base message %s: %w", id, err)
	}
	counter := 1
	for _, block := range stored {
		if number, err := strconv.Atoi(strings.TrimPrefix(block.ID, "b")); err == nil && number >= counter {
			counter = number + 1
		}
	}
	return stored, counter, nil
}

// baseBlockExcerpt is the excerpt the base stored of a block's text (refs.BlockExcerpt).
func baseBlockExcerpt(markdown string, origins text.Origins) string {
	return mentions.HeadRefsOfPiece(markdown, baseBlockExcerptRunes, "", origins)
}

// baseMentionColumns is mentions as the four arrays the base's statements unnest.
func baseMentionColumns(links []BaseMessageMention) (blockIDs, kinds, toKinds, toIDs []string) {
	for _, link := range links {
		blockIDs, kinds = append(blockIDs, link.BlockID), append(kinds, link.Kind)
		toKinds, toIDs = append(toKinds, link.ToKind), append(toIDs, link.ToID)
	}
	return blockIDs, kinds, toKinds, toIDs
}
