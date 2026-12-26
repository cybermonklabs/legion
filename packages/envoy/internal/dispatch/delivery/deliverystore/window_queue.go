package deliverystore

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/delivery/deliverydata"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var windowQueueFailure = store.NewStatement("delivery.windowQueueFailure", `update pull_request_window_facts
	set unread = array(select distinct u from unnest(unread || $2::text[]) u where not (u = any($3::text[])) order by u),
		unread_causes = (coalesce(unread_causes, '{}'::jsonb) - ($2::text[] || $3::text[] || '{}'::text[])) || coalesce($5::jsonb, '{}'::jsonb),
		queue_retry_at = clock_timestamp() + $4::bigint * interval '1 millisecond'
	where repo = $1 and (queued or queue_request is not null) returning number`, store.Write)
var windowQueueSequence = store.NewStatement("delivery.windowQueueSequence", `select case when is_called then last_value else 0 end from merge_window_queue_requests`, store.Read)
var windowQueueMember = store.NewStatement("delivery.windowQueueMember", `insert into pull_request_window_facts (repo, number, head_sha, queued, queue_head) values ($1, $2, $3, true, $3)
	on conflict (repo, number) do update
	set queued = true, queue_head = excluded.queue_head, queue_request = null, queue_retry_at = null,
		unread = array(select distinct u from unnest(pull_request_window_facts.unread || $4::text[]) u where not (u = any($5::text[])) order by u),
		unread_causes = (coalesce(pull_request_window_facts.unread_causes, '{}'::jsonb) - ($4::text[] || $5::text[] || '{}'::text[])) || coalesce(null::jsonb, '{}'::jsonb)
	where (pull_request_window_facts.queue_request is null or pull_request_window_facts.queue_request <= $6)
		and (not pull_request_window_facts.queued or pull_request_window_facts.queue_head <> excluded.queue_head
			or pull_request_window_facts.queue_request is not null or pull_request_window_facts.queue_retry_at is not null
			or pull_request_window_facts.unread && $5::text[])`, store.Write)
var windowQueueNewer = store.NewStatement("delivery.windowQueueNewer", `update pull_request_window_facts
	set unread = array(select distinct u from unnest(unread || '{}'::text[]) u where not (u = any($2::text[])) order by u),
		unread_causes = (coalesce(unread_causes, '{}'::jsonb) - ('{}'::text[] || $2::text[] || '{}'::text[])) || coalesce(null::jsonb, '{}'::jsonb)
	where repo = $1 and queue_request > $3 and $2::text[] && unread`, store.Write)
var windowQueueAbsent = store.NewStatement("delivery.windowQueueAbsent", `update pull_request_window_facts set queued = false, queue_head = '',
	queue_request = null, queue_retry_at = null,
	unread = array(select distinct u from unnest(unread || '{}'::text[]) u where not (u = any($3::text[])) order by u),
	unread_causes = (coalesce(unread_causes, '{}'::jsonb) - ('{}'::text[] || $3::text[] || '{}'::text[])) || coalesce(null::jsonb, '{}'::jsonb)
	where repo = $1 and not (number = any($2::integer[])) and (queue_request is null or queue_request <= $4)
		and (queued or unread && $3::text[] or queue_request is not null)`, store.Write)
var windowQueueUnnamed = store.NewStatement("delivery.windowQueueUnnamed", `update pull_request_window_facts
	set unread = array(select distinct u from unnest(unread || $3::text[]) u where not (u = any('{}'::text[])) order by u),
		unread_causes = (coalesce(unread_causes, '{}'::jsonb) - ($3::text[] || '{}'::text[] || '{}'::text[])) || coalesce($4::jsonb, '{}'::jsonb)
	where repo = $1 and not (number = any($2::integer[])) and queued and (queue_request is null or queue_request <= $7)
		and (not (unread && $3::text[]) or unread_causes->>$5 is distinct from $6)`, store.Write)
var windowQueueClearRetry = store.NewStatement("delivery.windowQueueClearRetry", `update pull_request_window_facts set queue_retry_at = null where repo = $1 and queue_retry_at is not null`, store.Write)
var windowQueueUnnamedNumbers = store.NewStatement("delivery.windowQueueUnnamedNumbers", `select number from pull_request_window_facts where repo = $1 and not (number = any($2::integer[])) and queued and (queue_request is null or queue_request <= $3)`, store.Read)
var windowQueueGroup = store.NewStatement("delivery.windowQueueGroup", `insert into merge_window_merge_groups (repo, head_sha, head_ref, base_sha) values ($1, $2, '', $3) on conflict (repo, head_sha) do nothing`, store.Write)
var windowQueueDestroyGroups = store.NewStatement("delivery.windowQueueDestroyGroups", `update merge_window_merge_groups set destroyed_at = $3 where repo = $1 and destroyed_at is null and not (head_sha = any($2::text[])) and received_at < $3::timestamptz - interval '1 hour'`, store.Write)
var windowQueuePruneGroups = store.NewStatement("delivery.windowQueuePruneGroups", `delete from merge_window_merge_groups where repo = $1 and destroyed_at < $2::timestamptz - $3::interval`, store.Write)
var windowQueuePrevious = store.NewStatement("delivery.windowQueuePrevious", `select entries from merge_window_queues where repo = $1`, store.Read)
var windowQueueHeld = store.NewStatement("delivery.windowQueueHeld", `select head_sha from merge_window_verdicts where repo = $1 and conclusion = 'failure' and head_sha = any($2::text[])`, store.Read)
var windowQueueWrite = store.NewStatement("delivery.windowQueueWrite", `insert into merge_window_queues (repo, read_at, entries) values ($1, $2, $3) on conflict (repo) do update set read_at = excluded.read_at, entries = excluded.entries`, store.Write)
var windowQueueReadWrite = store.NewStatement("delivery.windowQueueReadWrite", `insert into merge_bot_queue_reads (repo, read_at, groups) values ($1, $2, $3) on conflict (repo, read_at) do update set groups = excluded.groups`, store.Write)
var windowQueueReadPrune = store.NewStatement("delivery.windowQueueReadPrune", `delete from merge_bot_queue_reads where repo = $1 and read_at < $2::timestamptz - $3::interval`, store.Write)

func WindowQueueFailure(ctx context.Context, db any, args ...any) ([]int, error) {
	return WithTx(ctx, db, func(tx pgx.Tx) ([]int, error) {
		rows, err := windowQueueFailure.Query(ctx, tx, args...)
		if err != nil {
			return nil, err
		}
		return pgx.CollectRows(rows, func(row pgx.CollectableRow) (int, error) {
			var number int
			err := row.Scan(&number)
			return number, err
		})
	})
}

func WindowQueueSequence(ctx context.Context, db any) (int64, error) {
	return WithTx(ctx, db, func(tx pgx.Tx) (int64, error) {
		var sequence int64
		err := windowQueueSequence.QueryRow(ctx, tx).Scan(&sequence)
		return sequence, err
	})
}

func WindowQueueMember(ctx context.Context, tx pgx.Tx, args ...any) error {
	_, err := windowQueueMember.Exec(ctx, tx, args...)
	return err
}
func WindowQueueNewer(ctx context.Context, tx pgx.Tx, args ...any) error {
	_, err := windowQueueNewer.Exec(ctx, tx, args...)
	return err
}
func WindowQueueAbsent(ctx context.Context, tx pgx.Tx, args ...any) error {
	_, err := windowQueueAbsent.Exec(ctx, tx, args...)
	return err
}
func WindowQueueUnnamed(ctx context.Context, tx pgx.Tx, args ...any) error {
	_, err := windowQueueUnnamed.Exec(ctx, tx, args...)
	return err
}
func WindowQueueClearRetry(ctx context.Context, tx pgx.Tx, repo string) error {
	_, err := windowQueueClearRetry.Exec(ctx, tx, repo)
	return err
}
func WindowQueueUnnamedNumbers(ctx context.Context, tx pgx.Tx, args ...any) ([]int, error) {
	rows, err := windowQueueUnnamedNumbers.Query(ctx, tx, args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (int, error) {
		var number int
		err := row.Scan(&number)
		return number, err
	})
}
func WindowQueueGroup(ctx context.Context, tx pgx.Tx, args ...any) error {
	_, err := windowQueueGroup.Exec(ctx, tx, args...)
	return err
}
func WindowQueueDestroyGroups(ctx context.Context, tx pgx.Tx, args ...any) error {
	_, err := windowQueueDestroyGroups.Exec(ctx, tx, args...)
	return err
}
func WindowQueuePruneGroups(ctx context.Context, tx pgx.Tx, args ...any) error {
	_, err := windowQueuePruneGroups.Exec(ctx, tx, args...)
	return err
}

func RecordWindowQueue(ctx context.Context, tx pgx.Tx, repo string, started time.Time, entries []deliverydata.WindowQueueEntry) error {
	var last []deliverydata.WindowQueueEntry
	if err := windowQueuePrevious.QueryRow(ctx, tx, repo).Scan(&last); err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	var found []int
	var heads []string
	for k, entry := range entries {
		if entry.Number == 0 {
			continue
		}
		if at := slices.IndexFunc(last, func(e deliverydata.WindowQueueEntry) bool { return e.Number == entry.Number && e.Head == entry.Head }); at >= 0 {
			entries[k].AgainstHeld = last[at].AgainstHeld
			continue
		}
		found = append(found, k)
		heads = append(heads, entry.Head)
	}
	if len(found) > 0 {
		rows, err := windowQueueHeld.Query(ctx, tx, repo, heads)
		if err != nil {
			return err
		}
		held, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (string, error) {
			var head string
			err := row.Scan(&head)
			return head, err
		})
		if err != nil {
			return err
		}
		for _, k := range found {
			if slices.Contains(held, entries[k].Head) {
				entries[k].AgainstHeld = true
			}
		}
	}
	_, err := windowQueueWrite.Exec(ctx, tx, repo, started, entries)
	return err
}

type windowQueueReadGroup struct {
	GroupSHA string                 `json:"group_sha,omitempty"`
	Entries  []windowQueueReadEntry `json:"entries"`
}
type windowQueueReadEntry struct {
	Number   int    `json:"number,omitempty"`
	Head     string `json:"head,omitempty"`
	Position int    `json:"position"`
}

func RecordQueueRead(ctx context.Context, tx pgx.Tx, repo string, started time.Time, entries []deliverydata.WindowQueueEntry) error {
	groups := []windowQueueReadGroup{}
	at := map[string]int{}
	for _, entry := range entries {
		k, found := at[entry.Group]
		if !found {
			k = len(groups)
			at[entry.Group] = k
			groups = append(groups, windowQueueReadGroup{GroupSHA: entry.Group})
		}
		groups[k].Entries = append(groups[k].Entries, windowQueueReadEntry{Number: entry.Number, Head: entry.Head, Position: entry.Position})
	}
	if _, err := windowQueueReadWrite.Exec(ctx, tx, repo, started, groups); err != nil {
		return err
	}
	_, err := windowQueueReadPrune.Exec(ctx, tx, repo, started, 30*24*time.Hour)
	return err
}
