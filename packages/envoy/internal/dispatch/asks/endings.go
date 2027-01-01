package asks

import (
	"context"
	"fmt"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/writequeue"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// Ending is a way in which the state of an ask changes. The Now functions make the nine there
// are, and each names what comes with it beside the row: whether it writes the ask's links, marks
// them as told by its event, and has that event carry the ask as a route reads it. A settlement
// runs before the block index holds the ask's block, so for its endings the ask's own block says
// that a document holds the links.
type Ending struct {
	from   string
	change Change
	follows
	given  *Given
	named  []string
	beside func(Ask) error
}

// Beside has write queue the caller's own rows about the ask, as the ending leaves it, between
// the ask's row and its links. A row that a person's Inbox locks too goes there.
func (e Ending) Beside(write func(Ask) error) Ending {
	e.beside = write
	return e
}

type follows struct {
	writesLinks  bool
	marksLinks   bool
	routeEvent   bool
	bySettlement bool
	restores     bool
}

// Given names an answer by who gave it and when.
type Given struct {
	User string
	At   time.Time
}

// NowAnswered is the answer to an open ask. named is who the answer's text names.
func NowAnswered(answer model.AskAnswer, who model.Actor, named []string) Ending {
	return Ending{
		from: StateOpen, change: by(Answered(answer), who, answer.At), named: named,
		follows: follows{writesLinks: true, marksLinks: true, routeEvent: true},
	}
}

// NowReanswered replaces the answer that replaced names with another of the same person.
func NowReanswered(answer model.AskAnswer, who model.Actor, named []string, replaced Given) Ending {
	ending := NowAnswered(answer, who, named)
	ending.from, ending.given = StateAnswered, &replaced
	return ending
}

// NowCarried is the approval of an open request that an earlier approval carries over to the
// document's new version.
func NowCarried(answer model.AskAnswer, who model.Actor) Ending {
	return Ending{
		from: StateOpen, change: by(Answered(answer), who, answer.At),
		follows: follows{writesLinks: true, marksLinks: true},
	}
}

// NowResolved closes an open ask without an answer, for its asker or for the person asked.
func NowResolved(resolution model.AskResolution) Ending {
	return closing(resolution, follows{writesLinks: true, marksLinks: true, routeEvent: true})
}

// NowWithdrawn closes an open ask because its issue closed.
func NowWithdrawn(resolution model.AskResolution) Ending {
	return closing(resolution, follows{routeEvent: true})
}

// NowRemoved closes an open ask because its block left the document.
func NowRemoved(resolution model.AskResolution) Ending {
	return closing(resolution, follows{bySettlement: true})
}

// NowLeftResolved leaves a withdrawn approval request closed at the reopen of its issue, for the
// reason that the resolution gives.
func NowLeftResolved(resolution model.AskResolution) Ending {
	ending := closing(resolution, follows{routeEvent: true})
	ending.from = StateResolved
	return ending
}

func closing(resolution model.AskResolution, with follows) Ending {
	return Ending{
		from: StateOpen, change: by(Resolved(resolution), resolution.Actor, resolution.At), follows: with,
	}
}

// NowReopened opens a withdrawn ask again because its issue opened again.
func NowReopened(who model.Actor, at time.Time) Ending {
	return Ending{
		from: StateResolved, change: by(Reopened(), who, at),
		follows: follows{writesLinks: true, marksLinks: true, routeEvent: true},
	}
}

// NowAnswerWithdrawn reopens an ask when the answer that given names still stands.
func NowAnswerWithdrawn(who model.Actor, at time.Time, given Given) Ending {
	ending := NowReopened(who, at)
	ending.from, ending.given = StateAnswered, &given
	return ending
}

// RepeatsWithdrawal checks the latest answer or answer withdrawal of an open ask under its owner's lock.
func RepeatsWithdrawal(ctx context.Context, q store.Queryer, askID string, who model.Actor, at time.Time) (bool, error) {
	var withdrawnAt *time.Time
	err := q.QueryRow(ctx, `
		select (
			select case when type = 'ask.opened' and actor->>'kind' = 'user' and actor->>'id' = $2
			       then (payload->'withdrawn_answer'->>'at')::timestamptz end
			from events
			where type in ('ask.opened', 'ask.answered')
			  and created_at is not null and payload->>'id' = $1
			  and (type = 'ask.answered' or payload ? 'withdrawn_answer')
			order by id desc limit 1
		)
	`, askID, model.CanonicalLogin(who.ID)).Scan(&withdrawnAt)
	return withdrawnAt != nil && withdrawnAt.Equal(at), err
}

// NowRestored returns an ask to the state it had before its block left the document, because the
// block came back.
func NowRestored(who model.Actor, at time.Time) Ending {
	return Ending{
		from: StateResolved, change: by(Change{}, who, at),
		follows: follows{writesLinks: true, bySettlement: true, restores: true},
	}
}

func by(change Change, who model.Actor, at time.Time) Change {
	change.Who, change.At = who, at
	return change
}

// Settle changes the state of an ask. It fails with errStateMoved where the ask is not in the
// state that the ending comes from.
func Settle(ctx context.Context, u *Unsent, lock store.OwnerLock, id string, ending Ending) (Ask, *Event, error) {
	opening := u.isOpening(id)
	current, err := u.take(ctx, lock, id, ending.routeEvent && !opening)
	if err != nil {
		return Ask{}, nil, err
	}
	if current.ask.State != ending.from {
		return Ask{}, nil, fmt.Errorf("settle ask %s from %s: it is %s: %w", id, ending.from, current.ask.State, errStateMoved)
	}
	previous := current.ask.Answer
	if ending.given != nil && (previous == nil || !previous.At.Equal(ending.given.At) ||
		model.CanonicalLogin(previous.User) != model.CanonicalLogin(ending.given.User)) {
		return Ask{}, nil, fmt.Errorf("replace the answer of ask %s: another answer stands there: %w", id, errStateMoved)
	}
	if ending.restores {
		if ending, err = u.restoring(ctx, id, ending); err != nil {
			return Ask{}, nil, err
		}
	}
	var held graphstore.Uncaused
	ending.change.From, ending.change.Held = ending.from, &held
	settled, err := u.planSettle(ctx, id, ending.change)
	if err != nil {
		return Ask{}, nil, err
	}
	if err := u.queue(ctx, settled.queue); err != nil {
		return Ask{}, nil, err
	}
	next := current
	next.ask.State, next.ask.Answer, next.ask.Resolution = settled.Ask.State, settled.Ask.Answer, settled.Ask.Resolution
	next.followed = current.followed || next.ask.Approval != nil && next.ask.State == StateAnswered
	if ending.beside != nil {
		if err := ending.beside(next.ask); err != nil {
			return Ask{}, nil, err
		}
	}
	var changes model.ReferenceChanges
	var index writequeue.Step
	if ending.writesLinks {
		at := refs.AskPartsAt(next.ask.Wire())
		if next.ask.State == StateOpen && ending.routeEvent {
			at = ending.change.At
		}
		inBlock := current.blockHeld
		if ending.bySettlement {
			inBlock = next.ask.BlockID != nil
		}
		if changes, index, err = u.planAnswer(ctx, next.ask, inBlock, at); err != nil {
			return Ask{}, nil, err
		}
	}
	var answerer []string
	if answer := ending.change.Answer; answer != nil {
		answerer = append(answerer, model.CanonicalLogin(answer.User))
	}
	withdrawing := ending.given != nil && ending.change.State == StateOpen
	if withdrawing {
		answerer = append(answerer, model.CanonicalLogin(previous.User))
	}
	u.change(next)
	ask := next.bare()
	if ending.routeEvent {
		ask = next.whole()
	}
	payload := model.NewAskEventPayload(ask.Wire(), changes, current.scope)
	payload.Restored = ending.restores
	event := Event{
		logins: events.ThreadLoginsOf(id, answerer...), stamps: ending.marksLinks, facts: []*graphstore.Uncaused{&held}, index: index,
		namesOpening: ending.routeEvent && opening,
	}
	switch ending.change.State {
	case StateAnswered:
		answered := model.AskAnsweredEventPayload{AskEventPayload: payload, NamedTargets: ending.named}
		if ending.given != nil {
			answered.PreviousAnswer = previous
		}
		return ask, handOut(u, ask, model.AskAnswered, ending.change.Who, answered, event), nil
	case StateResolved:
		return ask, handOut(u, ask, model.AskResolved, ending.change.Who, payload, event), nil
	default:
		opened := model.AskOpenedEventPayload{AskEventPayload: payload}
		if withdrawing {
			opened.WithdrawnAnswer = previous
		}
		return ask, handOut(u, ask, model.AskOpened, ending.change.Who, opened, event), nil
	}
}

func (u *Unsent) restoring(ctx context.Context, id string, ending Ending) (Ending, error) {
	state, answer, err := BeforeRemovalUnchecked(ctx, u.writes.Tx(), id)
	if err != nil {
		return Ending{}, err
	}
	ending.change = by(restored(state, answer), ending.change.Who, ending.change.At)
	ending.marksLinks = state == StateOpen
	return ending, nil
}

// BeforeRemovalUnchecked reads the state and the answer that the ask had before a removal of its block,
// from its last event before it: open or answered.
func BeforeRemovalUnchecked(ctx context.Context, q store.Queryer, id string) (string, *model.AskAnswer, error) {
	var event model.Event
	var payload []byte
	if err := q.QueryRow(ctx, `
		select id, type, payload from events
		where type in ('ask.opened', 'ask.edited', 'ask.answered') and payload->>'id' = $1
		order by id desc limit 1
	`, id).Scan(&event.ID, &event.Type, &payload); err != nil {
		return "", nil, fmt.Errorf("load ask state before retraction: %w", err)
	}
	var err error
	if event.Payload, err = model.DecodeEventPayload(event.Type, payload); err != nil {
		return "", nil, fmt.Errorf("decode the state of ask %s before its retraction, event %d (%s): %w", id, event.ID, event.Type, err)
	}
	prior, _ := model.AskOf(event)
	if prior.State != StateOpen && prior.State != StateAnswered {
		return "", nil, fmt.Errorf("ask %q state before retraction is %q", id, prior.State)
	}
	return prior.State, prior.Answer, nil
}

// SettlementRetractionReason begins the reason of a retraction that a document's settlement writes,
// for a question whose block left the document.
const SettlementRetractionReason = "removed from the document in version"

// Resolution is a resolution of the kind, with the words that Dispatch adds to a decline.
func Resolution(kind, reason string, who model.Actor, at time.Time) model.AskResolution {
	resolution := model.AskResolution{Kind: kind, Reason: reason, Actor: who, At: at.UTC()}
	if kind == model.AskResolutionDeclined {
		resolution.DispatchWords = model.DeclineDispatchWords
	}
	return resolution
}
