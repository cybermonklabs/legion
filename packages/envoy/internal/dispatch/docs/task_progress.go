package docs

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/retry"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// TaskProgressRule names the rule this build reads a document's task items by (pmdoc.CountTasks,
// pmdoc.CountTasksMarkdown): a box opens a task only at the start of a list item's first paragraph
// or text block, so a heading that opens with a box is text. It numbers that reading of a count,
// and not the block schema, the renderer or the display tree's cache. Every count this build
// writes stamps it, beside the version it counted, in issue_task_progress_rules (migration
// 20261209152803), and a count stamped with another rule is counted again (TaskProgressDrift). A
// change of what a count reads is a new label.
const TaskProgressRule = "paragraph-task-markers-v1"

// RecordTaskProgress stores on the issue owning artifactID, when that artifact is the issue's
// primary document, the task items tree holds (pmdoc.CountTasks) - tasks_total every task item,
// tasks_done every checked one - and tasks_version, the number of the document's latest version,
// which the caller has written already, and stamps that version and TaskProgressRule beside them
// (recordTaskProgressStatement); so the issue read and list answer progress without parsing a
// document, and a count whose stamp names another version or rule is one the reconciliation
// (RunTaskProgressReconciliation) takes again. It runs in the transaction that writes the version,
// so the version, the counts and the stamp commit together or not at all; a project document or a
// non-primary artifact owns no issue row and records nothing. The caller holds the issue's owner
// lock already (lockArtifactOwner, requireOpenOwner), and every writer of the row takes that lock
// before the row, so this write waits on nothing.
func RecordTaskProgress(ctx context.Context, tx pgx.Tx, artifactID string, tree *pmdoc.Node) error {
	return recordTaskProgress(ctx, tx, artifactID, pmdoc.CountTasks(tree))
}

// recordTaskProgress writes progress onto the issue owning artifactID, when that artifact is its
// primary document, naming the document's latest version, which the caller has written already:
// the statement goes through write, so a joined transaction runs it in its write phase, after the
// version's insert, and its subquery reads the version there.
func recordTaskProgress(
	ctx context.Context, tx pgx.Tx, artifactID string, progress pmdoc.TaskProgress,
) error {
	return writeExec(ctx, tx, "record issue task progress", recordTaskProgressStatement,
		artifactID, progress.Done, progress.Total)
}

// recordTaskProgressStatement writes the count $2 of $3 onto the issue whose primary document is
// $1, naming that document's latest version, and stamps the issue's count in the same statement
// (stampTaskProgress): the stamp takes the version from the update's own returning, so it names
// the version the update wrote and no version read before it, and a document that is no issue's
// primary updates no row and stamps none.
const recordTaskProgressStatement = `
	with counted as (
		update issues i
		set tasks_done = $2, tasks_total = $3,
		    tasks_version = (select coalesce(max(number), 0) from artifact_versions where artifact_id = $1)
		where i.key = (select issue_key from artifacts where id = $1 and is_primary)
		returning i.key, i.tasks_version
	)` + stampTaskProgress

// stampTaskProgress is the insert that ends a statement whose CTE `counted` returns the key and
// the tasks_version of each issue it wrote a count onto: it stamps each one's row of
// issue_task_progress_rules with that version and TaskProgressRule, in place of the row any
// earlier count left. An insert, so its command tag counts the issues it stamped.
const stampTaskProgress = `
	insert into issue_task_progress_rules as r (issue_key, counted_version, rule)
	select key, tasks_version, '` + TaskProgressRule + `' from counted
	on conflict (issue_key) do update set counted_version = excluded.counted_version, rule = excluded.rule`

// RecordTaskProgressMarkdown is RecordTaskProgress for a caller that holds the canonical markdown
// it has just stored as the document's version rather than the tree: issue creation and an upload
// insert their version row themselves, after the document write, and record the count once the
// row exists so tasks_version names it. The markdown is read for its task items alone
// (pmdoc.CountTasksMarkdown): a count never needs the whole document to fit the Proof schema.
func RecordTaskProgressMarkdown(ctx context.Context, tx pgx.Tx, artifactID, markdown string) error {
	progress, err := pmdoc.CountTasksMarkdown(markdown)
	if err != nil {
		return fmt.Errorf("count the stored document's task items: %w", err)
	}
	return recordTaskProgress(ctx, tx, artifactID, progress)
}

