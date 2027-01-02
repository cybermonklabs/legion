package postref

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/dispatchclient"
	"github.com/sjawhar/envoy/dispatchwire"
	"github.com/sjawhar/envoy/internal/dispatchcli/cmdtest"
)

const (
	wholeA = "01234567-89ab-cdef-0123-456789abcdef"
	wholeB = "01234567-aaaa-cdef-0123-456789abcdef"
	wholeC = "fedcba98-89ab-cdef-0123-456789abcdef"
	docID  = "0a0a0a0a-1111-2222-3333-444444444444"
)

func page(items ...map[string]any) cmdtest.Reply {
	return cmdtest.JSON(map[string]any{"items": items, "total": len(items), "limit": 50, "offset": 0})
}

func notFound(code, detail string) cmdtest.Reply {
	return cmdtest.Reply{Err: &dispatchclient.Error{Problem: dispatchwire.Problem{Status: 404, Code: code, Detail: detail}}}
}

func remoteDetail(t *testing.T, err error) (string, string) {
	t.Helper()
	var remote *dispatchclient.Error
	if !errors.As(err, &remote) {
		t.Fatalf("error %v is no Dispatch answer", err)
	}
	return remote.Problem.Code, remote.Problem.Detail
}

func TestCommentIDSendsABareValueAsItIsWithNoRequest(t *testing.T) {
	x := &cmdtest.Exec{}
	got, err := CommentID(context.Background(), x, "0123abcd", Steps{})
	if err != nil || got.ID != "0123abcd" || len(x.Calls) != 0 {
		t.Fatalf("CommentID = %+v, %v, %d calls; want the value, no call", got, err, len(x.Calls))
	}
}

func TestCommentIDLooksAStartUpOnTheIssueThenReadsAndChecksTheComment(t *testing.T) {
	x := &cmdtest.Exec{Replies: map[string][]cmdtest.Reply{
		"list-issue-comment": {page(map[string]any{"id": wholeA}, map[string]any{"id": wholeC})},
		"read-comment":       {cmdtest.JSON(map[string]any{"id": wholeC, "issue_key": "DSP-1", "body": "b"})},
	}}
	got, err := CommentID(context.Background(), x, "dispatch://DSP-1/comment/fedcba98", Steps{})
	if err != nil || got.ID != wholeC || got.Comment == nil || got.Comment.Body != "b" {
		t.Fatalf("CommentID = %+v, %v; want %s with the comment read", got, err, wholeC)
	}
	if !slices.Equal(x.Names(), []string{"list-issue-comment", "read-comment"}) {
		t.Fatalf("steps = %v", x.Names())
	}
	if x.Calls[0].In.Path["key"] != "DSP-1" || x.Calls[1].In.Path["id"] != wholeC {
		t.Errorf("paths = %v, %v", x.Calls[0].In.Path, x.Calls[1].In.Path)
	}
}

func TestCommentIDSendsTheStepNamesTheCallerGives(t *testing.T) {
	x := &cmdtest.Exec{Replies: map[string][]cmdtest.Reply{
		"list-comments-of-issue": {page(map[string]any{"id": wholeC})},
		"read-one-comment":       {cmdtest.JSON(map[string]any{"id": wholeC, "issue_key": "DSP-1"})},
	}}
	_, err := CommentID(context.Background(), x, "dispatch://DSP-1/comment/fedcba98", Steps{IssueComments: "list-comments-of-issue", Comment: "read-one-comment"})
	if err != nil || !slices.Equal(x.Names(), []string{"list-comments-of-issue", "read-one-comment"}) {
		t.Fatalf("CommentID = %v, steps %v", err, x.Names())
	}
}

func TestCommentIDReadsAWholeAddressWithNoListAndRefusesAnotherIssue(t *testing.T) {
	x := &cmdtest.Exec{Replies: map[string][]cmdtest.Reply{
		"read-comment": {cmdtest.JSON(map[string]any{"id": wholeA, "issue_key": "DSP-2"})},
	}}
	_, err := CommentID(context.Background(), x, "dispatch://DSP-1/comment/"+wholeA, Steps{})
	exit, p := exitOf(t, err)
	if exit != 1 || p.Code != CodeOffReference || !slices.Equal(x.Names(), []string{"read-comment"}) {
		t.Fatalf("exit %d code %s steps %v", exit, p.Code, x.Names())
	}
	if p.Detail != "dispatch://DSP-1/comment/"+wholeA+" names comment "+wholeA+" on DSP-1, but it is on DSP-2; name it dispatch://DSP-2/comment/"+wholeA {
		t.Errorf("detail = %q", p.Detail)
	}
}

