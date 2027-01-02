package displaymodel

import (
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type MyAnswerReply struct {
	ID        string       `json:"id"`
	Body      string       `json:"body"`
	BodyTree  DisplayTree  `json:"body_tree,omitempty"`
	EditedAt  *time.Time   `json:"edited_at,omitempty"`
	DeletedAt *time.Time   `json:"deleted_at,omitempty"`
	DeletedBy *model.Actor `json:"deleted_by,omitempty"`
	model.NamedDocument
}

type MyAnswerItem struct {
	Kind         string             `json:"kind"`
	At           time.Time          `json:"at"`
	AskID        string             `json:"ask_id"`
	Ref          string             `json:"ref"`
	Question     string             `json:"question"`
	QuestionTree DisplayTree        `json:"question_tree,omitempty"`
	AskKind      string             `json:"ask_kind"`
	AskState     string             `json:"ask_state" closedset:"ask_state"`
	EditedAt     *string            `json:"edited_at"`
	Owner        model.OpenAskOwner `json:"owner"`
	Answer       *AskAnswerWithTree `json:"answer,omitempty"`
	Current      bool               `json:"current"`
	WithdrawnAt  *time.Time         `json:"withdrawn_at,omitempty"`
	Reply        *MyAnswerReply     `json:"reply,omitempty"`
	model.NamedDocument
}

type MyAnswerRow struct {
	MyAnswerItem
	Project         string               `json:"project,omitempty"`
	Root            string               `json:"root,omitempty"`
	EventID         *int64               `json:"event_id,omitempty"`
	ThroughToken    *model.MyAnswerToken `json:"through_token,omitempty"`
	WaitingOnPerson string               `json:"waiting_on_person,omitempty"`
}

// MyAnswerV2 is what a person said to an ask, as /api/v2 lists it, and the labels that its issue
// carries now: the ask's issue, or the issue of the ask's document, and an empty list where there is
// none.
type MyAnswerV2 struct {
	MyAnswerRowV2
	Labels []string `json:"labels" nullable:"false"`
}

// MyAnswerRowV2 is the members of MyAnswerV2 that a v1 row (MyAnswerRow) holds too. Each member of
// its own is left out where the item has none.
type MyAnswerRowV2 struct {
	MyAnswerItem
	Project         string               `json:"project,omitempty"`
	Root            string               `json:"root,omitempty"`
	EventID         *int64               `json:"answer_event_id,omitempty"`
	ThroughToken    *model.MyAnswerToken `json:"through_token,omitempty"`
	WaitingOnPerson string               `json:"waiting_on_person,omitempty"`
}

type MyAnswersResponse struct {
	Rows   []MyAnswerRow `json:"rows"`
	Total  int           `json:"total"`
	Limit  int           `json:"limit"`
	Offset int           `json:"offset"`
}
