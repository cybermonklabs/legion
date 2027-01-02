package commentcmd

import (
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatchcli/cmdtest"
)

func TestCommentRejectTakesASuggestionOutWithItsWriter(t *testing.T) {
	x := &cmdtest.Exec{Place: hostPlace, Replies: map[string][]cmdtest.Reply{
		"set-state":             {stateAnswer(`"issue_key":null,"artifact_id":"` + stateDoc + `"`)},
		"read-comment-artifact": {documentAddress()},
	}}
	if err := run(t, x, "dispatch comment reject", wholeA); err != nil {
		t.Fatal(err)
	}
	if want := []string{"set-state", "read-comment-artifact"}; !slices.Equal(x.Names(), want) || x.Calls[0].In.Path["id"] != wholeA {
		t.Fatalf("steps %+v; want %v", x.Calls, want)
	}
	if got, want := sentJSON(t, x.Calls[0].In.Body), `{"state":"rejected","actor":`+actorJSON(t)+`}`; got != want {
		t.Fatalf("body %s; want %s", got, want)
	}
	want := "Rejected suggestion " + wholeA + " on DSP/plan-md: it is out of the document, and its thread is resolved.\nRecipients: nobody."
	if got := printed(t, x); got != want {
		t.Fatalf("text %q", got)
	}
}

func TestCommentRejectNamesTheIssueOfAnAddressThatHoldsNoSuchComment(t *testing.T) {
	x := &cmdtest.Exec{Place: hostPlace, Replies: map[string][]cmdtest.Reply{
		"read-comment": {refusal(404, "COMMENT_NOT_FOUND", "comment not found")},
		"read-issue":   {cmdtest.JSON(map[string]any{"key": "DSP-1"})},
	}}
	p := remote(t, run(t, x, "dispatch comment reject", "dispatch://DSP-1/comment/"+wholeA))
	if p.Code != "COMMENT_NOT_FOUND" || p.Detail != "comment not found; DSP-1 holds no comment "+wholeA {
		t.Fatalf("problem %+v", p)
	}
	if want := []string{"read-comment", "read-issue"}; !slices.Equal(x.Names(), want) {
		t.Fatalf("steps %v; want %v", x.Names(), want)
	}
}

func TestCommentRejectRefusesAStartThatMatchesNoCommentOfItsIssue(t *testing.T) {
	x := &cmdtest.Exec{Place: hostPlace, Replies: map[string][]cmdtest.Reply{"list-issue-comment": {cmdtest.JSON(map[string]any{"items": []map[string]any{{"id": wholeB}}, "total": 1})}}}
	exit, p := exitOf(t, run(t, x, "dispatch comment reject", "dispatch://DSP-1/comment/01234567"))
	if exit != 1 || p.Code != "POST_ID_START_UNRESOLVED" || p.Detail != "comment id 01234567 matches none of the comments on DSP-1; use the full id" {
		t.Fatalf("exit %d problem %+v", exit, p)
	}
}

func TestCommentRejectDryRunNeedsTheHostBeforeItPrints(t *testing.T) {
	requireDryRunNeedsTheHost(t, "dispatch comment reject", wholeA)
}
