package delivery

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const DefaultBranch = ""

type BranchAnswer int

const (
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

const BranchCommitStaleAfter = 5 * time.Minute

// Branches caches each repository's default branch and the result of the metadata read, one
// entry for each repository whatever the case its name is spelled in, as GitHub matches it.
// The server shares one cache across requests; its zero value is ready to use. Membership
// answers are stored separately in branch_commits. Read-only callers can read the cache,
// but keep new metadata in their own BranchCarry instead of changing it.
type Branches struct {
	mu    sync.Mutex
	known map[string]cachedBranch
}

// BranchWrite is what a writer's read records a repository's default branch and GitHub id
// through. The server holds the pool and the broker for the process and passes them on each write;
// Branches, which the server also holds for the process, keeps neither, so a read-only results
// read records nothing through it.
type BranchWrite struct {
	Pool   *store.Pool
	Broker *events.Broker
}

func (c *Branches) CacheState() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return fmt.Sprintf("branches=%+v", c.known)
}

// BranchCarry keeps repository metadata learned by one read-only request. Its entries take
// precedence over the process cache until ForgetUnread drops them. A writer passes nil and
// updates the process cache instead.
type BranchCarry struct {
	known map[string]cachedBranch
}

// ForgetUnread drops each repository the request could not read, so that its next attempt takes
// the process cache's answer or asks GitHub again.
func (c *BranchCarry) ForgetUnread() {
	maps.DeleteFunc(c.known, func(_ string, held cachedBranch) bool { return held.read != RepositoryReadable })
}

// RepositoryRead is what the last read of a repository's metadata learned. RepositoryUnseen means
// GitHub, or a reader scoped to other repositories, refused the reader the repository
// (RepositoryUnreadable); as the zero value it is also CachedDefaultBranch's answer for a
// repository this process has not read. RepositoryNoReader means no read was made, since the
// caller held no GitHub reader or its reader had no App key (githubapp.ErrNoAppKey).
type RepositoryRead int

const (
	RepositoryUnseen RepositoryRead = iota
	RepositoryReadable
	RepositoryReadFailed
	RepositoryNoReader
)

func (r RepositoryRead) String() string {
	switch r {
	case RepositoryReadable:
		return "readable"
	case RepositoryReadFailed:
		return "read failed"
	case RepositoryNoReader:
		return "no reader"
	default:
		return "unseen"
	}
}

type cachedBranch struct {
	branch        string
	spelling      string
	read          RepositoryRead
	readAt        time.Time
	fork, renamed bool
	failed        EarlierReadError
}

// DefaultBranchOf answers repoFull's default branch and, where that read is not readable, why: the
// error of this call's own read, or the EarlierReadError of the held answer it took.
func (c *Branches) DefaultBranchOf(
	ctx context.Context, client *githubapp.Client, write *BranchWrite, repoFull string, now time.Time,
) (string, RepositoryRead, error) {
	return c.branchOf(ctx, client, write, nil, repoFull, now, true)
}

// ReadDefaultBranchOf answers as DefaultBranchOf does and keeps what it learns in carry alone.
func (c *Branches) ReadDefaultBranchOf(
	ctx context.Context, client *githubapp.Client, carry *BranchCarry, repoFull string, now time.Time,
) (string, RepositoryRead, error) {
	return c.branchOf(ctx, client, nil, carry, repoFull, now, true)
}

type RepositoryFacts struct {
	Fork, Renamed bool
}

func (c *Branches) RepositoryFacts(carry *BranchCarry, repoFull string) RepositoryFacts {
	c.mu.Lock()
	defer c.mu.Unlock()
	held, _ := c.heldLocked(carry, repoFull)
	return RepositoryFacts{Fork: held.fork, Renamed: held.renamed}
}

