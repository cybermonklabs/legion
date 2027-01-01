package mergebot

import (
	"context"
	"errors"
	"slices"
	"strings"
)

type GroupTargetCheck struct {
	ID, Target, Test string
}

// GroupTargetEvidence is the complete batch of the exact accepted staging run.
// An unselected target cannot prove an explicit check of that target.
type GroupTargetEvidence interface {
	Proves(number int, head string, check GroupTargetCheck) (selected, passed bool)
}

type memberGroupTargets struct {
	member Member
	checks []GroupTargetCheck
}

func (l *landing) bindGroupTargets(ctx context.Context, members []memberGroupTargets, first bool) (bool, error) {
	if first && slices.ContainsFunc(members, func(m memberGroupTargets) bool { return len(m.checks) > 0 }) {
		if err := l.proveGroupTargets(ctx, members); err != nil {
			return false, err
		}
	}
	checks := make(map[int][]GroupTargetCheck, len(members))
	for _, m := range members {
		ordered := append([]GroupTargetCheck{}, m.checks...)
		slices.SortFunc(ordered, func(a, b GroupTargetCheck) int { return strings.Compare(a.ID, b.ID) })
		checks[m.member.Number] = ordered
	}
	push, _ := stagingPushPosition(l.s.Pushes)
	bound, changed, err := l.store.BindLandingTargetChecks(ctx, l.s, push, checks, first)
	if err != nil {
		return false, err
	}
	if !bound {
		return false, l.fail(ctx, "the staging holds no record of the checks that its test proved")
	}
	for _, m := range members {
		if slices.Contains(changed, m.member.Number) {
			return false, l.leaveNotReady(ctx, m.member, m.member.Head, "the checks of its issue changed after the test of its group", []int{})
		}
	}
	return true, nil
}

func (l *landing) proveGroupTargets(ctx context.Context, members []memberGroupTargets) error {
	if l.b.GroupTargets == nil {
		return errors.New("the bot has no group target report reader")
	}
	push, run := stagingPushPosition(l.s.Pushes)
	evidence, err := l.b.GroupTargets(ctx, l.s, push)
	if err != nil {
		return err
	}
	if evidence == nil {
		return &landWait{reason: "the target reports of the staging's test run are not complete"}
	}
	for _, group := range members {
		m := group.member
		for _, check := range group.checks {
			if selected, passed := evidence.Proves(m.Number, m.Head, check); !selected || !passed {
				left := stagingLeft(l.s, m, LeftOwnFailure, run, check.ID, nil)
				left.UnprovenCheck = true
				return memberLeft(l.depart(ctx, m, m.Head, left))
			}
		}
	}
	return nil
}
