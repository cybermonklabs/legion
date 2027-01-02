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

// Branches caches each repository's default branch and the result of the metadata read.
// The server shares one cache across requests; its zero value is ready to use. Membership
// answers are stored separately in branch_commits. Read-only callers can read the cache,
// but keep new metadata in their own BranchCarry instead of changing it.
type Branches struct {
	mu    sync.Mutex
	known map[string]cachedBranch
	// log takes the line of each compare decision; nil writes it to slog.Default().
	log *slog.Logger
	// noHolds makes every stored answer past BranchCommitStaleAfter ask GitHub again, as the release
	// before holds did. Only tests set it.
	noHolds bool
}

// BranchWrite is what a writer's read records a repository's default branch and GitHub id
// through. The server holds the pool and the broker for the process and passes them on each write;
// Branches, which the server also holds for the process, keeps neither, so a read-only results
// read records nothing through it.
type BranchWrite struct {
	Pool   *store.Pool
	Broker *events.Broker
}

// BranchCarry keeps repository metadata learned by one read-only request. Its entries take
// precedence over the process cache for the rest of that request. A writer passes nil and
// updates the process cache instead.
type BranchCarry struct {
	known map[string]cachedBranch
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
	read          RepositoryRead
	readAt        time.Time
	fork, renamed bool
	fullName      string
	id            int64
}

func (c *Branches) DefaultBranchOf(
	ctx context.Context, client *githubapp.Client, write *BranchWrite, repoFull string, now time.Time,
) (string, RepositoryRead) {
	return c.branchOf(ctx, client, write, nil, repoFull, now, true)
}

func (c *Branches) ReadDefaultBranchOf(
	ctx context.Context, client *githubapp.Client, carry *BranchCarry, repoFull string, now time.Time,
) (string, RepositoryRead) {
	return c.branchOf(ctx, client, nil, carry, repoFull, now, true)
}

// RepositoryFacts is what the last read of a repository's metadata learned of it. FullName and ID
// are the full name and GitHub id that GitHub answered for the name read: after a rename, GitHub
// answers an old name with the repository it now names, under its new name and its id.
type RepositoryFacts struct {
	Fork, Renamed bool
	FullName      string
	ID            int64
}

func (c *Branches) RepositoryFacts(carry *BranchCarry, repoFull string) RepositoryFacts {
	c.mu.Lock()
	defer c.mu.Unlock()
	held, _ := c.heldLocked(carry, repoFull)
	return RepositoryFacts{Fork: held.fork, Renamed: held.renamed, FullName: held.fullName, ID: held.id}
}

// StoredBranchObservation is the effective stored answer that a comparison read or wrote.
// An empty branch means that the comparison did not reach the stored lookup.
type StoredBranchObservation struct {
	branch  string
	answer  BranchAnswer
	reused  bool
	noHolds bool
}

// ReusedMembership reports whether the comparison used previously recorded membership.
func (o StoredBranchObservation) ReusedMembership() bool {
	return o.reused
}

// StillCurrent compares with stored membership only; it does not refresh the answer via GitHub.
// A stored answer that the branch does not carry the commit is effective past BranchCommitStaleAfter
// while it holds (readBranchHold), as a comparison read it; a failed read of its hold reads it as not held.
func (o StoredBranchObservation) StillCurrent(ctx context.Context, q store.Queryer, repo, sha string, now time.Time) (bool, error) {
	if o.branch == "" {
		return true, nil
	}
	row, found, err := readBranchCommit(ctx, q, repo, o.branch, sha)
	held := false
	if err == nil && found && !row.stands(now) {
		held = readBranchHold(ctx, q, repo, o.branch, sha, now, o.noHolds).held
	}
	return o.answer == effectiveStoredBranchAnswer(row, found, held, now), err
}

// effectiveStoredBranchAnswer is the answer a stored row gives at now: its own while it stands, or
// while it holds (held) past BranchCommitStaleAfter, and BranchUnknown otherwise.
func effectiveStoredBranchAnswer(row BranchCommit, found, held bool, now time.Time) BranchAnswer {
	if found && (row.stands(now) || held) {
		return branchAnswerOf(row.OnBranch)
	}
	return BranchUnknown
}

