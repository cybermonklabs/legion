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
}

// MyAnswerItem is the frozen v2 answer row, shared with the v1 row. GET /api/v2/me/answers
// answers it under a closed schema (additionalProperties: false), so a reader that refuses an
// unknown property refuses any field added here; a field only v1 carries goes on MyAnswerRow.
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
}

// MyAnswerRow adds the v1 history's optional fields without widening the closed v2 wire shape:
// what the Inbox narrows an ask by, and the ask's issue context. A standalone project document
// has no issue tree.
type MyAnswerRow struct {
	MyAnswerItem
	// Priority, ResolvedPriority and PriorityFrom are the ask's issue's, as the Inbox's ask row
	// carries them: the issue's own coarse priority, the one it resolves to through its parents,
	// and the key of the issue that one comes from where it is not the issue's own. Each is left
	// out where it holds nothing: on a project document's ask, which has no issue, and on an issue
	// that resolves none. Urgency is the ask's own, WaitingOnPerson the person it waits on (the
	// rule every read of an ask shares) and BlockID the decision block it was asked in, left out
	// for an ask in none. The Inbox's Done narrows an answered ask by them as it narrows an ask
	// row. A reader written before them reads the row as it did.
	Priority         *int    `json:"priority,omitempty"`
	ResolvedPriority *int    `json:"resolved_priority,omitempty"`
	PriorityFrom     *string `json:"priority_from,omitempty"`
	Urgency          string  `json:"urgency,omitempty"`
	WaitingOnPerson  string  `json:"waiting_on_person,omitempty"`
	BlockID          *string `json:"block_id,omitempty"`

	Project string `json:"project,omitempty"`
	Root    string `json:"root,omitempty"`
}

// MyAnswersResponse is a page of the caller's answers and ask replies.
type MyAnswersResponse struct {
	Rows   []MyAnswerRow `json:"rows"`
	Total  int           `json:"total"`
	Limit  int           `json:"limit"`
	Offset int           `json:"offset"`
}
