package delivery

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/metrics"
)

// FactKind is one kind of stored fact a results answer rests on.
type FactKind int

const (
	// FactDefaultBranch is a repository's default branch (repository_default_branches).
	FactDefaultBranch FactKind = iota + 1
	// FactCommitPulls is a read of GitHub's pull requests of one commit (commit_pull_coverage).
	FactCommitPulls
	// FactPullRequest is the merge state of one pull request (pull_request_heads).
	FactPullRequest
	// FactOnBranch is whether a branch's history holds a commit (branch_commit_reads).
	FactOnBranch
	// FactHolds is whether a commit's history holds a merge commit (commit_holds).
	FactHolds
)

// String names the kind for a log line and a test's failure message.
func (k FactKind) String() string {
	switch k {
	case FactDefaultBranch:
		return "default branch"
	case FactCommitPulls:
		return "commit pull requests"
	case FactPullRequest:
		return "pull request"
	case FactOnBranch:
		return "on branch"
	case FactHolds:
		return "holds"
	}
	return fmt.Sprintf("fact kind %d", int(k))
}

// MissingFact names one fact a results answer rests on that the store does not hold. Repo is set
// for every kind. FactCommitPulls sets Commit; FactPullRequest sets Number; FactOnBranch sets
// Branch, Commit (the commit asked about) and Tip (the tip to read against, "" where none is
// known); FactHolds sets Commit and Merge.
type MissingFact struct {
	Kind                             FactKind
	Repo, Commit, Merge, Branch, Tip string
	Number                           int
}

// String names the fact for a log line, a cause and a test's failure message.
func (f MissingFact) String() string {
	switch f.Kind {
	case FactDefaultBranch:
		return "the default branch of " + f.Repo
	case FactCommitPulls:
		return fmt.Sprintf("the pull requests of %s@%s", f.Repo, f.Commit)
	case FactPullRequest:
		return fmt.Sprintf("the merge state of %s#%d", f.Repo, f.Number)
	case FactOnBranch:
		return fmt.Sprintf("whether %s of %s holds %s", f.Branch, f.Repo, f.Commit)
	case FactHolds:
		return fmt.Sprintf("whether %s@%s holds %s", f.Repo, f.Commit, f.Merge)
	}
	return fmt.Sprintf("a fact of %s of %s", f.Kind, f.Repo)
}

// UnreadReason is why a fact's read could not answer.
type UnreadReason string

const (
	// UnreadReadFailed is a read that failed with no refusal from GitHub, such as a 5xx or a
	// timeout. The fact's home keeps the failure.
	UnreadReadFailed UnreadReason = "read_failed"
	// UnreadReadBound is a fact past the writer's bound of reads (WriterFactReads), which it did not
	// read. The fact's home keeps no failure.
	UnreadReadBound UnreadReason = "read_bound"
	// ReadRefused is a refusal from GitHub. The fact's home keeps the cause, and the repair
	// pass leaves it out of its reads while the answer cannot change: an on-branch refusal until
	// the branch's stored tip is another than the one compared, a merge-hold refusal until the
	// repository's default branch records a tip observed after it, and the others for good.
	ReadRefused UnreadReason = "read_refused"
)

func unreadOf(reason, refusal, by, failure *string, at *time.Time) EarlierRead {
	if reason == nil {
		return EarlierRead{}
	}
	read := earlierReadOf(by, failure, at)
	read.Reason = UnreadReason(*reason)
	if read.Reason == ReadRefused && refusal != nil {
		read.Refusal = RefusalKind(*refusal)
	}
	return read
}

// DefaultBranchFact is a repository's stored default branch (repository_default_branches).
// Exactly one of three holds: the branch an event, a result write or a read of GitHub named
// (Branch); GitHub's refusal to let the App read the repository (RefusedCause); or a read a writer
// could not make (Unread, whose Reason is set).
type DefaultBranchFact struct {
	Branch, RefusedCause string
	Unread               EarlierRead
}

// StoredDefaultBranch is repo's stored default branch, and false where the store holds no row of
// it. repo is compared without case.
func StoredDefaultBranch(ctx context.Context, q store.Queryer, repo string) (DefaultBranchFact, bool, error) {
	var branch, refused, reason, failure, failedBy *string
	var observed time.Time
	err := q.QueryRow(ctx, `
		select branch, refused_cause, unread_reason, failure, failed_by, observed_at
		from repository_default_branches where repo = lower($1)
	`, repo).Scan(&branch, &refused, &reason, &failure, &failedBy, &observed)
	if errors.Is(err, pgx.ErrNoRows) {
		return DefaultBranchFact{}, false, nil
	}
	if err != nil {
		return DefaultBranchFact{}, false, fmt.Errorf("read the stored default branch of %s: %w", repo, err)
	}
	return DefaultBranchFact{Branch: valueOf(branch), RefusedCause: valueOf(refused), Unread: unreadOf(reason, nil, failedBy, failure, &observed)}, true, nil
}

// RecordDefaultBranch stores branch as repo's default branch, observed at observedAt by source
// (pull_request, push, repository_read or result_write). It replaces a refusal or an unread row
// whatever their time, and a branch observed no later than observedAt; a later branch stays.
func RecordDefaultBranch(ctx context.Context, db refs.Execer, repo, branch string, observedAt time.Time, source string) error {
	if branch == "" {
		return fmt.Errorf("record the default branch of %s: no branch was named", repo)
	}
	if _, err := db.Exec(ctx, `
		insert into repository_default_branches (repo, branch, observed_at, source)
		values (lower($1), $2, $3, $4)
		on conflict (repo) do update set branch = excluded.branch, refused_cause = null, unread_reason = null,
			failure = null, failed_by = null, observed_at = excluded.observed_at, source = excluded.source
		where repository_default_branches.branch is null or repository_default_branches.observed_at <= excluded.observed_at
	`, repo, branch, observedAt, source); err != nil {
		return fmt.Errorf("record the default branch of %s: %w", repo, err)
	}
	return nil
}

