package asking

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// Edit is what an edit changes of the words of an ask. A nil field leaves its words.
type Edit struct {
	Question *string
	Options  *[]model.AskOption
	Multiple *bool
	Urgency  *string
	// QuestionMarkdown says that the block of the ask takes the question as Markdown.
	QuestionMarkdown bool
	// Deletes is the count of deletes of the block's document that the editor read, or nil.
	Deletes       *int64
	WordsRevision *string
	// Read is what the block of the ask must still ask for the edit to change it, or nil.
	Read *docs.AskBlockWords
	// Rewrite is the rewording by a model that the edit writes.
	Rewrite        *model.AskRewriteEdit
	rewriteStarted time.Time
}

// Editor is who edits an ask. A session edits its own asks, and another's with the person scope,
// then as the person where AsPerson is set.
type Editor struct {
	Who         model.Actor
	HoldsPerson bool
	AsPerson    *model.Actor
}

func (editor Editor) of(ask asks.Ask) model.Actor {
	if editor.AsPerson != nil && ofAnotherSession(ask, editor.Who) {
		return *editor.AsPerson
	}
	return editor.Who
}

// Reworded is an ask with new words, those from before, and the events to publish.
type Reworded struct {
	Written
	Previous model.AskEditPrevious
	Original model.TextWording
	// Left is what the block of the ask asks after a rewording by a model, or nil.
	Left *docs.AskBlockWords
}

// Reword sets the words of an open ask, in its document's block too.
func (a *Asks) Reword(
	ctx context.Context, askID string, edit Edit, editor Editor, read ReadBack,
) (Reworded, error) {
	return docs.UnderTransactionSchema(ctx, func(ctx context.Context) (Reworded, error) {
		return a.reword(ctx, askID, edit, editor, read)
	})
}

func (a *Asks) reword(ctx context.Context, askID string, edit Edit, editor Editor, read ReadBack) (Reworded, error) {
	var reworded Reworded
	var event *model.Event
	var lock store.OwnerLock
	committed, err := a.withDocuments(ctx, a.holding(askID, ToReword, &lock), a.readingBack(read, &reworded.Ask.ID), func(joined context.Context, tx store.Tx, ledger *docs.Ledger) error {
		current, err := a.heldAsk(joined, ledger, lock, askID)
		if err != nil {
			return err
		}
		if err := RefuseRewording(current.Ask, edit, editor); err != nil {
			return err
		}
		if edit.WordsRevision != nil {
			if err := refs.RefuseChangedWords(joined, tx, refs.ItemAsk, askID, *edit.WordsRevision); err != nil {
				return err
			}
		}
		reworded, event, err = a.rewordHeld(joined, ledger, lock, current.Ask, edit, editor.of(current.Ask))
		return err
	})
	if err != nil {
		return Reworded{}, err
	}
	reworded.Events, reworded.CommittedAt = stored([]*model.Event{event}), committed
	return reworded, nil
}

// RefuseRewording refuses an edit of the stored ask's words that the ask does not take from the editor.
func RefuseRewording(ask asks.Ask, edit Edit, editor Editor) error {
	if err := apiform.RefuseLongWriter(editor.of(ask), graphstore.MaxAddressBytes); err != nil {
		return err
	}
	switch {
	case ask.State != asks.StateOpen:
		return apicode.Refuse(apicode.AskNotOpen, "only open asks may be edited")
	case ask.Kind == "approval":
		return apicode.Refuse(apicode.AskKindFixed, "an approval ask's question and options are fixed; revise its document, then, once the human has agreed to every point in it, hand the request back with `dispatch request-approval`")
	case ofAnotherSession(ask, editor.Who) && !editor.HoldsPerson:
		return apicode.Refuse(apicode.NotAuthor,
			"only the asking session, or a credential holding the person scope, may edit an ask")
	}
	wording := edit.of(ask)
	return RefuseLongWording(wording.Question, wording.Options)
}

func ofAnotherSession(ask asks.Ask, who model.Actor) bool {
	return who.Kind == "session" && !ask.Author.SameAs(who)
}

func (a *Asks) rewordHeld(ctx context.Context, ledger *docs.Ledger, lock store.OwnerLock, ask asks.Ask, edit Edit, who model.Actor) (Reworded, *model.Event, error) {
	wording := edit.of(ask)
	var left *docs.AskBlockWords
	if ask.BlockID != nil {
		if ask.BlockArtifactID == nil {
			return Reworded{}, nil, fmt.Errorf("ask %q has block id without block artifact", ask.ID)
		}
		var read *model.EditPrecondition
		if edit.Deletes != nil {
			read = &model.EditPrecondition{DeleteCount: edit.Deletes}
		}
		stored, err := a.Docs.SetAskBlockText(ctx, *ask.BlockArtifactID, *ask.BlockID, docs.AskBlockEdit{
			Question: edit.Question, Options: edit.Options, Multiple: edit.Multiple, Urgency: edit.Urgency,
			QuestionMarkdown: edit.QuestionMarkdown,
			RewriteStarted:   edit.rewriteStarted,
			Read:             edit.Read,
		}, who, read)
		if err != nil {
			return Reworded{}, nil, err
		}
		wording.Question, wording.Multiple, wording.Urgency = stored.Question, stored.Multiple, stored.Urgency
		wording.Options = stored.Options
		if stored.SeveralOptionLists {
			wording.Options = ask.Options
		}
		if stored.Rewrite != nil && wording.Rewrite != nil {
			record := *wording.Rewrite
			record.BlockReceipt = &stored.Rewrite.Receipt
			if record.Original == nil {
				original := stored.Rewrite.Original
				record.Original = &model.TextWording{
					Body: original.Markdown, Options: withRowIDs(original.Options, ask.Options), Multiple: original.Multiple,
				}
			}
			wording.Rewrite, left = &record, &stored.Rewrite.Left
		}
	}
	original := model.TextWording{Body: ask.Question, Options: ask.Options, Multiple: ask.Multiple}
	if wording.Rewrite != nil && wording.Rewrite.Original != nil {
		original = *wording.Rewrite.Original
	}
	written, event, err := asks.Reword(ctx, ledger.Asks, lock, ask.ID, wording, who)
	if err != nil {
		return Reworded{}, nil, err
	}
	appended, err := a.appendAskEvent(ledger, event)
	return Reworded{Written: Written{Ask: written}, Previous: ask.Previous(), Original: original, Left: left}, appended, err
}

func withRowIDs(options, row []model.AskOption) []model.AskOption {
	kept := slices.Clone(options)
	for index := range min(len(kept), len(row)) {
		if kept[index].Label == row[index].Label && kept[index].Description == row[index].Description {
			kept[index] = row[index]
		}
	}
	return kept
}

func (e Edit) of(ask asks.Ask) asks.Wording {
	wording := asks.Wording{Question: ask.Question, Options: ask.Options, Multiple: ask.Multiple, Urgency: ask.Urgency, Rewrite: e.Rewrite}
	if e.Question != nil {
		wording.Question = *e.Question
	}
	if e.Options != nil {
		wording.Options = *e.Options
	}
	if e.Multiple != nil {
		wording.Multiple = *e.Multiple
	}
	if e.Urgency != nil {
		wording.Urgency = *e.Urgency
	}
	return wording
}
