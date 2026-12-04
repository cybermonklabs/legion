package delivery

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/ratelimit"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// merger_fill.go asks GitHub who merged each merged pull request whose row names no merger
// (pull_request_heads.merged_by), which an issue's read names as the merge's maker (dispatch://
// INFRA-7682, R2). A `pull_request` envelope names the merger and the head write stores it
// (upsertHeadRow); the fill is for every row no such envelope reached: one merged before this
// release, one whose event was lost, one a commit's pull request list wrote (it names no merger).
//
// It is the last step of every reconcile pass (Reconcile.runOnce), whatever the delivery settings
// say, and runs under the lease that pass holds, so one process fills at a time and it takes no
// lease caller of its own. It reads each row with one GET /repos/{owner}/{repo}/pulls/{number},
// asked once (fetchPullRequestPayloadOnce), under the repository's canonical name, since the App
// answers 404 for the installation of a name its repository was renamed away from.
//
// Its reads are bounded across every process, before each is sent: MergerFillReadsPerMinute GitHub
// requests in one minute of the database's clock, each redirect, installation lookup and token
// mint counted as one, as the server's rate accounting counts them (githubrate's counting
// transport, once a RoundTrip). The pass puts a request allowance on its context
// (githubapp.WithRequestAllowance), which takes each request from the row mergerFillAllowance of
// github_request_allowances in one statement (takeMergerFillRequest) and refuses the request,
// sending nothing, once the minute's count is spent. A minute ends at the first refusal, and the
// fill goes on in the next. A pass a shutdown cut short leaves its count in the row, so the next
// process's pass in that minute draws from the same count.
//
// The fill ends when no row it has not read in this pass is left, when a shared rate limit is in
// force (githubapp/ratelimit, read before each read, as cireconcile's Pass reads it), when its
// context ends, or once it has run for duty.LeasePeriod of the reconcile's tick interval, so the
// pass ends before the next tick. Its failures are logged and fail nothing, as the runs backfills'
// do: last_reconcile_at and last_error say what the regular steps did.

// MergerFillReadsPerMinute bounds the GitHub requests the merger fill sends in one minute, across
// every process: 1,200 an hour. Measured in production over a day of Dispatch's own
// github_rate_reading lines, the busiest hour of the busiest installation left 5,503 of its
// 15,000 core requests, so the fill takes under a quarter of what that hour left.
const MergerFillReadsPerMinute = 20

// mergerFillAllowance is the row of github_request_allowances the fill's count is kept in.
const mergerFillAllowance = "merger-fill"

// mergerFillSpacing is the wait between two pull request reads of the fill, so a minute's reads
// spread over the minute.
const mergerFillSpacing = 3 * time.Second

// mergerFillCaller is the caller kind the rate reading counts the fill's GitHub calls under.
const mergerFillCaller = "merger_fill"

// errMergerFillAllowanceSpent is the allowance's answer once the minute's count is spent.
var errMergerFillAllowanceSpent = errors.New("the merger fill's requests of this minute are spent")

// mergerFillTiming is the fill's clock and its two waits. The zero value is the real ones; a test
// sets its own, so it waits for nothing and makes a minute pass when it says.
type mergerFillTiming struct {
	// now is the clock the fill's run time is read on.
	now func() time.Time
	// space is the wait between two pull request reads.
	space func(ctx context.Context) error
	// nextMinute is the wait until the database's next minute, after the allowance refused.
	nextMinute func(ctx context.Context) error
}

// takeMergerFillRequest takes one request from the allowance row $1, $2 the count of a minute: it
// starts the count at 1 where the row's minute is not the database's current minute, adds 1 where
// it is and the count is under $2, and answers no row otherwise.
const takeMergerFillRequest = `
	insert into github_request_allowances as held (name, minute, sent)
	values ($1, date_trunc('minute', now()), 1)
	on conflict (name) do update set
		minute = excluded.minute,
		sent = case when held.minute = excluded.minute then held.sent + 1 else 1 end
	where held.minute <> excluded.minute or held.sent < $2
	returning sent`

// mergerFillRows lists, $3 at most, the merged rows that name no merger and that GitHub has not
// answered unreadable for, leaving out each pull request of the arrays $1 and $2 (the rows this
// pass has read): the rows the fill has never read first, then the one read longest ago, and the
// newest merge first among rows of one such time.
const mergerFillRows = `
	select repo, number from pull_request_heads
	where state = 'merged' and merged_by is null and merged_by_unreadable_at is null
		and (repo, number) not in (select read.repo, read.number from unnest($1::text[], $2::integer[]) as read(repo, number))
	order by merged_by_tried_at asc nulls first, merged_at desc nulls last, repo, number
	limit $3`

