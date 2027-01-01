package delivery

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type windowQueue struct {
	branch, base  string
	nameWithOwner string
	private       bool
	started       time.Time
}

const windowQueueEntryUnnamed = "GitHub answered an entry of the merge queue with no pull request"

func (r *WindowReconcile) readQueue(ctx context.Context, repo windowRepo, cost *windowPassCost) (windowQueue, error) {
	return r.readWindowQueue(ctx, repo, cost, true)
}

func (r *WindowReconcile) readQueueForCoverage(ctx context.Context, repo windowRepo, cost *windowPassCost) (windowQueue, error) {
	return r.readWindowQueue(ctx, repo, cost, false)
}

func (r *WindowReconcile) readWindowQueue(ctx context.Context, repo windowRepo, cost *windowPassCost, record bool) (read windowQueue, err error) {
	defer func() {
		if err == nil || !record {
			return
		}
		delay := WindowReconcileInterval
		if limit, limited := githubapp.AsRateLimit(err); limited {
			delay = max(delay, limit.Wait)
		}
		cause := fmt.Sprintf("the read of the merge queue failed: %v", err)
		writeCtx, cancel := r.clock.WithTimeout(context.WithoutCancel(ctx), time.Second)
		defer cancel()
		marked, writeErr := duty.CollectFenced(writeCtx, r.pool, pgx.RowTo[int], `
			update pull_request_window_facts
			set `+unreadSet("$2", "$3", "$5")+`,
				queue_retry_at = clock_timestamp() + $4::bigint * interval '1 millisecond'
			where repo = $1 and (queued or queue_request is not null)
			returning number`,
			repo.full, windowNames(mergewindow.UnreadQueue), windowNames(), delay.Milliseconds(), windowCauses(cause, mergewindow.UnreadQueue))
		for _, number := range marked {
			cost.leftUnread(repo.full, number, cause, mergewindow.UnreadQueue)
		}
		err = errors.Join(err, writeErr)
	}()
	var queued map[int]string
	groups := []string{}
	recorded := []windowQueueEntry{}
	everyPull, everyHead := true, true
	var answered int64
	if record {
		queued = make(map[int]string)
		if err := r.pool.QueryRow(ctx, `select case when is_called then last_value else 0 end from merge_window_queue_requests`).Scan(&answered); err != nil {
			return read, err
		}
	}
	var cursor *string
	for {
		var data struct {
			Repository *struct {
				NameWithOwner string `json:"nameWithOwner"`
				IsPrivate     bool   `json:"isPrivate"`
				Default       *struct {
					Name   string `json:"name"`
					Target *struct {
						OID string `json:"oid"`
					} `json:"target"`
				} `json:"defaultBranchRef"`
				Queue *struct {
					Entries struct {
						PageInfo windowPage `json:"pageInfo"`
						Nodes    []struct {
							Head *struct {
								OID string `json:"oid"`
							} `json:"headCommit"`
							Position int    `json:"position"`
							State    string `json:"state"`
							Pull     *struct {
								Number int    `json:"number"`
								Head   string `json:"headRefOid"`
							} `json:"pullRequest"`
						} `json:"nodes"`
					} `json:"entries"`
				} `json:"mergeQueue"`
			} `json:"repository"`
		}
		started, err := r.query(ctx, repo, `query($owner:String!,$name:String!,$cursor:String){repository(owner:$owner,name:$name){nameWithOwner isPrivate defaultBranchRef{name target{oid}} mergeQueue{entries(first:100,after:$cursor){pageInfo{hasNextPage endCursor} nodes{headCommit{oid} position state pullRequest{number headRefOid}}}}}rateLimit{cost}}`,
			windowPageVariables{Owner: repo.owner, Name: repo.name, Cursor: cursor}, &data, cost)
		if err != nil {
			return read, err
		}
		if read.started.IsZero() {
			read.started = started
		}
		if data.Repository == nil || data.Repository.Default == nil || data.Repository.Default.Target == nil {
			return read, errors.New("the default branch could not be read")
		}
		if _, _, splitErr := refs.SplitGitHubRepo(data.Repository.NameWithOwner); splitErr != nil {
			return read, errors.New("the repository's name could not be read")
		}
		read.branch, read.base = data.Repository.Default.Name, data.Repository.Default.Target.OID
		read.nameWithOwner, read.private = data.Repository.NameWithOwner, data.Repository.IsPrivate
		if data.Repository.Queue == nil {
			break
		}
		entries := data.Repository.Queue.Entries
		for _, entry := range entries.Nodes {
			item := windowQueueEntry{Position: entry.Position, State: entry.State}
			if entry.Pull != nil && entry.Pull.Head != "" {
				item.Number, item.Head = entry.Pull.Number, entry.Pull.Head
				if record {
					queued[item.Number] = item.Head
				}
			} else {
				everyPull = false
				cost.queueEntriesUnread++
			}
			if entry.Head != nil {
				item.Group = entry.Head.OID
				if record {
					groups = append(groups, item.Group)
				}
			} else if (entry.State != mergewindow.QueuedState && entry.State != "UNMERGEABLE") || item.Number == 0 {
				everyHead = false
			}
			if record {
				recorded = append(recorded, item)
			}
		}
		if !entries.PageInfo.HasNextPage {
			break
		}
		if cursor, err = nextWindowCursor(cursor, entries.PageInfo); err != nil {
			return read, err
		}
	}
	if !record {
		if !everyPull || !everyHead || read.branch == "" || read.base == "" {
			return read, errors.New("the readiness sweep did not read the complete merge queue and its base")
		}
		return read, nil
	}
	tx, err := duty.BeginFenced(ctx, r.pool, pgx.TxOptions{})
	if err != nil {
		return read, err
	}
	defer rollbackOnItsOwnContext(ctx, tx)
	// The facts rows lock in number order, as a staging's start (StartStaging) and a ruleset wake
	// (writeRulesetWake) take them, so none of them waits for a row the other holds while it holds
	// one the other waits for. numbers is never nil: pgx sends a nil slice as null, and the updates
	// below then match no row through `not (number = any($2))` where the queue is empty.
	numbers := make([]int, 0, len(queued))
	for number := range queued {
		numbers = append(numbers, number)
	}
	slices.Sort(numbers)
	if err := store.LockItemsOfRows(ctx, tx, store.PullRequestsOf(repo.full, numbers...), groups...); err != nil {
		return read, fmt.Errorf("lock the items of the queue of %s: %w", repo.full, err)
	}
	for _, number := range numbers {
		head := queued[number]
		if _, err := tx.Exec(ctx, `
			insert into pull_request_window_facts (repo, number, head_sha, queued, queue_head) values ($1, $2, $3, true, $3)
			on conflict (repo, number) do update
			set queued = true, queue_head = excluded.queue_head, queue_request = null, queue_retry_at = null,
				`+unreadSetOf("pull_request_window_facts.", "$4", "$5", "null")+`
			where (pull_request_window_facts.queue_request is null or pull_request_window_facts.queue_request <= $6)
				and (not pull_request_window_facts.queued or pull_request_window_facts.queue_head <> excluded.queue_head
					or pull_request_window_facts.queue_request is not null or pull_request_window_facts.queue_retry_at is not null
					or pull_request_window_facts.unread && $5::text[])`,
			repo.full, number, head, windowNames(), windowNames(mergewindow.UnreadQueue), answered); err != nil {
			return read, err
		}
	}
	if _, err := tx.Exec(ctx, `
		update pull_request_window_facts set `+unreadSet("'{}'", "$2", "null")+`
		where repo = $1 and queue_request > $3 and $2::text[] && unread`,
		repo.full, windowNames(mergewindow.UnreadQueue), answered); err != nil {
		return read, err
	}
	others, args := `update pull_request_window_facts set queued = false, queue_head = '',
			queue_request = null, queue_retry_at = null, `+unreadSet("'{}'", "$3", "null")+`
		where repo = $1 and not (number = any($2::integer[]))
			and (queue_request is null or queue_request <= $4)
			and (queued or unread && $3::text[] or queue_request is not null)`,
		[]any{repo.full, numbers, windowNames(mergewindow.UnreadQueue), answered}
	if !everyPull {
		others, args = `update pull_request_window_facts set `+unreadSet("$3", "'{}'", "$4")+`
			where repo = $1 and not (number = any($2::integer[])) and queued
				and (queue_request is null or queue_request <= $7)
				and (not (unread && $3::text[]) or unread_causes->>$5 is distinct from $6)`,
			[]any{repo.full, numbers, windowNames(mergewindow.UnreadQueue), windowCauses(windowQueueEntryUnnamed, mergewindow.UnreadQueue),
				mergewindow.UnreadQueue, windowQueueEntryUnnamed, answered}
	}
	if _, err := tx.Exec(ctx, others, args...); err != nil {
		return read, err
	}
	if everyPull {
		if _, err := tx.Exec(ctx, `
			update pull_request_window_facts set queue_retry_at = null
			where repo = $1 and queue_retry_at is not null`, repo.full); err != nil {
			return read, err
		}
	} else {
		rows, err := tx.Query(ctx, `
			select number from pull_request_window_facts where repo = $1 and not (number = any($2::integer[])) and queued
				and (queue_request is null or queue_request <= $3)`, repo.full, numbers, answered)
		if err != nil {
			return read, err
		}
		unnamed, err := pgx.CollectRows(rows, pgx.RowTo[int])
		if err != nil {
			return read, err
		}
		for _, number := range unnamed {
			cost.leftUnread(repo.full, number, windowQueueEntryUnnamed, mergewindow.UnreadQueue)
		}
	}
	for _, head := range groups {
		if _, err := tx.Exec(ctx, `
			insert into merge_window_merge_groups (repo, head_sha, head_ref, base_sha) values ($1, $2, '', $3)
			on conflict (repo, head_sha) do nothing`, repo.full, head, read.base); err != nil {
			return read, err
		}
	}
	if everyHead {
		const left = `repo = $1 and destroyed_at is null and not (head_sha = any($2::text[])) and received_at < $3::timestamptz - interval '1 hour'`
		if err := store.ExecLockWait(ctx, tx, `select 1 from `+store.MergeGroupsFromTheFront(`(select repo, head_sha from merge_window_merge_groups where `+left+`)`)+` c
				join merge_window_merge_groups p using (repo, head_sha)
			order by c.place, p.repo, p.head_sha for no key update of p`, repo.full, groups, read.started); err != nil {
			return read, err
		}
		if _, err := tx.Exec(ctx, `update merge_window_merge_groups set destroyed_at = $3 where `+left, repo.full, groups, read.started); err != nil {
			return read, err
		}
	}
	if err := carryAgainstHeld(ctx, tx, repo.full, recorded); err != nil {
		return read, err
	}
	if err := recordQueueRead(ctx, tx, repo.full, read.started, recorded); err != nil {
		return read, err
	}
	return read, tx.Commit(ctx)
}

