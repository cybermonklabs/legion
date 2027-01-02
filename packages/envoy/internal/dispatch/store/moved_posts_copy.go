package store

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/poolguard"
)

// MovedPostsCopyStep names one step of the copy, as moved_posts_copy.step records it.
type MovedPostsCopyStep string

// MovedPostsCopyComments is the first step of the copy, which makes the comments.
const MovedPostsCopyComments MovedPostsCopyStep = "comments"

// MovedPostsLockBound is how long a batch of the moved posts may wait for all its locks together,
// since a write to a post it has locked waits for the rest of them too. The server ends the batch
// there (ErrLockBound).
const MovedPostsLockBound = 500 * time.Millisecond

const (
	movedPostsCopyLockRetry    = 20 * time.Millisecond
	movedPostsCopyLockRetryMax = time.Second
	movedPostsBatchLockTimeout = "500ms"
)

const movedPostsCopyHold = 500 * time.Millisecond

const movedPostsPatience = time.Minute

func nextMovedPostsCopyBatch(rows int, held, target time.Duration, floor, ceiling int) int {
	switch {
	case held > target:
		return max(rows/2, min(rows, floor))
	case held < target/2:
		return min(rows*2, ceiling)
	}
	return rows
}

func movedPostsCopyFloor(ceiling int) int {
	return max(ceiling/16, 1)
}

type copyStep struct {
	name  MovedPostsCopyStep
	keys  int
	batch int
	sql   string
}

var movedPostsCopySteps = []copyStep{
	{name: MovedPostsCopyComments, keys: 1, batch: 200, sql: `
		with batch as (
		  select m.id from messages m
		  where $1::uuid is null or m.id > $1::uuid
		  order by m.id limit $2
		),
		made as materialized (
		  select message_comments_make((select array_agg(b.id) from batch b))
		  where set_config('plan_cache_mode', 'force_generic_plan', true) is not null
		)
		select count(*) over (), batch.id::text from batch cross join made order by batch.id desc limit 1`},
	{name: "going_request_posts", keys: 2, batch: 5000, sql: `
		with batch as (
		  select g.request_id, g.message_id from going_request_posts g
		  where g.message_id is not null
		    and ($1::uuid is null or (g.request_id, g.message_id) > ($1::uuid, $2::uuid))
		  order by g.request_id, g.message_id limit $3
		),
		written as (
		  insert into going_request_posts (request_id, comment_id)
		  select distinct b.request_id, b.message_id from batch b
		  where not exists (select from going_request_posts c where c.request_id = b.request_id and c.comment_id = b.message_id)
		)
		select count(*) over (), request_id::text, message_id::text from batch order by request_id desc, message_id desc limit 1`},
	{name: "ask_rewrites", keys: 1, batch: 5000, sql: `
		with batch as (
		  select a.ask_id from ask_rewrites a
		  where a.question_message is not null and a.question_comment is distinct from a.question_message
		    and ($1::uuid is null or a.ask_id > $1::uuid)
		  order by a.ask_id limit $2
		  for update of a
		),
		written as (
		  update ask_rewrites a set question_comment = question_message from batch b where a.ask_id = b.ask_id
		)
		select count(*) over (), ask_id::text from batch order by ask_id desc limit 1`},
	{name: "word_questions", keys: 1, batch: 5000, sql: `
		with batch as (
		  select q.id from word_questions q
		  where q.answers like 'message:%' and ($1::bigint is null or q.id > $1::bigint)
		  order by q.id limit $2
		  for update of q
		),
		written as (
		  update word_questions q set answers = 'comment:' || substring(q.answers from 9) from batch b where q.id = b.id
		)
		select count(*) over (), id::text from batch order by id desc limit 1`},
}

