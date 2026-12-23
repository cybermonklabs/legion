package docs

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/retry"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
	"github.com/sjawhar/envoy/poolguard"
)

// TaskProgressRule names the rule this build reads a document's task items by (pmdoc.CountTasks,
// pmdoc.CountTasksMarkdown): a box opens a task only at the start of a list item's first paragraph
// or text block, so a heading that opens with a box is text. It numbers that reading of a count,
// and not the block schema, the renderer or the display tree's cache. Every count this build
// writes stamps it, beside the version it counted, in issue_task_progress_rules (migration
// 20261209152803), and a count stamped with another rule is counted again (TaskProgressDrift). A
// change of what a count reads is a new label.
const TaskProgressRule = "paragraph-task-markers-v1"

// TaskProgressOwedChannel is the Postgres channel that the deferred triggers on artifact_versions
// and issues (their function task_progress_owe, migrations 20261222175306 to 20261222175308)
// notify at the commit of a transaction that owed an issue its count in task_progress_owed, which
// wakes the task progress loop of every process (RunTaskProgressReconciliation).
const TaskProgressOwedChannel = "dispatch_task_progress_owed"

// RecordTaskProgress stores on the issue owning artifactID, when that artifact is the issue's
// primary document, the task items tree holds (pmdoc.CountTasks) - tasks_total every task item,
// tasks_done every checked one - and tasks_version, the number of the document's latest version,
// which the caller has written already, and stamps that version and TaskProgressRule beside them
// (recordTaskProgressStatement); so the issue read and list answer progress without parsing a
// document, and the version's trigger, which runs at the commit, finds the count current and owes
// the issue nothing (migration 20261222175306). It runs in the transaction that writes the
// version, so the version, the counts and the stamp commit together or not at all; a project
// document or a non-primary artifact owns no issue row and records nothing. The caller holds the
// issue's owner lock already (lockArtifactOwner, requireOpenOwner), and every writer of the row
// takes that lock before the row, so this write waits on nothing.
func RecordTaskProgress(ctx context.Context, tx pgx.Tx, artifactID string, tree *pmdoc.Node) error {
	return recordTaskProgress(ctx, tx, artifactID, pmdoc.CountTasks(tree))
}

func recordTaskProgress(
	ctx context.Context, tx pgx.Tx, artifactID string, progress pmdoc.TaskProgress,
) error {
	return writeExec(ctx, tx, "record issue task progress", recordTaskProgressStatement,
		artifactID, progress.Done, progress.Total)
}

const recordTaskProgressStatement = `
	with counted as (
		update issues i
		set tasks_done = $2, tasks_total = $3,
		    tasks_version = (select coalesce(max(number), 0) from artifact_versions where artifact_id = $1)
		where i.key = (select issue_key from artifacts where id = $1 and is_primary)
		returning i.key, i.tasks_version
	)` + stampTaskProgress

const stampTaskProgress = `
	insert into issue_task_progress_rules as r (issue_key, counted_version, rule)
	select key, tasks_version, '` + TaskProgressRule + `' from counted
	on conflict (issue_key) do update set counted_version = excluded.counted_version, rule = excluded.rule`

const latestPrimaryVersion = `coalesce((
	select v.number from artifact_versions v
	where v.artifact_id = (select a.id from artifacts a where a.issue_key = i.key and a.is_primary)
	order by v.number desc limit 1
), 0)`

// TaskProgressDrift is the issues whose stored task count is not this build's count of their
// primary document's latest version, as a parenthesised predicate on `issues i`: a count that
// names an older version than the latest, or that names none - never counted, as the migration
// that added these columns left every row, or versioned by a server that wrote no count - and a
// count that no stamp vouches for, whatever version it names: one of issue_task_progress_rules
// naming the issue's key, its tasks_version and TaskProgressRule. So a count an earlier build
// wrote, which stamps nothing, an earlier build's late count of the latest version, whose stamp
// names the version before it or nothing, and a count read by an earlier rule are each drift, and
// a stamp is trusted only while both tests hold. The predicate is a plain read, so it waits on
// nothing. The reconciliation reads it only of the issues task_progress_owed holds. The issue read
// at a cut reads it too, through the shadows (api's tasksAtTheCutStatement), so that read and the
// reconciliation never disagree: there the version test reads the versions at the cut, and a stamp
// of a later version vouches for no count at it.
const TaskProgressDrift = `(i.tasks_version is distinct from ` + latestPrimaryVersion + `
	or not exists (
		select 1 from issue_task_progress_rules r
		where r.issue_key = i.key and r.counted_version = i.tasks_version and r.rule = '` + TaskProgressRule + `'
	))`

