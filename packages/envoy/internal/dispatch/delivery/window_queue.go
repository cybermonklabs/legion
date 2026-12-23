package delivery

// The merge window's read of each repository's merge queue: the one writer of a pull request's
// queue place (readQueue), read by every complete pass (WindowReconcile.repository) and by a
// refresh between passes where a queue move an event recorded waits for it
// (WindowReconcile.Refresh).

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// windowQueue is a read of a repository's default branch and merge queue, of the repository's
// name as GitHub spells it (nameWithOwner), by which the rest of a complete pass records what it
// reads, and of whether the repository is private.
type windowQueue struct {
	branch, base  string
	nameWithOwner string
	private       bool
	started       time.Time
}

// windowQueueEntryUnnamed is the cause of the queue place a read leaves unread because GitHub
// answered an entry of the merge queue with no pull request.
const windowQueueEntryUnnamed = "GitHub answered an entry of the merge queue with no pull request"

// readQueue reads the default branch, its head and every page of its merge queue, and records
// them. It is the one writer of the queue place: each entry's pull request is queued, and every
// other row that was is not. Every queue move an event recorded before the read began
// (queue_request no higher than the sequence's value then) is answered by it, so its row's queue
// place is read again; a move recorded after that keeps the row's queue place unread until the
// next read, which its notification wakes (WindowReconcile.Run). The reads are made one at a
// time under the reconcile's lease, so a read writes over an older one only. A row the read
// would leave as it is gets no write, so a read that changes nothing wakes no evaluator. It also
// records the queue whole, its entries in order (recordWindowQueue), in a table that wakes nobody,
// and, in the same transaction, its entries by merge group (recordQueueRead), the merge bot's one
// record of which pull requests each merge group held.
//
// Each entry's head is a merge group, recorded with the default branch's head as a fallback
// base_sha and an empty head_ref. This read never replaces GitHub's event metadata; TestedBases
// accepts only GitHub's records, not this fallback. A group no entry heads an hour after it was
// recorded is marked destroyed as GitHub's destroyed event marks one, and a destroyed group stays
// destroyed; either is deleted windowReplayHorizon after it was marked.
//
// An entry GitHub answers with no pull request names no pull request to take out of the queue:
// every other row Dispatch holds as queued then has its queue place unread, and every queue move
// not answered stays so, until a read that names every entry's pull request.
//
// An entry with no head commit leaves every group open, except a QUEUED or UNMERGEABLE entry whose
// pull request the read names. GitHub builds no merge group for a QUEUED entry, nor for an
// UNMERGEABLE entry it answers with no head commit. A null head in AWAITING_CHECKS, MERGEABLE or
// LOCKED contradicts the state, and a state the window does not know says nothing, so either may
// hide a group. The read trusts an entry's state only when it read the entry's pull request.
// TailRemovals reads the state alone, so it takes UNMERGEABLE as built; this read also has the
// head, and it excludes from the prune every group an entry heads, whatever the entry's state.
//
// A read that fails, in a complete pass or in a refresh, marks the queue place of every row held
// as queued or waiting for a read unread, with the failure as its cause, keeps each row's last
// answer, and holds the repository's refreshes off (queue_retry_at) until the next complete pass
// reads the queue, or until GitHub's own wait after a rate limit if that is later. A read that
// answers takes that mark and cause off each row whose move an event recorded after the read
// began: the move waits for the next read, and an earlier read's failure is no answer about it.
func (r *WindowReconcile) readQueue(ctx context.Context, repo windowRepo, cost *windowPassCost) (read windowQueue, err error) {
	defer func() {
		if err == nil {
			return
		}
		delay := WindowReconcileInterval
		if limit, limited := githubapp.AsRateLimit(err); limited {
			delay = max(delay, limit.Wait)
		}
		cause := fmt.Sprintf("the read of the merge queue failed: %v", err)
		// A read cut short by its deadline still marks its rows; the write has a bound of its own.
		writeCtx, cancel := r.clock.WithTimeout(context.WithoutCancel(ctx), time.Second)
		defer cancel()
		const failed = `repo = $1 and (queued or queue_request is not null)`
		var marked []int
		writeErr := r.pool.RunHolding(writeCtx, pgx.TxOptions{}, windowReposHold([]string{repo.full},
			`select 1 from pull_request_window_facts where `+failed+` for update`, repo.full),
			func(tx pgx.Tx) error {
				rows, err := tx.Query(writeCtx, `
					update pull_request_window_facts
					set `+unreadSet("$2", "$3", "$5")+`,
						queue_retry_at = clock_timestamp() + $4::bigint * interval '1 millisecond'
					where `+failed+`
					returning number`,
					repo.full, windowNames(mergewindow.UnreadQueue), windowNames(), delay.Milliseconds(), windowCauses(cause, mergewindow.UnreadQueue))
				if err != nil {
					return err
				}
				marked, err = pgx.CollectRows(rows, pgx.RowTo[int])
				return err
			})
		if writeErr == nil {
			for _, number := range marked {
				cost.leftUnread(repo.full, number, cause, mergewindow.UnreadQueue)
			}
		}
		err = errors.Join(err, writeErr)
	}()
	queued := map[int]string{}
	groups := []string{}             // never nil: a nil slice is SQL null, which would prune no group
	recorded := []windowQueueEntry{} // never nil: a nil slice is SQL null, which the column refuses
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
		if _, _, splitErr := refs.SplitGitHubRepo(data.Repository.NameWithOwner); splitErr != nil {
			return read, errors.New("the repository's name could not be read")
		}
		read.branch, read.base = data.Repository.Default.Name, data.Repository.Default.Target.OID
		read.nameWithOwner, read.private = data.Repository.NameWithOwner, data.Repository.IsPrivate
		// A null queue is a repository with no merge queue: a read, not a refusal.
		if data.Repository.Queue == nil {
			break
		}
		entries := data.Repository.Queue.Entries
		for _, entry := range entries.Nodes {
			record := windowQueueEntry{Position: entry.Position, State: entry.State}
			if entry.Pull != nil && entry.Pull.Head != "" {
				queued[entry.Pull.Number] = entry.Pull.Head
				record.Number, record.Head = entry.Pull.Number, entry.Pull.Head
			} else {
				everyPull = false
				cost.queueEntriesUnread++
			}
			if entry.Head != nil {
				groups = append(groups, entry.Head.OID)
				record.Group = entry.Head.OID
			} else if (entry.State != mergewindow.QueuedState && entry.State != "UNMERGEABLE") || record.Number == 0 {
				everyHead = false
			}
			recorded = append(recorded, record)
		}
		if !entries.PageInfo.HasNextPage {
			break
		}
		if cursor, err = nextWindowCursor(cursor, entries.PageInfo); err != nil {
			return read, err
		}
	}
	numbers := make([]int, 0, len(queued))
	for number := range queued {
		numbers = append(numbers, number)
	}
	held := windowReposHold([]string{repo.full}, `select 1 from pull_request_window_facts where repo = $1
		and (number = any($2::integer[]) or queued or queue_request is not null or queue_retry_at is not null or unread && $3::text[])
		for update`, repo.full, numbers, windowNames(mergewindow.UnreadQueue))
	var unnamed []int
	if err := r.pool.RunHolding(ctx, pgx.TxOptions{}, held, func(tx pgx.Tx) error {
		return writeQueueRead(ctx, tx, repo, read, queued, numbers, groups, recorded, everyPull, everyHead, answered, &unnamed)
	}); err != nil {
		return read, err
	}
	for _, number := range unnamed {
		cost.leftUnread(repo.full, number, windowQueueEntryUnnamed, mergewindow.UnreadQueue)
	}
	return read, nil
}

