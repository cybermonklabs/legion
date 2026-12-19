package delivery

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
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

// windowMergeableReads is the global cap before any unbounded open-list/review work. Oldest
// dedicated read times come first, so C stable stale candidates need at most ceil(C/20) successful
// lease passes, due every WindowReconcileInterval. Wakes can finish the backlog sooner.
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
		from pull_request_heads h
		join pull_request_window_facts f on lower(f.repo) = lower(h.repo) and f.number = h.number
		cross join cutoff
		where cutoff.read_since is not null
			and lower(h.repo) in (select lower(unnest($1::text[]))) and h.state = 'open'
			and f.head_sha = h.head_sha
			and (f.mergeable_read_at is null or f.mergeable_read_at < cutoff.read_since)
		order by f.mergeable_read_at nulls first, f.repo, h.number limit $3`,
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
	byRepo := make(map[string][]windowMergeableTarget)
	for _, target := range targets {
		byRepo[target.repo] = append(byRepo[target.repo], target)
	}
	var errs []error
	for _, full := range slices.Sorted(maps.Keys(byRepo)) {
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

// writeMergeableTarget records one mergeability answer under the facts row's lock, against the
// row's event fence as it stands locked. Its wait for the row is outside its transaction
// (windowPullHold).
func (r *WindowReconcile) writeMergeableTarget(ctx context.Context, target windowMergeableTarget, answer string, started time.Time) error {
	return r.pool.RunHolding(ctx, pgx.TxOptions{}, windowPullHold(target.repo, target.number), func(tx pgx.Tx) error {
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
			return nil
		}
		var current bool
		if err := tx.QueryRow(ctx, `
			select exists (select from pull_request_heads where lower(repo) = lower($1) and number = $2
				and state = 'open' and head_sha = $3 and base_ref = $4)`,
			target.repo, target.number, target.head, target.base).Scan(&current); err != nil {
			return err
		}
		if !current {
			return nil
		}
		if err := writeWindowMergeableRead(ctx, tx, target.repo, target.number, target.head, target.base, answer, started); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `select pg_notify($1, $2)`, mergewindow.MergeWindowChannel, target.repo)
		return err
	})
}
