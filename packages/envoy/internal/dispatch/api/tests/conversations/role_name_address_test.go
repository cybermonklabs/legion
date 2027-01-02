//go:build testhooks

package conversations_test

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/legionkit"
)

func targetsOf(comment apitest.MentionedCommentRead) []string {
	targets := make([]string, len(comment.Mentions))
	for index, mention := range comment.Mentions {
		targets[index] = mention.Target
	}
	return targets
}

// TestAMentionOfARoleByItsNameReachesItsHolderInAFreePlace checks an address that its writer made from the
// role's name, where the role's agent claims the name of a free place of the issue's pod.
func TestAMentionOfARoleByItsNameReachesItsHolderInAFreePlace(t *testing.T) {
	t.Parallel()
	const holder = "ses_placed_retro"
	rig := testserver.NewRoleRouteReplies(t)
	byName, place := testserver.ClaimTokenOf(rig.Issue, "retro"), testserver.ClaimTokenOf(rig.Issue, "place-1")
	rig.Listener.Claim(place, holder, true)
	testserver.PublishRoleHolderSessionSet(t, rig.Handler, rig.Issue, []legionkit.IssueRoleHolderSetEntryForTest{
		{Role: "retro", Session: holder, Claim: place, WorksStep: true},
	})

	rig.Message(t, byName, holder, "How did the run go?")
	mention := rig.Mention(t, byName, holder, "Please read the last run.")
	if got := targetsOf(mention); len(got) != 1 || got[0] != "role:"+place {
		t.Errorf("the mentions of the comment = %q, want the address of the role's agent, role:%s", got, place)
	}
	rig.MentionOf(t, "role:"+place, holder, apitest.MentionLink("role:"+byName)+" Both addresses name one agent.")
	reply := rig.ReplyComment(t, mention, holder, map[string]any{"body": "I read it."})
	if reply.Code != http.StatusCreated {
		t.Errorf("the reply of the role's agent: status=%d body=%s, want 201", reply.Code, reply.Body.String())
	}
}

func TestAnEditThatKeepsARolesNameSendsTheCommentNoSecondTime(t *testing.T) {
	t.Parallel()
	const holder, next, tester = "ses_placed_retro", "ses_next_retro", "ses_placed_tester"
	rig := testserver.NewRoleRouteReplies(t)
	retro, first, second := testserver.ClaimTokenOf(rig.Issue, "retro"), testserver.ClaimTokenOf(rig.Issue, "place-1"), testserver.ClaimTokenOf(rig.Issue, "place-2")
	checker, third := testserver.ClaimTokenOf(rig.Issue, "checker"), testserver.ClaimTokenOf(rig.Issue, "place-3")
	rig.Listener.Claim(first, holder, true)
	rig.Listener.Claim(second, next, true)
	rig.Listener.Claim(third, tester, true)
	hold := func(retroSession, retroPlace string) {
		testserver.PublishRoleHolderSessionSet(t, rig.Handler, rig.Issue, []legionkit.IssueRoleHolderSetEntryForTest{
			{Role: "retro", Session: retroSession, Claim: retroPlace, WorksStep: true}, {Role: "checker", Session: tester, Claim: third},
		})
	}
	hold(holder, first)
	named := apitest.MentionLink("role:" + retro)
	comment := apitest.DecodeMentionedComment(t, apitest.PostMentionedComment(t, rig.Handler, rig.Issue, map[string]any{"body": named + " Read the run."}))
	sentTo := func(what string, want ...string) {
		t.Helper()
		attempts := testserver.SettledCommentDeliveries(t, rig.Database, comment.ID)
		got := map[string]int{}
		for _, attempt := range attempts {
			if attempt.SessionID != nil && attempt.State == "sent" {
				got[*attempt.SessionID]++
			}
		}
		for _, session := range want {
			if got[session] != 1 {
				t.Errorf("%s: %s got the comment %d times, want once", what, session, got[session])
			}
		}
		if len(attempts) != len(want) {
			t.Errorf("%s: the attempts are %+v, want one for each of %q", what, attempts, want)
		}
	}
	sentTo("the comment", holder)
	apitest.EditMentionedComment(t, rig.Handler, comment.ID, named+" Read the last run.")
	sentTo("an edit that keeps the role's name", holder)
	hold(next, second)
	apitest.EditMentionedComment(t, rig.Handler, comment.ID, named+" Read the last run again.")
	sentTo("an edit that keeps the role's name after the role went to another agent", holder)
	apitest.EditMentionedComment(t, rig.Handler, comment.ID, named+" "+apitest.MentionLink("role:"+checker)+" Read the last run again.")
	sentTo("an edit that names one more role", holder, tester)
}

