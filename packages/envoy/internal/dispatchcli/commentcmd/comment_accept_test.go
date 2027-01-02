package commentcmd

import (
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatchcli/cmdtest"
)

func TestCommentAcceptAcceptsASuggestionWithItsWriterAndSaysWhereItsTextWent(t *testing.T) {
	const accepted = "Accepted suggestion " + wholeA + " on DSP/plan-md: its replacement is in the document, as a new version, and its thread is resolved."
	for _, tc := range []struct {
		lost string
		want string
	}{
		{``, accepted},
		{`,"lost":false`, accepted},
		{`,"lost":true`, accepted + " A change made at the same time has already taken the accepted text out of the live document: read it again."},
		{`,"lost":null`, accepted + " Dispatch could not confirm that the live document still holds the accepted text, because the document is being reloaded or holds a tree too deep to read, or because Dispatch ran out of time to check: read it again."},
	} {
		x := &cmdtest.Exec{Place: hostPlace, Replies: map[string][]cmdtest.Reply{
			"set-state":             {stateAnswer(`"issue_key":null,"artifact_id":"` + stateDoc + `"` + tc.lost)},
			"read-comment-artifact": {documentAddress()},
		}}
		if err := run(t, x, "dispatch comment accept", wholeA); err != nil {
			t.Fatal(err)
		}
		if want := []string{"set-state", "read-comment-artifact"}; !slices.Equal(x.Names(), want) || x.Calls[0].In.Path["id"] != wholeA {
			t.Fatalf("lost %q: steps %+v; want %v", tc.lost, x.Calls, want)
		}
		if got, want := sentJSON(t, x.Calls[0].In.Body), `{"state":"accepted","actor":`+actorJSON(t)+`}`; got != want {
			t.Fatalf("body %s; want %s", got, want)
		}
		if got := printed(t, x); got != tc.want+"\nRecipients: nobody." {
			t.Errorf("lost %q: text\n%q\nwant\n%q", tc.lost, got, tc.want)
		}
	}
}

func TestCommentAcceptNamesTheDocumentThatItsAddressResolvedWithoutReadingItAgain(t *testing.T) {
	x := &cmdtest.Exec{Place: hostPlace, Replies: map[string][]cmdtest.Reply{
		"list-project-artifact-by-slug": {documentAddress()},
		"read-comment":                  {cmdtest.JSON(map[string]any{"id": wholeA, "issue_key": nil, "anchor": map[string]any{"artifact_id": stateDoc}})},
		"set-state":                     {stateAnswer(`"issue_key":null,"artifact_id":"` + stateDoc + `"`)},
	}}
	if err := run(t, x, "dispatch comment accept", "dispatch://DSP/artifact/plan-md/comment/"+wholeA); err != nil {
		t.Fatal(err)
	}
	if want := []string{"list-project-artifact-by-slug", "read-comment", "set-state"}; !slices.Equal(x.Names(), want) {
		t.Fatalf("steps %v; want %v", x.Names(), want)
	}
	want := "Accepted suggestion " + wholeA + " on DSP/plan-md: its replacement is in the document, as a new version, and its thread is resolved.\nRecipients: nobody."
	if got := printed(t, x); got != want {
		t.Fatalf("text %q", got)
	}
}

func TestCommentAcceptRefusesAnAddressOfAnotherDocument(t *testing.T) {
	x := &cmdtest.Exec{Place: hostPlace, Replies: map[string][]cmdtest.Reply{
		"list-project-artifact-by-slug": {documentAddress()},
		"read-comment":                  {cmdtest.JSON(map[string]any{"id": wholeA, "issue_key": nil, "artifact_id": wholeB})},
	}}
	exit, p := exitOf(t, run(t, x, "dispatch comment accept", "dispatch://DSP/artifact/plan-md/comment/"+wholeA))
	if exit != 1 || p.Code != "POST_OFF_REFERENCE" || slices.Contains(x.Names(), "set-state") {
		t.Fatalf("exit %d problem %+v steps %v", exit, p, x.Names())
	}
}

func TestCommentAcceptPassesDispatchsRefusalOn(t *testing.T) {
	x := &cmdtest.Exec{Place: hostPlace, Replies: map[string][]cmdtest.Reply{"set-state": {refusal(409, "NOT_A_SUGGESTION", "comment is not a suggestion")}}}
	p := remote(t, run(t, x, "dispatch comment accept", wholeA))
	if p.Code != "NOT_A_SUGGESTION" || p.Detail != "comment is not a suggestion" || len(x.Printed) != 0 {
		t.Fatalf("problem %+v", p)
	}
}

func TestCommentAcceptDryRunNeedsTheHostBeforeItPrints(t *testing.T) {
	requireDryRunNeedsTheHost(t, "dispatch comment accept", wholeA)
}
