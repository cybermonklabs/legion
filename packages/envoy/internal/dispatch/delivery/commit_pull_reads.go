package delivery

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/fnv"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const CommitPullReadStaleAfter = 5 * time.Minute

const CommitPullSettledFor = time.Hour

// CommitPullHeldMost bounds the hold of an answer that names no pull request headed at its
// commit: each hold ends between half of it and all of it after its claim, spread by the commit
// and the claim (CommitPullHeldUntil), so 36 h or more and under 72 h. The next day's results
// sweep finds such a commit still held and asks GitHub nothing about it; with 12 to 24 h, a sweep
// 15 h or more after the last asked about most result commits again, 5,599 to 7,240 calls on one
// installation (INFRA-3663). A head stored at the commit ends the hold at once
// (upsertPullRequestHeadInTx's endCommitPullReads). A stored ETag cannot replace the hold: each
// pull request in GitHub's answer embeds its repository's pushed_at, so the answer and its ETag
// change at every push to the repository.
const CommitPullHeldMost = 72 * time.Hour

const commitPullHeldSpread = uint32(CommitPullHeldMost / 2 / time.Second)

// CommitPullHeldUntil spreads the end of a hold by the commit and the second of its claim, so a
// commit held again draws a new length. Spread by the commit alone, each commit kept its length,
// and daily sweeps brought the commits due every second day and those due every third day due
// together at every sixth day's sweep.
func CommitPullHeldUntil(sha string, claimed time.Time) time.Time {
	hash := fnv.New32a()
	_, _ = hash.Write(binary.BigEndian.AppendUint64(nil, uint64(claimed.Unix())))
	_, _ = hash.Write([]byte(sha))
	return claimed.Add(CommitPullHeldMost/2 + time.Duration(hash.Sum32()%commitPullHeldSpread)*time.Second)
}

type CommitPullHold int

const (
	CommitPullUnheld CommitPullHold = iota
	CommitPullInFlight
	CommitPullCompleted
	CommitPullFailed
)

func (h CommitPullHold) String() string {
	switch h {
	case CommitPullInFlight:
		return "in flight"
	case CommitPullCompleted:
		return "completed"
	case CommitPullFailed:
		return "failed"
	default:
		return "unheld"
	}
}

type CommitPullReads struct {
	mu          sync.Mutex
	holds       map[commitPullKey]commitPullEntry
	completions uint64
}

func (c *CommitPullReads) CacheState() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return fmt.Sprintf("holds=%+v completions=%d", c.holds, c.completions)
}

type commitPullEntry struct {
	hold    CommitPullHold
	claimed time.Time
	until   time.Time
	ended   uint64
}

const commitPullReadSweepAt = 1024

type commitPullKey struct {
	repo string
	sha  string
}

func (c *CommitPullReads) Claim(repoFull, sha string, now time.Time) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	key := commitPullKey{repo: repoFull, sha: sha}
	if c.heldLocked(key, now) != CommitPullUnheld {
		return false
	}
	if c.holds == nil {
		c.holds = map[commitPullKey]commitPullEntry{}
	} else if len(c.holds) >= commitPullReadSweepAt {
		for swept, entry := range c.holds {
			if !now.Before(entry.until) {
				delete(c.holds, swept)
			}
		}
	}
	c.holds[key] = commitPullEntry{hold: CommitPullInFlight, claimed: now, until: now.Add(CommitPullReadStaleAfter)}
	return true
}

func (c *CommitPullReads) Held(repoFull, sha string, now time.Time) CommitPullHold {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.heldLocked(commitPullKey{repo: repoFull, sha: sha}, now)
}

func (c *CommitPullReads) Refuses(repoFull, sha string, now time.Time) bool {
	return c.Held(repoFull, sha, now) != CommitPullUnheld
}

func (c *CommitPullReads) heldLocked(key commitPullKey, now time.Time) CommitPullHold {
	entry, found := c.holds[key]
	if !found || !now.Before(entry.until) {
		return CommitPullUnheld
	}
	return entry.hold
}

