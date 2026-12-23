package displaymodel

import (
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// MyAnswerReply is the reply carried by a row in a person's answer history. EditedAt is the time
// its author last edited it, absent on a reply never edited. DeletedAt and DeletedBy mark a reply
// its author deleted: Body is then empty, and the row says that the post is deleted rather than
// showing an empty line.
type MyAnswerReply struct {
	ID        string       `json:"id"`
	Body      string       `json:"body"`
	BodyTree  DisplayTree  `json:"body_tree,omitempty"`
	EditedAt  *time.Time   `json:"edited_at,omitempty"`
	DeletedAt *time.Time   `json:"deleted_at,omitempty"`
	DeletedBy *model.Actor `json:"deleted_by,omitempty"`
}

// MyAnswerItem is one answer or reply written by the caller, newest first, as both versions of
// the answers read carry it: the whole of a GET /api/v2/me/answers item, whose schema keeps the
// name MyAnswerRow (api's schemaNames). GET /api/v1/me/answers carries it inside MyAnswerRow,
// beside the properties /api/v1 alone carries.
type MyAnswerItem struct {
	Kind         string             `json:"kind"`
	At           time.Time          `json:"at"`
	AskID        string             `json:"ask_id"`
	Ref          string             `json:"ref"`
	Question     string             `json:"question"`
	QuestionTree DisplayTree        `json:"question_tree,omitempty"`
	AskKind      string             `json:"ask_kind"`
	AskState     string             `json:"ask_state"`
	EditedAt     *string            `json:"edited_at"`
	Owner        model.OpenAskOwner `json:"owner"`
	Answer       *AskAnswerWithTree `json:"answer,omitempty"`
	Current      bool               `json:"current"`
	Reply        *MyAnswerReply     `json:"reply,omitempty"`
}

// MyAnswerRow is the v1 history row: the frozen shared item, optional issue context and the
// answer marks the Inbox's Done view reads. V2 carries MyAnswerItem alone.
type MyAnswerRow struct {
	MyAnswerItem
	Project         string               `json:"project,omitempty"`
	Root            string               `json:"root,omitempty"`
	EventID         *int64               `json:"event_id,omitempty"`
	ThroughToken    *model.MyAnswerToken `json:"through_token,omitempty"`
	WaitingOnPerson string               `json:"waiting_on_person,omitempty"`
}

// MyAnswersResponse is a page of the caller's answers and ask replies.
type MyAnswersResponse struct {
	Rows   []MyAnswerRow `json:"rows"`
	Total  int           `json:"total"`
	Limit  int           `json:"limit"`
	Offset int           `json:"offset"`
}
