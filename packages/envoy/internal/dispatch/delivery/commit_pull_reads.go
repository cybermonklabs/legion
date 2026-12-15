package delivery

import (
	"context"
	"fmt"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// commit_pull_reads.go holds how long an answer about the pull requests of a commit stands
// before a results read owes GitHub another read of them. It is branch.go's twin: that file holds
// how long an answer about a commit's place on a branch is believed, this one how long a read of
// the pull requests of a commit is. The delivery reconcile's owed read (readOwedCommitPulls) and
// the result write's read-through (ReadThroughCommitPulls) each record an answered read in
// commit_pull_reads (recordCommitPullRead), and the results read reads it before it owes the
// commit again (ReadStoredCommitPulls, api/results_comparison.go's owePulls).

// CommitPullReadStaleAfter is how long one answered read of a commit's pull requests stands
// before a results read owes another. Each read costs one GET
// /repos/{owner}/{repo}/commits/{sha}/pulls, and one to five more, pages of 100 commits
// (maxCommitPages), per pull request GitHub names whose head is in the pull request's own
// repository and whose links, cited GitHub issue, branch and body `Dispatch:` trailer name no
// issue Dispatch holds, whatever its title or body mentions, since that one's commit messages are
// paged too (attributeHead). The Verification tab refetches an issue's results on
// every result.recorded, so without a bound every refetch would owe those calls again for every
// result at a commit heading no pull request Dispatch knows — for ever, since nothing about such
// a commit is stored. Five minutes is the span every other answer about a commit is believed for
// (BranchCommitStaleAfter) and the longest the reconcile waits between two passes
// (ReconcileInterval), so a pull request opened at a recorded commit is read as that result's
// basis within it.
const CommitPullReadStaleAfter = 5 * time.Minute

// CommitPullSettledFor is how long the answer "GitHub names a pull request for this commit whose
// head is another commit" stands before a results read owes another read of the commit. That
// answer is worth more than a plain read's and less than for ever, and the hour is the trade
// between its two costs: a commit whose pull request GitHub puts elsewhere costs one read an hour
// rather than one every CommitPullReadStaleAfter, and a pull request opened later with its head
// at that commit is seen within an hour rather than never. The second cost is the one an
// unbounded settling got wrong — a commit a push left behind is a commit a later pull request can
// open at — and an hour of `other_commit` on such a result is one refetch's wait away from
// `at_basis`, where never is a restart away.
const CommitPullSettledFor = time.Hour

// ReadStoredCommitPulls is how the last read of the pull requests of sha in repoFull that GitHub
// answered stands at now (commit_pull_reads, which recordCommitPullRead writes): fresh while its
// not_before, CommitPullReadStaleAfter or CommitPullSettledFor past the read, is after now; stale
// once it has passed; and missing where no answered read of the commit is stored. The repository
// is compared in lower case, as the row keeps it.
func ReadStoredCommitPulls(ctx context.Context, q store.Queryer, repoFull, sha string, now time.Time) (Freshness, error) {
	var answered, stands bool
	if err := q.QueryRow(ctx, `
		select coalesce(bool_or(answered), false), coalesce(bool_or(answered and not_before > $3), false)
		from commit_pull_reads where repo = lower($1) and sha = $2
	`, repoFull, sha, now).Scan(&answered, &stands); err != nil {
		return AnswerMissing, fmt.Errorf("read whether the pull requests of %s@%s were read: %w", repoFull, sha, err)
	}
	switch {
	case stands:
		return AnswerFresh, nil
	case answered:
		return AnswerStale, nil
	default:
		return AnswerMissing, nil
	}
}
