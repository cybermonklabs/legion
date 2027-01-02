package verification

import (
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

const (
	groupHead = "9999999999999999999999999999999999999999"
	headC     = "dddddddddddddddddddddddddddddddddddddddd"
)

func passing(issue string, revision int64) MemberDecision {
	return MemberDecision{Issue: issue, Revision: revision, Pass: true}
}

func failing(issue string, revision int64, detail string) MemberDecision {
	return MemberDecision{Issue: issue, Revision: revision, Missing: []Missing{{Kind: KindCheck, Detail: detail}}}
}

func group(members ...GroupMember) GroupInput {
	return GroupInput{Repo: repo, Head: groupHead, Live: true, Bound: true, Members: members}
}

func TestAGroupPassesWhenEveryMemberPassesAtItsQueuedHead(t *testing.T) {
	t.Parallel()
	d := DecideGroup(group(
		GroupMember{Number: 8, Head: headB, Position: 2, Current: headB, Decisions: []MemberDecision{passing("ACME-2", 12)}},
		GroupMember{Number: 7, Head: headA, Position: 1, Current: headA, Decisions: []MemberDecision{passing(issue, 11)}},
	))
	if d.Outcome != GroupDecided || !d.Pass || d.Conclusion() != "success" || len(d.Missing) != 0 {
		t.Fatalf("decision = %+v, want a decided pass", d)
	}
	if d.Members[0].Number != 7 || d.Members[1].Number != 8 {
		t.Fatalf("members are not in queue order: %+v", d.Members)
	}
	if got := d.Title(); got != "Every pull request of this merge group passes" {
		t.Fatalf("title = %q", got)
	}
	for _, want := range []string{"- #7 at `" + headA + "`: passes (ACME-1 decision 11)", "- #8 at `" + headB + "`: passes (ACME-2 decision 12)"} {
		if !strings.Contains(d.Summary(), want) {
			t.Fatalf("summary lacks %q:\n%s", want, d.Summary())
		}
	}
}

func TestAGroupFailsAndNamesAMemberThatDoesNotPass(t *testing.T) {
	t.Parallel()
	d := DecideGroup(group(
		GroupMember{Number: 7, Head: headA, Position: 1, Current: headA, Decisions: []MemberDecision{passing(issue, 11)}},
		GroupMember{Number: 8, Head: headB, Position: 2, Current: headB, Decisions: []MemberDecision{failing("ACME-2", 12, "k2 reads no at "+short(headB))}},
	))
	if d.Outcome != GroupDecided || d.Pass || d.Conclusion() != "failure" {
		t.Fatalf("decision = %+v, want a decided failure", d)
	}
	if len(d.Missing) != 1 || d.Missing[0].Kind != KindMember || !strings.HasPrefix(d.Missing[0].Detail, "#8 does not pass at "+short(headB)+" for ACME-2 (decision 12): k2 reads no") {
		t.Fatalf("missing = %+v, want #8 named with its reason", d.Missing)
	}
	if got := d.Title(); got != "#8 of this merge group does not pass" {
		t.Fatalf("title = %q", got)
	}
	if !strings.Contains(d.Summary(), "- #8 at `"+headB+"`: does not pass") || !strings.Contains(d.Summary(), "- #7 at `"+headA+"`: passes") {
		t.Fatalf("summary:\n%s", d.Summary())
	}
}

// A pass stored at the head the queue listed a member at counts nothing once the member has moved:
// the group commit merges the old head, which is no longer the pull request (spec R27, R28 (4)).
func TestAGroupFailsWhenAMemberMovedAfterTheQueueListedIt(t *testing.T) {
	t.Parallel()
	d := DecideGroup(group(
		GroupMember{Number: 7, Head: headA, Position: 1, Current: headC, Decisions: []MemberDecision{passing(issue, 11)}},
	))
	if d.Outcome != GroupDecided || d.Pass {
		t.Fatalf("decision = %+v, want a failure", d)
	}
	if len(d.Missing) != 1 || d.Missing[0].Detail != "#7 moved to "+short(headC)+" after the merge queue listed it at "+short(headA) {
		t.Fatalf("missing = %+v", d.Missing)
	}
}

func TestEveryIssueThatDecidesAMemberMustPassIt(t *testing.T) {
	t.Parallel()
	d := DecideGroup(group(
		GroupMember{Number: 7, Head: headA, Position: 1, Current: headA, Decisions: []MemberDecision{passing(issue, 11), failing("ACME-3", 13, "no acceptance names #7")}},
	))
	if d.Outcome != GroupDecided || d.Pass || len(d.Missing) != 1 || !strings.Contains(d.Missing[0].Detail, "for ACME-3 (decision 13)") {
		t.Fatalf("decision = %+v, want ACME-3's failure", d)
	}
}

func TestAGroupWithAnUndecidedMemberIsOwedUnlessAnotherFails(t *testing.T) {
	t.Parallel()
	undecided := GroupMember{Number: 8, Head: headB, Position: 2, Current: headB}
	owed := DecideGroup(group(
		GroupMember{Number: 7, Head: headA, Position: 1, Current: headA, Decisions: []MemberDecision{passing(issue, 11)}},
		undecided,
	))
	if owed.Outcome != GroupOwed || owed.Pass || owed.Waiting != "no decision is stored yet for #8 at "+short(headB) {
		t.Fatalf("decision = %+v, want owed on #8", owed)
	}
	failed := DecideGroup(group(
		GroupMember{Number: 7, Head: headA, Position: 1, Current: headA, Decisions: []MemberDecision{failing(issue, 11, "k1 reads no")}},
		undecided,
	))
	if failed.Outcome != GroupDecided || failed.Pass || len(failed.Missing) != 1 {
		t.Fatalf("decision = %+v, want #7's failure written though #8 is undecided", failed)
	}
}

func TestAGroupTheQueueHasNotListedIsOwedAndAnEndedGroupHasNoDecision(t *testing.T) {
	t.Parallel()
	unbound := group()
	unbound.Bound = false
	if d := DecideGroup(unbound); d.Outcome != GroupOwed || d.Pass {
		t.Fatalf("unbound decision = %+v, want owed", d)
	}
	ended := group(GroupMember{Number: 7, Head: headA, Position: 1, Current: headA, Decisions: []MemberDecision{passing(issue, 11)}})
	ended.Live = false
	if d := DecideGroup(ended); d.Outcome != GroupEnded || d.Pass {
		t.Fatalf("ended decision = %+v, want ended", d)
	}
}

// A member that no issue owns does not pass, whatever the others hold: every pull request belongs
// to an issue, and the writer's run at its head fails for that.
func TestAGroupFailsAMemberThatNoIssueOwns(t *testing.T) {
	d := DecideGroup(group(
		GroupMember{Number: 7, Head: head1, Position: 1, Current: head1, Decisions: []MemberDecision{passing("ACME-1", 3)}},
		GroupMember{Number: 8, Head: head2, Position: 2, Current: head2, Decisions: []MemberDecision{{Number: 8}}},
	))
	if d.Outcome != GroupDecided || d.Pass || len(d.Missing) != 1 || d.Missing[0].Detail != "#8 has no issue" {
		t.Fatalf("decision = %+v, want a failure that names #8 as having no issue", d)
	}
	if got := d.Title(); got != "#8 of this merge group does not pass" {
		t.Fatalf("title = %q", got)
	}
}

// The group commit's run is public: a member whose issue is of a private project shows neither
// the issue's key nor the details of its missing items, as the pull request's own run does not.
func TestAGroupNamesNoIssueOrDetailOfAPrivateProject(t *testing.T) {
	t.Parallel()
	secret := "the private plan names k9"
	passed := passing("PRIV-1", 11)
	passed.Private = true
	failed := failing("PRIV-2", 12, secret)
	failed.Private = true
	d := DecideGroup(group(
		GroupMember{Number: 7, Head: headA, Position: 1, Current: headA, Decisions: []MemberDecision{passed}},
		GroupMember{Number: 8, Head: headB, Position: 2, Current: headB, Decisions: []MemberDecision{failed}},
	))
	if d.Outcome != GroupDecided || d.Pass || d.Title() != "#8 of this merge group does not pass" {
		t.Fatalf("decision = %+v, title %q, want a failure that names #8", d, d.Title())
	}
	text := d.Title() + "\n" + d.Summary()
	for _, hidden := range []string{"PRIV-1", "PRIV-2", secret} {
		if strings.Contains(text, hidden) {
			t.Fatalf("the public run shows %q:\n%s", hidden, text)
		}
	}
	for _, want := range []string{"- #7 at `" + headA + "`: passes (an issue of a private project, decision 11)",
		"#8 does not pass at " + short(headB) + " for an issue of a private project (decision 12): 1 missing items"} {
		if !strings.Contains(d.Summary(), want) {
			t.Fatalf("summary lacks %q:\n%s", want, d.Summary())
		}
	}
}

// A summary stays within the publisher's bound, in valid UTF-8, and says that lines are left out,
// however many members fail and however long their details are.
func TestAGroupSummaryStaysWithinTheBound(t *testing.T) {
	t.Parallel()
	var members []GroupMember
	for n := range 30 {
		d := MemberDecision{Issue: issue, Revision: int64(n + 1)}
		for k := range 3 {
			d.Missing = append(d.Missing, Missing{Kind: KindCheck, Detail: fmt.Sprintf("k%d ", k) + strings.Repeat("界", 800)})
		}
		members = append(members, GroupMember{Number: n + 1, Head: headA, Position: n + 1, Current: headA, Decisions: []MemberDecision{d}})
	}
	d := DecideGroup(group(members...))
	summary := d.Summary()
	if len(summary) > mergewindow.MaxSummaryBytes || !utf8.ValidString(summary) {
		t.Fatalf("the summary holds %d bytes (valid UTF-8: %t), want at most %d", len(summary), utf8.ValidString(summary), mergewindow.MaxSummaryBytes)
	}
	if !strings.Contains(summary, "are left out: a summary holds") {
		t.Fatalf("the summary does not say that lines are left out:\n%s", summary[len(summary)-300:])
	}
}

// Where one member fails the group and another has no decision yet, the summary says that the
// undecided member is not decided yet, not that it passes.
func TestTheSummarySaysAnUndecidedMemberIsNotDecidedYet(t *testing.T) {
	t.Parallel()
	d := DecideGroup(group(
		GroupMember{Number: 7, Head: headA, Position: 1, Current: headA, Decisions: []MemberDecision{failing(issue, 11, "k1 reads no")}},
		GroupMember{Number: 8, Head: headB, Position: 2, Current: headB},
	))
	if d.Outcome != GroupDecided || d.Pass {
		t.Fatalf("setup: decision = %+v, want a decided failure", d)
	}
	summary := d.Summary()
	if !strings.Contains(summary, "- #8 at `"+headB+"`: is not decided yet") || strings.Contains(summary, "- #8 at `"+headB+"`: passes") {
		t.Fatalf("summary:\n%s\nwant #8 named as not decided yet", summary)
	}
}
