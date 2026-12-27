package model

import (
	"reflect"
	"testing"
)

func TestSendMarkEventFollowsFormOwnerAndFirstEvent(t *testing.T) {
	t.Parallel()
	created, edited, message := &Event{ID: 101, Type: "comment.created"}, &Event{ID: 102, Type: "comment.edited"}, &Event{ID: 103, Type: "message.created"}
	for _, row := range []struct {
		name    string
		form    string
		onIssue bool
		first   *Event
		want    *Event
	}{
		{"a formless comment", "", true, created, nil},
		{"a comment form with no known first event", SendKeyFormComment, true, nil, nil},
		{"a comment form created on an issue", SendKeyFormComment, true, created, created},
		{"a comment form edited on an issue", SendKeyFormComment, true, edited, edited},
		{"a comment form created on a document", SendKeyFormComment, false, created, created},
		{"a message form with a comment created on an issue", SendKeyFormMessage, true, created, created},
		{"a message form with a comment edited on an issue", SendKeyFormMessage, true, edited, edited},
		{"a message form whose first event is the message", SendKeyFormMessage, true, message, nil},
		{"a message form of a direct post", SendKeyFormMessage, false, created, nil},
		{"a message form with no known first event", SendKeyFormMessage, true, nil, nil},
	} {
		if got := SendMarkEvent(row.form, row.onIssue, row.first); got != row.want {
			t.Errorf("%s: SendMarkEvent() = %+v, want %+v", row.name, got, row.want)
		}
	}
}

func TestCommentSendFactsMembersMarksOnlyWhereItsFormAndFirstEventDo(t *testing.T) {
	t.Parallel()
	version := instant(t, "2026-12-27T04:16:02.697697Z")
	firstID, commentType, messageType := int64(4711), "comment.edited", "message.created"
	base := CommentSendFacts{
		CommentID: sentComment, Target: sentTarget, Attempt: 2, Mode: "steer",
		PersonRetry: true, RetryNumber: new(2), TextVersionSet: true, TextVersion: version,
	}
	unmarkedWant := map[string]any{
		"attempt": 2.0, "mode": "steer", "comment_id": sentComment, "target": sentTarget,
	}
	for _, row := range []struct {
		name  string
		facts func(CommentSendFacts) CommentSendFacts
	}{
		{"formless", func(f CommentSendFacts) CommentSendFacts {
			f.OnIssue, f.FirstEventID, f.FirstEventType = true, &firstID, &commentType
			return f
		}},
		{"message form from a message event", func(f CommentSendFacts) CommentSendFacts {
			f.Form, f.OnIssue, f.FirstEventID, f.FirstEventType = SendKeyFormMessage, true, &firstID, &messageType
			return f
		}},
		{"message form off issue", func(f CommentSendFacts) CommentSendFacts {
			f.Form, f.OnIssue, f.FirstEventID, f.FirstEventType = SendKeyFormMessage, false, &firstID, &commentType
			return f
		}},
	} {
		delivery, err := row.facts(base).Members()
		if err != nil {
			t.Fatalf("%s: Members(): %v", row.name, err)
		}
		if got := decoded(t, delivery); !reflect.DeepEqual(got, unmarkedWant) {
			t.Errorf("%s: unmarked members are %v, want %v", row.name, got, unmarkedWant)
		}
	}

	marked := base
	marked.Form, marked.OnIssue, marked.FirstEventID, marked.FirstEventType = SendKeyFormMessage, true, &firstID, &commentType
	delivery, err := marked.Members()
	if err != nil {
		t.Fatalf("marked Members(): %v", err)
	}
	if got, want := tupleOf(t, "dispatch-comment:v1:", delivery.EventID),
		`["0b3f6a52-6f0e-4c0e-9a51-3a1c3a0e7b10","session:ses_target",2,"steer","1798344962697697"]`; got != want {
		t.Errorf("marked event id holds %s, want %s", got, want)
	}
	if got, want := tupleOf(t, "dispatch-retry:v1:", delivery.RetryKey),
		`["dispatch-4711","session:ses_target","steer","1798344962697697",2]`; got != want {
		t.Errorf("marked retry key holds %s, want %s", got, want)
	}
	if delivery.EventKey != "dispatch-4711" || !delivery.Retry || delivery.RetryNumber == nil || *delivery.RetryNumber != 2 {
		t.Errorf("marked delivery is %+v, want dispatch-4711 with retry number 2", delivery)
	}
}
