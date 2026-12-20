package delivery

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

// writeWindowMergeableRead records only this read's answer. started is the database clock read
// immediately before its GitHub query, never a row-wide update time. The caller holds the facts
// row lock and has checked its event fence. No other production write changes mergeable_read_at.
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

// windowMergeableReads is the most stale heads one repair reads. Unattempted stale heads come
// first, then the least recently attempted, so refused answers do not starve other heads.
const windowMergeableReads = 20

type windowMergeableTarget struct {
	repo   string
	number int
	head   string
	base   string
}

// WithMergeableReadSince enables bounded repair for every live print process. since is this
// process's cutoff; liveWindow is the registry heartbeat window, supplied at boot.
// The evaluator keeps its own cutoff. Zero since uses the live print processes' cutoffs alone.
func (r *WindowReconcile) WithMergeableReadSince(since time.Time, liveWindow time.Duration) *WindowReconcile {
	r.mergeableReadSince, r.mergeableLiveWindow = since, liveWindow
	return r
}

// readBoundedStaleMergeability reserves part of a pass or refresh for the other reads.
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
		select f.repo, h.number, h.head_sha, h.base_ref
		from pull_request_window_facts f
		-- The pull request's one canonical head row, chosen before any filter: the spelling every
		-- head write lands on (storedHeadSpelling, the first in sort order). A legacy row of another
		-- spelling is never read, so a closed or moved canonical row is not stood in for by a stale
		-- alias, and the batch holds one target per facts row.
		cross join lateral (
			select h.number, h.head_sha, h.base_ref, h.state from pull_request_heads h
			where lower(h.repo) = lower(f.repo) and h.number = f.number
			order by h.repo limit 1) h
		left join merge_window_mergeable_attempts a on a.repo = f.repo and a.number = h.number
			and a.head_sha = h.head_sha and a.base_ref = h.base_ref
		cross join cutoff
		where cutoff.read_since is not null
			and lower(f.repo) in (select lower(unnest($1::text[]))) and h.state = 'open'
			and f.head_sha = h.head_sha
			and (f.mergeable_read_at is null or f.mergeable_read_at < cutoff.read_since)
		-- The stalest observation or repair attempt first, so an answer GitHub omitted waits
		-- behind heads nobody tried since, and an ordinary head keeps its observation's place.
		order by greatest(a.attempted_at, f.mergeable_read_at) nulls first, f.repo, h.number limit $3`,
		r.repos, ownCutoff, windowMergeableReads+1, r.mergeableLiveWindow.Seconds())
	if err != nil {
		return err
	}
	targets, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (windowMergeableTarget, error) {
		var target windowMergeableTarget
		err := row.Scan(&target.repo, &target.number, &target.head, &target.base)
		return target, err
	})
	if err != nil {
		return err
	}
	r.mergeableMore = len(targets) > windowMergeableReads
	targets = targets[:min(len(targets), windowMergeableReads)]
	// Each repository's batch goes in the order of its first selected head, so a repository
	// whose batch takes the repair's whole time cannot keep one selected before it from a turn.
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
	heads, bases := make([]string, len(targets)), make([]string, len(targets))
	for i, target := range targets {
		numbers[i], heads[i], bases[i] = target.number, target.head, target.base
	}
	// One write records the whole batch without marking any failed or omitted answer fresh.
	if _, err := r.pool.Exec(ctx, `
		insert into merge_window_mergeable_attempts (repo, number, head_sha, base_ref, attempted_at)
		select $1, target.number, target.head, target.base, clock_timestamp()
		from unnest($2::integer[], $3::text[], $4::text[]) as target(number, head, base)
		on conflict (repo, number) do update set head_sha = excluded.head_sha,
			base_ref = excluded.base_ref, attempted_at = excluded.attempted_at`,
		repo.full, numbers, heads, bases); err != nil {
		return fmt.Errorf("record mergeability attempts: %w", err)
	}
	vars := map[string]any{"owner": repo.owner, "name": repo.name}
	var declared, fields strings.Builder
	for i, target := range targets {
		fmt.Fprintf(&declared, ",$n%d:Int!", i)
		fmt.Fprintf(&fields, " p%d:pullRequest(number:$n%d){number state headRefOid baseRefName mergeable}", i, i)
		vars["n"+strconv.Itoa(i)] = target.number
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
		// Absence is no observation. An explicit null retains the UNKNOWN handling below.
		if !present {
			cost.missingPullAliases++
			continue
		}
		// Nor is a pull request GitHub refused a part of; the others are read all the same.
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
	tx, err := r.pool.Begin(ctx)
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
	// The canonical head row alone (storedHeadSpelling's spelling) says whether the answer is
	// current; a legacy row of another spelling never does.
	var current bool
	if err := tx.QueryRow(ctx, `
		select coalesce((select state = 'open' and head_sha = $3 and base_ref = $4 from pull_request_heads
			where lower(repo) = lower($1) and number = $2 order by repo limit 1), false)`,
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
