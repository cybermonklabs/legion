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
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/rolesend"
	"github.com/sjawhar/envoy/internal/dispatch/subjectnames"
	"github.com/sjawhar/envoy/internal/roles"
)

type roleTry struct {
	reason string
	ago    time.Duration
}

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

var errPastRoleLimit = fmt.Errorf("not sent again: its first try was %d hours ago or more", model.RoleEventMaxTryAge/time.Hour)

func pastRoleLimit(triedFor float64, since time.Duration) bool {
	return time.Duration(triedFor*float64(time.Second))+since >= model.RoleEventMaxTryAge
}

func (e *batchEvent) pastRoleLimit(role string, now time.Time) bool {
	triedFor := e.roleSends[role].TriedFor
	return triedFor != nil && e.event.Type != model.ControllerFeedEventType && pastRoleLimit(*triedFor, now.Sub(e.readAt))
}

<<<<<<< 5768200522481e16d2de1ea3bcde36e7d777f506
const roleTriedForSQL = `(select jsonb_object_agg(r.addressee, extract(epoch from now() - r.first_tried_at))
	        from event_recipients r
	        where r.event_id = e.id and r.addressee_kind = '` + model.RecipientKindRole + `' and r.first_tried_at is not null)`

// roleRowsSQL is whether r is a row of event_recipients for event and role. It compares the names as
// claims, since a row holds the role as the event's route spells it, and an expiry notice its claim's key.
func roleRowsSQL(event, role string) string {
	claim := func(name string) string {
		return subjectnames.RoleClaimSQL(`'` + contracts.RoleTopicPrefix + `' || ` + name)
	}
	return `r.event_id = ` + event + ` and r.addressee_kind = '` + model.RecipientKindRole + `' and ` + claim("r.addressee") + ` = ` + claim(role)
}

var roleRowSQL = `(values (true)) one
			left join lateral (
				select r.* from event_recipients r where ` + roleRowsSQL("$1", "$2::text") + `
				order by r.addressee = $2::text desc, r.first_tried_at limit 1
			) r on true`
=======
const roleRowSQL = `(values (true)) one
			left join event_recipients r on r.event_id = $1 and r.addressee_kind = '` + model.RecipientKindRole + `'
			  and md5(r.addressee) = md5($2) and r.addressee = $2`
>>>>>>> refs/keep/fen9

func readRoleTries(ctx context.Context, tx pgx.Tx, eventID int64, role string, firstTryUnknown bool) (first time.Time, doubt bool, reason string, err error) {
	var tried pgtype.Timestamptz
	err = tx.QueryRow(ctx, `
		select case when not coalesce(r.first_try_unknown, $3) then coalesce(r.first_tried_at, now()) end, coalesce(r.last_try_reason, '')
		from `+roleRowSQL, eventID, role, firstTryUnknown).Scan(&tried, &reason)
	return tried.Time, reason == rolesend.MaybeStored, reason, err
}
