package delivery

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// branch.go holds what Dispatch stores of a commit's place on a branch, and the GitHub reads that
// learn it: branch_commits keeps GitHub's yes for good and its no for BranchCommitStaleAfter, and
// the delivery reconcile reads a branch the results read owes a read of
// (readOwedCommitOnBranch), with the compare read askGitHubCommitOnBranch names. The results read
// answers from the stored rows alone (ReadStoredCommitOnBranch, api/results_comparison.go).

// BranchAnswer is what Dispatch can say about one commit of one branch: the whole of what
// ReadStoredCommitOnBranch answers, and the whole of what a caller placing a result's commit has
// to go on. The four cases are kept apart because each is a different thing to do: two say
// something about the commit, one says something about the branch and nothing about the
// commit, and one says nothing at all. A reader that folded the last two into "not on it"
// would turn an answer Dispatch does not hold into a verdict about the work, which is the one
// thing the results read may not do (api/results_comparison.go, onNamedBranch).
type BranchAnswer int

const (
	// BranchUnknown is Dispatch not being able to say anything: nothing is stored for the
	// commit on the branch, and no refusal is stored for the branch, which the results read owes
	// a read of, or the read of the stored rows failed. Wherever this is the last word the
	// result's commit is unknown, and wherever it is any word at all no later branch's "not on
	// it" may place that commit elsewhere: an answer Dispatch does not hold yet must not make a
	// reviewer refuse an approval.
	BranchUnknown BranchAnswer = iota
	BranchCarries
	BranchDoesNotCarry
	// BranchUnseen is a compare read of that branch of that repository that Dispatch cannot make
	// or GitHub refuses, as branch_compare_refusals keeps the refusal for the branch
	// (storeBranchRefusal): exactly the refusals compareRefused names, which the delivery
	// reconcile stores from an owed compare read (readOwedCommitOnBranch). Those are
	// cannotSeeRepository — no installation covering the repository, GitHub's 403 or 404 to the
	// compare read (githubapp.CheckRepositoryResponse, which makes a rate limit behind either
	// status the *githubapp.RateLimitError instead, so a rate limit is a failed read that stays
	// owed) and a deployment holding no App key — and GitHub's 422 "No commit found" for the
	// compared pair (githubapp.ErrCompareNotFound).
	//
	// GitHub answers 403 or 404 for a branch it no longer holds, for a repository the
	// installation has lost, and for a commit the repository does not hold, which it can answer
	// with 422 "No commit found" too. All three are honest grounds for saying that this branch
	// does not carry this commit: a branch that is gone carries nothing, a repository Dispatch may
	// not read carries nothing Dispatch can show, and a commit GitHub cannot find one side of the
	// comparison at is on no branch it could name. That is why an earlier branch answering this way
	// lets the walk go on to the next branch, as a plain "not on it" does. None of the three is a
	// reason to believe anything about a later branch, though — the branch asked about next may be
	// one GitHub answers perfectly well for — which is why it is unknown wherever it is the last
	// word.
	BranchUnseen
)

func (a BranchAnswer) String() string {
	switch a {
	case BranchCarries:
		return "carries"
	case BranchDoesNotCarry:
		return "does not carry"
	case BranchUnseen:
		return "unseen"
	default:
		return "unknown"
	}
}

// BranchCommitStaleAfter is how long a "no" is believed: a commit a branch does not carry today
// is one a merge may put on it in a minute. A "yes" is kept for good, on every branch and not
// the default branch alone, because a rewrite of a branch does not undo that the work reached
// it, which is the whole of what a result at that commit claims. A force-push that drops the
// commit afterwards leaves a yes standing that a fresh read would deny, and that is the
// accepted cost of not spending one GitHub compare read per result commit for every read of the
// Verification tab: the tab refetches an issue's results on every result.recorded, and a
// branch is rewritten far more rarely than its results are read. A repository's default branch,
// the answer that says the App cannot read it, and a branch GitHub refused a compare read of are
// believed for the same span (freshnessAt).
const BranchCommitStaleAfter = 5 * time.Minute

// cannotSeeRepository is RepositoryUnreadable — the App is installed on no repository covering
// this one, or its token is refused it — and the deployment holding no App key at all. Each
// means Dispatch cannot see the repository, which is an answer rather than a fault worth
// logging; RepositoryUnreadable alone is the reconcile's rule for a row it stamps instead of
// warning about, and a deployment with no key has no rows to stamp.
func cannotSeeRepository(err error) bool {
	return RepositoryUnreadable(err) || errors.Is(err, githubapp.ErrNoAppKey)
}

