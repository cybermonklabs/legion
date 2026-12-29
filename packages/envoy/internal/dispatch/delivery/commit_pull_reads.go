package delivery

import (
	"cmp"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/fnv"
	"log/slog"
	"slices"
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
	tx, err := duty.BeginFenced(store.WithoutBeforeCommit(ctx), pool, pgx.TxOptions{})
	if err != nil {
		return err
	}
	defer rollbackOnItsOwnContext(ctx, tx)
	if _, err := tx.Exec(ctx, sql, args...); err != nil {
		return err
	}
	return tx.Commit(ctx)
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

// AnsweredCommitPulls passes over an answer held for good where a result was recorded at its
// commit a day or more after it, so the next read asks GitHub once: a pull request opened at the
// commit while its event was lost is found then (INFRA-3663). Only a result whose commit is of the
// answer's repository counts, or one that names no repository (check_results.commit_repo null, as
// every result recorded before that column was), which may be of any repository at that commit.
func AnsweredCommitPulls(ctx context.Context, q store.Queryer, shas []string, now time.Time) (map[[2]string]bool, error) {
	rows, err := q.Query(ctx, `
		select held.repo, held.sha, held.not_before from commit_pull_reads held
		where held.answered and held.not_before > $1 and held.sha = any($2)
			and not (held.not_before = $3 and held.answered_at is not null and exists (
				select from check_results result
				where result.commit_sha = held.sha and result.created_at >= held.answered_at + interval '24 hours'
					and (result.commit_repo is null or lower(result.commit_repo) = lower(held.repo))
			))
	`, now, shas, CommitPullHeldForGood)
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

// CommitPullHeldForGood ends the hold of an answer naming no pull request headed at its commit,
// made while pull request events arrive: a moment no clock reaches, so the answer stands until a
// head stored at the commit ends it (upsertPullRequestHeadInTx's endCommitPullReads), a result
// recorded at the commit a day or more after the answer asks again (AnsweredCommitPulls), or the
// backstop reads it again (TakeCommitPullRereads). It is a finite moment, not Postgres' infinity,
// which pgx cannot scan into a time.Time (INFRA-3663).
var CommitPullHeldForGood = time.Date(9999, 12, 31, 0, 0, 0, 0, time.UTC)

// CommitPullReadsPerHour bounds the requests the commit-pulls reads (ReadCommitPulls) send with
// one installation's token in any 60 minutes: each page, each retry, and each read of a fork's
// parent or of a parent's pull request takes one permit. With the other calls of a results sweep
// (branch comparisons, check runs, pull request and commit reads: 572 to 980 a sweep), an hour
// stays at or under about 3,000 of the installation's 15,000 (INFRA-3663).
//
// The transport can send a request again below its permit, and that send is recorded when the
// transport reports it, whatever the budget holds (commitPullPacing), so an hour can hold a few
// sends more than this. net/http sends an idempotent request again only after a send on a reused
// HTTP/1 connection failed before an answer, on another connection; it keeps 2 idle connections
// per host, and a send on a new connection is not sent again. HTTP/2 sends again only a request
// GitHub refused unprocessed (REFUSED_STREAM, or a stream GOAWAY left out), at most 7 times.
const CommitPullReadsPerHour = 2000

// CommitPullRereadsPerHour is how many stored answers of each account the backstop reads again an
// hour (TakeCommitPullRereads). Its reads take their permits from the same budget.
const CommitPullRereadsPerHour = 30

// ErrCommitPullPaced is a commit-pulls read the installation's budget did not allow: a request the
// read needed found the budget spent, or the budget could not be read. The read answers nothing.
var ErrCommitPullPaced = errors.New("the installation's commit-pulls budget allows no request now")

// TakeCommitPullRead takes one permit from installation's commit-pulls budget for one request
// about to be sent. It takes nothing and reports false when the 61 minutes of the database's clock
// up to its current minute, which hold any 60 minutes that end in that minute, already hold
// CommitPullReadsPerHour permits. The budget is one row per installation and minute, shared by
// every process; an advisory lock per installation orders the takes, and the minute is read once
// the lock is held, so a take that waited charges the minute it was granted in.
func TakeCommitPullRead(ctx context.Context, pool *store.Pool, installation int64) (bool, error) {
	return takeCommitPullRead(ctx, pool, installation, time.Time{}, false)
}

// takeCommitPullReadAt is TakeCommitPullRead in the minute of at where at is not zero, so a test
// can place takes either side of a clock hour.
func takeCommitPullReadAt(ctx context.Context, pool *store.Pool, installation int64, at time.Time) (bool, error) {
	return takeCommitPullRead(ctx, pool, installation, at, false)
}

// takeCommitPullRead is TakeCommitPullRead; with sent, it records a request that has gone already
// whatever the budget holds, so a full budget refuses the takes after it until its minutes pass.
func takeCommitPullRead(ctx context.Context, pool *store.Pool, installation int64, at time.Time, sent bool) (bool, error) {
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
		where installation = $1 and minute >= $2::timestamptz - interval '60 minutes'
	`, installation, minute).Scan(&used); err != nil {
		return false, fmt.Errorf("read the commit-pulls budget of installation %d: %w", installation, err)
	}
	if used >= CommitPullReadsPerHour && !sent {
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
// request the read is about to send takes one permit of its token's installation. A take that
// fails, or a request whose token names no installation, is refused as a spent budget is, so a
// budget that cannot be read sends nothing. A send the transport made again below the permit
// (resent) has gone already: it is recorded whatever the budget holds, and a record that fails is
// logged.
type commitPullPacing struct {
	pool    *store.Pool
	refused atomic.Bool
}

func (p *commitPullPacing) permit(ctx context.Context, installation int64, resent bool) error {
	if resent {
		if _, err := takeCommitPullRead(ctx, p.pool, installation, time.Time{}, true); err != nil {
			slog.Warn("dispatch delivery: a request the transport sent again is not in the commit-pulls budget",
				"installation", installation, "error", err)
		}
		return nil
	}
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

// CommitPullReread is one stored answer the backstop reads again (TakeCommitPullRereads): the
// repository and commit of the answer, and the issue of the newest result recorded at it.
type CommitPullReread struct {
	Repo, SHA, Issue string
}

// TakeCommitPullRereads is the backstop for a pull request event that never came. Once an hour
// across processes, by the database's clock, it picks up to perAccount answers of each account held
// for good and answered a day or more ago, of commits with a result of their repository (or of no
// named repository) recorded in the last 30 days, the answer read longest ago first, and marks each
// picked now (commit_pull_reads.reread_at), so an answer whose read fails or is paced goes behind
// the others. The caller reads each from GitHub. Outside its hour it picks nothing.
func TakeCommitPullRereads(ctx context.Context, pool *store.Pool, perAccount int) ([]CommitPullReread, error) {
	tx, err := duty.BeginFenced(store.WithoutBeforeCommit(ctx), pool, pgx.TxOptions{})
	if err != nil {
		return nil, fmt.Errorf("begin the backstop of stored answers: %w", err)
	}
	defer rollbackOnItsOwnContext(ctx, tx)
	var due bool
	err = tx.QueryRow(ctx, `
		insert into commit_pull_answer_rereads (name, released_at) values ('backstop', now())
		on conflict (name) do update set released_at = excluded.released_at
			where commit_pull_answer_rereads.released_at <= excluded.released_at - interval '1 hour'
		returning true
	`).Scan(&due)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("take the backstop's turn: %w", err)
	}
	rows, err := tx.Query(ctx, `
		with picked as (
			select repo, sha, issue from (
				select held.repo, held.sha, latest.check_issue_key as issue, row_number() over (
					partition by lower(split_part(held.repo, '/', 1))
					order by greatest(held.answered_at, held.reread_at), held.repo, held.sha
				) as place
				from commit_pull_reads held
				cross join lateral (
					select result.check_issue_key from check_results result
					where result.commit_sha = held.sha and result.created_at > now() - interval '30 days'
						and (result.commit_repo is null or lower(result.commit_repo) = lower(held.repo))
					order by result.created_at desc
					limit 1
				) latest
				where held.answered and held.not_before = $1 and held.answered_at < now() - interval '24 hours'
			) oldest where place <= $2
		)
		update commit_pull_reads set reread_at = now() from picked
		where commit_pull_reads.repo = picked.repo and commit_pull_reads.sha = picked.sha
		returning picked.repo, picked.sha, picked.issue
	`, CommitPullHeldForGood, perAccount)
	var picks []CommitPullReread
	var pick CommitPullReread
	if err == nil {
		_, err = pgx.ForEachRow(rows, []any{&pick.Repo, &pick.SHA, &pick.Issue}, func() error {
			picks = append(picks, pick)
			return nil
		})
	}
	if err != nil {
		return nil, fmt.Errorf("pick the oldest stored answers: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("commit the backstop's picks: %w", err)
	}
	slices.SortFunc(picks, func(a, b CommitPullReread) int {
		return cmp.Or(strings.Compare(a.Repo, b.Repo), strings.Compare(a.SHA, b.SHA))
	})
	return picks, nil
}
