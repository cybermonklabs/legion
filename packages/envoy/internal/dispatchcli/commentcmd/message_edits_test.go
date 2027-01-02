package commentcmd

import (
	"reflect"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/dispatchwire/issues"
	"github.com/sjawhar/envoy/dispatchwire/posts"
	"github.com/sjawhar/envoy/internal/dispatchcli"
	"github.com/sjawhar/envoy/internal/dispatchcli/cmdtest"
)

var hostPlace = dispatchcli.Origin{Host: "omp", Cwd: "/work", SessionID: "s-host"}

func hostActor() *issues.Actor {
	return &issues.Actor{Kind: "session", ID: "s-host", Origin: &issues.ActorOrigin{Host: "omp", Cwd: "/work"}}
}

func TestEditMessageSendsTheWholeBodyWithItsWriterToAWholeID(t *testing.T) {
	x := &cmdtest.Exec{Place: hostPlace, Replies: map[string][]cmdtest.Reply{"update-message": {{Status: 200, Body: []byte(`{"id":"` + wholeA + `","issue_key":"DSP-1","body":"new",` + nobody + `}`)}}}}
	if err := run(t, x, "dispatch edit-message", "--message", wholeA, "--body", "new"); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(x.Names(), []string{"update-message"}) || x.Calls[0].In.Path["id"] != wholeA || x.SessionReads != 0 {
		t.Fatalf("steps %v, session reads %d", x.Calls, x.SessionReads)
	}
	if want := (posts.PostEdit{Body: "new", Actor: hostActor()}); !reflect.DeepEqual(x.Calls[0].In.Body, want) {
		t.Fatalf("body %+v; want %+v", x.Calls[0].In.Body, want)
	}
	if got := printed(t, x); got != "Edited message "+wholeA+" on DSP-1.\nRecipients: nobody." {
		t.Fatalf("text %q", got)
	}
}

func TestEditMessageLooksTheStartOfAnAddressUpAndReadsTheThreadAsTheHostSession(t *testing.T) {
	x := &cmdtest.Exec{Place: hostPlace, Replies: map[string][]cmdtest.Reply{
		"list-issue-message": {cmdtest.JSON(map[string]any{"items": []map[string]any{{"id": wholeB, "issue_key": "DSP-1", "replies": []map[string]any{{"id": wholeA}}}}, "total": 1})},
		"read-message":       {cmdtest.JSON(map[string]any{"id": wholeB, "issue_key": "DSP-1", "replies": []map[string]any{{"id": wholeA}}})},
		"update-message":     {cmdtest.JSON(map[string]any{"id": wholeA, "issue_key": "DSP-1"})},
	}}
	if err := run(t, x, "dispatch edit-message", "--message", "dispatch://DSP-1/message/01234567", "--body", "b"); err != nil {
		t.Fatal(err)
	}
	if want := []string{"list-issue-message", "read-message", "update-message"}; !slices.Equal(x.Names(), want) {
		t.Fatalf("steps %v; want %v", x.Names(), want)
	}
	if x.Calls[1].In.Query.Get("session") != "s-host" || x.SessionReads != 0 || x.Calls[2].In.Path["id"] != wholeA {
		t.Fatalf("inputs %+v", x.Calls)
	}
	if got := printed(t, x); got != "Edited message "+wholeA+" on DSP-1." {
		t.Fatalf("text %q", got)
	}
}

func TestEditMessageNamesAMessageThatThisDispatchDoesNotHold(t *testing.T) {
	x := &cmdtest.Exec{Replies: map[string][]cmdtest.Reply{"update-message": {refusal(404, "MESSAGE_NOT_FOUND", "message not found")}}}
	err := run(t, x, "dispatch edit-message", "--message", wholeA, "--body", "b")
	if p := remote(t, err); p.Code != "MESSAGE_NOT_FOUND" || p.Detail != "message not found; this Dispatch holds no message "+wholeA {
		t.Fatalf("problem %+v", p)
	}
}

