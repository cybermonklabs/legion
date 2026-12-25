package main

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/loadtest/githubfake"
)

func (m historyMoveFact) name() string {
	return fmt.Sprintf("%s %s to %s", m.Repo, m.Branch, m.Tip)
}

func (h *resultsHistoryInput) movesMeasure() measure {
	var v historyVerdict
	switch {
	case h.Window == nil:
		v.none = historyNoFile(resultsHistoryWindowFile)
	case h.MovesUnread != "":
		v.none = h.MovesUnread
	}
	if v.none != "" {
		return v.measure(measureResultsMovesNoReused)
	}
	examined, pending := 0, 0
	var exempt []string
	for _, m := range h.Moves {
		if !m.Default {
			continue
		}
		switch {
		case m.LateRedelivery:
			exempt = append(exempt, m.name())
			continue
		case m.TakenAt.IsZero():
			v.unknown = append(v.unknown, "the fake never took the move "+m.name())
			continue
		case m.StoredAt.IsZero():
			v.unknown = append(v.unknown, "branch_tips never named the move "+m.name()+", which is no planned late redelivery")
			continue
		case m.Own == nil:
			v.unknown = append(v.unknown, "the plan gives the move "+m.name()+" no result of its own")
			continue
		}
		own := *m.Own
		before := h.standingOf(historyCaptureBefore, own.Issue, own.Commit)
		seen := map[string]bool{}
		for _, r := range h.Window.Reads {
			if r.Issue != own.Issue || r.Answer == nil {
				continue
			}
			standings := historyStandingsAt(*r.Answer, own.Commit)
			switch {
			case len(standings) == 0 || (!m.Until.IsZero() && !r.At.Before(m.Until)):
			case r.At.Before(m.TakenAt):
				for _, s := range standings {
					before = append(before, s.Answer)
				}
			case r.At.Before(m.StoredAt):
				pending++
			default:
				for _, s := range standings {
					switch s.Answer {
					case historyAnswerOtherCommit:
						v.violations = append(v.violations, fmt.Sprintf("%s read %d (%s) of %s at %s, after Dispatch stored %s at %s: its own result %s at %s stands other_commit",
							r.Class, r.ID, r.Route, own.Issue, r.At.UTC().Format(time.RFC3339), m.name(), m.StoredAt.UTC().Format(time.RFC3339), s.ID, own.Commit))
					case historyAnswerAtBasis:
						seen[r.Route] = true
					}
				}
			}
		}
		switch {
		case len(before) == 0:
			v.unknown = append(v.unknown, fmt.Sprintf("no answer of the own result of %s (%s at %s) before the move", m.name(), own.Issue, own.Commit))
			continue
		case slices.ContainsFunc(before, func(a string) bool { return a != historyAnswerOtherCommit }):
			v.unknown = append(v.unknown, fmt.Sprintf("the own result of %s (%s at %s) stood %s before the move, not no (other_commit)", m.name(), own.Issue, own.Commit, strings.Join(before, ", ")))
			continue
		}
		judged := true
		for _, route := range historyRoutes {
			if !seen[route] {
				judged = false
				v.unknown = append(v.unknown, fmt.Sprintf("no %s read of %s after Dispatch stored %s, before the next move, answered its own result at %s", route, own.Issue, m.name(), own.Commit))
			}
		}
		if judged {
			examined++
		}
	}
	if examined == 0 && len(v.unknown) == 0 && len(v.violations) == 0 {
		v.none = "the plan moves no default branch but by its late redelivery"
	}
	v.passed = fmt.Sprintf("over %d default-branch moves, each by its own result on both routes; %d planned late redeliveries excluded (%s); %d reads between the fake's move and its store not judged",
		examined, len(exempt), strings.Join(exempt, "; "), pending)
	return v.measure(measureResultsMovesNoReused)
}