// RecordRepositoryRefused stores GitHub's refusal to let the App read repo (a 403 or 404 that is
// not a rate limit), with its cause, as source learned it. It replaces an unread row or an earlier
// refusal, never a stored branch: GitHub answers 404 for a commit a readable repository lacks too.
func RecordRepositoryRefused(ctx context.Context, db refs.Execer, repo, cause, source string) error {
	if _, err := db.Exec(ctx, `
		insert into repository_default_branches (repo, refused_cause, observed_at, source)
		values (lower($1), $2, now(), $3)
		on conflict (repo) do update set refused_cause = excluded.refused_cause, unread_reason = null,
			failure = null, failed_by = null, observed_at = excluded.observed_at, source = excluded.source
		where repository_default_branches.branch is null
	`, repo, cmp.Or(cause, "GitHub refused the App's read of the repository"), source); err != nil {
		return fmt.Errorf("record that GitHub refused the reads of %s: %w", repo, err)
	}
	return nil
}

// RecordBranchTip stores tip as branch's tip in repo, observed at observedAt, where no later
// observation is stored: a tip moves only forward in observedAt, so a late delivery of an older
// push leaves the newer tip. current is the stored tip after the call, and accepted whether it is
// tip.
func RecordBranchTip(ctx context.Context, db store.Queryer, repo, branch, tip string, observedAt time.Time) (current string, accepted bool, err error) {
	err = db.QueryRow(ctx, `
		with moved as (
			insert into branch_tips (repo, branch, tip, observed_at) values (lower($1), $2, $3, $4)
			on conflict (repo, branch) do update set tip = excluded.tip, observed_at = excluded.observed_at
			where branch_tips.observed_at < excluded.observed_at
			returning tip
		)
		select tip from moved
		union all
		select tip from branch_tips where repo = lower($1) and branch = $2 and not exists (select from moved)
	`, repo, branch, tip, observedAt).Scan(&current)
	if errors.Is(err, pgx.ErrNoRows) {
		err = db.QueryRow(ctx, `select tip from branch_tips where repo = lower($1) and branch = $2`, repo, branch).Scan(&current)
	}
	if err != nil {
		return "", false, fmt.Errorf("record %s as the tip of %s on %s: %w", tip, branch, repo, err)
	}
	return current, current == tip, nil
}

// OnBranchFact is what the store holds about a branch's history holding a commit (StoredOnBranch).
type OnBranchFact int

const (
	// OnBranchNone is no stored answer: no row, or a no the release before stored in
	// branch_commits, which carries no tip.
	OnBranchNone OnBranchFact = iota
	// OnBranchYes is a stored yes, which holds for good.
	OnBranchYes
	// OnBranchNo is a stored no compared at the branch's stored tip.
	OnBranchNo
	// OnBranchStale is a stored no compared at a tip that is not the branch's stored tip, or while
	// the branch has no stored tip, or a stored refusal (ReadRefused) where the branch has a stored
	// tip other than the one compared.
	OnBranchStale
	// OnBranchUnread is a read a writer could not make (StoreUnread).
	OnBranchUnread
)

// String names the answer for a log line and a test's failure message.
func (f OnBranchFact) String() string {
	switch f {
	case OnBranchYes:
		return "yes"
	case OnBranchNo:
		return "no"
	case OnBranchStale:
		return "stale"
	case OnBranchUnread:
		return "unread"
	}
	return "none"
}

// StoredOnBranch is what the store holds about branch's history in repo holding sha: the row of
// branch_commit_reads, and where it holds none, a yes of branch_commits, which the release before
// writes. A no of branch_commits counts as no row, since it carries no tip. The EarlierRead names
// the writer's read of an unread row, and of a refusal compared at a tip the branch has left (a
// stale answer), and is zero beside every other answer. repo is compared without case.
func StoredOnBranch(ctx context.Context, q store.Queryer, repo, branch, sha string) (OnBranchFact, EarlierRead, error) {
	var (
		read                                                 bool
		onBranch, legacy                                     *bool
		comparedTip, tip, reason, refusal, failure, failedBy *string
		readAt                                               *time.Time
	)
	err := q.QueryRow(ctx, `
		select r.repo is not null, r.on_branch, r.compared_tip, r.unread_reason, r.refusal, r.failure, r.failed_by, r.read_at,
			t.tip, c.on_branch
		from (select lower($1) as repo, $2::text as branch, $3::text as sha) asked
		left join branch_commit_reads r on r.repo = asked.repo and r.branch = asked.branch and r.sha = asked.sha
		left join branch_tips t on t.repo = asked.repo and t.branch = asked.branch
		left join branch_commits c on c.repo = asked.repo and c.branch = asked.branch and c.sha = asked.sha
	`, repo, branch, sha).Scan(&read, &onBranch, &comparedTip, &reason, &refusal, &failure, &failedBy, &readAt, &tip, &legacy)
	if err != nil {
		return OnBranchNone, EarlierRead{}, fmt.Errorf("read whether %s of %s holds %s: %w", branch, repo, sha, err)
	}
	switch {
	case !read && legacy != nil && *legacy:
		return OnBranchYes, EarlierRead{}, nil
	case !read:
		return OnBranchNone, EarlierRead{}, nil
	case onBranch == nil && reason != nil && *reason == string(ReadRefused) && tip != nil && (comparedTip == nil || *tip != *comparedTip):
		return OnBranchStale, unreadOf(reason, refusal, failedBy, failure, readAt), nil
	case onBranch == nil:
		return OnBranchUnread, unreadOf(reason, refusal, failedBy, failure, readAt), nil
	case *onBranch:
		return OnBranchYes, EarlierRead{}, nil
	case tip != nil && comparedTip != nil && *tip == *comparedTip:
		return OnBranchNo, EarlierRead{}, nil
	}
	return OnBranchStale, EarlierRead{}, nil
}

