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

// compareHold is what the compare reads of one repository-and-branch pair last did: when one
// was last refused as unseen, which holds the pair for BranchCommitStaleAfter, with the id of the
// read refused and its refusal, which a read the hold answers names (EarlierReadError), and when
// one was last answered, which a hold arriving late loses to.
//
// Both moments are kept because a read that is slow to fail would otherwise hold a pair a
// faster read has since been answered about. The failing read passes the moment it began, and a
// hold is recorded only where no answer has been recorded since (markUnseen); an answer is
// recorded for every pair that may be held and not only for a pair under a hold, since a read
// that recorded nothing could beat nothing.
//
// So the map holds one entry per repository-and-branch pair this process has made a compare
// read about and may hold: the repositories whose results are read, times the branches their
// issues merged into, less each repository's own default branch, which no refusal holds under
// any of the names it reaches here under (ApplyCommitOnBranch, isDefaultBranch). An entry read
// once nothing about it still stands is deleted there and then (unseenHeld), and so is the one
// entry a default branch can leave — written under its own name before this process had resolved
// that name, and deleted the moment the name is recognised (isDefaultBranch); an entry whose
// pair nothing asks about again lingers for the life of the process, as known's entry for a
// repository does.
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

// cachedBranch is what this process last learned about one repository's default branch: the
// newest name GitHub gave for it, what the newest read said of Dispatch's access to the
// repository, when that read was made, and the read's id and error where it failed or was
// refused, which a read the entry answers names (EarlierReadError). A read that cannot name the
// branch holds the name it already had rather than replacing it with nothing: the name is what a
// stored answer in branch_commits is keyed under, so keeping it lets a commit Dispatch has already
// answered for go on answering while the App cannot be read (ApplyCommitOnBranch). The entry is
// held as long as any other answer, so a repository the App cannot see is not asked about on every
// read; a read that failed is believed by the branch steps of a read while it is fresh, the read
// that met it among them, and never by a later read of the repository (branchOf).
//
// It also keeps what the newest read that named the branch said of the repository, kept across
// a read that could not name it as the name is (RepositoryFacts): whether it is a fork (fork) and
// whether GitHub named it otherwise than the name read (renamed).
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
// of the four BranchAnswer cases, which is the whole of what the results read has to go on.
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
// A writer's read passes carry nil. A read-only caller's results read, which stores nothing and
// keeps nothing after its request (api/results_comparison.go, comparisonReader.onBranch), passes
// a carry of its own. It reads the stored row, the repository's readability, the unseen holds
// and the default-branch cache exactly as a writer's read does, asks GitHub where a writer's
// read would, and answers what a writer's read would answer. It writes no branch_commits row,
// puts no default branch in the cache and holds or marks no pair:
//
//   - answers is what that caller's request learned from GitHub and stored nowhere (HeadAnswers).
//     A merged pull request among them is its merge commit on its base branch, the yes a writer's
//     store of it would have written by now (UpsertPullRequestHead), so it answers as that stored
//     row would. A writer's read, which has stored what its request learned, passes none.
//   - carry is what that request carries for itself (BranchCarry): the default branch its own read
//     of the repository found, read before the cache, and the pairs a compare read of its own was
//     refused as unseen, read before the holds. Where a writer's read would put a default branch
//     in the cache or hold a pair as unseen, this carries it instead, and where a writer's read
//     marks a pair seen, this marks nothing.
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
// the prefetch's (fetched): GitHub's refusal alone, and any other failure (GitHub's, the token
// mint's, a name GitHub's names do not allow, the GitHub deadline's or the caller's end) joined
// with the stored row's read where that read failed. The results read names it as the cause of a
// result it leaves not known.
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

// errRepositoryHeld is the cause of an answer about a repository that an earlier read's answer,
// held for BranchCommitStaleAfter, gave where that read named no default branch (branchOf).
var errRepositoryHeld = errors.New("an earlier read of the repository named no default branch, and its answer is held")

