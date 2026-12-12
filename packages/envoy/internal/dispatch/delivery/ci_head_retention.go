package delivery

import (
	"context"
	"fmt"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

// CIHeadRetainedFor is how long the copy keeps the rows of a head the results read cannot read
// after its newest revision: intake's own record expires that long after its last write, and
// intake's read answers an older head again, so a deleted head that a read later reads is
// enrolled and asked for again.
const CIHeadRetainedFor = 7 * 24 * time.Hour

// ciReadableSubjects is the `subjects` term of retention: every issue that holds
// an attributed pull request row or an external link, whose issue_heads are every head the results
// read of any issue can read. Its keys are read through pull_request_heads_issue_head and
// issue_external_links' primary key, and the links that name no pull request are left out by
// linked_pulls itself (linkedPullRequestTerms).
const ciReadableSubjects = `subjects as (
		select issue_key as key from pull_request_heads where issue_key is not null
		union
		select issue_key from issue_external_links
	)`

// ciReadableTerms are the WITH list of retention: issue_heads over every issue
// (ciReadableSubjects, issueHeadsTerms), over the stored rows, which the retention reads as a
// writer's read does, the table itself. issue_heads is the relation every head the results read
// selects comes from (HeadsAttributedTo, which api's ciHeadsOf reads in each repository scope and
// at each named commit), so the retention keeps no second, narrower list. It also keeps a head
// ciHeadsOf cannot select now because it cannot order its scope's merges: an open pull request
// that later appears there, or a time of merge a later read learns, makes it a head a read at its
// commit selects again.
func ciReadableTerms(renames refs.Renames) string {
	return `with recursive ` + ciReadableSubjects + `, ` + issueHeadsTerms(renames)
}

// ciHeadsUnreadableDeletion deletes each head of the copy that holds a revision whose time is
// before $1, the rows the partial index ci_heads_revision_at holds, and that no row of issue_heads
// over every issue holds, compared as the copy keys a head: the canonical repository lower-cased
// against ci_heads.repo, and the commit as stored. The deployment's rename pairs are the same
// ones the results read uses (refs.CanonicalRepoSQL).
// A head's checks and statuses go with its row (on delete cascade), in the same statement. A head
// that holds no revision, one a results read enrolled for the backfill, is no candidate. A
// consumer that holds a candidate's row (ApplyCIHeadRevision) holds the delete of it until it
// commits, and the delete then reads the row's new revision time, so a head a revision just
// reached stays.
// NewAttributor builds it once from its rename pairs.
func ciHeadsUnreadableDeletion(renames refs.Renames) string {
	return ciReadableTerms(renames) + `
	delete from ci_heads c
	where c.revision is not null and c.revision_at < $1
		and not exists (
			select 1 from issue_heads p where lower(` + refs.CanonicalRepoSQL(renames, "p.repo") + `) = c.repo and p.head_sha = c.head_sha
		)`
}

// DeleteCIHeadsTheResultsReadCannotRead deletes, in one statement and so in one transaction, the
// rows of each head of the copy in all three of its tables whose newest revision is more than
// CIHeadRetainedFor before now and that the results read cannot read
// (ciHeadsUnreadableDeletion), and answers how many heads it deleted.
func (a *Attributor) DeleteCIHeadsTheResultsReadCannotRead(ctx context.Context, q dbWriter, now time.Time) (int64, error) {
	tag, err := q.Exec(ctx, a.ciRetainQuery, now.Add(-CIHeadRetainedFor))
	if err != nil {
		return 0, fmt.Errorf("delete the CI heads the results read cannot read: %w", err)
	}
	return tag.RowsAffected(), nil
}

// CIParityMismatchRetainedFor is how long a row of ci_parity_mismatches stays after the last
// writer-authorized read that found its difference (last_seen): the 7-day parity run's record,
// with a week's margin for the report read from it, so the table holds about 14 days of
// differences. A difference a read finds again keeps its row, since the read's upsert moves
// last_seen (recordCIParityStatement).
const CIParityMismatchRetainedFor = 14 * 24 * time.Hour

// ciParityMismatchesUnseenDeletion deletes each row of ci_parity_mismatches last seen before $1.
// No index holds last_seen, so the statement reads the table, the differences of
// CIParityMismatchRetainedFor, once a pass.
const ciParityMismatchesUnseenDeletion = `delete from ci_parity_mismatches where last_seen < $1`

// DeleteCIParityMismatchesUnseen deletes, in one statement, each row of ci_parity_mismatches
// whose last_seen is more than CIParityMismatchRetainedFor before now, and answers how many rows
// it deleted.
func DeleteCIParityMismatchesUnseen(ctx context.Context, q dbWriter, now time.Time) (int64, error) {
	tag, err := q.Exec(ctx, ciParityMismatchesUnseenDeletion, now.Add(-CIParityMismatchRetainedFor))
	if err != nil {
		return 0, fmt.Errorf("delete the CI parity mismatches past their retention: %w", err)
	}
	return tag.RowsAffected(), nil
}