func (c *CommitPullReads) Completions() uint64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.completions
}

func (c *CommitPullReads) CompletedSince(repoFull, sha string, now time.Time, mark uint64) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	key := commitPullKey{repo: repoFull, sha: sha}
	return c.heldLocked(key, now) == CommitPullCompleted && c.holds[key].ended > mark
}

func (c *CommitPullReads) Complete(repoFull, sha string, claimed time.Time) (time.Time, bool) {
	return c.end(repoFull, sha, claimed, CommitPullCompleted)
}

func (c *CommitPullReads) Fail(repoFull, sha string, claimed time.Time) {
	c.end(repoFull, sha, claimed, CommitPullFailed)
}

func (c *CommitPullReads) Release(repoFull, sha string, claimed time.Time) {
	c.end(repoFull, sha, claimed, CommitPullUnheld)
}

func (c *CommitPullReads) end(repoFull, sha string, claimed time.Time, hold CommitPullHold) (time.Time, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	key := commitPullKey{repo: repoFull, sha: sha}
	entry, found := c.holds[key]
	if !found || entry.hold != CommitPullInFlight || !entry.claimed.Equal(claimed) {
		return time.Time{}, false
	}
	if hold == CommitPullUnheld {
		delete(c.holds, key)
		return time.Time{}, true
	}
	if hold == CommitPullCompleted {
		c.completions++
		entry.ended = c.completions
	}
	entry.hold = hold
	c.holds[key] = entry
	return entry.until, true
}

func (c *CommitPullReads) Settle(repoFull, sha string, now time.Time) (time.Time, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	key := commitPullKey{repo: repoFull, sha: sha}
	if entry, found := c.holds[key]; found && (entry.hold != CommitPullInFlight || !entry.claimed.Equal(now)) {
		return time.Time{}, false
	}
	if c.holds == nil {
		c.holds = map[commitPullKey]commitPullEntry{}
	}
	c.completions++
	until := now.Add(CommitPullSettledFor)
	c.holds[key] = commitPullEntry{hold: CommitPullCompleted, claimed: now, until: until, ended: c.completions}
	return until, true
}

func RecordCommitPullAnswered(ctx context.Context, pool *store.Pool, repoFull, sha string, notBefore, now time.Time, renamed bool) error {
	if err := execDiscoveryWrite(ctx, pool, `
		insert into commit_pull_reads (repo, sha, not_before, answered, answered_at) values ($1, $2, $3, true, now())
		on conflict (repo, sha) do update
			set not_before = case
				when $4 and commit_pull_reads.not_before > $5 then excluded.not_before
				else greatest(commit_pull_reads.not_before, excluded.not_before)
			end, answered = true, answered_at = now()
	`, repoFull, sha, notBefore, renamed, now.Add(CommitPullSettledFor)); err != nil {
		return fmt.Errorf("record the answered read of %s at %s: %w", repoFull, sha, err)
	}
	if err := execDiscoveryWrite(ctx, pool, `
		delete from commit_pull_reads where (repo, sha) in (
			select repo, sha from commit_pull_reads where not_before <= $1 for update skip locked
		)
	`, now); err != nil {
		return fmt.Errorf("sweep the expired answered reads: %w", err)
	}
	return nil
}

func execDiscoveryWrite(ctx context.Context, pool *store.Pool, sql string, args ...any) error {
	return duty.WriteFenced(store.WithoutBeforeCommit(ctx), pool, pgx.TxOptions{}, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, sql, args...)
		return err
	})
}

func endCommitPullReads(ctx context.Context, tx pgx.Tx, repoFull, sha string) error {
	var held bool
	if err := tx.QueryRow(ctx, `
		select exists (select 1 from commit_pull_reads where sha = $2 and lower(repo) = lower($1))
	`, repoFull, sha).Scan(&held); err != nil {
		return fmt.Errorf("read the holds of %s at %s: %w", repoFull, sha, err)
	}
	if !held {
		return nil
	}
	if _, err := tx.Exec(ctx, `delete from commit_pull_reads where sha = $2 and lower(repo) = lower($1)`, repoFull, sha); err != nil {
		return fmt.Errorf("end the holds of %s at %s: %w", repoFull, sha, err)
	}
	return nil
}

