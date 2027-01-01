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
func (c *Branches) ApplyCommitOnBranch(
	ctx context.Context, pool *store.Pool, client *githubapp.Client, answers HeadAnswers,
	carry *BranchCarry, repoFull, branch, sha string, now time.Time, fetched *BranchComparison,
) BranchAnswer {
	answer, _ := c.ObserveCommitOnBranch(ctx, nil, pool, client, answers, carry, repoFull, branch, sha, now, fetched)
	return answer
}

// StoredBranchObservation is the effective stored answer that a comparison read or wrote.
// An empty branch means that the comparison did not reach the stored lookup.
type StoredBranchObservation struct {
	branch string
	answer BranchAnswer
	reused bool
}

// ReusedMembership reports whether the comparison used previously recorded membership.
func (o StoredBranchObservation) ReusedMembership() bool {
	return o.reused
}

// StillCurrent compares with stored membership only; it does not refresh the answer via GitHub.
func (o StoredBranchObservation) StillCurrent(ctx context.Context, q store.Queryer, repo, sha string, now time.Time) (bool, error) {
	if o.branch == "" {
		return true, nil
	}
	row, found, err := readBranchCommit(ctx, q, repo, o.branch, sha)
	return o.answer == effectiveStoredBranchAnswer(row, found, now), err
}

func effectiveStoredBranchAnswer(row BranchCommit, found bool, now time.Time) BranchAnswer {
	if found && row.stands(now) {
		return branchAnswerOf(row.OnBranch)
	}
	return BranchUnknown
}

// ObserveCommitOnBranch also returns what its caller can verify later without contacting GitHub.
// A writer passes write to record a default branch and GitHub id it reads; nil records none.
func (c *Branches) ObserveCommitOnBranch(
	ctx context.Context, write *BranchWrite, pool *store.Pool, client *githubapp.Client, answers HeadAnswers,
	carry *BranchCarry, repoFull, branch, sha string, now time.Time, fetched *BranchComparison,
) (BranchAnswer, StoredBranchObservation) {
	var observation StoredBranchObservation
	read := c.readCommitOnBranch(ctx, write, pool, client, answers, carry, repoFull, branch, sha, now, fetched, &observation)
	if carry == nil && read.asked {
		if err := recordBranchComparison(ctx, pool, repoFull, read.branch, sha, read.onBranch, now); err != nil {
			slog.Warn("dispatch: record a commit's branch answer", append([]any{"repo", repoFull, "branch", read.branch, "commit", sha}, apirefusal.LogFields(err)...)...)
		} else {
			observation = StoredBranchObservation{branch: read.branch, answer: read.answer}
		}
	}
	return read.answer, observation
}

type BranchComparison struct {
	onBranch bool
	err      error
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
	branch   string
	onBranch bool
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
	if err == nil {
		*observation = StoredBranchObservation{branch: branch, answer: effectiveStoredBranchAnswer(stored, found, now)}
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
	var answer bool
	if fetched != nil && ctx.Err() == nil {
		answer, err = fetched.onBranch, fetched.err
	} else {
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
	return branchRead{answer: branchAnswerOf(answer), asked: true, branch: branch, onBranch: answer}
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

// StandingBranchCommit is an answer that ObserveCommitOnBranch gives with no call to GitHub.
type StandingBranchCommit struct {
	Answer BranchAnswer
	Stored StoredBranchObservation
}

// StandingBranchCommits reads, of each {repository, branch, commit} of asked, the stored answer
// that stands at now. It leaves out a commit with none, and one that answers hold the merge of.
func StandingBranchCommits(ctx context.Context, q store.Queryer, asked [][3]string, answers HeadAnswers, now time.Time) (map[[3]string]StandingBranchCommit, error) {
	repos, branches, commits := columnsOf(asked)
	rows, err := q.Query(ctx, `
		select asked.repo, asked.branch, asked.sha, held.on_branch, held.checked_at
		from unnest($1::text[], $2::text[], $3::text[]) as asked (repo, branch, sha)
		join branch_commits held on held.repo = lower(asked.repo) and held.branch = asked.branch and held.sha = asked.sha`,
		repos, branches, commits)
	standing := make(map[[3]string]StandingBranchCommit, len(asked))
	var key [3]string
	var row BranchCommit
	if err == nil {
		_, err = pgx.ForEachRow(rows, []any{&key[0], &key[1], &key[2], &row.OnBranch, &row.CheckedAt}, func() error {
			if row.stands(now) && !mergeLearnedOnBranch(answers, key[0], key[1], key[2]) {
				answer := branchAnswerOf(row.OnBranch)
				standing[key] = StandingBranchCommit{Answer: answer, Stored: StoredBranchObservation{branch: key[1], answer: answer, reused: true}}
			}
			return nil
		})
	}
	if err != nil {
		return nil, fmt.Errorf("read whether %d commits are on their branches: %w", len(asked), err)
	}
	return standing, nil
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
