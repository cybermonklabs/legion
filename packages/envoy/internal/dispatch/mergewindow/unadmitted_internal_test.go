package mergewindow

import (
	"fmt"
	"testing"
)

// A row's Reason is the omission its pass recorded, unless that omission follows from another pull
// request at the head or from the head's kept check and its own verdict there is not Free: then,
// as where nothing was recorded and the verdict is not Free, the verdict's line, which refuses
// unless the verdict is Not judged. A Free verdict with nothing recorded names no rule and refuses
// nothing. #2's trunk outranks the wait for the cap that a later rule gave its head; #3's own hold
// outranks the sibling it shares its head with; #4 names no rule; #5 is not judged; #6 keeps the
// contingent reason, since its verdict is Free.
func TestAnUnadmittedRowPrefersTheRuleThatLeftItOutToAContingentReason(t *testing.T) {
	t.Parallel()
	s := Snapshot{Repo: "acme/widgets", DefaultBranch: "main", BaseSHA: "base", Bot: &BotFacts{}}
	for n := 1; n <= 6; n++ {
		s.PullRequests = append(s.PullRequests, PullRequest{Number: n, Head: "h", HeadRef: "b" + string(rune('0'+n)), BaseRef: "main", StackKnown: true})
	}
	w := newWindow(s)
	const trunk, shared = "its stack lands on dev, not on main", "it shares its head with #1, which its head's check does not free"
	w.omitted = map[HeadRef]omission{
		{Number: 2, Head: "h"}: {reason: trunk, refused: true},
		{Number: 3, Head: "h"}: {reason: shared, refused: true, contingent: true},
		{Number: 6, Head: "h"}: {reason: shared, refused: true, contingent: true},
	}
	verdicts := []HeadVerdict{{Head: "h", PullRequests: []PullRequestVerdict{
		{Number: 1, Kind: Free},
		{Number: 2, Kind: WaitsForCap, Line: "#2 waits for a place in the merge queue"},
		{Number: 3, Kind: Held, Line: "#3 is held by #9"},
		{Number: 4, Kind: Free},
		{Number: 5, Kind: NotJudged, Line: "#5 is not judged. Not read: the queue of #5."},
		{Number: 6, Kind: Free},
	}}}
	rows := w.unadmitted(verdicts, []Admission{{Number: 1, Head: "h", Kind: Free}})
	want := []Unadmitted{
		{Number: 2, Head: "h", Kind: WaitsForCap, Reason: trunk, Refused: true},
		{Number: 3, Head: "h", Kind: Held, Reason: "#3 is held by #9", Refused: true},
		{Number: 4, Head: "h", Kind: Free, Reason: noRuleNamed},
		{Number: 5, Head: "h", Kind: NotJudged, Reason: "#5 is not judged. Not read: the queue of #5."},
		{Number: 6, Head: "h", Kind: Free, Reason: shared, Refused: true},
	}
	if len(rows) != len(want) {
		t.Fatalf("unadmitted = %+v; want %+v", rows, want)
	}
	for k := range want {
		if rows[k] != want[k] {
			t.Errorf("row %d = %+v; want %+v", k, rows[k], want[k])
		}
	}
}

// A world of the replay records no omission, and omits nothing from the window it copies.
func TestAReplayWorldRecordsNoOmission(t *testing.T) {
	t.Parallel()
	s := Snapshot{Repo: "acme/widgets", DefaultBranch: "main", BaseSHA: "base", Bot: &BotFacts{},
		PullRequests: []PullRequest{{Number: 1, Head: "h1", HeadRef: "b1", BaseRef: "main", StackKnown: true}}}
	w := newWindow(s)
	w.omit(0, "h1", omission{reason: "a draft pull request", refused: true})
	v, _ := w.world(nil, nil, nil, nil, nil, nil)
	v.omit(0, "h1", omission{reason: "it is in the merge queue", refused: true})
	if len(v.omitted) != 0 {
		t.Errorf("the world recorded omissions %+v; want none", v.omitted)
	}
	if o := w.omitted[HeadRef{Number: 1, Head: "h1"}]; len(w.omitted) != 1 || o.reason != "a draft pull request" {
		t.Errorf("the window's omissions = %+v; want its own draft alone", w.omitted)
	}
}

