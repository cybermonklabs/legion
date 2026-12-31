package delivery

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

func writeWindowMergeableRead(ctx context.Context, tx pgx.Tx, repo string, number int, head, base, answer string, started time.Time) error {
	_, err := tx.Exec(ctx, `
		update pull_request_window_facts
		set conflicting_head = case $5::text when 'CONFLICTING' then $3 when 'MERGEABLE' then null else conflicting_head end,
			conflicting_base_ref = case $5::text when 'CONFLICTING' then $4 when 'MERGEABLE' then null else conflicting_base_ref end,
			mergeable_head = case $5::text when 'MERGEABLE' then $3 else null end,
			mergeable_base_ref = case $5::text when 'MERGEABLE' then $4 else null end,
			mergeable_read_at = $6
		where repo = $1 and number = $2 and head_sha = $3`, repo, number, head, base, answer, started)
	return err
}

const (
	windowMergeableReads      = 20
	windowMergeableRetry      = 30 * time.Second
	windowMergeableRetryLimit = 10 * time.Minute
	windowUncomputedReads     = 3
	windowUncomputedWait      = 5 * time.Second
	windowUncomputedTimeout   = 30 * time.Second
	windowUncomputedReserve   = 30 * time.Second
	windowUncomputed          = "UNKNOWN"
)

type windowMergeableTarget struct {
	repo     string
	number   int
	head     string
	base     string
	failures int
	waiting  bool
}

type windowMergeableAnswer struct {
	mergeable string
	readAt    time.Time
}

func (r *WindowReconcile) WithMergeableReadSince(since time.Time, liveWindow time.Duration) *WindowReconcile {
	r.mergeableReadSince, r.mergeableLiveWindow = since, liveWindow
	return r
}

func (r *WindowReconcile) readBoundedStaleMergeability(ctx context.Context, cost *windowPassCost) error {
	repairCtx, cancel := r.clock.WithTimeout(ctx, windowMergeableTimeout)
	defer cancel()
	return r.readStaleMergeability(repairCtx, cost)
}

func (r *WindowReconcile) readStaleMergeability(ctx context.Context, cost *windowPassCost) error {
	r.mergeableMore = false
	if r.mergeableLiveWindow <= 0 {
		return errors.New("mergeability refresh needs a positive process liveness window")
	}
	var ownCutoff *time.Time
	if !r.mergeableReadSince.IsZero() {
		ownCutoff = &r.mergeableReadSince
	}
	rows, err := r.pool.Query(ctx, `
		with cutoff as materialized (
			select greatest($2::timestamptz, (
				select max(b.read_since) from server_processes p
				join server_process_mergeable_barriers b on b.instance = p.instance
				where p.heartbeat_at > now() - make_interval(secs => $4))) as read_since
		), stale as materialized (
			select f.repo, h.number, h.head_sha, h.base_ref, greatest(a.attempted_at, f.mergeable_read_at) as seen,
				case when u.unanswered then u.failures + 1 else 0 end as failures,
				-- An attempt after the last answer stamped nothing: GitHub omitted or failed the alias.
				-- Ask again 30 s later, doubling with each such attempt in a row, up to 10 min.
				u.unanswered and a.attempted_at > clock_timestamp() - make_interval(secs => least($5 * power(2, least(u.failures, 20)), $6)) as waiting
			from pull_request_heads h
			join pull_request_window_facts f on lower(f.repo) = lower(h.repo) and f.number = h.number
			left join merge_window_mergeable_attempts a on a.repo = f.repo and a.number = f.number
				and a.head_sha = f.head_sha
			-- A count belongs to the attempt stamped with it; an older release's attempt moves
			-- attempted_at alone, so its row counts no attempt in a row.
			cross join lateral (select coalesce(a.attempted_at > coalesce(f.mergeable_read_at, '-infinity'), false) as unanswered,
				case when a.counted_at = a.attempted_at then a.failures else 0 end as failures) u
			cross join cutoff
			where cutoff.read_since is not null
				and lower(h.repo) in (select lower(unnest($1::text[]))) and h.state = 'open'
				and f.head_sha = h.head_sha
				and (f.mergeable_read_at is null or f.mergeable_read_at < cutoff.read_since)
		)
		select repo, number, head_sha, base_ref, failures, waiting from stale s
		-- A head in its wait rides along with a read its repository makes anyway, which costs no
		-- request, and only after every head out of its wait.
		where not waiting or exists (select from stale o where o.repo = s.repo and not o.waiting)
		-- The stalest observation or repair attempt first, so an answer GitHub omitted waits
		-- behind heads nobody tried since, and an ordinary head keeps its observation's place.
		-- Every head row of one facts row shares its rank.
		order by waiting, seen nulls first, repo, number limit $3`,
		r.repos, ownCutoff, windowMergeableReads+1, r.mergeableLiveWindow.Seconds(),
		windowMergeableRetry.Seconds(), windowMergeableRetryLimit.Seconds())
	if err != nil {
		return err
	}
	targets, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (windowMergeableTarget, error) {
		var target windowMergeableTarget
		err := row.Scan(&target.repo, &target.number, &target.head, &target.base, &target.failures, &target.waiting)
		return target, err
	})
	if err != nil {
		return err
	}
	r.mergeableMore = len(targets) > windowMergeableReads && !targets[windowMergeableReads].waiting
	targets = targets[:min(len(targets), windowMergeableReads)]
	byRepo := make(map[string][]windowMergeableTarget)
	var order []string
	for _, target := range targets {
		if _, seen := byRepo[target.repo]; !seen {
			order = append(order, target.repo)
		}
		byRepo[target.repo] = append(byRepo[target.repo], target)
	}
	var errs []error
	for _, full := range order {
		repo, err := settingRepo(full)
		if err == nil {
			err = r.readMergeableTargets(cost.requests.Observe(ctx, full), repo, byRepo[full], cost)
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("mergeability refresh %s: %w", full, err))
		}
		if ctx.Err() != nil {
			break
		}
	}
	if len(errs) > 0 {
		r.mergeableMore = false
	}
	return errors.Join(errs...)
}

