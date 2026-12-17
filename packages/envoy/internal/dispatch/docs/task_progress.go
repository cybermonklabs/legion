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
	"github.com/sjawhar/envoy/internal/dispatch/processes"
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

// TaskProgressOwedChannel is the Postgres channel that the deferred triggers on artifact_versions
// and issues (their function task_progress_owe, migrations 20261217042206 to 20261217042208)
// notify at the commit of a transaction that owed an issue its count in task_progress_owed, which
// wakes the task progress loop of every process (RunTaskProgressReconciliation).
const TaskProgressOwedChannel = "dispatch_task_progress_owed"

// RecordTaskProgress stores on the issue owning artifactID, when that artifact is the issue's
// primary document, the task items tree holds (pmdoc.CountTasks) - tasks_total every task item,
// tasks_done every checked one - and tasks_version, the number of the document's latest version,
// which the caller has written already, and stamps that version and TaskProgressRule beside them
// (recordTaskProgressStatement); so the issue read and list answer progress without parsing a
// document, and the version's trigger, which runs at the commit, finds the count current and owes
// the issue nothing (migration 20261217042206). It runs in the transaction that writes the
// version, so the version, the counts and the stamp commit together or not at all; a project
// document or a non-primary artifact owns no issue row and records nothing. The caller holds the
// issue's owner lock already (lockArtifactOwner, requireOpenOwner), and every writer of the row
// takes that lock before the row, so this write waits on nothing.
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

// latestPrimaryVersion is the number of the latest version of the primary document of the issue
// whose key is i.key, in a query where i is in scope: that document's greatest
// artifact_versions.number, or 0 for an issue whose document has no version row, which a count
// taken from no version matches. It reads each of two tables through one index probe, so it costs
// the same for a document of one version as for one of thousands: the primary document's id through
// the unique partial index artifacts_one_primary, which also holds the scalar subquery to one row,
// and its newest version through the unique (artifact_id, number) index, read from the top and
// stopped at its first row. A max() over a join of the two tables would read every version of the
// document, since Postgres reads a min or max through an index only of one table. The drift
// predicate, the reconciliation's snapshot and its publish all read it, so they never disagree on
// which version a count names; the owing trigger function (migration 20261217042206) spells the
// same read.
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

// taskProgressBatch is the most owed issues one reconciliation batch counts: what its snapshot
// reads and its publish writes, each in a transaction of its own.
const taskProgressBatch = 50

// The due times of the loop (RunTaskProgressReconciliation) after a pass that left an owed issue
// it could not lock or record: taskProgressRetryFirst after the first such pass, each later one
// twice as long after the one before, never more than taskProgressRetryCeiling
// (taskProgressRetryBackoff), until a pass leaves none. A writer that holds an issue and then
// writes nothing announces nothing, so these due times are what counts the issue once it lets go;
// the ceiling holds an issue held for long to one pass a minute.
const (
	taskProgressRetryFirst   = time.Second
	taskProgressRetryCeiling = time.Minute
)

var taskProgressRetryBackoff = retry.Backoff{Base: taskProgressRetryFirst, Cap: taskProgressRetryCeiling}

// RunTaskProgressReconciliation counts, for as long as ctx lives, the primary document of each
// issue task_progress_owed holds whose stored task count is not this build's count of its latest
// version (TaskProgressDrift), in batches (ReconcileTaskProgress). It is a woken loop
// (duty.RunWoken) with no lease: one pass at start, which counts what is owed however it came to
// be owed - the drift the migration that made the table owed (20261217042209), a notification no
// process heard - then a pass on each wake, and one at each due time a pass asks for. Its wakes
// come from the store's listener hub (store.Pool.Wake), which also signals each of them after each
// LISTEN, so what was owed while the hub had no connection is counted then: TaskProgressOwedChannel,
// which the deferred triggers notify when the commit of a version or of an issue left the issue's
// count behind its latest version (migration 20261217042206), and processes.MembershipChannel. With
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
// minute (taskProgressRetryBackoff), until a pass leaves none. Each issue's latest version markdown
// is read for its task items alone (pmdoc.CountTasksMarkdown), so a spec the Proof schema refuses
// elsewhere - a table row wider than its header - is still counted; an issue whose spec the reader
// cannot read at all is logged and counted as holding none, so one broken document does not hold
// the rest back. No wait of the loop holds a transaction or an owner lock, and every wait ends with
// ctx, which is when the loop returns. Its timer and the waits of each pass run on the service's
// clock (Deps.Clock).
func (s *Service) RunTaskProgressReconciliation(ctx context.Context) {
	s.runTaskProgressReconciliation(ctx, s.store.Pool.Wake(TaskProgressOwedChannel), s.store.Pool.Wake(processes.MembershipChannel))
}

