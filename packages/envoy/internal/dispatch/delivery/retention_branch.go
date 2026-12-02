package delivery

import (
	"context"
	"errors"
	"fmt"

	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
)

// The check-result retention (api/results_retention.go) deletes a superseded result only where
// its commit is the head of no open or merged pull request, and it learns that from GitHub's
// list of the pull requests associated with the commit (`GET /repos/{o}/{r}/commits/{sha}/pulls`,
// ReadCommitPulls). That list proves it only for a commit off the repository's default branch.
// For a commit on the default branch, GitHub names the merged pull request that brought it there,
// not every pull request whose head it is ("List pull requests associated with a commit",
// https://docs.github.com/en/rest/commits/commits#list-pull-requests-associated-with-a-commit), so
// a pull request merged into another branch with its head at that commit could be missed. For a
// commit off the default branch, the list names every open and merged pull request that holds
// it.
//
// So the pass brackets its pull-request reads of one repository by two reads of that
// repository's default branch, each asked of GitHub when it is made (ReadDefaultBranchTip):
// before the first, its name D1 and tip T1 (OpenDefaultBranchBracket); after the last, D2 and T2
// (DefaultBranchBracket.Close). The default branch moved only forward through the reads where D1
// and D2 are one branch and T2 carries T1 (one compare read). Then every commit the branch held
// at a pull-request read is in T2's history, and a commit T2 does not carry was off the default
// branch when GitHub answered for its pull requests (DefaultBranchBracket.Commit). These reads
// take nothing from a cache or a stored row and write no branch_commits row: Branches believes a
// "no" and a default branch for BranchCommitStaleAfter, in which a merge can put a commit on the
// branch, a force push can take it off, or a person can choose another default branch, and an
// answer against a tip commit is no branch's answer to store. A branch force-pushed twice within
// one pass, the second time back onto a descendant of T1, is the one case these reads cannot see.

// DefaultBranchTip is a repository's default branch at one moment: its name and its head commit.
type DefaultBranchTip struct {
	Name string
	Tip  string
}

// ReadDefaultBranchTip asks GitHub now for repoFull's default branch's name
// (githubapp.Client.DefaultBranch) and then that branch's head commit (githubapp.Client.Branch),
// under the repository's installation token. Any failure is the error: an unreadable repository,
// a branch GitHub does not find (githubapp.ErrNoBranch), a rate limit, a 5xx or a transport
// failure.
func ReadDefaultBranchTip(ctx context.Context, client *githubapp.Client, repoFull string) (DefaultBranchTip, error) {
	owner, repo, token, err := repositoryRead(ctx, client, repoFull)
	if err != nil {
		return DefaultBranchTip{}, err
	}
	name, err := client.DefaultBranch(ctx, token, owner, repo)
	if err != nil {
		return DefaultBranchTip{}, fmt.Errorf("read the default branch of %s: %w", repoFull, err)
	}
	tip, err := client.Branch(ctx, token, owner, repo, name)
	if err != nil {
		return DefaultBranchTip{}, fmt.Errorf("read the tip of %s's default branch %s: %w", repoFull, name, err)
	}
	return DefaultBranchTip{Name: name, Tip: tip}, nil
}

// DefaultBranchAnswer is what the bracket of one repository says of one commit: off the default
// branch when GitHub answered for its pull requests, on it, or that it cannot tell. Its zero
// value is CannotTell, so an answer never set reads as no proof.
type DefaultBranchAnswer int

const (
	// DefaultBranchCannotTell: a read failed, the default branch changed its name between the two
	// reads, or it did not move only forward (a force push). The commit's result is kept.
	DefaultBranchCannotTell DefaultBranchAnswer = iota
	// OnDefaultBranch: T2 carries the commit, so GitHub's list of its pull requests may leave out
	// a pull request whose head it is. The commit's result is kept.
	OnDefaultBranch
	// OffDefaultBranch: the branch moved only forward through the reads and T2 does not carry the
	// commit, so GitHub's list named every open and merged pull request that holds it.
	OffDefaultBranch
)

// String names the answer, for a log line.
func (a DefaultBranchAnswer) String() string {
	switch a {
	case OnDefaultBranch:
		return "on the default branch"
	case OffDefaultBranch:
		return "off the default branch"
	default:
		return "cannot tell"
	}
}