// AnsweredCommitPulls finds unexpired answers. A result recorded at the same repository and
// commit at least a day after the answer can end the hold early. A result without a recorded
// repository can match any repository at the commit.
func AnsweredCommitPulls(ctx context.Context, q store.Queryer, shas []string, now time.Time) (map[[2]string]bool, error) {
	rows, err := q.Query(ctx, `
		select held.repo, held.sha, held.not_before from commit_pull_reads held
		where held.answered and held.not_before > $1 and held.sha = any($2)
			and not exists (
				select from check_results result
				where result.commit_sha = held.sha
					and result.created_at >= held.answered_at + interval '24 hours'
					and result.created_at < held.not_before
					and (result.commit_repo is null or lower(result.commit_repo) = lower(held.repo))
			)
	`, now, shas)
	earliest := map[[2]string]time.Time{}
	var repo, sha string
	var until time.Time
	if err == nil {
		_, err = pgx.ForEachRow(rows, []any{&repo, &sha, &until}, func() error {
			pair := [2]string{strings.ToLower(repo), sha}
			if first, found := earliest[pair]; !found || until.Before(first) {
				earliest[pair] = until
			}
			return nil
		})
	}
	if err != nil {
		return nil, fmt.Errorf("read the answered reads of %d commits: %w", len(shas), err)
	}
	answered := make(map[[2]string]bool, len(earliest))
	for pair, until := range earliest {
		answered[pair] = until.After(now.Add(CommitPullSettledFor))
	}
	return answered, nil
}

// CommitPullReadsPerHour bounds the requests the commit-pulls reads (ReadCommitPulls) send with
// one installation's token in any 60 minutes: each page, each retry, and each read of a fork's
// parent or of a parent's pull request takes one permit. With the other calls of a results sweep
// (branch comparisons, check runs, pull request and commit reads: 572 to 980 a sweep), an hour
// stays at or under about 3,000 of the installation's 15,000 (INFRA-3663).
//
// Each send takes its permit before it goes, the sends net/http makes again of a request included
// (githubapp.WithRESTInstallationPermit), and an attempt asks no permit once its context has
// recorded its end, githubapp.InstallationPermitSpan (under a minute) after its first ask. Each
// permit counts for two minutes more than an hour (TakeCommitPullRead), so no 60 minutes hold more
// sends than this while each send goes within 120 s of the moment its take read the database's
// clock, on a steady clock, or within 60 s across an isolated forward step of up to a minute. A send
// net/http began to write before its attempt's end can go later and can fall outside; nothing
// enforces that bound on a send. A send that failed before it wrote anything can still hold its
// permit.
const CommitPullReadsPerHour = 2000

// ErrCommitPullPaced is a commit-pulls read the installation's budget did not allow: a request the
// read needed found the budget spent, or the budget could not be read. The read answers nothing.
var ErrCommitPullPaced = errors.New("the installation's commit-pulls budget allows no request now")

// TakeCommitPullRead takes one permit from installation's commit-pulls budget for one request
// about to be sent. It takes nothing and reports false when the 63 minutes of the database's clock
// up to its current minute already hold CommitPullReadsPerHour permits: the 61 that hold any 60
// minutes ending in that minute; the one before them, since a permit's sends can go in the minute
// after its own (CommitPullReadsPerHour); and one more, so a forward step of the database's clock
// of up to a minute still counts each permit in every 60 minutes that hold a send of it. An isolated
// larger forward step, of S seconds, can leave out up to max(0, ceil(S/60) - 1) of the oldest of
// those minutes while their sends may still be in the last 60 minutes, so their permits can be
// taken again, once; the step's phase in its minute and each send's lag decide which. The budget is
// one row per installation and minute, shared by every process; an advisory lock per installation
// orders the takes, and the minute is read once the lock is held, so a take that waited charges the
// minute it was granted in.
func TakeCommitPullRead(ctx context.Context, pool *store.Pool, installation int64) (bool, error) {
	return takeCommitPullReadAt(ctx, pool, installation, time.Time{})
}

