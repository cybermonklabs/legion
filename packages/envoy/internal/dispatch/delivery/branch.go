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
	// repositoryID is the GitHub id of the repository that the read's metadata answered, 0 where it
	// had none: a stored answer holds only on a generation row bound to no id or to this one.
	repositoryID int64
	// mainRule says the read compared with a branch other than the repository's default branch, whose
	// stored answers stand by main's rule alone (BranchCommit.stands).
	mainRule bool
}

// ReusedMembership reports whether the comparison used previously recorded membership.
func (o StoredBranchObservation) ReusedMembership() bool {
	return o.reused
}

// StillCurrent compares with stored membership only; it does not refresh the answer via GitHub.
// A stored answer of the default branch that the branch does not carry the commit stands as a
// comparison reads it (readBranchHold): past BranchCommitStaleAfter after its last ask while it holds,
// and a failed read of how it stands reads it as not standing.
func (o StoredBranchObservation) StillCurrent(ctx context.Context, q store.Queryer, repo, sha string, now time.Time) (bool, error) {
	if o.branch == "" {
		return true, nil
	}
	row, found, err := readBranchCommit(ctx, q, repo, o.branch, sha)
	stands := found && row.stands(now)
	if err == nil && found && !row.OnBranch && !o.mainRule {
		stands = readBranchHold(ctx, q, repo, o.branch, sha, o.repositoryID, now, o.noHolds).stands
	}
	return o.answer == effectiveStoredBranchAnswer(row, found, stands), err
}

