package displaymodel

import (
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type SessionAnswerWithTrees struct {
	Kind           string                            `json:"kind"`
	Relation       string                            `json:"relation"`
	ID             string                            `json:"id"`
	At             time.Time                         `json:"at"`
	EditedAt       *time.Time                        `json:"edited_at,omitempty"`
	DeletedAt      *time.Time                        `json:"deleted_at,omitempty"`
	DeletedBy      *model.Actor                      `json:"deleted_by,omitempty"`
	Author         model.Actor                       `json:"author"`
	Text           string                            `json:"text"`
	TextTree       DisplayTree                       `json:"text_tree,omitempty"`
	DispatchWords  string                            `json:"dispatch_words,omitempty"`
	Selected       []string                          `json:"selected,omitempty"`
	SelectedTrees  []DisplayTree                     `json:"selected_trees,omitempty"`
	Replaced       bool                              `json:"replaced,omitempty"`
	WithdrawnAt    *time.Time                        `json:"withdrawn_at,omitempty"`
	Ask            *SessionAnswerAskWithTree         `json:"ask,omitempty"`
	Owner          *model.OpenAskOwner               `json:"owner"`
	Ref            *string                           `json:"ref"`
	Href           string                            `json:"href"`
	CommandOutcome model.SessionAnswerCommandOutcome `json:"command_outcome,omitempty" enum:"ran,refused,not_sent,not_known"`
	Targeted       bool                              `json:"targeted,omitempty" description:"True on a message that has a target, whatever the target names, which reaches a session only through a delivery to it: a direct message, a message on an issue sent to the session or to a role it holds, a reply continuing such a thread, or a broadcast copy. Such a message is listed from an attempt of its own that reached the session and from its own write's delivery to the session until that delivery's receipt, or, where a Retry in another mode replaced that attempt, a later attempt's. Omitted on every other item, a message that reached the session only through its issue's route, its claim or its author route among them."`
}

type SessionAnswerAskWithTree struct {
	model.SessionAnswerAsk
	QuestionTree DisplayTree `json:"question_tree,omitempty"`
}

func SessionAnswersWithTrees(items []model.SessionAnswer) []SessionAnswerWithTrees {
	if items == nil {
		return nil
	}
	shaped := make([]SessionAnswerWithTrees, len(items))
	for index, item := range items {
		shaped[index] = SessionAnswerWithTrees{
			Kind: item.Kind, Relation: item.Relation, ID: item.ID, At: item.At, EditedAt: item.EditedAt,
			DeletedAt: item.DeletedAt, DeletedBy: item.DeletedBy, Author: item.Author, Text: item.Text,
			DispatchWords: item.DispatchWords, Selected: item.Selected, Replaced: item.Replaced,
			WithdrawnAt: item.WithdrawnAt,
			Owner:       item.Owner, Ref: item.Ref, Href: item.Href, CommandOutcome: item.CommandOutcome,
			Targeted: item.Targeted,
		}
		if item.Ask != nil {
			shaped[index].Ask = &SessionAnswerAskWithTree{SessionAnswerAsk: *item.Ask}
		}
	}
	return shaped
}

type SessionAnswersResponse struct {
	SessionID string                   `json:"session_id"`
	Since     time.Time                `json:"since"`
	Total     int                      `json:"total"`
	Items     []SessionAnswerWithTrees `json:"items"`
	Cursor    string                   `json:"cursor,omitempty" description:"Where a later read takes up from: ?after= this cursor answers what changed since this read. Opaque. Set on a read of the present that names no max_chars and whose wait for the event log's horizon proved it within a second, omitted on every other."`
}

type SessionAnswersChanges struct {
	SessionID string                   `json:"session_id"`
	Cursor    string                   `json:"cursor"`
	Changed   []SessionAnswerWithTrees `json:"changed"`
	Removed   []model.SessionAnswerRef `json:"removed"`
}
