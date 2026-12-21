package docs

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type OwnerItemState string

const (
	OwnerItemOpen    OwnerItemState = "open"
	OwnerItemWaiting OwnerItemState = "waiting"
	OwnerItemDone    OwnerItemState = "done"
	OwnerItemDropped OwnerItemState = "dropped"
)

type OwnerItemWaitKind string

const (
	OwnerItemWaitAsk         OwnerItemWaitKind = "ask"
	OwnerItemWaitIssue       OwnerItemWaitKind = "issue"
	OwnerItemWaitPullRequest OwnerItemWaitKind = "pull_request"
	OwnerItemWaitTime        OwnerItemWaitKind = "time"
)

type OwnerItemWait struct {
	Kind OwnerItemWaitKind `json:"kind" enum:"ask,issue,pull_request,time"`
	Ref  string            `json:"ref,omitempty"`
}

type OwnerItemRequest struct {
	Person string `json:"person"`
	Link   string `json:"link"`
}

type OwnerItemDecision struct {
	Person    string `json:"person"`
	Link      string `json:"link"`
	Confirmed bool   `json:"confirmed"`
}

type OwnerItem struct {
	ItemID        string             `json:"item_id"`
	Issue         string             `json:"issue"`
	BlockID       string             `json:"block_id"`
	Title         string             `json:"title"`
	State         OwnerItemState     `json:"state,omitempty" enum:"open,waiting,done,dropped"`
	HolderSession string             `json:"holder_session,omitempty"`
	WaitsOn       *OwnerItemWait     `json:"waits_on,omitempty"`
	CheckAt       *time.Time         `json:"check_at,omitempty"`
	EvidenceURL   string             `json:"evidence_url,omitempty"`
	Reason        string             `json:"reason,omitempty"`
	DecidedBy     *OwnerItemDecision `json:"decided_by,omitempty"`
	RequestedBy   *OwnerItemRequest  `json:"requested_by,omitempty"`
	Revision      int64              `json:"revision,omitempty"`
	RemovedAt     *time.Time         `json:"removed_at,omitempty"`
	UpdatedAt     time.Time          `json:"updated_at,omitzero"`
	UpdatedBy     model.Actor        `json:"updated_by,omitzero"`
}

// ReadOwnerItems includes removed items; only superseded incarnations stay in history alone.
func ReadOwnerItems(ctx context.Context, q store.Queryer, issue string) ([]OwnerItem, error) {
	rows, err := q.Query(ctx, `
		select item_id::text, issue_key, block_id, title, state, holder_session, waits_on, check_at,
			evidence_url, reason, decided_by, requested_by, revision, removed_at, updated_at, updated_by
		from plan_owner_items where issue_key = $1 and archived_at is null order by block_id
	`, issue)
	if err != nil {
		return nil, fmt.Errorf("read owner items of %s: %w", issue, err)
	}
	items, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (OwnerItem, error) {
		var item OwnerItem
		err := row.Scan(&item.ItemID, &item.Issue, &item.BlockID, &item.Title, &item.State, &item.HolderSession,
			&item.WaitsOn, &item.CheckAt, &item.EvidenceURL, &item.Reason, &item.DecidedBy, &item.RequestedBy,
			&item.Revision, &item.RemovedAt, &item.UpdatedAt, &item.UpdatedBy)
		return item, err
	})
	if err != nil {
		return nil, fmt.Errorf("read owner items of %s: %w", issue, err)
	}
	return items, nil
}

// FirstOwnerItemRequester returns the first person recorded as requesting the item.
func FirstOwnerItemRequester(ctx context.Context, q store.Queryer, itemID string) (string, error) {
	var person string
	if err := q.QueryRow(ctx, `
		select coalesce((
			select item->'requested_by'->>'person'
			from plan_owner_item_history
			where item_id = $1 and item->'requested_by'->>'person' <> ''
			order by revision limit 1
		), '')
	`, itemID).Scan(&person); err != nil {
		return "", fmt.Errorf("read first requester of owner item %s: %w", itemID, err)
	}
	return person, nil
}

const ownerItemHistoryInsert = `
	insert into plan_owner_item_history (item_id, revision, changed_at, actor, item)
	select item_id, revision, updated_at, updated_by, to_jsonb(changed) from changed`

