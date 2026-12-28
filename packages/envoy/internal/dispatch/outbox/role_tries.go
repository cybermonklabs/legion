//envoyboundary:allow import github.com/sjawhar/envoy/internal/bus dispatch://INFRA-7349
//envoyboundary:allow import github.com/sjawhar/envoy/internal/roles dispatch://INFRA-7347
package outbox

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/rolesend"
	"github.com/sjawhar/envoy/internal/roles"
)

// roleTry is a try of an event's copy for a role that ended without an outcome. reason is what
// last_try_reason keeps of it, empty where Envoy gave none. ago is how long before the record it left.
type roleTry struct {
	reason string
	ago    time.Duration
}

// failedTry is what err, the end of f's send, says of that try, or nil where nothing was tried: the
// hold's deadline kept the send back, the copy was past its limit, or it waited for its turn, for a
// controller or for a holder that does not answer. A holder that could not be read was tried.
//
// Its reason is rolesend.MaybeStored where a session may have the copy all the same. At the role
// service that is every lost answer, since the answer alone tells a forward from a keep. The outbox's
// own keep goes to the role's kept lane, which no session reads, so only its forward leaves a doubt,
// and so does the forward that hands a kept copy over.
func (f *roleForward) failedTry(err error) *roleTry {
	cut := errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)
	lost := &roleTry{reason: rolesend.MaybeStored}
	switch {
	case errors.Is(err, bus.ErrWindowDeadline), errors.Is(err, errNoRunningController), errors.Is(err, errKeepHeldBack),
		errors.Is(err, errPastRoleLimit):
		return nil
	case f.err != nil:
		if f.heldState != heldStateUnresolved && f.heldState != heldStateUndated {
			return nil
		}
		return &roleTry{reason: f.err.Error()}
	case f.service != nil:
		answered := f.service.answered.Load()
		switch {
		case answered == nil && !cut:
			return &roleTry{reason: err.Error()}
		case answered == nil, answered.Outcome == rolesend.Delivered, answered.Outcome == rolesend.Stored:
			return lost
		case answered.Outcome == rolesend.NotSent:
			return nil
		}
		return &roleTry{reason: answered.Reason}
	case errors.Is(err, errHandoverProbeFailed):
		return lost
	case f.keptFor == "" && (cut || errors.Is(err, bus.ErrNotAcknowledged) || errors.Is(err, roles.ErrForwardStoredTooLate) ||
		errors.Is(err, bus.ErrUnavailable) && !errors.Is(err, bus.ErrReconnecting)):
		return lost
	}
	return &roleTry{reason: err.Error()}
}

// roleTries is the rows of event_recipients that the batch's tries of event's copies for roles write.
func (d Deps) roleTries(event *batchEvent) []eventRecipient {
	var rows []eventRecipient
	for _, send := range event.sends {
		if send.triedAt.IsZero() || send.state != failed && send.state != lost {
			continue
		}
		try := send.dest.forward.failedTry(send.err)
		if try == nil {
			continue
		}
		try.ago = d.now().Sub(send.triedAt)
		rows = append(rows, eventRecipient{
			Kind: model.RecipientKindRole, Addressee: send.dest.role, Reason: send.dest.reason, Place: event.placeOf(send.dest), try: try,
		})
	}
	return rows
}

func (e *batchEvent) placeOf(dest destination) int {
	for index, listed := range e.destinationsOf {
		if listed.subject == dest.subject {
			return index + 1
		}
	}
	return 0
}

// errPastRoleLimit ends an event's copy for a role in place of a send: the stream drops a repeat for
// model.RoleEventMaxTryAge, so a later send could show the event twice.
var errPastRoleLimit = fmt.Errorf("not sent again: its first try was %d hours ago or more", model.RoleEventMaxTryAge/time.Hour)

// pastRoleLimit is whether a copy first tried triedFor seconds ago when it was read, on the database's
// clock, has reached its limit now that since has passed.
func pastRoleLimit(triedFor float64, since time.Duration) bool {
	return time.Duration(triedFor*float64(time.Second))+since >= model.RoleEventMaxTryAge
}

func (e *batchEvent) pastRoleLimit(role string, now time.Time) bool {
	triedFor, tried := e.roleTriedFor[role]
	return tried && e.event.Type != model.ControllerFeedEventType && pastRoleLimit(triedFor, now.Sub(e.readAt))
}

// roleTriedForSQL reads by role how many seconds ago each copy of the event e was first tried. The
// outbox's own rows count, which eventRecipientsSQL leaves out.
const roleTriedForSQL = `(select jsonb_object_agg(r.addressee, extract(epoch from now() - r.first_tried_at))
	        from event_recipients r
	        where r.event_id = e.id and r.addressee_kind = '` + model.RecipientKindRole + `' and r.first_tried_at is not null)`

// roleRowSQL joins the event_recipients row r of the event $1 and the role $2 to one row, all null where
// the event has none.
const roleRowSQL = `(values (true)) one
			left join event_recipients r on r.event_id = $1 and r.addressee_kind = '` + model.RecipientKindRole + `'
			  and md5(r.addressee) = md5($2) and r.addressee = $2`

// readRoleTries reads what is recorded of the tries of an event's copy that was never kept. first is
// zero where an older build may have tried it, and the moment of tx where no try before this end failed.
func readRoleTries(ctx context.Context, tx pgx.Tx, eventID int64, role string) (first time.Time, doubt bool, reason string, err error) {
	var tried pgtype.Timestamptz
	err = tx.QueryRow(ctx, `
		select case when not r.first_try_unknown then coalesce(r.first_tried_at, now()) end, coalesce(r.last_try_reason, '')
		from `+roleRowSQL, eventID, role).Scan(&tried, &reason)
	return tried.Time, reason == rolesend.MaybeStored, reason, err
}
