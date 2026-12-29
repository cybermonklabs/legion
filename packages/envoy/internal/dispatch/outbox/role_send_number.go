package outbox

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/rolesend"
)

const newIDEvery = time.Minute

var errNewIDWaits = errors.New("the copy was refused, and its next id may not go out yet")

type roleSends struct {
	TriedFor       *float64 `json:"tried_for"`
	Number         int      `json:"number"`
	Wait           float64  `json:"wait"`
	PayloadLeftOut bool     `json:"payload_left_out"`
}

const roleSendsSQL = `(select jsonb_object_agg(r.addressee, jsonb_build_object(
	            'tried_for', extract(epoch from now() - r.first_tried_at),
	            'number', coalesce(r.publication_number, 1),
	            'wait', coalesce(extract(epoch from r.publication_number_from - now()), 0),
	            'payload_left_out', r.payload_left_out))
	        from event_recipients r
	        where r.event_id = e.id and r.addressee_kind = '` + model.RecipientKindRole + `'
	          and (r.first_tried_at is not null or r.publication_number is not null))`

// roleRowsSQL is whether r is event's row for role in event_recipients. A role's name is one lower-case
// token there (model.RoleRoutePattern, contracts.ControllerRoleToken), and the claim's key, which an
// expiry notice gives, is then that same name.
func roleRowsSQL(event, role string) string {
	return `r.event_id = ` + event + ` and r.addressee_kind = '` + model.RecipientKindRole + `' and md5(r.addressee) = md5(` + role + `) and r.addressee = ` + role
}

func remaining(seconds float64, since time.Duration) time.Duration {
	return time.Duration(seconds*float64(time.Second)) - since
}

func (f *roleForward) refusedUnderID(err error) (refused, tooLarge bool) {
	if f == nil || f.service == nil {
		return false, false
	}
	answered := f.service.answered.Load()
	if answered == nil || answered.Outcome != rolesend.Refused {
		return false, false
	}
	_, final := endedForGood(err)
	tooLarge = !final && answered.Reason == rolesend.TooLarge
	return tooLarge || !final && answered.Reason == rolesend.SessionStopped, tooLarge
}

func (d Deps) takeNewID(ctx context.Context, send *chainSend, tooLarge bool) error {
	event, role := send.event, send.dest.role
	refused := event.roleSends[role]
	number, now := max(refused.Number, 1), d.now()
	wait := time.Duration(0)
	if number > 1 {
		wait = newIDEvery
	}
	record, cancel := context.WithTimeout(context.WithoutCancel(ctx), recordTimeout)
	defer cancel()
	next := roleSends{TriedFor: refused.TriedFor}
	var tried *float64
	if !errors.Is(send.err, errNoRunningController) {
		tried = new(now.Sub(send.triedAt).Seconds())
	}
	err := d.lanes.statement(func() error {
		return d.Store.Pool.QueryRow(record, `
			insert into event_recipients as held (event_id, addressee_kind, addressee, reason, place, person_words, at_commit, event_at,
				first_tried_at, publication_number, publication_number_from, payload_left_out, first_try_unknown)
			select e.id, '`+model.RecipientKindRole+`', $2::text, $3::text, $4::bigint, `+model.PersonWordsSQL("e")+`, false, e.created_at,
			       now() - make_interval(secs => $5::float8), $6::bigint, now() + make_interval(secs => $7), $8::boolean, $9::boolean
			from events e where e.id = $1
			on conflict (event_id, addressee_kind, md5(addressee)) do update set
				first_tried_at = coalesce(held.first_tried_at, excluded.first_tried_at),
				publication_number = greatest(held.publication_number, excluded.publication_number),
				publication_number_from = case when held.publication_number >= excluded.publication_number
					then held.publication_number_from else excluded.publication_number_from end,
				payload_left_out = held.payload_left_out or excluded.payload_left_out
			returning publication_number, coalesce(extract(epoch from publication_number_from - now()), 0)::float8, payload_left_out
		`, event.event.ID, role, send.dest.reason, event.placeOf(send.dest), tried, number+1, wait.Seconds(), tooLarge, event.earlierTrace).
			Scan(&next.Number, &next.Wait, &next.PayloadLeftOut)
	})
	if err != nil {
		return fmt.Errorf("record that the role's copy was refused (%w): %w", send.err, err)
	}
	next.Wait += now.Sub(event.readAt).Seconds()
	if event.roleSends == nil {
		event.roleSends = map[string]roleSends{}
	}
	event.roleSends[role] = next
	return nil
}

func (e *batchEvent) newIDWait(role string, now time.Time) time.Duration {
	return max(remaining(e.roleSends[role].Wait, now.Sub(e.readAt)), 0)
}
