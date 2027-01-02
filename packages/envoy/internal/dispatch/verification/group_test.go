package verification

import (
	"strings"
	"testing"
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
		GroupMember{Number: 8, Head: head2, Position: 2, Current: head2, NoIssue: true},
	))
	if d.Outcome != GroupDecided || d.Pass || len(d.Missing) != 1 || d.Missing[0].Detail != "#8 has no issue" {
		t.Fatalf("decision = %+v, want a failure that names #8 as having no issue", d)
	}
	if got := d.Title(); got != "#8 of this merge group does not pass" {
		t.Fatalf("title = %q", got)
	}
}
