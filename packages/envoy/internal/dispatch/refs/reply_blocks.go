package refs

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/itemblocks"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

func IndexItemIfOwed(ctx context.Context, tx pgx.Tx, kind ItemKind, itemID string, origins text.Origins) (bool, error) {
	repair, err := PlanItemIfOwed(ctx, tx, kind, itemID, origins)
	if err != nil {
		return false, err
	}
	if !repair.Owed() {
		return false, nil
	}
	if err := repair.Write(ctx, tx); err != nil {
		return false, err
	}
	return true, nil
}

type ItemRepair struct {
	kind     ItemKind
	itemID   string
	owed     bool
	mentions bool
	indexing ItemIndexing
	refs     Replacement
}

func PlanItemIfOwed(ctx context.Context, q store.Queryer, kind ItemKind, itemID string, origins text.Origins) (ItemRepair, error) {
	var query string
	switch kind {
	case ItemAsk:
		return planAskIfOwed(ctx, q, itemID, origins)
	case ItemComment:
		query = `
			select c.body, coalesce(c.edited_at, c.created_at), true,
			       s.comment_id is not null, s.owed_at is not null, s.body_sha256, c.author
			from comments c left join comment_block_state s on s.comment_id = c.id
			where c.id = $1::uuid`
	case ItemMessage:
		query = `
			select m.body, coalesce(m.edited_at, m.created_at), m.issue_key is not null,
			       s.message_id is not null, s.owed_at is not null, s.body_sha256, m.author
			from messages m left join message_block_state s on s.message_id = m.id
			where m.id = $1::uuid`
	default:
		return ItemRepair{}, fmt.Errorf("index the blocks of %s %s: not an item kind", kind, itemID)
	}
	var body string
	var writtenAt time.Time
	var mentions, stated, owed bool
	var sum *string
	var author []byte
	if err := q.QueryRow(ctx, query, itemID).Scan(&body, &writtenAt, &mentions, &stated, &owed, &sum, &author); err != nil {
		return ItemRepair{}, fmt.Errorf("read the block state of %s %s: %w", kind, itemID, err)
	}
	if stated && !owed && sum != nil && *sum == itemblocks.BodySHA256(body) {
		return ItemRepair{kind: kind, itemID: itemID}, nil
	}
	repair := ItemRepair{kind: kind, itemID: itemID, owed: true, mentions: mentions}
	var located []text.Located
	if mentions {
		writer, err := writerOf(author)
		if err != nil {
			return ItemRepair{}, fmt.Errorf("read the author of %s %s: %w", kind, itemID, err)
		}
		located = NewReader(ctx, q, writer, string(kind), itemID, origins).Mentions(body)
	}
	index, err := ReadItemIndex(ctx, q, kind, itemID)
	if err != nil {
		return ItemRepair{}, fmt.Errorf("index the blocks of %s %s: %w", kind, itemID, err)
	}
	if repair.indexing, err = PlanItemIndex(index, kind, itemID, body, origins, writtenAt, located, nil); err != nil {
		return ItemRepair{}, fmt.Errorf("index the blocks of %s %s: %w", kind, itemID, err)
	}
	if !mentions {
		return repair, nil
	}
	if repair.refs, err = PlanReplace(ctx, q, string(kind), itemID, text.Refs(located), &writtenAt); err != nil {
		return ItemRepair{}, fmt.Errorf("index %s %s: %w", kind, itemID, err)
	}
	repair.refs = repair.refs.SettlingForms()
	return repair, nil
}

func (r ItemRepair) Owed() bool {
	return r.owed
}

func (r ItemRepair) Queue(b *store.WriteBatch) {
	if !r.owed {
		return
	}
	r.indexing.Queue(b)
	if r.mentions {
		r.refs.Queue(b)
	}
}

func (r ItemRepair) Write(ctx context.Context, tx pgx.Tx) error {
	if !r.owed {
		return nil
	}
	if err := store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
		r.Queue(b)
		return nil
	}); err != nil {
		return fmt.Errorf("index the blocks of %s %s: %w", r.kind, r.itemID, err)
	}
	return nil
}

func (r ItemRepair) Block(blockID string) (nodeID, excerpt string, found bool) {
	return r.indexing.Block(blockID)
}

func (r ItemRepair) BlockText(blockID string) (text string, found bool) {
	return r.indexing.BlockText(blockID)
}