// latestPrimaryVersion is the number of the latest version of issue i's primary document, in a
// query whose `from issues i` is in scope: the greatest artifact_versions.number of that document,
// or 0 for an issue whose document has no version row, which a count taken from no version
// matches. The reconciliation's drift predicate and its batch both read it, so the two never
// disagree on which version a count names.
const latestPrimaryVersion = `(
	select coalesce(max(v.number), 0)
	from artifacts a join artifact_versions v on v.artifact_id = a.id
	where a.issue_key = i.key and a.is_primary
)`

// TaskProgressDrift is the issues whose stored task count is not this build's count of their
// primary document's latest version, as a parenthesised predicate on `issues i`: a count that
// names an older version than the latest, or that names none - never counted, as the migration
// that added these columns left every row, or versioned by a server that wrote no count - and a
// count that no stamp vouches for, whatever version it names: one of issue_task_progress_rules
// naming the issue's key, its tasks_version and TaskProgressRule. So a count an earlier build
// wrote, which stamps nothing, an earlier build's late count of the latest version, whose stamp
// names the version before it or nothing, and a count read by an earlier rule are each drift, and
// a stamp is trusted only while both tests hold. The predicate is a plain read, so it waits on
// nothing. The issue read at a cut reads it too, through the shadows (api's
// tasksAtTheCutStatement), so that read and the reconciliation never disagree: there the version
// test reads the versions at the cut, and a stamp of a later version vouches for no count at it.
const TaskProgressDrift = `(i.tasks_version is distinct from ` + latestPrimaryVersion + `
	or not exists (
		select 1 from issue_task_progress_rules r
		where r.issue_key = i.key and r.counted_version = i.tasks_version and r.rule = '` + TaskProgressRule + `'
	))`

// taskProgressBatch is the most issues one reconciliation batch counts: what its snapshot reads
// and its publish writes, each in a transaction of its own.
const taskProgressBatch = 50

// taskProgressMaintenance is how often the reconciliation runs a round after its boot round
// (RunTaskProgressReconciliation).
const taskProgressMaintenance = time.Minute

// The retries of a round: taskProgressRoundRetries is how many more passes a round runs after its
// first while drift it could not lock or record remains, the first taskProgressRoundRetryFirst
// after the first pass, each later one waiting twice as long as the one before, never more than
// taskProgressRoundRetryCeiling (taskProgressRoundBackoff). Six retries from one second wait 63 s
// in all, so an issue a writer holds for up to about a minute is still counted in the round that
// found it; the ceiling bounds a retry's wait should the count or the first wait grow, and is
// never reached by the six.
const (
	taskProgressRoundRetries      = 6
	taskProgressRoundRetryFirst   = time.Second
	taskProgressRoundRetryCeiling = time.Minute
)

// taskProgressRoundBackoff is a round's retries' schedule, read by the wait the last retry used
// (Next): taskProgressRoundRetryFirst doubling up to taskProgressRoundRetryCeiling.
var taskProgressRoundBackoff = retry.Backoff{Base: taskProgressRoundRetryFirst, Cap: taskProgressRoundRetryCeiling}