// SaveOwnerItem writes a check-in's next revision, never a block's title or removal. The caller
// holds the issue owner lock and has excluded the tasks of the selected Legion plan.
func SaveOwnerItem(ctx context.Context, tx pgx.Tx, item OwnerItem, expectedRevision int64) (bool, error) {
	if item.Revision != expectedRevision+1 {
		return false, nil
	}
	tag, err := tx.Exec(ctx, `
		with changed as (
			update plan_owner_items set state = $4, holder_session = $5, waits_on = $6, check_at = $7,
				evidence_url = $8, reason = $9, decided_by = $10, requested_by = $11,
				revision = $12, updated_at = $13, updated_by = $14
			where item_id = $1 and issue_key = $2 and revision = $3 and archived_at is null
			returning *
		)`+ownerItemHistoryInsert,
		item.ItemID, item.Issue, expectedRevision, item.State, item.HolderSession, item.WaitsOn, item.CheckAt,
		item.EvidenceURL, item.Reason, item.DecidedBy, item.RequestedBy, item.Revision, item.UpdatedAt, item.UpdatedBy.Recorded())
	if err != nil {
		return false, fmt.Errorf("save owner item %s: %w", item.ItemID, err)
	}
	return tag.RowsAffected() == 1, nil
}

func reconcileOwnerItems(ctx context.Context, tx pgx.Tx, issue string, titles map[string]string, selected []string, at time.Time, actor model.Actor) error {
	return store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
		queueOwnerItems(b, issue, titles, selected, at, actor)
		return nil
	})
}

// queueOwnerItems keeps tombstones for later restoration. Once Legion takes a block id, an old
// owner item for it must not return when Legion stops selecting it; only a live block can make a
// new owner item then. A removed terminal item likewise cannot lend its identity to new work.
func queueOwnerItems(b *store.WriteBatch, issue string, titles map[string]string, selected []string, at time.Time, actor model.Actor) {
	ids, words := make([]string, 0, len(titles)), make([]string, 0, len(titles))
	for id, title := range titles {
		ids = append(ids, id)
		words = append(words, title)
	}
	args := []any{issue, ids, words, selected, at, actor.Recorded()}
	b.Queue("reconcile existing plan owner items", `
		with tasks as (select * from unnest($2::text[], $3::text[]) as t(block_id, title)),
		changes as (
			select i.item_id, coalesce(t.title, i.title) as title,
				case when t.block_id is null then coalesce(i.removed_at, $5) end as removed_at,
				case when i.block_id = any(coalesce($4::text[], '{}'))
					or (t.block_id is not null and i.removed_at is not null and i.state in ('done', 'dropped'))
				then $5::timestamptz end as archived_at
			from plan_owner_items i left join tasks t using (block_id)
			where i.issue_key = $1 and i.archived_at is null
		), changed as (
			update plan_owner_items i set title = case when c.archived_at is null then c.title else i.title end,
				removed_at = case when c.archived_at is null then c.removed_at else i.removed_at end,
				archived_at = c.archived_at, revision = i.revision + 1, updated_at = $5, updated_by = $6
			from changes c where i.item_id = c.item_id and (c.archived_at is not null
				or i.title is distinct from c.title or i.removed_at is distinct from c.removed_at)
			returning i.*
		)`+ownerItemHistoryInsert, args...)
	if len(titles) == 0 {
		return
	}
	// A check-in may address the block instead of the item ID. Its earlier revisions must
	// stay stale even if that block ID now refers to a different item.
	b.Queue("register new plan owner items", `
		with changed as (
			insert into plan_owner_items (issue_key, block_id, title, state, revision, updated_at, updated_by)
			select $1, t.block_id, t.title, 'open', coalesce((
				select max(prior.revision) from plan_owner_items prior
				where prior.issue_key = $1 and prior.block_id = t.block_id
			), 0) + 1, $5, $6
			from unnest($2::text[], $3::text[]) as t(block_id, title)
			where not (t.block_id = any(coalesce($4::text[], '{}')))
				and not exists (
					select 1 from plan_owner_items i
					where i.issue_key = $1 and i.block_id = t.block_id and i.archived_at is null
				)
			returning *
		)`+ownerItemHistoryInsert, args...)
}