const taskProgressBatch = 50

const (
	taskProgressRetryFirst   = time.Second
	taskProgressRetryCeiling = time.Minute
)

// RunTaskProgressReconciliation counts, for as long as ctx lives, the primary document of each
// issue task_progress_owed holds whose stored task count is not this build's count of its latest
// version (TaskProgressDrift), in batches (ReconcileTaskProgress). It is a woken loop
// (duty.RunWoken) with no lease: one pass at start, which counts what is owed however it came to
// be owed - the drift the migration that made the table owed (20261222175309), a notification no
// process heard - then a pass on each wake, and one at each due time a pass asks for. Its two
// wakes are registered on the process's listener hub before the hub runs (cmd/dispatch's
// configureWakes), which signals each of them after each LISTEN too, so what was owed while the
// hub had no connection is counted then: owed, on TaskProgressOwedChannel, which the deferred
// triggers notify when the commit of a version or of an issue left the issue's count behind its
// latest version (migration 20261222175306), and membership, on processes.MembershipChannel. With
// nothing owed and nothing due it holds no timer and makes no statement.
//
// A trigger cannot judge a count read by another rule, since the rule is this build's label
// (TaskProgressRule). So at its boot, and after each change of the registry's membership, the loop
// owes every issue a stamp of another rule vouches for, through the index of the stamps by rule
// (oweOtherRules): a process of another build stamps by its own rule while a roll runs, and each
// such process leaves the registry - its deregistration, or the prune of a process that died -
// which notifies processes.MembershipChannel.
//
// Every process runs this loop, under no lease: a batch takes each issue's owner lock without
// waiting (store.TryLockOwners), so two processes never write one issue at once, and a lease
// another build's process held would run none of it. An issue a pass could not lock or record
// stays owed, and the pass asks for the next one taskProgressRetryFirst after it, doubling to a
// minute (retryBackoffInForce), until a pass leaves none. Each issue's latest version markdown
// is read for its task items alone (pmdoc.CountTasksMarkdown), so a spec the Proof schema refuses
// elsewhere - a table row wider than its header - is still counted; an issue whose spec the reader
// cannot read at all is logged and counted as holding none, so one broken document does not hold
// the rest back. No wait of the loop holds a transaction or an owner lock, and every wait ends with
// ctx, which is when the loop returns. Its timer and the waits of each pass run on the service's
// clock (Deps.Clock).
//
// Forwarding a signal to the merged wake can outlast the round that cleared its flag, so the arrival
// of a signal alone earns no round: worked records a signal of either channel that no round has
// begun after, and a pass after the boot runs a round only for it or at the due time the last round
// asked for. changed records an owe step owed, by a membership signal or by a failed owe step, and a
// retry it leaves runs at its due time, which neither a pause nor a served signal brings forward. A
// pass after the boot first holds under a pause a test asked of the loop (taskProgressWorker), and
// once resumed decides by the same rule, so a signal that came with the pause or during it is served
// by that pass.
func (s *Service) RunTaskProgressReconciliation(ctx context.Context, owed, membership <-chan struct{}) {
	ctx = poolguard.WithTransactionTracking(ctx)
	worker := s.hooks.taskProgressWorker()
	var changed, worked atomic.Bool
	backoff := s.taskProgressTest.retryBackoffInForce()
	cause := TaskProgressBoot
	var due time.Time
	duty.RunWoken(ctx, duty.WokenLoop{
		Wake:    duty.MergeWakes(ctx, duty.FlagOnWake(ctx, owed, &worked), duty.FlagOnWake(ctx, membership, &changed, &worked), worker.askedPause()),
		Clock:   s.clock,
		Waiting: s.taskProgressTest.waitingHook(),
		Pass: func(ctx context.Context) time.Time {
			if cause != TaskProgressBoot {
				worker.holdIfPaused(ctx)
				if !worked.Load() && (due.IsZero() || s.clock.Now().Before(due)) {
					return due
				}
			}
			worked.Store(false)
			driftLeft := false
			if (changed.Swap(false) || cause == TaskProgressBoot) && !s.oweOtherRules(ctx) {
				changed.Store(true)
				driftLeft = true
			}
			if s.ReconcileTaskProgress(ctx) {
				driftLeft = true
			}
			if ctx.Err() != nil {
				return time.Time{}
			}
			worker.roundEnded(cause, driftLeft)
			cause = TaskProgressOwed
			if !driftLeft {
				backoff.Reset()
				due = time.Time{}
				return due
			}
			due = s.clock.Now().Add(backoff.Next())
			return due
		},
	})
}

