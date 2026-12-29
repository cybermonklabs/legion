package store

import (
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

// The copy of the moved posts makes the comment of each message that a build before release 1
// stored (message_comments_make, 20261227170104), and has each shared record that names a message
// name its comment too. It runs after every migration of release 1, in committed batches, as the
// release pass moved-posts-copy (cmd/dispatch's releasePasses), so no batch holds a write of the
// build before for longer than that batch.
//
// The bridge's triggers stand before it, so a message written after them has its comment at once,
// and a write of a message that no batch has reached makes its comment before it carries what it
// changed. A batch makes only the comments that do not stand yet and locks no message: a write of a
// message whose comment a batch has made and not committed waits for that comment, then changes it.
//
// A batch takes the copy's record (moved_posts_copy) `for update` before any other row, which orders
// batches of processes that run the pass at once, and reads its step and cursor there. It records its
// last key in the same transaction, so a process stopped between two batches leaves the next one to
// the next run. Half a second of lock_timeout, shorter than deadlock_timeout, ends a lock cycle with
// a transaction of the build before as a lock timeout (55P03), not a deadlock. The batch rolls back
// and runs again.
//
// No step marks a comment owed its embedding windows. The moved posts' tick does once the copy is
// done, a small group at a time (docs.ReconcileMovedPosts), so the text written now waits behind no
// old post.

// MovedPostsCopyStep names one step of the copy, as moved_posts_copy.step records it.
type MovedPostsCopyStep string

// MovedPostsCopyComments is the first step of the copy, which makes the comments.
const MovedPostsCopyComments MovedPostsCopyStep = "comments"

// MovedPostsLockBound is how long a batch of the moved posts may wait for all its locks together,
// since a write to a post it has locked waits for the rest of them too. The server ends the batch
// there (ErrLockBound).
const MovedPostsLockBound = 500 * time.Millisecond

// A batch that meets a held lock (55P03 past its lock_timeout, or ErrLockBound past
// MovedPostsLockBound) or ends a deadlock (40P01) rolls back and runs again from the copy's last commit, after movedPostsCopyLockRetry, doubled for each further
// try up to movedPostsCopyLockRetryMax. A batch that fails so copyBatchRetries times in a row, or
// fails any other way, fails the run.
const (
	movedPostsCopyLockRetry    = 20 * time.Millisecond
	movedPostsCopyLockRetryMax = time.Second
	copyBatchRetries           = 10
	movedPostsBatchLockTimeout = "500ms"
)

// movedPostsCopyHold is how long a batch of the copy is to hold its rows, since a write of the build
// before to a post whose comment a batch makes waits for that batch to commit. Each step's first
// batch reads its measured size (copyStep.batch), the most any of its batches reads; each later
// batch's size follows the hold of the one before (nextMovedPostsCopyBatch), never below the step's
// floor (movedPostsCopyFloor).
const movedPostsCopyHold = 500 * time.Millisecond

// nextMovedPostsCopyBatch is the size of a step's next batch after one of rows rows held them for
// held: half after a hold past target, never below floor, or rows where that is less already; up to
// double after a hold under half of target, never above ceiling; and rows after any other.
func nextMovedPostsCopyBatch(rows int, held, target time.Duration, floor, ceiling int) int {
	switch {
	case held > target:
		return max(rows/2, min(rows, floor))
	case held < target/2:
		return min(rows*2, ceiling)
	}
	return rows
}

// movedPostsCopyFloor is the floor of the batch size of a step whose measured size is ceiling: a
// sixteenth of it, four halvings, and at least one row. A hold past the target that four halvings
// do not end is a wait for another writer's lock, which the batch's lock_timeout ends, not a cost a
// smaller batch saves.
func movedPostsCopyFloor(ceiling int) int {
	return max(ceiling/16, 1)
}

// copyStep is one step of the copy. It runs its statement in batches by keyset: the statement takes
// the cursor's keys as $1..$n (all null before the first batch) and the batch's size as $n+1, and
// answers one row, the count of the batch's source rows with the batch's last key as text, or no row
// where the batch read none. A batch that read fewer rows than its size ends the step: a source row
// past its snapshot was written after the bridge's triggers stood, which name the comment for it.
type copyStep struct {
	name  MovedPostsCopyStep
	keys  int
	batch int
	sql   string
}

// movedPostsCopySteps is the copy, in order. Each step's batch size is its first batch's and the
// most any of its batches reads; nextMovedPostsCopyBatch sizes each later batch by the hold of the
// one before.
var movedPostsCopySteps = []copyStep{
	// 200 messages take about 600 ms on 2 CPUs at about 3 ms a message (store README, "Every stored
	// message is a comment with the same id").
	{name: MovedPostsCopyComments, keys: 1, batch: 200, sql: `
		with batch as (
		  select m.id from messages m
		  where $1::uuid is null or m.id > $1::uuid
		  order by m.id limit $2
		),
		made as materialized (select message_comments_make((select array_agg(b.id) from batch b)))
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
	// Nothing reads which post a word question answers, so the row itself changes.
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
type MovedPostsCopy struct {
	// BatchRows, where above zero, is the most source rows each batch of every step reads, the
	// same for every batch.
	BatchRows int
	// StopAt, where its Step is set, stops the run inside that step: after StopAt.Batches batches
	// of it, or once it has ended where Batches is zero. A step already passed runs no batch.
	StopAt MovedPostsCopyStop
	// AfterBatch, where set, runs after each committed batch with the step it ran, the count of
	// that step's batches this run has committed, and the attempts the batch took (1 where its first
	// try committed); its error ends the run.
	AfterBatch func(ctx context.Context, step MovedPostsCopyStep, batches, attempts int) error
}

// MovedPostsCopyStop is where a run of the copy stops: inside Step, after Batches of its batches,
// or at its end where Batches is zero.
type MovedPostsCopyStop struct {
	Step    MovedPostsCopyStep
	Batches int
}

// movedPostsCopyEnded is the step moved_posts_copy records once every step of the copy has ended,
// until the release pass marks the copy done (MarkMovedPostsCopyDone).
const movedPostsCopyEnded = "ended"

// CopyMovedPosts runs the copy of the moved posts on pool, as options say: each step in order, each
// in batches that commit on their own, from where moved_posts_copy records the copy stands. It
// answers whether that record says the copy is done, which costs its one read and no other
// statement; otherwise it returns once every step has ended, or where options.StopAt says, and
// leaves the copy not done: the release pass then drains the block texts the copy queued and marks
// the copy done (MarkMovedPostsCopyDone), so readiness covers the drain.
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
		result, attempts, err := copyMovedPostsBatch(ctx, pool, size)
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

// movedPostsCopyStepRun is what a run of the copy did in the step its last batch ran: the step,
// its batches, their smallest and largest size, the longest hold among them, and the size of the
// step's next batch.
type movedPostsCopyStepRun struct {
	name              MovedPostsCopyStep
	batches           int
	smallest, largest int
	longest           time.Duration
	next              int
}

// MarkMovedPostsCopyDone records the copy of the moved posts done, which readiness reads before a
// process of this build serves. It refuses a copy with a step that has not ended (CopyMovedPosts),
// and one that left a message with no comment.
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
		  and not exists (select from messages m where not exists (select from comments c where c.id = m.id))`,
		movedPostsCopyEnded)
	if err != nil {
		return fmt.Errorf("record the copy of the moved posts done: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return errors.New("record the copy of the moved posts done: a step has not ended, or a message has no comment")
	}
	return nil
}

// movedPostsCopyIndex is the place of the step named name in the copy, or -1 for none.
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

// copyBatchResult is what one batch did: the step it ran, none where every step had ended before
// it, the source rows it read, whether it ended its step, how long its transaction held its locks,
// the most source rows it could read, and its step's measured size.
type copyBatchResult struct {
	step          MovedPostsCopyStep
	rows          int64
	ended         bool
	held          time.Duration
	size, ceiling int
}

// copyMovedPostsBatch runs the next batch of the copy, of size(step) rows for the step it runs, and
// answers it with the attempts it took. An attempt after one that MovedPostsLockBound ended reads
// half as many rows. A batch of one row that it ended runs again under its lock_timeout alone: the
// row's own work, such as a long conversation, can take longer than the bound with no lock to wait
// for, and a smaller batch does not exist.
func copyMovedPostsBatch(ctx context.Context, pool *Pool, size func(copyStep) int) (result copyBatchResult, attempts int, err error) {
	bounded := true
	attempts, err = retryMovedPostsBatch(ctx, "the copy of the moved posts", func() error {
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
// batch gives back every lock the transaction holds and runs batch again in a new one, up to
// copyBatchRetries times in all. batch takes its locks within MovedPostsLockBound. of names what the
// batch is a part of, for the log and the error.
func InMovedPostsBatch(ctx context.Context, pool *Pool, of string, batch func(tx pgx.Tx) error) error {
	_, err := retryMovedPostsBatch(ctx, of, func() error {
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

func retryMovedPostsBatch(ctx context.Context, of string, try func() error) (attempts int, err error) {
	pause := movedPostsCopyLockRetry
	for attempt := 1; ; attempt++ {
		err := try()
		if err == nil {
			return attempt, nil
		}
		state := ReadSQLState(err)
		if !errors.Is(err, ErrLockBound) && !state.Is(pgerrcode.LockNotAvailable) && !state.Is(pgerrcode.DeadlockDetected) {
			return attempt, err
		}
		if attempt >= copyBatchRetries {
			return attempt, fmt.Errorf("a batch of %s met a held lock %d times: %w", of, attempt, err)
		}
		slog.Info("dispatch: a batch of the moved posts met a held lock; it runs again", "of", of, "error", err, "attempt", attempt, "pause", pause)
		if err := clock.Real().Sleep(ctx, pause); err != nil {
			return attempt, err
		}
		pause = min(2*pause, movedPostsCopyLockRetryMax)
	}
}

// tryCopyMovedPostsBatch runs one batch in a transaction of its own: it takes the copy's record,
// runs the batch of the step the record names from its cursor, and records the batch's last key, or
// the next step where the batch read no row, or that every step has ended after the last one.
func tryCopyMovedPostsBatch(ctx context.Context, pool *Pool, size func(copyStep) int, bounded bool) (copyBatchResult, error) {
	ctx = poolguard.WithTransactionTracking(ctx)
	tx, err := pool.Begin(ctx)
	if err != nil {
		return copyBatchResult{}, fmt.Errorf("begin a batch of the copy of the moved posts: %w", err)
	}
	defer tx.Rollback(ctx)
	// The record before the batch's lock_timeout: a second runner waits here for the first's batch
	// however long its statement runs, and the timeout bounds only the waits on other rows.
	var current string
	var cursor []*string
	var done bool
	if err := tx.QueryRow(ctx, `select step, cursor, done from moved_posts_copy for update`).Scan(&current, &cursor, &done); err != nil {
		return copyBatchResult{}, fmt.Errorf("read the record of the copy of the moved posts: %w", err)
	}
	if done || current == movedPostsCopyEnded {
		return copyBatchResult{}, nil
	}
	// One round trip sets the batch up: its 500 ms lock_timeout, and a custom plan for each statement,
	// which is prepared once and run with each batch's cursor, so its plan reads the keys past the
	// cursor at hand through the key's index.
	if _, err := tx.Exec(ctx, `select set_config('lock_timeout', $1, true),
		set_config('plan_cache_mode', 'force_custom_plan', true)`, movedPostsBatchLockTimeout); err != nil {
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
	restore := func() {}
	if bounded && false {
		restore = QueueStatementTimeout(write, MovedPostsLockBound)
	}
	write.Queue(step.sql, args...).QueryRow(func(row pgx.Row) error {
		if err := row.Scan(scan...); !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		return nil
	})
	restore()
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