// RunTaskProgressReconciliation counts the primary document of every issue whose stored task count
// is not this build's count of its latest version (TaskProgressDrift), in batches, for as long as
// ctx lives: one round at start and one at each taskProgressMaintenance tick, and none on an
// event. A round evaluates the drift predicate over every issue, so the loop runs it at that pace
// alone; the tick still finds within a minute each count that no writer of this build stamps: a
// count a process of an earlier build writes during a rollout, late or not, the boot pass of an
// earlier build, which counts by its own rule and stamps nothing, and the offline seed on an
// older schema. Every process runs this loop, under no lease: a batch takes each issue's owner
// lock without waiting (store.TryLockOwners), so two processes never write one issue at once, and
// a lease another build's process held would run none of it.
//
// A round is the pass (ReconcileTaskProgress) and, while drift it could not lock or record
// remains, up to taskProgressRoundRetries more passes, one second after it and doubling to at most
// a minute, which end as soon as one finds none; drift left after the last is logged and left to
// the next tick. Each issue's latest version markdown is read for its task items alone
// (pmdoc.CountTasksMarkdown), so a spec the Proof schema refuses elsewhere - a table row wider
// than its header - is still counted; an issue whose spec the reader cannot read at all is logged
// and counted as holding none, so one broken document does not hold the rest back. No wait of the
// loop holds a transaction or an owner lock, and every wait and retry ends with ctx, which is
// when the loop returns. A round's waits, and those of each pass, run on the service's clock
// (Deps.Clock). Under the test hooks (Deps.TestHooks) the tick runs every
// Deps.TaskProgressMaintenance where it names a period (testhooks_task_progress.go); a deployment
// ticks every minute.
func (s *Service) RunTaskProgressReconciliation(ctx context.Context) {
	tick := time.NewTicker(s.hooks.taskProgressWorker().interval())
	defer tick.Stop()
	s.runTaskProgressReconciliation(ctx, tick.C)
}

// runTaskProgressReconciliation is the loop: a round, the boot round first, then a rest until the
// next tick starts the next (awaitTaskProgressTick). Under the test hooks (taskProgressWorker) it
// records each round it ends with what started it, and rests under a pause a test asks of it;
// without them each of those seams does nothing.
func (s *Service) runTaskProgressReconciliation(ctx context.Context, tick <-chan time.Time) {
	worker := s.hooks.taskProgressWorker()
	cause := TaskProgressBoot
	for ctx.Err() == nil {
		driftLeft := s.reconcileTaskProgressRound(ctx)
		if ctx.Err() != nil {
			return
		}
		worker.roundEnded(cause, driftLeft)
		if !awaitTaskProgressTick(ctx, tick, worker) {
			return
		}
		cause = TaskProgressMaintenance
	}
}

// awaitTaskProgressTick is the loop's rest between two rounds, which holds no transaction and no
// owner lock: it waits for the next tick, and reports false once ctx ends. Under the test hooks a
// pause asked of the worker holds the loop here (taskProgressWorker.holdIfPaused), and the resume
// that ends the pause returns it to this wait, never to a round.
func awaitTaskProgressTick(ctx context.Context, tick <-chan time.Time, worker *taskProgressWorker) bool {
	for worker.holdIfPaused(ctx) {
		select {
		case <-ctx.Done():
			return false
		case <-tick:
			return true
		case <-worker.askedPause():
		}
	}
	return false
}

// reconcileTaskProgressRound runs one round (RunTaskProgressReconciliation): a pass, then its
// retries while drift remains, each after the wait its schedule gives (roundBackoffInForce). It
// reports whether it gave up with drift left, which it logs; a round ctx ended reports none.
func (s *Service) reconcileTaskProgressRound(ctx context.Context) (driftLeft bool) {
	if !s.ReconcileTaskProgress(ctx) {
		return false
	}
	backoff := s.taskProgressTest.roundBackoffInForce()
	var wait time.Duration
	for range taskProgressRoundRetries {
		wait = backoff.Next(wait)
		if s.clock.Sleep(ctx, wait) != nil {
			return false
		}
		if !s.ReconcileTaskProgress(ctx) {
			return false
		}
	}
	s.log().Warn("dispatch: issue task progress reconciliation left drift it could not lock or record to the next maintenance tick")
	return true
}

// taskProgressPassRetries is how many failed or short batches one reconciliation pass retries
// before it gives up, the attempt'th retry waiting taskProgressPassBackoff's Ceiling(attempt):
// taskProgressPassRetryFirst before the first, doubling up to taskProgressPassRetryCeiling. A
// retry follows a batch that failed or a pass that reached the end of the issues with drift left,
// and the five wait 3.4 s in all before the pass leaves what is left to its round's retries
// (reconcileTaskProgressRound). Five retries halve a batch of taskProgressBatch down to one
// issue (ReconcileTaskProgress).
const (
	taskProgressPassRetries      = 5
	taskProgressPassRetryFirst   = 200 * time.Millisecond
	taskProgressPassRetryCeiling = time.Second
)