// errBranchHeldUnseen is the cause of a branch answer a hold answered (unseenHeld): a compare read
// of the branch made within BranchCommitStaleAfter was refused.
var errBranchHeldUnseen = errors.New("a compare read of the branch was refused within the span its refusal is held")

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
	// err is why answer is BranchUnknown or BranchUnseen (ApplyCommitOnBranch).
	err error
}

// readCommitOnBranch is the whole of ApplyCommitOnBranch but its write, as that doc comment
// gives it. A writer's read passes no answers and carry nil, and a read-only read its request's
// own: a read-only read reads a merge its request learned as that merge's yes at the one place a
// writer's read reads its row, so both meet the exits after it on the same row, and it reads and
// writes what it carries where a writer's read reads and writes this process's cache and holds.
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
	var readErr error
	switch {
	case branch == DefaultBranch:
		if branch, read, readErr = c.branchOf(ctx, client, carry, repoFull, now, false); branch == "" {
			return branchRead{answer: BranchUnknown, err: cmp.Or(readErr, errRepositoryNotRead)}
		}
	case c.isDefaultBranch(carry, repoBranch{repo: repoFull, branch: branch}):
		// The caller's own name stands: branchOf is read here for whether the repository can
		// be read at all, and a default branch renamed away from this one since leaves it an
		// ordinary named branch rather than quietly measuring against another branch.
		_, read, readErr = c.branchOf(ctx, client, carry, repoFull, now, false)
	}
	stored, found, err := readBranchCommit(ctx, pool, repoFull, branch, sha)
	storedErr := err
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
		// The newest read of this repository could not name its default branch, so a compare
		// read of it would be refused or fail too: the stored row was the whole of what could
		// answer. It is BranchUnknown whichever that read said, the App not seeing the
		// repository or a read that failed: BranchUnseen is a compare read's refusal of one
		// branch, which lets the walk go on to the next branch, and none was made. The caller
		// tells the two apart by its own read of the repository (DefaultBranchOf).
		return branchRead{answer: BranchUnknown, err: errors.Join(cmp.Or(readErr, errRepositoryNotRead), storedErr)}
	}
	pair := repoBranch{repo: repoFull, branch: branch}
	// holdable is whether a refusal of this pair may be held at all, which the repository's own
	// default branch is not: that pair reads no hold and leaves none, under whichever name the
	// caller reached it. It is read once, before the call goes out, so the refusal below is
	// held on the same terms the hold above was read on.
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
//
// The error is the error of the read this call made where that read named no branch: the App's
// refusal, GitHub's failure, the token mint's, a malformed name, the GitHub deadline's or the
// caller's end. Where the call answered from a held read that named no branch for an error, it is
// an EarlierReadError naming that read (errRepositoryHeld), for a read of another request or
// another step of its own; and nil where the read named the branch, or the held read named none
// for no error, as a process with no GitHub client's does.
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