// MovedPostsCopy is how CopyMovedPosts runs. The zero value is production's: each step's batches
// sized by their holds from its measured size (movedPostsCopyHold), to the copy's end, with no hook.
// Patience is how long one batch may meet held locks before the copy ends with an error, a minute
// where it is zero (movedPostsPatience).
type MovedPostsCopy struct {
	BatchRows  int
	Patience   time.Duration
	StopAt     MovedPostsCopyStop
	AfterBatch func(ctx context.Context, step MovedPostsCopyStep, batches, attempts int) error
}

// MovedPostsCopyStop is where a run of the copy stops: inside Step, after Batches of its batches,
// or at its end where Batches is zero.
type MovedPostsCopyStop struct {
	Step    MovedPostsCopyStep
	Batches int
}

const movedPostsCopyEnded = "ended"

// CopyMovedPosts runs the copy of the moved posts on pool, as options say: each step in order, each
// in batches that commit on their own, from where moved_posts_copy records the copy stands. It
// answers whether that record says the copy is done, which costs its one read and no other
// statement; otherwise it returns once every step has ended, or where options.StopAt says, and
// leaves the copy not done: the release pass then drains the block texts the copy queued, gives the
// messages' rows of search_items to their comments (FileMovedPosts) and marks the copy done
// (MarkMovedPostsCopyDone), so readiness covers all of them.
func CopyMovedPosts(ctx context.Context, pool *Pool, options MovedPostsCopy) (done bool, err error) {
	var current string
	if err := pool.QueryRow(ctx, `select step, done from moved_posts_copy`).Scan(&current, &done); err != nil {
		return false, fmt.Errorf("read the record of the copy of the moved posts: %w", err)
	}
	if done || current == movedPostsCopyEnded {
		return done, nil
	}
	stop := options.StopAt
	if stop.Step != "" {
		if movedPostsCopyIndex(string(stop.Step)) < 0 {
			return false, fmt.Errorf("the copy of the moved posts has no step %q", stop.Step)
		}
		if movedPostsCopyIndex(current) > movedPostsCopyIndex(string(stop.Step)) {
			return false, nil
		}
	}
	started := time.Now()
	var batches, rows int64
	var longest time.Duration
	var step movedPostsCopyStepRun
	size := func(next copyStep) int {
		switch {
		case options.BatchRows > 0:
			return options.BatchRows
		case next.name == step.name:
			return step.next
		}
		return next.batch
	}
	ended := func() {
		if batches > 0 {
			slog.Info("dispatch: every step of the copy of the moved posts has ended",
				"batches", batches, "rows", rows, "longest_batch", longest, "duration", time.Since(started))
		}
	}
	lastStep := movedPostsCopySteps[len(movedPostsCopySteps)-1].name
	for {
		result, attempts, err := copyMovedPostsBatch(ctx, pool, cmp.Or(options.Patience, movedPostsPatience), size)
		if err != nil {
			return false, err
		}
		if result.step == "" {
			ended()
			return false, nil
		}
		batches++
		rows += result.rows
		longest = max(longest, result.held)
		if result.step != step.name {
			step = movedPostsCopyStepRun{name: result.step, smallest: result.size}
		}
		step.batches++
		step.smallest = min(step.smallest, result.size)
		step.largest = max(step.largest, result.size)
		step.longest = max(step.longest, result.held)
		step.next = nextMovedPostsCopyBatch(result.size, result.held, movedPostsCopyHold, movedPostsCopyFloor(result.ceiling), result.ceiling)
		if result.ended {
			slog.Info("dispatch: a step of the copy of the moved posts has ended", "step", step.name, "batches", step.batches,
				"smallest_batch", step.smallest, "largest_batch", step.largest, "longest_hold", step.longest)
		}
		if options.AfterBatch != nil {
			if err := options.AfterBatch(ctx, result.step, step.batches, attempts); err != nil {
				return false, err
			}
		}
		if result.ended && result.step == lastStep {
			ended()
			return false, nil
		}
		if result.step == stop.Step && (result.ended || (stop.Batches > 0 && step.batches >= stop.Batches)) {
			return false, nil
		}
	}
}

