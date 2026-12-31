package delivery

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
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
)

type windowMergeableTarget struct {
	repo     string
	number   int
	head     string
	base     string
	failures int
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
		)
		select f.repo, h.number, h.head_sha, h.base_ref,
			case when a.attempted_at > coalesce(f.mergeable_read_at, '-infinity') then a.failures + 1 else 0 end
		from pull_request_heads h
		join pull_request_window_facts f on lower(f.repo) = lower(h.repo) and f.number = h.number
		left join merge_window_mergeable_attempts a on a.repo = f.repo and a.number = f.number
			and a.head_sha = f.head_sha
		cross join cutoff
		where cutoff.read_since is not null
			and lower(h.repo) in (select lower(unnest($1::text[]))) and h.state = 'open'
			and f.head_sha = h.head_sha
			and (f.mergeable_read_at is null or f.mergeable_read_at < cutoff.read_since)
			-- An attempt after the last answer stamped nothing: GitHub omitted or failed the alias.
			-- Ask again 30 s later, doubling with each such attempt in a row, up to 10 min.
			and (a.attempted_at is null or a.attempted_at <= coalesce(f.mergeable_read_at, '-infinity')
				or a.attempted_at <= clock_timestamp() - make_interval(secs => least($5 * power(2, least(a.failures, 20)), $6)))
		-- The stalest observation or repair attempt first, so an answer GitHub omitted waits
		-- behind heads nobody tried since, and an ordinary head keeps its observation's place.
		-- Every head row of one facts row shares its rank.
		order by greatest(a.attempted_at, f.mergeable_read_at) nulls first, f.repo, h.number limit $3`,
		r.repos, ownCutoff, windowMergeableReads+1, r.mergeableLiveWindow.Seconds(),
		windowMergeableRetry.Seconds(), windowMergeableRetryLimit.Seconds())
	if err != nil {
		return err
	}
	targets, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (windowMergeableTarget, error) {
		var target windowMergeableTarget
		err := row.Scan(&target.repo, &target.number, &target.head, &target.base, &target.failures)
		return target, err
	})
	if err != nil {
		return err
	}
	r.mergeableMore = len(targets) > windowMergeableReads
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

func (r *WindowReconcile) readMergeableTargets(ctx context.Context, repo windowRepo, targets []windowMergeableTarget, cost *windowPassCost) error {
	numbers := make([]int, len(targets))
	heads := make([]string, len(targets))
	failures := make([]int, len(targets))
	for i, target := range targets {
		numbers[i], heads[i], failures[i] = target.number, target.head, target.failures
	}
	if _, err := duty.ExecFenced(ctx, r.pool, `
		insert into merge_window_mergeable_attempts (repo, number, head_sha, attempted_at, failures)
		select distinct on (target.number) $1, target.number, target.head, clock_timestamp(), target.failures
		from unnest($2::integer[], $3::text[], $4::integer[]) as target(number, head, failures)
		order by target.number
		on conflict (repo, number) do update set head_sha = excluded.head_sha,
			attempted_at = excluded.attempted_at, failures = excluded.failures`,
		repo.full, numbers, heads, failures); err != nil {
		return fmt.Errorf("record mergeability attempts: %w", err)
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
		return err
	}
	if data.Repository == nil {
		return errors.New("the mergeability read answered no repository")
	}
	if _, err := repo.spelledAs(data.Repository.NameWithOwner); err != nil {
		return err
	}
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
			return errors.Join(append(failed, err)...)
		}
	}
	return errors.Join(failed...)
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
