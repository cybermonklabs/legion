package delivery

// The merge window's read of each repository's merge queue: the one writer of a pull request's
// queue place (readQueue), read by every complete pass (WindowReconcile.repository) and between
// passes for each queue move an event recorded (RefreshQueues).

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

// windowQueue is a read of a repository's default branch and merge queue.
type windowQueue struct {
	branch, base string
	started      time.Time
}

// readQueue reads the default branch, its head and every page of its merge queue, and records
// them. It is the one writer of the queue place: each entry's pull request is queued, and every
// other row that was is not. Every queue move an event recorded before the read began
// (queue_request no higher than the sequence's value then) is answered by it, so its row's queue
// place is read again; a move recorded after that keeps the row's queue place unread until the
// next read, which its notification wakes (WindowReconcile.Run). The reads are made one at a
// time under the reconcile's lease, so a read writes over an older one only. A row the read
// would leave as it is gets no write, so a read that changes nothing wakes no evaluator.
//
// Each entry's head is a merge group, recorded with the default branch's head as its base_sha:
// the read does not ask for the entry's own base commit, and nothing reads the column. A group no
// entry heads an hour after it was recorded is marked destroyed as GitHub's destroyed event marks
// one, and a destroyed group stays destroyed; either is deleted windowReplayHorizon after it was
// marked. An entry GitHub answers with no pull request names no pull request to take out of the
// queue: every other row Dispatch holds as queued then has its queue place unread, and every
// queue move not answered stays so, until a read that names every entry's pull request. An entry
// with no head commit leaves every group open.
//
// A read that fails, in a complete pass or in a refresh, marks the queue place of every row held
// as queued or waiting for a read unread, keeps each row's last answer, and holds the
// repository's refreshes off (queue_retry_at) until the next complete pass reads the queue, or
// until GitHub's own wait after a rate limit if that is later.
func (r *WindowReconcile) readQueue(ctx context.Context, repo windowRepo, cost *windowPassCost) (read windowQueue, err error) {
	defer func() {
		if err == nil {
			return
		}
		delay := WindowReconcileInterval
		if limit, limited := githubapp.AsRateLimit(err); limited {
			delay = max(delay, limit.Wait)
		}
		// A read cut short by its deadline still marks its rows; the write has a bound of its own.
		writeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
		defer cancel()
		_, writeErr := r.pool.Exec(writeCtx, `
			update pull_request_window_facts
			set unread = `+unreadEdit("$2", "$3")+`,
				queue_retry_at = clock_timestamp() + $4::bigint * interval '1 millisecond'
			where repo = $1 and (queued or queue_request is not null)`,
			repo.full, windowNames(mergewindow.UnreadQueue), windowNames(), delay.Milliseconds())
		err = errors.Join(err, writeErr)
	}()
	queued := map[int]string{}
	groups := []string{} // never nil: a nil slice is SQL null, which would prune no group
	everyPull, everyHead := true, true
	// The newest queue move recorded before the read: a sequence's value is no transaction's, so
	// it counts a move whose transaction has not committed yet, and that move's event reached
	// Dispatch before the query below reaches GitHub.
	var answered int64
	if err := r.pool.QueryRow(ctx, `select case when is_called then last_value else 0 end from merge_window_queue_requests`).Scan(&answered); err != nil {
		return read, err
	}
	var cursor *string
	for {
		var data struct {
			Repository *struct {
				NameWithOwner string `json:"nameWithOwner"`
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
							Pull *struct {
								Number int    `json:"number"`
								Head   string `json:"headRefOid"`
							} `json:"pullRequest"`
						} `json:"nodes"`
					} `json:"entries"`
				} `json:"mergeQueue"`
			} `json:"repository"`
		}
		started, err := r.query(ctx, repo, `query($owner:String!,$name:String!,$cursor:String){repository(owner:$owner,name:$name){nameWithOwner defaultBranchRef{name target{oid}} mergeQueue{entries(first:100,after:$cursor){pageInfo{hasNextPage endCursor} nodes{headCommit{oid} pullRequest{number headRefOid}}}}}rateLimit{cost}}`,
			map[string]any{"owner": repo.owner, "name": repo.name, "cursor": cursor}, &data, cost)
		if err != nil {
			return read, err
		}
		if read.started.IsZero() {
			read.started = started
		}
		if data.Repository == nil || data.Repository.Default == nil || data.Repository.Default.Target == nil {
			return read, errors.New("the default branch could not be read")
		}
		read.branch, read.base = data.Repository.Default.Name, data.Repository.Default.Target.OID
		if _, _, splitErr := refs.SplitGitHubRepo(data.Repository.NameWithOwner); splitErr == nil {
			r.mu.Lock()
			r.spelled[repo.full] = data.Repository.NameWithOwner
			r.mu.Unlock()
		}
		// A null queue is a repository with no merge queue: a read, not a refusal.
		if data.Repository.Queue == nil {
			break
		}
		entries := data.Repository.Queue.Entries
		for _, entry := range entries.Nodes {
			if entry.Pull != nil && entry.Pull.Head != "" {
				queued[entry.Pull.Number] = entry.Pull.Head
			} else {
				everyPull = false
				cost.queueEntriesUnread++
			}
			if entry.Head != nil {
				groups = append(groups, entry.Head.OID)
			} else {
				everyHead = false
			}
		}
		if !entries.PageInfo.HasNextPage {
			break
		}
		if cursor, err = nextWindowCursor(cursor, entries.PageInfo); err != nil {
			return read, err
		}
	}
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return read, err
	}
	defer rollbackOnItsOwnContext(ctx, tx)
	numbers := make([]int, 0, len(queued))
	for number, head := range queued {
		numbers = append(numbers, number)
		if _, err := tx.Exec(ctx, `
			insert into pull_request_window_facts (repo, number, head_sha, queued, queue_head) values ($1, $2, $3, true, $3)
			on conflict (repo, number) do update
			set queued = true, queue_head = excluded.queue_head, queue_request = null, queue_retry_at = null,
				unread = `+unreadEditOf("pull_request_window_facts.unread", "$4", "$5")+`
			where (pull_request_window_facts.queue_request is null or pull_request_window_facts.queue_request <= $6)
				and (not pull_request_window_facts.queued or pull_request_window_facts.queue_head <> excluded.queue_head
					or pull_request_window_facts.queue_request is not null or pull_request_window_facts.queue_retry_at is not null
					or pull_request_window_facts.unread && $5::text[])`,
			repo.full, number, head, windowNames(), windowNames(mergewindow.UnreadQueue), answered); err != nil {
			return read, err
		}
	}
	// The rows no entry names: out of the queue when every entry named its pull request, each move
	// recorded before the read answered; when one entry did not, each row held as queued has its
	// queue place unread, and every move stays unanswered.
	others, args := `update pull_request_window_facts set queued = false, queue_head = '',
			queue_request = null, queue_retry_at = null, unread = `+unreadEdit("'{}'", "$3")+`
		where repo = $1 and not (number = any($2::integer[]))
			and (queue_request is null or queue_request <= $4)
			and (queued or unread && $3::text[] or queue_request is not null)`,
		[]any{repo.full, numbers, windowNames(mergewindow.UnreadQueue), answered}
	if !everyPull {
		others, args = `update pull_request_window_facts set unread = `+unreadEdit("$3", "'{}'")+`
			where repo = $1 and not (number = any($2::integer[])) and queued and not (unread && $3::text[])`,
			[]any{repo.full, numbers, windowNames(mergewindow.UnreadQueue)}
	}
	if _, err := tx.Exec(ctx, others, args...); err != nil {
		return read, err
	}
	if everyPull {
		// GitHub answered the queue read. Release the failed-read delay even for a newer
		// hint that this read cannot answer. Its queue_request remains pending.
		if _, err := tx.Exec(ctx, `
			update pull_request_window_facts set queue_retry_at = null
			where repo = $1 and queue_retry_at is not null`, repo.full); err != nil {
			return read, err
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
		if _, err := tx.Exec(ctx, `
			update merge_window_merge_groups set destroyed_at = $3
			where repo = $1 and destroyed_at is null and not (head_sha = any($2::text[])) and received_at < $3::timestamptz - interval '1 hour'`,
			repo.full, groups, read.started); err != nil {
			return read, err
		}
	}
	if _, err := tx.Exec(ctx, `
		delete from merge_window_merge_groups where repo = $1 and destroyed_at < $2::timestamptz - $3::interval`,
		repo.full, read.started, windowReplayHorizon); err != nil {
		return read, err
	}
	return read, tx.Commit(ctx)
}

