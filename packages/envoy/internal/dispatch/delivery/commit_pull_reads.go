package delivery

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/fnv"
	"strconv"
	"strings"
	"sync"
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
// commit while its event was lost is found then (INFRA-3663).
func AnsweredCommitPulls(ctx context.Context, q store.Queryer, shas []string, now time.Time) (map[[2]string]bool, error) {
	rows, err := q.Query(ctx, `
		select held.repo, held.sha, held.not_before from commit_pull_reads held
		where held.answered and held.not_before > $1 and held.sha = any($2)
			and not (held.not_before = $3 and held.answered_at is not null and exists (
				select from check_results result
				where result.commit_sha = held.sha and result.created_at >= held.answered_at + interval '24 hours'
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
// backstop releases it (RereadOldestCommitPullAnswers). It is a finite moment, not Postgres'
// infinity, which pgx cannot scan into a time.Time (INFRA-3663).
var CommitPullHeldForGood = time.Date(9999, 12, 31, 0, 0, 0, 0, time.UTC)

// CommitPullReadsPerHour bounds the commit-pulls reads of the results read on one installation in
// any 60 minutes. With the other calls of a results sweep (branch comparisons, check runs, pull
// request and commit reads: 572 to 980 a sweep), an hour stays at or under about 3,000 of the
// installation's 15,000 (INFRA-3663).
const CommitPullReadsPerHour = 2000

// CommitPullRereadsPerHour is how many stored answers of each account the backstop releases an hour.
const CommitPullRereadsPerHour = 30

// TakeCommitPullRead takes one commit-pulls read from account's budget at now. It takes nothing
// and reports false when the 61 clock minutes up to now's, which hold any 60 minutes that end in
// now's minute, already hold CommitPullReadsPerHour reads. The budget is one row per account and
// minute, shared by every process, and an advisory lock per account orders the takes. account is
// the owner of the repository, which names the App's installation.
func TakeCommitPullRead(ctx context.Context, pool *store.Pool, account string, now time.Time) (bool, error) {
	account = strings.ToLower(account)
	tx, err := duty.BeginFenced(store.WithoutBeforeCommit(ctx), pool, pgx.TxOptions{})
	if err != nil {
		return false, fmt.Errorf("begin a take from the commit-pulls budget of %s: %w", account, err)
	}
	defer rollbackOnItsOwnContext(ctx, tx)
	if _, err := tx.Exec(ctx, `select pg_advisory_xact_lock(hashtext('commit_pull_read_minutes'), hashtext($1::text))`, account); err != nil {
		return false, fmt.Errorf("lock the commit-pulls budget of %s: %w", account, err)
	}
	var used int64
	if err := tx.QueryRow(ctx, `
		select coalesce(sum(used), 0) from commit_pull_read_minutes
		where account = $1 and minute >= date_trunc('minute', $2::timestamptz) - interval '60 minutes'
	`, account, now).Scan(&used); err != nil {
		return false, fmt.Errorf("read the commit-pulls budget of %s: %w", account, err)
	}
	if used >= CommitPullReadsPerHour {
		return false, nil
	}
	if _, err := tx.Exec(ctx, `
		insert into commit_pull_read_minutes (account, minute, used) values ($1, date_trunc('minute', $2::timestamptz), 1)
		on conflict (account, minute) do update set used = commit_pull_read_minutes.used + 1
	`, account, now); err != nil {
		return false, fmt.Errorf("take a commit-pulls read of %s: %w", account, err)
	}
	if _, err := tx.Exec(ctx, `
		delete from commit_pull_read_minutes where account = $1 and minute < date_trunc('minute', $2::timestamptz) - interval '1 day'
	`, account, now); err != nil {
		return false, fmt.Errorf("sweep the spent minutes of %s: %w", account, err)
	}
	if err := tx.Commit(ctx); err != nil {
		return false, fmt.Errorf("commit a take from the commit-pulls budget of %s: %w", account, err)
	}
	return true, nil
}

// ErrCommitPullPaced is a commit-pulls read the installation's budget did not allow.
var ErrCommitPullPaced = errors.New("the installation's commit-pulls budget allows no request now")

func takeCommitPullReadAt(ctx context.Context, pool *store.Pool, installation int64, at time.Time) (bool, error) {
	return TakeCommitPullRead(ctx, pool, strconv.FormatInt(installation, 10), at)
}

// RereadOldestCommitPullAnswers is the backstop for a pull request event that never came. Once an
// hour across processes, it ends the holds of up to perAccount answers of each account held for
// good, oldest answer first, of commits with a result recorded in the last 30 days and answered a
// day or more ago, so the next results read asks GitHub about them. It reports how many it ended.
func RereadOldestCommitPullAnswers(ctx context.Context, pool *store.Pool, now time.Time, perAccount int) (int64, error) {
	tx, err := duty.BeginFenced(store.WithoutBeforeCommit(ctx), pool, pgx.TxOptions{})
	if err != nil {
		return 0, fmt.Errorf("begin the backstop of stored answers: %w", err)
	}
	defer rollbackOnItsOwnContext(ctx, tx)
	var due bool
	err = tx.QueryRow(ctx, `
		insert into commit_pull_answer_rereads (name, released_at) values ('backstop', $1)
		on conflict (name) do update set released_at = excluded.released_at
			where commit_pull_answer_rereads.released_at <= excluded.released_at - interval '1 hour'
		returning true
	`, now).Scan(&due)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, nil
	}
	if err != nil {
		return 0, fmt.Errorf("take the backstop's turn: %w", err)
	}
	tag, err := tx.Exec(ctx, `
		update commit_pull_reads set not_before = $1 where (repo, sha) in (
			select repo, sha from (
				select held.repo, held.sha, row_number() over (
					partition by lower(split_part(held.repo, '/', 1)) order by held.answered_at, held.repo, held.sha
				) as place
				from commit_pull_reads held
				where held.answered and held.not_before = $2 and held.answered_at < now() - interval '24 hours'
					and exists (
						select from check_results result
						where result.commit_sha = held.sha and result.created_at > now() - interval '30 days'
					)
			) oldest where place <= $3
		)
	`, now, CommitPullHeldForGood, perAccount)
	if err != nil {
		return 0, fmt.Errorf("release the oldest stored answers: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, fmt.Errorf("commit the backstop's release: %w", err)
	}
	return tag.RowsAffected(), nil
}
