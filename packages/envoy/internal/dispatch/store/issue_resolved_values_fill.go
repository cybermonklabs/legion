package store

import (
	"context"
	"errors"
	"time"
)

// ErrIssueResolvedValuesProgressGone means the progress row or table of the fill of
// issue_resolved's copies (20261210120003) is gone. The boot loop stops on this sentinel instead of
// retrying a record that cannot return by itself.
var ErrIssueResolvedValuesProgressGone = errors.New("the issue_resolved values fill has no progress row to read")

// IssueResolvedCopyRefusal is the message of the 40001 a copy writer of issue_resolved raises
// where a row after its transaction's first is held by another transaction
// (issue_resolved_copy_lock, migration 20261210120000). An API issue write answers it 503
// WRITE_CONFLICT with Retry-After: 1 and applies nothing (api's priorityMembersWriteConflict), and
// the fill of issue_last_event runs its refused batch again (FillIssueLastEventIDs).
const IssueResolvedCopyRefusal = "priority_members_recompute: a target issue's row is held by a write in flight"

// IssueResolvedValuesBatch is the number of issues one transaction of FillIssueResolvedValues
// writes the copies of. Each batch holds priority_members_lock exclusive, which the commit of every
// write that fires a trigger of priority_members or issue_resolved takes too, so the size bounds
// how long such a write waits behind the fill: one batch, which may stop a write for at most one
// second. At 221,230 issues a batch of 500 held the lock for 52 ms at the median and 103 ms at
// p99, and a batch of 200 for 22 ms at the median and 40 ms at p99. The last batch's hold is not a
// batch of keys but its two scans of issue_resolved beside issue_last_event:
// issue_resolved_values_fill's read of the owed keys and issueResolvedValuesOwed's count.
const IssueResolvedValuesBatch = 200

// issueResolvedValuesBatchSize and issueResolvedValuesProgressEvery are FillIssueResolvedValues'
// batch size and progress period, variables for the reason priorityMembersBatchSize is one.
var (
	issueResolvedValuesBatchSize     = IssueResolvedValuesBatch
	issueResolvedValuesProgressEvery = 30 * time.Second
)

const (
	issueResolvedValuesFillBeganLine    = "dispatch: the issue_resolved values fill began"
	issueResolvedValuesFillWaitingLine  = "dispatch: the issue_resolved values fill is waiting for transactions older than the migration"
	issueResolvedValuesFillFillingLine  = "dispatch: the issue_resolved values fill is filling"
	issueResolvedValuesFillFinishedLine = "dispatch: the issue_resolved values fill finished"
	issueResolvedValuesFillNothingLine  = "dispatch: the issue_resolved values fill has nothing to do: every row of issue_resolved holds its copies"
)

// issueResolvedValuesOwed counts what the fill of issue_resolved's copies still owes: each row
// whose copies issue_resolved_values_owed (20261210120000) finds owed - a null copy of the issue's
// own fields, or a null last_event_id where issue_last_event holds a row - and one more while the
// fill of issue_resolved (20261205103102) has not recorded itself done, since a row that fill
// inserts after this one is done would hold no copy. It takes no lock.
const issueResolvedValuesOwed = `
	select (select count(*)
	        from issue_resolved r
	        left join issue_last_event l on l.key = r.issue_key
	        where issue_resolved_values_owed(r, l))
	     + coalesce((select case when done then 0 else 1 end from issue_resolved_fill), 0)`

// IssueResolvedValuesFill is the boot fill of the copies migration 20261210120000 adds to
// issue_resolved (rank, created_at, project_key, status and last_event_id): it writes the copies of
// the rows stored before 20261210120001's and 20261210120002's triggers kept them, recording its
// progress in the row 20261210120003 creates. Each batch takes the priority_members key exclusive
// (CursorFill), the progress row, its issues' keys with no lock, and through
// issue_resolved_values_fill the rows of issue_resolved whose copies differ from their sources,
// `for no key update` in key order with no `skip locked`, since under the exclusive key no writer of
// issue_resolved holds one; it locks no row of issues or of issue_last_event. Its last batch writes
// every row whose copies are still owed and records the fill done only where nothing is owed
// (issueResolvedValuesOwed). A fill stopped after any batch resumes from its cursor, and every batch
// writes the sources' present values, so a fill run again gives the same copies.
var IssueResolvedValuesFill = CursorFill{
	name: "issue_resolved values", table: "issue_resolved_values_fill", article: "an",
	gone:          ErrIssueResolvedValuesProgressGone,
	recompute:     `select public.issue_resolved_values_fill($1::text[])`,
	last:          `select public.issue_resolved_values_fill(null)`,
	owed:          issueResolvedValuesOwed,
	beganLine:     issueResolvedValuesFillBeganLine,
	waitingLine:   issueResolvedValuesFillWaitingLine,
	fillingLine:   issueResolvedValuesFillFillingLine,
	finishedLine:  issueResolvedValuesFillFinishedLine,
	nothingLine:   issueResolvedValuesFillNothingLine,
	batchSize:     &issueResolvedValuesBatchSize,
	progressEvery: &issueResolvedValuesProgressEvery,
}

// IssueResolvedValuesFillDone answers whether the fill of issue_resolved's copies has recorded
// itself done. It reads the table's one row and takes no lock. The lists of GET /api/v2/issues do
// not read it: they test the row in the statement that reads the page (api's
// issueResolvedValuesFilled).
func (s *Store) IssueResolvedValuesFillDone(ctx context.Context) (bool, error) {
	return IssueResolvedValuesFill.Done(ctx, s)
}

// FillIssueResolvedValues writes issue_resolved's copies of every row stored before their
// triggers in committed keyset batches, resumes from its cursor after a stop, and answers how many
// issues this call processed (CursorFill.Run says how it waits and batches).
func (s *Store) FillIssueResolvedValues(ctx context.Context) (int64, error) {
	return IssueResolvedValuesFill.Run(ctx, s)
}
