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
		insert into commit_pull_reads (repo, sha, not_before, answered) values ($1, $2, $3, true)
		on conflict (repo, sha) do update
			set not_before = case
				when $4 and commit_pull_reads.not_before > $5 then excluded.not_before
				else greatest(commit_pull_reads.not_before, excluded.not_before)
			end, answered = true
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

func AnsweredCommitPulls(ctx context.Context, q store.Queryer, shas []string, now time.Time) (map[[2]string]bool, error) {
	rows, err := q.Query(ctx, `
		select repo, sha, not_before from commit_pull_reads where answered and not_before > $1 and sha = any($2)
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

// CommitPullReadsPerHour bounds the commit-pulls reads (ReadCommitPulls) that one installation's
// budget lets start in any 60 minutes. A read whose GitHub client holds the repository's
// installation in memory (githubapp.Client.KnownInstallation), the one that client's token for the
// repository is minted for, takes the permit of its first request from that installation's budget
// before it sends anything, its token mint included, and starts only while the budget holds fewer
// than this many permits (TakeCommitPullRead). Each request it sends after that takes a permit too,
// each page, each retry, each send again, the read of a fork's parent and the reads of each pull
// request's commits and comparison, but the budget refuses none of them (countCommitPullRead): a
// read the budget let start answers all it read, never part of it. Any other read is not asked, as
// no installation is known without a request: each read a process starts before a request of its
// client resolves the repository's installation, again once the client's entry for it ends, 10
// minutes after the request that fetched it however often reads use it, and again once the client
// forgets it, where a mint of the repository's installation token fails, but for a refused request
// permit, or GitHub refuses any mint of a token scoped to the repository on the same client
// (mintScoped, through githubapp.Client.RepositoryContentsToken, RepositoryContentsAccess and the
// merge window's RepositoryChecksToken); and every read by a repository reader, whose token source
// names each token's installation only once asked. Such a read sends what exact main sends, each
// send counted where the budget can be written and logged uncounted where it cannot. With the other
// calls of a results sweep (branch comparisons, check runs, pull request and commit reads: 572 to
// 980 a sweep), a full budget leaves an hour near 3,000 of the installation's 15,000, past that
// only by the requests below (INFRA-3663).
//
// The budget's minutes can hold more than this many permits, by the requests it counts and does not
// ask for. Let K be the number of reads that send with installation I's token after I's budget
// grants its last first permit before some moment: the reads under way that I's budget let start,
// that grant's read included; and the reads that send on I's token without asking I's budget: those
// that read a fork's parent's pull requests, as a read asks only its own repository's budget; those
// that started unasked, among them the reads a process starts of a repository on I while its
// client holds no entry for it, before the first, after each ends and after each is forgotten, and
// every read by a repository reader; and those asked of another installation whose client's entry
// for the repository changed to I before their first send. The minutes up to that moment hold at
// most CommitPullReadsPerHour + K * P. P bounds the requests of one read: githubPageAttempts *
// (commitPullPages + commitPullPages * commitPullsPerPage * (1 + 2 * maxCommitPages)) = 3 * (10 +
// 300 * 11) = 9,930, the tries of each page of the commit's pull requests and, for each of up to
// 300 pull requests, of the read of the fork's parent and of each page of its commits and of its
// comparison. A read adds up to P, not P - 1, as one that started unasked or on another
// installation's permit took no first permit of I's. A redirect or a send net/http makes again
// takes a permit as well, and no constant bounds those. No read whose client holds I for its
// repository starts again until I's minutes hold fewer than CommitPullReadsPerHour.
//
// Each send takes its permit before it goes, the sends net/http makes again of a request included,
// each asked within the call's own bound (githubapp.WithRESTInstallationPermit), and begins within
// githubapp.InstallationPermitSpan of its permit's grant. A count is granted within
// commitPullCountSpan of reading the database's clock, and a read's first send uses the permit the
// read took before it began where it asks within commitPullPrepaidSpan of that take and moves that
// permit to the minute of its own count where it asks later, so each send begins under a minute
// after the take that counts it read the database's clock. Each permit counts for two minutes more
// than an hour (TakeCommitPullRead), so the budget counts each send that goes within 120 s of that
// read, on a steady clock, or within 60 s across an isolated forward step of up to a minute. A send
// whose headers net/http wrote before its window ended, or as it ended
// (githubapp.WithRESTInstallationPermit), can reach GitHub later and fall outside; nothing enforces
// that bound on a send. A send that failed before it wrote anything can still hold its permit, and
// a send whose count did not finish within its ask's span or commitPullCountSpan goes uncounted, as
// one whose count fails does (commitPullPacing).
const CommitPullReadsPerHour = 2000

// ErrCommitPullPaced is a commit-pulls read the installation's budget did not let start: the read's
// GitHub client holds the repository's installation in memory, and that installation's budget is
// spent or could not be read (startCommitPulls). The read sent no request, a token mint included,
// and answers nothing.
var ErrCommitPullPaced = errors.New("the installation's commit-pulls budget allows no request now")

// TakeCommitPullRead takes one permit from installation's commit-pulls budget for the first request
// of a read, before the read sends anything. It takes nothing and reports false when the 63 minutes
// of the database's clock up to its current minute already hold CommitPullReadsPerHour permits, the
// later requests' permits (countCommitPullRead) among them: the 61 that hold any 60 minutes ending
// in that minute; the one before them, since a permit's sends can go in the minute after its own
// (CommitPullReadsPerHour); and one more, so a forward step of the database's clock of up to a
// minute still counts each permit in every 60 minutes that hold a send of it. An isolated larger
// forward step, of S seconds, can leave out up to max(0, ceil(S/60) - 1) of the oldest of those
// minutes while their sends may still be in the last 60 minutes, so their permits can be taken
// again, once; the step's phase in its minute and each send's lag decide which. The budget is one
// row per installation and minute, shared by every process; an advisory lock per installation
// orders the takes, and the minute is read once the lock is held, so a take that waited charges the
// minute it was granted in.
func TakeCommitPullRead(ctx context.Context, pool *store.Pool, installation int64) (bool, error) {
	return takeCommitPullReadAt(ctx, pool, installation, time.Time{})
}

// takeCommitPullReadAt is TakeCommitPullRead in the minute of at where at is not zero, so a test
// can place takes either side of a clock hour.
func takeCommitPullReadAt(ctx context.Context, pool *store.Pool, installation int64, at time.Time) (bool, error) {
	_, taken, err := takeCommitPullPermit(ctx, pool, installation, at, false, time.Time{})
	return taken, err
}

// countCommitPullRead takes one permit from installation's commit-pulls budget for a request of a
// read the budget did not refuse, however many permits the budget holds. Where from is not zero, it
// gives back one permit installation's budget charged in minute from in the same transaction, so
// the permit a read took before it began moves to the minute its first send is counted in and no
// moment holds both.
func countCommitPullRead(ctx context.Context, pool *store.Pool, installation int64, from time.Time) error {
	_, _, err := takeCommitPullPermit(ctx, pool, installation, time.Time{}, true, from)
	return err
}

// takeCommitPullPermit answers the minute it charged and whether it took the permit.
func takeCommitPullPermit(
	ctx context.Context, pool *store.Pool, installation int64, at time.Time, started bool, from time.Time,
) (time.Time, bool, error) {
	var literal any
	if !at.IsZero() {
		literal = at
	}
	tx, err := duty.BeginFenced(store.WithoutBeforeCommit(ctx), pool, pgx.TxOptions{})
	if err != nil {
		return time.Time{}, false, fmt.Errorf("begin a take from the commit-pulls budget of installation %d: %w", installation, err)
	}
	defer rollbackOnItsOwnContext(ctx, tx)
	if err := lockCommitPullBudget(ctx, tx, installation); err != nil {
		return time.Time{}, false, err
	}
	if started {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, commitPullCountSpan)
		defer cancel()
	}
	var minute time.Time
	if err := tx.QueryRow(ctx, `select date_trunc('minute', coalesce($1::timestamptz, clock_timestamp()))`, literal).Scan(&minute); err != nil {
		return time.Time{}, false, fmt.Errorf("read the database's minute: %w", err)
	}
	if !started {
		var used int64
		if err := tx.QueryRow(ctx, `
			select coalesce(sum(used), 0) from commit_pull_read_minutes
			where installation = $1 and minute >= $2::timestamptz - interval '62 minutes'
		`, installation, minute).Scan(&used); err != nil {
			return time.Time{}, false, fmt.Errorf("read the commit-pulls budget of installation %d: %w", installation, err)
		}
		if used >= CommitPullReadsPerHour {
			return time.Time{}, false, nil
		}
	}
	if _, err := tx.Exec(ctx, `
		insert into commit_pull_read_minutes (installation, minute, used) values ($1, $2, 1)
		on conflict (installation, minute) do update set used = commit_pull_read_minutes.used + 1
	`, installation, minute); err != nil {
		return time.Time{}, false, fmt.Errorf("take a commit-pulls permit of installation %d: %w", installation, err)
	}
	if !from.IsZero() {
		if err := giveBackCommitPullPermit(ctx, tx, installation, from); err != nil {
			return time.Time{}, false, err
		}
	}
	if _, err := tx.Exec(ctx, `
		delete from commit_pull_read_minutes where installation = $1 and minute < $2::timestamptz - interval '1 day'
	`, installation, minute); err != nil {
		return time.Time{}, false, fmt.Errorf("sweep the spent minutes of installation %d: %w", installation, err)
	}
	if err := tx.Commit(ctx); err != nil {
		return time.Time{}, false, fmt.Errorf("commit a take from the commit-pulls budget of installation %d: %w", installation, err)
	}
	return minute, true, nil
}

func lockCommitPullBudget(ctx context.Context, tx pgx.Tx, installation int64) error {
	if _, err := tx.Exec(ctx, `select pg_advisory_xact_lock(hashtext('commit_pull_read_minutes'), hashtext(($1::bigint)::text))`, installation); err != nil {
		return fmt.Errorf("lock the commit-pulls budget of installation %d: %w", installation, err)
	}
	return nil
}

// returnCommitPullPermit gives back one permit installation's budget charged in minute.
func returnCommitPullPermit(ctx context.Context, pool *store.Pool, installation int64, minute time.Time) error {
	tx, err := duty.BeginFenced(store.WithoutBeforeCommit(ctx), pool, pgx.TxOptions{})
	if err != nil {
		return fmt.Errorf("begin a return to the commit-pulls budget of installation %d: %w", installation, err)
	}
	defer rollbackOnItsOwnContext(ctx, tx)
	if err := lockCommitPullBudget(ctx, tx, installation); err != nil {
		return err
	}
	if err := giveBackCommitPullPermit(ctx, tx, installation, minute); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit a return to the commit-pulls budget of installation %d: %w", installation, err)
	}
	return nil
}

// giveBackCommitPullPermit gives back, in tx, which holds installation's budget lock, one permit
// installation's budget charged in minute.
func giveBackCommitPullPermit(ctx context.Context, tx pgx.Tx, installation int64, minute time.Time) error {
	kept, err := tx.Exec(ctx, `
		update commit_pull_read_minutes set used = used - 1 where installation = $1 and minute = $2 and used > 1
	`, installation, minute)
	if err == nil && kept.RowsAffected() == 0 {
		_, err = tx.Exec(ctx, `
			delete from commit_pull_read_minutes where installation = $1 and minute = $2 and used = 1
		`, installation, minute)
	}
	if err != nil {
		return fmt.Errorf("give back a commit-pulls permit of installation %d: %w", installation, err)
	}
	return nil
}

// commitPullPrepaidSpan bounds how long after its take a read's first send may use the permit
// startCommitPulls took in the minute it was taken in: that permit is granted at the send's ask,
// and the send begins within githubapp.InstallationPermitSpan of the grant, so under a minute after
// the take read the database's clock (CommitPullReadsPerHour). A first send asked later moves the
// permit to the minute of its own count (countCommitPullRead).
const commitPullPrepaidSpan = 10 * time.Second

// commitPullCountSpan bounds a count's work once it holds the budget's lock and has read the
// database's clock (countCommitPullRead), so its permit is granted within it of that read and the
// send it lets go begins under a minute after the read (CommitPullReadsPerHour). A count that runs
// out takes nothing, and its send goes uncounted (commitPullPacing).
const commitPullCountSpan = 5 * time.Second

// commitPullSettleTimeout bounds the give-back of a permit no send used (commitPullPacing.settle),
// which runs past its caller's end, so a caller that left does not leave the permit counted.
const commitPullSettleTimeout = 5 * time.Second

// commitPullPacing is one commit-pulls read's permits (githubapp.WithRESTInstallationPermit).
// startCommitPulls asks the budget of the installation the read's client holds for the repository
// (known) before the read sends anything. Each send then takes a permit before it goes, whatever
// the budget holds (countCommitPullRead), but for the read's first. A first send with known's token
// uses the permit startCommitPulls took (paidAt, a minute of the database's clock paidIn), in its
// minute where it asks within commitPullPrepaidSpan of the take and moved to the minute of its own
// count where it asks later; one with a token that names no installation uses it the same way, as
// the budget can count that send on no other installation; and one with another installation's
// token, as where the client's entry for the repository changed during the read, gives the read's
// permit back (settle) before it is counted on that installation, so no commit leaves the read
// holding a permit of each. That give-back comes before the count reads the database's clock, so
// it takes time from the send's ask, not from the minute the send has after that read. A give-back
// that fails, as where it waits past commitPullSettleTimeout on the read's installation's lock,
// leaves the read's permit in its minute, logged, and the send is still counted on the other
// installation, so the read then holds a permit of each. used is whether the read's permit is used
// or given back. No send is refused; one that cannot be counted is still sent, and logged, and a
// move that fails leaves the read's permit in its minute.
type commitPullPacing struct {
	pool   *store.Pool
	known  int64
	paidAt time.Time
	paidIn time.Time
	asked  atomic.Bool
	used   atomic.Bool
}

// startCommitPulls is the pacing of a commit-pulls read, asked before the read sends anything.
// installation is the one the read's GitHub client holds in memory for the repository
// (githubapp.Client.KnownInstallation), which the read's token is minted for, or 0 where it holds
// none. Where it is known, startCommitPulls takes the permit of the read's first request from that
// installation's budget (TakeCommitPullRead), and answers ErrCommitPullPaced where the budget is
// spent or cannot be read. Where none is known, the read starts unasked: no installation is known
// without a request, and a refusal after the installation lookup and token mint would leave a later
// read to send them again. No installation is stored for a later process to ask, since the
// client's own entry is the one its token is minted for, and a stored one could name a budget the
// read does not send on once GitHub moves the repository to another installation.
func startCommitPulls(ctx context.Context, pool *store.Pool, installation int64) (*commitPullPacing, error) {
	pacing := &commitPullPacing{pool: pool}
	if installation <= 0 {
		return pacing, nil
	}
	paidAt := time.Now()
	minute, taken, err := takeCommitPullPermit(ctx, pool, installation, time.Time{}, false, time.Time{})
	if err != nil {
		slog.Warn("dispatch delivery: the commit-pulls budget was not read; the read does not start",
			"installation", installation, "error", err)
		return nil, fmt.Errorf("%w: %w", ErrCommitPullPaced, err)
	}
	if !taken {
		return nil, ErrCommitPullPaced
	}
	pacing.known, pacing.paidAt, pacing.paidIn = installation, paidAt, minute
	return pacing, nil
}

func (p *commitPullPacing) permit(ctx context.Context, installation int64) error {
	var from time.Time
	paid := !p.asked.Swap(true) && !p.paidAt.IsZero()
	if paid && (installation <= 0 || installation == p.known) && !p.used.Swap(true) {
		if time.Since(p.paidAt) < commitPullPrepaidSpan {
			return nil
		}
		installation, from = p.known, p.paidIn
	}
	if paid && from.IsZero() {
		p.settle(ctx)
	}
	err := errCommitPullOfNoInstallation
	if installation > 0 {
		err = countCommitPullRead(ctx, p.pool, installation, from)
	}
	switch {
	case err != nil && !from.IsZero():
		slog.Warn("dispatch delivery: a commit-pulls request is sent on its read's permit, left in the minute it was taken in",
			"installation", installation, "error", err)
	case err != nil:
		slog.Warn("dispatch delivery: a commit-pulls request is sent without its permit counted",
			"installation", installation, "error", err)
	}
	return nil
}

// settle gives back the permit startCommitPulls took where no send used it: at the read's first
// send, before that send is counted, where it goes with another installation's token (permit); and
// at the read's end, where the read's first request never went, as where a held rate limit or a
// failed token mint stopped it. It runs past ctx's end, within commitPullSettleTimeout, so a caller
// that left during the read still gets the permit back.
func (p *commitPullPacing) settle(ctx context.Context) {
	if p.paidAt.IsZero() || p.used.Swap(true) {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), commitPullSettleTimeout)
	defer cancel()
	if err := returnCommitPullPermit(ctx, p.pool, p.known, p.paidIn); err != nil {
		slog.Warn("dispatch delivery: a commit-pulls permit no request used was not given back",
			"installation", p.known, "error", err)
	}
}

var errCommitPullOfNoInstallation = errors.New("the request's token names no installation")