// writeQueueRead is readQueue's transaction, which holds the repository's rows it writes. Where an
// entry named no pull request, it sets *unnamed to the rows held as queued that it left with their
// queue place unread for that, which readQueue counts once the transaction has committed.
func writeQueueRead(ctx context.Context, tx pgx.Tx, repo windowRepo, read windowQueue, queued map[int]string, numbers []int,
	groups []string, recorded []windowQueueEntry, everyPull, everyHead bool, answered int64, unnamed *[]int) error {
	for number, head := range queued {
		if _, err := store.TryWrite(ctx, tx, `
			insert into pull_request_window_facts (repo, number, head_sha, queued, queue_head) values ($1, $2, $3, true, $3)
			on conflict (repo, number) do update
			set queued = true, queue_head = excluded.queue_head, queue_request = null, queue_retry_at = null,
				`+unreadSetOf("pull_request_window_facts.", "$4", "$5", "null")+`
			where (pull_request_window_facts.queue_request is null or pull_request_window_facts.queue_request <= $6)
				and (not pull_request_window_facts.queued or pull_request_window_facts.queue_head <> excluded.queue_head
					or pull_request_window_facts.queue_request is not null or pull_request_window_facts.queue_retry_at is not null
					or pull_request_window_facts.unread && $5::text[])`,
			repo.full, number, head, windowNames(), windowNames(mergewindow.UnreadQueue), answered); err != nil {
			return err
		}
	}
	// A move an event recorded after the read began waits for the next read, and names no reason:
	// the failure of a read before this one is no answer about it.
	if _, err := tx.Exec(ctx, `
		update pull_request_window_facts set `+unreadSet("'{}'", "$2", "null")+`
		where repo = $1 and queue_request > $3 and $2::text[] && unread`,
		repo.full, windowNames(mergewindow.UnreadQueue), answered); err != nil {
		return err
	}
	// The rows no entry names: out of the queue when every entry named its pull request, each move
	// recorded before the read answered; when one entry did not, each row held as queued has its
	// queue place unread, with that answer as its cause, but for a row whose move waits for a later
	// read, which names no cause, and every move stays unanswered.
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
		return err
	}
	if everyPull {
		// GitHub answered the queue read. Release the failed-read delay even for a newer
		// hint that this read cannot answer. Its queue_request remains pending.
		if _, err := tx.Exec(ctx, `
			update pull_request_window_facts set queue_retry_at = null
			where repo = $1 and queue_retry_at is not null`, repo.full); err != nil {
			return err
		}
	} else {
		rows, err := tx.Query(ctx, `
			select number from pull_request_window_facts where repo = $1 and not (number = any($2::integer[])) and queued
				and (queue_request is null or queue_request <= $3)`, repo.full, numbers, answered)
		if err != nil {
			return err
		}
		if *unnamed, err = pgx.CollectRows(rows, pgx.RowTo[int]); err != nil {
			return err
		}
	}
	// A merge group's event of a build before the window keys writes its row in a statement of its
	// own, which each statement here does not wait for (store.TryWrite).
	for _, head := range groups {
		if _, err := store.TryWrite(ctx, tx, `
			insert into merge_window_merge_groups (repo, head_sha, head_ref, base_sha) values ($1, $2, '', $3)
			on conflict (repo, head_sha) do nothing`, repo.full, head, read.base); err != nil {
			return err
		}
	}
	if everyHead {
		if _, err := store.TryWrite(ctx, tx, `
			update merge_window_merge_groups set destroyed_at = $3
			where repo = $1 and destroyed_at is null and not (head_sha = any($2::text[])) and received_at < $3::timestamptz - interval '1 hour'`,
			repo.full, groups, read.started); err != nil {
			return err
		}
	}
	if _, err := store.TryWrite(ctx, tx, `
		delete from merge_window_merge_groups where repo = $1 and destroyed_at < $2::timestamptz - $3::interval`,
		repo.full, read.started, windowReplayHorizon); err != nil {
		return err
	}
	if err := recordWindowQueue(ctx, tx, repo.full, read.started, recorded); err != nil {
		return err
	}
	return recordQueueRead(ctx, tx, repo.full, read.started, recorded)
}