const taskProgressOweBatch = 1000

const (
	taskProgressOwePageHead = `
	with candidates as (
		select r.rule, r.issue_key from issue_task_progress_rules r
		where r.rule `
	taskProgressOwePageTail = ` '` + TaskProgressRule + `' and (r.rule, r.issue_key) > ($1::text, $2::text)
		order by r.rule, r.issue_key
		limit $3
	), owed as (
		insert into task_progress_owed (issue_key)
		select c.issue_key from candidates c
		where exists (select 1 from issues i where i.key = c.issue_key)
		  and not exists (select 1 from task_progress_owed o where o.issue_key = c.issue_key)
		returning issue_key
	), last as (
		select c.rule, c.issue_key from candidates c order by c.rule desc, c.issue_key desc limit 1
	)
	select (select count(*) from candidates), coalesce((select rule from last), ''),
	       coalesce((select issue_key from last), ''), (select count(*) from owed)`
	taskProgressOweBelow = taskProgressOwePageHead + "<" + taskProgressOwePageTail
	taskProgressOweAbove = taskProgressOwePageHead + ">" + taskProgressOwePageTail
)

func (s *Service) oweOtherRules(ctx context.Context) bool {
	batch := s.taskProgressTest.oweBatchInForce()
	var owed int64
	for _, page := range []string{taskProgressOweBelow, taskProgressOweAbove} {
		afterRule, afterKey := "", ""
		for {
			var read, taken int64
			var lastRule, lastKey string
			err := s.runTaskProgressTransaction(ctx, "owe", batch, func(ctx context.Context, tx pgx.Tx) error {
				if err := tx.QueryRow(ctx, page, afterRule, afterKey, batch).Scan(&read, &lastRule, &lastKey, &taken); err != nil {
					return fmt.Errorf("owe the issues another rule's stamp vouches for: %w", err)
				}
				return nil
			})
			if err != nil {
				if ctx.Err() == nil {
					s.log().Error("dispatch: issue task progress reconciliation could not owe the counts another rule stamped", "error", err)
				}
				return false
			}
			owed += taken
			if read < int64(batch) {
				break
			}
			afterRule, afterKey = lastRule, lastKey
		}
	}
	if owed > 0 {
		s.log().Info("dispatch: owed the issue task counts another rule stamped", "issues", owed)
	}
	s.taskProgressTest.owedOtherRules()
	return true
}

const (
	taskProgressPassRetries      = 5
	taskProgressPassRetryFirst   = 200 * time.Millisecond
	taskProgressPassRetryCeiling = time.Second
)

var taskProgressPassBackoff = retry.Backoff{Base: taskProgressPassRetryFirst, Cap: taskProgressPassRetryCeiling}