// runTaskProgressReconciliation is the loop on owed, the wake of TaskProgressOwedChannel, and
// membership, that of processes.MembershipChannel: the boot round first, which owes the stamps of
// other rules at the boot and on the pass after a membership signal. worked records a signal of
// either channel until a round begins, so a pass runs a round only at boot, for such a signal, or
// at the due time the last round asked for. A signal that reached the merged wake while a round
// already ran after it earns a pass with worked clear, which runs none: that round's snapshot read
// whatever the signal reported. Under the test hooks (taskProgressWorker) the loop records each
// round it ends with what started it, and a pause a test asks of it wakes it to rest under the
// pause between two rounds; without them each of those seams does nothing. A pass that rested under
// a pause runs no round and keeps its due time, unless it took a signal of either channel with the
// pause, for a pause and a notification that arrive together are one signal of the merged wake:
// that work runs at once when the pause ends. changed also stays set after a failed owe step, for
// the round its retry runs at its due time, which a pause does not bring forward.
func (s *Service) runTaskProgressReconciliation(ctx context.Context, owed, membership <-chan struct{}) {
	ctx = store.WithTransactionTracking(ctx)
	worker := s.hooks.taskProgressWorker()
	var changed, worked atomic.Bool
	backoff := s.taskProgressTest.retryBackoffInForce()
	cause := TaskProgressBoot
	var (
		due  time.Time
		wait time.Duration
	)
	duty.RunWoken(ctx, duty.WokenLoop{
		Wake:    duty.MergeWakes(ctx, flagOnWake(ctx, owed, &worked), flagOnWake(ctx, flagOnWake(ctx, membership, &changed), &worked), worker.askedPause()),
		Clock:   s.clock,
		Waiting: s.taskProgressTest.waitingHook(),
		Pass: func(ctx context.Context) time.Time {
			if cause != TaskProgressBoot {
				if worker.holdIfPaused(ctx) {
					if worked.Load() {
						return s.clock.Now()
					}
					return due
				}
				if !worked.Load() && (due.IsZero() || s.clock.Now().Before(due)) {
					return due
				}
			}
			worked.Store(false)
			driftLeft := false
			if (cause == TaskProgressBoot || changed.Swap(false)) && !s.oweOtherRules(ctx) {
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
				wait, due = 0, time.Time{}
				return due
			}
			wait = backoff.Next(wait)
			due = s.clock.Now().Add(wait)
			return due
		},
	})
}

// flagOnWake is a wake signalled on each signal of wake, which sets flag first, so the pass the
// signal earns knows it came, whatever other wake it shares that pass with (duty.MergeWakes). It
// keeps a wake's shape: a buffer of one and a send that never blocks. A nil wake answers nil. Its
// goroutine ends with ctx.
func flagOnWake(ctx context.Context, wake <-chan struct{}, flag *atomic.Bool) <-chan struct{} {
	if wake == nil {
		return nil
	}
	flagged := make(chan struct{}, 1)
	go func() {
		for {
			select {
			case <-ctx.Done():
				return
			case <-wake:
				flag.Store(true)
				select {
				case flagged <- struct{}{}:
				default:
				}
			}
		}
	}()
	return flagged
}

// taskProgressOweBatch is the most stamps one transaction of the step that owes the stamps of
// another rule reads (oweOtherRules).
const taskProgressOweBatch = 1000

