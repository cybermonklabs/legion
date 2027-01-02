package asks

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/asks/rows"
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
		update asks set question = $2, options = $3, multiple = $4, urgency = $5, edited_at = $6,
			attached_ref = $7, attached_ref_at = $8, attached_pictures = $9, attached_pictures_at = $10, attached_question_sha256 = $11
		where id = $1 and state = '`+rows.StateOpen+`'
	`, append([]any{wording.Question, options, wording.Multiple, wording.Urgency, editedAt}, attachedColumns(wording.Question, wording.Attachments)...)...); err != nil {
		return Ask{}, nil, err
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

// attachedColumns are the values of the columns attached_ref, attached_ref_at, attached_pictures,
// attached_pictures_at and attached_question_sha256 of asks that record attached for the stored
// question: null in each where attached is nil, as for an ask written before the record, and an empty
// reference or no picture line where the author attached none.
func attachedColumns(question string, attached *model.AskAttachments) []any {
	if attached == nil {
		return []any{nil, nil, nil, nil, nil}
	}
	pictures := attached.Pictures
	if pictures == nil {
		pictures = []string{}
	}
	return []any{attached.Ref, attached.FooterAt, pictures, attached.PicturesAt, QuestionSHA256(question)}
}

// QuestionSHA256 is the SHA-256, in hex, of a question's UTF-8 bytes, as the column
// attached_question_sha256 of asks holds it for the question that its record was written for. SQL gives
// the same text as encode(sha256(convert_to(question, 'UTF8')), 'hex').
func QuestionSHA256(question string) string {
	sum := sha256.Sum256([]byte(question))
	return hex.EncodeToString(sum[:])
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