type movedPostsCopyStepRun struct {
	name              MovedPostsCopyStep
	batches           int
	smallest, largest int
	longest           time.Duration
	next              int
}

// MarkMovedPostsCopyDone records the copy of the moved posts done, which readiness reads before a
// process of this build serves. It refuses a copy with a step that has not ended (CopyMovedPosts),
// one that left a message with no comment, and one that left a message's row in search_items
// (FileMovedPosts).
func MarkMovedPostsCopyDone(ctx context.Context, pool *Pool) error {
	var done bool
	if err := pool.QueryRow(ctx, `select done from moved_posts_copy`).Scan(&done); err != nil {
		return fmt.Errorf("read completion of the copy of the moved posts: %w", err)
	}
	if done {
		return nil
	}
	tag, err := pool.Exec(ctx, `
		update moved_posts_copy set done = true
		where step = $1
		  and not exists (select from messages m where not exists (select from comments c where c.id = m.id))
		  and not exists (select from search_items s where s.kind = 'message')`,
		movedPostsCopyEnded)
	if err != nil {
		return fmt.Errorf("record the copy of the moved posts done: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return errors.New("record the copy of the moved posts done: a step has not ended, a message has no comment, or a message has a row of search_items")
	}
	return nil
}

const messageSearchItemsBatch = 500

const (
	messageSearchItemsQuery = `
	select s.id from search_items s where s.kind = 'message' and s.id > $1 order by s.id limit $2`
	deleteMessageSearchItemsQuery = `delete from search_items s where s.kind = 'message' and s.id = any($1::text[])`
)

// FileMovedPosts gives each message's row of search_items to its comment, and answers how many: it
// writes the comment's row and deletes the message's in one transaction, so a search finds the post
// by its words at each moment, with no worker and whatever waits in the queue. A message on an issue
// is a comment too, so its own row beside the comment's would count the post's words twice wherever a
// reader weighs a word by its count (search_word_counts, the bm25 indexes' statistics). No build
// writes such a row again once the comment stands: the trigger search_items_no_message drops the
// write. Each batch commits alone under the search items lock, which the worker waits for, and the
// time it holds the lock sizes the next one (NextTimedBatch, BM25CountsFillBatchTarget). A batch that
// ran into the statement's time limit runs again with half its rows, and one row alone that does
// fails the call.
func (s *Store) FileMovedPosts(ctx context.Context) (int, error) {
	filed, size, after := 0, 1, ""
	for {
		ids, held, err := s.fileMovedPostsBatch(ctx, after, size)
		if err != nil && len(ids) > 1 && ReadCancellation(ctx, err) == TimedOut {
			size = len(ids) / 2
			continue
		}
		if err != nil {
			return filed, fmt.Errorf("give %d search items of messages to their comments: %w", len(ids), err)
		}
		filed += len(ids)
		if len(ids) < size {
			return filed, nil
		}
		after, size = ids[len(ids)-1], NextTimedBatch(size, messageSearchItemsBatch, held, BM25CountsFillBatchTarget, false)
	}
}

func (s *Store) fileMovedPostsBatch(ctx context.Context, after string, size int) (ids []string, held time.Duration, err error) {
	ctx = poolguard.WithTransactionTracking(ctx)
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return nil, 0, err
	}
	defer tx.Rollback(ctx)
	if err := lockSearchItems(ctx, tx); err != nil {
		return nil, 0, err
	}
	locked := s.clk().Now()
	rows, err := tx.Query(ctx, messageSearchItemsQuery, after, size)
	if err != nil {
		return nil, 0, err
	}
	if ids, err = pgx.CollectRows(rows, pgx.RowTo[string]); err != nil || len(ids) == 0 {
		return nil, 0, err
	}
	comments, err := readSearchItems(ctx, tx, commentSearchItemSource, ids)
	if err != nil {
		return ids, 0, err
	}
	if _, err := upsertSearchItems(ctx, tx, comments); err != nil {
		return ids, 0, err
	}
	if _, err := tx.Exec(ctx, deleteMessageSearchItemsQuery, ids); err != nil {
		return ids, 0, err
	}
	if err := tx.Commit(ctx); err != nil {
		return ids, 0, err
	}
	return ids, s.clk().Now().Sub(locked), nil
}