// ReconcileTaskProgress runs one reconciliation pass: batches (reconcileTaskProgressBatch) over
// the rows of task_progress_owed in id order, from a cursor, until no owed issue it can lock and
// record remains. A batch whose snapshot read a full page of rows moves the cursor past the last row
// it read and goes straight to the next batch: each issue those rows owe it wrote, or found current
// or gone, or left owed because another writer held it or moved its version after the snapshot. A
// batch that reached the end of the rows ends the pass where its publish found none owed anywhere,
// behind the cursor included; where it found some, the pass retries from the first row after a
// backoff. A batch that failed - a bound that ended one of its transactions, a lock it could not
// take in time, a failure of the database - wrote and deleted nothing, so the cursor stays where it
// was and the batch after it reads half as many rows, down to one, after a backoff. Each retry
// counts against taskProgressPassRetries, and an issue that fails alone is logged, as every failed
// batch is, and stays owed for a later pass. It reports whether it gave up with an owed issue left;
// a pass ctx ended reports none.
func (s *Service) ReconcileTaskProgress(ctx context.Context) (driftLeft bool) {
	ctx = poolguard.WithTransactionTracking(ctx)
	counted, retries := 0, 0
	var after int64
	page := taskProgressBatch
	remaining := false
pass:
	for ctx.Err() == nil {
		batch, err := s.reconcileTaskProgressBatch(ctx, after, page)
		if err == nil && len(batch.keys) > 0 {
			s.log().Info(taskProgressBatchCommitted, "written", len(batch.written), "issues", batch.written,
				"retry", retries, "after", after, "page", page)
		}
		switch {
		case err != nil:
			if ctx.Err() != nil {
				return false
			}
			s.log().Error("dispatch: reconcile issue task progress; the batch wrote nothing and is retried smaller",
				"code", store.ReadSQLState(err).Code(), "error", err, "after", after, "page", page, "issues", batch.keys)
			page = max(1, page/2)
		case batch.full:
			counted += len(batch.written)
			after, remaining = batch.last, batch.remaining
			continue
		default:
			counted += len(batch.written)
			switch {
			case len(batch.keys) > 0:
				remaining = batch.remaining
			case after == 0:
				remaining = false
			}
			if !remaining {
				break pass
			}
			after = 0
		}
		retries++
		if retries > taskProgressPassRetries {
			s.log().Warn("dispatch: issue task progress reconciliation pass left drift",
				"counted", counted)
			driftLeft = true
			break
		}
		if s.clock.Sleep(ctx, taskProgressPassBackoff.Ceiling(retries)) != nil {
			return false
		}
	}
	if counted > 0 {
		s.log().Info("dispatch: reconciled issue task progress", "issues", counted)
	}
	return driftLeft
}

const taskProgressBatchCommitted = "dispatch: issue task progress batch committed"

type taskProgressBatchResult struct {
	keys      []string
	last      int64
	full      bool
	written   []string
	remaining bool
}

func (s *Service) reconcileTaskProgressBatch(ctx context.Context, after int64, page int) (taskProgressBatchResult, error) {
	var result taskProgressBatchResult
	snapshot, last, read, err := s.snapshotTaskProgress(ctx, after, page)
	if err != nil {
		return result, err
	}
	result.keys = keysOf(snapshot, func(issue taskProgressIssue) string { return issue.key })
	result.last, result.full = last, read == page
	if len(snapshot) == 0 {
		return result, nil
	}
	s.taskProgressTest.count(ctx, result.keys)
	written, remaining, err := s.publishTaskProgress(ctx, s.countTaskProgress(snapshot))
	if err != nil {
		return result, err
	}
	result.written, result.remaining = written, remaining
	return result, nil
}

type taskProgressIssue struct {
	key      string
	owedRows []int64
	version  int
	markdown string
	progress pmdoc.TaskProgress
}

var taskProgressSnapshot = `
	with page as (
		select o.id, o.issue_key from task_progress_owed o
		where o.id > $1
		order by o.id
		limit $2
	), i as (
		select p.issue_key as key, min(p.id) as first, array_agg(p.id order by p.id) as owed
		from page p
		group by p.issue_key
	)
	select i.key, i.owed, ` + latestPrimaryVersion + `,
	       coalesce((
	         select ` + versions.TextOf("v") + ` from artifacts a join artifact_versions v on v.artifact_id = a.id
	         where a.issue_key = i.key and a.is_primary and ` + versions.IsDocument("v") + `
	         order by v.number desc limit 1
	       ), ''),
	       (select max(id) from page), (select count(*) from page)
	from i
	order by i.first`

func (s *Service) snapshotTaskProgress(ctx context.Context, after int64, page int) (snapshot []taskProgressIssue, last int64, read int, err error) {
	err = s.runTaskProgressTransaction(ctx, "snapshot", page, func(ctx context.Context, tx pgx.Tx) error {
		rows, err := tx.Query(ctx, taskProgressSnapshot, after, page)
		if err != nil {
			return fmt.Errorf("list owed issue task counts: %w", err)
		}
		snapshot, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (taskProgressIssue, error) {
			var issue taskProgressIssue
			err := row.Scan(&issue.key, &issue.owedRows, &issue.version, &issue.markdown, &last, &read)
			return issue, err
		})
		if err != nil {
			return fmt.Errorf("read owed issue task counts: %w", err)
		}
		return nil
	})
	return snapshot, last, read, err
}