// recordMergerFillRead records one read the fill sent for the row ($1, $2), whatever it answered:
// the read's time, always; for an answer of a merged pull request ($3), its merge time ($4) and
// commit ($5, ” for none) where the row holds none, and its merger ($6) where the answer names
// one and the row holds none; and the time the row was found unreadable where GitHub answered it
// gone or unreadable ($7), or merged with no merger.
const recordMergerFillRead = `
	update pull_request_heads set
		merged_by_tried_at = now(),
		merged_at = case when $3 then coalesce(merged_at, $4) else merged_at end,
		merge_commit_sha = case when $3 and merge_commit_sha = '' then $5 else merge_commit_sha end,
		merged_by = case when $3 then coalesce(merged_by, $6) else merged_by end,
		merged_by_unreadable_at = case when $7 or $3 and $6::text is null and merged_by is null
			then now() else merged_by_unreadable_at end
	where repo = $1 and number = $2`

// mergerFill is one pass's fill: what it reads through and writes to, and what it read.
type mergerFill struct {
	pool      *store.Pool
	github    *githubapp.Client
	limits    *ratelimit.Store
	canonical func(string) string
	timing    mergerFillTiming
	// granted counts the requests the allowance let through, so the fill tells a read it sent
	// from one the allowance refused before anything was sent.
	granted atomic.Int64
	// readRepos and readNumbers are the rows this pass has read, which it reads no more.
	readRepos   []string
	readNumbers []int32
	counts      mergerFillCounts
}

// mergerFillCounts is what one fill did, for its log line.
type mergerFillCounts struct {
	read, filled, unreadable, failed int
}

// fillMergers is the reconcile pass's last step: the merger fill, bounded by duty.LeasePeriod of
// the tick interval. Its failures are logged, never the pass's.
func (r *Reconcile) fillMergers(ctx context.Context) {
	if r.github == nil {
		return
	}
	fill := &mergerFill{
		pool: r.pool, github: r.github, limits: ratelimit.New(r.pool), canonical: r.attributor.canonical,
		timing: r.mergerFill.orReal(r.pool),
	}
	err := fill.run(ctx, duty.LeasePeriod(r.tickInterval()))
	if err != nil && ctx.Err() == nil {
		slog.Warn("dispatch delivery: merger fill", "error", err)
	}
	if fill.counts.read > 0 {
		slog.Info("dispatch delivery: merger fill read merged pull requests", "read", fill.counts.read,
			"filled", fill.counts.filled, "unreadable", fill.counts.unreadable, "failed", fill.counts.failed)
	}
}

// orReal is the timing with each zero member the real one: the wall clock, a sleep of
// mergerFillSpacing and a sleep until the database's next minute.
func (t mergerFillTiming) orReal(pool *store.Pool) mergerFillTiming {
	if t.now == nil {
		t.now = time.Now
	}
	if t.space == nil {
		t.space = func(ctx context.Context) error { return sleep(ctx, mergerFillSpacing) }
	}
	if t.nextMinute == nil {
		t.nextMinute = func(ctx context.Context) error {
			var left float64
			if err := pool.QueryRow(ctx, `
				select extract(epoch from date_trunc('minute', now()) + interval '1 minute' - now())
			`).Scan(&left); err != nil {
				return fmt.Errorf("read the time left in the minute: %w", err)
			}
			return sleep(ctx, time.Duration(left*float64(time.Second)))
		}
	}
	return t
}

// sleep waits d, or answers ctx's error when it ends first.
func sleep(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// allow is the fill's request allowance (githubapp.WithRequestAllowance): one request taken from
// the minute's count, or a refusal once it is spent.
func (f *mergerFill) allow(r *http.Request) error {
	var sent int
	err := f.pool.QueryRow(r.Context(), takeMergerFillRequest, mergerFillAllowance, MergerFillReadsPerMinute).Scan(&sent)
	if errors.Is(err, pgx.ErrNoRows) {
		return errMergerFillAllowanceSpent
	}
	if err != nil {
		return fmt.Errorf("take a request of the merger fill's allowance: %w", err)
	}
	f.granted.Add(1)
	return nil
}

// run reads the rows a minute at a time until none it has not read is left, a rate limit is in
// force, ctx ends or it has run for bound.
func (f *mergerFill) run(ctx context.Context, bound time.Duration) error {
	began := f.timing.now()
	ctx = githubapp.WithRequestAllowance(githubrate.WithCaller(ctx, mergerFillCaller), f.allow)
	spaced := false
	for {
		rows, err := f.listRows(ctx)
		if err != nil || len(rows) == 0 {
			return err
		}
		refused := false
		for _, row := range rows {
			if ctx.Err() != nil || f.timing.now().Sub(began) >= bound {
				return nil
			}
			if limit, found, err := f.limits.InForce(ctx, githubapp.AppScope); err != nil {
				return fmt.Errorf("read the shared GitHub rate limits: %w", err)
			} else if found {
				slog.Info("dispatch delivery: a GitHub rate limit in force ends the merger fill",
					"scope", limit.Scope, "until", limit.Until)
				return nil
			}
			if spaced {
				if err := f.timing.space(ctx); err != nil {
					return nil
				}
			}
			sent, stop, err := f.read(ctx, row)
			spaced = spaced || sent
			if err != nil {
				return err
			}
			if stop {
				return nil
			}
			if !sent {
				refused = true
				break
			}
		}
		if refused {
			if err := f.timing.nextMinute(ctx); err != nil {
				return nil
			}
			spaced = false
		}
	}
}

// listRows lists the next rows to read: as many as a minute's count, so a minute's reads need one
// list.
func (f *mergerFill) listRows(ctx context.Context) ([]pullRequestKey, error) {
	rows, err := f.pool.Query(ctx, mergerFillRows, f.readRepos, f.readNumbers, MergerFillReadsPerMinute)
	if err != nil {
		return nil, fmt.Errorf("list the merged pull requests with no merger: %w", err)
	}
	keys, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (pullRequestKey, error) {
		var key pullRequestKey
		err := row.Scan(&key.repo, &key.number)
		return key, err
	})
	if err != nil {
		return nil, fmt.Errorf("list the merged pull requests with no merger: %w", err)
	}
	return keys, nil
}

