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

// MyAnswerItem is the frozen v2 answer row, shared with the v1 row.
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

// MyAnswerRow adds the v1 history's optional issue context without widening the
// closed v2 wire shape. A standalone project document has no issue tree.
type MyAnswerRow struct {
	MyAnswerItem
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