func (s *Service) countTaskProgress(snapshot []taskProgressIssue) []taskProgressIssue {
	for index := range snapshot {
		issue := &snapshot[index]
		if issue.markdown == "" {
			continue
		}
		progress, err := pmdoc.CountTasksMarkdown(issue.markdown)
		if err != nil {
			s.log().Warn("dispatch: issue task progress reconciliation cannot read the spec; counting none",
				"issue", issue.key, "error", LoggedError(err))
			continue
		}
		issue.progress = progress
	}
	return snapshot
}

const taskProgressPublish = `
	with batch(key, version, done, total) as (
		select * from unnest($1::text[], $2::int[], $3::int[], $4::int[])
	), counted as (
		update issues i
		set tasks_done = b.done, tasks_total = b.total, tasks_version = b.version
		from batch b
		where i.key = b.key and ` + latestPrimaryVersion + ` = b.version and ` + TaskProgressDrift + `
		returning i.key, i.tasks_version
	), stamped as (` + stampTaskProgress + `
		returning r.issue_key
	), settled as (
		delete from task_progress_owed o
		where o.id = any($5::bigint[])
		  and (o.issue_key in (select key from counted)
		       or not exists (select 1 from issues i where i.key = o.issue_key and ` + TaskProgressDrift + `))
	)
	select issue_key from stamped`

const taskProgressRemaining = `select exists(select 1 from task_progress_owed)`

func (s *Service) publishTaskProgress(ctx context.Context, counted []taskProgressIssue) (written []string, remaining bool, err error) {
	// The write is a try (store.TryWriteRows), so a lock it would wait for rolls the publish back and leaves the batch owed.
	err = s.runTaskProgressTransaction(ctx, "publish", len(counted), func(ctx context.Context, tx pgx.Tx) error {
		owners := make([]store.Owner, len(counted))
		for index, issue := range counted {
			owners[index] = store.IssueOwner(issue.key)
		}
		taken, err := store.TryLockOwners(ctx, tx, owners...)
		if err != nil {
			return fmt.Errorf("lock owed issues: %w", err)
		}
		s.taskProgressTest.publish(ctx, tx.Conn().PgConn().PID())
		if len(taken) > 0 {
			held := make(map[string]bool, len(taken))
			for _, owner := range taken {
				held[owner.Key] = true
			}
			keys := make([]string, 0, len(taken))
			versions := make([]int, 0, len(taken))
			done := make([]int, 0, len(taken))
			total := make([]int, 0, len(taken))
			var owedRows []int64
			for _, issue := range counted {
				if held[issue.key] {
					keys = append(keys, issue.key)
					versions = append(versions, issue.version)
					done = append(done, issue.progress.Done)
					total = append(total, issue.progress.Total)
					owedRows = append(owedRows, issue.owedRows...)
				}
			}
			if err := store.TryWriteRows(ctx, tx, func(rows pgx.Rows) error {
				keysWritten, err := pgx.CollectRows(rows, pgx.RowTo[string])
				written = keysWritten
				return err
			}, taskProgressPublish, keys, versions, done, total, owedRows); err != nil {
				if errors.Is(err, store.ErrRowsBusy) {
					s.log().Info(taskProgressPublishRefused, "site", "task-progress", "issues", keys, "error", err)
				}
				return fmt.Errorf("record owed issues' task progress: %w", err)
			}
		}
		if err := tx.QueryRow(ctx, taskProgressRemaining).Scan(&remaining); err != nil {
			return fmt.Errorf("check for owed issue task counts left: %w", err)
		}
		s.taskProgressTest.written(ctx, tx.Conn().PgConn().PID())
		return nil
	})
	if errors.Is(err, store.ErrRowsBusy) {
		return nil, true, nil
	}
	if err != nil {
		return nil, false, err
	}
	return written, remaining, nil
}

const taskProgressPublishRefused = "dispatch: issue task progress: the publish was refused a lock; the batch is left for the next pass"

const (
	taskProgressTransactionTimeout = 4 * time.Second
	taskProgressClientMargin       = 250 * time.Millisecond
	taskProgressStatementTimeout   = time.Second
	taskProgressLockTimeout        = time.Millisecond
	taskProgressIdleTimeout        = 500 * time.Millisecond
	taskProgressRollbackTimeout    = 500 * time.Millisecond
)

