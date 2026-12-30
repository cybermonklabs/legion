package asks

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// Wording is the words of an ask as an edit leaves them.
type Wording struct {
	QuestionRef *model.AskQuestionRef
	Question    string
	Options     []model.AskOption
	Multiple    bool
	Urgency     string

	// Rewrite is the model's rewording that the edit takes over. Its event tells nobody.
	Rewrite *model.AskRewriteEdit

	// Settled says that a settlement writes the words of the ask's block. The block index does
	// not hold that block yet, so the ask's own block says that a document holds its links. The
	// event names no opening event, and the ask's node is not marked as changed for a run.
	Settled bool
}

// Reword sets the words of an open ask.
func Reword(ctx context.Context, u *Unsent, lock store.OwnerLock, id string, wording Wording, who model.Actor) (Ask, *Event, error) {
	current, err := u.take(ctx, lock, id, !wording.Settled)
	if err != nil {
		return Ask{}, nil, err
	}
	editedAt, err := u.writes.Now(ctx)
	if err != nil {
		return Ask{}, nil, err
	}
	options, err := json.Marshal(wording.Options)
	if err != nil {
		return Ask{}, nil, fmt.Errorf("encode an ask's options: %w", err)
	}
	previous := model.NewAskEditPrevious(current.ask)
	next := current
	next.ask.QuestionRef = wording.QuestionRef
	next.ask.Question, next.ask.Options = wording.Question, wording.Options
	next.ask.Multiple, next.ask.Urgency = wording.Multiple, wording.Urgency
	next.ask.EditedAt = timestamp(&editedAt)
	if err := u.queueOpen(ctx, "reword", id, `
		update asks set question = $2, options = $3, multiple = $4, urgency = $5, edited_at = $6
		where id = $1 and state = 'open'
	`, wording.Question, options, wording.Multiple, wording.Urgency, editedAt); err != nil {
		return Ask{}, nil, err
	}
	if wording.QuestionRef != current.ask.QuestionRef {
		if err := u.queue(ctx, func(b *store.WriteBatch) error {
			queueQuestionRef(b, id, wording.QuestionRef)
			return nil
		}); err != nil {
			return Ask{}, nil, err
		}
	}
	inBlock := current.blockHeld
	if wording.Settled {
		inBlock = next.ask.BlockID != nil
	}
	changes, err := u.queueText(ctx, next.ask, &previous.Question, inBlock, editedAt)
	if err != nil {
		return Ask{}, nil, fmt.Errorf("index the reworded ask %s: %w", id, err)
	}
	ask := next.bare()
	var node graphstore.Uncaused
	if !wording.Settled {
		ask = next.whole()
		if node, err = u.planWordsForRun(ctx, previous, ask, who, editedAt); err != nil {
			return Ask{}, nil, err
		}
	}
	payload := model.NewAskEditEventPayload(ask, previous, who, changes, current.scope)
	if wording.Rewrite != nil {
		payload.Rewrite, payload.Quiet = wording.Rewrite, true
	}
	u.change(next)
	return ask, u.handOut(ask, "ask.edited", who, payload, Event{stamps: true, facts: []*graphstore.Uncaused{&node}}), nil
}

func (u *Unsent) planWordsForRun(ctx context.Context, previous model.AskEditPrevious, ask Ask, who model.Actor, at time.Time) (graphstore.Uncaused, error) {
	if !wordsChanged(previous, ask) {
		return graphstore.Uncaused{}, nil
	}
	node, err := graphstore.PlanChangedForRun(ctx, at, who, func() (graphstore.Node, error) {
		project, parties, err := graphstore.ScopeOf(ctx, u.writes.Tx(), ask.IssueKey, ask.ArtifactID)
		if err != nil {
			return graphstore.Node{}, err
		}
		return graphstore.AskNode(ask.ID, project, parties, ask.Author, ask.CreatedAt), nil
	})
	if err != nil {
		return graphstore.Uncaused{}, err
	}
	return node, u.queue(ctx, func(b *store.WriteBatch) error {
		graphstore.QueueNodes(b, node)
		return nil
	})
}

func wordsChanged(previous model.AskEditPrevious, ask Ask) bool {
	return previous.Question != ask.Question || !slices.EqualFunc(previous.Options, ask.Options, func(was, now model.AskOption) bool {
		return was.Label == now.Label && was.Description == now.Description
	})
}

func queueQuestionRef(b *store.WriteBatch, askID string, ref *model.AskQuestionRef) {
	if ref == nil {
		b.Queue("clear ask reference "+askID, `delete from ask_question_refs where ask_id = $1`, askID)
		return
	}
	b.Queue("save ask reference "+askID, `
		insert into ask_question_refs (ask_id, target, footer_at) values ($1, $2, $3)
		on conflict (ask_id) do update set target = excluded.target, footer_at = excluded.footer_at
	`, askID, ref.Target, ref.FooterAt)
}

func (u *Unsent) queueOpen(ctx context.Context, what, id, sql string, args ...any) error {
	return u.queue(ctx, func(b *store.WriteBatch) error {
		b.Queue(what+" ask "+id, sql, append([]any{id}, args...)...).Exec(func(tag pgconn.CommandTag) error {
			if tag.RowsAffected() != 1 {
				return fmt.Errorf("%s ask %s: %w", what, id, errStateMoved)
			}
			return nil
		})
		return nil
	})
}