func movedPostsCopyIndex(name string) int {
	if name == movedPostsCopyEnded {
		return len(movedPostsCopySteps)
	}
	for i, step := range movedPostsCopySteps {
		if string(step.name) == name {
			return i
		}
	}
	return -1
}

type copyBatchResult struct {
	step          MovedPostsCopyStep
	rows          int64
	ended         bool
	held          time.Duration
	size, ceiling int
}

func copyMovedPostsBatch(ctx context.Context, pool *Pool, patience time.Duration, size func(copyStep) int) (result copyBatchResult, attempts int, err error) {
	bounded := true
	attempts, err = retryMovedPostsBatch(ctx, "the copy of the moved posts", patience, func() error {
		result, err = tryCopyMovedPostsBatch(ctx, pool, size, bounded)
		if errors.Is(err, ErrLockBound) {
			bounded = result.size > 1
			half := max(result.size/2, 1)
			size = func(copyStep) int { return half }
		}
		return err
	})
	if err != nil && result.step == MovedPostsCopyComments && result.size == 1 {
		var post, owner string
		if readErr := pool.QueryRow(ctx, `
			select m.id::text, coalesce('issue:' || m.issue_key,
				'session:' || public.message_thread_session(public.message_thread_head(m.id)))
			from messages m cross join moved_posts_copy r
			where r.cursor[1] is null or m.id > r.cursor[1]::uuid
			order by m.id limit 1`).Scan(&post, &owner); readErr == nil {
			err = fmt.Errorf("copy post %s owned by %s: %w", post, owner, err)
		}
	}
	return result, attempts, err
}

// InMovedPostsBatch runs batch in a transaction that it commits, under the bound of a batch of the
// copy of the moved posts: a wait for a lock past half a second, a deadlock, or ErrLockBound from
// batch gives back every lock the transaction holds and runs batch again in a new one, for a minute
// at most (movedPostsPatience). batch takes its locks within MovedPostsLockBound. of names what the
// batch is a part of, for the log and the error.
func InMovedPostsBatch(ctx context.Context, pool *Pool, of string, batch func(tx pgx.Tx) error) error {
	_, err := retryMovedPostsBatch(ctx, of, movedPostsPatience, func() error {
		tx, err := pool.Begin(ctx)
		if err != nil {
			return err
		}
		defer func() { _ = tx.Rollback(ctx) }()
		if _, err := tx.Exec(ctx, `select set_config('lock_timeout', $1, true)`, movedPostsBatchLockTimeout); err != nil {
			return fmt.Errorf("bound the lock waits of a batch of %s: %w", of, err)
		}
		if err := batch(tx); err != nil {
			return err
		}
		return tx.Commit(ctx)
	})
	return err
}

func retryMovedPostsBatch(ctx context.Context, of string, patience time.Duration, try func() error) (attempts int, err error) {
	began, pause := time.Now(), movedPostsCopyLockRetry
	for attempt := 1; ; attempt++ {
		err := try()
		if err == nil {
			return attempt, nil
		}
		state := ReadSQLState(err)
		if !errors.Is(err, ErrLockBound) && !state.Is(pgerrcode.LockNotAvailable) && !state.Is(pgerrcode.DeadlockDetected) {
			return attempt, err
		}
		if stood := time.Since(began); stood >= patience {
			return attempt, fmt.Errorf("a batch of %s met a held lock or ran past half a second %d times in %s: %w", of, attempt, stood.Round(time.Second), err)
		}
		slog.Info("dispatch: a batch of the moved posts met a held lock or ran past half a second; it runs again", "of", of, "error", err, "attempt", attempt, "pause", pause)
		if err := clock.Real().Sleep(ctx, pause); err != nil {
			return attempt, err
		}
		pause = min(2*pause, movedPostsCopyLockRetryMax)
	}
}

