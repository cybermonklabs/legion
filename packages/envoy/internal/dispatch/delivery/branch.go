package delivery

import (
	"cmp"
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
	// BranchUnseen is the App not being able to see that branch of that repository at all:
	// exactly cannotSeeRepository — GitHub's 403 or 404 to the compare read
	// (githubapp.CheckRepositoryResponse, which makes a rate limit behind either status the
	// *githubapp.RateLimitError instead, so a rate limit is the transient kind above) and a
	// deployment holding no App key — and the hold such a read leaves on the pair.
	//
	// GitHub answers 403 or 404 for a branch it no longer holds, for a repository the
	// installation has lost, and for a commit the repository does not hold. All three are
	// honest grounds for saying that this branch does not carry this commit: a branch that is
	// gone carries nothing, a repository Dispatch may not read carries nothing Dispatch can
	// show, and a commit GitHub cannot find one side of the comparison at is on no branch it
	// could name. That is why an earlier branch answering this way lets the walk go on to the
	// next branch, as a plain "not on it" does. None of the three is a reason to believe
	// anything about a later branch, though — the branch asked about next may be one GitHub
	// answers perfectly well for — which is why it is unknown wherever it is the last word.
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

// Branches holds, across reads, each repository's default branch and what the compare reads of
// each repository-and-branch pair last did. The Verification tab refetches the results on every
// result.recorded, and a read holding an `after_merge` or `default_branch` check, or a
// `before_merge` result at a commit heading no pull request Dispatch knows, would otherwise
// spend a GET /repos/{owner}/{repo} each time, and one compare read per result commit of a
// branch the App cannot see. Its zero value is an empty cache, and the server holds one for the
// process: the answers are a repository's, not a request's, and every goroutine reading results
// shares them. What a branch holds of a commit is cached in the database instead
// (branch_commits), since that answer outlives any one process; what the compare reads of a
// pair did is not, since a refusal is a failure to learn anything rather than something learned.
// A read-only caller's read stores nothing and keeps nothing after its request: it reads what
// this holds as a writer's read does, and carries what a writer's read would write here for the
// rest of its own request alone (BranchCarry).
type Branches struct {
	mu       sync.Mutex
	known    map[string]cachedBranch
	compares map[repoBranch]compareHold
}

type repoBranch struct {
	repo   string
	branch string
}

// BranchCarry is what one read-only caller's results read carries for itself in place of what a
// writer's read writes on Branches, since that read keeps nothing after its request: the
// default branch its own read of a repository found, where a writer's read puts it in the cache,
// and the repository-and-branch pairs a compare read of its own was refused as unseen, where a
// writer's read holds them. Its later reads read them where a writer's later reads read what
// that writer's read wrote, so the two make the same GitHub calls in one request. Each method of
// Branches that reads or writes the cache or the holds takes it as carry, nil for a writer's read,
// and decides inside which of the two it reads and writes (get, put, isDefaultBranch, unseenHeld,
// markUnseen, markSeen). The request's reader makes one and drops it with the request. Its zero
// value carries nothing.
type BranchCarry struct {
	known  map[string]cachedBranch
	unseen map[repoBranch]bool
}

// compareHold's by and cause are the id and the refusal of the read last refused as unseen, which a
// read the hold answers names (EarlierReadError).
type compareHold struct {
	unseenAt   time.Time
	answeredAt time.Time
	by, cause  string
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

// cachedBranch's by and cause are the id and the error of the newest read where it failed or was
// refused, which a read the entry answers names (EarlierReadError).
type cachedBranch struct {
	branch        string
	read          RepositoryRead
	readAt        time.Time
	by, cause     string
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
// The error is the error of a read this call made that did not name the branch: GitHub's refusal
// or failure, the token mint's, a name GitHub's names do not allow, the GitHub deadline's or the
// caller's end. Where the call answered from a held read that named no branch for an error, it is
// an EarlierReadError naming that read. It is nil where the read named the branch, or where a held
// read named none for no error, as in a process with no GitHub client (branchOf).
func (c *Branches) DefaultBranchOf(
	ctx context.Context, client *githubapp.Client, repoFull string, now time.Time,
) (string, RepositoryRead, error) {
	return c.branchOf(ctx, client, nil, repoFull, now, true)
}

// ReadDefaultBranchOf is DefaultBranchOf for a read-only caller's results read, which keeps
// nothing after its request (api/results_comparison.go, comparisonReader.defaultBranchIn). It
// reads the cache and GitHub exactly as DefaultBranchOf does, a failed read asked again among
// them, and where DefaultBranchOf would put GitHub's answer in the cache it carries it in carry,
// for the rest of that request alone, which its later reads read before the cache (branchOf).
func (c *Branches) ReadDefaultBranchOf(
	ctx context.Context, client *githubapp.Client, carry *BranchCarry, repoFull string, now time.Time,
) (string, RepositoryRead, error) {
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
// of the four BranchAnswer cases.
// DefaultBranch — the empty branch — means the repository's own default branch, resolved
// through branchOf: a `default_branch` check names no branch of its own and so is measured
// against that branch whatever the work merged into, while an `after_merge` check asks about
// the branch its issue's pull request merged into and then about the default branch
// (api/results_comparison.go).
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
// that span — the read the default-branch step of the same `after_merge` walk makes anyway
// wherever the base-branch step did not carry the commit.
//
// A compare read the App is refused is BranchUnseen, and for every branch but the repository's
// own default one it holds that repository and branch for BranchCommitStaleAfter: every caller
// asking about the pair meanwhile is answered BranchUnseen without a second call (unseenHeld).
// Two pairs would otherwise cost one refused GitHub call per result commit on every read of
// the Verification tab, for as long as the issue exists: a base branch deleted when its pull
// request merged, which a repository that deletes merged branches does on every merge and
// which a compare read answers 404 for, and a repository the App can no longer read, whose
// refusal nothing else caches (githubapp.Client.RepositoryToken caches the tokens it minted,
// not the mints it was refused). Neither failure says anything about the commit, so nothing is
// written to branch_commits for it; the hold is this process's alone, and it is released as
// soon as a compare read of the pair is answered (markSeen).
//
// Nothing is held for the branch this process holds as that repository's own default branch,
// whoever named it. The rule is about the branch and not about the caller, because one branch
// reaches here under two names: DefaultBranch, which branchOf resolves, and that same name
// spelled out by an `after_merge` check whose issue merged into the trunk itself, which is the
// ordinary merge. isDefaultBranch tells the one branch from every other with no read of
// GitHub, from the name this process last resolved for the repository, and where it is that
// branch no hold is read and none is written. The same recognition is what sends the caller
// that spelled the branch out through branchOf before anything else is read, so one branch
// takes one path under either of its names.
//
// A compare read of that branch is made within BranchCommitStaleAfter of branchOf reading the
// repository and GitHub naming the branch, under either of the names it reaches here under, so
// a 403 or 404 to it is not a branch that is gone; and it is a repository the App has lost for
// no longer than that same span, after which branchOf reads again, learns nothing, and this
// answers from the stored row while it stands and BranchUnknown otherwise, before any
// compare read is spent. What is left is GitHub's third reason for those two statuses: a
// commit the repository does not hold, which a result can be recorded at — the record route
// refuses a commit only on GitHub's 422 proof that the repository does not hold it, so a
// result recorded while the App could not read the repository is recorded whatever the commit
// (api/results_linked.go, refuseUnknownCommit). One such commit must not hold the branch that every
// `default_branch` result of the repository, and every `after_merge` result of it no stored
// row answers, is measured against.
//
// Only the first compare reads of a repository can leave a hold under its default branch's own
// name: the base-branch step of an `after_merge` walk runs before anything has resolved that
// repository's default branch, so a refusal there is held under a name nothing yet recognises.
// The default-branch step of the same walk resolves the name, and by then isDefaultBranch
// recognises it, so that step neither reads the hold nor is answered from it — which is the
// whole of what this rule is for. The entry left behind is inert, and it is deleted as the
// name is recognised rather than kept for a reader that will never come.
//
// Every other failure of the compare read — a rate limit, a 5xx, a timeout, a request whose
// caller went away — is BranchUnknown and holds nothing at all, so the next read asks GitHub
// again. A hold there would make one bad second of GitHub's five minutes in which every result
// of the repository reads unknown, which is a reviewer refusing approvals over a hiccup.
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
// answers is the caller's request's answers (HeadAnswers). A merged pull request among them is its
// merge commit on its base branch, the yes a writer's store of it would have written by now
// (UpsertPullRequestHead), so it answers as that stored row would.
//
// A writer's read passes carry nil. A read-only caller passes a carry of its own (BranchCarry): the
// default branch its own read of the repository found, read before the cache, and the pairs a
// compare read of its own was refused as unseen, read before the holds. It reads the stored row,
// the repository's readability, the unseen holds and the default-branch cache exactly as a
// writer's read does, asks GitHub where a writer's read would, and answers what a writer's read
// would answer. It writes no branch_commits row, puts no default branch in the cache and holds or
// marks no pair: where a writer's read would put a default branch in the cache or hold a pair as
// unseen, its carry carries it instead, and where a writer's read marks a pair seen, it marks
// nothing.
//
// Its compare read's answer is written nowhere: the caller answers it for the rest of its request
// (api's comparisonReader.onBranch memo), where a writer's later read in the same request reads
// the row its own read wrote. Two things of the process change as they do for a writer's read,
// since neither changes an answer or a call: the GitHub client's token cache fills as its reads
// mint installation tokens (githubapp.Client.RepositoryToken), and the lapsed holds it reads are
// deleted (unseenHeld, isDefaultBranch).
//
// The error is why the answer is BranchUnknown or BranchUnseen, nil beside the other two. Where
// the read of the repository could not name its default branch, it is that read's error, this
// call's own or an EarlierReadError naming the held read it believed (errRepositoryHeld), or
// errRepositoryNotRead where neither holds an error, as in a process with no GitHub client; where
// the call then read the stored row and that read failed, the stored row's error is joined to it.
// Where a hold answered, it is errBranchHeldUnseen, as an EarlierReadError naming the refused read
// where this process holds the pair. Otherwise it is the error of the compare read, this call's or
// the prefetch's (fetched): alone where the read cannot see the repository and the answer is
// BranchUnseen (cannotSeeRepository), and joined with the stored row's read where that read failed
// where the answer is BranchUnknown.
func (c *Branches) ApplyCommitOnBranch(
	ctx context.Context, pool *store.Pool, client *githubapp.Client, answers HeadAnswers,
	carry *BranchCarry, repoFull, branch, sha string, now time.Time, fetched *BranchComparison,
) (BranchAnswer, error) {
	read := c.readCommitOnBranch(ctx, pool, client, answers, carry, repoFull, branch, sha, now, fetched)
	if carry == nil && read.asked {
		if err := writeBranchCommit(ctx, pool, repoFull, read.branch, sha, read.onBranch, now); err != nil {
			slog.Warn("dispatch: record a commit's branch answer", "repo", repoFull, "branch", read.branch, "commit", sha, "error", err)
		}
	}
	return read.answer, read.err
}

// errRepositoryNotRead is the cause of a branch answer where no read of the repository names its
// default branch and none failed or was refused, as in a process with no GitHub client, whose
// branchOf reads nothing (readCommitOnBranch). Where a read failed or was refused, its error, or
// errRepositoryHeld naming it, is the cause instead.
var errRepositoryNotRead = errors.New("no read of the repository named its default branch, and no stored answer stands")

var errRepositoryHeld = errors.New("an earlier read of the repository named no default branch, and its answer is held")

var errBranchHeldUnseen = errors.New("a compare read of the branch was refused within the span its refusal is held")

// BranchComparison is an immutable GitHub comparison, not a branch answer or cached fact.
// It changes nothing until ApplyCommitOnBranch reaches the serial read's GitHub step.
type BranchComparison struct {
	onBranch bool
	err      error
}

func (b BranchCommit) stands(now time.Time) bool {
	return b.OnBranch || now.Sub(b.CheckedAt) < BranchCommitStaleAfter
}

// PrefetchDefaultBranchCommit asks only where the serial read would ask about an already
// resolved default branch: a fresh readable repository and no fresh stored or learned answer.
// It reads state without deleting holds, filling a cache, or recording a branch answer.
// Non-default branches are never prefetched: one refused comparison can hold the whole pair.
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
	err      error
}

func (c *Branches) readCommitOnBranch(
	ctx context.Context,
	pool *store.Pool,
	client *githubapp.Client,
	answers HeadAnswers,
	carry *BranchCarry,
	repoFull, branch, sha string,
	now time.Time, fetched *BranchComparison,
) branchRead {
	read := RepositoryReadable
	var readErr error
	switch {
	case branch == DefaultBranch:
		if branch, read, readErr = c.branchOf(ctx, client, carry, repoFull, now, false); branch == "" {
			return branchRead{answer: BranchUnknown, err: cmp.Or(readErr, errRepositoryNotRead)}
		}
	case c.isDefaultBranch(carry, repoBranch{repo: repoFull, branch: branch}):
		_, read, readErr = c.branchOf(ctx, client, carry, repoFull, now, false)
	}
	stored, found, err := readBranchCommit(ctx, pool, repoFull, branch, sha)
	storedErr := err
	if err != nil {
		slog.Warn("dispatch: read a commit's branch answer", "repo", repoFull, "branch", branch, "commit", sha, "error", err)
	} else if mergeLearnedOnBranch(answers, repoFull, branch, sha) {
		stored, found = BranchCommit{OnBranch: true, CheckedAt: now}, true
	}
	if found && stored.stands(now) {
		return branchRead{answer: branchAnswerOf(stored.OnBranch)}
	}
	if read != RepositoryReadable {
		return branchRead{answer: BranchUnknown, err: errors.Join(cmp.Or(readErr, errRepositoryNotRead), storedErr)}
	}
	pair := repoBranch{repo: repoFull, branch: branch}
	holdable := !c.isDefaultBranch(carry, pair)
	if holdable {
		if refused, held := c.unseenHeld(carry, pair, now); held {
			return branchRead{answer: BranchUnseen, err: heldError(errBranchHeldUnseen, refused)}
		}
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
			return branchRead{answer: BranchUnknown, err: errors.Join(err, storedErr)}
		}
		if holdable {
			c.markUnseen(carry, pair, now, ReadIDOf(ctx), causeText(err))
		}
		return branchRead{answer: BranchUnseen, err: err}
	}
	if holdable {
		c.markSeen(carry, pair, now)
	}
	return branchRead{answer: branchAnswerOf(answer), asked: true, branch: branch, onBranch: answer}
}

func branchAnswerOf(onBranch bool) BranchAnswer {
	if onBranch {
		return BranchCarries
	}
	return BranchDoesNotCarry
}

func (c *Branches) branchOf(
	ctx context.Context, client *githubapp.Client, carry *BranchCarry, repoFull string, now time.Time, askFailed bool,
) (string, RepositoryRead, error) {
	if held, fresh := c.get(carry, repoFull, now); fresh && !(askFailed && held.read == RepositoryReadFailed) {
		if held.read == RepositoryReadable || held.cause == "" {
			return held.branch, held.read, nil
		}
		return held.branch, held.read, heldError(errRepositoryHeld, EarlierRead{By: held.by, At: held.readAt, Cause: held.cause})
	}
	var answer githubapp.RepositoryAnswer
	read := RepositoryUnseen
	var readErr error
	if client != nil {
		named, err := readRepository(ctx, client, repoFull)
		switch {
		case err == nil:
			answer, read = named, RepositoryReadable
		case !cannotSeeRepository(err):
			slog.Warn("dispatch: read the default branch of a repository", "repo", repoFull, "error", err)
			read, readErr = RepositoryReadFailed, err
		default:
			readErr = err
		}
	}
	var by string
	if readErr != nil {
		by = ReadIDOf(ctx)
	}
	return c.put(carry, repoFull, answer, read, now, by, causeText(readErr)), read, readErr
}

func heldError(err error, read EarlierRead) error {
	if read.Cause == "" {
		return err
	}
	return &EarlierReadError{Err: err, Read: read}
}

func (c *Branches) get(carry *BranchCarry, repo string, now time.Time) (cachedBranch, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	held, found := c.heldLocked(carry, repo)
	if !found || now.Sub(held.readAt) >= BranchCommitStaleAfter {
		return cachedBranch{}, false
	}
	return held, true
}

func (c *Branches) put(carry *BranchCarry, repo string, answer githubapp.RepositoryAnswer, read RepositoryRead, now time.Time, by, cause string) string {
	c.mu.Lock()
	defer c.mu.Unlock()
	held, _ := c.heldLocked(carry, repo)
	held.readAt, held.read, held.by, held.cause = now, read, by, cause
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

func (c *Branches) isDefaultBranch(carry *BranchCarry, pair repoBranch) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if held, _ := c.heldLocked(carry, pair.repo); held.branch != pair.branch {
		return false
	}
	delete(c.compares, pair)
	return true
}

func (c *Branches) unseenHeld(carry *BranchCarry, pair repoBranch, now time.Time) (EarlierRead, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if carry != nil && carry.unseen[pair] {
		return EarlierRead{}, true
	}
	held, found := c.compares[pair]
	if !found {
		return EarlierRead{}, false
	}
	if now.Sub(held.unseenAt) < BranchCommitStaleAfter {
		return EarlierRead{By: held.by, At: held.unseenAt, Cause: held.cause}, true
	}
	if now.Sub(held.answeredAt) >= BranchCommitStaleAfter {
		delete(c.compares, pair)
	}
	return EarlierRead{}, false
}

func (c *Branches) markUnseen(carry *BranchCarry, pair repoBranch, readAt time.Time, by, cause string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.compares[pair].answeredAt.After(readAt) {
		return
	}
	if carry != nil {
		if carry.unseen == nil {
			carry.unseen = map[repoBranch]bool{}
		}
		carry.unseen[pair] = true
		return
	}
	if c.compares == nil {
		c.compares = map[repoBranch]compareHold{}
	}
	held := c.compares[pair]
	held.unseenAt, held.by, held.cause = readAt, by, cause
	c.compares[pair] = held
}

func (c *Branches) markSeen(carry *BranchCarry, pair repoBranch, readAt time.Time) {
	if carry != nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.compares == nil {
		c.compares = map[repoBranch]compareHold{}
	}
	held := c.compares[pair]
	held.unseenAt = time.Time{}
	if readAt.After(held.answeredAt) {
		held.answeredAt = readAt
	}
	c.compares[pair] = held
}

func cannotSeeRepository(err error) bool {
	return RepositoryUnreadable(err) || errors.Is(err, githubapp.ErrNoAppKey)
}

// readBranchCommit reads each row once on a context that carries a ReadScope, and again only after
// a write of the row under that context (writeBranchCommit). A read that fails is kept by nothing.
func readBranchCommit(ctx context.Context, pool *store.Pool, repoFull, branch, sha string) (BranchCommit, bool, error) {
	scope, key := readScopeOf(ctx), branchCommitKeyOf(repoFull, branch, sha)
	if read, held := scope.branchCommit(key); held {
		return read.answer, read.found, nil
	}
	var answer BranchCommit
	err := pool.QueryRow(ctx, `
		select on_branch, checked_at from branch_commits
		where repo = lower($1) and branch = $2 and sha = $3
	`, repoFull, branch, sha).Scan(&answer.OnBranch, &answer.CheckedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		scope.keepBranchCommit(key, branchCommitRead{})
		return BranchCommit{}, false, nil
	}
	if err != nil {
		return BranchCommit{}, false, fmt.Errorf("read whether %s@%s is on %s: %w", repoFull, sha, branch, err)
	}
	scope.keepBranchCommit(key, branchCommitRead{answer: answer, found: true})
	return answer, true, nil
}

// writeBranchCommit drops the row's key from the read ctx carries (ReadScope), so that read reads
// the row again rather than the answer it held before the write.
func writeBranchCommit(ctx context.Context, db refs.Execer, repoFull, branch, sha string, onBranch bool, now time.Time) error {
	_, err := db.Exec(ctx, `
		insert into branch_commits (repo, branch, sha, on_branch, checked_at)
		values (lower($1), $2, $3, $4, $5)
		on conflict (repo, branch, sha) do update set on_branch = excluded.on_branch, checked_at = excluded.checked_at
	`, repoFull, branch, sha, onBranch, now)
	readScopeOf(ctx).forgetBranchCommit(branchCommitKeyOf(repoFull, branch, sha))
	if err != nil {
		return fmt.Errorf("record whether %s@%s is on %s: %w", repoFull, sha, branch, err)
	}
	return nil
}

func repositoryRead(ctx context.Context, client *githubapp.Client, repoFull string) (owner, repo, token string, err error) {
	owner, repo, err = refs.SplitGitHubRepo(repoFull)
	if err != nil {
		return "", "", "", err
	}
	token, err = mintToken(ctx, client, owner, repo)
	if err != nil {
		return "", "", "", fmt.Errorf("%w for %s: %w", ErrTokenMint, repoFull, err)
	}
	return owner, repo, token, nil
}

func mintToken(ctx context.Context, client *githubapp.Client, owner, repo string) (string, error) {
	call, done := GitHubCall(ctx)
	token, err := client.RepositoryToken(call, owner, repo)
	return token, done(err)
}

// ErrTokenMint is repositoryRead's failure to mint the installation token a read of a repository
// is made with (githubapp.Client.RepositoryToken: its installation lookup and the mint), wrapped
// around the mint's own error, so the read that failed is the mint and not the repository's.
var ErrTokenMint = errors.New("mint installation token")

func readRepository(ctx context.Context, client *githubapp.Client, repoFull string) (githubapp.RepositoryAnswer, error) {
	owner, repo, token, err := repositoryRead(ctx, client, repoFull)
	if err != nil {
		return githubapp.RepositoryAnswer{}, err
	}
	return askGitHub(ctx, func(call context.Context) (githubapp.RepositoryAnswer, error) {
		return client.Repository(call, token, owner, repo)
	})
}

func askGitHubCommitOnBranch(ctx context.Context, client *githubapp.Client, repoFull, branch, sha string) (bool, error) {
	owner, repo, token, err := repositoryRead(ctx, client, repoFull)
	if err != nil {
		return false, err
	}
	return askGitHub(ctx, func(call context.Context) (bool, error) {
		return client.CommitOnBranch(call, token, owner, repo, branch, sha)
	})
}