// heldError is err, the cause of an answer a held read gave, as an EarlierReadError naming that
// read where the hold names the read's error, and err alone where it names none, as a read-only
// read's own hold of a pair does (BranchCarry).
func heldError(err error, read EarlierRead) error {
	if read.Cause == "" {
		return err
	}
	return &EarlierReadError{Err: err, Read: read}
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

// put records what GitHub said about repo at now, answer and read, by the read by whose error was
// cause (both "" where the read met no error), and answers the name held afterwards. A read that
// could not name the branch leaves the name and the repository's facts standing, for the reason
// cachedBranch gives. A read-only read's answer is recorded in carry, on what heldLocked finds,
// and this process's cache is left as it was.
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

// isDefaultBranch reports whether pair names the branch this process last resolved as that
// repository's own default branch (branchOf, through the name cachedBranch keeps): the one
// pair no refused compare read may hold and no caller may be answered from a hold on, for the
// reasons ApplyCommitOnBranch gives. It is asked of the resolved name rather than of the
// caller's argument because that branch reaches ApplyCommitOnBranch under two names,
// DefaultBranch and its own, and the rule is about the branch and not about who named it.
// ApplyCommitOnBranch asks it of a caller that named a branch before anything is read as well,
// where a yes sends that caller through branchOf's read of the repository as a caller naming
// none goes; it is asked again once the branch is resolved, for the hold.
//
// The name answers whether or not the read that learned it still stands, since cachedBranch
// keeps a name across a read that could not name it and a name learned five minutes ago is
// still the one every `default_branch` result of the repository is measured against. A default
// branch renamed since costs compare reads of a branch GitHub no longer holds until the next
// read of the repository names the new one, which is the side to be wrong on: the other side
// is the five minutes of unknown this rule exists to prevent.
//
// Whatever the pair held is deleted as the name is recognised. Only the compare reads made
// before this process had resolved the repository's default branch can have left anything
// there, and nothing reads such an entry again, so keeping it would leave the map one entry
// per repository heavier for the life of the process — a read's own tidying, as unseenHeld's
// is. A read-only read's own read of the repository names the branch where its carry holds one
// (heldLocked).
func (c *Branches) isDefaultBranch(carry *BranchCarry, pair repoBranch) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if held, _ := c.heldLocked(carry, pair.repo); held.branch != pair.branch {
		return false
	}
	delete(c.compares, pair)
	return true
}

// unseenHeld reports whether a compare read of pair was refused as unseen within
// BranchCommitStaleAfter of now, the span every other answer here is believed for, and the read
// that was refused where this process holds the pair: its id, the moment it began and its refusal.
// The refusal is held against the pair and not against the commit that happened to be asked
// about, because that is what it is about: a branch GitHub cannot compare against answers for no
// commit, and the next result commit of the same branch would spend the same refused call. A pair
// the request's carry holds as unseen (markUnseen) is held for the rest of that request, before
// this process's holds are read, and names no read: the request's own.
//
// An entry nothing about which still stands is deleted as it is read: the hold has run out, and
// the pair was last answered longer ago than that same span, so no compare read still in flight
// can have begun before that answer — one request of this client lives at most
// githubapp.RequestTimeout, which is far inside BranchCommitStaleAfter. That is what keeps a
// branch deleted once from costing an entry for the life of the process, which only a pair
// nothing reads again now does. A read-only read deletes it as a writer's read does.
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

// markUnseen holds pair as one the App cannot see, a compare read begun at readAt having been
// refused. Only the refusal cannotSeeRepository names reaches here, and only for a branch that
// is not the repository's own default one (isDefaultBranch): a rate limit, a 5xx, a timeout and
// a cancelled request hold nothing, so the next read asks GitHub again rather than taking one
// bad second for five minutes.
//
// The hold is recorded only where no compare read of the pair has been answered since readAt.
// A read that is slow to fail and one that is quick to succeed race, and the slow one must not
// hold a pair GitHub has just answered about: what the slow read learned, it learned before
// that answer, and the answer is the newer fact however the two returned. readAt is the
// reader's own now, taken before the call went out, so it is at or before the moment GitHub was
// asked; the few milliseconds in it only ever lose a hold that was nearly beaten anyway, which
// is the side to be wrong on. It dates the hold too, so a hold runs out a hair early rather
// than a hair late.
//
// A read-only read's hold, on those same terms, is carried in carry for the rest of its request
// (unseenHeld), and this process holds nothing, so its request's later steps are answered unseen
// where a writer's are answered from its hold. A writer's hold keeps by, the id of the read
// refused, and cause, its refusal, which a read the hold answers names.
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

// markSeen records that a compare read of pair begun at readAt was answered, which drops
// whatever hold the pair was under: the map says which pairs cannot be seen now rather than
// which could not be seen once. The moment outlives the hold it drops, since it is what a read
// still in flight that fails loses to (markUnseen); an older moment never replaces a newer one,
// so two reads answered out of order leave the newer standing. A pair no refusal may hold
// reaches neither this nor markUnseen, so the repository's own default branch leaves no entry
// in the map at all (ApplyCommitOnBranch, isDefaultBranch). A read-only read, whose carry is not
// nil, marks nothing, since it keeps nothing in this process after its request (plan D32).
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
//
// A results read reads each row once (ReadScope, which ctx carries): its prefetch of a default
// branch's answers and its walk ask about the same commits, and only a write of the row in the
// read (writeBranchCommit) makes it read the row again. A read that fails is kept by nothing.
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