// read reads one row from GitHub and records what it answered. sent is whether a request of the
// read went to GitHub, which a refusal of the allowance before any request answers false; stop is
// a rate limit GitHub answered or the shared ledger holds, which ends the fill.
func (f *mergerFill) read(ctx context.Context, row pullRequestKey) (sent, stop bool, err error) {
	before := f.granted.Load()
	payload, readErr := f.fetch(ctx, row)
	sent = f.granted.Load() > before
	if !sent {
		if readErr == nil || errors.Is(readErr, githubapp.ErrRequestRefused) {
			return false, false, nil
		}
		// Nothing was sent, and the allowance refused nothing: a limit the client holds, a name
		// GitHub allows no read of, or ctx ending.
		if _, limited := githubapp.AsRateLimit(readErr); limited || ctx.Err() != nil {
			return false, true, nil
		}
	}
	f.readRepos = append(f.readRepos, row.repo)
	f.readNumbers = append(f.readNumbers, int32(row.number))
	f.counts.read++
	merged := readErr == nil && (payload.Merged || payload.MergedAt != nil)
	unreadable := readErr != nil && (errors.Is(readErr, ErrPullRequestNotFound) || RepositoryUnreadable(readErr) ||
		errors.Is(readErr, errMergerFillNameRefused))
	var mergedBy *string
	if login := mergedByLogin(payload); merged && login != "" {
		mergedBy = &login
	}
	switch {
	case merged && mergedBy != nil:
		f.counts.filled++
	case merged || unreadable:
		f.counts.unreadable++
	case readErr != nil:
		f.counts.failed++
		slog.Warn("dispatch delivery: merger fill did not read a merged pull request",
			"repository", row.repo, "pr", row.number, "error", readErr)
	}
	if _, err := f.pool.Exec(ctx, recordMergerFillRead, row.repo, row.number, merged, payload.MergedAt,
		mergeCommitOf(payload), mergedBy, unreadable); err != nil {
		return sent, false, fmt.Errorf("record the merger fill's read of %s#%d: %w", row.repo, row.number, err)
	}
	if _, limited := githubapp.AsRateLimit(readErr); limited {
		return sent, true, nil
	}
	return sent, false, nil
}

// errMergerFillNameRefused is a row whose repository's name GitHub allows no read of.
var errMergerFillNameRefused = errors.New("a repository name GitHub does not allow")

// fetch reads the row's pull request under its repository's canonical name, minting the token of
// that name's installation first.
func (f *mergerFill) fetch(ctx context.Context, row pullRequestKey) (pullRequestPayload, error) {
	owner, name, err := refs.SplitGitHubRepo(f.canonical(row.repo))
	if err != nil {
		return pullRequestPayload{}, fmt.Errorf("%w: %w", errMergerFillNameRefused, err)
	}
	token, err := f.github.RepositoryToken(ctx, owner, name)
	if err != nil {
		return pullRequestPayload{}, fmt.Errorf("mint the token of %s/%s: %w", owner, name, err)
	}
	if limit, found, err := f.limits.InForce(ctx, githubapp.AppScope, f.github.TokenScope(token)); err == nil && found {
		return pullRequestPayload{}, &githubapp.RateLimitError{Scope: limit.Scope, Wait: limit.Wait, Held: true}
	}
	return fetchPullRequestPayloadOnce(ctx, f.github, token, owner, name, row.number)
}
