package postref

import (
	"context"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatchcli/cmdtest"
)

const (
	wholeA = "01234567-89ab-cdef-0123-456789abcdef"
	wholeB = "01234567-aaaa-cdef-0123-456789abcdef"
	wholeC = "fedcba98-89ab-cdef-0123-456789abcdef"
)

func TestCommentIDSendsABareValueAsItIsWithNoRequest(t *testing.T) {
	x := &cmdtest.Exec{}
	got, err := CommentID(context.Background(), x, "0123abcd")
	if err != nil || got.ID != "0123abcd" || len(x.Calls) != 0 {
		t.Fatalf("CommentID = %+v, %v, %d calls; want the value, no call", got, err, len(x.Calls))
	}
}

func TestCommentIDLooksAStartUpOnTheIssueThenReadsAndChecksTheComment(t *testing.T) {
	x := &cmdtest.Exec{Replies: map[string][]cmdtest.Reply{
		"list-comment-issue": {cmdtest.JSON([]map[string]any{{"id": wholeA}, {"id": wholeC}})},
		"read-comment":       {cmdtest.JSON(map[string]any{"comment": map[string]any{"id": wholeC, "issue_key": "DSP-1"}})},
	}}
	got, err := CommentID(context.Background(), x, "dispatch://DSP-1/comment/fedcba98")
	if err != nil || got.ID != wholeC {
		t.Fatalf("CommentID = %+v, %v; want %s", got, err, wholeC)
	}
	if !slices.Equal(x.Names(), []string{"list-comment-issue", "read-comment"}) {
		t.Fatalf("steps = %v", x.Names())
	}
	if x.Calls[0].In.Path["key"] != "DSP-1" || x.Calls[1].In.Path["id"] != wholeC {
		t.Errorf("paths = %v, %v", x.Calls[0].In.Path, x.Calls[1].In.Path)
	}
}

func TestCommentIDReadsAWholeAddressWithNoListAndRefusesAnotherIssue(t *testing.T) {
	x := &cmdtest.Exec{Replies: map[string][]cmdtest.Reply{
		"read-comment": {cmdtest.JSON(map[string]any{"comment": map[string]any{"id": wholeA, "issue_key": "DSP-2"}})},
	}}
	_, err := CommentID(context.Background(), x, "dispatch://DSP-1/comment/"+wholeA)
	exit, p := exitOf(t, err)
	if exit != 1 || p.Code != CodeOffReference || !slices.Equal(x.Names(), []string{"read-comment"}) {
		t.Fatalf("exit %d code %s steps %v", exit, p.Code, x.Names())
	}
}

func TestCommentIDRefusesAShortStartBeforeAnyRequest(t *testing.T) {
	x := &cmdtest.Exec{}
	exit, _ := exitOf(t, mustResolved(CommentID(context.Background(), x, "dispatch://DSP-1/comment/0123")))
	if exit != 2 || len(x.Calls) != 0 {
		t.Fatalf("exit %d, %d calls; want 2 and none", exit, len(x.Calls))
	}
	exit, _ = exitOf(t, mustResolved(CommentID(context.Background(), x, "dispatch://DSP-1/ask/"+wholeA)))
	if exit != 2 || len(x.Calls) != 0 {
		t.Fatalf("an ask address: exit %d, %d calls; want 2 and none", exit, len(x.Calls))
	}
}

func mustResolved(_ Resolved, err error) error { return err }

func TestCommentThreadReadsAStartThatIsNoAddressToLearnTheWholeID(t *testing.T) {
	x := &cmdtest.Exec{Replies: map[string][]cmdtest.Reply{
		"read-comment": {cmdtest.JSON(map[string]any{"comment": map[string]any{"id": wholeA, "issue_key": "DSP-1"}})},
	}}
	got, err := CommentThread(context.Background(), x, "01234567")
	if err != nil || got != wholeA || x.Calls[0].In.Path["id"] != "01234567" {
		t.Fatalf("CommentThread = %q, %v, %v", got, err, x.Calls)
	}
	y := &cmdtest.Exec{}
	if got, err := CommentThread(context.Background(), y, "0123456789ABCDEF0123456789abcdef"); err != nil || got != wholeA || len(y.Calls) != 0 {
		t.Fatalf("a whole id = %q, %v, %d calls", got, err, len(y.Calls))
	}
}

func TestMessageIDRefusesABareStartBeforeAnyRequest(t *testing.T) {
	x := &cmdtest.Exec{}
	_, err := MessageID(context.Background(), x, "message", "01234567", "")
	exit, p := exitOf(t, err)
	if exit != 2 || p.Problems[0] != "message must be a full message id (uuid) or a dispatch://KEY/message/<id> reference" || len(x.Calls) != 0 {
		t.Fatalf("exit %d %q, %d calls", exit, p.Problems, len(x.Calls))
	}
}

func TestMessageIDLooksAStartUpAmongRepliesAndReadsTheThreadAsTheSession(t *testing.T) {
	x := &cmdtest.Exec{Replies: map[string][]cmdtest.Reply{
		"list-message": {cmdtest.JSON([]map[string]any{{"message": map[string]any{"id": wholeA}, "replies": []map[string]any{{"id": wholeC}}}})},
		"read-message": {cmdtest.JSON(map[string]any{"message": map[string]any{"id": wholeC, "issue_key": "DSP-1"}})},
	}}
	got, err := MessageID(context.Background(), x, "message", "dispatch://DSP-1/message/fedcba98", "s-1")
	if err != nil || got != wholeC {
		t.Fatalf("MessageID = %q, %v", got, err)
	}
	if !slices.Equal(x.Names(), []string{"list-message", "read-message"}) || x.Calls[1].In.Query.Get("session") != "s-1" || x.Calls[0].In.Path["key"] != "DSP-1" {
		t.Fatalf("steps %v, inputs %+v", x.Names(), x.Calls)
	}
	y := &cmdtest.Exec{}
	if got, err := MessageID(context.Background(), y, "message", wholeB, ""); err != nil || got != wholeB || len(y.Calls) != 0 {
		t.Fatalf("a bare whole id = %q, %v, %d calls", got, err, len(y.Calls))
	}
}