// effectiveStoredBranchAnswer is the answer a stored row gives: its own while it stands
// (readBranchHold), and BranchUnknown otherwise.
func effectiveStoredBranchAnswer(row BranchCommit, found, stands bool) BranchAnswer {
	if found && stands {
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
// A read-only caller records GitHub's answer only for a row that a writer's read held where main's
// writer asked (branchHold.marked): main stored an answer there, which the later reads read.
func (c *Branches) ObserveCommitOnBranch(
	ctx context.Context, write *BranchWrite, pool *store.Pool, client *githubapp.Client, answers HeadAnswers,
	carry *BranchCarry, repoFull, branch, sha string, now time.Time, fetched *BranchComparison,
) (BranchAnswer, StoredBranchObservation) {
	var observation StoredBranchObservation
	read := c.readCommitOnBranch(ctx, write, pool, client, answers, carry, repoFull, branch, sha, now, fetched, &observation)
	switch {
	case read.asked && (carry == nil || read.marked):
		record := branchRecord{onBranch: read.onBranch, stamp: read.stamp, askedAt: read.askedAt, mainRule: read.mainRule}
		if err := recordBranchComparison(ctx, pool, repoFull, read.branch, sha, record, now); err != nil {
			slog.Warn("dispatch: record a commit's branch answer", append([]any{"repo", repoFull, "branch", read.branch, "commit", sha}, apirefusal.LogFields(err)...)...)
		} else {
			observation = StoredBranchObservation{branch: read.branch, answer: read.answer, noHolds: c.noHolds, repositoryID: observation.repositoryID, mainRule: read.mainRule}
		}
	case read.held && carry == nil:
		// Main's writer asked at this read and moved checked_at to now, so a held answer moves it too.
		if err := recordBranchComparison(ctx, pool, repoFull, read.branch, sha, branchRecord{held: true, askedAt: read.askedAt}, now); err != nil {
			slog.Warn("dispatch: record a commit's branch answer", append([]any{"repo", repoFull, "branch", read.branch, "commit", sha}, apirefusal.LogFields(err)...)...)
		}
	}
	return read.answer, observation
}

// BranchComparison is what PrefetchDefaultBranchCommit decided where main's rule asks GitHub: the
// stored answer held, or GitHub's answer with the generations read before the ask and the moment the
// ask began (askedAt). The read that uses a held answer reads how it stands again (readCommitOnBranch).
type BranchComparison struct {
	onBranch bool
	err      error
	held     bool
	stamp    branchStamp
	askedAt  time.Time
}

// stands is main's rule: a stored answer that the branch carries the commit stands for good, and one
// that it does not for BranchCommitStaleAfter after checked_at.
func (b BranchCommit) stands(now time.Time) bool {
	return b.OnBranch || now.Sub(b.CheckedAt) < BranchCommitStaleAfter
}

// PrefetchDefaultBranchCommit asks GitHub ahead of ObserveCommitOnBranch where the read would ask: it
// asks nothing where the stored answer stands (readBranchHold), as the read would not.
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
		found && stored.OnBranch || ctx.Err() != nil {
		return nil
	}
	hold := readBranchHold(ctx, pool, repoFull, branch, sha, held.id, now, c.noHolds)
	if hold.stands && (!hold.held || !hold.mainAsks) {
		return nil
	}
	if hold.held {
		c.logDecision(hold, repoFull, branch, sha)
		return &BranchComparison{held: true}
	}
	c.startRepositoryGeneration(ctx, pool, repoFull, carry, &hold)
	c.logDecision(hold, repoFull, branch, sha)
	onBranch, err := askGitHubCommitOnBranch(ctx, client, repoFull, branch, sha)
	return &BranchComparison{onBranch: onBranch, err: err, stamp: hold.current, askedAt: now}
}

// branchRead is what readCommitOnBranch answered. asked says GitHub answered a comparison, which a
// writer records with stamp and askedAt, and a read-only caller records too where marked says so;
// held says the stored answer held where main's writer asks, which a writer records as main's ask
// would have moved the row (branchRecord), keeping askedAt. mainRule says the branch is not the
// repository's default branch, whose answer is recorded as main records it.
type branchRead struct {
	answer   BranchAnswer
	asked    bool
	held     bool
	marked   bool
	mainRule bool
	branch   string
	onBranch bool
	stamp    branchStamp
	askedAt  time.Time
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
	read, onDefault := RepositoryReadable, true
	switch {
	case branch == DefaultBranch:
		if branch, read = c.branchOf(ctx, client, write, carry, repoFull, now, false); branch == "" {
			return branchRead{answer: BranchUnknown}
		}
	case c.isDefaultBranch(carry, repoFull, branch):
		_, read = c.branchOf(ctx, client, write, carry, repoFull, now, false)
	default:
		onDefault = false
	}
	id := c.repositoryIDOf(carry, repoFull, now)
	stored, found, err := readBranchCommit(ctx, pool, repoFull, branch, sha)
	// hold is how a row that says the branch does not carry the commit, or a missing row, stands now: by
	// readBranchHold on the repository's default branch, and by main's rule on any other. A prefetch's
	// held answer is read again here, since a push, an authority event or the bound can have ended the
	// hold since.
	var hold branchHold
	switch {
	case err != nil || found && stored.OnBranch:
	case onDefault:
		hold = readBranchHold(ctx, pool, repoFull, branch, sha, id, now, c.noHolds)
	default:
		hold.stands = found && stored.stands(now)
	}
	if err == nil {
		*observation = StoredBranchObservation{branch: branch, answer: effectiveStoredBranchAnswer(stored, found, stored.OnBranch || hold.stands),
			noHolds: c.noHolds, repositoryID: id, mainRule: !onDefault}
	}
	if err != nil {
		slog.Warn("dispatch: read a commit's branch answer", append([]any{"repo", repoFull, "branch", branch, "commit", sha}, apirefusal.LogFields(err)...)...)
	} else if mergeLearnedOnBranch(answers, repoFull, branch, sha) {
		stored, found, hold = BranchCommit{OnBranch: true, CheckedAt: now}, true, branchHold{}
	}
	if found && (stored.OnBranch || hold.stands && !hold.held) {
		observation.reused = true
		return branchRead{answer: branchAnswerOf(stored.OnBranch)}
	}
	if read != RepositoryReadable {
		return branchRead{answer: BranchUnknown}
	}
	// Here the row does not stand by main's rule from its last ask. A held answer asks nothing, and
	// where main's writer asks, a writer moves checked_at as that ask did (ObserveCommitOnBranch).
	prefetched := fetched != nil && ctx.Err() == nil && !fetched.held
	if hold.held && !prefetched {
		observation.reused = true
		if !hold.mainAsks {
			return branchRead{answer: BranchDoesNotCarry}
		}
		if fetched == nil {
			c.logDecision(hold, repoFull, branch, sha)
		}
		return branchRead{answer: BranchDoesNotCarry, held: true, branch: branch, askedAt: *hold.askedAt}
	}
	var answer bool
	var stamp branchStamp
	var askedAt time.Time
	if prefetched {
		answer, err, stamp, askedAt = fetched.onBranch, fetched.err, fetched.stamp, fetched.askedAt
	} else {
		if onDefault {
			c.startRepositoryGeneration(ctx, pool, repoFull, carry, &hold)
			c.logDecision(hold, repoFull, branch, sha)
		}
		stamp, askedAt = hold.current, now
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
	return branchRead{answer: branchAnswerOf(answer), asked: true, marked: hold.marked, mainRule: !onDefault, branch: branch, onBranch: answer, stamp: stamp, askedAt: askedAt}
}

// repositoryIDOf is the GitHub id that this process's, or carry's, fresh metadata read answered for
// repo, and 0 where it holds none.
func (c *Branches) repositoryIDOf(carry *BranchCarry, repo string, now time.Time) int64 {
	if held, fresh := c.get(carry, repo, now); fresh && held.read == RepositoryReadable {
		return held.id
	}
	return 0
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