// ObserveCommitOnBranch answers whether branch of repoFull holds the commit sha, and what its caller
// can verify later without contacting GitHub. An empty branch argument asks for the default branch
// that GitHub names.
//
// A refused comparison answers BranchUnseen. A rate limit, server error, timeout, or cancelled
// comparison answers BranchUnknown. Neither is stored as a membership answer.
//
// A writer passes write to record a default branch and GitHub id it reads, and carry nil; a nil
// write records none. A read-only caller records newly learned repository metadata in carry rather
// than updating the process cache. It also passes answers (HeadAnswers), where a merge it learned
// supplies the same membership answer as the row a writer would have stored (UpsertPullRequestHead).
func (c *Branches) ObserveCommitOnBranch(
	ctx context.Context, write *BranchWrite, pool *store.Pool, client *githubapp.Client, answers HeadAnswers,
	carry *BranchCarry, repoFull, branch, sha string, now time.Time, fetched *BranchComparison,
) (BranchAnswer, StoredBranchObservation) {
	var observation StoredBranchObservation
	read := c.readCommitOnBranch(ctx, write, pool, client, answers, carry, repoFull, branch, sha, now, fetched, &observation)
	switch {
	case carry != nil:
	case read.asked:
		if err := recordBranchComparison(ctx, pool, repoFull, read.branch, sha, branchRecord{onBranch: read.onBranch, stamp: read.stamp}, now); err != nil {
			slog.Warn("dispatch: record a commit's branch answer", append([]any{"repo", repoFull, "branch", read.branch, "commit", sha}, apirefusal.LogFields(err)...)...)
		} else {
			observation = StoredBranchObservation{branch: read.branch, answer: read.answer, noHolds: c.noHolds}
		}
	case read.held:
		// Main's ask at this read would have moved checked_at to now, so a held answer moves it too.
		if err := recordBranchComparison(ctx, pool, repoFull, read.branch, sha, branchRecord{held: true}, now); err != nil {
			slog.Warn("dispatch: record a commit's branch answer", append([]any{"repo", repoFull, "branch", read.branch, "commit", sha}, apirefusal.LogFields(err)...)...)
		}
	}
	return read.answer, observation
}

// BranchComparison is what PrefetchDefaultBranchCommit decided where main's rule asks GitHub: the
// stored answer held, or GitHub's answer with the generations read before the ask.
type BranchComparison struct {
	onBranch bool
	err      error
	held     bool
	stamp    branchStamp
}

func (b BranchCommit) stands(now time.Time) bool {
	return b.OnBranch || now.Sub(b.CheckedAt) < BranchCommitStaleAfter
}

// PrefetchDefaultBranchCommit asks GitHub ahead of ObserveCommitOnBranch where the read would ask: it
// asks nothing where the stored answer holds (readBranchHold), as the read would not.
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
	hold := readBranchHold(ctx, pool, repoFull, branch, sha, now, c.noHolds)
	if carry == nil {
		c.startRepositoryGeneration(ctx, pool, repoFull, &hold)
	}
	c.logDecision(hold, repoFull, branch, sha)
	if hold.held {
		return &BranchComparison{held: true}
	}
	onBranch, err := askGitHubCommitOnBranch(ctx, client, repoFull, branch, sha)
	return &BranchComparison{onBranch: onBranch, err: err, stamp: hold.current}
}

// branchRead is what readCommitOnBranch answered. asked says GitHub answered a comparison, which a
// writer records with stamp; held says the stored answer held where main's rule asks, which a writer
// records as main's ask would have moved the row (branchRecord).
type branchRead struct {
	answer   BranchAnswer
	asked    bool
	held     bool
	branch   string
	onBranch bool
	stamp    branchStamp
}