// RecordCommitOnBranch stores whether branch's history in repo holds sha, compared at tip (a no
// needs it; a yes holds for good and may give ""), read at at. It replaces an unread row, and a no
// read no later than at; it never replaces a yes.
func RecordCommitOnBranch(ctx context.Context, db refs.Execer, repo, branch, sha string, onBranch bool, tip string, at time.Time) error {
	if !onBranch && tip == "" {
		return fmt.Errorf("record that %s of %s does not hold %s: a no needs the tip it was compared at", branch, repo, sha)
	}
	if _, err := db.Exec(ctx, `
		insert into branch_commit_reads (repo, branch, sha, on_branch, compared_tip, read_at)
		values (lower($1), $2, $3, $4, nullif($5, ''), $6)
		on conflict (repo, branch, sha) do update set on_branch = excluded.on_branch, compared_tip = excluded.compared_tip,
			unread_reason = null, failure = null, failed_by = null, read_at = excluded.read_at, refusal = null
		where branch_commit_reads.on_branch is distinct from true
			and (excluded.on_branch or branch_commit_reads.on_branch is null or branch_commit_reads.read_at <= excluded.read_at)
	`, repo, branch, sha, onBranch, tip, at); err != nil {
		return fmt.Errorf("record whether %s of %s holds %s: %w", branch, repo, sha, err)
	}
	return nil
}

// CommitCoverage is what the store holds about one commit's pull requests (commit_pull_coverage):
// a read of GitHub's pull requests of the commit, or a stored head naming it (Read), or a read a
// writer could not make (Unread, whose Reason is set).
type CommitCoverage struct {
	Read   bool
	Unread EarlierRead
}

// StoredCommitPullCoverage is the stored coverage of each of shas in repo that the store holds a
// row of; a commit with none is absent from the map. repo is compared without case.
func StoredCommitPullCoverage(ctx context.Context, q store.Queryer, repo string, shas []string) (map[string]CommitCoverage, error) {
	rows, err := q.Query(ctx, `
		select sha, read_at is not null, unread_reason, refusal, failure, failed_by, failed_at
		from commit_pull_coverage where repo = lower($1) and sha = any($2)
	`, repo, shas)
	if err != nil {
		return nil, fmt.Errorf("read the stored pull request coverage of %s: %w", repo, err)
	}
	defer rows.Close()
	covered := make(map[string]CommitCoverage, len(shas))
	for rows.Next() {
		var (
			sha                                string
			read                               bool
			reason, refusal, failure, failedBy *string
			failedAt                           *time.Time
		)
		if err := rows.Scan(&sha, &read, &reason, &refusal, &failure, &failedBy, &failedAt); err != nil {
			return nil, fmt.Errorf("read the stored pull request coverage of %s: %w", repo, err)
		}
		covered[sha] = CommitCoverage{Read: read, Unread: unreadOf(reason, refusal, failedBy, failure, failedAt)}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the stored pull request coverage of %s: %w", repo, err)
	}
	return covered, nil
}

const holdsRefusalStale = `exists (
	select from repository_default_branches d
	join branch_tips t on t.repo = d.repo and t.branch = d.branch
	where d.repo = commit_holds_unread.repo and t.observed_at > commit_holds_unread.failed_at
)`

// StoredHoldsUnread is the row a writer left for whether commit holds merge in repo
// (commit_holds_unread), false where the store holds none, and whether it is a stale refusal: a
// refusal (ReadRefused) stored before the repository's default branch's stored tip was observed,
// so the repository has moved and GitHub may answer now. The repair lists the same rows
// (ListUnreadResultsFacts), and an unread store replaces them (StoreUnread). repo is compared
// without case.
func StoredHoldsUnread(ctx context.Context, q store.Queryer, repo, commit, merge string) (unread EarlierRead, stale, found bool, err error) {
	var reason, refusal, failure, by *string
	var at *time.Time
	err = q.QueryRow(ctx, `
		select unread_reason, refusal, failure, failed_by, failed_at, unread_reason = 'read_refused' and `+holdsRefusalStale+`
		from commit_holds_unread
		where repo = lower($1) and commit_sha = $2 and merge_sha = $3
	`, repo, commit, merge).Scan(&reason, &refusal, &failure, &by, &at, &stale)
	if errors.Is(err, pgx.ErrNoRows) {
		return EarlierRead{}, false, false, nil
	}
	if err != nil {
		return EarlierRead{}, false, false, fmt.Errorf("read whether a writer left %s@%s holding %s unread: %w", repo, commit, merge, err)
	}
	return unreadOf(reason, refusal, by, failure, at), stale, true, nil
}

