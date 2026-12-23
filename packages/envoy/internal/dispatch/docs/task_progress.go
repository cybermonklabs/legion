package docs

import (
	"context"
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

const TaskProgressRule = "paragraph-task-markers-v1"

const TaskProgressOwedChannel = "dispatch_task_progress_owed"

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

func (s *Service) ReconcileTaskProgress(ctx context.Context) (driftLeft bool) {
	ctx = poolguard.WithTransactionTracking(ctx)
	counted, retries := 0, 0
	var after int64
	page := taskProgressBatch
	remaining := false
pass:
	for ctx.Err() == nil {
		batch, err := s.reconcileTaskProgressBatch(ctx, after, page)
		switch {
		case err != nil:
			if ctx.Err() != nil {
				return false
			}
			s.log().Error("dispatch: reconcile issue task progress; the batch wrote nothing and is retried smaller",
				"error", err, "after", after, "page", page, "issues", batch.keys)
			page = max(1, page/2)
		case batch.full:
			counted += batch.written
			after, remaining = batch.last, batch.remaining
			continue
		default:
			counted += batch.written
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

type taskProgressBatchResult struct {
	keys      []string
	last      int64
	full      bool
	written   int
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
	result.written, result.remaining = len(written), remaining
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
			rows, err := tx.Query(ctx, taskProgressPublish, keys, versions, done, total, owedRows)
			if err != nil {
				return fmt.Errorf("record owed issues' task progress: %w", err)
			}
			if written, err = pgx.CollectRows(rows, pgx.RowTo[string]); err != nil {
				return fmt.Errorf("record owed issues' task progress: %w", err)
			}
		}
		if err := tx.QueryRow(ctx, taskProgressRemaining).Scan(&remaining); err != nil {
			return fmt.Errorf("check for owed issue task counts left: %w", err)
		}
		s.taskProgressTest.written(ctx, tx.Conn().PgConn().PID())
		return nil
	})
	if err != nil {
		return nil, false, err
	}
	return written, remaining, nil
}

const (
	taskProgressTransactionTimeout = 4 * time.Second
	taskProgressStatementTimeout   = time.Second
	taskProgressLockTimeout        = 200 * time.Millisecond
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
	ctx, cancel := context.WithTimeout(ctx, bounds.transaction)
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