func TestEditMessageRefusesAnAnswerThatNamesNoIssue(t *testing.T) {
	x := &cmdtest.Exec{Replies: map[string][]cmdtest.Reply{"update-message": {cmdtest.JSON(map[string]any{"id": wholeA, "issue_key": nil})}}}
	exit, p := exitOf(t, run(t, x, "dispatch edit-message", "--message", wholeA, "--body", "b"))
	if exit != 1 || p.Detail != "the corrected message names no issue" || len(x.Printed) != 0 {
		t.Fatalf("exit %d detail %q printed %d", exit, p.Detail, len(x.Printed))
	}
}

func TestEditAndDeleteMessageRefuseAReferenceThatNamesNoMessageBeforeAnyRequest(t *testing.T) {
	const problem = "message must be a full message id (uuid) or a dispatch://KEY/message/<id> reference"
	for _, tc := range []struct {
		path string
		argv []string
		want string
	}{
		{"dispatch edit-message", []string{"--message", "01234567", "--body", "b"}, problem},
		{"dispatch edit-message", []string{"--message", "dispatch://DSP-1/comment/" + wholeA, "--body", "b"}, problem},
		{"dispatch edit-message", []string{"--message", "dispatch://DSP-1/message/" + wholeA + "#b-x", "--body", "b"}, problem},
		{"dispatch edit-message", []string{"--message", "dispatch://DSP-1/message/0123", "--body", "b"}, problem},
		{"dispatch edit-message", []string{"--message", "dispatch://DSP-1/message/0123456789", "--body", "b"}, "message id 0123456789 must have the hyphens of a uuid in their places: write 01234567-89"},
		{"dispatch edit-message", []string{"--message", wholeA}, "--body or --body-file is required"},
		{"dispatch delete-message", []string{"--message", "01234567"}, problem},
		{"dispatch delete-message", nil, "--message is required"},
	} {
		x := &cmdtest.Exec{}
		if got := usage(t, run(t, x, tc.path, tc.argv...), x); got != tc.want {
			t.Errorf("%s %v: %q; want %q", tc.path, tc.argv, got, tc.want)
		}
		if x.SessionReads != 0 {
			t.Errorf("%s %v read the session", tc.path, tc.argv)
		}
	}
}

func TestDeleteMessageDeletesWithItsWriterAndSaysWhatNoReadGivesAgain(t *testing.T) {
	x := &cmdtest.Exec{Place: hostPlace, Replies: map[string][]cmdtest.Reply{"delete-message": {{Status: 200, Body: []byte(`{"id":"` + wholeA + `","issue_key":"DSP-7",` + nobody + `}`)}}}}
	if err := run(t, x, "dispatch delete-message", "--message", wholeA); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(x.Names(), []string{"delete-message"}) || !reflect.DeepEqual(x.Calls[0].In.Body, posts.PostAct{Actor: hostActor()}) {
		t.Fatalf("steps %+v", x.Calls)
	}
	want := "Deleted message " + wholeA + " on DSP-7. No read of it gives its body again; the events of a reply's creation and of each edit of the reply written before the delete keep the preview of it they carried.\nRecipients: nobody."
	if got := printed(t, x); got != want {
		t.Fatalf("text\n%q\nwant\n%q", got, want)
	}
}

func TestDeleteMessageSaysToRunTheSameCommandAgainAfterAContendedDelete(t *testing.T) {
	x := &cmdtest.Exec{Replies: map[string][]cmdtest.Reply{"delete-message": {refusal(409, "DELETE_CONTENDED", "another change holds the message")}}}
	p := remote(t, run(t, x, "dispatch delete-message", "--message", wholeA))
	if p.Code != "DELETE_CONTENDED" || p.Detail != "another change holds the message; message "+wholeA+" stands: run the same dispatch delete-message command again" {
		t.Fatalf("problem %+v", p)
	}
}

func TestEditAndDeleteMessageDryRunSendNothing(t *testing.T) {
	x := &cmdtest.Exec{Dry: true}
	if err := run(t, x, "dispatch edit-message", "--message", wholeA, "--body", "b"); err != nil {
		t.Fatal(err)
	}
	if got := printed(t, x); got != "{\n  \"message\": \""+wholeA+"\",\n  \"body\": \"b\"\n}" || len(x.Calls) != 0 {
		t.Fatalf("dry run %q, %d steps", got, len(x.Calls))
	}
}