type taskProgressBounds struct {
	transaction, statement, lock, idle time.Duration
}

var taskProgressLimits = taskProgressBounds{
	transaction: taskProgressTransactionTimeout,
	statement:   taskProgressStatementTimeout,
	lock:        taskProgressLockTimeout,
	idle:        taskProgressIdleTimeout,
}

func (b taskProgressBounds) beginQuery() string {
	millis := func(d time.Duration) string { return strconv.FormatInt(d.Milliseconds(), 10) }
	return strings.Join([]string{
		"begin isolation level read committed",
		// PostgreSQL keeps a timer armed at BEGIN running when a positive value replaces it, and arms one anew only from 0.
		"set local transaction_timeout = 0",
		"set local transaction_timeout = " + millis(b.transaction),
		store.StatementTimeoutSetting(b.statement),
		"set local lock_timeout = " + millis(b.lock),
		"set local idle_in_transaction_session_timeout = " + millis(b.idle),
	}, "; ")
}

type taskProgressTransaction struct {
	phase        string
	page         int
	pid          uint32
	began, ended time.Time
	err          error
}

func (s *Service) runTaskProgressTransaction(
	ctx context.Context, phase string, page int, fn func(context.Context, pgx.Tx) error,
) (err error) {
	test := s.taskProgressTest
	bounds := test.boundsInForce()
	ctx, cancel := context.WithTimeout(ctx, bounds.transaction+taskProgressClientMargin)
	defer cancel()
	record := taskProgressTransaction{phase: phase, page: page, began: time.Now()}
	if test != nil && test.afterTransaction != nil {
		defer func() {
			record.ended, record.err = time.Now(), err
			test.afterTransaction(record)
		}()
	}
	tx, err := s.store.Pool.BeginTx(ctx, pgx.TxOptions{BeginQuery: bounds.beginQuery()})
	if err != nil {
		return fmt.Errorf("begin the task progress %s: %w", phase, err)
	}
	record.pid = tx.Conn().PgConn().PID()
	defer func() {
		rollback, cancel := context.WithTimeout(context.WithoutCancel(ctx), taskProgressRollbackTimeout)
		defer cancel()
		_ = tx.Rollback(rollback)
	}()
	if err := fn(ctx, tx); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit the task progress %s: %w", phase, err)
	}
	return nil
}

type taskProgressTest struct {
	firstRetry       time.Duration
	bounds           *taskProgressBounds
	oweBatch         int
	inCount          func(ctx context.Context, keys []string)
	inPublish        func(ctx context.Context, pid uint32)
	publishWritten   func(ctx context.Context, pid uint32)
	afterTransaction func(taskProgressTransaction)
	waiting          func(at time.Time, ok bool)
	rulesOwed        func()
}

func (t *taskProgressTest) retryBackoffInForce() duty.Backoff {
	backoff := duty.Backoff{First: taskProgressRetryFirst, Max: taskProgressRetryCeiling}
	if t != nil && t.firstRetry != 0 {
		backoff.First = t.firstRetry
	}
	return backoff
}

func (t *taskProgressTest) boundsInForce() taskProgressBounds {
	if t == nil || t.bounds == nil {
		return taskProgressLimits
	}
	return *t.bounds
}

func (t *taskProgressTest) oweBatchInForce() int {
	if t == nil || t.oweBatch == 0 {
		return taskProgressOweBatch
	}
	return t.oweBatch
}

func (t *taskProgressTest) waitingHook() func(time.Time, bool) {
	if t == nil {
		return nil
	}
	return t.waiting
}

func (t *taskProgressTest) count(ctx context.Context, keys []string) {
	if t != nil && t.inCount != nil {
		t.inCount(ctx, keys)
	}
}

func (t *taskProgressTest) publish(ctx context.Context, pid uint32) {
	if t != nil && t.inPublish != nil {
		t.inPublish(ctx, pid)
	}
}

func (t *taskProgressTest) written(ctx context.Context, pid uint32) {
	if t != nil && t.publishWritten != nil {
		t.publishWritten(ctx, pid)
	}
}

func (t *taskProgressTest) owedOtherRules() {
	if t != nil && t.rulesOwed != nil {
		t.rulesOwed()
	}
}

func keysOf[T any](items []T, key func(T) string) []string {
	keys := make([]string, len(items))
	for index, item := range items {
		keys[index] = key(item)
	}
	return keys
}
