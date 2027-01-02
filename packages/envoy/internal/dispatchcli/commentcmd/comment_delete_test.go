package commentcmd

import (
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatchcli/cmdtest"
)

func TestCommentDeleteDeletesWithItsWriterAndSaysWhatNoReadGivesAgain(t *testing.T) {
	x := &cmdtest.Exec{Place: hostPlace, Replies: map[string][]cmdtest.Reply{"delete-comment": {stateAnswer(`"issue_key":"DSP-7","author":{"kind":"person","id":"bob@example.com"}`)}}}
	if err := run(t, x, "dispatch comment delete", wholeA); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(x.Names(), []string{"delete-comment"}) || x.Calls[0].In.Path["id"] != wholeA {
		t.Fatalf("steps %+v", x.Calls)
	}
	if got, want := sentJSON(t, x.Calls[0].In.Body), `{"actor":`+actorJSON(t)+`}`; got != want {
		t.Fatalf("body %s; want %s", got, want)
	}
	want := "Deleted comment " + wholeA + " on DSP-7. " + deletedCommentEnd + "\nWritten in the name of person bob@example.com.\nRecipients: nobody."
	if got := printed(t, x); got != want {
		t.Fatalf("text\n%q\nwant\n%q", got, want)
	}
}

func TestCommentDeleteSaysToRunTheSameCommandAgainAfterAContendedDelete(t *testing.T) {
	x := &cmdtest.Exec{Place: hostPlace, Replies: map[string][]cmdtest.Reply{"delete-comment": {refusal(409, "DELETE_CONTENDED", "another change holds the comment")}}}
	p := remote(t, run(t, x, "dispatch comment delete", wholeA))
	if p.Code != "DELETE_CONTENDED" || p.Detail != "another change holds the comment; comment "+wholeA+" stands: run the same dispatch comment delete command again" {
		t.Fatalf("problem %+v", p)
	}
}

func TestCommentDeleteDeletesTheMessageThatAnAddressNames(t *testing.T) {
	x := &cmdtest.Exec{Place: hostPlace, Replies: map[string][]cmdtest.Reply{
		"read-message":   {cmdtest.JSON(map[string]any{"id": wholeA, "issue_key": "DSP-7"})},
		"delete-comment": {stateAnswer(`"issue_key":"DSP-7","author":{"kind":"session","id":"s-host"}`)},
	}}
	if err := run(t, x, "dispatch comment delete", "dispatch://DSP-7/message/"+wholeA); err != nil {
		t.Fatal(err)
	}
	if want := []string{"read-message", "delete-comment"}; !slices.Equal(x.Names(), want) || x.Calls[0].In.Query.Get("session") != "s-host" || x.Calls[1].In.Path["id"] != wholeA {
		t.Fatalf("steps %+v; want %v", x.Calls, want)
	}
	want := "Deleted comment " + wholeA + " on DSP-7. " + deletedCommentEnd + "\nWritten in the name of session s-host.\nRecipients: nobody."
	if got := printed(t, x); got != want {
		t.Fatalf("text %q", got)
	}
}

func TestCommentDeleteNamesTheMessageOfAContendedMessageAddress(t *testing.T) {
	x := &cmdtest.Exec{Place: hostPlace, Replies: map[string][]cmdtest.Reply{
		"read-message":   {cmdtest.JSON(map[string]any{"id": wholeA, "issue_key": "DSP-7"})},
		"delete-comment": {refusal(409, "DELETE_CONTENDED", "another change holds the message")},
	}}
	p := remote(t, run(t, x, "dispatch comment delete", "dispatch://DSP-7/message/"+wholeA))
	if p.Detail != "another change holds the message; message "+wholeA+" stands: run the same dispatch comment delete command again" {
		t.Fatalf("problem %+v", p)
	}
}

func TestCommentDeletePassesOnTheRefusalOfAPostToAnAgent(t *testing.T) {
	x := &cmdtest.Exec{Place: hostPlace, Replies: map[string][]cmdtest.Reply{"delete-comment": {refusal(409, "NOT_AN_ISSUE_MESSAGE", "a post to an agent cannot be deleted")}}}
	exit, p := exitOf(t, run(t, x, "dispatch comment delete", wholeA))
	if exit != 1 || p.Code != "NOT_AN_ISSUE_MESSAGE" || len(x.Printed) != 0 {
		t.Fatalf("exit %d problem %+v", exit, p)
	}
}

func TestCommentDeleteRefusesAnIDThatNamesNoPostBeforeAnyRequest(t *testing.T) {
	for _, value := range []string{"0123", "dispatch://DSP-1/ask/" + wholeA, "dispatch://DSP-1/comment/" + wholeA + "#b-x"} {
		x := &cmdtest.Exec{Place: hostPlace}
		if got := usage(t, run(t, x, "dispatch comment delete", value), x); got != updateProblem {
			t.Errorf("%s: %q; want %q", value, got, updateProblem)
		}
	}
}

func TestCommentDeleteDryRunNeedsTheHostBeforeItPrints(t *testing.T) {
	requireDryRunNeedsTheHost(t, "dispatch comment delete", wholeA)
}