type windowQueueEntry struct {
	Number      int    `json:"number,omitempty"`
	Head        string `json:"head,omitempty"`
	Group       string `json:"group,omitempty"`
	Position    int    `json:"position,omitempty"`
	State       string `json:"state,omitempty"`
	AgainstHeld bool   `json:"against_held,omitempty"`
}

const newestWindowQueue = `select read_at, entries from merge_bot_queue_reads where repo = $1 and entries is not null order by read_at desc limit 1`

func carryAgainstHeld(ctx context.Context, tx pgx.Tx, repo string, entries []windowQueueEntry) error {
	var last []windowQueueEntry
	if err := tx.QueryRow(ctx, newestWindowQueue, repo).Scan(nil, &last); err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	var found []int
	var heads []string
	for k, entry := range entries {
		if entry.Number == 0 {
			continue
		}
		if at := slices.IndexFunc(last, func(e windowQueueEntry) bool { return e.Number == entry.Number && e.Head == entry.Head }); at >= 0 {
			entries[k].AgainstHeld = last[at].AgainstHeld
			continue
		}
		found = append(found, k)
		heads = append(heads, entry.Head)
	}
	if len(found) > 0 {
		rows, err := tx.Query(ctx, `
			select head_sha from merge_window_verdicts
			where repo = $1 and conclusion = 'failure' and head_sha = any($2::text[])
				and not starts_with(title, 'Not judged:')
				and not starts_with(title, 'Could not judge')`, repo, heads)
		if err != nil {
			return err
		}
		held, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return err
		}
		for _, k := range found {
			if slices.Contains(held, entries[k].Head) {
				entries[k].AgainstHeld = true
			}
		}
	}
	return nil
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

// MergeBotRecordRetention is the age limit for queue reads and eligible merge-bot proposals.
const MergeBotRecordRetention = 30 * 24 * time.Hour

func recordQueueRead(ctx context.Context, tx pgx.Tx, repo string, started time.Time, entries []windowQueueEntry) error {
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
	if _, err := tx.Exec(ctx, `
		insert into merge_bot_queue_reads (repo, read_at, groups, entries) values ($1, $2, $3, $4)
		on conflict (repo, read_at) do update set groups = excluded.groups, entries = excluded.entries`, repo, started, groups, entries); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `delete from merge_bot_queue_reads where repo = $1 and read_at < $2::timestamptz - $3::interval`,
		repo, started, MergeBotRecordRetention)
	return err
}
