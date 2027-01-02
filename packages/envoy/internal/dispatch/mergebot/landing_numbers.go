package mergebot

import (
	"context"
	"fmt"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
)

// LandingNumbersLimit bounds the git worker's comparison of a unit's migration numbers with main,
// well under the minute of the merge window's lease: a worker that does not answer leaves the pass
// time to say so.
const LandingNumbersLimit = 15 * time.Second

// landingNumbers compares, just before the merge of unit onto main at mainAt, the numbers of the
// migrations that each layer adds with those that main and the layers below it already hold, in
// a repository with a Migrations setting; in any other repository it reads nothing. It asks the
// git worker, as a staging build does, to merge the unit's tested heads onto mainAt with no push.
// A group's test cannot see such a clash where main gained the number after the test, or where a
// member that merged before this unit in the same landing added it: git merges two files of one
// number cleanly, since their paths differ, and main then holds two migrations of that number.
//
// Where a layer adds a migration whose number another file already holds under another name, that
// layer and the layers above it leave the landing as LeftConflict, naming both files and asking
// for a new number, and left is true: the caller merges nothing in this pass, and the next pass
// lands the others. The departure holds the head out of later groups until it changes. An answer
// that compared no numbers (a worker that predates the comparison, an error, or git that cannot
// merge the unit) merges nothing: the first two wait for a later pass, the last fails the landing.
func (l *landing) landingNumbers(ctx context.Context, unit []Member, mainAt string, workflows bool) (left bool, err error) {
	files, set := l.b.Migrations[l.s.Repo]
	if !set {
		return false, nil
	}
	top := unit[len(unit)-1]
	ask, cancel := context.WithTimeout(ctx, LandingNumbersLimit)
	defer cancel()
	access, err := l.b.Tokens.StagingAccess(ask, l.s.Repo, workflows)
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
	switch {
	case err != nil:
		return false, fmt.Errorf("git did not compare the migration numbers of #%d with main at %s: %w", top.Number, mainAt, err)
	case answer.Conflict != nil:
		return false, l.fail(ctx, fmt.Sprintf("git does not merge #%d into main at %s, so the merge bot cannot compare its migration numbers with main's", answer.Conflict.Number, mainAt))
	case answer.Numbers == nil:
		return false, fmt.Errorf("the git worker compared no migration numbers of #%d with main: it answered without the comparison, as a worker older than it does", top.Number)
	case answer.Numbers.Clash != nil:
		return true, l.leaveForNumber(ctx, unit, *answer.Numbers.Clash)
	case answer.Numbers.Compared != len(unit):
		return false, fmt.Errorf("the git worker compared the migration numbers of %d of the %d layers of #%d with main", answer.Numbers.Compared, len(unit), top.Number)
	}
	return false, nil
}

// leaveForNumber records that the layer of unit that clash names, and the layers above it, leave
// the landing, as LeftConflict with a test that names both files.
func (l *landing) leaveForNumber(ctx context.Context, unit []Member, clash conflicts.NumberClash) error {
	m, found := memberNumber(unit, clash.Number)
	if !found {
		return fmt.Errorf("git names a migration number clash of #%d, which is not in the unit of #%d", clash.Number, unit[len(unit)-1].Number)
	}
	where := "on main"
	if clash.HeldBy != 0 {
		where = fmt.Sprintf("in #%d, the layer below it", clash.HeldBy)
	}
	test := fmt.Sprintf("%s has migration number %q, which %s %s already has: take a new number", clash.Added, clash.Value, clash.Held, where)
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
	l.b.log().Warn("dispatch: merge bot: a member leaves its landing: it adds a migration whose number main already has under another name",
		"repo", l.s.Repo, "staging", l.s.ID, "number", m.Number, "head", m.Head, "added", clash.Added, "held", clash.Held, "migration_number", clash.Value, "reason", test)
	return nil
}