// The statement of one page of the step that owes the stamps of another rule: the stamps whose rule
// is in one range of rules beside TaskProgressRule, below it (taskProgressOweBelow) or above it
// (taskProgressOweAbove), after the stamp ($1, $2) in (rule, issue_key) order, at most $3 of them,
// which the index of the stamps by rule and key (migration 20261217042205) reads in that order and
// stops at. Of those candidates it owes each whose issue exists and that no row of task_progress_owed
// owes already; a stamp has no foreign key, so its issue may be gone. It answers how many stamps it
// read, the rule and key of the last, or the empty texts, and how many issues it owed. The page is
// cut before the tests of the issue and of the owed rows, so a page reads at most $3 stamps however
// many of their issues are owed already or gone. The rule is written into the statement rather than
// bound, so the planner weighs the range by the stamps' statistics in every plan, the generic one
// included.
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

// oweOtherRules owes every issue a stamp of another rule vouches for: it walks the stamps below
// TaskProgressRule and then those above it a page at a time (taskProgressOweBelow,
// taskProgressOweAbove), each page in a bounded transaction of its own (runTaskProgressTransaction)
// from the last stamp the page before it read, until a page reads fewer stamps than it may; logs how
// many issues it owed where it owed any; and reports whether every page ran. A failure is logged,
// the pages before it stay committed, and the caller runs the step again on its next pass.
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

// taskProgressPassRetries is how many failed or short batches one reconciliation pass retries
// before it gives up, the attempt'th retry waiting taskProgressPassBackoff's Ceiling(attempt):
// taskProgressPassRetryFirst before the first, doubling up to taskProgressPassRetryCeiling. A
// retry follows a batch that failed or a pass that reached the end of the owed issues with an owed
// issue left, and the five wait 3.4 s in all before the pass leaves what is left to the loop's due
// time (taskProgressRetryBackoff). Five retries halve a batch of taskProgressBatch down to one
// issue (ReconcileTaskProgress).
const (
	taskProgressPassRetries      = 5
	taskProgressPassRetryFirst   = 200 * time.Millisecond
	taskProgressPassRetryCeiling = time.Second
)

// taskProgressPassBackoff is how long a reconciliation pass waits before its attempt'th retry of a
// failed or short batch, read by attempt (Ceiling(attempt)).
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
	ctx = store.WithTransactionTracking(ctx)
	counted, retries := 0, 0
	var after int64
	page := taskProgressBatch
	// remaining is what the latest publish found: an issue owed anywhere in task_progress_owed.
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
			// A snapshot that found nothing from the first owed issue found none owed; one that
			// found nothing after a later cursor leaves what the last publish read standing.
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

// taskProgressBatchResult is what one batch did. full is whether its snapshot read a whole page of
// rows, so the pass reads on after last; remaining is whether its publish found an issue still owed
// anywhere, behind the cursor included.
type taskProgressBatchResult struct {
	keys      []string
	last      int64
	full      bool
	written   int
	remaining bool
}

// reconcileTaskProgressBatch counts one batch of the issues that at most page owed rows after the
// row id after owe, in three phases, none of which waits, parses or backs off while a transaction
// is open:
//   - the snapshot (snapshotTaskProgress), one short transaction that reads the page of owed rows
//     and the issues they owe, each with the rows of the page that owe it and its primary document's
//     latest version number and markdown, and takes no owner lock;
//   - the count (countTaskProgress), with no transaction and no owner lock open;
//   - the publish (publishTaskProgress), one short transaction that tries each issue's owner lock,
//     writes the counts and stamps of the issues it took that are still drift at the version the
//     snapshot read, deletes the rows the snapshot read of each issue it took that it wrote or found
//     no longer drift or gone, and leaves every other row owed, for the next pass or for the writer
//     that moved it.
//
// Each transaction is bounded (taskProgressBounds), and a failure of either writes nothing.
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

