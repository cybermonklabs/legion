package commentcmd

import (
	"slices"
	"testing"

	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/internal/dispatchcli/cmdtest"
)

func TestCommentReopenOpensTheThreadOfAWholeIDWithItsWriter(t *testing.T) {
	x := &cmdtest.Exec{Place: hostPlace, Replies: map[string][]cmdtest.Reply{"set-state": {stateAnswer(`"issue_key":"DSP-3"`)}}}
	if err := run(t, x, "dispatch comment reopen", wholeA); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(x.Names(), []string{"set-state"}) || x.Calls[0].In.Path["id"] != wholeA {
		t.Fatalf("steps %+v", x.Calls)
	}
	if got, want := sentJSON(t, x.Calls[0].In.Body), `{"state":"open","actor":`+actorJSON(t)+`}`; got != want {
		t.Fatalf("body %s; want %s", got, want)
	}
	if got := printed(t, x); got != "Reopened comment "+wholeA+" on DSP-3.\nRecipients: nobody." {
		t.Fatalf("text %q", got)
	}
}

func TestCommentReopenSendsABareStartAsItIs(t *testing.T) {
	x := &cmdtest.Exec{Place: hostPlace, Replies: map[string][]cmdtest.Reply{"set-state": {stateAnswer(`"issue_key":"DSP-3"`)}}}
	if err := run(t, x, "dispatch comment reopen", "01234567"); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(x.Names(), []string{"set-state"}) || x.Calls[0].In.Path["id"] != "01234567" {
		t.Fatalf("steps %+v", x.Calls)
	}
	if got := printed(t, x); got != "Reopened comment "+wholeA+" on DSP-3.\nRecipients: nobody." {
		t.Fatalf("text %q", got)
	}
}

func TestCommentReopenRefusesAnAnswerThatNamesNoOwnerAfterTheWrite(t *testing.T) {
	x := &cmdtest.Exec{Place: hostPlace, Replies: map[string][]cmdtest.Reply{"set-state": {stateAnswer(`"issue_key":null`)}}}
	exit, p := exitOf(t, run(t, x, "dispatch comment reopen", wholeA))
	if exit != 1 || p.Code != "COMMENT_WITHOUT_OWNER" || p.Applied != clikit.AppliedYes || p.Detail != "comment "+wholeA+" names no issue and no document" || len(x.Printed) != 0 {
		t.Fatalf("exit %d problem %+v printed %d", exit, p, len(x.Printed))
	}
}

func TestCommentReopenLooksTheStartOfADocumentAddressUpOnItsDocument(t *testing.T) {
	x := &cmdtest.Exec{Place: hostPlace, Replies: map[string][]cmdtest.Reply{
		"list-project-artifact-by-slug": {documentAddress()},
		"list-document-comment":         {cmdtest.JSON(map[string]any{"items": []map[string]any{{"id": wholeA}}, "total": 1})},
		"read-comment":                  {cmdtest.JSON(map[string]any{"id": wholeA, "issue_key": nil, "artifact_id": stateDoc})},
		"set-state":                     {stateAnswer(`"issue_key":null,"artifact_id":"` + stateDoc + `"`)},
	}}
	if err := run(t, x, "dispatch comment reopen", "dispatch://DSP/artifact/plan-md/comment/01234567"); err != nil {
		t.Fatal(err)
	}
	if want := []string{"list-project-artifact-by-slug", "list-document-comment", "read-comment", "set-state"}; !slices.Equal(x.Names(), want) {
		t.Fatalf("steps %v; want %v", x.Names(), want)
	}
	if x.Calls[1].In.Path["id"] != stateDoc || x.Calls[3].In.Path["id"] != wholeA {
		t.Fatalf("inputs %+v", x.Calls)
	}
	if got := printed(t, x); got != "Reopened comment "+wholeA+" on DSP/plan-md.\nRecipients: nobody." {
		t.Fatalf("text %q", got)
	}
}

func TestCommentReopenDryRunNeedsTheHostBeforeItPrints(t *testing.T) {
	requireDryRunNeedsTheHost(t, "dispatch comment reopen", wholeA)
}
