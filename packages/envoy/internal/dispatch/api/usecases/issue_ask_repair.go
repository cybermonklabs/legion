package usecases

import (
	"cmp"
	"context"

	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/issues/issuekit"
	askrows "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asks/rows"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/duty"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"

	"github.com/cybermonklabs/legion/packages/envoy/poolguard"
)

const IssueAskRepairInterval = 10 * time.Minute

const issueAskRepairTimeout = 5 * time.Minute

const IssueAskRepairLease = "issue-ask-repair"

func RunIssueAskRepair(ctx context.Context, deps core.Deps, leases duty.Leases, retry, interval time.Duration) {
	interval = cmp.Or(interval, IssueAskRepairInterval)
	s := &Server{Server: &core.Server{Deps: deps}}
	defer s.Detached.Close()
	var markedSince *time.Time
	var unrepaired []string
	pass := func(ctx context.Context) {
		markedSince, unrepaired = s.RepairIssueAsksOnTick(ctx, markedSince, unrepaired)
	}
	for ctx.Err() == nil {
		if duty.Exclusive(ctx, nil, leases, IssueAskRepairLease, time.Time{}, 0, pass) {
			duty.RunLeased(ctx, leases, IssueAskRepairLease, interval, duty.TickAfterInterval, pass)
			return
		}
		if clock.Real().Sleep(ctx, duty.Jittered(retry)) != nil {
			return
		}
	}
}

func (s *Server) RepairIssueAsksOnTick(ctx context.Context, markedSince *time.Time, retry []string) (*time.Time, []string) {
	passCtx, cancel := s.Clock().WithTimeout(ctx, issueAskRepairTimeout)
	defer cancel()
	repair, began, unrepaired, err := s.RepairIssueAsks(passCtx, markedSince, retry)
	if repair.Changed() || (markedSince == nil && err == nil) {
		slog.Info("dispatch: repaired the asks of closed and reopened issues", repair.LogArgs()...)
	}
	if err != nil && ctx.Err() == nil {
		slog.Error("dispatch: repair the asks of closed and reopened issues", append(repair.LogArgs(), "error", docs.LoggedFault(err))...)
	}
	if began.IsZero() {
		return markedSince, retry
	}
	since := began.Add(-IssueAskRepairInterval)
	return &since, unrepaired
}

// ClosedIssueHoldingOpenAsk is the condition on `issues i` for an issue whose open asks the repair
// withdraws.
var ClosedIssueHoldingOpenAsk = `i.closed_at is not null
	and exists (select 1 from ` + askrows.Unchecked(askrows.IssueKey, askrows.RowOpen) + ` a where a.issue_key = i.key and a.row_open)`

// OpenIssueHoldingWithdrawnAsk is the condition on `issues i` for an issue whose withdrawn asks the
// repair restores.
var OpenIssueHoldingWithdrawnAsk = `i.closed_at is null
	and exists (select 1 from ` + askrows.Unchecked(askrows.IssueKey, askrows.Restorable) + ` a where a.issue_key = i.key and a.restorable)`

var issueAskRepairCandidates = `
	select statement_timestamp(), array(
		select key from (
			select i.key, 0 as pass from issues i
			where ` + ClosedIssueHoldingOpenAsk + `
			union all
			select i.key, 0 from issues i
			where ` + OpenIssueHoldingWithdrawnAsk + `
			union all
			select i.key, 1 from issues i
			where i.closed_at is not null
				and exists (
					select 1 from artifacts d join doc_settlements_pending p on p.artifact_id = d.id
					where d.issue_key = i.key and d.kind = 'doc'
						and not exists (select 1 from artifact_deletions deletion where deletion.artifact_id = d.id and deletion.deleted_at is not null)
						and ($1::timestamptz is null or p.marked_at > $1 or i.key = any($2::text[]))
				)
		) candidates
		group by key
		order by min(pass), key
	)
`

func (s *Server) RepairIssueAsks(ctx context.Context, markedSince *time.Time, retry []string) (issuekit.IssueAskRepair, time.Time, []string, error) {
	var total issuekit.IssueAskRepair
	var began time.Time
	if s.Deps.Store == nil || s.Deps.Store.Pool == nil {
		return total, began, nil, errors.New("repair issue asks: database unavailable")
	}
	ctx = store.WithBackgroundPass(poolguard.WithTransactionTracking(ctx))
	var issues []string
	if err := s.Deps.Store.Pool.QueryRow(ctx, issueAskRepairCandidates, markedSince, retry).Scan(&began, &issues); err != nil {
		return total, time.Time{}, nil, fmt.Errorf("list the issues whose asks need repair: %w", err)
	}
	var failures []error
	var unrepaired []string
	for index, issueKey := range issues {
		if ctx.Err() != nil {
			failures = append(failures, ctx.Err())
			unrepaired = append(unrepaired, issues[index:]...)
			break
		}
		repair, err := issuekit.Of(s.Server).RepairIssueAsksOf(ctx, issueKey)
		if err != nil {
			slog.Error("dispatch: repair the asks of an issue", "issue", issueKey, "error", docs.LoggedError(err))
			failures = append(failures, fmt.Errorf("%s: %w", issueKey, err))
			unrepaired = append(unrepaired, issueKey)
			continue
		}
		total.Add(repair)
	}
	if len(failures) > 0 {
		return total, began, unrepaired, fmt.Errorf("repair the asks of %d of %d issues: %w", len(failures), len(issues), errors.Join(failures...))
	}
	return total, began, unrepaired, nil
}
