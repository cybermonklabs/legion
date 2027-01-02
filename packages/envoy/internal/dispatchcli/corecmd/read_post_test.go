package corecmd

import (
	"encoding/json"
	"net/url"
	"reflect"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatchcli/cmdtest"
)

const readTestComment = "5b0b6a4e-2f6f-4d43-9d6e-0f8c5f2c1a10"

func TestReadCommentHistoryNamesEachEditorAndTime(t *testing.T) {
	x := &cmdtest.Exec{Replies: map[string][]cmdtest.Reply{
		"read-comment":            {{Body: []byte(`{"id":"` + readTestComment + `","issue_key":"DSP-1","author":{"kind":"user","id":"alice"},"body":"Now","created_at":"2027-01-01T09:00:00Z","replies":[]}`)}},
		"list-comment-correction": {{Body: []byte(`{"deleted_at":null,"deleted_by":null,"items":[{"id":7,"body":"Before","edited_by":{"kind":"user","id":"bob"},"edited_at":"2027-01-01T10:30:00.5Z"}],"total":1,"limit":50,"offset":0}`)}},
	}}
	if err := runReadLeaf(t, x, addRead, "read", "DSP-1/comment/"+readTestComment, "--history"); err != nil {
		t.Fatal(err)
	}
	if len(x.Printed) != 1 {
		t.Fatalf("printed %d results, want one", len(x.Printed))
	}
	if want := "History: " + readTestComment + "\nuser bob · 2027-01-01T10:30:00.5Z\nBefore\n"; x.Printed[0].Text != want {
		t.Errorf("text = %q, want %q", x.Printed[0].Text, want)
	}
	var out struct {
		Comment struct {
			Body string `json:"body"`
		} `json:"comment"`
		History []struct {
			EditedBy struct {
				ID string `json:"id"`
			} `json:"edited_by"`
			EditedAt string `json:"edited_at"`
		} `json:"history"`
	}
	if err := json.Unmarshal(x.Printed[0].Body, &out); err != nil {
		t.Fatal(err)
	}
	if out.Comment.Body != "Now" || len(out.History) != 1 || out.History[0].EditedBy.ID != "bob" || out.History[0].EditedAt != "2027-01-01T10:30:00.5Z" {
		t.Errorf("JSON = %s, want the comment and its one correction by bob", x.Printed[0].Body)
	}
}

func TestReadAskAtACutShowsItsAnswerAndReplies(t *testing.T) {
	x := &cmdtest.Exec{Replies: map[string][]cmdtest.Reply{
		"read-ask-at-cut": {{Body: []byte(`{"ask":{"id":"ask-1","issue_key":"DSP-1","state":"answered","question":"Ship?","answer":{"user":"carol","selected":["yes"],"text":null,"at":"2027-01-01T11:00:00Z"}},"replies":[{"id":"c-1","author":{"kind":"user","id":"dave"},"body":"Agreed","created_at":"2027-01-01T12:00:00Z"}]}`)}},
	}}
	if err := runReadLeaf(t, x, addRead, "read", "DSP-1/ask/ask-1", "--as-of", "2027-01-02T00:00:00Z"); err != nil {
		t.Fatal(err)
	}
	if len(x.Calls) != 1 || !reflect.DeepEqual(x.Calls[0].In.Query, url.Values{"as_of": {"2027-01-02T00:00:00Z"}}) {
		t.Fatalf("calls = %+v, want one read at the cut", x.Calls)
	}
	if len(x.Printed) != 1 {
		t.Fatalf("printed %d results, want one", len(x.Printed))
	}
	if want := "Ask: ask-1\nStatus: answered\nQuestion: Ship?\nAnswer: yes\nreply c-1 · user dave · 2027-01-01T12:00:00Z\nAgreed\n"; x.Printed[0].Text != want {
		t.Errorf("text = %q, want %q", x.Printed[0].Text, want)
	}
}

func TestReadMessageShowsItsReplyChain(t *testing.T) {
	x := &cmdtest.Exec{Replies: map[string][]cmdtest.Reply{
		"read-message": {{Body: []byte(`{"id":"m-1","issue_key":"DSP-1","author":{"kind":"user","id":"erin"},"body":"Hello","created_at":"2027-01-01T08:00:00Z","edited_at":"2027-01-01T08:05:00Z","replies":[{"id":"m-2","issue_key":"DSP-1","author":{"kind":"user","id":"frank"},"body":"Hi","created_at":"2027-01-01T08:10:00Z"}]}`)}},
	}}
	if err := runReadLeaf(t, x, addRead, "read", "DSP-1/message/m-1"); err != nil {
		t.Fatal(err)
	}
	if len(x.Printed) != 1 {
		t.Fatalf("printed %d results, want one", len(x.Printed))
	}
	if want := "message m-1 · user erin · 2027-01-01T08:00:00Z\nEdited: 2027-01-01T08:05:00Z\nHello\nReply chain:\nreply m-2 · user frank · 2027-01-01T08:10:00Z\nHi\n"; x.Printed[0].Text != want {
		t.Errorf("text = %q, want %q", x.Printed[0].Text, want)
	}
}

func TestReadIssueTreeFollowsTheCursor(t *testing.T) {
	x := &cmdtest.Exec{Replies: map[string][]cmdtest.Reply{
		"list-tree": {
			{Body: []byte(`{"issue":"DSP-1","converted":true,"nodes":[{"id":"n-1","issue":"DSP-1","kind":"step","state":"open","block_id":"b-1","text":"First","plan_position":1}],"cursor":"c-1","remaining":1,"comments_before":null}`)},
			{Body: []byte(`{"issue":"DSP-1","converted":true,"nodes":[{"id":"n-2","issue":"DSP-1","kind":"step","state":"done","block_id":"b-2","text":"Second","plan_position":2,"plan_start":1,"plan_done":2}],"cursor":null,"remaining":0,"comments_before":null}`)},
		},
	}}
	if err := runReadLeaf(t, x, addRead, "read", "DSP-1", "--view", "plan"); err != nil {
		t.Fatal(err)
	}
	if len(x.Calls) != 2 || !reflect.DeepEqual(x.Calls[0].In.Query, url.Values{"view": {"plan"}}) || !reflect.DeepEqual(x.Calls[1].In.Query, url.Values{"view": {"plan"}, "cursor": {"c-1"}}) {
		t.Fatalf("calls = %+v, want the plan and then its page after c-1", x.Calls)
	}
	if len(x.Printed) != 1 || !strings.Contains(x.Printed[0].Text, "1. DSP-1 b-1: First\n2. DSP-1 b-2: Second\nDSP-1: start 1, done 2\n") {
		t.Fatalf("output = %+v, want both plan steps", x.Printed)
	}
}
