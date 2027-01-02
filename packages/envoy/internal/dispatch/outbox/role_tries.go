package outbox

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/rolesend"
	"github.com/sjawhar/envoy/roleresolution"
)

type roleTry struct {
	reason string
	ago    time.Duration
}

func (f *roleForward) failedTry(err error) *roleTry {
	cut := errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, bus.ErrWindowStopped)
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
	case errors.Is(err, errHandoverProbeFailed), errors.Is(err, errHandoverCut) && cut:
		return lost
	case f.keptFor == "" && busHandedOff(err) && (cut || errors.Is(err, bus.ErrNotAcknowledged) ||
		errors.Is(err, roleresolution.ErrForwardStoredTooLate) || errors.Is(err, bus.ErrUnavailable)):
		return lost
	}
	return &roleTry{reason: err.Error()}
}

// roleTry is the try that a role's send made, by its state, and nil where the role got nothing that could count as
// one: a send that the batch left unmade, or one that only waited.
func (s *chainSend) roleTry(now time.Time) *roleTry {
	if s.triedAt.IsZero() {
		return nil
	}
	var try *roleTry
	switch s.state {
	case reached:
		try = &roleTry{}
	case failed, lost, refused:
		try = s.dest.forward.failedTry(s.err)
	}
	if try != nil {
		try.ago = now.Sub(s.triedAt)
	}
	return try
}

// roleTries is the row of each copy for a role that the batch tried, with its try, and of each that it opened a try
// for and did not try, with none: the record takes that opening back. A row of a copy the batch forwarded to the
// role's holder, and that reached it, names that session too (reachedHolder).
func (d Deps) roleTries(event *batchEvent) []eventRecipient {
	reachedWhileHeldAlone := event.reachedWhileHeldAlone()
	var rows []eventRecipient
	for _, send := range event.sends {
		try := send.roleTry(d.now())
		if try == nil && !send.tryOpened {
			continue
		}
		rows = append(rows, eventRecipient{
			Kind: model.RecipientKindRole, Addressee: send.dest.role, Reason: send.dest.reason, Place: event.placeOf(send.dest),
			WhileHeld: reachedWhileHeldAlone(send.dest), try: try, holder: send.reachedHolder(),
		})
	}
	return rows
}

// reachedHolder is the session that a role's send reached: the role service's answer names it where the send went
// through the service, and otherwise it is the holder the forward was sent to. It is empty for a send that did not
// reach its role, a keep, which reaches no session, a skip, which sends nothing, and a service's answer that names no
// session. A take-back of an answer reaches this session whoever holds the role by then (recipients.AnswerReached).
func (s *chainSend) reachedHolder() string {
	forward := s.dest.forward
	if s.state != reached || forward == nil || forward.keptFor != "" || forward.skip != "" {
		return ""
	}
	if forward.service != nil {
		if answered := forward.service.answered.Load(); answered != nil {
			return answered.Holder
		}
		return ""
	}
	return forward.holder
}

// opensTry is whether a send of the batch is going to try its role's copy, as far as the batch knows before its sends.
func (s *chainSend) opensTry(now time.Time) bool {
	forward := s.dest.forward
	return forward != nil && forward.skip == "" && forward.err == nil && s.dest.unjudged == nil &&
		!s.event.pastRoleLimit(s.dest.role, now)
}

// openRoleTries writes, before the batch sends anything, when its try of each copy for a role begins: as the copy's
// first try, where it has none, and as its open try. A process that stops between a send and the batch's record leaves
// the open try, and nobody knows then whether the role got the copy. So every read of it counts it as a doubt, and the
// next opening keeps that doubt. openedAt is the time that it wrote, by which the record closes these tries and no later
// holder's. It is nil for a batch that tries no role, which writes nothing. mine is whether this turn still has the
// publisher hold: a batch without it opens no try and may send nothing.
func openRoleTries(ctx context.Context, deps Deps, holder uuid.UUID, events []*batchEvent) (openedAt *time.Time, mine bool, err error) {
	var ids, places []int64
	var roles, reasons []string
	var follows, unknown []bool
	var opened []*chainSend
	for _, event := range events {
		for _, send := range event.sends {
			if !send.opensTry(deps.now()) {
				continue
			}
			opened = append(opened, send)
			ids, places = append(ids, event.event.ID), append(places, int64(event.placeOf(send.dest)))
			roles, reasons = append(roles, send.dest.role), append(reasons, send.dest.reason)
			follows, unknown = append(follows, send.dest.followsThread), append(unknown, event.earlierTrace)
		}
	}
	if len(opened) == 0 || ctx.Err() != nil {
		return nil, true, nil
	}
	opening, cancel := context.WithTimeout(context.WithoutCancel(ctx), claimTimeout)
	defer cancel()
	var at time.Time
	err = deps.lanes.statement(func() error {
		return deps.Store.Pool.QueryRow(opening, `
			with hold as (
				select exists (
					select 1 from duty_holds where name = $1 and holder = $2 and token_write = $3 and expires_at > now()
				) as mine
			), opened as (
				insert into event_recipients as held (event_id, addressee_kind, addressee, reason, place, person_words, at_commit, event_at,
					follows_thread, first_try_unknown, first_tried_at, open_try_at)
				select e.id, '`+model.RecipientKindRole+`', r.addressee, r.reason, r.place, `+model.PersonWordsSQL("e")+`, false, e.created_at,
				       r.follows_thread, r.first_try_unknown, now(), now()
				from unnest($4::bigint[], $5::text[], $6::text[], $7::bigint[], $8::boolean[], $9::boolean[])
					as r(id, addressee, reason, place, follows_thread, first_try_unknown)
				join events e on e.id = r.id
				where (select mine from hold)
				order by r.id, r.addressee
				on conflict (event_id, addressee_kind, md5(addressee)) do update set
					first_tried_at = coalesce(held.first_tried_at, excluded.first_tried_at),
					last_try_reason = case when held.open_try_at is null then held.last_try_reason else $10 end,
					open_try_at = excluded.open_try_at
			)
			select mine, now() from hold
		`, publisherHold, holder, deps.take, ids, roles, reasons, places, follows, unknown, rolesend.MaybeStored).Scan(&mine, &at)
	})
	if err != nil {
		return nil, false, fmt.Errorf("open the batch's tries for its roles: %w", err)
	}
	for _, send := range opened {
		send.tryOpened = mine
	}
	return &at, mine, nil
}