func (h *resultsHistoryInput) latePushMeasure() measure {
	var v historyVerdict
	var late *historyLatePush
	if h.Window != nil {
		late = h.Window.LatePush
	}
	switch {
	case h.Window == nil:
		v.none = historyNoFile(resultsHistoryWindowFile)
	case h.Late == nil:
		v.none = "the plan writes no result at the late push's commit"
	case late == nil:
		v.none = resultsHistoryWindowFile + " holds no late push"
	case late.DeliveredAt.IsZero():
		v.none = fmt.Sprintf("the late push of %s to %s was never delivered (%s)", late.Branch, late.After, late.Answer)
	}
	if v.none != "" {
		return v.measure(measureResultsMovesLatePush)
	}
	switch {
	case h.Window.RequestsUnread != "":
		v.unknown = append(v.unknown, fmt.Sprintf("the fake's request log could not be read whole, to sequence %d: %s", h.Window.RequestsSeq, h.Window.RequestsUnread))
	case h.Window.Requests == nil:
		v.unknown = append(v.unknown, resultsHistoryWindowFile+" holds no request log of the fake")
	case !slices.ContainsFunc(h.Window.Requests, func(r githubfake.RequestRecord) bool {
		return r.Class == historyCompareClass && slices.Contains(r.Commits, late.Before) && slices.Contains(r.Commits, late.After) &&
			!r.At.Before(late.DeliveredAt.Add(-historyCensusTolerance))
	}):
		v.violations = append(v.violations, fmt.Sprintf("the fake's log holds no comparison of %s and %s after the late push's delivery at %s",
			late.Before, late.After, late.DeliveredAt.UTC().Format(time.RFC3339)))
	}
	overtaking := ""
	for _, m := range h.Moves {
		if m.Kind == historyStepLatePush && strings.EqualFold(m.Repo, late.Repo) && m.Branch == late.Branch && m.Tip != late.After {
			overtaking = m.Tip
		}
	}
	read := 0
	for _, t := range late.Tips {
		switch {
		case t.Error != "" || overtaking == "":
		case t.Tip != overtaking:
			v.violations = append(v.violations, fmt.Sprintf("branch_tips named %s at %s after the late push's delivery, not %s", t.Tip, t.At.UTC().Format(time.RFC3339), overtaking))
			read++
		default:
			read++
		}
	}
	switch {
	case overtaking == "":
		v.unknown = append(v.unknown, "the plan names no later push that overtakes the late push")
	case read == 0:
		v.unknown = append(v.unknown, fmt.Sprintf("no reading of branch_tips after the late push's delivery (%d failed)", len(late.Tips)))
	}
	v.violations = append(v.violations, h.equalsMain(h.Late.Issue, h.Late.Commit, &v.unknown)...)
	v.passed = fmt.Sprintf("the late push of %s to %s, delivered at %s, was compared at intake, branch_tips named %s in %d readings after it, and its result at %s stands as main's; the fake dropped %d requests of the classes other than the comparison from its log, and holds every comparison whatever its age",
		late.Branch, late.After, late.DeliveredAt.UTC().Format(time.RFC3339), overtaking, read, h.Late.Commit, h.Window.RequestsDropped)
	return v.measure(measureResultsMovesLatePush)
}

func (h *resultsHistoryInput) sideBaseMeasure() measure {
	var v historyVerdict
	var sides []historyMoveFact
	for _, m := range h.Moves {
		if !m.Default && m.Own != nil {
			sides = append(sides, m)
		}
	}
	var notMoved []string
	for _, s := range h.SideNotMoved {
		notMoved = append(notMoved, fmt.Sprintf("%s %s: %s", s.Repo, s.Base, s.Reason))
	}
	switch {
	case h.Window == nil:
		v.none = historyNoFile(resultsHistoryWindowFile)
	case len(sides) == 0:
		v.none = "the plan moves no side base where a result can sit; not moved: " + historyExamplesOf(notMoved)
	}
	if v.none != "" {
		return v.measure(measureResultsMovesSideBase)
	}
	judged := 0
	for _, m := range sides {
		switch {
		case m.TakenAt.IsZero():
			v.unknown = append(v.unknown, "the fake never took the move "+m.name())
			continue
		case m.StoredAt.IsZero():
			v.unknown = append(v.unknown, "branch_tips never named the move "+m.name())
			continue
		}
		own := *m.Own
		reads := 0
		for _, r := range h.readsOf(historyReadSide) {
			if r.Issue != own.Issue || r.Answer == nil || r.At.Before(m.StoredAt) {
				continue
			}
			got := historyStandingsAt(*r.Answer, own.Commit)
			if len(got) == 0 {
				continue
			}
			want, missing := h.usableAnswer(historyCaptureMain, own.Issue, r.Route)
			if missing != "" {
				v.unknown = append(v.unknown, missing)
				continue
			}
			reads++
			if !historyStandingsEqual(got, historyStandingsAt(want, own.Commit)) {
				v.violations = append(v.violations, fmt.Sprintf("side read %d (%s) of %s after Dispatch stored %s: the result at %s stands %s, main's %s",
					r.ID, r.Route, own.Issue, m.name(), own.Commit, historyStandingsText(got), historyStandingsText(historyStandingsAt(want, own.Commit))))
			}
		}
		if reads == 0 {
			v.unknown = append(v.unknown, fmt.Sprintf("no side read of %s after Dispatch stored %s answered its result at %s", own.Issue, m.name(), own.Commit))
			continue
		}
		v.violations = append(v.violations, h.equalsMain(own.Issue, own.Commit, &v.unknown)...)
		judged++
	}
	v.passed = fmt.Sprintf("over %d side-base results, each read after Dispatch stored its tip and in the head capture as main answers; bases not moved: %s",
		judged, historyExamplesOf(notMoved))
	return v.measure(measureResultsMovesSideBase)
}
