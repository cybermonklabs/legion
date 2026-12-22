package displaymodel

import (
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// SessionAnswerWithTrees is one thing a person wrote to a session (model.SessionAnswer), with the
// trees of its texts: TextTree is the ProseMirror tree Text is shown as, SelectedTrees the trees
// of the labels the answer chose, one at each label's own index, and Ask the ask the item
// answers with its question's tree, each present only for a caller that sent
// `Dispatch-Trees: 1`. The item itself is the sessionanswers package's, which reads it from the
// stored writes; the trees are this read's own, so they stand on this shape, which is published
// under the item's name, SessionAnswer. DispatchWords are Dispatch's own words, of which no
// writer stores a tree, and carry none.
//
// It declares model.SessionAnswer's fields in that row's own order, each tree beside its text
// and Ask in the row's place, so an answer without the trees header is the bytes the row writes
// (SessionAnswersWithTrees copies each field).
type SessionAnswerWithTrees struct {
	Kind     string     `json:"kind"`
	Relation string     `json:"relation"`
	ID       string     `json:"id"`
	At       time.Time  `json:"at"`
	EditedAt *time.Time `json:"edited_at,omitempty"`
	// DeletedAt and DeletedBy are the mark of a deleted comment or message: Text is then empty,
	// and a reader meets the post as deleted rather than as an empty line.
	DeletedAt     *time.Time                `json:"deleted_at,omitempty"`
	DeletedBy     *model.Actor              `json:"deleted_by,omitempty"`
	Author        model.Actor               `json:"author"`
	Text          string                    `json:"text"`
	TextTree      DisplayTree               `json:"text_tree,omitempty"`
	DispatchWords string                    `json:"dispatch_words,omitempty"`
	Selected      []string                  `json:"selected,omitempty"`
	SelectedTrees []DisplayTree             `json:"selected_trees,omitempty"`
	Replaced      bool                      `json:"replaced,omitempty"`
	Ask           *SessionAnswerAskWithTree `json:"ask,omitempty"`
	Owner         *model.OpenAskOwner       `json:"owner"`
	Ref           *string                   `json:"ref"`
	Href          string                    `json:"href"`
	// CommandOutcome marks a person's direct / or ! Send or Aside as command history.
	CommandOutcome model.SessionAnswerCommandOutcome `json:"command_outcome,omitempty" enum:"ran,refused,not_sent,not_known"`
	// Targeted marks a message the session's own delivery reached (model.SessionAnswer.Targeted).
	Targeted bool `json:"targeted,omitempty" description:"True on a message the session's own delivery reached, whatever its target names: a direct message, a message on an issue sent to the session or to a role it holds, a reply continuing such a thread, or a broadcast copy, each delivered to the session by an attempt of its own. Omitted on every other item, a message that reached the session only through its issue's route, its claim or its author route among them."`
}

// SessionAnswerAskWithTree is the ask a session answer item answers, declines or replies in
// (model.SessionAnswerAsk), with QuestionTree, the ProseMirror tree Question is shown as, present
// only for a caller that sent `Dispatch-Trees: 1`. It is published under the ask's name,
// SessionAnswerAsk.
type SessionAnswerAskWithTree struct {
	model.SessionAnswerAsk
	QuestionTree DisplayTree `json:"question_tree,omitempty"`
}

// SessionAnswersWithTrees is each item of items with no tree yet, in its order: the shape the
// session answers reads answer, which shape the trees once they have the request's reader.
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
			Owner: item.Owner, Ref: item.Ref, Href: item.Href, CommandOutcome: item.CommandOutcome,
			Targeted: item.Targeted,
		}
		if item.Ask != nil {
			shaped[index].Ask = &SessionAnswerAskWithTree{SessionAnswerAsk: *item.Ask}
		}
	}
	return shaped
}

// SessionAnswersResponse is what people wrote to one session since Since, newest first by At,
// then by ID. Total counts every item in the window, also when max_chars stopped Items early.
// Cursor is where a later read takes up from (SessionAnswersChanges): set on a read of the present
// that names no max_chars, whose Items hold every item of the window, and omitted on every other.
type SessionAnswersResponse struct {
	SessionID string                   `json:"session_id"`
	Since     time.Time                `json:"since"`
	Total     int                      `json:"total"`
	Items     []SessionAnswerWithTrees `json:"items"`
	Cursor    string                   `json:"cursor,omitempty" description:"Where a later read takes up from: ?after= this cursor answers what changed since this read. Opaque. Set on a read of the present that names no max_chars, omitted on every other."`
}

// SessionAnswersChanges is what changed in one session's answers since the read that returned
// the cursor the request named (?after=): each item a write since touched that the session's list
// renders now, at its current words (Changed, in the order of the list), with the trees of its
// texts as SessionAnswersResponse's items carry them, and each item a write since touched that the
// session reached and its list no longer renders (Removed). Cursor is where the next read takes up
// from.
type SessionAnswersChanges struct {
	SessionID string                   `json:"session_id"`
	Cursor    string                   `json:"cursor"`
	Changed   []SessionAnswerWithTrees `json:"changed"`
	Removed   []model.SessionAnswerRef `json:"removed"`
}