// StoredPullRequestMergeUnread is the row a writer left for the merge state of repo's pull request
// number (pull_request_merge_unread), and false where the store holds none. repo is compared
// without case.
func StoredPullRequestMergeUnread(ctx context.Context, q store.Queryer, repo string, number int) (EarlierRead, bool, error) {
	var reason, refusal, failure, by *string
	var at *time.Time
	err := q.QueryRow(ctx, `
		select unread_reason, refusal, failure, failed_by, failed_at from pull_request_merge_unread
		where repo = lower($1) and number = $2
	`, repo, number).Scan(&reason, &refusal, &failure, &by, &at)
	if errors.Is(err, pgx.ErrNoRows) {
		return EarlierRead{}, false, nil
	}
	if err != nil {
		return EarlierRead{}, false, fmt.Errorf("read whether a writer left the merge state of %s#%d unread: %w", repo, number, err)
	}
	return unreadOf(reason, refusal, by, failure, at), true, nil
}

// RecordCommitPullCoverage stores that sha's pull requests in repo are covered at at: by a read of
// GitHub's pull requests of the commit (source read), or by a stored head naming it (stored_head).
// It replaces an unread row, and a coverage no later than at.
func RecordCommitPullCoverage(ctx context.Context, db refs.Execer, repo, sha, source string, at time.Time) error {
	if _, err := db.Exec(ctx, `
		insert into commit_pull_coverage (repo, sha, read_at, source) values (lower($1), $2, $3, $4)
		on conflict (repo, sha) do update set read_at = excluded.read_at, source = excluded.source,
			unread_reason = null, failure = null, failed_by = null, failed_at = null, refusal = null
		where commit_pull_coverage.read_at is null or commit_pull_coverage.read_at <= excluded.read_at
	`, repo, sha, at, source); err != nil {
		return fmt.Errorf("record the pull request coverage of %s@%s: %w", repo, sha, err)
	}
	return nil
}

// ReadCommitOnBranchAt asks GitHub whether tip, branch's tip in repo, holds sha (the compare of tip
// with sha, as ReadCommitHolds compares a commit with a merge), and stores the answer at tip
// (RecordCommitOnBranch). sha equal to tip is a yes with no read. A read that fails stores nothing
// and answers its error; a store that fails answers GitHub's answer with the store's error.
func ReadCommitOnBranchAt(ctx context.Context, pool *store.Pool, client *githubapp.Client, repo, branch, tip, sha string, now time.Time) (bool, error) {
	onBranch := sha == tip
	if !onBranch {
		var err error
		if onBranch, err = askHolds(ctx, client, repo, tip, sha); err != nil {
			return false, err
		}
	}
	return onBranch, RecordCommitOnBranch(ctx, pool, repo, branch, sha, onBranch, tip, now)
}

// StoreUnread stores fact unread in its home, as failedBy, the id of the writer's read, left it:
// with reason UnreadReadFailed, cause is the read's failure; with UnreadReadBound, cause is nil. An
// unread row never replaces an answer or a refusal that still holds: a yes on a branch, a
// merge-hold answer, a stored default branch or coverage stay, and so does a no compared at the
// unread fact's own tip; an on-branch refusal compared at another tip and a stale merge-hold
// refusal (holdsRefusalStale) are replaced, and so is an earlier unread row of the fact. A merged
// pull request's merge state has a home of its own (pull_request_merge_unread), which the
// delivery reconcile reads again.
func StoreUnread(ctx context.Context, db refs.Execer, fact MissingFact, reason UnreadReason, failedBy string, cause error) error {
	var failure *string
	switch {
	case reason == UnreadReadFailed && cause != nil:
		text := cmp.Or(causeText(cause), "the read failed")
		failure = &text
	case reason == UnreadReadBound && cause == nil:
	default:
		return fmt.Errorf("store %s unread as %q with the cause %v: a failed read keeps its failure, and a fact past the bound none", fact, reason, cause)
	}
	return storeUnansweredFact(ctx, db, fact, reason, failedBy, failure, "")
}