func (c *Branches) readCommitOnBranch(
	ctx context.Context,
	write *BranchWrite,
	pool *store.Pool,
	client *githubapp.Client,
	answers HeadAnswers,
	carry *BranchCarry,
	repoFull, branch, sha string,
	now time.Time, fetched *BranchComparison, observation *StoredBranchObservation,
) branchRead {
	read := RepositoryReadable
	switch {
	case branch == DefaultBranch:
		if branch, read = c.branchOf(ctx, client, write, carry, repoFull, now, false); branch == "" {
			return branchRead{answer: BranchUnknown}
		}
	case c.isDefaultBranch(carry, repoFull, branch):
		_, read = c.branchOf(ctx, client, write, carry, repoFull, now, false)
	}
	stored, found, err := readBranchCommit(ctx, pool, repoFull, branch, sha)
	// hold is whether a stored answer past BranchCommitStaleAfter holds; a prefetch decided it already.
	var hold branchHold
	holdRead := false
	switch {
	case err != nil || !found || stored.stands(now):
	case fetched != nil:
		hold.held = fetched.held
	default:
		hold, holdRead = readBranchHold(ctx, pool, repoFull, branch, sha, now, c.noHolds), true
	}
	if err == nil {
		*observation = StoredBranchObservation{branch: branch, answer: effectiveStoredBranchAnswer(stored, found, hold.held, now), noHolds: c.noHolds}
	}
	if err != nil {
		slog.Warn("dispatch: read a commit's branch answer", append([]any{"repo", repoFull, "branch", branch, "commit", sha}, apirefusal.LogFields(err)...)...)
	} else if mergeLearnedOnBranch(answers, repoFull, branch, sha) {
		stored, found = BranchCommit{OnBranch: true, CheckedAt: now}, true
	}
	if found && stored.stands(now) {
		observation.reused = true
		return branchRead{answer: branchAnswerOf(stored.OnBranch)}
	}
	if read != RepositoryReadable {
		return branchRead{answer: BranchUnknown}
	}
	// Here main's rule asks GitHub. A held answer asks nothing, and its writer moves checked_at as
	// the ask would have (ObserveCommitOnBranch).
	var answer bool
	var stamp branchStamp
	if fetched != nil && ctx.Err() == nil {
		if fetched.held {
			observation.reused = true
			return branchRead{answer: BranchDoesNotCarry, held: true, branch: branch}
		}
		answer, err, stamp = fetched.onBranch, fetched.err, fetched.stamp
	} else {
		if !holdRead {
			hold = readBranchHold(ctx, pool, repoFull, branch, sha, now, c.noHolds)
		}
		if carry == nil {
			c.startRepositoryGeneration(ctx, pool, repoFull, &hold)
		}
		c.logDecision(hold, repoFull, branch, sha)
		if hold.held {
			observation.reused = true
			return branchRead{answer: BranchDoesNotCarry, held: true, branch: branch}
		}
		stamp = hold.current
		answer, err = askGitHubCommitOnBranch(ctx, client, repoFull, branch, sha)
	}
	if err != nil {
		if errors.Is(err, githubapp.ErrCompareNotFound) && errors.Is(err, githubapp.ErrRepositoryUnreadable) {
			if held, fresh := c.get(carry, repoFull, now); fresh && held.read == RepositoryReadable && held.branch != "" && held.branch != branch {
				if exists, refErr := RepositoryHasBranch(ctx, client, repoFull, branch, held.branch); refErr == nil && !exists {
					return branchRead{answer: BranchDoesNotCarry}
				}
			}
		}
		if !cannotSeeRepository(err) {
			slog.Warn("dispatch: ask whether a commit is on a branch", append([]any{"repo", repoFull, "branch", branch, "commit", sha}, apirefusal.LogFields(err)...)...)
			return branchRead{answer: BranchUnknown}
		}
		return branchRead{answer: BranchUnseen}
	}
	return branchRead{answer: branchAnswerOf(answer), asked: true, branch: branch, onBranch: answer, stamp: stamp}
}

func branchAnswerOf(onBranch bool) BranchAnswer {
	if onBranch {
		return BranchCarries
	}
	return BranchDoesNotCarry
}

func (c *Branches) branchOf(
	ctx context.Context, client *githubapp.Client, write *BranchWrite, carry *BranchCarry, repoFull string, now time.Time, askFailed bool,
) (string, RepositoryRead) {
	if held, fresh := c.get(carry, repoFull, now); fresh && !(askFailed && held.read == RepositoryReadFailed) {
		return held.branch, held.read
	}
	return c.readBranch(ctx, client, write, carry, repoFull, now)
}