// taskProgressIssue is one issue of a snapshot, and the count taken of it: its key, the ids of the
// rows of the snapshot's page that owe it, the latest version of its primary document, that
// version's markdown (empty where it holds none or the issue is gone), and the count the count
// phase takes of that markdown.
type taskProgressIssue struct {
	key      string
	owedRows []int64
	version  int
	markdown string
	progress pmdoc.TaskProgress
}

// taskProgressSnapshot reads the page of at most $2 rows of task_progress_owed after the row id $1,
// in id order through the table's primary key, which it reads no further than the page, and answers
// each issue those rows owe once, in the order of its first row of the page: its key, the ids of the
// page's rows that owe it, the latest version of its primary document, the markdown of its newest
// version that holds markdown or the empty text, and, on each row alike, the id of the page's last
// row and how many rows the page holds. A row of an issue that lies past the page is read by a later
// page. It reads the documents by the owed key and reads no row of issues, so an owed issue that is
// gone is read too, with no version and no markdown, and the publish deletes its rows. It reads no
// drift: the publish tests it under the owner locks, and an owed issue a writer has counted since it
// was owed costs one markdown read before the publish deletes its rows. The owed issues are named
// i, as the issues are where latestPrimaryVersion reads.
const taskProgressSnapshot = `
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
	         select v.markdown from artifacts a join artifact_versions v on v.artifact_id = a.id
	         where a.issue_key = i.key and a.is_primary and v.markdown is not null
	         order by v.number desc limit 1
	       ), ''),
	       (select max(id) from page), (select count(*) from page)
	from i
	order by i.first`

// snapshotTaskProgress is a batch's snapshot: taskProgressSnapshot in a transaction of its own,
// whose rows are read whole and closed before it commits. It answers the issues, the id of the last
// row of the page, and how many rows the page held: none where it read no issue.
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
// primary document's latest version is still that version and whose count is still drift, stamps
// each of them (stampTaskProgress), and deletes each owed row of $5, the rows the snapshot read of
// the issues of $1, whose issue it wrote, or whose issue's count is no longer drift or whose issue
// is gone, in one statement that answers the keys it stamped. A row that committed after the
// snapshot is not of $5, and stays for the next pass. Every part of the statement reads one
// snapshot, so an issue it did not write is no longer drift only where another writer counted it
// before that snapshot; one whose version moved after the batch's snapshot, with no count, stays
// drift and keeps its rows. It runs under the caller's owner locks of every issue of $1, so no
// writer that takes them moves an issue between the parts. It runs no separate locking select: its
// update takes the rows' locks, and an update of a row another transaction holds without that lock
// waits for the row at most the transaction's lock_timeout.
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

// taskProgressRemaining is whether any issue is still owed, read after the publish's write, which
// its own transaction sees.
const taskProgressRemaining = `select exists(select 1 from task_progress_owed)`

// publishTaskProgress is a batch's publish, in a transaction of its own: it tries the owner lock of
// each counted issue without waiting (store.TryLockOwners, the advisory form of `for no key update
// skip locked`, which beside an earlier build in the fleet tries the owners' rows that way too), so
// an issue another writer holds stays owed for the next pass; then writes the counts and stamps of
// the issues it took and deletes the owed rows the snapshot read of them in one statement
// (taskProgressPublish), which leaves out an issue whose version moved, or whose count another
// writer recorded, after the snapshot, and keeps the rows of one still drift; then reads whether
// any issue is still owed (taskProgressRemaining); and commits. After its begin it runs those four
// statements, and one more where TryLockOwners takes owner rows beside an earlier build. It answers
// the keys it wrote.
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