func (r *WindowReconcile) readUncomputedMergeability(ctx context.Context, repo windowRepo, repairs *windowRepairBatch, checkMode bool, cost *windowPassCost) error {
	left := cost.uncomputed
	limit := min(windowUncomputedTimeout, cost.passEnd.Sub(r.clock.Now())-windowUncomputedReserve)
	if len(left) == 0 || limit <= 0 {
		return nil
	}
	cost.mergeableAgain += len(left)
	defer func() { cost.uncomputed = left }()
	asking, cancel := r.clock.WithTimeout(ctx, limit)
	defer cancel()
	answered := &windowRepairBatch{owed: repairs.owed}
	var failed []error
	stopped := false
	for read := 0; read < windowUncomputedReads && len(left) > 0 && !stopped; read++ {
		if read > 0 {
			if err := r.clock.Sleep(asking, windowUncomputedWait); err != nil {
				failed = append(failed, err)
				break
			}
		}
		asked := left
		left, failed = nil, nil
		for batch := range slices.Chunk(asked, windowMergeableReads) {
			if stopped {
				left = append(left, batch...)
				continue
			}
			answers, err := r.readMergeable(asking, repo, batch, cost)
			if err != nil {
				failed = append(failed, err)
				_, limited := githubapp.AsRateLimit(err)
				stopped = limited || asking.Err() != nil
			}
			for _, target := range batch {
				a, known := answers[target.number]
				if !known || a.mergeable == windowUncomputed {
					left = append(left, target)
					continue
				}
				p := windowGitHubPull{Number: target.number, State: "OPEN", Head: target.head, BaseRef: target.base, Mergeable: a.mergeable}
				if answered.owed[target.number].canReuseMergeability(p) {
					answered.record(repo, p, a.readAt)
				}
			}
		}
	}
	if err := r.endWindowRepairs(ctx, repo.full, answered, checkMode); err != nil {
		failed = append(failed, fmt.Errorf("end the repairs of answers read again: %w", err))
	}
	return errors.Join(failed...)
}

func (r *WindowReconcile) readMergeableTargets(ctx context.Context, repo windowRepo, targets []windowMergeableTarget, cost *windowPassCost) error {
	_, err := r.readMergeable(ctx, repo, targets, cost)
	return err
}

