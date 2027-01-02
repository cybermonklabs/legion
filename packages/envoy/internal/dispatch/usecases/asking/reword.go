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
	Ref      *string
	// Pictures, where not nil, are the picture lines that the ask attaches from now on, in order; an
	// empty list attaches none.
	Pictures *[]string
	Options  *[]model.AskOption
	Multiple *bool
	Urgency  *string
	// QuestionMarkdown says that the block of the ask takes the question as Markdown.
	QuestionMarkdown bool
	// Deletes is the count of deletes of the block's document that the editor read, or nil.
	Deletes       *int64
	WordsRevision *string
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
		if err := RefuseEdit(current.Ask, edit, editor); err != nil {
			return err
		}
		if edit.WordsRevision != nil {
			if err := refs.RefuseChangedWords(joined, tx, refs.ItemAsk, askID, *edit.WordsRevision); err != nil {
				return err
			}
		}
		reworded, event, err = a.rewordHeld(joined, tx, ledger, lock, current.Ask, edit, editor.of(current.Ask))
		return err
	})
	if err != nil {
		return Reworded{}, err
	}
	reworded.Events, reworded.CommittedAt = stored([]*model.Event{event}), committed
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
	case ask.BlockID != nil && edit.Ref != nil:
		return apicode.RefuseInput("ref", apicode.AskBlockText, "edit the :::ask block to change its references")
	case ask.BlockID != nil && edit.Pictures != nil:
		return apicode.RefuseInput("pictures", apicode.AskBlockText, "edit the :::ask block to change its pictures")
	}
	return nil
}

func (a *Asks) rewording(ctx context.Context, q store.Queryer, ask asks.Ask, edit Edit) (asks.Wording, error) {
	if ask.BlockID == nil && ask.Attachments == nil && edit.rewordsQuestion() {
		ref, err := a.heldLegacyRef(ctx, q, ask)
		if err != nil {
			return asks.Wording{}, err
		}
		ask.Attachments = legacyAttachments(ask.Question, ref)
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

// heldLegacyRef is the reference footer of an ask without a record of its attachments, where the ask
// holds an edge to the record that the footer names, or nil.
func (a *Asks) heldLegacyRef(ctx context.Context, q store.Queryer, ask asks.Ask) (*model.AskAttachments, error) {
	ref := legacyRefFooter(ask.Question)
	if ref == nil {
		return nil, nil
	}
	reader := refs.NewReader(ctx, q, ask.Author, "ask", ask.ID, a.Origins)
	mentions := reader.Mentions(ref.Ref)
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

func (a *Asks) rewordHeld(ctx context.Context, tx store.Tx, ledger *docs.Ledger, lock store.OwnerLock, ask asks.Ask, edit Edit, who model.Actor) (Reworded, *model.Event, error) {
	wording, err := a.rewording(ctx, tx, ask, edit)
	if err != nil {
		return Reworded{}, nil, err
	}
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
				record.Original = &model.TextWording{
					Body: stored.Rewrite.Original, Options: ask.Options, Multiple: ask.Multiple,
				}
			}
			wording.Rewrite = &record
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
	return Reworded{Written: Written{Ask: written}, Previous: ask.Previous(), Original: original}, appended, err
}

// of is the words that the edit leaves the ask with. Where it writes the question of an ask outside
// a block, it takes back what Dispatch added to the stored question for the ask's attachments, puts
// the wording, reference and pictures that the edit sends in place of the stored ones, and renders the
// question again (RenderQuestion). The ask holds a record of its attachments by then (rewording).
func (e Edit) of(ask asks.Ask) asks.Wording {
	wording := asks.Wording{Question: ask.Question, Attachments: ask.Attachments, Options: ask.Options, Multiple: ask.Multiple, Urgency: ask.Urgency, Rewrite: e.Rewrite}
	switch {
	case !e.rewordsQuestion():
	case ask.BlockID != nil:
		// The block holds the words of its ask, and Dispatch adds nothing to them.
		wording.Attachments = nil
		if e.Question != nil {
			wording.Question = *e.Question
		}
	default:
		attached := ask.Attachments
		if attached == nil {
			attached = &model.AskAttachments{}
		}
		question, ref, pictures := wordingOf(ask.Question, attached), attached.Ref, attached.Pictures
		if e.Question != nil {
			question = *e.Question
		}
		if e.Ref != nil {
			ref = *e.Ref
		}
		if e.Pictures != nil {
			pictures = *e.Pictures
		}
		wording.Question, wording.Attachments = RenderQuestion(question, ref, pictures)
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
