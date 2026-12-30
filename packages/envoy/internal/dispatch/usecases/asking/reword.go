package asking

import (
	"context"
	"fmt"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// Edit is what an edit changes of the words of an ask. A nil field leaves its words.
type Edit struct {
	Question *string
	Ref      *string
	// Pictures, where not nil, are the picture lines that the ask ends with from now on, after its
	// wording and its reference footer; an empty list ends it with none.
	Pictures *[]string
	Options  *[]model.AskOption
	Multiple *bool
	Urgency  *string
	// QuestionMarkdown says that the block of the ask takes the question as Markdown.
	QuestionMarkdown bool
	// Deletes is the count of deletes of the block's document that the editor read, or nil.
	Deletes *int64
	// Rewrite is the rewording by a model that the edit writes.
	Rewrite *model.AskRewriteEdit
}

// Editor is who edits an ask. A session edits its own asks, and another's with the person scope,
// then as the person where AsPerson is set.
type Editor struct {
	Who         model.Actor
	HoldsPerson bool
	AsPerson    *model.Actor
}

// Reworded is an ask with new words, those from before, and the events to publish.
type Reworded struct {
	Written
	Previous model.AskEditPrevious
}

// Reword sets the words of an open ask, in its document's block too.
func (a *Asks) Reword(
	ctx context.Context, askID string, edit Edit, editor Editor, read ReadBack,
) (Reworded, error) {
	var reworded Reworded
	var event *model.Event
	var lock store.OwnerLock
	if err := a.withDocuments(ctx, a.holding(askID, ToReword, &lock), a.readingBack(read, &reworded.Ask.ID), func(joined context.Context, tx store.Tx, ledger *docs.Ledger) error {
		current, err := a.heldAsk(joined, ledger, lock, askID)
		if err != nil {
			return err
		}
		if err := RefuseEdit(current.Ask, edit, editor); err != nil {
			return err
		}
		who := editor.Who
		if ofAnotherSession(current.Ask, who) && editor.AsPerson != nil {
			who = *editor.AsPerson
		}
		reworded.Ask, event, err = a.rewordHeld(joined, tx, ledger, lock, current.Ask, edit, who)
		reworded.Previous = current.Ask.Previous()
		return err
	}); err != nil {
		return Reworded{}, err
	}
	reworded.Events = stored([]*model.Event{event})
	return reworded, nil
}

// RefuseRewording refuses an edit of the stored ask's words that the ask does not take from the editor.
func (a *Asks) RefuseRewording(ctx context.Context, q store.Queryer, ask asks.Ask, edit Edit, editor Editor) error {
	if err := RefuseEdit(ask, edit, editor); err != nil {
		return err
	}
	_, err := a.rewording(ctx, q, ask, edit)
	return err
}

// RefuseEdit refuses an edit that the stored ask does not take from the editor, before the words it
// gives are read.
func RefuseEdit(ask asks.Ask, edit Edit, editor Editor) error {
	switch {
	case ask.State != asks.StateOpen:
		return apicode.Refuse(apicode.AskNotOpen, "only open asks may be edited")
	case ask.Kind == "approval":
		return apicode.Refuse(apicode.AskKindFixed, "an approval ask's question and options are fixed; revise its document, then, once the human has agreed to every point in it, hand the request back with `dispatch request-approval`")
	case ofAnotherSession(ask, editor.Who) && !editor.HoldsPerson:
		return apicode.Refuse(apicode.NotAuthor,
			"only the asking session, or a credential holding the person scope, may edit an ask")
	case ask.BlockID != nil && edit.Ref != nil:
		return apicode.RefuseInput("ref", apicode.AskBlockText, "edit the :::ask block to change its references")
	case ask.BlockID != nil && edit.Pictures != nil:
		return apicode.RefuseInput("pictures", apicode.AskBlockText, "edit the :::ask block to change its pictures")
	}
	return nil
}

func (a *Asks) rewording(ctx context.Context, q store.Queryer, ask asks.Ask, edit Edit) (asks.Wording, error) {
	if ask.BlockID == nil && ask.QuestionRef == nil && edit.rewordsQuestion() {
		ref, err := a.heldLegacyRef(ctx, q, ask)
		if err != nil {
			return asks.Wording{}, err
		}
		ask.QuestionRef = ref
	}
	wording := edit.of(ask)
	if edit.Ref != nil || edit.Pictures != nil {
		if err := RefuseEmptyQuestion(wording.Question); err != nil {
			return asks.Wording{}, err
		}
	}
	return wording, RefuseLongWording(wording.Question, wording.Options)
}

// rewordsQuestion says that the edit writes the question: its wording, its reference or its pictures.
func (e Edit) rewordsQuestion() bool {
	return e.Question != nil || e.Ref != nil || e.Pictures != nil
}

func (a *Asks) heldLegacyRef(ctx context.Context, q store.Queryer, ask asks.Ask) (*model.AskQuestionRef, error) {
	ref := legacyRefFooter(ask.Question)
	if ref == nil {
		return nil, nil
	}
	reader := refs.NewReader(ctx, q, ask.Author, "ask", ask.ID, a.Origins)
	mentions := reader.Mentions(ref.Target)
	if len(mentions) != 1 {
		return nil, nil
	}
	target, ok := refs.TargetOf(mentions[0].Ref)
	if !ok {
		return nil, nil
	}
	held, err := refs.HeldTargets(ctx, q, "ask", ask.ID)
	if err != nil || !slices.Contains(held, target) {
		return nil, err
	}
	return ref, nil
}

func ofAnotherSession(ask asks.Ask, who model.Actor) bool {
	return who.Kind == "session" && !ask.Author.SameAs(who)
}

func (a *Asks) rewordHeld(ctx context.Context, tx store.Tx, ledger *docs.Ledger, lock store.OwnerLock, ask asks.Ask, edit Edit, who model.Actor) (asks.Ask, *model.Event, error) {
	wording, err := a.rewording(ctx, tx, ask, edit)
	if err != nil {
		return asks.Ask{}, nil, err
	}
	if ask.BlockID != nil {
		if ask.BlockArtifactID == nil {
			return asks.Ask{}, nil, fmt.Errorf("ask %q has block id without block artifact", ask.ID)
		}
		var read *model.EditPrecondition
		if edit.Deletes != nil {
			read = &model.EditPrecondition{DeleteCount: edit.Deletes}
		}
		stored, err := a.Docs.SetAskBlockText(ctx, *ask.BlockArtifactID, *ask.BlockID, docs.AskBlockEdit{
			Question: edit.Question, Options: edit.Options, Multiple: edit.Multiple, Urgency: edit.Urgency,
			QuestionMarkdown: edit.QuestionMarkdown,
		}, who, read)
		if err != nil {
			return asks.Ask{}, nil, err
		}
		wording.Question, wording.Multiple, wording.Urgency = stored.Question, stored.Multiple, stored.Urgency
		wording.Options = stored.Options
		if stored.SeveralOptionLists {
			wording.Options = ask.Options
		}
	}
	written, event, err := asks.Reword(ctx, ledger.Asks, lock, ask.ID, wording, who)
	if err != nil {
		return asks.Ask{}, nil, err
	}
	appended, err := a.appendAskEvent(ledger, event)
	return written, appended, err
}

func (e Edit) of(ask asks.Ask) asks.Wording {
	wording := asks.Wording{Question: ask.Question, QuestionRef: ask.QuestionRef, Options: ask.Options, Multiple: ask.Multiple, Urgency: ask.Urgency, Rewrite: e.Rewrite}
	if e.rewordsQuestion() {
		question, ref := questionWithoutRef(ask.Question, ask.QuestionRef), ""
		if ask.QuestionRef != nil {
			ref = ask.QuestionRef.Target
		}
		if e.Ref != nil {
			ref = *e.Ref
		}
		switch {
		case ask.BlockID != nil:
			if e.Question != nil {
				question = *e.Question
			}
			wording.Question, wording.QuestionRef = QuestionWithRef(question, ref)
		case e.Pictures != nil:
			// The supplied pictures replace the trailing ones; new wording is kept as written.
			if e.Question != nil {
				question = *e.Question
			} else {
				question, _ = splitQuestionPictures(question)
			}
			question, wording.QuestionRef = QuestionWithRef(question, ref)
			wording.Question = withPictures(question, *e.Pictures)
		default:
			if e.Question != nil {
				_, pictures := splitQuestionPictures(ask.Question)
				question = keepQuestionPictures(*e.Question, pictures)
			}
			wording.Question, wording.QuestionRef = questionWithRefBeforePictures(question, ref)
		}
		if ask.BlockID == nil && ref == "" {
			wording.QuestionRef = &model.AskQuestionRef{}
		}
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
