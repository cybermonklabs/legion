package delivery

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// DefaultBranch is the branch argument that means "the repository's own default branch, which
// delivery resolves": a caller holding no branch name of its own passes it, and
// ApplyCommitOnBranch resolves the repository's own name through branchOf before it reads or
// writes anything under it. It is a named constant rather than a bare empty string at each call
// site because the empty string is what more than one answer about a branch is spelled with —
// the base branch of an issue Dispatch holds no merge of is the other
// (api/results_comparison.go), and it means "no branch to measure against" rather than this — so
// a caller that passed one for the other would fall back to the default branch with no error
// and no failing type.
const DefaultBranch = ""

// BranchAnswer is what Dispatch could say about one commit of one branch: the whole of what
// ApplyCommitOnBranch returns, and the whole of what a caller placing a result's commit has to
// go on. The four cases are kept apart because each is a different thing to do: two say
// something about the commit, one says something about the branch and nothing about the
// commit, and one says nothing at all. A reader that folded the last two into "not on it"
// would turn a GitHub hiccup into a verdict about the work, which is the one thing the
// results read may not do (api/results_comparison.go, onNamedBranch).
type BranchAnswer int

const (
	// BranchUnknown is Dispatch not being able to say anything: a compare read refused by a
	// rate limit, a 5xx, a timeout or a cancelled request; a repository whose own read failed,
	// for any of those reasons or because the App cannot see it, where the caller asked of the
	// repository's own default branch and the stored rows answered nothing, whether it named no
	// branch or spelled that branch out (isDefaultBranch); and, for a caller that names no
	// branch, a repository whose default branch no read of this process ever named, which a
	// deployment holding no App key makes of every repository. Wherever this is the last word
	// the result's commit is unknown, and wherever it is any word at all no later branch's
	// "not on it" may place that commit elsewhere: a fault of Dispatch's or a hiccup of
	// GitHub's must not make a reviewer refuse an approval.
	BranchUnknown BranchAnswer = iota
	BranchCarries
	BranchDoesNotCarry
	// BranchUnseen is a refused comparison (cannotSeeRepository), not a membership answer.
	// GitHub can answer 403 or 404 for a missing branch or commit, or when the App cannot
	// see the repository. A rate limit reported with either status is BranchUnknown instead
	// (githubapp.CheckRepositoryResponse).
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

type BranchCommit struct {
	OnBranch  bool
	CheckedAt time.Time
}

// BranchCommitStaleAfter is how long a "no" is believed: a commit a branch does not carry today
// is one a merge may put on it in a minute. A "yes" is kept for good, on every branch and not
// the default branch alone, because a rewrite of a branch does not undo that the work reached
// it, which is the whole of what a result at that commit claims. A force-push that drops the
// commit afterwards leaves a yes standing that a fresh read would deny, and that is the
// accepted cost of not spending one GitHub compare read per result commit on every read of the
// Verification tab: the tab refetches an issue's results on every result.recorded, and a
// branch is rewritten far more rarely than its results are read. A repository's default branch,
// and the answer that the App cannot see the repository, are believed for the same span; a read
// of the repository that failed holds no later read of the repository off GitHub (branchOf).
const BranchCommitStaleAfter = 5 * time.Minute

// Branches caches each repository's default branch and the result of the metadata read.
// The server shares one cache across requests; its zero value is ready to use. Membership
// answers are stored separately in branch_commits. Read-only callers can read the cache,
// but keep new metadata in their own BranchCarry instead of changing it.
type Branches struct {
	mu    sync.Mutex
	known map[string]cachedBranch
}

// BranchCarry keeps repository metadata learned by one read-only request. Its entries take
// precedence over the process cache for the rest of that request. A writer passes nil and
// updates the process cache instead.
type BranchCarry struct {
	known map[string]cachedBranch
}

// RepositoryRead is what the newest read of a repository's default branch said of Dispatch's
// access to the repository (DefaultBranchOf). The three are kept apart because each is a
// different thing for a results read to do. A repository the App cannot see is an answer about
// the App's grant, which no retry changes until someone gives the App the repository, and the
// results read names it repository_unreadable. A read that failed says nothing about the
// repository, so the results read takes it for a read of its own that failed, read_failed, and
// the next read asks again (api/results_comparison.go, comparisonReader.defaultBranchIn).
type RepositoryRead int

const (
	// RepositoryUnseen is the App not seeing the repository, exactly cannotSeeRepository (the App
	// installed on no repository covering it, its token refused it, or the deployment holding no
	// App key), and a process holding no GitHub client, which can ask nothing.
	RepositoryUnseen RepositoryRead = iota
	// RepositoryReadable is GitHub naming the repository's default branch.
	RepositoryReadable
	// RepositoryReadFailed is the read failing for any other reason: a 5xx, a rate limit, a
	// timeout, a transport failure, an answer naming no default branch or a request that ended.
	RepositoryReadFailed
)

func (r RepositoryRead) String() string {
	switch r {
	case RepositoryReadable:
		return "readable"
	case RepositoryReadFailed:
		return "read failed"
	default:
		return "unseen"
	}
}

// cachedBranch is what this process last learned about one repository's default branch: the
// newest name GitHub gave for it, what the newest read said of Dispatch's access to the
// repository, and when that read was made. A read that cannot name the branch holds the name it
// already had rather than replacing it with nothing: the name is what a stored answer in
// branch_commits is keyed under, so keeping it lets a commit Dispatch has already answered for
// go on answering while the App cannot be read (ApplyCommitOnBranch), which is what it did
// before an answer was keyed by a branch at all. The entry is held as long as any other answer,
// so a repository the App cannot see is not asked about on every read; a read that failed is
// believed by the branch steps of a read while it is fresh, the read that met it among them, and
// never by a later read of the repository (branchOf).
//
// It also keeps what the newest read that named the branch said of the repository, kept across
// a read that could not name it as the name is (RepositoryFacts): whether it is a fork (fork) and
// whether GitHub named it otherwise than the name read (renamed).
type cachedBranch struct {
	branch        string
	read          RepositoryRead
	readAt        time.Time
	fork, renamed bool
}

// DefaultBranchOf is the default branch this process last resolved for repoFull, and what the
// newest read of the repository said of Dispatch's access to it. The results read names that
// branch among the branches a check compares its results with, so it needs the name and not
// only the access (api/results_comparison.go). The name is "" where no read of this process ever
// named one, which a deployment holding no App key makes of every repository; such a read
// answers RepositoryUnseen as well.
//
// RepositoryReadable is the App having answered that repository's default branch within
// BranchCommitStaleAfter of now. Reading the default branch is the one read that says whether
// Dispatch can see the repository at all, whatever branch a caller goes on to ask about
// (branchOf). RepositoryUnseen is a repository the App is not installed on, one its token is
// refused, and a deployment holding no App key: Dispatch cannot see the repository, which is no
// answer about the work rather than a verdict about it. RepositoryReadFailed is a read that
// failed for any other reason, which says nothing about the repository either.
//
// It is the read of a repository a results read makes before it asks about any branch of it
// (api's comparisonReader.defaultBranchIn), so where the newest read failed it asks GitHub again
// however fresh that failure is: a failure is believed by the branch steps of a read while it is
// fresh, the read that met it among them (branchOf), and the next read asks the repository again.
func (c *Branches) DefaultBranchOf(
	ctx context.Context, client *githubapp.Client, repoFull string, now time.Time,
) (string, RepositoryRead) {
	return c.branchOf(ctx, client, nil, repoFull, now, true)
}

// ReadDefaultBranchOf is DefaultBranchOf for a read-only caller's results read, which keeps
// nothing after its request (api/results_comparison.go, comparisonReader.defaultBranchIn). It
// reads the cache and GitHub exactly as DefaultBranchOf does, a failed read asked again among
// them, and where DefaultBranchOf would put GitHub's answer in the cache it carries it in carry,
// for the rest of that request alone, which its later reads read before the cache (branchOf).
func (c *Branches) ReadDefaultBranchOf(
	ctx context.Context, client *githubapp.Client, carry *BranchCarry, repoFull string, now time.Time,
) (string, RepositoryRead) {
	return c.branchOf(ctx, client, carry, repoFull, now, true)
}

// RepositoryFacts is what the newest read of a repository that named its default branch found:
// whether the repository is a fork, and whether GitHub named it otherwise than the name read,
// compared without case (Renamed). A repository no read in this process named the branch of has
// neither.
type RepositoryFacts struct {
	Fork, Renamed bool
}

// RepositoryFacts is what DefaultBranchOf or ReadDefaultBranchOf put for repoFull
// (RepositoryFacts), read without asking GitHub: carry's entry where carry holds one, as branchOf
// reads it, and else this process's. carry is a read-only read's, and nil for a writer's.
func (c *Branches) RepositoryFacts(carry *BranchCarry, repoFull string) RepositoryFacts {
	c.mu.Lock()
	defer c.mu.Unlock()
	held, _ := c.heldLocked(carry, repoFull)
	return RepositoryFacts{Fork: held.fork, Renamed: held.renamed}
}

// ApplyCommitOnBranch answers what Dispatch can say about branch of repoFull carrying sha: one
// of the four BranchAnswer cases, which is the whole of what the results read has to go on.
// DefaultBranch (the empty branch argument) asks branchOf to resolve the default branch named
// by GitHub. Callers can also pass an explicit branch name.
//
// What branch_commits holds for that repository, branch and commit answers first while it still
// stands — a yes for good, a no for BranchCommitStaleAfter — and GitHub is read against the
// resolved branch, and its answer written back under it, otherwise. A caller that names any
// branch but the repository's own default spends no GET /repos/{owner}/{repo}, and the stored
// row is read before any call to GitHub, so such a branch Dispatch has already answered for
// costs nothing at all. The repository's own default branch is resolved through branchOf for
// the caller that spells it out as it is for the caller that names none, since the two ask the
// same question of the same branch; that resolve is this process's own and is held for
// BranchCommitStaleAfter, so it costs at most one GET /repos/{owner}/{repo} a repository in
// that span.
//
// A refused comparison answers BranchUnseen. A rate limit, server error, timeout, or cancelled
// comparison answers BranchUnknown. Neither is stored as a membership answer.
//
// A caller of that branch, of a repository the App cannot read just now, is answered from the
// stored row alone: the caller that names no branch under the last default branch this process
// resolved for that repository (branchOf's name), and the caller that spells that same name
// out under the name it passed. A row is keyed by a branch, so the name has to come from
// somewhere before the cache can be asked at all, and without this the first unreadable moment
// would turn every `default_branch` result, and every `after_merge` result of an issue Dispatch
// holds no merge of, from `at_basis` to `unknown` for BranchCommitStaleAfter — even where the
// permanent yes is stored. A default branch renamed while the App cannot be read leaves that
// answer under the old name, which is the same staleness the retention rule already accepts of
// a yes. Where this process has resolved no name for the repository at all, a caller that names
// none has nothing to ask the cache about and the answer is BranchUnknown, while a caller that
// names a branch is recognised as naming no default branch and spends the compare read it
// always did.
//
// It is readCommitOnBranch, which reads all of the above and writes no branch_commits row, then,
// for a writer's read, the write of the answer a compare read earned to branch_commits; a rate
// limit GitHub answers a compare read with is recorded for every caller
// (githubapp.Client.recordRESTLimit).
//
// fetched is the compare read PrefetchDefaultBranchCommit made ahead of this read, nil for none.
// It answers in place of the compare read only where this read reaches its GitHub step with its
// context not yet ended; every exit before that step discards it without a write or a cache
// change.
//
// A writer passes carry nil. A read-only caller records newly learned repository metadata
// in carry rather than updating the process cache. It also passes answers (HeadAnswers),
// where a merge it learned supplies the same membership answer as the row a writer would
// have stored (UpsertPullRequestHead).
//
// Its compare read's answer is written nowhere: the caller answers it for the rest of its request
// (api's comparisonReader.onBranch memo), where a writer's later read in the same request reads
// the row its own read wrote. The GitHub client's token cache fills for either caller as
// its reads mint installation tokens (githubapp.Client.RepositoryToken).
func (c *Branches) ApplyCommitOnBranch(
	ctx context.Context, pool *store.Pool, client *githubapp.Client, answers HeadAnswers,
	carry *BranchCarry, repoFull, branch, sha string, now time.Time, fetched *BranchComparison,
) BranchAnswer {
	read := c.readCommitOnBranch(ctx, pool, client, answers, carry, repoFull, branch, sha, now, fetched)
	if carry == nil && read.asked {
		if err := writeBranchCommit(ctx, pool, repoFull, read.branch, sha, read.onBranch, now); err != nil {
			slog.Warn("dispatch: record a commit's branch answer", "repo", repoFull, "branch", read.branch, "commit", sha, "error", err)
		}
	}
	return read.answer
}

// BranchComparison is an immutable GitHub comparison, not a branch answer or cached fact.
// It changes nothing until ApplyCommitOnBranch reaches the serial read's GitHub step.
type BranchComparison struct {
	onBranch bool
	err      error
}

// stands says whether a stored branch answer is still believed: a yes forever, a no until
// BranchCommitStaleAfter has passed.
func (b BranchCommit) stands(now time.Time) bool {
	return b.OnBranch || now.Sub(b.CheckedAt) < BranchCommitStaleAfter
}

// PrefetchDefaultBranchCommit asks only where the serial read would ask about an already
// resolved default branch: a fresh readable repository and no fresh stored or learned answer.
// It does not update the default-branch cache or record a branch answer.
func (c *Branches) PrefetchDefaultBranchCommit(
	ctx context.Context, pool *store.Pool, client *githubapp.Client, answers HeadAnswers,
	carry *BranchCarry, repoFull, branch, sha string, now time.Time,
) *BranchComparison {
	held, fresh := c.get(carry, repoFull, now)
	if !fresh || held.read != RepositoryReadable || held.branch != branch {
		return nil
	}
	stored, found, err := readBranchCommit(ctx, pool, repoFull, branch, sha)
	if err != nil || mergeLearnedOnBranch(answers, repoFull, branch, sha) ||
		found && stored.stands(now) || ctx.Err() != nil {
		return nil
	}
	onBranch, err := askGitHubCommitOnBranch(ctx, client, repoFull, branch, sha)
	return &BranchComparison{onBranch: onBranch, err: err}
}

type branchRead struct {
	answer   BranchAnswer
	asked    bool
	branch   string
	onBranch bool
}

// readCommitOnBranch is the whole of ApplyCommitOnBranch but its write, as that doc comment
// gives it. A writer's read passes no answers and carry nil, and a read-only read its request's
// own: a read-only read reads a merge its request learned as that merge's yes at the one place a
// writer's read reads its row, so both meet the exits after it on the same row, and it reads and
// writes what it carries where a writer's read reads and writes this process's cache.
func (c *Branches) readCommitOnBranch(
	ctx context.Context,
	pool *store.Pool,
	client *githubapp.Client,
	answers HeadAnswers,
	carry *BranchCarry,
	repoFull, branch, sha string,
	now time.Time, fetched *BranchComparison,
) branchRead {
	// read is what the newest read of the repository said, which the two callers of the
	// repository's own default branch ask for: the one naming no branch, which branchOf names
	// that branch for as well, and the one spelling the branch out, which asks the same question
	// of the same branch and so is gated on the same read. A caller naming any other branch has
	// asked nothing of the repository, so the compare read below is what finds out. A results
	// read asks this after its own read of the repository (DefaultBranchOf), so a failure that
	// read met is believed here and the repository is not asked twice (branchOf).
	read := RepositoryReadable
	switch {
	case branch == DefaultBranch:
		if branch, read = c.branchOf(ctx, client, carry, repoFull, now, false); branch == "" {
			return branchRead{answer: BranchUnknown}
		}
	case c.isDefaultBranch(carry, repoFull, branch):
		// The caller's own name stands: branchOf is read here for whether the repository can
		// be read at all, and a default branch renamed away from this one since leaves it an
		// ordinary named branch rather than quietly measuring against another branch.
		_, read = c.branchOf(ctx, client, carry, repoFull, now, false)
	}
	stored, found, err := readBranchCommit(ctx, pool, repoFull, branch, sha)
	if err != nil {
		slog.Warn("dispatch: read a commit's branch answer", "repo", repoFull, "branch", branch, "commit", sha, "error", err)
	} else if mergeLearnedOnBranch(answers, repoFull, branch, sha) {
		// A merge the request learned and stored nowhere: the row a writer's read would have
		// stored for it by now holds a yes, written over whatever the row held before.
		stored, found = BranchCommit{OnBranch: true, CheckedAt: now}, true
	}
	if found && stored.stands(now) {
		return branchRead{answer: branchAnswerOf(stored.OnBranch)}
	}
	if read != RepositoryReadable {
		// The repository metadata read failed, and there was no stored membership answer.
		// No comparison was attempted, so the answer is BranchUnknown rather than BranchUnseen.
		// DefaultBranchOf tells the caller whether the App could not see the repository.
		return branchRead{answer: BranchUnknown}
	}
	var answer bool
	if fetched != nil && ctx.Err() == nil {
		answer, err = fetched.onBranch, fetched.err
	} else {
		answer, err = askGitHubCommitOnBranch(ctx, client, repoFull, branch, sha)
	}
	if err != nil {
		if !cannotSeeRepository(err) {
			slog.Warn("dispatch: ask whether a commit is on a branch", "repo", repoFull, "branch", branch, "commit", sha, "error", err)
			return branchRead{answer: BranchUnknown}
		}
		return branchRead{answer: BranchUnseen}
	}
	return branchRead{answer: branchAnswerOf(answer), asked: true, branch: branch, onBranch: answer}
}

// branchAnswerOf is GitHub's yes or no about a commit, read or stored, as the answer a caller is
// given.
func branchAnswerOf(onBranch bool) BranchAnswer {
	if onBranch {
		return BranchCarries
	}
	return BranchDoesNotCarry
}

// branchOf is the default branch this process holds for repoFull and what the newest read of it
// said of Dispatch's access to the repository (RepositoryRead). The name is the newest GitHub
// gave, kept across a read that could not name it and "" where no read ever named one
// (cachedBranch); each answer is held for BranchCommitStaleAfter.
//
// branchOf answers the two together because a caller needs both. The results read names the
// branch it compared against, and asks what the newest read said (DefaultBranchOf), which is the
// whole of what "can Dispatch see this repository" means. ApplyCommitOnBranch wants the name
// even when the newest read could not name it, since a branch_commits row is keyed by a branch
// and the name has to come from somewhere before that row can be asked for at all.
//
// A read that failed is held as any other answer is, and askFailed says whether it is asked
// again rather than believed. A read's own read of the repository asks it again
// (DefaultBranchOf, ReadDefaultBranchOf), and the steps after it believe it (readCommitOnBranch):
// a results read reads the repository before it asks about any branch of it
// (api/results_comparison.go, comparisonReader.defaultBranchIn), so it asks the repository once,
// and the failure it met holds no later read of the repository off GitHub. A writer's failure is
// in the process's cache, so the branch steps of another writer's read made while it is fresh
// believe it too, and answer unknown rather than ask GitHub.
//
// carry is a read-only read's (ReadDefaultBranchOf, ApplyCommitOnBranch), and nil for a
// writer's: what it carries for the repository is read before what this process holds, and what
// GitHub answers is carried in it in place of the cache, so the read-only read's later steps read
// its own read where a writer's later steps read the entry the writer's read put.
func (c *Branches) branchOf(
	ctx context.Context, client *githubapp.Client, carry *BranchCarry, repoFull string, now time.Time, askFailed bool,
) (string, RepositoryRead) {
	if held, fresh := c.get(carry, repoFull, now); fresh && !(askFailed && held.read == RepositoryReadFailed) {
		return held.branch, held.read
	}
	var answer githubapp.RepositoryAnswer
	read := RepositoryUnseen
	if client != nil {
		named, err := readRepository(ctx, client, repoFull)
		switch {
		case err == nil:
			answer, read = named, RepositoryReadable
		case !cannotSeeRepository(err):
			slog.Warn("dispatch: read the default branch of a repository", "repo", repoFull, "error", err)
			read = RepositoryReadFailed
		}
	}
	return c.put(carry, repoFull, answer, read, now), read
}

// get is what this process holds about repo's default branch, exactly as put left it, and
// whether that answer still stands at now: carry's entry where carry holds one (heldLocked).
func (c *Branches) get(carry *BranchCarry, repo string, now time.Time) (cachedBranch, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	held, found := c.heldLocked(carry, repo)
	if !found || now.Sub(held.readAt) >= BranchCommitStaleAfter {
		return cachedBranch{}, false
	}
	return held, true
}

// put records what GitHub said about repo at now, answer and read, and answers the name held
// afterwards. A read that could not name the branch leaves the name and the repository's facts
// standing, for the reason cachedBranch gives. A read-only read's answer is recorded in carry, on
// what heldLocked finds, and this process's cache is left as it was.
func (c *Branches) put(carry *BranchCarry, repo string, answer githubapp.RepositoryAnswer, read RepositoryRead, now time.Time) string {
	c.mu.Lock()
	defer c.mu.Unlock()
	held, _ := c.heldLocked(carry, repo)
	held.readAt = now
	held.read = read
	if answer.DefaultBranch != "" {
		held.branch = answer.DefaultBranch
		held.fork = answer.Fork
		held.renamed = answer.FullName == "" || !strings.EqualFold(answer.FullName, repo)
	}
	if carry != nil {
		if carry.known == nil {
			carry.known = map[string]cachedBranch{}
		}
		carry.known[repo] = held
		return held.branch
	}
	if c.known == nil {
		c.known = map[string]cachedBranch{}
	}
	c.known[repo] = held
	return held.branch
}

func (c *Branches) heldLocked(carry *BranchCarry, repo string) (cachedBranch, bool) {
	if carry != nil {
		if held, found := carry.known[repo]; found {
			return held, true
		}
	}
	held, found := c.known[repo]
	return held, found
}

// isDefaultBranch recognizes an explicitly named default branch so it goes through branchOf,
// even if the metadata that named it is stale. A request's own metadata takes precedence
// over the shared cache.
func (c *Branches) isDefaultBranch(carry *BranchCarry, repo, branch string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	held, _ := c.heldLocked(carry, repo)
	return held.branch == branch
}

// cannotSeeRepository is RepositoryUnreadable — the App is installed on no repository covering
// this one, or its token is refused it — and the deployment holding no App key at all. Each
// means Dispatch cannot see the repository, which is an answer rather than a fault worth
// logging; RepositoryUnreadable alone is the reconcile's rule for a row it stamps instead of
// warning about, and a deployment with no key has no rows to stamp.
func cannotSeeRepository(err error) bool {
	return RepositoryUnreadable(err) || errors.Is(err, githubapp.ErrNoAppKey)
}

// readBranchCommit is what branch_commits holds for one commit of one branch, and whether it
// holds anything at all.
//
// The row is keyed by the lowercased repository, here and in writeBranchCommit, which are the
// only two statements over this table: a third added later keys it the same way or it reads
// and writes rows nobody else can find. One repository reaches the table under two spellings.
// A merge's seed carries GitHub's own (`Acme/Widgets`), while the results read asks
// under the lowercased name an issue's own repository and a project's default repository are
// stored under (refs.ExternalRepo, through comparisonReader.repositoryOf), so a table holding
// both spellings would place every `after_merge` result of a repository whose owner writes their
// name with capitals at another commit for good — the squash-merged, branch-deleted case the seed
// exists for above all (UpsertPullRequestHead).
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
func readBranchCommit(ctx context.Context, pool *store.Pool, repoFull, branch, sha string) (BranchCommit, bool, error) {
	var answer BranchCommit
	err := pool.QueryRow(ctx, `
		select on_branch, checked_at from branch_commits
		where repo = lower($1) and branch = $2 and sha = $3
	`, repoFull, branch, sha).Scan(&answer.OnBranch, &answer.CheckedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return BranchCommit{}, false, nil
	}
	if err != nil {
		return BranchCommit{}, false, fmt.Errorf("read whether %s@%s is on %s: %w", repoFull, sha, branch, err)
	}
	return answer, true, nil
}

// writeBranchCommit records GitHub's answer about one commit of one branch, under the
// lowercased repository readBranchCommit reads by: the one key this table has, and the reason
// it has one, are that comment's.
//
// It takes a refs.Execer rather than the pool, so the same statement runs on the pool for a
// compare read's answer (ApplyCommitOnBranch) and inside a transaction for a merge's permanent yes,
// which commits with the head row it was learned from or not at all (UpsertPullRequestHead).
func writeBranchCommit(ctx context.Context, db refs.Execer, repoFull, branch, sha string, onBranch bool, now time.Time) error {
	_, err := db.Exec(ctx, `
		insert into branch_commits (repo, branch, sha, on_branch, checked_at)
		values (lower($1), $2, $3, $4, $5)
		on conflict (repo, branch, sha) do update set on_branch = excluded.on_branch, checked_at = excluded.checked_at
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

// readRepository is what GitHub answers of repoFull (githubapp.Client.Repository), read through
// the App: its default branch, and its current name and fork flag beside it.
func readRepository(ctx context.Context, client *githubapp.Client, repoFull string) (githubapp.RepositoryAnswer, error) {
	owner, repo, token, err := repositoryRead(ctx, client, repoFull)
	if err != nil {
		return githubapp.RepositoryAnswer{}, err
	}
	return client.Repository(ctx, token, owner, repo)
}

// askGitHubCommitOnBranch asks the App whether sha is on branch of repoFull. It is the read
// ApplyCommitOnBranch makes when nothing stored answers, and PrefetchDefaultBranchCommit makes
// ahead of it, named for the call it spends so it cannot be mistaken for ApplyCommitOnBranch.
func askGitHubCommitOnBranch(ctx context.Context, client *githubapp.Client, repoFull, branch, sha string) (bool, error) {
	owner, repo, token, err := repositoryRead(ctx, client, repoFull)
	if err != nil {
		return false, err
	}
	return client.CommitOnBranch(ctx, token, owner, repo, branch, sha)
}
