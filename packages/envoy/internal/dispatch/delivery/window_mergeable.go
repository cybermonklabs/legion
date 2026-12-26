package delivery

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/delivery/deliverydata"
	"github.com/sjawhar/envoy/internal/dispatch/delivery/deliverystore"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

func writeWindowMergeableRead(ctx context.Context, tx pgx.Tx, repo string, number int, head, base, answer string, started time.Time) error {
	return deliverystore.WriteWindowMergeable(ctx, tx, repo, number, head, base, answer, started)
}

const windowMergeableReads = 20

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
	targets, err := deliverystore.ListStaleWindowMergeability(ctx, r.pool, r.repos, ownCutoff, windowMergeableReads+1, r.mergeableLiveWindow.Seconds())
	if err != nil {
		return err
	}
	r.mergeableMore = len(targets) > windowMergeableReads
	targets = targets[:min(len(targets), windowMergeableReads)]
	byRepo := make(map[string][]deliverydata.WindowMergeableTarget)
	var order []string
	for _, target := range targets {
		if _, seen := byRepo[target.Repo]; !seen {
			order = append(order, target.Repo)
		}
		byRepo[target.Repo] = append(byRepo[target.Repo], target)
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

func (r *WindowReconcile) readMergeableTargets(ctx context.Context, repo windowRepo, targets []deliverydata.WindowMergeableTarget, cost *windowPassCost) error {
	numbers := make([]int, len(targets))
	heads := make([]string, len(targets))
	for i, target := range targets {
		numbers[i], heads[i] = target.Number, target.Head
	}
	if err := deliverystore.RecordWindowMergeableAttempts(ctx, r.pool, repo.full, numbers, heads); err != nil {
		return fmt.Errorf("record mergeability attempts: %w", err)
	}
	vars := map[string]any{"owner": repo.owner, "name": repo.name}
	var declared, fields strings.Builder
	for i, target := range targets {
		fmt.Fprintf(&declared, ",$n%d:Int!", i)
		fmt.Fprintf(&fields, " p%d:pullRequest(number:$n%d){number state headRefOid baseRefName mergeable}", i, i)
		vars["n"+strconv.Itoa(i)] = target.Number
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
			failed = append(failed, fmt.Errorf("the mergeability read of #%d: %w", target.Number, failure))
			continue
		}
		answer := ""
		if p != nil && p.Number == target.Number && p.State == "OPEN" && p.Head == target.Head && p.BaseRef == target.Base {
			answer = p.Mergeable
		}
		if err := r.writeMergeableTarget(ctx, target, answer, started); err != nil {
			return errors.Join(append(failed, err)...)
		}
	}
	return errors.Join(failed...)
}

func (r *WindowReconcile) writeMergeableTarget(ctx context.Context, target deliverydata.WindowMergeableTarget, answer string, started time.Time) error {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer rollbackOnItsOwnContext(ctx, tx)
	found, older, head, err := deliverystore.LockWindowMergeableFacts(ctx, tx, target.Repo, target.Number, started)
	if err != nil || !found {
		return err
	}
	if !older || head != target.Head {
		return tx.Commit(ctx)
	}
	current, err := deliverystore.WindowMergeableHeadCurrent(ctx, tx, target.Repo, target.Number, target.Head, target.Base)
	if err != nil {
		return err
	}
	if current {
		if err := writeWindowMergeableRead(ctx, tx, target.Repo, target.Number, target.Head, target.Base, answer, started); err != nil {
			return err
		}
		if err := deliverystore.NotifyWindow(ctx, tx, mergewindow.MergeWindowChannel, target.Repo); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}