func storeUnansweredFact(ctx context.Context, db refs.Execer, fact MissingFact, reason UnreadReason, failedBy string, failure *string, refusal RefusalKind) error {
	if (reason == ReadRefused) != slices.Contains(RefusalKinds, refusal) {
		return fmt.Errorf("store %s as %s with the refusal %q: a refusal names one of RefusalKinds, and no other reason names one", fact, reason, refusal)
	}
	var refused *string
	if refusal != "" {
		refused = (*string)(&refusal)
	}
	var statement string
	args := []any{fact.Repo}
	switch fact.Kind {
	case FactDefaultBranch:
		statement = `
			insert into repository_default_branches (repo, unread_reason, failure, failed_by, observed_at, source)
			values (lower($1), $2, $3, nullif($4, ''), now(), 'repository_read')
			on conflict (repo) do update set unread_reason = excluded.unread_reason, failure = excluded.failure,
				failed_by = excluded.failed_by, observed_at = excluded.observed_at, source = excluded.source
			where repository_default_branches.unread_reason is not null`
		args = append(args, string(reason), failure, failedBy)
	case FactCommitPulls:
		statement = `
			insert into commit_pull_coverage (repo, sha, unread_reason, failure, failed_by, failed_at, refusal)
			values (lower($1), $2, $3, $4, nullif($5, ''), now(), $6)
			on conflict (repo, sha) do update set unread_reason = excluded.unread_reason, failure = excluded.failure,
				failed_by = excluded.failed_by, failed_at = excluded.failed_at, refusal = excluded.refusal
			where commit_pull_coverage.read_at is null
				and (commit_pull_coverage.unread_reason <> 'read_refused' or excluded.unread_reason = 'read_refused')`
		args = append(args, fact.Commit, string(reason), failure, failedBy, refused)
	case FactOnBranch:
		statement = `
			insert into branch_commit_reads (repo, branch, sha, compared_tip, unread_reason, failure, failed_by, read_at, refusal)
			values (lower($1), $2, $3,
				coalesce(nullif($4, ''), (select tip from branch_tips where repo = lower($1) and branch = $2)),
				$5, $6, nullif($7, ''), now(), $8)
			on conflict (repo, branch, sha) do update set on_branch = null, compared_tip = excluded.compared_tip,
				unread_reason = excluded.unread_reason, failure = excluded.failure, failed_by = excluded.failed_by,
				read_at = excluded.read_at, refusal = excluded.refusal
			where (branch_commit_reads.on_branch is null
				or (not branch_commit_reads.on_branch and branch_commit_reads.compared_tip is distinct from excluded.compared_tip))
				and (branch_commit_reads.unread_reason is distinct from 'read_refused' or excluded.unread_reason = 'read_refused'
					or branch_commit_reads.compared_tip is distinct from excluded.compared_tip)`
		args = append(args, fact.Branch, fact.Commit, fact.Tip, string(reason), failure, failedBy, refused)
	case FactHolds:
		statement = `
			insert into commit_holds_unread (repo, commit_sha, merge_sha, unread_reason, failure, failed_by, failed_at, refusal)
			select lower($1), $2, $3, $4, $5, $6, now(), $7
			where not exists (select from commit_holds where repo = lower($1) and commit_sha = $2 and merge_sha = $3)
			on conflict (repo, commit_sha, merge_sha) do update set unread_reason = excluded.unread_reason,
				failure = excluded.failure, failed_by = excluded.failed_by, failed_at = excluded.failed_at,
				refusal = excluded.refusal
			where commit_holds_unread.unread_reason <> 'read_refused' or excluded.unread_reason = 'read_refused'
				or ` + holdsRefusalStale
		args = append(args, fact.Commit, fact.Merge, string(reason), failure, failedBy, refused)
	case FactPullRequest:
		statement = `
			insert into pull_request_merge_unread (repo, number, unread_reason, failure, failed_by, failed_at, refusal)
			values (lower($1), $2, $3, $4, $5, now(), $6)
			on conflict (repo, number) do update set unread_reason = excluded.unread_reason, failure = excluded.failure,
				failed_by = excluded.failed_by, failed_at = excluded.failed_at, refusal = excluded.refusal
			where pull_request_merge_unread.unread_reason <> 'read_refused' or excluded.unread_reason = 'read_refused'`
		args = append(args, fact.Number, string(reason), failure, failedBy, refused)
	default:
		return fmt.Errorf("store %s as %s: no home holds a fact of this kind", fact, reason)
	}
	if _, err := db.Exec(ctx, statement, args...); err != nil {
		return fmt.Errorf("store %s as %s: %w", fact, reason, err)
	}
	return nil
}

// ListUnreadResultsFacts is up to limit facts a writer stored unread (StoreUnread), oldest first,
// from their five homes: a repository's default branch, a commit's pull requests, a branch's
// history holding a commit, a merge-hold pair that no answer has replaced, and a merged pull
// request's merge state. A refusal (ReadRefused) is listed only once it is stale: an on-branch
// one compared at a tip the branch has left, a merge-hold one stored before its repository's
// default branch's stored tip was observed.
func ListUnreadResultsFacts(ctx context.Context, q store.Queryer, limit int) ([]MissingFact, error) {
	rows, err := q.Query(ctx, `
		select kind, repo, sha, merge, branch, tip, number from (
			select 'default_branch' as kind, repo, '' as sha, '' as merge, '' as branch, '' as tip, 0 as number,
				observed_at as failed_at
			from repository_default_branches where unread_reason is not null
			union all
			select 'commit_pulls', repo, sha, '', '', '', 0, failed_at
			from commit_pull_coverage where unread_reason in ('read_failed', 'read_bound')
			union all
			select 'on_branch', r.repo, r.sha, '', r.branch, coalesce(r.compared_tip, ''), 0, r.read_at
			from branch_commit_reads r where r.unread_reason in ('read_failed', 'read_bound')
				or (r.unread_reason = 'read_refused' and exists (
					select from branch_tips t
					where t.repo = r.repo and t.branch = r.branch and t.tip is distinct from r.compared_tip
				))
			union all
			select 'holds', repo, commit_sha, merge_sha, '', '', 0, failed_at
			from commit_holds_unread
			where (unread_reason in ('read_failed', 'read_bound') or unread_reason = 'read_refused' and `+holdsRefusalStale+`)
				and not exists (
					select from commit_holds answer
					where answer.repo = commit_holds_unread.repo and answer.commit_sha = commit_holds_unread.commit_sha
						and answer.merge_sha = commit_holds_unread.merge_sha
				)
			union all
			select 'pull_request', repo, '', '', '', '', number, failed_at
			from pull_request_merge_unread where unread_reason in ('read_failed', 'read_bound')
		) unread
		order by failed_at, kind, repo, sha, merge, branch, number
		limit $1
	`, limit)
	if err != nil {
		return nil, fmt.Errorf("list the unread results facts: %w", err)
	}
	defer rows.Close()
	kinds := map[string]FactKind{
		"default_branch": FactDefaultBranch, "commit_pulls": FactCommitPulls, "on_branch": FactOnBranch,
		"holds": FactHolds, "pull_request": FactPullRequest,
	}
	var facts []MissingFact
	for rows.Next() {
		var kind string
		var fact MissingFact
		if err := rows.Scan(&kind, &fact.Repo, &fact.Commit, &fact.Merge, &fact.Branch, &fact.Tip, &fact.Number); err != nil {
			return nil, fmt.Errorf("list the unread results facts: %w", err)
		}
		fact.Kind = kinds[kind]
		facts = append(facts, fact)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list the unread results facts: %w", err)
	}
	return facts, nil
}