// DefaultBranch (the empty branch argument) asks branchOf to resolve the default branch named
// by GitHub. Callers can also pass an explicit branch name.
//
// A refused comparison answers BranchUnseen. A rate limit, server error, timeout, or cancelled
// comparison answers BranchUnknown. Neither is stored as a membership answer.
//
// A writer passes carry nil. A read-only caller records newly learned repository metadata
// in carry rather than updating the process cache. It also passes answers (HeadAnswers),
// where a merge it learned supplies the same membership answer as the row a writer would
// have stored (UpsertPullRequestHead).
//
// It also returns the comparison it asked GitHub for, or nil when it asked none, which a later
// call can pass as fetched in place of asking again, and what it observed of the stored answer.
// A writer passes write to record a default branch and GitHub id it reads; nil records none.
func (c *Branches) ApplyCommitOnBranch(
	ctx context.Context, write *BranchWrite, pool *store.Pool, client *githubapp.Client, answers HeadAnswers,
	carry *BranchCarry, repoFull, branch, sha string, now time.Time, fetched *BranchComparison,
) (answer BranchAnswer, asked *BranchComparison, observed BranchObservation) {
	read := c.readCommitOnBranch(ctx, write, pool, client, answers, carry, repoFull, branch, sha, now, fetched)
	observed = read.observed
	if carry == nil && read.asked {
		observed = storeBranchRead(ctx, pool, repoFull, sha, read, now)
	}
	return read.answer, read.compared, observed
}

// StoreCommitOnBranch answers as ApplyCommitOnBranch does through carry, which keeps the
// repository metadata it learns and records none of it, and stores the membership it took from
// GitHub or from a merge in answers. Its observation says Stored only when that store succeeded.
// With yesOnly it stores no answer that the branch does not hold the commit.
func (c *Branches) StoreCommitOnBranch(
	ctx context.Context, pool *store.Pool, client *githubapp.Client, answers HeadAnswers,
	carry *BranchCarry, repoFull, branch, sha string, now time.Time, fetched *BranchComparison, yesOnly bool,
) (answer BranchAnswer, asked *BranchComparison, observed BranchObservation) {
	read := c.readCommitOnBranch(ctx, nil, pool, client, answers, carry, repoFull, branch, sha, now, fetched)
	observed = read.observed
	if (read.asked || read.learned) && (read.onBranch || !yesOnly) {
		observed = storeBranchRead(ctx, pool, repoFull, sha, read, now)
	}
	return read.answer, read.compared, observed
}

func storeBranchRead(ctx context.Context, pool *store.Pool, repoFull, sha string, read branchRead, now time.Time) BranchObservation {
	if err := recordBranchComparison(ctx, pool, repoFull, read.branch, sha, read.onBranch, now); err != nil {
		accesslog.Logger(ctx).Warn("dispatch: record a commit's branch answer", append([]any{"repo", repoFull, "branch", read.branch, "commit", sha}, apirefusal.LogFields(err)...)...)
		return read.observed
	}
	return BranchObservation{Answer: read.answer, Read: true, Stored: true, Found: true}
}

// BranchObservation is the stored membership a comparison read, before a merge the caller learned
// supplies its own answer, or the answer it stored: what CloseBranchFact.Answer gives while the
// row stays as it was. Read is false where the comparison read no row, as when the branch did not
// resolve or the read failed; Stored is true where it stored GitHub's answer.
// Found says that the database lookup found a row, even when its negative answer expired.
// DefaultBranchErr is why the default branch was not readable, and Err why the membership was not:
// they say what a BranchUnknown or BranchUnseen answer could not learn. Reused says that the
// comparison answered from that row, or from a merge the caller learned, and asked GitHub nothing.
type BranchObservation struct {
	Answer           BranchAnswer
	Read             bool
	Stored           bool
	Found            bool
	Reused           bool
	DefaultBranchErr error
	Err              error
}

func effectiveStoredBranchAnswer(row BranchCommit, found bool, now time.Time) BranchAnswer {
	if found && row.stands(now) {
		return branchAnswerOf(row.OnBranch)
	}
	return BranchUnknown
}

type BranchComparison struct {
	onBranch bool
	err      error
}

// Failed says that GitHub gave no answer to the comparison.
func (c *BranchComparison) Failed() bool {
	return c.err != nil
}

func (b BranchCommit) stands(now time.Time) bool {
	return b.OnBranch || now.Sub(b.CheckedAt) < BranchCommitStaleAfter
}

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
	learned  bool
	branch   string
	onBranch bool
	compared *BranchComparison
	observed BranchObservation
}