func TestCommentIDResolvesTheProjectDocumentOfAnAddressThenLooksTheStartUpThere(t *testing.T) {
	x := &cmdtest.Exec{Replies: map[string][]cmdtest.Reply{
		"list-project-artifact-by-slug": {page()},
		"list-project-artifact":         {page(map[string]any{"id": docID, "project": "DSP", "slug": "plan-md", "issue_key": nil})},
		"list-document-comment":         {page(map[string]any{"id": wholeC}, map[string]any{"id": wholeA})},
		"read-comment":                  {cmdtest.JSON(map[string]any{"id": wholeC, "issue_key": nil, "anchor": map[string]any{"artifact_id": docID}})},
	}}
	got, err := CommentID(context.Background(), x, "dispatch://DSP/artifact/plan-md/comment/fedcba98", Steps{})
	if err != nil || got.ID != wholeC || got.Document == nil || got.Document.ID != docID || got.Document.Slug != "plan-md" {
		t.Fatalf("CommentID = %+v, %v", got, err)
	}
	want := []string{"list-project-artifact-by-slug", "list-project-artifact", "list-document-comment", "read-comment"}
	if !slices.Equal(x.Names(), want) {
		t.Fatalf("steps = %v; want %v", x.Names(), want)
	}
	if x.Calls[1].In.Query.Get("reference") != "plan-md" || x.Calls[1].In.Query.Get("issue") != "none" || x.Calls[2].In.Path["id"] != docID {
		t.Errorf("inputs = %+v, %+v", x.Calls[1].In, x.Calls[2].In)
	}
}

func TestCommentIDRefusesACommentOfAnotherDocumentOfTheProject(t *testing.T) {
	x := &cmdtest.Exec{Replies: map[string][]cmdtest.Reply{
		"list-project-artifact-by-slug": {page()},
		"list-project-artifact":         {page(map[string]any{"id": docID, "project": "DSP", "slug": "plan-md", "issue_key": nil})},
		"read-comment":                  {cmdtest.JSON(map[string]any{"id": wholeA, "issue_key": nil, "artifact_id": "other-doc"})},
	}}
	_, err := CommentID(context.Background(), x, "dispatch://DSP/artifact/plan-md/comment/"+wholeA, Steps{})
	_, p := exitOf(t, err)
	if p.Code != CodeOffReference || p.Detail != "dispatch://DSP/artifact/plan-md/comment/"+wholeA+" names comment "+wholeA+" on DSP/plan-md, but it is on another document" {
		t.Fatalf("code %s detail %q", p.Code, p.Detail)
	}
}

func TestCommentIDRefusesAShortStartBeforeAnyRequest(t *testing.T) {
	x := &cmdtest.Exec{}
	exit, _ := exitOf(t, mustResolved(CommentID(context.Background(), x, "dispatch://DSP-1/comment/0123", Steps{})))
	if exit != 2 || len(x.Calls) != 0 {
		t.Fatalf("exit %d, %d calls; want 2 and none", exit, len(x.Calls))
	}
	exit, _ = exitOf(t, mustResolved(CommentID(context.Background(), x, "dispatch://DSP-1/ask/"+wholeA, Steps{})))
	if exit != 2 || len(x.Calls) != 0 {
		t.Fatalf("an ask address: exit %d, %d calls; want 2 and none", exit, len(x.Calls))
	}
}

func TestCommentIDNamesTheIssueThatHoldsNoSuchComment(t *testing.T) {
	x := &cmdtest.Exec{Replies: map[string][]cmdtest.Reply{
		"read-comment": {notFound("COMMENT_NOT_FOUND", "comment not found")},
		"read-issue":   {cmdtest.JSON(map[string]any{"key": "DSP-1"})},
	}}
	_, err := CommentID(context.Background(), x, "dispatch://DSP-1/comment/"+wholeA, Steps{})
	code, detail := remoteDetail(t, err)
	if code != "COMMENT_NOT_FOUND" || detail != "comment not found; DSP-1 holds no comment "+wholeA {
		t.Fatalf("code %s detail %q", code, detail)
	}
	if !slices.Equal(x.Names(), []string{"read-comment", "read-issue"}) || x.Calls[1].In.Path["key"] != "DSP-1" {
		t.Fatalf("steps %v", x.Calls)
	}
}

func TestCommentIDSaysThisDispatchHoldsNoSuchIssue(t *testing.T) {
	x := &cmdtest.Exec{Replies: map[string][]cmdtest.Reply{
		"read-comment": {notFound("NOT_FOUND", "Not found.")},
		"read-issue":   {notFound("ISSUE_NOT_FOUND", "issue not found")},
	}}
	_, err := CommentID(context.Background(), x, "dispatch://DSP-1/comment/"+wholeA, Steps{})
	if _, detail := remoteDetail(t, err); detail != "Not found. This Dispatch holds no issue DSP-1" {
		t.Fatalf("detail %q", detail)
	}
}

func mustResolved(_ Resolved, err error) error { return err }