// readBranchCommit is whether branch_commits holds that branch of repoFull carries sha (onBranch),
// and whether it holds an answer for that commit of that branch at all (found).
//
// The row is keyed by the lowercased repository, here, in writeBranchCommit and in
// ReadStoredCommitOnBranch, which are the only statements over this table: a statement added
// later keys it the same way or it reads and writes rows nobody else can find. One repository
// reaches the table under two spellings. A merge's seed carries GitHub's own (`Acme/Widgets`),
// since refs.Renames.Canonical gives a caller's spelling back unchanged where no rename is
// recorded, while the results read asks under the lowercased name an issue's own repository and
// a project's default repository are stored under (refs.ExternalRepo, through
// comparisonReader.repositoryOf), so a table holding both spellings would place every
// `after_merge` result of a repository whose owner writes their name with capitals at another
// commit for good — the squash-merged, branch-deleted case the seed exists for above all
// (UpsertPullRequestHead).
//
// It is lowercased on the way in rather than compared with `lower(repo)`, which is how
// HeadStoredAt meets the same split one table over, because the two tables were in different
// positions when each was keyed. pull_request_heads already held rows under GitHub's spelling,
// with an index built on `(lower(repo), head_sha)` to read them by; branch_commits was new and
// held no row in any deployment, so it could be keyed once instead. One spelling per row is
// what keeps its primary key (repo, branch, sha) the whole of its identity: two spellings
// would make two rows the writer's `on conflict` could not fold together, and a
// case-insensitive read of them would want a functional index — a migration — where this
// wants none, since `repo = lower($1)` is an exact lookup on the primary key.
//
// The branch is not lowercased with it. Git's branch names are case-sensitive, so `Release`
// and `release` are two branches and a compare read of one says nothing about the other.
func readBranchCommit(ctx context.Context, q store.Queryer, repoFull, branch, sha string) (onBranch, found bool, err error) {
	err = q.QueryRow(ctx, `
		select on_branch from branch_commits
		where repo = lower($1) and branch = $2 and sha = $3
	`, repoFull, branch, sha).Scan(&onBranch)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, false, nil
	}
	if err != nil {
		return false, false, fmt.Errorf("read whether %s@%s is on %s: %w", repoFull, sha, branch, err)
	}
	return onBranch, true, nil
}

// writeBranchCommit records GitHub's answer about one commit of one branch, under the
// lowercased repository readBranchCommit reads by: the one key this table has, and the reason
// it has one, are that comment's.
//
// A stored yes is kept as it was written: no later write replaces it or stamps it again
// (BranchCommitStaleAfter keeps a yes for good). So a compare read that answers no after a merge
// seeded its commit's yes, a read that was under way when the merge was recorded, leaves the yes
// standing; a caller that needs the answer the table holds afterwards reads it back
// (readOwedCommitOnBranch).
//
// It takes a refs.Execer rather than the pool, so the same statement runs inside the
// transaction that settles an owed compare read (readOwedCommitOnBranch, settleOwedRead) and
// inside the transaction of a merge's permanent yes, which commits with the head row it was
// learned from or not at all (UpsertPullRequestHead).
func writeBranchCommit(ctx context.Context, db refs.Execer, repoFull, branch, sha string, onBranch bool, now time.Time) error {
	_, err := db.Exec(ctx, `
		insert into branch_commits (repo, branch, sha, on_branch, checked_at)
		values (lower($1), $2, $3, $4, $5)
		on conflict (repo, branch, sha) do update set on_branch = excluded.on_branch, checked_at = excluded.checked_at
		where not branch_commits.on_branch
	`, repoFull, branch, sha, onBranch, now)
	if err != nil {
		return fmt.Errorf("record whether %s@%s is on %s: %w", repoFull, sha, branch, err)
	}
	return nil
}

// repositoryRead is the prologue of every read the App makes about one repository, here, in
// commit_held.go and in pull_request_heads.go's ReadThroughCommitPulls: it splits repoFull
// into the owner and repo GitHub's paths take and mints that repository's installation token.
// A name GitHub's names do not allow comes back as refs.SplitGitHubRepo's own error, before any
// GitHub call, and a refused mint as that error wrapped under ErrTokenMint: cannotSeeRepository
// and RepositoryUnreadable classify the mint's own error, and the results route reads
// ErrTokenMint to name the mint as the read that failed (api/results_linked.go,
// linkedReadRefusal).
func repositoryRead(ctx context.Context, client *githubapp.Client, repoFull string) (owner, repo, token string, err error) {
	owner, repo, err = refs.SplitGitHubRepo(repoFull)
	if err != nil {
		return "", "", "", err
	}
	token, err = client.RepositoryToken(ctx, owner, repo)
	if err != nil {
		return "", "", "", fmt.Errorf("%w for %s: %w", ErrTokenMint, repoFull, err)
	}
	return owner, repo, token, nil
}

// ErrTokenMint is repositoryRead's failure to mint the installation token a read of a repository
// is made with (githubapp.Client.RepositoryToken: its installation lookup and the mint), wrapped
// around the mint's own error, so the read that failed is the mint and not the repository's.
var ErrTokenMint = errors.New("mint installation token")

// repositoryDefaultBranch is the name of repoFull's default branch, read through the App: the
// read the delivery reconcile makes for an owed default branch (readOwedDefaultBranch).
func repositoryDefaultBranch(ctx context.Context, client *githubapp.Client, repoFull string) (string, error) {
	owner, repo, token, err := repositoryRead(ctx, client, repoFull)
	if err != nil {
		return "", err
	}
	return client.DefaultBranch(ctx, token, owner, repo)
}

// askGitHubCommitOnBranch asks the App whether sha is on branch of repoFull: the compare read the
// delivery reconcile makes for an owed commit_on_branch (readOwedCommitOnBranch), named for the
// call it spends so it cannot be mistaken for the stored read (ReadStoredCommitOnBranch).
func askGitHubCommitOnBranch(ctx context.Context, client *githubapp.Client, repoFull, branch, sha string) (bool, error) {
	owner, repo, token, err := repositoryRead(ctx, client, repoFull)
	if err != nil {
		return false, err
	}
	return client.CommitOnBranch(ctx, token, owner, repo, branch, sha)
}