// The bounds of each transaction a reconciliation batch or step opens, which keep it inside the
// five seconds a transaction of Dispatch may last, on the work the server does in it (it cannot
// end a commit whose flush the storage holds, which no timeout ends):
//   - taskProgressTransactionTimeout is its transaction_timeout, which ends the whole
//     transaction's work on the server, and its client deadline, at which pgx closes the
//     connection (pgconn's DeadlineContextWatcherHandler) and the server rolls the transaction
//     back once it finds the client gone, at the latest when one of these bounds ends it;
//   - taskProgressStatementTimeout is its statement_timeout (store.StatementTimeoutSetting);
//   - taskProgressLockTimeout is its lock_timeout, which ends any wait for a lock the owner lock's
//     try does not prevent: a row another transaction holds without the issue's owner lock, or a
//     table a migration holds;
//   - taskProgressIdleTimeout is its idle_in_transaction_session_timeout, which ends the session
//     when the client stops between two statements.
//
// taskProgressRollbackTimeout bounds the rollback of a transaction that failed, which runs on a
// context ctx's end does not end, so a pass ctx stopped mid-statement still hands its connection
// back to the pool.
const (
	taskProgressTransactionTimeout = 4 * time.Second
	taskProgressStatementTimeout   = time.Second
	taskProgressLockTimeout        = 200 * time.Millisecond
	taskProgressIdleTimeout        = 500 * time.Millisecond
	taskProgressRollbackTimeout    = 500 * time.Millisecond
)

// taskProgressBounds are the bounds of the reconciliation's transactions
// (runTaskProgressTransaction): the server's are taskProgressLimits, and a test sets others
// (taskProgressTest.bounds) to drive one bound past another. An idle of zero turns the
// idle-in-transaction bound off, as Postgres reads it.
type taskProgressBounds struct {
	transaction, statement, lock, idle time.Duration
}

var taskProgressLimits = taskProgressBounds{
	transaction: taskProgressTransactionTimeout,
	statement:   taskProgressStatementTimeout,
	lock:        taskProgressLockTimeout,
	idle:        taskProgressIdleTimeout,
}

// beginQuery is the begin of a reconciliation transaction with every bound armed in it, before any
// other statement: one query of the simple protocol, which pgx sends for a begin query that carries
// no argument (pgx.TxOptions.BeginQuery), so the bounds take one round trip and no statement of the
// transaction runs before they hold.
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

// taskProgressTransaction is what a test is told of one transaction the reconciliation opened,
// once it has ended (taskProgressTest.afterTransaction): its phase ("snapshot", "publish", or
// "owe" for the step that owes the stamps of other rules), the issues it read or wrote for (the
// snapshot's limit, the publish's counted issues, the step's batch), its backend (0 where it never
// began), the moments by this process's clock just before its begin and just after its end, and
// what it answered.
type taskProgressTransaction struct {
	phase        string
	page         int
	pid          uint32
	began, ended time.Time
	err          error
}

// runTaskProgressTransaction runs fn in a transaction of the reconciliation, opened by the bounds'
// begin query (taskProgressBounds.beginQuery) under a client deadline of the transaction bound, and
// commits it when fn answers nil. The rollback of a transaction that did not commit runs on a
// context ctx's end does not end, within taskProgressRollbackTimeout.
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

// taskProgressTest is what a test sets on a service to drive its reconciliation's loop and
// batches (Service.taskProgressTest); nil, as every server leaves it, runs them under
// taskProgressRetryBackoff, taskProgressLimits and taskProgressOweBatch with no hook. firstRetry,
// when set, replaces taskProgressRetryFirst as the loop's first retry wait, bounds, when set,
// replaces taskProgressLimits, and oweBatch, when set, replaces taskProgressOweBatch. inCount runs
// in a batch's count phase, once its snapshot has committed and before it counts, with no
// transaction and no owner lock of the batch open; inPublish in its publish transaction, on that
// transaction's backend, between the owner locks and the write; and publishWritten in the same
// transaction after its write and its read of what is left, before its commit: a test parks the
// batch in any of them. afterTransaction is told of each transaction the reconciliation opened once
// it has ended. waiting is told each time the loop is about to wait (duty.WokenLoop.Waiting), and
// rulesOwed each time the loop has owed the stamps of other rules (oweOtherRules).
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

func (t *taskProgressTest) retryBackoffInForce() retry.Backoff {
	backoff := taskProgressRetryBackoff
	if t != nil && t.firstRetry != 0 {
		backoff.Base = t.firstRetry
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