// FreshRepositoryFacts reads repoFull's metadata from GitHub whatever answer the cache holds, and
// keeps the answer as branchOf keeps one (in carry for a read-only caller, where write is nil): the
// default branch, how the read went, and what it learned (RepositoryFacts), which are GitHub's answer
// now only where read is RepositoryReadable. A reader that must learn the name GitHub gives a
// repository's id now asks it, since a cached answer can be one from before a rename.
func (c *Branches) FreshRepositoryFacts(
	ctx context.Context, client *githubapp.Client, write *BranchWrite, carry *BranchCarry, repoFull string, now time.Time,
) (string, RepositoryRead, RepositoryFacts) {
	branch, read := c.readBranch(ctx, client, write, carry, repoFull, now)
	return branch, read, c.RepositoryFacts(carry, repoFull)
}

// readBranch is branchOf's read of repoFull from GitHub, which it keeps whatever the cache held.
func (c *Branches) readBranch(
	ctx context.Context, client *githubapp.Client, write *BranchWrite, carry *BranchCarry, repoFull string, now time.Time,
) (string, RepositoryRead) {
	var answer githubapp.RepositoryAnswer
	read := RepositoryNoReader
	if client != nil {
		readAt := time.Now()
		named, err := readRepository(ctx, client, repoFull)
		switch {
		case err == nil:
			answer, read = named, RepositoryReadable
			if carry == nil && write != nil && write.Pool != nil && write.Broker != nil {
				if err := recordRepositoryBranch(ctx, write.Pool, write.Broker, repoFull, answer.DefaultBranch, readAt); err != nil {
					slog.Warn("dispatch: save repository default branch", append([]any{"repo", repoFull}, apirefusal.LogFields(err)...)...)
					now = now.Add(-BranchCommitStaleAfter)
				}
				if err := recordProjectRepositoryIDs(ctx, write.Pool, repoFull, answer.ID); err != nil {
					slog.Warn("dispatch: save a repository's GitHub id", append([]any{"repo", repoFull}, apirefusal.LogFields(err)...)...)
				}
			}
		case errors.Is(err, githubapp.ErrNoAppKey):
			read = RepositoryNoReader
		case RepositoryUnreadable(err):
			read = RepositoryUnseen
		default:
			slog.Warn("dispatch: read the default branch of a repository", append([]any{"repo", repoFull}, apirefusal.LogFields(err)...)...)
			read = RepositoryReadFailed
		}
	}
	return c.put(carry, repoFull, answer, read, now), read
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

// CachedDefaultBranch reads the current process's last answer without refreshing it.
func (c *Branches) CachedDefaultBranch(repo string) (string, RepositoryRead) {
	c.mu.Lock()
	defer c.mu.Unlock()
	held, _ := c.heldLocked(nil, repo)
	return held.branch, held.read
}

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
		held.fullName, held.id = answer.FullName, answer.ID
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

func recordBranchComparison(ctx context.Context, pool *store.Pool, repoFull, branch, sha string, record branchRecord, now time.Time) error {
	tx, err := pool.Begin(store.AsideFromRequest(ctx))
	if err != nil {
		return err
	}
	defer tx.Rollback(context.WithoutCancel(ctx))
	if err := record.write(ctx, tx, repoFull, branch, sha, now); err != nil {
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

// RepositoryID is GitHub's id of the repository GitHub answers for repoFull now. It reads past the
// metadata cache and keeps the answer nowhere, so a caller that only needs the id changes no later
// read of the repository.
func RepositoryID(ctx context.Context, client *githubapp.Client, repoFull string) (int64, error) {
	answer, err := readRepository(ctx, client, repoFull)
	if err != nil {
		return 0, err
	}
	return answer.ID, nil
}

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

func askGitHubBranchComparison(ctx context.Context, client *githubapp.Client, repoFull, branch, sha string) (string, error) {
	owner, repo, token, err := repositoryRead(ctx, client, repoFull)
	if err != nil {
		return "", err
	}
	return client.BranchComparison(ctx, token, owner, repo, branch, sha)
}
