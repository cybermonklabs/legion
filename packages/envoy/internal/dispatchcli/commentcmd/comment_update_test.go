package commentcmd

import (
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatchcli/cmdtest"
)

const updateProblem = "ID must be a bare comment id - a whole uuid, or a prefix of at least 8 hex characters - or a dispatch://.../comment/<id> or dispatch://KEY/message/<id> reference"

func TestCommentUpdateSendsTheWholeBodyWithItsWriterAndNamesTheWriter(t *testing.T) {
	const body = "Corrected:\n  the window is 72 hours.  \n"
	x := &cmdtest.Exec{Place: hostPlace, Replies: map[string][]cmdtest.Reply{"update-comment": {stateAnswer(`"issue_key":"DSP-1","author":{"kind":"session","id":"s-host"}`)}}}
	if err := run(t, x, "dispatch comment update", wholeA, "--body", body); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(x.Names(), []string{"update-comment"}) || x.Calls[0].In.Path["id"] != wholeA {
		t.Fatalf("steps %+v", x.Calls)
	}
	if got, want := sentJSON(t, x.Calls[0].In.Body), `{"body":`+sentJSON(t, body)+`,"actor":`+actorJSON(t)+`}`; got != want {
		t.Fatalf("body %s; want %s", got, want)
	}
	want := "Edited comment " + wholeA + " on DSP-1.\nWritten in the name of session s-host.\nRecipients: nobody."
	if got := printed(t, x); got != want {
		t.Fatalf("text %q; want %q", got, want)
	}
}

func TestCommentUpdateReadsTheBodyFromAFile(t *testing.T) {
	x := &cmdtest.Exec{Place: hostPlace, Files: map[string][]byte{"-": []byte("from stdin\n")}, Replies: map[string][]cmdtest.Reply{"update-comment": {stateAnswer(`"issue_key":"DSP-1"`)}}}
	if err := run(t, x, "dispatch comment update", wholeA, "--body-file", "-"); err != nil {
		t.Fatal(err)
	}
	if got, want := sentJSON(t, x.Calls[0].In.Body), `{"body":"from stdin\n","actor":`+actorJSON(t)+`}`; got != want {
		t.Fatalf("body %s; want %s", got, want)
	}
	if got := printed(t, x); got != "Edited comment "+wholeA+" on DSP-1.\nDispatch named no writer of the post.\nRecipients: nobody." {
		t.Fatalf("text %q", got)
	}
}

func TestCommentUpdateLooksTheStartOfAMessageAddressUpAndReadsItAsTheHostSession(t *testing.T) {
	x := &cmdtest.Exec{Place: hostPlace, Replies: map[string][]cmdtest.Reply{
		"list-issue-message": {cmdtest.JSON(map[string]any{"items": []map[string]any{{"id": wholeB, "issue_key": "DSP-1", "replies": []map[string]any{{"id": wholeA}}}}, "total": 1})},
		"read-message":       {cmdtest.JSON(map[string]any{"id": wholeA, "issue_key": "DSP-1"})},
		"update-comment":     {stateAnswer(`"issue_key":"DSP-1","author":{"kind":"session","id":"s-host"}`)},
	}}
	if err := run(t, x, "dispatch comment update", "dispatch://DSP-1/message/01234567", "--body", "b"); err != nil {
		t.Fatal(err)
	}
	if want := []string{"list-issue-message", "read-message", "update-comment"}; !slices.Equal(x.Names(), want) {
		t.Fatalf("steps %v; want %v", x.Names(), want)
	}
	if x.Calls[0].In.Path["key"] != "DSP-1" || x.Calls[1].In.Query.Get("session") != "s-host" || x.Calls[2].In.Path["id"] != wholeA {
		t.Fatalf("inputs %+v", x.Calls)
	}
	want := "Edited comment " + wholeA + " on DSP-1.\nWritten in the name of session s-host.\nRecipients: nobody."
	if got := printed(t, x); got != want {
		t.Fatalf("text %q", got)
	}
}

func TestCommentUpdateRefusesAMessageAddressOfAnotherIssue(t *testing.T) {
	x := &cmdtest.Exec{Place: hostPlace, Replies: map[string][]cmdtest.Reply{"read-message": {cmdtest.JSON(map[string]any{"id": wholeA, "issue_key": "DSP-2"})}}}
	exit, p := exitOf(t, run(t, x, "dispatch comment update", "dispatch://DSP-1/message/"+wholeA, "--body", "b"))
	if exit != 1 || p.Code != "POST_OFF_REFERENCE" || slices.Contains(x.Names(), "update-comment") {
		t.Fatalf("exit %d problem %+v steps %v", exit, p, x.Names())
	}
}

func TestCommentUpdateNamesAMessageThatThisDispatchDoesNotHold(t *testing.T) {
	x := &cmdtest.Exec{Place: hostPlace, Replies: map[string][]cmdtest.Reply{
		"read-message": {refusal(404, "MESSAGE_NOT_FOUND", "message not found")},
		"read-issue":   {cmdtest.JSON(map[string]any{"key": "DSP-1"})},
	}}
	p := remote(t, run(t, x, "dispatch comment update", "dispatch://DSP-1/message/"+wholeA, "--body", "b"))
	if p.Code != "MESSAGE_NOT_FOUND" || p.Detail != "message not found; DSP-1 holds no message "+wholeA {
		t.Fatalf("problem %+v", p)
	}
}

func TestCommentUpdateRefusesBadInputBeforeAnyRequest(t *testing.T) {
	for _, tc := range []struct {
		argv []string
		want string
	}{
		{[]string{wholeA}, "--body or --body-file is required"},
		{[]string{"0123", "--body", "b"}, updateProblem},
		{[]string{"dispatch://DSP-1/message/" + wholeA + "#b-x", "--body", "b"}, updateProblem},
		{[]string{"dispatch://DSP/artifact/plan-md/message/01234567", "--body", "b"}, updateProblem},
		{[]string{"dispatch://DSP-1/message/0123456789", "--body", "b"}, "message id 0123456789 must have the hyphens of a uuid in their places: write 01234567-89"},
		{[]string{"dispatch://DSP-1/artifact/spec/comment/01234567", "--body", "b"}, "dispatch://DSP-1/artifact/spec/comment/01234567 names a comment through its document, which Dispatch does not address; name it dispatch://DSP-1/comment/01234567"},
	} {
		x := &cmdtest.Exec{Place: hostPlace}
		if got := usage(t, run(t, x, "dispatch comment update", tc.argv...), x); got != tc.want {
			t.Errorf("%v: %q; want %q", tc.argv, got, tc.want)
		}
	}
}

func TestCommentUpdateDryRunPrintsItsInputAndNeedsTheHost(t *testing.T) {
	x := &cmdtest.Exec{Place: hostPlace, Dry: true}
	if err := run(t, x, "dispatch comment update", wholeA, "--body", "b"); err != nil {
		t.Fatal(err)
	}
	if got := printed(t, x); got != "{\n  \"comment\": \""+wholeA+"\",\n  \"body\": \"b\"\n}" || len(x.Calls) != 0 {
		t.Fatalf("dry run %q, %d steps", got, len(x.Calls))
	}
	requireDryRunNeedsTheHost(t, "dispatch comment update", wholeA, "--body", "b")
}
