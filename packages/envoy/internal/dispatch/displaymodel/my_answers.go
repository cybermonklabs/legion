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
	ID   string `json:"id"`
	Body string `json:"body"`
	// BodyTree is the ProseMirror tree Body is shown as, present only for a caller that sent
	// `Dispatch-Trees: 1`.
	BodyTree  DisplayTree  `json:"body_tree,omitempty"`
	EditedAt  *time.Time   `json:"edited_at,omitempty"`
	DeletedAt *time.Time   `json:"deleted_at,omitempty"`
	DeletedBy *model.Actor `json:"deleted_by,omitempty"`
	// NamedDocument names, for the reader, the document a `#id` in the reply's body resolves
	// against: the reply's own scope, which may differ from its ask's.
	model.NamedDocument
}

// MyAnswerItem is one answer or reply written by the caller, newest first, as both versions of
// the answers read carry it: the whole of a GET /api/v2/me/answers item, whose schema keeps the
// name MyAnswerRow (api's schemaNames). GET /api/v1/me/answers carries it inside MyAnswerRow,
// beside the properties /api/v1 alone carries.
type MyAnswerItem struct {
	Kind     string    `json:"kind"`
	At       time.Time `json:"at"`
	AskID    string    `json:"ask_id"`
	Ref      string    `json:"ref"`
	Question string    `json:"question"`
	// QuestionTree is the ProseMirror tree Question is shown as, present only for a caller that
	// sent `Dispatch-Trees: 1`.
	QuestionTree DisplayTree        `json:"question_tree,omitempty"`
	AskKind      string             `json:"ask_kind"`
	AskState     string             `json:"ask_state"`
	EditedAt     *string            `json:"edited_at"`
	Owner        model.OpenAskOwner `json:"owner"`
	Answer       *AskAnswerWithTree `json:"answer,omitempty"`
	Current      bool               `json:"current"`
	Reply        *MyAnswerReply     `json:"reply,omitempty"`
	// NamedDocument names, for the reader, the document a `#id` in the ask's question, its
	// chosen labels and the answer's text resolves against: the ask's scope.
	model.NamedDocument
}

// MyAnswerRow is the v1 history row: the frozen shared item, optional issue context and the
// answer marks the Inbox's Done view reads. V2 carries MyAnswerItem alone.
type MyAnswerRow struct {
	MyAnswerItem
	Project string `json:"project,omitempty"`
	Root    string `json:"root,omitempty"`
	// Current issue marks for the Done card, absent where the ask has no issue or no priority.
	IssueStatus      *string `json:"issue_status,omitempty"`
	Priority         *int    `json:"priority,omitempty"`
	ResolvedPriority *int    `json:"resolved_priority,omitempty"`
	PriorityFrom     *string `json:"priority_from,omitempty"`
	// EventID identifies the earliest ask.answered event that records this answer. An agree
	// mark names that exact answer by its event. Absent on a reply row.
	EventID *int64 `json:"event_id,omitempty"`
	// ThroughToken is the personal token recorded by the answer event's act. It is absent on
	// a browser answer, an act that names no personal token, and a reply row.
	ThroughToken *model.MyAnswerToken `json:"through_token,omitempty"`
	// WaitingOnPerson is the current explicit recipient, else the issue assignee, else the
	// project's default assignee, by the same rule every ask read shares.
	WaitingOnPerson string `json:"waiting_on_person,omitempty"`
}

// MyAnswersResponse is a page of the caller's answers and ask replies.
type MyAnswersResponse struct {
	Rows   []MyAnswerRow `json:"rows"`
	Total  int           `json:"total"`
	Limit  int           `json:"limit"`
	Offset int           `json:"offset"`
}
