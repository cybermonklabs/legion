package commentcmd

import (
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatchcli/cmdtest"
)

func TestCommentResolveSetsTheStateOfAWholeIDWithItsWriter(t *testing.T) {
	x := &cmdtest.Exec{Place: hostPlace, Replies: map[string][]cmdtest.Reply{"set-state": {stateAnswer(`"issue_key":"DSP-1"`)}}}
	if err := run(t, x, "dispatch comment resolve", wholeA); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(x.Names(), []string{"set-state"}) || x.Calls[0].In.Path["id"] != wholeA {
		t.Fatalf("steps %+v", x.Calls)
	}
	if got, want := sentJSON(t, x.Calls[0].In.Body), `{"state":"resolved","actor":`+actorJSON(t)+`}`; got != want {
		t.Fatalf("body %s; want %s", got, want)
	}
	if got := printed(t, x); got != "Resolved comment "+wholeA+" on DSP-1.\nRecipients: nobody." {
		t.Fatalf("text %q", got)
	}
}

func TestCommentResolveLooksTheStartOfAnAddressUpAndChecksItsIssue(t *testing.T) {
	x := &cmdtest.Exec{Place: hostPlace, Replies: map[string][]cmdtest.Reply{
		"list-issue-comment": {cmdtest.JSON(map[string]any{"items": []map[string]any{{"id": wholeB}, {"id": wholeA}}, "total": 2})},
		"read-comment":       {cmdtest.JSON(map[string]any{"id": wholeA, "issue_key": "DSP-1"})},
		"set-state":          {stateAnswer(`"issue_key":"DSP-1"`)},
	}}
	if err := run(t, x, "dispatch comment resolve", "dispatch://DSP-1/comment/01234567"); err != nil {
		t.Fatal(err)
	}
	if want := []string{"list-issue-comment", "read-comment", "set-state"}; !slices.Equal(x.Names(), want) {
		t.Fatalf("steps %v; want %v", x.Names(), want)
	}
	if x.Calls[0].In.Path["key"] != "DSP-1" || x.Calls[1].In.Path["id"] != wholeA || x.Calls[2].In.Path["id"] != wholeA {
		t.Fatalf("inputs %+v", x.Calls)
	}
}

func TestCommentResolveRefusesAnAddressWhoseCommentStandsOnAnotherIssue(t *testing.T) {
	x := &cmdtest.Exec{Place: hostPlace, Replies: map[string][]cmdtest.Reply{"read-comment": {cmdtest.JSON(map[string]any{"id": wholeA, "issue_key": "DSP-2"})}}}
	exit, p := exitOf(t, run(t, x, "dispatch comment resolve", "dispatch://DSP-1/comment/"+wholeA))
	want := "dispatch://DSP-1/comment/" + wholeA + " names comment " + wholeA + " on DSP-1, but it is on DSP-2; name it dispatch://DSP-2/comment/" + wholeA
	if exit != 1 || p.Code != "POST_OFF_REFERENCE" || p.Detail != want || slices.Contains(x.Names(), "set-state") {
		t.Fatalf("exit %d problem %+v steps %v", exit, p, x.Names())
	}
}

func TestCommentResolveNamesTheDocumentOfADocumentCommentByItsAddress(t *testing.T) {
	x := &cmdtest.Exec{Place: hostPlace, Replies: map[string][]cmdtest.Reply{
		"set-state":             {stateAnswer(`"issue_key":null,"artifact_id":"` + stateDoc + `"`)},
		"read-comment-artifact": {cmdtest.JSON(map[string]any{"id": stateDoc, "project": "DSP", "slug": "plan-md", "issue_key": nil, "session_id": nil, "kind": "document"})},
	}}
	if err := run(t, x, "dispatch comment resolve", wholeA); err != nil {
		t.Fatal(err)
	}
	if want := []string{"set-state", "read-comment-artifact"}; !slices.Equal(x.Names(), want) || x.Calls[1].In.Path["id"] != stateDoc {
		t.Fatalf("steps %+v; want %v", x.Calls, want)
	}
	if got := printed(t, x); got != "Resolved comment "+wholeA+" on DSP/plan-md.\nRecipients: nobody." {
		t.Fatalf("text %q", got)
	}
}

func TestCommentResolveRefusesAnIDThatNamesNoCommentBeforeAnyRequest(t *testing.T) {
	for _, tc := range []struct {
		value string
		want  string
	}{
		{"0123", idProblem},
		{"not-an-id", idProblem},
		{"dispatch://DSP-1/comment/" + wholeA + "#b-x", idProblem},
		{"dispatch://DSP-1/message/" + wholeA, idProblem},
		{"dispatch://DSP-1/comment/0123", "comment id 0123 must be a full uuid or a prefix of at least 8 hex characters"},
		{"dispatch://DSP-1/comment/0123456789", "comment id 0123456789 must have the hyphens of a uuid in their places: write 01234567-89"},
		{"dispatch://DSP-1/artifact/spec/comment/01234567", "dispatch://DSP-1/artifact/spec/comment/01234567 names a comment through its document, which Dispatch does not address; name it dispatch://DSP-1/comment/01234567"},
		{"dispatch://DSP/artifact/plan-md@v2/comment/01234567", "dispatch://DSP/artifact/plan-md@v2/comment/01234567 names a comment at a document version, which a comment does not have; name it dispatch://DSP/artifact/plan-md/comment/01234567"},
	} {
		x := &cmdtest.Exec{Place: hostPlace}
		if got := usage(t, run(t, x, "dispatch comment resolve", tc.value), x); got != tc.want {
			t.Errorf("%s: %q; want %q", tc.value, got, tc.want)
		}
	}
}

func TestCommentResolveNamesACommentThatThisDispatchDoesNotHold(t *testing.T) {
	x := &cmdtest.Exec{Place: hostPlace, Replies: map[string][]cmdtest.Reply{"set-state": {refusal(404, "COMMENT_NOT_FOUND", "comment not found")}}}
	p := remote(t, run(t, x, "dispatch comment resolve", wholeA))
	if p.Code != "COMMENT_NOT_FOUND" || p.Detail != "comment not found; this Dispatch holds no comment "+wholeA || len(x.Printed) != 0 {
		t.Fatalf("problem %+v printed %d", p, len(x.Printed))
	}
}

func TestCommentResolveDryRunPrintsItsInputAndSendsNothing(t *testing.T) {
	x := &cmdtest.Exec{Place: hostPlace, Dry: true}
	if err := run(t, x, "dispatch comment resolve", wholeA); err != nil {
		t.Fatal(err)
	}
	if got := printed(t, x); got != "{\n  \"comment\": \""+wholeA+"\"\n}" || len(x.Calls) != 0 {
		t.Fatalf("dry run %q, %d steps", got, len(x.Calls))
	}
	requireDryRunNeedsTheHost(t, "dispatch comment resolve", wholeA)
}
