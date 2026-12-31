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
	Attachments *model.AskAttachments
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
	previous := current.ask.Previous()
	next := current
	next.ask.Attachments = wording.Attachments
	next.ask.Question, next.ask.Options = wording.Question, wording.Options
	next.ask.Multiple, next.ask.Urgency = wording.Multiple, wording.Urgency
	next.ask.EditedAt = timestamp(&editedAt)
	if err := u.queueOpen(ctx, "reword", id, `
		update asks set question = $2, options = $3, multiple = $4, urgency = $5, edited_at = $6
		where id = $1 and state = 'open'
	`, wording.Question, options, wording.Multiple, wording.Urgency, editedAt); err != nil {
		return Ask{}, nil, err
	}
	if !sameAttachments(wording.Attachments, current.ask.Attachments) {
		if err := u.queue(ctx, func(b *store.WriteBatch) error {
			queueAttachments(b, id, wording.Attachments)
			return nil
		}); err != nil {
			return Ask{}, nil, err
		}
	}
	inBlock := current.blockHeld
	if wording.Settled {
		inBlock = next.ask.BlockID != nil
	}
	changes, index, err := u.planText(ctx, next.ask, &previous.Question, inBlock, editedAt)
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
	payload := model.NewAskEditEventPayload(ask.Wire(), previous, who, changes, current.scope)
	if wording.Rewrite != nil {
		payload.Rewrite, payload.Quiet = wording.Rewrite, true
	}
	u.change(next)
	return ask, handOut(u, ask, model.AskEdited, who, payload, Event{stamps: true, facts: []*graphstore.Uncaused{&node}, index: index}), nil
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

// sameAttachments says that two records of an ask's attachments hold the same.
func sameAttachments(a, b *model.AskAttachments) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.Ref == b.Ref && sameOffset(a.FooterAt, b.FooterAt) && slices.Equal(a.Pictures, b.Pictures) &&
		sameOffset(a.PicturesAt, b.PicturesAt)
}

func sameOffset(a, b *int) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

// queueAttachments writes the record of an ask's attachments, or removes it where attached is nil.
func queueAttachments(b *store.WriteBatch, askID string, attached *model.AskAttachments) {
	if attached == nil {
		b.Queue("clear ask attachments "+askID, `delete from ask_attachments where ask_id = $1`, askID)
		return
	}
	pictures := attached.Pictures
	if pictures == nil {
		pictures = []string{}
	}
	b.Queue("save ask attachments "+askID, `
		insert into ask_attachments (ask_id, ref, footer_at, pictures, pictures_at) values ($1, $2, $3, $4, $5)
		on conflict (ask_id) do update set ref = excluded.ref, footer_at = excluded.footer_at,
			pictures = excluded.pictures, pictures_at = excluded.pictures_at
	`, askID, attached.Ref, attached.FooterAt, pictures, attached.PicturesAt)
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
