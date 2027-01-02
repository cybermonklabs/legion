package mergewindow_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

// unadmittedRow is e's Unadmitted row of #n at head, if any.
func unadmittedRow(e mergewindow.Evaluation, n int, head string) (mergewindow.Unadmitted, bool) {
	i := slices.IndexFunc(e.Unadmitted, func(u mergewindow.Unadmitted) bool { return u.Number == n && u.Head == head })
	if i < 0 {
		return mergewindow.Unadmitted{}, false
	}
	return e.Unadmitted[i], true
}

func admittedAt(e mergewindow.Evaluation, n int, head string) bool {
	return slices.ContainsFunc(e.Admissions, func(a mergewindow.Admission) bool { return a.Number == n && a.Head == head })
}

func botTakes(numbers ...int) map[int]mergewindow.BotTake {
	takes := make(map[int]mergewindow.BotTake, len(numbers))
	for _, n := range numbers {
		takes[n] = mergewindow.BotTake{Take: true}
	}
	return takes
}

// With the merge bot on, the evaluation writes one Unadmitted row, with its reason, for each open
// pull request at its head that the admission list does not hold: a draft (#2), one whose review
// GitHub requires (#3), one that a ready pull request of higher rank holds (#4), and a member of
// a group in flight whose head moved (#5, at the head the group holds); the draft, the hold and
// the move refuse it at that head. It writes none for a pull request it admits (#1, and #5 at its
// new head).
func TestTheEvaluationNamesWhyItDoesNotAdmitAnOpenPullRequest(t *testing.T) {
	t.Parallel()
	s := window(
		pull(1, issueAt("ACME", 1)),
		pull(2, issueAt("ACME", 2), func(p *mergewindow.PullRequest) { p.Draft = true }),
		pull(3, issueAt("ACME", 3), reviewRequired),
		pull(4, issueAt("ACME", 4)),
		pull(5, issueAt("ACME", 5)))
	s.Bot = &mergewindow.BotFacts{InFlight: []mergewindow.HeadRef{{Number: 5, Head: "h5-staged"}}, Takes: botTakes(1, 2, 3, 4, 5)}
	e := mergewindow.Evaluate(s, answer(s, edge{headOf(4), headOf(1)}))
	for _, n := range []int{1, 5} {
		if !admittedAt(e, n, headOf(n)) {
			t.Fatalf("#%d is not admitted at its head: admissions %+v, unadmitted %+v", n, e.Admissions, e.Unadmitted)
		}
		if got, found := unadmittedRow(e, n, headOf(n)); found {
			t.Errorf("#%d, admitted at its head, also has the unadmitted row %+v", n, got)
		}
	}
	for _, tc := range []struct {
		n          int
		head, want string
		kind       mergewindow.VerdictKind
		refused    bool
	}{
		{2, headOf(2), "a draft pull request", -1, true},
		{3, headOf(3), "GitHub requires a review", -1, false},
		{4, headOf(4), "#1", mergewindow.Held, true},
		{5, "h5-staged", "its head moved from h5-staged to h5", mergewindow.NotJudged, true},
	} {
		if admittedAt(e, tc.n, tc.head) {
			t.Fatalf("#%d is admitted at %s: %+v", tc.n, tc.head, e.Admissions)
		}
		got, found := unadmittedRow(e, tc.n, tc.head)
		if !found || !strings.Contains(got.Reason, tc.want) || tc.kind >= 0 && got.Kind != tc.kind || tc.refused && !got.Refused {
			t.Errorf("#%d at %s has the unadmitted row %+v (found %t); want one whose reason names %q, kind %d where given, refused where %t", tc.n, tc.head, got, found, tc.want, tc.kind, tc.refused)
		}
	}
	if want := 4; len(e.Unadmitted) != want {
		t.Errorf("the evaluation wrote %d unadmitted rows, want %d: %+v", len(e.Unadmitted), want, e.Unadmitted)
	}

	s.Bot = nil
	if e := mergewindow.Evaluate(s, answer(s, edge{headOf(4), headOf(1)})); e.Unadmitted != nil {
		t.Errorf("with the merge bot off the evaluation wrote unadmitted rows %+v, want none", e.Unadmitted)
	}
}

// Two pull requests share a head that ready #1, of higher rank, holds. The row of each names its
// own hold, by #1, not the contingent reason that it shares its head with the other pull request
// there, and refuses it there.
func TestAnUnadmittedRowOfAHeldPullRequestNamesItsOwnHolder(t *testing.T) {
	t.Parallel()
	s := window(pull(1, issueAt("ACME", 1)), pull(4, issueAt("ACME", 4)), pull(5, issueAt("ACME", 5), atHead(headOf(4))))
	s.Bot = &mergewindow.BotFacts{Takes: botTakes(1, 4, 5)}
	e := mergewindow.Evaluate(s, answer(s, edge{headOf(4), headOf(1)}))
	for _, n := range []int{4, 5} {
		if _, v := verdictOf(t, e.Heads, n); v.Kind != mergewindow.Held {
			t.Fatalf("#%d's verdict = kind %d %q; want held by #1", n, v.Kind, v.Line)
		}
		got, found := unadmittedRow(e, n, headOf(4))
		if !found || !strings.Contains(got.Reason, "conflict to #1") || strings.Contains(got.Reason, "which its head's check does not free") || !got.Refused {
			t.Errorf("#%d at %s has the unadmitted row %+v (found %t); want a refusal whose reason names its hold by #1, not the pull request it shares its head with", n, headOf(4), got, found)
		}
	}
}

// An open pull request whose head is not read has a row at the head "", and a member of a group
// in flight whose head is not read has one at the head the group holds, each Not judged and
// naming the unread head.
func TestAnUnadmittedRowNamesAnUnreadHead(t *testing.T) {
	t.Parallel()
	s := window(pull(1, issueAt("ACME", 1)), pull(6, issueAt("ACME", 6), func(p *mergewindow.PullRequest) { p.Head, p.FactsHead, p.ChecksHead = "", "", "" }))
	s.Bot = &mergewindow.BotFacts{InFlight: []mergewindow.HeadRef{{Number: 6, Head: "h6-staged"}}, Takes: botTakes(1, 6)}
	e := mergewindow.Evaluate(s, answer(s))
	for _, head := range []string{"", "h6-staged"} {
		got, found := unadmittedRow(e, 6, head)
		if !found || got.Kind != mergewindow.NotJudged || !strings.Contains(got.Reason, "head is not read") || got.Refused {
			t.Errorf("#6 at %q has the unadmitted row %+v (found %t); want one Not judged naming its unread head, which refuses nothing", head, got, found)
		}
	}
}