// writeBranchCommit records GitHub's answer about one commit of one branch, under the
// lowercased repository readBranchCommit reads by: the one key this table has, and the reason
// it has one, are that comment's.
//
// It takes a refs.Execer rather than the pool, so the same statement runs on the pool for a
// compare read's answer (ApplyCommitOnBranch) and inside a transaction for a merge's permanent yes,
// which commits with the head row it was learned from or not at all (UpsertPullRequestHead).
// Either way it drops the row's key from the read ctx carries (ReadScope), so that read reads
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

// repositoryRead is the prologue of every read the App makes about one repository, here, in
// commit_held.go and in pull_request_heads.go's ReadThroughCommitPulls: it splits repoFull
// into the owner and repo GitHub's paths take and mints that repository's installation token
// (mintToken). A name GitHub's names do not allow comes back as refs.SplitGitHubRepo's own error,
// before any GitHub call, and a refused mint as that error wrapped under ErrTokenMint:
// cannotSeeRepository and RepositoryUnreadable classify the mint's own error, and the results route
// reads ErrTokenMint to name the mint as the read that failed (api/results_linked.go,
// linkedReadRefusal).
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

// mintToken is owner/repo's installation token (githubapp.Client.RepositoryToken), asked under the
// GitHub deadline ctx carries, where it carries one (GitHubCall): at that deadline the mint's own
// POST is cut, and the read stops waiting on the installation lookup and the grant read, which the
// client shares, so those go on for its other callers (packages/envoy/ARCHITECTURE.md states the
// deadline whole). With no GitHub deadline it is bounded by ctx and the client's own deadlines: a
// try's githubapp.RequestTimeout for the POST, and the shared fetches' own bound
// (githubapp's ttlCache.get).
func mintToken(ctx context.Context, client *githubapp.Client, owner, repo string) (string, error) {
	call, done := GitHubCall(ctx)
	token, err := client.RepositoryToken(call, owner, repo)
	return token, done(err)
}

// ErrTokenMint is repositoryRead's failure to mint the installation token a read of a repository
// is made with (githubapp.Client.RepositoryToken: its installation lookup and the mint), wrapped
// around the mint's own error, so the read that failed is the mint and not the repository's.
var ErrTokenMint = errors.New("mint installation token")

// readRepository is what GitHub answers of repoFull (githubapp.Client.Repository), read through
// the App in one call (askGitHub), after the token mint, which takes no call slot: its default
// branch, and its current name and fork flag beside it.
func readRepository(ctx context.Context, client *githubapp.Client, repoFull string) (githubapp.RepositoryAnswer, error) {
	owner, repo, token, err := repositoryRead(ctx, client, repoFull)
	if err != nil {
		return githubapp.RepositoryAnswer{}, err
	}
	return askGitHub(ctx, func(call context.Context) (githubapp.RepositoryAnswer, error) {
		return client.Repository(call, token, owner, repo)
	})
}

// askGitHubCommitOnBranch asks the App whether sha is on branch of repoFull. It is the read
// ApplyCommitOnBranch makes when nothing stored answers, and PrefetchDefaultBranchCommit makes
// ahead of it, named for the call it spends so it cannot be mistaken for ApplyCommitOnBranch. The
// compare is one call (askGitHub), after the token mint, which takes no call slot.
func askGitHubCommitOnBranch(ctx context.Context, client *githubapp.Client, repoFull, branch, sha string) (bool, error) {
	owner, repo, token, err := repositoryRead(ctx, client, repoFull)
	if err != nil {
		return false, err
	}
	return askGitHub(ctx, func(call context.Context) (bool, error) {
		return client.CommitOnBranch(call, token, owner, repo, branch, sha)
	})
}