func TestAnAgentOfAnIssueReachesItsOtherRolesByTheNameAlone(t *testing.T) {
	t.Parallel()
	const architect, merger, retro, stranger = "ses_own_architect", "ses_placed_merger", "ses_placed_retro", "ses_of_no_role"
	rig := testserver.NewRoleRouteReplies(t)
	byName, first, second := testserver.ClaimTokenOf(rig.Issue, "architect"), testserver.ClaimTokenOf(rig.Issue, "place-1"), testserver.ClaimTokenOf(rig.Issue, "place-2")
	rig.Listener.Claim(byName, architect, true)
	rig.Listener.Claim(first, merger, true)
	rig.Listener.Claim(second, retro, true)
	testserver.PublishRoleHolderSessionSet(t, rig.Handler, rig.Issue, []legionkit.IssueRoleHolderSetEntryForTest{
		{Role: "architect", Session: architect, Claim: byName}, {Role: "merger", Session: merger, Claim: first, WorksStep: true}, {Role: "retro", Session: retro, Claim: second},
	})
	path := "/api/v1/issues/" + rig.Issue + "/comments"
	to := func(role string) map[string]any {
		return map[string]any{"body": "Do I merge?", "delivery": "steer", "mentions": []map[string]any{{"target": "role:" + role}}}
	}

	for role, want := range map[string]struct{ address, session string }{"architect": {byName, architect}, "retro": {second, retro}} {
		post := to(role)
		post["actor"] = apitest.SessionActorOf(merger)
		comment := apitest.DecodeMentionedComment(t, apitest.BearerRequest(t, rig.Handler, http.MethodPost, path, post))
		if got := targetsOf(comment); len(got) != 1 || got[0] != "role:"+want.address {
			t.Errorf("the mentions of the merger's comment to role:%s = %q, want role:%s", role, got, want.address)
		}
		attempts := testserver.SettledCommentDeliveries(t, rig.Database, comment.ID)
		if len(attempts) != 1 || attempts[0].SessionID == nil || *attempts[0].SessionID != want.session || attempts[0].State != "sent" {
			t.Errorf("the merger's comment to role:%s = %+v, want one attempt sent to %s", role, attempts, want.session)
		}
	}

	byStranger := to("architect")
	byStranger["actor"] = apitest.SessionActorOf(stranger)
	for writer, response := range map[string]*httptest.ResponseRecorder{
		"a person":            apitest.PostMentionedComment(t, rig.Handler, rig.Issue, to("architect")),
		"an agent of no role": apitest.BearerRequest(t, rig.Handler, http.MethodPost, path, byStranger),
	} {
		if got := targetsOf(apitest.DecodeMentionedComment(t, response)); len(got) != 1 || got[0] != "role:architect" {
			t.Errorf("the mentions of a comment of %s to role:architect = %q, want that address: another session can claim the name", writer, got)
		}
	}
}

func TestARolesOwnClaimAndARoleWithNoHolderKeepTheAddressOfTheName(t *testing.T) {
	t.Parallel()
	const own, placed = "ses_own_retro", "ses_placed_retro"
	rig := testserver.NewRoleRouteReplies(t)
	byName, place := testserver.ClaimTokenOf(rig.Issue, "retro"), testserver.ClaimTokenOf(rig.Issue, "place-1")
	rig.Listener.Claim(byName, own, true)
	rig.Listener.Claim(place, placed, true)
	testserver.PublishRoleHolderSessionSet(t, rig.Handler, rig.Issue, []legionkit.IssueRoleHolderSetEntryForTest{
		{Role: "retro", Session: own, Claim: byName}, {Role: "retro", Session: placed, Claim: place, WorksStep: true},
	})
	rig.Mention(t, byName, own, "To the agent that claims the role's own name.")

	for _, target := range []string{"role:" + testserver.ClaimTokenOf(rig.Issue, "checker"), "role:reviewer"} {
		comment := apitest.DecodeMentionedComment(t, apitest.PostMentionedComment(t, rig.Handler, rig.Issue, map[string]any{
			"body": "Anyone?", "mentions": []map[string]any{{"target": target}},
		}))
		if got := targetsOf(comment); len(got) != 1 || got[0] != target {
			t.Errorf("the mentions of a comment to %s = %q, want that address", target, got)
		}
	}
}
