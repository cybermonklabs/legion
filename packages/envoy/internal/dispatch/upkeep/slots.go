package upkeep

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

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
func ItemOwners(ctx context.Context, q store.Queryer, kinds, ids []string) ([]store.Owner, error) {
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
func TakeItemOwners(ctx context.Context, q store.Queryer, kinds, ids []string) ([]int, error) {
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

const takeFreeSlots = `with asked as materialized (
	select n, public.search_upkeep_slot(kind, owner) as slot
	from unnest($1::text[], $2::text[]) with ordinality as k(kind, owner, n)
), taken as materialized (
	select public.search_upkeep_try_slots(array(select slot from asked)) as slots
)
select asked.n - 1 from asked, taken where asked.slot = any(taken.slots) order by asked.n`

func trySlots(ctx context.Context, tx pgx.Tx, kinds, ids []string) ([]int, error) {
	if len(kinds) == 0 {
		return nil, nil
	}
	slotKinds, owners := make([]string, len(kinds)), make([]string, len(kinds))
	for i, kind := range kinds {
		slot := ItemSlot(kind, ids[i])
		slotKinds[i], owners[i] = slot.Kind, slot.Owner
	}
	rows, err := tx.Query(ctx, takeFreeSlots, slotKinds, owners)
	if err != nil {
		return nil, fmt.Errorf("try search upkeep slots: %w", err)
	}
	taken, err := pgx.CollectRows(rows, pgx.RowTo[int])
	if err != nil {
		return nil, fmt.Errorf("try search upkeep slots: %w", err)
	}
	return taken, nil
}

// TakeItems takes, without waiting, the owner lock (see TakeItemOwners) and then the search upkeep
// slot of each item of kinds and ids, and answers, in ascending order, the indices of the items it
// may write. A caller leaves the others for a later pass: waiting for one item's lock while it holds
// others would queue every write to those items behind it. A writer takes a slot for each of its
// statements, in no order among them, and waits for each. So a worker that held one slot and waited
// for another could deadlock with that writer and make a save fail.
func TakeItems(ctx context.Context, tx pgx.Tx, kinds, ids []string) ([]int, error) {
	kept, err := TakeItemOwners(ctx, tx, kinds, ids)
	if err != nil {
		return nil, err
	}
	taken, err := trySlots(ctx, tx, pick(kinds, kept), pick(ids, kept))
	if err != nil {
		return nil, err
	}
	if len(kinds) == 2 && len(taken) == 0 || len(kept) != len(kinds) {
		probeTaken(ctx, tx, kinds, ids, kept, taken)
	}
	return pick(kept, taken), nil
}

func probeTaken(ctx context.Context, tx pgx.Tx, kinds, ids []string, owned, taken []int) {
	rows, err := tx.Query(ctx, `select concat_ws(' ', 'slot', s.slot, 'xmin', s.xmin, 'xmax', s.xmax, 'touched', s.touched, 'now', pg_current_xact_id_if_assigned())
		from unnest($1::text[], $2::text[]) k(kind, id) join search_upkeep_window_slots s on s.slot = public.search_upkeep_slot(k.kind, split_part(k.id, '#', 1))
		union all select concat_ws(' ', 'asked', k.id, public.search_upkeep_slot(k.kind, split_part(k.id, '#', 1))) from unnest($1::text[], $2::text[]) k(kind, id)
		union all select concat_ws(' | ', 'session', a.pid, a.backend_type, a.application_name, a.state, l.locks, left(regexp_replace(a.query, '\s+', ' ', 'g'), 200))
		from pg_stat_activity a
		left join lateral (select string_agg(concat_ws('/', locktype, mode, classid, objid, relation::regclass), ',') as locks
			from pg_locks l where l.pid = a.pid and l.granted and l.locktype in ('advisory', 'tuple', 'transactionid', 'extend')) l on true
		where a.datname = current_database() and a.pid <> pg_backend_pid()`, kinds, ids)
	if err != nil {
		fmt.Printf("PROBE error %v\n", err)
		return
	}
	lines, err := pgx.CollectRows(rows, pgx.RowTo[string])
	fmt.Printf("PROBE TAKE ids=%v owned=%v taken=%v err=%v\n", ids, owned, taken, err)
	for _, line := range lines {
		fmt.Printf("PROBE   %s %s\n", ids[0][:8], line)
	}
}

func pick[T any](values []T, indices []int) []T {
	picked := make([]T, len(indices))
	for i, k := range indices {
		picked[i] = values[k]
	}
	return picked
}

func without(items []item, taken []int) []item {
	var left []item
	for i, item := range items {
		if _, ok := slices.BinarySearch(taken, i); !ok {
			left = append(left, item)
		}
	}
	return left
}

// LockIssues takes the issues in keys that no other transaction holds (see TakeItems), and returns
// their keys in order.
func LockIssues(ctx context.Context, tx pgx.Tx, keys []string) ([]string, error) {
	kept, err := TakeItems(ctx, tx, slices.Repeat([]string{"issue"}, len(keys)), keys)
	if err != nil {
		return nil, err
	}
	taken := pick(keys, kept)
	slices.Sort(taken)
	return taken, nil
}