// taskProgressPassBackoff is how long a reconciliation pass waits before its attempt'th retry of a
// failed or short batch, read by attempt (Ceiling(attempt)).
var taskProgressPassBackoff = retry.Backoff{Base: taskProgressPassRetryFirst, Cap: taskProgressPassRetryCeiling}

// ReconcileTaskProgress runs one reconciliation pass: batches (reconcileTaskProgressBatch) in key
// order from a cursor, until no drift it can lock and record remains. A batch whose snapshot was
// full moves the cursor past its last issue and goes straight to the next batch, as a backfill of
// more than one batch does: each issue it passed it wrote, or left to the next pass because
// another writer held it, or moved or counted it after the snapshot. A batch that reached the end
// of the issues ends the pass where its publish found no drift left anywhere, its own issues and
// those behind the cursor included; where it found some, the pass retries from the first issue
// after a backoff. A batch that failed - a bound that ended one of its transactions, a lock it
// could not take in time, a failure of the database - wrote nothing, so the cursor stays where it
// was and the batch after it reads half as many issues, down to one, after a backoff. Each retry
// counts against taskProgressPassRetries, and an issue that fails alone is logged, as every
// failed batch is, and stays drift for a later pass. It reports whether it gave up with drift
// left; a pass ctx ended reports none.
func (s *Service) ReconcileTaskProgress(ctx context.Context) (driftLeft bool) {
	ctx = store.WithTransactionTracking(ctx)
	counted, retries := 0, 0
	after, page := "", taskProgressBatch
	// remaining is what the latest publish found: drift past the issues it wrote, in all of issues.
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
				"code", store.SQLState(err), "error", err, "after", after, "page", page, "issues", batch.keys)
			page = max(1, page/2)
		case len(batch.keys) == page:
			counted += len(batch.written)
			after, remaining = batch.keys[len(batch.keys)-1], batch.remaining
			continue
		default:
			counted += len(batch.written)
			// A snapshot that found nothing after the first issue found no drift anywhere; one that
			// found nothing after a later cursor leaves what the last publish read standing.
			switch {
			case len(batch.keys) > 0:
				remaining = batch.remaining
			case after == "":
				remaining = false
			}
			if !remaining {
				break pass
			}
			after = ""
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

// taskProgressBatchCommitted is the line ReconcileTaskProgress writes, at INFO, once a batch's
// publish has committed: how many issues it wrote (written) and their keys (issues), at most a
// page, the pass's retries before it (retry, 0 for its first try), and the cursor and page it read
// from (after, page). A retry after a failed batch shows here by its retry count.
const taskProgressBatchCommitted = "dispatch: issue task progress batch committed"

// taskProgressBatchResult is what one batch did: the keys its snapshot read, in key order, the keys
// of the issues its publish wrote, and whether that publish found drift past them.
type taskProgressBatchResult struct {
	keys      []string
	written   []string
	remaining bool
}

