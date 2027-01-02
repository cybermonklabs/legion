package mergebot

import (
	"context"
	"errors"
	"fmt"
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

// errMembersLeft tells the landing that members left it, for any reason: the landing lands the
// others, from its start, without them.
var errMembersLeft = errors.New("members left the landing alone")

func (l *landing) bindGroupTargets(ctx context.Context, members []memberGroupTargets, first bool) (bool, error) {
	if first && slices.ContainsFunc(members, func(m memberGroupTargets) bool { return len(m.checks) > 0 }) {
		ok, err := l.proveGroupTargets(ctx, members)
		if err != nil || !ok {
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
	same, err := l.store.BindLandingTargetChecks(ctx, l.s, push, checks, first)
	if err != nil {
		return false, err
	}
	if !same {
		return false, l.fail(ctx, "the remaining members' staging checks no longer match the proof recorded before landing")
	}
	return true, nil
}

// proveGroupTargets reads, before the first merge, whether the staging run proved each check that
// an issue of members names. A member with such a check not selected or not passed leaves alone,
// as LeftCheckNotProven, with the stack layers above it: the landing answers errMembersLeft, and
// the others merge from the same staging commit with no new test (spec d-main-moves). Where no
// member stays, the landing fails, with the departures in the same write.
func (l *landing) proveGroupTargets(ctx context.Context, members []memberGroupTargets) (bool, error) {
	if l.b.GroupTargets == nil {
		return false, errors.New("the bot has no group target report reader")
	}
	push, run := stagingPushPosition(l.s.Pushes)
	evidence, err := l.groupTargetEvidence(ctx, push)
	if err != nil || evidence == nil {
		return false, err
	}
	var departures []StagingLeft
	var failures []string
	for _, group := range members {
		m := group.member
		for _, check := range group.checks {
			selected, passed := evidence.Proves(m.Number, m.Head, check)
			if selected && passed {
				continue
			}
			left := stagingLeft(l.s, m, LeftCheckNotProven, run, check.ID, nil)
			left.IssueKey = l.b.evaluatedDepartureIssue(l.s.Repo, m, left.Head)
			departures = append(departures, left)
			failures = append(failures, fmt.Sprintf("#%d's check %s", m.Number, check.ID))
			break
		}
	}
	if len(departures) == 0 {
		return true, nil
	}
	departures = l.withLayersAbove(departures, run)
	gone := make(map[int]bool, len(departures))
	for _, left := range departures {
		gone[left.Number] = true
	}
	reason := "the staging run did not prove " + strings.Join(failures, ", ")
	if !slices.ContainsFunc(members, func(m memberGroupTargets) bool { return !gone[m.member.Number] }) {
		return false, l.fail(ctx, reason, departures...)
	}
	if err := l.store.RecordLandingDeparture(ctx, departures...); err != nil {
		return false, err
	}
	l.b.log().Info("dispatch: merge bot: members leave the landing alone; the others merge from the same staging commit with no new test",
		"repo", l.s.Repo, "staging", l.s.ID, "reason", reason)
	return false, errMembersLeft
}

func (l *landing) groupTargetEvidence(ctx context.Context, push int) (GroupTargetEvidence, error) {
	evidence, err := l.b.GroupTargets(ctx, l.s, push)
	if err != nil || evidence == nil {
		return nil, err
	}
	at := slices.IndexFunc(l.s.Pushes, func(p StagingPush) bool { return p.N == push })
	if at < 0 || len(l.s.Pushes[at].Named) == 0 {
		return evidence, nil
	}
	first, err := l.b.GroupTargets(ctx, l.s, l.s.Pushes[at].NamedOf)
	if err != nil || first == nil {
		return nil, err
	}
	return namedRunEvidence{named: evidence, first: first}, nil
}

type namedRunEvidence struct{ named, first GroupTargetEvidence }

func (e namedRunEvidence) Proves(number int, head string, check GroupTargetCheck) (selected, passed bool) {
	if selected, passed := e.named.Proves(number, head, check); selected {
		return true, passed
	}
	return e.first.Proves(number, head, check)
}