func (c *Branches) readCommitOnBranch(
	ctx context.Context,
	write *BranchWrite,
	pool *store.Pool,
	client *githubapp.Client,
	answers HeadAnswers,
	carry *BranchCarry,
	repoFull, branch, sha string,
	now time.Time, fetched *BranchComparison,
) branchRead {
	read := RepositoryReadable
	var observed BranchObservation
	switch {
	case branch == DefaultBranch:
		if branch, read, observed.DefaultBranchErr = c.branchOf(ctx, client, write, carry, repoFull, now, false); branch == "" {
			return branchRead{answer: BranchUnknown, observed: observed}
		}
	case c.isDefaultBranch(carry, repoFull, branch):
		_, read, observed.DefaultBranchErr = c.branchOf(ctx, client, write, carry, repoFull, now, false)
	}
	stored, found, err := readBranchCommit(ctx, pool, repoFull, branch, sha)
	var learned bool
	if err != nil {
		accesslog.Logger(ctx).Warn("dispatch: read a commit's branch answer", append([]any{"repo", repoFull, "branch", branch, "commit", sha}, apirefusal.LogFields(err)...)...)
		observed.Err = err
	} else {
		observed.Answer, observed.Read, observed.Found = effectiveStoredBranchAnswer(stored, found, now), true, found
		if mergeLearnedOnBranch(answers, repoFull, branch, sha) {
			learned = observed.Answer != BranchCarries
			stored, found = BranchCommit{OnBranch: true, CheckedAt: now}, true
		}
	}
	if found && stored.stands(now) {
		observed.Reused = true
		return branchRead{answer: branchAnswerOf(stored.OnBranch), learned: learned, branch: branch, onBranch: stored.OnBranch, observed: observed}
	}
	if read != RepositoryReadable {
		return branchRead{answer: BranchUnknown, observed: observed}
	}
	var answer bool
	var compared *BranchComparison
	if fetched != nil && ctx.Err() == nil {
		answer, err = fetched.onBranch, fetched.err
	} else {
		answer, err = askGitHubCommitOnBranch(ctx, client, repoFull, branch, sha)
		compared = &BranchComparison{onBranch: answer, err: err}
	}
	if err != nil {
		observed.Err = errors.Join(observed.Err, err)
		if errors.Is(err, githubapp.ErrCompareNotFound) && errors.Is(err, githubapp.ErrRepositoryUnreadable) {
			if held, fresh := c.get(carry, repoFull, now); fresh && held.read == RepositoryReadable && held.branch != "" && held.branch != branch {
				if exists, refErr := RepositoryHasBranch(ctx, client, repoFull, branch, held.branch); refErr == nil && !exists {
					return branchRead{answer: BranchDoesNotCarry, compared: compared, observed: observed}
				}
			}
		}
		if !cannotSeeRepository(err) {
			accesslog.Logger(ctx).Warn("dispatch: ask whether a commit is on a branch", append([]any{"repo", repoFull, "branch", branch, "commit", sha}, apirefusal.LogFields(err)...)...)
			return branchRead{answer: BranchUnknown, compared: compared, observed: observed}
		}
		return branchRead{answer: BranchUnseen, compared: compared, observed: observed}
	}
	return branchRead{answer: branchAnswerOf(answer), asked: true, branch: branch, onBranch: answer, compared: compared, observed: observed}
}

func branchAnswerOf(onBranch bool) BranchAnswer {
	if onBranch {
		return BranchCarries
	}
	return BranchDoesNotCarry
}