// takeCommitPullReadAt is TakeCommitPullRead in the minute of at where at is not zero, so a test
// can place takes either side of a clock hour.
func takeCommitPullReadAt(ctx context.Context, pool *store.Pool, installation int64, at time.Time) (bool, error) {
	var literal any
	if !at.IsZero() {
		literal = at
	}
	tx, err := duty.BeginFenced(store.WithoutBeforeCommit(ctx), pool, pgx.TxOptions{})
	if err != nil {
		return false, fmt.Errorf("begin a take from the commit-pulls budget of installation %d: %w", installation, err)
	}
	defer rollbackOnItsOwnContext(ctx, tx)
	if _, err := tx.Exec(ctx, `select pg_advisory_xact_lock(hashtext('commit_pull_read_minutes'), hashtext(($1::bigint)::text))`, installation); err != nil {
		return false, fmt.Errorf("lock the commit-pulls budget of installation %d: %w", installation, err)
	}
	var minute time.Time
	if err := tx.QueryRow(ctx, `select date_trunc('minute', coalesce($1::timestamptz, clock_timestamp()))`, literal).Scan(&minute); err != nil {
		return false, fmt.Errorf("read the database's minute: %w", err)
	}
	var used int64
	if err := tx.QueryRow(ctx, `
		select coalesce(sum(used), 0) from commit_pull_read_minutes
		where installation = $1 and minute >= $2::timestamptz - interval '62 minutes'
	`, installation, minute).Scan(&used); err != nil {
		return false, fmt.Errorf("read the commit-pulls budget of installation %d: %w", installation, err)
	}
	if used >= CommitPullReadsPerHour {
		return false, nil
	}
	if _, err := tx.Exec(ctx, `
		insert into commit_pull_read_minutes (installation, minute, used) values ($1, $2, 1)
		on conflict (installation, minute) do update set used = commit_pull_read_minutes.used + 1
	`, installation, minute); err != nil {
		return false, fmt.Errorf("take a commit-pulls permit of installation %d: %w", installation, err)
	}
	if _, err := tx.Exec(ctx, `
		delete from commit_pull_read_minutes where installation = $1 and minute < $2::timestamptz - interval '1 day'
	`, installation, minute); err != nil {
		return false, fmt.Errorf("sweep the spent minutes of installation %d: %w", installation, err)
	}
	if err := tx.Commit(ctx); err != nil {
		return false, fmt.Errorf("commit a take from the commit-pulls budget of installation %d: %w", installation, err)
	}
	return true, nil
}

// commitPullPacing is one commit-pulls read's permit (githubapp.WithRESTInstallationPermit): each
// request the read is about to send, and each send of it again, takes one permit of its token's
// installation. A take that fails, or a request whose token names no installation, is refused as a
// spent budget is, so a budget that cannot be read sends nothing.
type commitPullPacing struct {
	pool    *store.Pool
	refused atomic.Bool
}

func (p *commitPullPacing) permit(ctx context.Context, installation int64) error {
	if installation <= 0 {
		p.refused.Store(true)
		return ErrCommitPullPaced
	}
	allowed, err := TakeCommitPullRead(ctx, p.pool, installation)
	if err != nil {
		slog.Warn("dispatch delivery: the commit-pulls budget was not read; the request is not sent",
			"installation", installation, "error", err)
		p.refused.Store(true)
		return fmt.Errorf("%w: %w", ErrCommitPullPaced, err)
	}
	if !allowed {
		p.refused.Store(true)
		return ErrCommitPullPaced
	}
	return nil
}