// A member left out because it shares its head with a sibling that its head's check does not free
// is refused only where the sibling's final verdict is Held. The replay can turn a hold that admit
// saw into Not judged, and a later pass that reads the sibling's fact can then admit the member.
func TestASharedHeadRefusesOnlyWhereTheSiblingsFinalVerdictHoldsIt(t *testing.T) {
	t.Parallel()
	const shared = "it shares its head with #2, which its head's check does not free"
	for _, tc := range []struct {
		name    string
		final   VerdictKind
		refused bool
	}{
		{"the replay turned the hold Not judged", NotJudged, false},
		{"the hold stands", Held, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := Snapshot{Repo: "acme/widgets", DefaultBranch: "main", BaseSHA: "base", Bot: &BotFacts{}, PullRequests: []PullRequest{
				{Number: 1, Head: "h", HeadRef: "b1", BaseRef: "main", StackKnown: true},
				{Number: 2, Head: "h", HeadRef: "b2", BaseRef: "main", StackKnown: true},
			}}
			w := newWindow(s)
			w.omitShared(headJudgement{head: "h", members: []int{0, 1}, judged: []judgement{{kind: Free}, {kind: Held}}}, 1)
			verdicts := []HeadVerdict{{Head: "h", PullRequests: []PullRequestVerdict{
				{Number: 1, Kind: Free},
				{Number: 2, Kind: tc.final, Line: "#2 is not free"},
			}}}
			rows := w.unadmitted(verdicts, nil)
			want := Unadmitted{Number: 1, Head: "h", Kind: Free, Reason: shared, Refused: tc.refused}
			if len(rows) != 2 || rows[0] != want {
				t.Fatalf("unadmitted = %+v; want first %+v", rows, want)
			}
		})
	}
}

// Where more than one sibling at a member's head is not free, the member's row names a sibling
// whose final verdict is Held and refuses, whichever sibling admit met first; with none Held, it
// names a Not judged sibling and refuses nothing.
func TestASharedHeadNamesTheSiblingThatHoldsItOfSeveral(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name         string
		admit, final []VerdictKind
		holder       int
		refused      bool
	}{
		{"admit met a Not judged sibling before a held one", []VerdictKind{Free, NotJudged, Held}, []VerdictKind{Free, NotJudged, Held}, 3, true},
		{"the replay freed the sibling admit met", []VerdictKind{Free, Held, NotJudged}, []VerdictKind{Free, Free, NotJudged}, 3, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := Snapshot{Repo: "acme/widgets", DefaultBranch: "main", BaseSHA: "base", Bot: &BotFacts{}}
			var judged []judgement
			var final []PullRequestVerdict
			for k := range tc.admit {
				n := k + 1
				s.PullRequests = append(s.PullRequests, PullRequest{Number: n, Head: "h", HeadRef: "b" + string(rune('0'+n)), BaseRef: "main", StackKnown: true})
				judged = append(judged, judgement{kind: tc.admit[k]})
				final = append(final, PullRequestVerdict{Number: n, Kind: tc.final[k], Line: "not free"})
			}
			w := newWindow(s)
			w.omitShared(headJudgement{head: "h", members: []int{0, 1, 2}, judged: judged}, 1)
			rows := w.unadmitted([]HeadVerdict{{Head: "h", PullRequests: final}}, nil)
			want := Unadmitted{Number: 1, Head: "h", Kind: Free, Reason: fmt.Sprintf("it shares its head with #%d, which its head's check does not free", tc.holder), Refused: tc.refused}
			if len(rows) == 0 || rows[0] != want {
				t.Fatalf("unadmitted = %+v; want first %+v", rows, want)
			}
		})
	}
}
