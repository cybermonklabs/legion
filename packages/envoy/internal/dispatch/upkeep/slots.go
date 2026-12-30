package upkeep

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type Slot struct{ Kind, Owner string }

func ItemSlot(kind, id string) Slot {
	if kind != "issue" {
		id, _, _ = strings.Cut(id, "#")
	}
	return Slot{Kind: kind, Owner: id}
}

const windowOwners = `with windows as materialized (
	select k.n, k.kind, case when pg_input_is_valid(k.parent, 'uuid') then k.parent::uuid end as parent
	from (
		select n, kind, case when kind = 'document_block' then split_part(id, '#', 1)
			else split_part(split_part(id, '#', 1), '/', 2) end as parent
		from unnest($1::text[], $2::text[]) with ordinality as k(kind, id, n)
		where kind <> 'issue'
	) k
)
select w.n, case when a.issue_key is not null then 'issue' else 'artifact' end, coalesce(a.issue_key, a.id::text)
	from windows w join artifacts a on w.kind = 'document_block' and a.id = w.parent
union all select w.n, case when c.issue_key is not null then 'issue' else 'artifact' end, coalesce(c.issue_key, c.artifact_id::text)
	from windows w join comments c on w.kind = 'comment_block' and c.id = w.parent
	where c.issue_key is not null or c.artifact_id is not null
union all select w.n, 'issue', m.issue_key
	from windows w join messages m on w.kind = 'message_block' and m.id = w.parent
	where m.issue_key is not null
union all select w.n, case when a.issue_key is not null then 'issue' else 'artifact' end, coalesce(a.issue_key, a.artifact_id::text)
	from windows w join asks a on w.kind = 'ask_part' and a.id = w.parent
	where a.issue_key is not null or a.artifact_id is not null`

// ItemOwners answers, for each search item of kinds and ids in order, the owner whose lock a write
// of that item holds: an issue's own key, and for a window the issue, or else the document, that
// holds its document, comment, message or ask. An item with no such owner answers the zero Owner.
func ItemOwners(ctx context.Context, q store.OwnerLocker, kinds, ids []string) ([]store.Owner, error) {
	owners := make([]store.Owner, len(kinds))
	windows := false
	for i, kind := range kinds {
		if kind == "issue" {
			owners[i] = store.IssueOwner(ids[i])
		} else {
			windows = true
		}
	}
	if !windows {
		return owners, nil
	}
	rows, err := q.Query(ctx, windowOwners, kinds, ids)
	if err != nil {
		return nil, fmt.Errorf("read the owners of search windows: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var n int64
		var owner store.Owner
		if err := rows.Scan(&n, &owner.Kind, &owner.Key); err != nil {
			return nil, fmt.Errorf("read the owners of search windows: %w", err)
		}
		owners[n-1] = owner
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the owners of search windows: %w", err)
	}
	return owners, nil
}

// TakeItemOwners tries, on q and without waiting, the owner lock of each item of kinds and ids (see
// ItemOwners), and answers the indices of the items a write may touch: each item whose owner it took
// and each item that has no owner. On a pool each try's lock ends with its statement, so there it
// only reads which owners another writer holds.
func TakeItemOwners(ctx context.Context, q store.OwnerLocker, kinds, ids []string) ([]int, error) {
	owners, err := ItemOwners(ctx, q, kinds, ids)
	if err != nil {
		return nil, err
	}
	wanted := make([]store.Owner, 0, len(owners))
	listed := make(map[store.Owner]bool, len(owners))
	for _, owner := range owners {
		if owner.Key != "" && !listed[owner] {
			listed[owner] = true
			wanted = append(wanted, owner)
		}
	}
	took, err := store.TryLockOwners(ctx, q, wanted...)
	if err != nil {
		return nil, err
	}
	taken := make(map[store.Owner]bool, len(took))
	for _, owner := range took {
		taken[owner] = true
	}
	kept := make([]int, 0, len(owners))
	for i, owner := range owners {
		if owner.Key == "" || taken[owner] {
			kept = append(kept, i)
		}
	}
	return kept, nil
}

type slotWriter interface {
	Exec(context.Context, string, ...any) (pgconn.CommandTag, error)
}

func LockSlots(ctx context.Context, tx slotWriter, slots ...Slot) error {
	if len(slots) == 0 {
		return nil
	}
	args := make([]string, 2*len(slots))
	kinds, owners := args[:len(slots)], args[len(slots):]
	for i, slot := range slots {
		kinds[i], owners[i] = slot.Kind, slot.Owner
	}
	_, err := tx.Exec(ctx, `select public.search_upkeep_touch_slots(array(
		select public.search_upkeep_slot(kind, owner) from unnest($1::text[], $2::text[]) as k(kind, owner)))`, kinds, owners)
	if err != nil {
		return fmt.Errorf("lock search upkeep slots: %w", err)
	}
	return nil
}

// LockIssues takes the owner lock of each issue in keys that no other transaction holds, without
// waiting, then the search upkeep slots of the issues it took, and returns their keys in order.
// A caller applies only those issues and leaves the others for a later pass: waiting for one
// owner lock while it holds others would queue every write to those issues behind it.
func LockIssues(ctx context.Context, tx pgx.Tx, keys []string) ([]string, error) {
	owners := make([]store.Owner, len(keys))
	for i, key := range keys {
		owners[i] = store.IssueOwner(key)
	}
	held, err := store.TryLockOwners(ctx, tx, owners...)
	if err != nil {
		return nil, err
	}
	taken, slots := make([]string, len(held)), make([]Slot, len(held))
	for i, owner := range held {
		taken[i], slots[i] = owner.Key, ItemSlot("issue", owner.Key)
	}
	slices.Sort(taken)
	return taken, LockSlots(ctx, tx, slots...)
}