// windowQueueEntry is one entry of a merge queue as merge_window_queues keeps it: the pull request
// it names at its head (none where GitHub named none), its head commit, its place and its state as
// GitHub answered them (mergewindow.QueueEntry), and whether a client put it in against a held
// verdict.
type windowQueueEntry struct {
	Number      int    `json:"number,omitempty"`
	Head        string `json:"head,omitempty"`
	Group       string `json:"group,omitempty"`
	Position    int    `json:"position,omitempty"`
	State       string `json:"state,omitempty"`
	AgainstHeld bool   `json:"against_held,omitempty"`
}

// recordWindowQueue records entries, repo's merge queue as a read that began at started found it,
// in place of the queue the last read recorded. An entry that queue held, its pull request at the
// same head, keeps whether it was put in against a held verdict; any other entry was so where the
// check the window posted at its head is a failure, since a client put it in while the window
// held it. The window posts its queued success there once it reads the entry, so only the first
// read that finds the entry can tell.
func recordWindowQueue(ctx context.Context, tx pgx.Tx, repo string, started time.Time, entries []windowQueueEntry) error {
	var last []windowQueueEntry
	if err := tx.QueryRow(ctx, `select entries from merge_window_queues where repo = $1`, repo).Scan(&last); err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	var found []int    // the entries the last record did not hold, by index
	var heads []string // their heads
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
			where repo = $1 and conclusion = 'failure' and head_sha = any($2::text[])`, repo, heads)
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
	_, err := tx.Exec(ctx, `
		insert into merge_window_queues (repo, read_at, entries) values ($1, $2, $3)
		on conflict (repo) do update set read_at = excluded.read_at, entries = excluded.entries`, repo, started, entries)
	return err
}

// windowQueueReadGroup is one merge group of a queue read as merge_bot_queue_reads keeps it, the
// shape the merge bot's store reads (mergebotstore's queueGroupRow): the group's head commit,
// absent for the entries GitHub builds no merge group for, and its entries front first.
type windowQueueReadGroup struct {
	GroupSHA string                 `json:"group_sha,omitempty"`
	Entries  []windowQueueReadEntry `json:"entries"`
}

// windowQueueReadEntry is one entry of a windowQueueReadGroup: the pull request it names at the
// head it names, neither where GitHub named none, and its place as GitHub numbers it.
type windowQueueReadEntry struct {
	Number   int    `json:"number,omitempty"`
	Head     string `json:"head,omitempty"`
	Position int    `json:"position"`
}

// queueReadRetention is how long merge_bot_queue_reads keeps a queue read: the merge bot's
// print-only comparison reads one day, and its goal check the 7 days after the cutover.
const queueReadRetention = 30 * 24 * time.Hour

// recordQueueRead records entries, repo's merge queue as a read that began at started found it,
// by the merge group each entry's head commit names (windowQueueEntry.Group), as one row of
// merge_bot_queue_reads: each group once, where its first entry stands, with its entries in queue
// order, and the entries with no head commit under no group. merge_window_queues keeps only the
// last read and merge_window_merge_groups no members, so this row is the only record of which
// pull requests each merge group held. It runs in the read's transaction, so a read that fails
// records none. A second read begun at the same moment, which the reads' one-at-a-time lease
// leaves to no more than the database clock's resolution, writes over the first. It also deletes
// repo's reads that began more than queueReadRetention before started: the reads are the table's
// only writer, as they are the merge groups' pruner, so a repository the window reads keeps a
// bounded record.
func recordQueueRead(ctx context.Context, tx pgx.Tx, repo string, started time.Time, entries []windowQueueEntry) error {
	groups := []windowQueueReadGroup{} // never nil: a nil slice is SQL null, which the column refuses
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
		insert into merge_bot_queue_reads (repo, read_at, groups) values ($1, $2, $3)
		on conflict (repo, read_at) do update set groups = excluded.groups`, repo, started, groups); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `delete from merge_bot_queue_reads where repo = $1 and read_at < $2::timestamptz - $3::interval`,
		repo, started, queueReadRetention)
	return err
}
