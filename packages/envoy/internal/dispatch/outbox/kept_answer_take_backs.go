package outbox

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/recipients"
	"github.com/sjawhar/envoy/internal/dispatch/subjectnames"
)

// A reached or refused direct copy can have either session subject form. A role's published
// destination names the role, so its confirmed holder must be checked separately.
var takeBackAccounted = `(
	exists (select 1 from unnest(s.published_destinations) as d(subject) where ` + subjectnames.AgentSessionSQL("d.subject") + ` = $2)
	or exists (select 1 from jsonb_object_keys(s.refused_destinations) as d(subject) where ` + subjectnames.AgentSessionSQL("d.subject") + ` = $2)
	or exists (select 1 from event_recipients r where r.event_id = s.id and r.addressee_kind = 'role' and $2 = any(r.holders))
)`

func queueLateTakeBack(ctx context.Context, tx pgx.Tx, answerID int64, session string) error {
	const candidates = `array(select t.id from events t
		where t.type = 'ask.opened' and t.id > $1 and t.payload->>'id' = (select payload->>'id' from events where id = $1))`
	_, err := tx.Exec(ctx, `
		insert into outbox_answer_take_backs (event_id, session_id)
		select withdrawn.take_back, $2 from (`+recipients.WithdrawnAnswers(candidates)+`) as withdrawn(take_back, answer, named)
		join event_delivery_state s on s.id = withdrawn.take_back
		where withdrawn.answer = $1 and s.published_at is not null and not `+takeBackAccounted+`
		on conflict (event_id, session_id) do nothing
	`, answerID, session)
	return err
}

type lateTakeBack struct {
	eventID int64
	session string
}

func (o *Outbox) sendLateTakeBacks(ctx context.Context, hold fence) (bool, error) {
	if o.deps.KeptLanes == nil || ctx.Err() != nil || o.pastDeadline(hold) {
		return false, nil
	}
	rows, err := o.deps.Store.Pool.Query(ctx, `
		select event_id, session_id from outbox_answer_take_backs
		where next_send_at <= now() order by next_send_at, event_id, session_id limit $1
	`, batchSize)
	if err != nil {
		return false, err
	}
	pending, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (lateTakeBack, error) {
		var next lateTakeBack
		err := row.Scan(&next.eventID, &next.session)
		return next, err
	})
	if err != nil || len(pending) == 0 {
		return false, err
	}
	sender := o.deps.Publisher.WindowUntil(hold.Deadline)
	defer sender.Stop()
	var failed error
	for _, next := range pending {
		if ctx.Err() != nil || o.pastDeadline(hold) {
			return false, failed
		}
		subject, refusal, sent := o.sendLateTakeBack(ctx, sender, next)
		if err := o.recordLateTakeBack(ctx, next, subject, refusal, sent); err != nil {
			if errors.Is(err, errNotTheHolder) {
				return false, failed
			}
			failed = errors.Join(failed, err)
		}
		if sent != nil {
			failed = errors.Join(failed, fmt.Errorf("send take-back %d to %s: %w", next.eventID, next.session, sent))
		}
	}
	return len(pending) == batchSize, failed
}

func (o *Outbox) sendLateTakeBack(ctx context.Context, sender bus.Sender, next lateTakeBack) (subject, refusal string, err error) {
	var accounted bool
	err = o.deps.Store.Pool.QueryRow(ctx, `select `+takeBackAccounted+`
		from event_delivery_state s where s.id = $1 and s.published_at is not null`, next.eventID, next.session).Scan(&accounted)
	if errors.Is(err, pgx.ErrNoRows) || accounted {
		return "", "", nil
	}
	if err != nil {
		return "", "", err
	}
	items, err := readEvents(ctx, o.deps, []int64{next.eventID})
	if err != nil {
		return "", "", err
	}
	if len(items) == 0 || model.WithdrawnAnswerOf(items[0].event) == nil {
		return "", "", nil
	}
	item := items[0]
	item.item, err = envelope(item.event, item.slug, item.record)
	if err != nil {
		return "", "", err
	}
	placed, unnamed := o.deps.SessionCopyForm.Place(item.project(), next.session)
	if unnamed != nil {
		warnNoForm(item.item.EventID, placed.Subject, unnamed)
	}
	item.destinationsOf = []destination{{subject: placed.Subject, topic: placed.Topic}}
	leaveOutUnseenCopies(ctx, o.deps, items)
	if len(item.destinationsOf) == 0 {
		return placed.Subject, "the session cannot read this event", nil
	}
	dest := item.destinationsOf[0]
	if dest.unjudged != nil {
		return "", "", dest.unjudged
	}
	if item.private && o.deps.PrivateCopyRefusal != nil {
		refusal, err = o.deps.PrivateCopyRefusal(ctx, next.session, item.project())
		if refusal != "" || err != nil {
			return placed.Subject, refusal, err
		}
	}
	send := &chainSend{event: item, dest: dest}
	publish := func() error {
		return awaitAnswer(ctx, publishCopy(sender, placed.Subject, routedEnvelope(send)))
	}
	err = publish()
	if !errors.Is(err, bus.ErrRefused) {
		return placed.Subject, "", err
	}
	o.deps.replaceRefused(send, err)
	if err := ctx.Err(); err != nil {
		return placed.Subject, "", err
	}
	switch err = publish(); {
	case errors.Is(err, bus.ErrRefused):
		slog.Error("dispatch outbox: the stand-in was refused too", "event_id", next.eventID, "topic", placed.Subject, "error", err)
		return placed.Subject, err.Error(), nil
	case err == nil:
		slog.Warn("dispatch outbox: a stand-in went out with the payload left out", "event_id", next.eventID, "topic", placed.Subject)
	}
	return placed.Subject, "", err
}

func (o *Outbox) recordLateTakeBack(ctx context.Context, next lateTakeBack, subject, refusal string, sendErr error) error {
	ctx, cancel := context.WithTimeout(ctx, recordTimeout)
	defer cancel()
	return inHolderTransaction(ctx, o.deps, o.instance, fmt.Sprintf("late take-back %d", next.eventID), func(ctx context.Context, tx pgx.Tx) (holderWrite, error) {
		if sendErr != nil {
			_, err := tx.Exec(ctx, `
				update outbox_answer_take_backs set next_send_at = now() + interval '10 seconds'
				where event_id = $1 and session_id = $2
			`, next.eventID, next.session)
			return holderWrite{}, err
		}
		if refusal != "" {
			if _, err := tx.Exec(ctx, `
				update event_delivery_state set refused_destinations = coalesce(refused_destinations, '{}'::jsonb) || jsonb_build_object($2::text, $3::text)
				where id = $1
			`, next.eventID, subject, refusal); err != nil {
				return holderWrite{}, err
			}
		} else if subject != "" {
			if _, err := tx.Exec(ctx, `
				update event_delivery_state set published_destinations = array_append(published_destinations, $2)
				where id = $1 and array_position(published_destinations, $2) is null
			`, next.eventID, subject); err != nil {
				return holderWrite{}, err
			}
		}
		_, err := tx.Exec(ctx, `delete from outbox_answer_take_backs where event_id = $1 and session_id = $2`, next.eventID, next.session)
		return holderWrite{}, err
	})
}