func (r *WindowReconcile) readMergeable(ctx context.Context, repo windowRepo, targets []windowMergeableTarget, cost *windowPassCost) (map[int]windowMergeableAnswer, error) {
	numbers := make([]int, len(targets))
	heads := make([]string, len(targets))
	failures := make([]int, len(targets))
	for i, target := range targets {
		numbers[i], heads[i], failures[i] = target.number, target.head, target.failures
	}
	if _, err := duty.ExecFenced(ctx, r.pool, `
		insert into merge_window_mergeable_attempts (repo, number, head_sha, attempted_at, failures, counted_at)
		select distinct on (target.number) $1, target.number, target.head, stamp.at, target.failures, stamp.at
		from unnest($2::integer[], $3::text[], $4::integer[]) as target(number, head, failures)
		cross join (select clock_timestamp() as at) stamp
		order by target.number
		on conflict (repo, number) do update set head_sha = excluded.head_sha,
			attempted_at = excluded.attempted_at, failures = excluded.failures, counted_at = excluded.counted_at`,
		repo.full, numbers, heads, failures); err != nil {
		return nil, fmt.Errorf("record mergeability attempts: %w", err)
	}
	vars := windowPullVariables{Owner: repo.owner, Name: repo.name, Numbers: numbers}
	var declared, fields strings.Builder
	for i := range targets {
		fmt.Fprintf(&declared, ",$n%d:Int!", i)
		fmt.Fprintf(&fields, " p%d:pullRequest(number:$n%d){number state headRefOid baseRefName mergeable}", i, i)
	}
	var data windowDirectRead
	started, err := r.query(ctx, repo, `query($owner:String!,$name:String!`+declared.String()+`){repository(owner:$owner,name:$name){nameWithOwner`+fields.String()+`}rateLimit{cost}}`, vars, &data, cost)
	if err != nil {
		return nil, err
	}
	if data.Repository == nil {
		return nil, errors.New("the mergeability read answered no repository")
	}
	if _, err := repo.spelledAs(data.Repository.NameWithOwner); err != nil {
		return nil, err
	}
	answers := make(map[int]windowMergeableAnswer, len(targets))
	var failed []error
	for i, target := range targets {
		alias := "p" + strconv.Itoa(i)
		p, present := data.Repository.Pulls[alias]
		if !present {
			cost.missingPullAliases++
			continue
		}
		if failure := data.Repository.failures[alias]; failure != nil {
			failed = append(failed, fmt.Errorf("the mergeability read of #%d: %w", target.number, failure))
			continue
		}
		answer := ""
		if p != nil && p.Number == target.number && p.State == "OPEN" && p.Head == target.head && p.BaseRef == target.base {
			answer = p.Mergeable
		}
		if err := r.writeMergeableTarget(ctx, target, answer, started); err != nil {
			return answers, errors.Join(append(failed, err)...)
		}
		answers[target.number] = windowMergeableAnswer{answer, started}
	}
	return answers, errors.Join(failed...)
}

func (r *WindowReconcile) writeMergeableTarget(ctx context.Context, target windowMergeableTarget, answer string, started time.Time) error {
	tx, err := duty.BeginFenced(ctx, r.pool, pgx.TxOptions{})
	if err != nil {
		return err
	}
	defer rollbackOnItsOwnContext(ctx, tx)
	var older bool
	var head string
	switch err := tx.QueryRow(ctx, `
		select updated_at < $3, head_sha from pull_request_window_facts
		where repo = $1 and number = $2 for update`, target.repo, target.number, started).Scan(&older, &head); {
	case errors.Is(err, pgx.ErrNoRows):
		return nil
	case err != nil:
		return err
	}
	if !older || head != target.head {
		return tx.Commit(ctx)
	}
	var current bool
	if err := tx.QueryRow(ctx, `
		select exists (select from pull_request_heads where lower(repo) = lower($1) and number = $2
			and state = 'open' and head_sha = $3 and base_ref = $4)`,
		target.repo, target.number, target.head, target.base).Scan(&current); err != nil {
		return err
	}
	if current {
		if err := writeWindowMergeableRead(ctx, tx, target.repo, target.number, target.head, target.base, answer, started); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `select pg_notify($1, $2)`, mergewindow.MergeWindowChannel, target.repo); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}