// reconcileTaskProgressBatch counts one batch of at most page drifted issues after the key after,
// in three phases, none of which waits, parses or backs off while a transaction is open:
//   - the snapshot (snapshotTaskProgress), one short transaction that reads the issues, each with
//     its primary document's latest version number and markdown, and takes no owner lock;
//   - the count (countTaskProgress), with no transaction and no owner lock open;
//   - the publish (publishTaskProgress), one short transaction that tries each issue's owner lock
//     and writes the counts and stamps of the issues it took that are still drift at the version
//     the snapshot read, and leaves every other one to the next pass or to the writer that moved
//     it.
//
// Each transaction is bounded (taskProgressBounds), and a failure of either writes nothing.
func (s *Service) reconcileTaskProgressBatch(ctx context.Context, after string, page int) (taskProgressBatchResult, error) {
	var result taskProgressBatchResult
	snapshot, err := s.snapshotTaskProgress(ctx, after, page)
	if err != nil {
		return result, err
	}
	result.keys = keysOf(snapshot, func(issue taskProgressIssue) string { return issue.key })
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

// taskProgressIssue is one issue of a snapshot, and the count taken of it: its key, the latest
// version of its primary document, that version's markdown (empty where it holds none), and the
// count the count phase takes of that markdown.
type taskProgressIssue struct {
	key      string
	version  int
	markdown string
	progress pmdoc.TaskProgress
}

// taskProgressSnapshot reads at most $2 drifted issues after the key $1, in key order, each with
// the latest version of its primary document and the markdown of its newest version that holds
// markdown, or the empty text. The drift predicate filters the issues before the select list is
// read, so an issue whose count is current costs the predicate's index reads and no markdown.
const taskProgressSnapshot = `
	select i.key, ` + latestPrimaryVersion + `,
	       coalesce((
	         select v.markdown from artifacts a join artifact_versions v on v.artifact_id = a.id
	         where a.issue_key = i.key and a.is_primary and v.markdown is not null
	         order by v.number desc limit 1
	       ), '')
	from issues i
	where ` + TaskProgressDrift + ` and i.key > $1
	order by i.key
	limit $2`

// snapshotTaskProgress is a batch's snapshot: taskProgressSnapshot in a transaction of its own,
// whose rows are read whole and closed before it commits.
func (s *Service) snapshotTaskProgress(ctx context.Context, after string, page int) ([]taskProgressIssue, error) {
	var snapshot []taskProgressIssue
	err := s.runTaskProgressTransaction(ctx, "snapshot", page, func(ctx context.Context, tx pgx.Tx) error {
		rows, err := tx.Query(ctx, taskProgressSnapshot, after, page)
		if err != nil {
			return fmt.Errorf("list drifted issue task counts: %w", err)
		}
		snapshot, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (taskProgressIssue, error) {
			var issue taskProgressIssue
			err := row.Scan(&issue.key, &issue.version, &issue.markdown)
			return issue, err
		})
		if err != nil {
			return fmt.Errorf("read drifted issue task counts: %w", err)
		}
		return nil
	})
	return snapshot, err
}

