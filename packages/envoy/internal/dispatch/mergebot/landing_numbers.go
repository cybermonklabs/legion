package mergebot

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
)

// LandingNumbersLimit bounds the git worker's comparison of a unit's migration numbers with main,
// well under the minute of the merge window's lease. The comparison also ends before the last 30
// seconds of the lease, which a unit's merge needs, so a worker that does not answer leaves the
// pass time to say so.
const LandingNumbersLimit = 15 * time.Second

var errMainMovedBeforeMerge = fmt.Errorf("main moved after the migration comparison: %w", errLandingWaits)

func landingWaitReason(err error) string {
	if errors.Is(err, errMainMovedBeforeMerge) {
		return "main moved before the merge"
	}
	return "readiness changed before the merge"
}

func (l *landing) landingNumbers(ctx context.Context, unit []Member, mainAt, branch string) (stop bool, err error) {
	files, set := l.b.Migrations[l.s.Repo]
	if !set {
		return false, nil
	}
	top := unit[len(unit)-1]
	limit := LandingNumbersLimit
	if deadline, bounded := ctx.Deadline(); bounded {
		limit = min(limit, time.Until(deadline)-landUnitBudget)
	}
	if ctx.Err() != nil {
		return true, nil
	}
	if limit <= 0 {
		l.b.log().Info("dispatch: merge bot: the landing waits for a new lease: too little of this one is left to compare migration numbers and then merge",
			"repo", l.s.Repo, "staging", l.s.ID, "number", top.Number, "lease_left", limit+landUnitBudget)
		return true, nil
	}
	ask, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	access, err := l.b.Tokens.StagingAccess(ask, l.s.Repo, false)
	if err != nil {
		return false, fmt.Errorf("get access to compare the migration numbers of #%d with main: %w", top.Number, err)
	}
	req := conflicts.StageRequest{Repo: l.s.Repo, Token: access.Token, Proxy: access.Proxy, Base: mainAt,
		Numbers: &conflicts.StageNumbers{Dir: files.Dir, Pattern: files.Number}}
	for _, m := range unit {
		below := ""
		if m.Lower != 0 {
			lower, found := memberNumber(l.s.Members, m.Lower)
			if !found || lower.Head == "" {
				return false, fmt.Errorf("the staging holds no head of #%d, the layer below #%d", m.Lower, m.Number)
			}
			below = lower.Head
		}
		req.Members = append(req.Members, conflicts.StageMember{Number: m.Number, Head: m.Head, Below: below})
	}
	answer, err := l.b.Builder.Stage(ask, req)
	if err == nil && (answer.Conflict != nil || answer.Numbers != nil && answer.Numbers.Clash != nil) {
		current, err := l.migrationBaseCurrent(ctx, mainAt, branch)
		if err != nil || !current {
			return true, err
		}
	}
	switch {
	case err != nil:
		return false, fmt.Errorf("git did not compare the migration numbers of #%d with main at %s: %w", top.Number, mainAt, err)
	case answer.Conflict != nil:
		return true, l.fail(ctx, fmt.Sprintf("git does not merge #%d into main at %s, so the merge bot cannot compare its migration numbers with main's", answer.Conflict.Number, mainAt))
	case answer.Numbers == nil:
		return false, fmt.Errorf("the git worker compared no migration numbers of #%d with main: its answer has no comparison, so the worker is older than this merge bot", top.Number)
	case answer.Numbers.Clash != nil:
		return true, l.leaveForNumber(ctx, unit, *answer.Numbers.Clash, branch)
	case answer.Numbers.Compared != len(unit):
		return false, fmt.Errorf("the git worker compared the migration numbers of %d of the %d layers of #%d with main", answer.Numbers.Compared, len(unit), top.Number)
	}
	return false, nil
}

func (l *landing) migrationBaseCurrent(ctx context.Context, mainAt, branch string) (bool, error) {
	head, err := l.reads.BranchHead(ctx, l.s.Repo, branch)
	return head == mainAt, err
}

func (l *landing) leaveForNumber(ctx context.Context, unit []Member, clash conflicts.NumberClash, branch string) error {
	m, found := memberNumber(unit, clash.Number)
	if !found {
		return fmt.Errorf("git names a migration number clash of #%d, which is not in the unit of #%d", clash.Number, unit[len(unit)-1].Number)
	}
	where := "on " + branch
	switch clash.HeldBy {
	case 0:
	case clash.Number:
		where = "in the same pull request"
	default:
		where = fmt.Sprintf("in #%d below it", clash.HeldBy)
	}
	test := fmt.Sprintf("%s has migration number %q that %s %s already has: take a new number", clash.Added, clash.Value, clash.Held, where)
	_, run := stagingPushPosition(l.s.Pushes)
	left := withLayersAbove(l.s, []StagingLeft{stagingLeft(l.s, m, LeftConflict, run, test, nil)}, run)
	for i := range left {
		if layer, found := memberNumber(l.s.Members, left[i].Number); found {
			left[i].IssueKey = l.b.evaluatedDepartureIssue(l.s.Repo, layer, layer.Head)
		}
	}
	if err := l.store.RecordLandingDeparture(ctx, left...); err != nil {
		return err
	}
	l.b.log().Warn("dispatch: merge bot: a member leaves its landing: it adds a migration whose number another migration already has",
		"repo", l.s.Repo, "staging", l.s.ID, "number", m.Number, "head", m.Head, "added", clash.Added, "held", clash.Held, "migration_number", clash.Value, "reason", test)
	return nil
}