// DefaultBranchBracket is the two reads of one repository's default branch around one pass's
// pull-request reads of it, and what they say: whether the branch moved only forward between
// them (Close), and so whether a commit was off it at those reads (Commit).
type DefaultBranchBracket struct {
	client *githubapp.Client
	repo   string
	before DefaultBranchTip
	after  DefaultBranchTip
	// forward is whether both reads answered, named one branch, and T2 carries T1.
	forward bool
	// err is why the bracket cannot tell, for the pass's log; nil where forward holds.
	err error
}

// OpenDefaultBranchBracket reads repoFull's default branch and tip now (D1, T1), before the
// pass's first pull-request read of the repository. A read that fails leaves the bracket unable
// to tell anything of any commit, whatever Close then reads.
func OpenDefaultBranchBracket(ctx context.Context, client *githubapp.Client, repoFull string) *DefaultBranchBracket {
	bracket := &DefaultBranchBracket{client: client, repo: repoFull}
	bracket.before, bracket.err = ReadDefaultBranchTip(ctx, client, repoFull)
	return bracket
}

// errDefaultBranchMoved is the bracket's error where both reads answered and the branch did not
// move only forward between them.
var errDefaultBranchMoved = errors.New("the default branch did not move only forward between the reads")

// Close reads repoFull's default branch and tip again (D2, T2), after the pass's last
// pull-request read of the repository, and decides whether the branch moved only forward: D1 and
// D2 are one name, and T2 carries T1 (githubapp.Client.CommitOnBranch with T2 as the branch side,
// answering identical or behind).
func (b *DefaultBranchBracket) Close(ctx context.Context) {
	if b.err != nil {
		return
	}
	after, err := ReadDefaultBranchTip(ctx, b.client, b.repo)
	if err != nil {
		b.err = err
		return
	}
	b.after = after
	if after.Name != b.before.Name {
		b.err = fmt.Errorf("%w: %s's default branch was %s and is %s", errDefaultBranchMoved, b.repo, b.before.Name, after.Name)
		return
	}
	carries, err := b.carries(ctx, b.before.Tip)
	if err != nil {
		b.err = err
		return
	}
	if !carries {
		b.err = fmt.Errorf("%w: %s's %s at %s does not carry %s", errDefaultBranchMoved, b.repo, after.Name, after.Tip, b.before.Tip)
		return
	}
	b.forward = true
}

// Commit is what the bracket says of sha: OffDefaultBranch only where the branch moved only
// forward and T2 does not carry sha (ahead or diverged), OnDefaultBranch where T2 carries it,
// and DefaultBranchCannotTell where the bracket cannot tell or the compare read failed, a 404
// among them (GitHub answers 404 for a commit it does not find, so a 404 proves nothing). It
// answers the compare read's error beside DefaultBranchCannotTell.
func (b *DefaultBranchBracket) Commit(ctx context.Context, sha string) (DefaultBranchAnswer, error) {
	if !b.forward {
		if b.err == nil {
			return DefaultBranchCannotTell, fmt.Errorf("the bracket of %s's default branch was not closed", b.repo)
		}
		return DefaultBranchCannotTell, b.err
	}
	carries, err := b.carries(ctx, sha)
	switch {
	case err != nil:
		return DefaultBranchCannotTell, err
	case carries:
		return OnDefaultBranch, nil
	default:
		return OffDefaultBranch, nil
	}
}

// Err is why the bracket cannot tell anything of any commit, nil where the branch moved only
// forward.
func (b *DefaultBranchBracket) Err() error {
	if b.forward {
		return nil
	}
	return b.err
}

// carries asks GitHub now whether T2 carries sha: the compare of T2 and sha answers identical or
// behind.
func (b *DefaultBranchBracket) carries(ctx context.Context, sha string) (bool, error) {
	owner, repo, token, err := repositoryRead(ctx, b.client, b.repo)
	if err != nil {
		return false, err
	}
	carries, err := b.client.CommitOnBranch(ctx, token, owner, repo, b.tip(), sha)
	if err != nil {
		return false, fmt.Errorf("compare %s at %s with %s: %w", b.repo, b.tip(), sha, err)
	}
	return carries, nil
}

// tip is T2 once Close has read it, and T1 before.
func (b *DefaultBranchBracket) tip() string {
	if b.after.Tip != "" {
		return b.after.Tip
	}
	return b.before.Tip
}