// countTaskProgress is a batch's count phase: each snapshot issue's task items, read from its
// markdown alone, with no transaction open.
func (s *Service) countTaskProgress(snapshot []taskProgressIssue) []taskProgressIssue {
	for index := range snapshot {
		issue := &snapshot[index]
		if issue.markdown == "" {
			continue
		}
		// The markdown is read for its task items alone, so a spec the Proof schema refuses
		// elsewhere (a table row wider than its header) is still counted, and only markdown the
		// reader cannot read at all is counted as none.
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

// taskProgressPublish writes the counts $3 of $4 at the versions $2 onto the issues $1 whose
// primary document's latest version is still that version and whose count is still drift, and
// stamps each of them (stampTaskProgress), in one statement that answers the keys it wrote. It
// runs no separate locking select: its update takes the rows' locks under the caller's owner
// locks, and is sent as a try (store.TryWriteRows), so a row another transaction holds without
// that lock ends it at once.
const taskProgressPublish = `
	with batch(key, version, done, total) as (
		select * from unnest($1::text[], $2::int[], $3::int[], $4::int[])
	), counted as (
		update issues i
		set tasks_done = b.done, tasks_total = b.total, tasks_version = b.version
		from batch b
		where i.key = b.key and ` + latestPrimaryVersion + ` = b.version and ` + TaskProgressDrift + `
		returning i.key, i.tasks_version
	)` + stampTaskProgress + `
	returning r.issue_key`

// taskProgressRemaining is whether any issue's count is still drift, read after the publish's
// write, which its own transaction sees.
const taskProgressRemaining = `select exists(select 1 from issues i where ` + TaskProgressDrift + `)`

// publishTaskProgress is a batch's publish, in a transaction of its own: it tries the owner lock of
// each counted issue without waiting (store.TryLockOwners, the advisory form of `for no key update
// skip locked`, which beside an earlier build in the fleet tries the owners' rows that way too), so
// an issue another writer holds is left drift for the next pass; then writes the counts and stamps
// of the issues it took in one statement (taskProgressPublish), which leaves out an issue whose
// version moved, or whose count another writer recorded, after the snapshot; then reads whether
// drift remains anywhere (taskProgressRemaining); and commits. After its begin it runs those four
// statements, and one more where TryLockOwners takes owner rows beside an earlier build. It
// answers the keys it wrote. The write is a try (store.TryWriteRows): a lock it would wait for,
// a row a writer holds without the owner lock or a table a migration holds, rolls the publish
// back, is logged with the issues, and leaves the batch drift for the next pass.
func (s *Service) publishTaskProgress(ctx context.Context, counted []taskProgressIssue) (written []string, remaining bool, err error) {
	err = s.runTaskProgressTransaction(ctx, "publish", len(counted), func(ctx context.Context, tx pgx.Tx) error {
		owners := make([]store.Owner, len(counted))
		for index, issue := range counted {
			owners[index] = store.IssueOwner(issue.key)
		}
		taken, err := store.TryLockOwners(ctx, tx, owners...)
		if err != nil {
			return fmt.Errorf("lock drifted issues: %w", err)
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
			for _, issue := range counted {
				if held[issue.key] {
					keys = append(keys, issue.key)
					versions = append(versions, issue.version)
					done = append(done, issue.progress.Done)
					total = append(total, issue.progress.Total)
				}
			}
			if err := store.TryWriteRows(ctx, tx, func(rows pgx.Rows) error {
				keysWritten, err := pgx.CollectRows(rows, pgx.RowTo[string])
				written = keysWritten
				return err
			}, taskProgressPublish, keys, versions, done, total); err != nil {
				if errors.Is(err, store.ErrRowsBusy) {
					s.log().Info(taskProgressPublishRefused, "site", "task-progress", "issues", keys, "error", err)
				}
				return fmt.Errorf("record drifted issues' task progress: %w", err)
			}
		}
		if err := tx.QueryRow(ctx, taskProgressRemaining).Scan(&remaining); err != nil {
			return fmt.Errorf("check remaining task count drift: %w", err)
		}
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

// taskProgressPublishRefused is the line a publish writes, at INFO with its site and issues, when
// its write was refused a lock (publishTaskProgress).
const taskProgressPublishRefused = "dispatch: issue task progress: the publish was refused a lock; the batch is left for the next pass"

// The bounds of each transaction a reconciliation batch opens, which keep it inside the five
// seconds a transaction of Dispatch may last, on the work the server does in it (it cannot end a
// commit whose flush the storage holds, which no timeout ends):
//   - taskProgressTransactionTimeout is its transaction_timeout, which ends the whole
//     transaction's work on the server;
//   - taskProgressClientMargin puts its client deadline, at which pgx closes the connection
//     (pgconn's DeadlineContextWatcherHandler) and the server rolls the transaction back once it
//     finds the client gone, that far past the transaction bound: the server's timer ends the work
//     first, so a client waiting for a statement reads the server's FATAL 25P04 and its refusal
//     line names that code, and the deadline is left for a commit whose flush no timeout ends;
//     4.25 s in all, inside the five seconds;
//   - taskProgressStatementTimeout is its statement_timeout (store.StatementTimeoutSetting);
//   - taskProgressLockTimeout is its lock_timeout, 1 ms, a try: it ends any wait for a lock the
//     owner lock's try does not prevent, a row another transaction holds without the issue's owner
//     lock or a table a migration holds, and the publish leaves its batch drift for the next pass;
//   - taskProgressIdleTimeout is its idle_in_transaction_session_timeout, which ends the session
//     when the client stops between two statements.
//
// taskProgressRollbackTimeout bounds the rollback of a transaction that failed, which runs on a
// context ctx's end does not end, so a pass ctx stopped mid-statement still hands its connection
// back to the pool.
const (
	taskProgressTransactionTimeout = 4 * time.Second
	taskProgressClientMargin       = 250 * time.Millisecond
	taskProgressStatementTimeout   = time.Second
	taskProgressLockTimeout        = time.Millisecond
	taskProgressIdleTimeout        = 500 * time.Millisecond
	taskProgressRollbackTimeout    = 500 * time.Millisecond
)

// taskProgressBounds are the bounds of a batch's transactions (runTaskProgressTransaction): the
// server's are taskProgressLimits, and a test sets others (taskProgressTest.bounds) to drive one
// bound past another. An idle of zero turns the idle-in-transaction bound off, as Postgres reads
// it.
type taskProgressBounds struct {
	transaction, statement, lock, idle time.Duration
}

var taskProgressLimits = taskProgressBounds{
	transaction: taskProgressTransactionTimeout,
	statement:   taskProgressStatementTimeout,
	lock:        taskProgressLockTimeout,
	idle:        taskProgressIdleTimeout,
}

// beginQuery is the begin of a batch's transaction with every bound armed in it, before any other
// statement: one query of the simple protocol, which pgx sends for a begin query that carries no
// argument (pgx.TxOptions.BeginQuery), so the bounds take one round trip and no statement of the
// transaction runs before they hold. transaction_timeout is set to 0 first: PostgreSQL leaves
// running the timer a session default armed at the begin when a positive value replaces it, and
// arms one anew only from 0.
func (b taskProgressBounds) beginQuery() string {
	millis := func(d time.Duration) string { return strconv.FormatInt(d.Milliseconds(), 10) }
	return strings.Join([]string{
		"begin isolation level read committed",
		"set local transaction_timeout = 0",
		"set local transaction_timeout = " + millis(b.transaction),
		store.StatementTimeoutSetting(b.statement),
		"set local lock_timeout = " + millis(b.lock),
		"set local idle_in_transaction_session_timeout = " + millis(b.idle),
	}, "; ")
}

// taskProgressTransaction is what a test is told of one transaction a batch opened, once it has
// ended (taskProgressTest.afterTransaction): its phase ("snapshot" or "publish"), the issues it
// read or wrote for (the snapshot's limit, the publish's counted issues), its backend (0 where it
// never began), the moments by this process's clock just before its begin and just after its end,
// and what it answered.
type taskProgressTransaction struct {
	phase        string
	page         int
	pid          uint32
	began, ended time.Time
	err          error
}

// runTaskProgressTransaction runs fn in a transaction of a batch, opened by the bounds' begin query
// (taskProgressBounds.beginQuery) under a client deadline taskProgressClientMargin past the
// transaction bound, and commits it when fn answers nil. The rollback of a transaction that did not
// commit runs on a context ctx's end does not end, within taskProgressRollbackTimeout.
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

// taskProgressTest is what a test sets on a service to drive its reconciliation's rounds and
// batches (Service.taskProgressTest); nil, as every server leaves it, runs them under
// taskProgressRoundBackoff and taskProgressLimits with no hook. firstRetry, when set, replaces
// taskProgressRoundRetryFirst as the wait before a round's first retry, and bounds, when set,
// replaces taskProgressLimits. inCount runs in a batch's count phase, once its snapshot has
// committed and before it counts, with no transaction and no owner lock of the batch open, and
// inPublish in its publish transaction, on that transaction's backend, between the owner locks
// and the write: a test parks the batch in either. afterTransaction is told of each transaction a
// batch opened once it has ended.
type taskProgressTest struct {
	firstRetry       time.Duration
	bounds           *taskProgressBounds
	inCount          func(ctx context.Context, keys []string)
	inPublish        func(ctx context.Context, pid uint32)
	afterTransaction func(taskProgressTransaction)
}

// roundBackoffInForce is the schedule of a round's retries: taskProgressRoundBackoff, from the
// test's first wait where it names one.
func (t *taskProgressTest) roundBackoffInForce() retry.Backoff {
	backoff := taskProgressRoundBackoff
	if t != nil && t.firstRetry != 0 {
		backoff.Base = t.firstRetry
	}
	return backoff
}

// boundsInForce is the bounds a batch's transactions run under: taskProgressLimits, unless the
// test names others.
func (t *taskProgressTest) boundsInForce() taskProgressBounds {
	if t == nil || t.bounds == nil {
		return taskProgressLimits
	}
	return *t.bounds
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

func keysOf[T any](items []T, key func(T) string) []string {
	keys := make([]string, len(items))
	for index, item := range items {
		keys[index] = key(item)
	}
	return keys
}
