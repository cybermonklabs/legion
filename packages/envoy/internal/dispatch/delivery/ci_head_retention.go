package delivery

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// ci_head_retention.go is the retention of Dispatch's copy of intake's CI evidence
// (ci_head_copy.go): the copy keeps the rows of every head the results read can read, at any age,
// and deletes the rows of each other head CIHeadRetainedFor after its newest revision. Which heads
// the results read can read is issue_heads over every issue (issueHeadsTerm), the relation every
// head the results read selects comes from (HeadsAttributedTo, read by api's ciHeadsOf in each
// repository scope and at each named commit), so the retention keeps no second, narrower list.
// It protects a head ciHeadsOf cannot select now because it cannot order the merges of its scope:
// an open pull request that later appears there, or a time of merge a later read learns, makes it
// a head a read at its commit selects again.

// CIHeadRetainedFor is how long the copy keeps the rows of a head the results read cannot read
// after its newest revision: intake's own record expires that long after its last write, and
// intake's read answers an older head again, so a deleted head that a read later reads is
// enrolled and asked for again.
const CIHeadRetainedFor = 7 * 24 * time.Hour

// ciReadableSubjects is the `subjects` term of the retention's statements: every issue that holds
// an attributed pull request row or an external link, whose issue_heads are every head the results
// read of any issue can read. Its keys are read through pull_request_heads_issue_head and
// issue_external_links' primary key, and the links that name no pull request are left out by
// linked_pulls itself (linkedPullRequestTerms).
const ciReadableSubjects = `subjects as (
		select issue_key as key from pull_request_heads where issue_key is not null
		union
		select issue_key from issue_external_links
	)`

// ciReadableTerms are the WITH list of the retention's statements: issue_heads over every issue
// (ciReadableSubjects, issueHeadsTerms), over the stored rows, which the retention reads as a
// writer's read does, the table itself.
func ciReadableTerms(renames refs.Renames) string {
	return `with recursive ` + ciReadableSubjects + `, ` + issueHeadsTerms(renames)
}

// ciHeadsReadableQuery lists each head of issue_heads over every issue once, keyed as the copy
// keys a head: the row's repository lower-cased, and its commit, so two repositories at one commit
// are two heads. NewAttributor builds it once from its rename pairs.
func ciHeadsReadableQuery(renames refs.Renames) string {
	return ciReadableTerms(renames) + `
	select distinct lower(repo), head_sha from issue_heads order by 1, 2`
}

// ciHeadsUnreadableDeletion deletes each head of the copy that holds a revision whose time is
// before $1, the rows the partial index ci_heads_revision_at holds, and that no row of issue_heads
// over every issue heads, compared as the copy keys a head: the row's repository lower-cased
// against ci_heads.repo, and the commit as stored. Each candidate probes issue_heads by its
// repository and commit, which pull_request_heads_repo_head serves in both arms, so the
// statement's work is the subjects and their linked pull requests once, and one probe a candidate.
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
			select 1 from issue_heads p where lower(p.repo) = c.repo and p.head_sha = c.head_sha
		)`
}

// CIHeadsTheResultsReadCanRead is every head the copy's retention keeps at any age, each once, in
// the order of its repository and its commit: each open or merged pull request head of any issue,
// attributed to it or linked from it in a repository it does not resolve to, keyed as the copy
// keys a head (CIHeadOf). It reads the stored rows.
func (a *Attributor) CIHeadsTheResultsReadCanRead(ctx context.Context, q store.Queryer) ([]CIHead, error) {
	rows, err := q.Query(ctx, a.ciReadableQuery)
	if err != nil {
		return nil, fmt.Errorf("list the CI heads the results read can read: %w", err)
	}
	heads, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (CIHead, error) {
		var head CIHead
		err := row.Scan(&head.Repo, &head.HeadSHA)
		return head, err
	})
	if err != nil {
		return nil, fmt.Errorf("list the CI heads the results read can read: %w", err)
	}
	return heads, nil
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
