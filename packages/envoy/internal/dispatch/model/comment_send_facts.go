package model

import (
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
)

// SendMarkEvent is the event whose key marks the sends of a comment's mention, or nil where they are
// unmarked and keep the frame, the members and the stream's id that they had before the marks. form
// is the key form that the comment records, onIssue whether the comment is on an issue, and first
// the event of the target's first attempt, or nil where it is not known.
//
// A comment that records no form is unmarked. One with the comment form is marked by whatever event
// gave the mention. One with the message form is marked only by a comment's event on an issue: any
// other event of it is a message's, whose sends went out before the marks, and a post on no issue is
// withheld by an edge listener if its send has a member that a message's has not.
func SendMarkEvent(form string, onIssue bool, first *Event) *Event {
	switch {
	case first == nil:
		return nil
	case form == SendKeyFormComment:
		return first
	case form == SendKeyFormMessage && onIssue && strings.HasPrefix(first.Type, "comment."):
		return first
	}
	return nil
}

// CommentSendFacts is what the database holds of one comment attempt that decides its send's
// delivery part. CommentSendFactsSQL reads it and Members makes the part, so the relay that sends
// the attempt and the outbox that names the send on a copy cannot come to different ones.
type CommentSendFacts struct {
	CommentID, Target string
	Attempt           int
	Mode, Form        string
	OnIssue           bool
	FirstEventID      *int64
	FirstEventType    *string
	PersonRetry       bool
	RetryNumber       *int
	// TextVersionSet is false until the attempt's first try stores the version of its text. TextVersion
	// is then the comment's present edit time, which that try stores.
	TextVersionSet bool
	TextVersion    *time.Time
}

// CommentSendFactsSQL is the select list of a CommentSendFacts over the comment_deliveries row named
// row, in the order of Fields. keyForm says whether comments has the column send_key_form.
func CommentSendFactsSQL(w AttemptWitness, keyForm bool, row string) string {
	form := `''`
	if keyForm {
		form = `coalesce((select send_post.send_key_form from comments send_post where send_post.id = ` + row + `.comment_id), '')`
	}
	first := FirstTargetEventSQL(w, row+`.comment_id`, row+`.target`)
	return row + `.comment_id::text, ` + row + `.target, ` + row + `.attempt, ` + row + `.delivery, ` + form + `,
		` + commentOnIssueSQL(row+`.comment_id`) + `,
		` + first + `,
		(select send_event.type from events send_event where send_event.id = ` + first + `),
		coalesce(` + row + `.person_retry, false), ` + row + `.retry_number, coalesce(` + row + `.text_version_set, false),
		case when ` + row + `.text_version_set then ` + row + `.text_version
			else (select send_post.edited_at from comments send_post where send_post.id = ` + row + `.comment_id) end`
}

// Fields are the scan destinations of CommentSendFactsSQL's columns, in their order.
func (f *CommentSendFacts) Fields() []any {
	return []any{
		&f.CommentID, &f.Target, &f.Attempt, &f.Mode, &f.Form, &f.OnIssue, &f.FirstEventID, &f.FirstEventType,
		&f.PersonRetry, &f.RetryNumber, &f.TextVersionSet, &f.TextVersion,
	}
}

// Members is the delivery part of the attempt's send. Its EventKey is empty where the send is
// unmarked.
func (f CommentSendFacts) Members() (contracts.DispatchCommentDelivery, error) {
	var first *Event
	if f.FirstEventID != nil && f.FirstEventType != nil {
		first = &Event{ID: *f.FirstEventID, Type: *f.FirstEventType}
	}
	return CommentDeliveryMembers(f.CommentID, f.Target, f.Attempt, f.Mode,
		SendMarkEvent(f.Form, f.OnIssue, first), f.PersonRetry, f.RetryNumber, f.TextVersion)
}