func clearMergeUnread(ctx context.Context, db refs.Execer, repo string, number int) error {
	if _, err := db.Exec(ctx, `
		delete from pull_request_merge_unread where repo = lower($1) and number = $2
	`, repo, number); err != nil {
		return fmt.Errorf("clear the unread merge state of %s#%d: %w", repo, number, err)
	}
	return nil
}

// FactReads reads from GitHub the facts a results answer rests on, and stores each answer where the
// store-only reader finds it (Resolve). Pool is the store; GitHub the App's client; Attributor the
// attribution a commit's or a pull request's read writes heads through, which every read of those
// kinds needs; Events the broker a re-attributed head records its move through, nil for none; and
// Clock the clock of the times it stores, the real clock where nil. Each REST send is the client's,
// so a permit on the context (githubapp.WithRESTRequestPermit) paces every read.
type FactReads struct {
	Pool       *store.Pool
	GitHub     *githubapp.Client
	Attributor *Attributor
	Events     *events.Broker
	Clock      clock.Clock
}

// ErrFactRefused is GitHub's refusal of a fact's read: a repository the App cannot read (a 403, a
// 404 of the repository itself, or no installation), a pull request or a branch GitHub does not
// have, or a commit GitHub does not have (a compare's 404 or 422 "No commit found", or a commit's
// pull requests' 404). Resolve stores the refusal in the fact's home (and the repository's refusal
// where the App cannot read it) and returns this error for every refusal; the repair pass reads a
// refused fact again only once the refusal is stale (ReadRefused).
var ErrFactRefused = errors.New("GitHub refused the read of a fact a results answer rests on")

// Resolve reads fact from GitHub and stores the answer, which the store-only reader then reads:
//
//   - FactDefaultBranch: the repository (GET /repos/{o}/{r}), stored by RecordDefaultBranch;
//   - FactCommitPulls: the commit's pull requests (Attributor.ReadThroughCommitPulls), then
//     RecordCommitPullCoverage;
//   - FactPullRequest: the pull request (Attributor.RefreshPullRequestHead). A refresh that
//     answered has read the merge state, so it deletes the row of pull_request_merge_unread
//     whatever its history read answered; the head row keeps that outcome, an incomplete credit
//     and the failed read's stamp, which the store-only reader names;
//   - FactOnBranch: the branch's stored tip, else its tip from GitHub (RecordBranchTip), then the
//     compare at that tip (ReadCommitOnBranchAt);
//   - FactHolds: ReadCommitHolds.
//
// A refusal returns an error wrapping ErrFactRefused and GitHub's error. A refusal of the fact
// itself is stored in its home. Any other failure leaves an unread row in place.
func (r *FactReads) Resolve(ctx context.Context, fact MissingFact) error {
	now := r.now()
	var err error
	switch fact.Kind {
	case FactDefaultBranch:
		var answer githubapp.RepositoryAnswer
		if answer, err = readRepository(ctx, r.GitHub, fact.Repo); err == nil {
			return RecordDefaultBranch(ctx, r.Pool, fact.Repo, answer.DefaultBranch, now, "repository_read")
		}
	case FactCommitPulls:
		if _, _, err = r.Attributor.ReadThroughCommitPulls(ctx, r.Pool, r.GitHub, r.Events, fact.Repo, fact.Commit, now); err == nil {
			return RecordCommitPullCoverage(ctx, r.Pool, fact.Repo, fact.Commit, "read", now)
		}
	case FactPullRequest:
		if _, err = r.Attributor.RefreshPullRequestHead(ctx, r.Pool, r.GitHub, r.Events, nil, fact.Repo, fact.Number, now); err == nil {
			return clearMergeUnread(ctx, r.Pool, fact.Repo, fact.Number)
		}
	case FactOnBranch:
		var tip string
		if tip, err = r.branchTip(ctx, fact.Repo, fact.Branch, now); err == nil {
			fact.Tip = tip
			if _, err = ReadCommitOnBranchAt(ctx, r.Pool, r.GitHub, fact.Repo, fact.Branch, tip, fact.Commit, now); err == nil {
				return nil
			}
		}
	case FactHolds:
		if _, err = ReadCommitHolds(ctx, r.Pool, r.GitHub, fact.Repo, fact.Commit, fact.Merge, now); err == nil {
			return nil
		}
	default:
		return fmt.Errorf("resolve %s: no read answers a fact of this kind", fact)
	}
	if _, refused := RefusalOf(err); !refused {
		return fmt.Errorf("read %s: %w", fact, err)
	}
	if fact.Kind != FactDefaultBranch {
		if stored := storeRefusedFact(ctx, r.Pool, fact, err); stored != nil {
			return errors.Join(fmt.Errorf("read %s: %w", fact, err), stored)
		}
	}
	if stored := recordRepositoryRefusal(ctx, r.Pool, fact.Repo, err); stored != nil {
		return errors.Join(fmt.Errorf("%w: %s: %w", ErrFactRefused, fact, err), stored)
	}
	return fmt.Errorf("%w: %s: %w", ErrFactRefused, fact, err)
}