func TestCommentThreadReadsAStartThatIsNoAddressToLearnTheWholeID(t *testing.T) {
	x := &cmdtest.Exec{Replies: map[string][]cmdtest.Reply{
		"read-comment": {cmdtest.JSON(map[string]any{"id": wholeA, "issue_key": "DSP-1"})},
	}}
	got, err := CommentThread(context.Background(), x, "01234567", Steps{})
	if err != nil || got != wholeA || x.Calls[0].In.Path["id"] != "01234567" {
		t.Fatalf("CommentThread = %q, %v, %v", got, err, x.Calls)
	}
	y := &cmdtest.Exec{}
	if got, err := CommentThread(context.Background(), y, "0123456789ABCDEF0123456789abcdef", Steps{}); err != nil || got != wholeA || len(y.Calls) != 0 {
		t.Fatalf("a whole id = %q, %v, %d calls", got, err, len(y.Calls))
	}
	z := &cmdtest.Exec{Replies: map[string][]cmdtest.Reply{"read-comment": {notFound("COMMENT_NOT_FOUND", "comment not found")}}}
	_, err = CommentThread(context.Background(), z, "01234567", Steps{})
	if _, detail := remoteDetail(t, err); detail != "comment not found; this Dispatch holds no comment 01234567" {
		t.Fatalf("a missing comment: %q", detail)
	}
}

func TestMissingLeavesAnyOtherFailureAsItIs(t *testing.T) {
	other := &dispatchclient.Error{Problem: dispatchwire.Problem{Status: 403, Code: "FORBIDDEN", Detail: "no"}}
	if got := Missing(other, Comment, wholeA); got != error(other) {
		t.Fatalf("Missing(403) = %v; want the error as it is", got)
	}
	askMissing := &dispatchclient.Error{Problem: dispatchwire.Problem{Status: 404, Code: "COMMENT_NOT_FOUND", Detail: "x"}}
	if got := Missing(askMissing, Message, wholeA); got != error(askMissing) {
		t.Fatalf("a comment code for a message = %v; want the error as it is", got)
	}
}

func TestMessageIDRefusesABareStartBeforeAnyRequest(t *testing.T) {
	x := &cmdtest.Exec{}
	_, err := MessageID(context.Background(), x, "message", "01234567", "", Steps{})
	exit, p := exitOf(t, err)
	if exit != 2 || p.Problems[0] != "message must be a full message id (uuid) or a dispatch://KEY/message/<id> reference" || len(x.Calls) != 0 {
		t.Fatalf("exit %d %q, %d calls", exit, p.Problems, len(x.Calls))
	}
}

func TestMessageIDLooksAStartUpAmongRepliesAndReadsTheThreadAsTheSession(t *testing.T) {
	x := &cmdtest.Exec{Replies: map[string][]cmdtest.Reply{
		"list-issue-message": {page(map[string]any{"id": wholeA, "issue_key": "DSP-1", "replies": []map[string]any{{"id": wholeC}}})},
		"read-message":       {cmdtest.JSON(map[string]any{"id": wholeA, "issue_key": "DSP-1", "replies": []map[string]any{{"id": wholeC, "issue_key": "DSP-1"}}})},
	}}
	got, err := MessageID(context.Background(), x, "message", "dispatch://DSP-1/message/fedcba98", "s-1", Steps{})
	if err != nil || got != wholeC {
		t.Fatalf("MessageID = %q, %v", got, err)
	}
	if !slices.Equal(x.Names(), []string{"list-issue-message", "read-message"}) || x.Calls[1].In.Query.Get("session") != "s-1" || x.Calls[0].In.Path["key"] != "DSP-1" || x.Calls[1].In.Path["id"] != wholeC {
		t.Fatalf("steps %v, inputs %+v", x.Names(), x.Calls)
	}
	y := &cmdtest.Exec{}
	if got, err := MessageID(context.Background(), y, "message", wholeB, "", Steps{}); err != nil || got != wholeB || len(y.Calls) != 0 {
		t.Fatalf("a bare whole id = %q, %v, %d calls", got, err, len(y.Calls))
	}
}

func TestMessageIDRefusesADirectMessageNamedThroughAnIssue(t *testing.T) {
	x := &cmdtest.Exec{Replies: map[string][]cmdtest.Reply{
		"read-message": {cmdtest.JSON(map[string]any{"id": wholeA, "issue_key": nil})},
	}}
	_, err := MessageID(context.Background(), x, "message", "dispatch://DSP-1/message/"+wholeA, "", Steps{})
	exit, p := exitOf(t, err)
	if exit != 1 || p.Detail != "dispatch://DSP-1/message/"+wholeA+" names message "+wholeA+" on DSP-1, but it is on no issue: it is a message of a direct conversation" {
		t.Fatalf("exit %d detail %q", exit, p.Detail)
	}
	if len(x.Calls) != 1 || x.Calls[0].In.Query != nil {
		t.Fatalf("calls %+v; want one read with no session query", x.Calls)
	}
}