// closeMissedRoleTries closes the tries that an unrecorded batch opened and that certainly gave their role nothing, and
// takes the first try back where there was no try at all. It names its own opening and nothing of the event, so it is
// written whoever has the publisher hold.
func closeMissedRoleTries(ctx context.Context, deps Deps, events []*batchEvent) error {
	var ids []int64
	var roles []string
	var tried []bool
	for _, event := range events {
		for _, send := range event.sends {
			try := send.roleTry(deps.now())
			if !send.tryOpened || send.state == reached || try != nil && try.reason == rolesend.MaybeStored {
				continue
			}
			ids, roles, tried = append(ids, event.event.ID), append(roles, send.dest.role), append(tried, try != nil)
		}
	}
	if len(ids) == 0 {
		return nil
	}
	return deps.lanes.statement(func() error {
		_, err := deps.Store.Pool.Exec(ctx, `
			with missed as (
				select r.event_id, r.addressee, t.tried
				from unnest($1::bigint[], $2::text[], $3::boolean[]) as t(event_id, addressee, tried)
				join event_recipients r on r.event_id = t.event_id and r.addressee_kind = '`+model.RecipientKindRole+`'
				  and md5(r.addressee) = md5(t.addressee) and r.addressee = t.addressee
				where r.open_try_at = $4
				order by r.event_id, r.addressee
				for no key update of r
			)
			update event_recipients r
			set open_try_at = null, first_tried_at = case when missed.tried then r.first_tried_at else nullif(r.first_tried_at, $4) end
			from missed
			where r.event_id = missed.event_id and r.addressee_kind = '`+model.RecipientKindRole+`'
			  and md5(r.addressee) = md5(missed.addressee) and r.addressee = missed.addressee
		`, ids, roles, tried, deps.triesOpenedAt)
		return err
	})
}

func (e *batchEvent) placeOf(dest destination) int {
	for index, listed := range e.destinationsOf {
		if listed.subject == dest.subject {
			return index + 1
		}
	}
	return 0
}

var errPastRoleLimit = fmt.Errorf("not sent again: its first try was %d hours ago or more", contracts.DeliveryDuplicateWindow/time.Hour)

// The limit is asked before a copy's first wait. The window's first send waits for its connection as long as a
// forward waits for the stream's answer (internal/bus), and so does a keep for its own answer. After a keep come
// the reads of its lane and the forward to a holder that took the role meanwhile.
const _ = uint64(model.RoleSendMargin - 3*roleForwardAckTimeout - keptHandoverBound)

func pastRoleLimit(triedFor float64, since time.Duration) bool {
	return time.Duration(triedFor*float64(time.Second))+since >= model.RoleMaxTryAge
}

func (e *batchEvent) pastRoleLimit(role string, now time.Time) bool {
	triedFor, tried := e.roleTriedFor[role]
	return tried && e.event.Type != model.ControllerFeedEventType && pastRoleLimit(triedFor, now.Sub(e.readAt))
}

const roleTriedForSQL = `(select jsonb_object_agg(r.addressee, extract(epoch from now() - r.first_tried_at))
	        from event_recipients r
	        where r.event_id = e.id and r.addressee_kind = '` + model.RecipientKindRole + `' and r.first_tried_at is not null)`

const roleRowSQL = `(values (true)) one
			left join event_recipients r on r.event_id = $1 and r.addressee_kind = '` + model.RecipientKindRole + `'
			  and md5(r.addressee) = md5($2) and r.addressee = $2`

// readRoleTries reads what earlier tries of an event's copy for role left. openedAt is when the batch that asks opened its
// own try, which says nothing of the earlier ones.
func readRoleTries(
	ctx context.Context, tx pgx.Tx, eventID int64, role string, firstTryUnknown bool, openedAt *time.Time,
) (first time.Time, doubt bool, reason string, err error) {
	var tried pgtype.Timestamptz
	err = tx.QueryRow(ctx, `
		select case when not coalesce(r.first_try_unknown, $3) then coalesce(r.first_tried_at, now()) end, coalesce(r.last_try_reason, ''),
		       coalesce(r.first_try_unknown, $3) or coalesce(r.last_try_reason = $4, false) or
		       r.open_try_at is not null and r.open_try_at is distinct from $5::timestamptz
		from `+roleRowSQL, eventID, role, firstTryUnknown, rolesend.MaybeStored, openedAt).Scan(&tried, &reason, &doubt)
	return tried.Time, doubt, reason, err
}