func (c *Branches) branchOf(
	ctx context.Context, client *githubapp.Client, write *BranchWrite, carry *BranchCarry, repoFull string, now time.Time, askFailed bool,
) (string, RepositoryRead, error) {
	held, fresh := c.get(carry, repoFull, now)
	if fresh && !(askFailed && held.read == RepositoryReadFailed) {
		return held.branch, held.read, held.failed.seenBy(ctx)
	}
	var answer githubapp.RepositoryAnswer
	read, failure := RepositoryNoReader, githubapp.ErrNoAppKey
	if client != nil {
		readAt := time.Now()
		named, err := readRepository(ctx, client, repoFull)
		failure = err
		switch {
		case err == nil:
			answer, read = named, RepositoryReadable
			if carry == nil && write != nil && write.Pool != nil && write.Broker != nil {
				if err := recordRepositoryBranch(ctx, write.Pool, write.Broker, repoFull, answer.DefaultBranch, readAt); err != nil {
					accesslog.Logger(ctx).Warn("dispatch: save repository default branch", append([]any{"repo", repoFull}, apirefusal.LogFields(err)...)...)
					now = now.Add(-BranchCommitStaleAfter)
				}
				if err := recordProjectRepositoryIDs(ctx, write.Pool, repoFull, answer.ID); err != nil {
					accesslog.Logger(ctx).Warn("dispatch: save a repository's GitHub id", append([]any{"repo", repoFull}, apirefusal.LogFields(err)...)...)
				}
			}
		case errors.Is(err, githubapp.ErrNoAppKey):
			read = RepositoryNoReader
		case RepositoryUnreadable(err):
			read = RepositoryUnseen
		default:
			accesslog.Logger(ctx).Warn("dispatch: read the default branch of a repository", append([]any{"repo", repoFull}, apirefusal.LogFields(err)...)...)
			read = RepositoryReadFailed
		}
	}
	return c.put(carry, repoFull, answer, read, now, failedRead(ctx, failure)), read, failure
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

// CachedDefaultBranch reads the current process's last answer for repo, named in any case,
// without refreshing it.
func (c *Branches) CachedDefaultBranch(repo string) (string, RepositoryRead) {
	c.mu.Lock()
	defer c.mu.Unlock()
	held, _ := c.heldLocked(nil, repo)
	return held.branch, held.read
}

// DefaultBranchMark is what Dispatch held of a repository's default branch at one moment: this
// process's last answer, and the newest stored one, which every server writes.
type DefaultBranchMark struct {
	process  cachedBranch
	stored   string
	storedAt int64
}

// MarkDefaultBranch reads the mark of repo, named in any case.
func (c *Branches) MarkDefaultBranch(ctx context.Context, q store.Queryer, repo string) (DefaultBranchMark, error) {
	c.mu.Lock()
	mark := DefaultBranchMark{process: c.known[strings.ToLower(repo)]}
	c.mu.Unlock()
	if err := q.QueryRow(ctx, `
		select coalesce(`+store.RepositoryDefaultBranch+`, ''), coalesce((extract(epoch from greatest(b.read_at, r.read_at)) * 1000000)::bigint, 0)
		from (values ($1::text)) h(repo) `+store.PullRequestDefaultBranchJoins, repo).Scan(&mark.stored, &mark.storedAt); err != nil {
		return DefaultBranchMark{}, fmt.Errorf("read the stored default branch of %s: %w", repo, err)
	}
	return mark, nil
}

// LearnedAnother reports whether an answer came in between m and later that names another branch
// than branch. An answer that m holds already can be older than the caller's own read.
func (m DefaultBranchMark) LearnedAnother(later DefaultBranchMark, branch string) bool {
	process := later.process != m.process && later.process.read == RepositoryReadable && later.process.branch != branch
	return process || later.storedAt != m.storedAt && later.stored != branch
}

// StoredBranchAnswer is the stored membership of repoFull@sha on branch that stands at now, as
// CloseBranchFact.Answer gives it, read in one row.
func StoredBranchAnswer(ctx context.Context, q store.Queryer, repoFull, branch, sha string, now time.Time) (BranchAnswer, error) {
	stored, found, err := readBranchCommit(ctx, q, repoFull, branch, sha)
	if err != nil {
		return BranchUnknown, err
	}
	return effectiveStoredBranchAnswer(stored, found, now), nil
}

func (c *Branches) put(carry *BranchCarry, repo string, answer githubapp.RepositoryAnswer, read RepositoryRead, now time.Time, failed EarlierReadError) string {
	c.mu.Lock()
	defer c.mu.Unlock()
	key := strings.ToLower(repo)
	held, _ := c.heldLocked(carry, repo)
	held.readAt = now
	held.read, held.failed = read, failed
	switch {
	case answer.DefaultBranch != "":
		held.spelling = repo
		held.branch = answer.DefaultBranch
		held.fork = answer.Fork
		held.renamed = answer.FullName == "" || !strings.EqualFold(answer.FullName, repo)
	case held.branch == "":
		held.spelling = repo
	}
	if carry != nil {
		if carry.known == nil {
			carry.known = map[string]cachedBranch{}
		}
		carry.known[key] = held
		return held.branch
	}
	if c.known == nil {
		c.known = map[string]cachedBranch{}
	}
	c.known[key] = held
	return held.branch
}

func (c *Branches) heldLocked(carry *BranchCarry, repo string) (cachedBranch, bool) {
	key := strings.ToLower(repo)
	if carry != nil {
		if held, found := carry.known[key]; found {
			return held, true
		}
	}
	held, found := c.known[key]
	if found && carry != nil && held.spelling != repo {
		return cachedBranch{}, false
	}
	return held, found
}

func (c *Branches) isDefaultBranch(carry *BranchCarry, repo, branch string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	held, _ := c.heldLocked(carry, repo)
	return held.branch == branch
}

func cannotSeeRepository(err error) bool {
	return RepositoryUnreadable(err) || errors.Is(err, githubapp.ErrNoAppKey)
}

func readBranchCommit(ctx context.Context, q store.Queryer, repoFull, branch, sha string) (BranchCommit, bool, error) {
	var answer BranchCommit
	err := q.QueryRow(ctx, `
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

func recordBranchComparison(ctx context.Context, pool *store.Pool, repoFull, branch, sha string, onBranch bool, now time.Time) error {
	tx, err := pool.Begin(store.AsideFromRequest(ctx))
	if err != nil {
		return err
	}
	defer tx.Rollback(context.WithoutCancel(ctx))
	if err := writeBranchCommit(ctx, tx, repoFull, branch, sha, onBranch, now); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func writeBranchCommit(ctx context.Context, db refs.Execer, repoFull, branch, sha string, onBranch bool, now time.Time) error {
	_, err := db.Exec(ctx, `
		insert into branch_commits (repo, branch, sha, on_branch, checked_at)
		values (lower($1), $2, $3, $4, $5)
		on conflict (repo, branch, sha) do update set on_branch = excluded.on_branch, checked_at = excluded.checked_at
		where not branch_commits.on_branch or excluded.on_branch
	`, repoFull, branch, sha, onBranch, now)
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
	token, err = client.RepositoryToken(ctx, owner, repo)
	if err != nil {
		return "", "", "", fmt.Errorf("%w for %s: %w", ErrTokenMint, repoFull, err)
	}
	return owner, repo, token, nil
}

var ErrTokenMint = errors.New("mint installation token")

func readRepository(ctx context.Context, client *githubapp.Client, repoFull string) (githubapp.RepositoryAnswer, error) {
	owner, repo, token, err := repositoryRead(ctx, client, repoFull)
	if err != nil {
		return githubapp.RepositoryAnswer{}, err
	}
	return client.Repository(ctx, token, owner, repo)
}

// RepositoryHasBranch checks an exact ref and confirms visibility before treating a 404 as absence.
func RepositoryHasBranch(ctx context.Context, client *githubapp.Client, repoFull, branch, defaultBranch string) (bool, error) {
	head, err := RepositoryBranchHead(ctx, client, repoFull, branch, defaultBranch)
	return head != "", err
}

// RepositoryBranchHead returns an empty head without error when the exact ref is
// missing and the known default branch is still visible.
func RepositoryBranchHead(ctx context.Context, client *githubapp.Client, repoFull, branch, defaultBranch string) (string, error) {
	owner, repo, token, err := repositoryRead(ctx, client, repoFull)
	if err != nil {
		return "", err
	}
	head, err := client.Branch(ctx, token, owner, repo, branch)
	if errors.Is(err, githubapp.ErrBranchRefNotFound) && defaultBranch != "" && defaultBranch != branch {
		_, err = client.Branch(ctx, token, owner, repo, defaultBranch)
		return "", err
	}
	return head, err
}

func askGitHubCommitOnBranch(ctx context.Context, client *githubapp.Client, repoFull, branch, sha string) (bool, error) {
	owner, repo, token, err := repositoryRead(ctx, client, repoFull)
	if err != nil {
		return false, err
	}
	return client.CommitOnBranch(ctx, token, owner, repo, branch, sha)
}