func tryCopyMovedPostsBatch(ctx context.Context, pool *Pool, size func(copyStep) int, bounded bool) (copyBatchResult, error) {
	ctx = poolguard.WithTransactionTracking(ctx)
	tx, err := pool.Begin(ctx)
	if err != nil {
		return copyBatchResult{}, fmt.Errorf("begin a batch of the copy of the moved posts: %w", err)
	}
	defer tx.Rollback(ctx)
	var current string
	var cursor []*string
	var done bool
	if err := tx.QueryRow(ctx, `select step, cursor, done from moved_posts_copy for update`).Scan(&current, &cursor, &done); err != nil {
		return copyBatchResult{}, fmt.Errorf("read the record of the copy of the moved posts: %w", err)
	}
	if done || current == movedPostsCopyEnded {
		return copyBatchResult{}, nil
	}
	if _, err := tx.Exec(ctx, `select set_config('lock_timeout', $1, true)`, movedPostsBatchLockTimeout); err != nil {
		return copyBatchResult{}, fmt.Errorf("set up a batch of the copy of the moved posts: %w", err)
	}
	index := 0
	if current != "" {
		if index = movedPostsCopyIndex(current); index < 0 {
			return copyBatchResult{}, fmt.Errorf("the copy of the moved posts records a step this build does not have: %q", current)
		}
	}
	step := movedPostsCopySteps[index]
	began := time.Now()
	result := copyBatchResult{step: step.name, size: size(step), ceiling: step.batch}
	args := make([]any, 0, step.keys+1)
	for i := range step.keys {
		if i < len(cursor) {
			args = append(args, cursor[i])
		} else {
			args = append(args, (*string)(nil))
		}
	}
	args = append(args, result.size)
	last := make([]*string, step.keys)
	scan := make([]any, 0, step.keys+1)
	scan = append(scan, &result.rows)
	for i := range last {
		scan = append(scan, &last[i])
	}
	write := &pgx.Batch{}
	restorePlans := QueuePlanCacheMode(write, "force_custom_plan")
	restoreTimeout := func() {}
	if bounded {
		restoreTimeout = QueueStatementTimeout(write, MovedPostsLockBound)
	}
	write.Queue(step.sql, args...).QueryRow(func(row pgx.Row) error {
		if err := row.Scan(scan...); !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		return nil
	})
	restoreTimeout()
	restorePlans()
	if err := tx.SendBatch(ctx, write).Close(); err != nil {
		if bounded {
			err = PastLockBound(ctx, err)
		}
		return copyBatchResult{step: step.name, size: result.size}, fmt.Errorf("run a batch of step %s of the copy of the moved posts: %w", step.name, err)
	}
	result.ended = result.rows < int64(result.size)
	if result.ended {
		next := movedPostsCopyEnded
		if index+1 < len(movedPostsCopySteps) {
			next = string(movedPostsCopySteps[index+1].name)
		}
		_, err = tx.Exec(ctx, `update moved_posts_copy set step = $1, cursor = null`, next)
	} else {
		_, err = tx.Exec(ctx, `update moved_posts_copy set step = $1, cursor = $2`, string(step.name), last)
	}
	if err != nil {
		return copyBatchResult{}, fmt.Errorf("record the progress of the copy of the moved posts: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return copyBatchResult{}, fmt.Errorf("commit a batch of step %s of the copy of the moved posts: %w", step.name, err)
	}
	result.held = time.Since(began)
	return result, nil
}

// MovedPostsCopyStepNames is the copy's steps, in order, for a test that names each.
func MovedPostsCopyStepNames() []MovedPostsCopyStep {
	names := make([]MovedPostsCopyStep, len(movedPostsCopySteps))
	for i, step := range movedPostsCopySteps {
		names[i] = step.name
	}
	return names
}