// commitNotFound reports whether err proves GitHub does not have a commit in a repository the App
// can read: a compare's 422 "No commit found", or a 404 for a commit (a compare's, or a commit's
// pull requests') that confirmCommitAbsent showed is the commit's, by a read of the repository
// GitHub answered. A 404 still tagged ErrRepositoryUnreadable is the repository's refusal.
func commitNotFound(err error) bool {
	return (pairFailure(err) || errors.Is(err, githubapp.ErrCommitNotFound)) && !RepositoryUnreadable(err)
}

// confirmCommitAbsent settles GitHub's 404 for a commit (a compare's, or a commit's pull
// requests'), which GitHub answers both for a commit it does not have and for a repository the
// installation cannot see. It reads the repository once (`GET /repos/{owner}/{repo}`, with token,
// or a token it mints where token is empty), a GitHub call of its own under ctx's GitHub deadline
// and call slots (askGitHub), each send of which the access log counts as a repository probe
// (accesslog.WithRepositoryProbes), and so does ctx's send permit (githubapp.WithRESTRequestPermit):
//
//   - GitHub answers the read: the 404 is the commit's. err comes back without
//     ErrRepositoryUnreadable, so RefusalOf names it commit_not_found and no repository refusal is
//     recorded.
//   - GitHub answers the read 403 or 404, or the token mint finds no installation
//     (RepositoryUnreadable): the App cannot read the repository. err comes back as it was, the
//     repository's refusal (repository_unreadable), as main names every such 404.
//   - The read fails otherwise (a refused permit, a rate limit, a 5xx, a timeout, the GitHub
//     deadline): it proves neither. The answer wraps the read's failure alone, with err's text, so
//     RefusalOf finds no refusal, a caller stores no refusal, and a refused permit stays its
//     caller's stop (ErrSendAllowanceSpent).
//
// Any other err comes back unchanged and sends nothing. A refusal it proves is stored, so the read
// is made once for each refused fact until its answer can change.
func confirmCommitAbsent(ctx context.Context, client *githubapp.Client, token, owner, repo string, err error) error {
	if !RepositoryUnreadable(err) || !pairFailure(err) && !errors.Is(err, githubapp.ErrCommitNotFound) {
		return err
	}
	probe := accesslog.WithRepositoryProbes(ctx)
	if token == "" {
		minted, mintErr := mintToken(probe, client, owner, repo)
		if mintErr != nil {
			return probeFailure(err, mintErr, owner, repo)
		}
		token = minted
	}
	if _, readErr := askGitHub(probe, func(call context.Context) (githubapp.RepositoryAnswer, error) {
		return client.Repository(call, token, owner, repo)
	}); readErr != nil {
		return probeFailure(err, readErr, owner, repo)
	}
	absent := githubapp.ErrCommitNotFound
	if pairFailure(err) {
		absent = githubapp.ErrCompareNotFound
	}
	return fmt.Errorf("%w: %s/%s answers, so GitHub does not have the commit there: %s", absent, owner, repo, causeText(err))
}

// probeFailure is confirmCommitAbsent's answer where its read of the repository failed with
// probeErr: GitHub's refusal of the repository (403, 404, no installation) leaves err, the 404 of
// the commit, the repository's refusal; any other failure proves nothing, so the answer wraps
// probeErr alone.
func probeFailure(err, probeErr error, owner, repo string) error {
	if RepositoryUnreadable(probeErr) {
		return err
	}
	return fmt.Errorf("GitHub answered 404 (%s), and the read of %s/%s that tells a commit it does not have from a repository the App cannot see failed: %w",
		causeText(err), owner, repo, probeErr)
}

// RefusalOf is what err, the failure of a fact's read, proves where it is GitHub's refusal of the
// read: its RefusalKind and true, and else "" and false. The evidence for each kind:
//
//   - RefusedCommitNotFound: a compare's 422 "No commit found", or a 404 for a commit (a
//     compare's, or page 1 of a commit's pull requests') after which GitHub answered a read of the
//     repository itself (confirmCommitAbsent).
//   - RefusedPullRequestOrBranchNotFound: a pull request's 404 (ErrPullRequestNotFound), or no
//     branch of the name (githubapp.ErrNoBranch).
//   - RefusedRepositoryUnreadable: a 403 that is no rate limit, a token mint that finds no
//     installation, or a 404 for a commit after which GitHub answered the read of the repository
//     403 or 404 too, or minted no token for it.
//
// A 404 for a commit whose read of the repository failed otherwise, or was never sent (a refused
// permit), is no refusal: confirmCommitAbsent answers it as that read's failure. The writers store
// a refusal by it (FactReads.Resolve, CommitHoldMisses.Answer, StoreRefusal), and the results read
// names its own reads' refusals by it.
func RefusalOf(err error) (RefusalKind, bool) {
	switch {
	case commitNotFound(err):
		return RefusedCommitNotFound, true
	case errors.Is(err, ErrPullRequestNotFound), errors.Is(err, githubapp.ErrNoBranch):
		return RefusedPullRequestOrBranchNotFound, true
	case RepositoryUnreadable(err):
		return RefusedRepositoryUnreadable, true
	}
	return "", false
}

// StoreRefusal stores err, GitHub's refusal of fact's read (RefusalOf), as FactReads.Resolve stores
// one: the refusal in the fact's home under readID, and the repository's refusal
// (RecordRepositoryRefused) where the App cannot read the repository. It answers whether err is a
// refusal; an err that is none stores nothing.
func StoreRefusal(ctx context.Context, pool *store.Pool, fact MissingFact, readID string, err error) (bool, error) {
	if _, refused := RefusalOf(err); !refused {
		return false, nil
	}
	var stored error
	if fact.Kind != FactDefaultBranch {
		stored = storeRefusedFact(WithReadID(ctx, readID), pool, fact, err)
	}
	return true, errors.Join(stored, recordRepositoryRefusal(ctx, pool, fact.Repo, err))
}