func CurrentItemBlock(ctx context.Context, q store.Queryer, who model.Actor, kind ItemKind, itemID, blockID string) (nodeID, excerpt string, found bool, err error) {
	tables, err := kind.tables()
	if err != nil {
		return "", "", false, err
	}
	err = q.QueryRow(ctx, `
		select b.node_id, b.excerpt from `+tables.blocks+` b
		where b.`+tables.item+` = $1::uuid and b.block_id = $2 and b.position is not null
		  and `+VisibleKind(string(kind), "b."+tables.item+"::text", "$3")+`
	`, itemID, blockID, VisibilityArg(who)).Scan(&nodeID, &excerpt)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", "", false, nil
	}
	if err != nil {
		return "", "", false, fmt.Errorf("read block %s of %s %s: %w", blockID, kind, itemID, err)
	}
	return nodeID, excerpt, true, nil
}

func ItemBlockRef(kind ItemKind, issueKey *string, project, slug, itemID, blockID string) string {
	return BlockRef(itemRef(string(kind), issueKey, project, slug, itemID), blockID)
}

func ReplyBlocks(ctx context.Context, q store.Queryer, who model.Actor, kind ItemKind, replyIDs []string, seesStatusProject func(string) bool) (map[string]*model.ReplyBlock, error) {
	blocks := make(map[string]*model.ReplyBlock)
	if len(replyIDs) == 0 {
		return blocks, nil
	}
	query, err := ReplyBlocksStatement(kind)
	if err != nil {
		return nil, err
	}
	rows, err := q.Query(ctx, query, replyIDs, VisibilityArg(who))
	if err != nil {
		return nil, fmt.Errorf("read the blocks %s replies name: %w", kind, err)
	}
	defer rows.Close()
	for rows.Next() {
		replyID, block, err := ScanReplyBlock(rows, kind, seesStatusProject)
		if err != nil {
			return nil, err
		}
		blocks[replyID] = block
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the blocks %s replies name: %w", kind, err)
	}
	return blocks, nil
}

func ReplyBlocksStatement(kind ItemKind) (string, error) {
	tables, err := kind.tables()
	if err != nil {
		return "", fmt.Errorf("read reply blocks of %s: not an item kind", kind)
	}
	replies, _ := repliesFrom(kind).tables()
	owner, joins := `coalesce(a.project_key, ''), coalesce(a.slug, '')`, `
			left join lateral (
				select a.project_key, a.slug from artifacts a
				where r.issue_key is null and r.artifact_id is not null and a.id = r.artifact_id limit 1
			) a on true`
	if repliesFrom(kind) == ItemMessage {
		owner, joins = `'', ''`, ``
	}
	statusBody := "null::text"
	if kind == ItemComment {
		statusBody = `case when post.author->>'kind' = 'system' and post.author->>'id' = ` +
			store.QuoteLiteral(contracts.DispatchStatusCommentActor) + ` then post.body end`
	}
	return `
		select r.id::text, b.node_id, b.block_id, b.excerpt, b.position is null, b.` + tables.item + `::text,
		       r.issue_key, ` + owner + `, r.replies_to_quote, r.replies_to_occurrence, ` + statusBody + `, ` + kind.postMarkColumns("post") + `
		from ` + replies.items + ` r
		join ` + tables.blocks + ` b on b.node_id = r.replies_to_block
		join ` + tables.items + ` post on post.id = b.` + tables.item + joins + `
		where r.id = any($1::uuid[]) and r.replies_to_block is not null
		  and ` + VisibleKind(string(kind), "b."+tables.item+"::text", "$2"), nil
}

func ScanReplyBlock(row pgx.Row, kind ItemKind, seesStatusProject func(string) bool) (string, *model.ReplyBlock, error) {
	var replyID, itemID, project, slug string
	var issueKey, quote, generatedBody *string
	var occurrence *int
	var marks postMarks
	block := model.ReplyBlock{}
	if err := row.Scan(append([]any{&replyID, &block.Node, &block.BlockID, &block.Text, &block.Removed, &itemID, &issueKey, &project, &slug, &quote, &occurrence, &generatedBody}, marks.targets()...)...); err != nil {
		return "", nil, fmt.Errorf("scan the block a %s reply names: %w", kind, err)
	}
	var err error
	if block.DeletedAt, block.DeletedBy, err = marks.deleted(); err != nil {
		return "", nil, fmt.Errorf("the %s block %s: %w", kind, block.Node, err)
	}
	if generatedBody != nil && seesStatusProject != nil {
		if _, changed := contracts.RedactDispatchStatusComment(*generatedBody, seesStatusProject); changed {
			block.Text, quote, occurrence = "", nil, nil
		}
	}
	if block.DeletedAt == nil {
		block.Quote, block.Occurrence = quote, occurrence
	}
	block.EditedAt = marks.editedAt
	block.Ref = BlockRef(itemRef(string(kind), issueKey, project, slug, itemID), block.BlockID)
	return replyID, &block, nil
}