// RefreshQueues reads the merge queue of each repository of the reconcile that a queue move left
// due (pull_request_window_facts.queue_request), and nothing else: readQueue's read, which answers
// every move recorded before it began. A repository whose last read of the queue failed is not
// read again before its queue_retry_at (readQueue), which the next complete pass clears. Run calls
// it under the lease; a caller that runs no Run, a test harness, may call it directly.
func (r *WindowReconcile) RefreshQueues(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, windowPassTimeout)
	defer cancel()
	var errs []error
	var cost windowPassCost
	for _, full := range r.repos {
		var due bool
		if err := r.pool.QueryRow(ctx, `
			select exists (select from pull_request_window_facts where repo = $1 and queue_request is not null)
			and not exists (select from pull_request_window_facts where repo = $1 and queue_retry_at > clock_timestamp())`, full).Scan(&due); err != nil {
			return errors.Join(append(errs, err)...)
		}
		if !due {
			continue
		}
		repo, err := r.windowRepoOf(full)
		if err == nil {
			_, err = r.readQueue(ctx, repo, &cost)
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("merge window queue %s: %w", full, err))
			if _, limited := githubapp.AsRateLimit(err); limited || ctx.Err() != nil {
				break
			}
		}
	}
	if cost.queries > 0 {
		r.logger.Info("dispatch: merge window queue refresh", "failed", len(errs), "queries", cost.queries, "points", cost.points,
			"github_time", cost.github, "wait", cost.wait, "queue_entries_unread", cost.queueEntriesUnread)
	}
	return errors.Join(errs...)
}