func storeRefusedFact(ctx context.Context, db refs.Execer, fact MissingFact, err error) error {
	refusal, _ := RefusalOf(err)
	cause := cmp.Or(causeText(err), ErrFactRefused.Error())
	return storeUnansweredFact(ctx, db, fact, ReadRefused, ReadIDOf(ctx), &cause, refusal)
}

func recordRepositoryRefusal(ctx context.Context, pool *store.Pool, repo string, err error) error {
	if !RepositoryUnreadable(err) || commitNotFound(err) {
		return nil
	}
	return RecordRepositoryRefused(ctx, pool, repo, causeText(err), "repository_read")
}

func (r *FactReads) now() time.Time {
	if r.Clock == nil {
		return time.Now()
	}
	return r.Clock.Now()
}

func (r *FactReads) branchTip(ctx context.Context, repoFull, branch string, now time.Time) (string, error) {
	var tip string
	err := r.Pool.QueryRow(ctx, `select tip from branch_tips where repo = lower($1) and branch = $2`, repoFull, branch).Scan(&tip)
	if err == nil {
		return tip, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return "", fmt.Errorf("read the stored tip of %s on %s: %w", branch, repoFull, err)
	}
	owner, repo, token, err := repositoryRead(ctx, r.GitHub, repoFull)
	if err != nil {
		return "", err
	}
	head, err := askGitHub(ctx, func(call context.Context) (string, error) {
		return r.GitHub.Branch(call, token, owner, repo, branch)
	})
	if err != nil {
		return "", err
	}
	current, _, err := RecordBranchTip(ctx, r.Pool, repoFull, branch, head, now)
	return current, err
}

const (
	// WriterFactReads is the most GitHub reads of results facts one intake event or one result
	// write makes. The facts past it are stored unread (UnreadReadBound).
	WriterFactReads = 20
	// SettleRounds is the most rounds of one settle of an issue's results facts.
	SettleRounds = 8
)

// SettlePolicy is how one settle of an issue's facts reads (ResultsSettler). RefuseOnFailure
// returns the first failed read, storing nothing for it, where a writer must refuse its write;
// otherwise a failed read is stored unread (UnreadReadFailed). FailedBy is the id an unread row
// keeps of the writer's read: a delivery id, a request's log id or the fill's run. Writer names
// the writer in its log line and counter (intake, result_write, fill, repair). Permit, where it is
// not nil, is asked before each REST send (githubapp.WithRESTRequestPermit); a refusal wraps
// ErrSendAllowanceSpent and stores nothing.
type SettlePolicy struct {
	RefuseOnFailure  bool
	FailedBy, Writer string
	Permit           func(context.Context) error
}

// SettleOutcome counts what one settle did: the facts it read and stored (Resolved), stored unread
// (Unread), and that GitHub refused (Refused). Complete is that the last read of the missing facts
// found none and the settle stored nothing unread.
type SettleOutcome struct {
	Resolved, Unread, Refused int
	Complete                  bool
}

// ReadCap is the reads left to one intake event or one result write, which every issue it settles
// shares. Its methods are safe for concurrent use, and a nil ReadCap is no cap.
type ReadCap struct {
	mu               sync.Mutex
	left             int
	bounded, reached bool
}

// NewReadCap is a cap of n reads, or no cap where n is 0.
func NewReadCap(n int) *ReadCap {
	return &ReadCap{left: n, bounded: n != 0}
}

// Take takes one read, and is false once the cap's reads are all taken.
func (c *ReadCap) Take() bool {
	if c == nil {
		return true
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.bounded {
		return true
	}
	if c.left > 0 {
		c.left--
		return true
	}
	c.reached = true
	return false
}

// Reached is whether a Take has been refused: the writer reached its bound.
func (c *ReadCap) Reached() bool {
	if c == nil {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.reached
}

// ResultsSettler settles the facts an issue's results answer rests on: it reads the facts the
// store-only reader reports missing, stores each answer, and reads the missing facts again, for
// at most SettleRounds rounds, under policy and within reads.
type ResultsSettler interface {
	Settle(ctx context.Context, issueKey string, policy SettlePolicy, reads *ReadCap) (SettleOutcome, error)
}

// ResultsWriterBoundMessage is the line a writer logs at INFO for each event or write that reached
// its bound of reads (ReadCap.Reached), beside one count of ResultsWriterBound.
const ResultsWriterBoundMessage = "dispatch: a results writer reached its bound of GitHub reads"

var resultsWriterBound sync.Map

// ResultsWriterBound is the count of intake events and result writes that reached their bound of
// GitHub reads, by writer: envoy_dispatch_results_writer_bound_total{writer}. Each registry has
// one such counter; nil answers nil.
func ResultsWriterBound(registry *metrics.Registry) *metrics.Counter {
	if registry == nil {
		return nil
	}
	counter, _ := resultsWriterBound.LoadOrStore(registry, sync.OnceValue(func() *metrics.Counter {
		return registry.NewCounter("envoy_dispatch_results_writer_bound_total",
			"Intake events and result writes that reached their bound of GitHub reads of results facts, by writer.")
	}))
	return counter.(func() *metrics.Counter)()
}

// nogoControl is only on a control branch: nogo's printf analyzer must refuse its format.
func nogoControl() string { return fmt.Sprintf("%d", "not a number") }
