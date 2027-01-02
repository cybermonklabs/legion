package store

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
)

const (
	attemptSendsBatch    = 500
	attemptSendsPatience = time.Minute
	attemptSendsPause    = 20 * time.Millisecond
	attemptSendsPauseMax = time.Second
)

type attemptSendsStep struct{ owed, write string }

var (
	queuedAttemptsStep = attemptSendsStep{
		owed: `from public.comment_deliveries d
			where d.send_key is null and exists (select from public.delivery_intents i
				where i.post_kind in ('comment', 'message', 'broadcast') and i.post_id = d.comment_id and i.target = d.target and i.attempt = d.attempt)`,
		write: `update public.comment_deliveries d
			set send_event_id = queued.event_id, send_event_owner = queued.event_owner, send_event_seq = queued.event_seq,
				send_key = queued.dedupe_id, send_queued_at = queued.created_at, send_tries = queued.attempt_count,
				send_first_tried_at = queued.first_tried_at, send_next_try_at = queued.next_attempt_at, send_last_error = queued.last_error,
				send_holder = queued.holder_at_send, send_holder_epoch = queued.holder_epoch_at_send,
				send_ended_at = case when queued.state <> 'pending' then coalesce(queued.settled_at, now()) end,
				send_outcome = nullif(queued.state, 'pending'), send_receipt_event_id = queued.receipt_event_id
			from unnest($1::uuid[], $2::text[], $3::int[]) as held(comment_id, target, attempt)
			cross join lateral (select i.* from public.delivery_intents i
				where i.post_kind in ('comment', 'message', 'broadcast') and i.post_id = held.comment_id and i.target = held.target and i.attempt = held.attempt
				order by i.created_at, i.id limit 1) queued
			where d.comment_id = held.comment_id and d.target = held.target and d.attempt = held.attempt`,
	}
	endedCopiesStep = attemptSendsStep{
		owed: `from public.comment_deliveries d
			where exists (select from public.kept_delivery_expiries k
				where k.post_id = d.comment_id and public.kept_copy_is_for(k.role, d.target)
					and (d.send_ended_envelopes -> k.envelope_id) is distinct from
						public.kept_copy_ended(d.send_ended_envelopes -> k.envelope_id, k.forward_unconfirmed, k.cause, k.delivery_mode, k.keep_for))`,
		write: `update public.comment_deliveries d
			set send_ended_envelopes = coalesce(d.send_ended_envelopes, '{}') || ended.copies
			from (
				select own.comment_id, own.target, own.attempt, jsonb_object_agg(notice.envelope_id,
					public.kept_copy_ended(own.send_ended_envelopes -> notice.envelope_id, notice.unconfirmed, notice.cause, notice.mode, notice.keep_for)) as copies
				from unnest($1::uuid[], $2::text[], $3::int[]) as held(comment_id, target, attempt)
				join public.comment_deliveries own on own.comment_id = held.comment_id and own.target = held.target and own.attempt = held.attempt
				cross join lateral (select k.envelope_id, bool_or(k.forward_unconfirmed) as unconfirmed,
						(array_agg(k.cause order by k.cause is null, k.recorded_at, k.post_kind, k.role))[1] as cause,
						(array_agg(k.delivery_mode order by k.cause is null, k.recorded_at, k.post_kind, k.role))[1] as mode,
						(array_agg(k.keep_for order by k.keep_for is null, k.recorded_at, k.post_kind, k.role))[1] as keep_for
					from public.kept_delivery_expiries k
					where k.post_id = own.comment_id and public.kept_copy_is_for(k.role, own.target) group by k.envelope_id) notice
				group by own.comment_id, own.target, own.attempt
			) ended
			where d.comment_id = ended.comment_id and d.target = ended.target and d.attempt = ended.attempt`,
	}
	forwardedCopiesStep = attemptSendsStep{
		owed: `from public.comment_deliveries d
			where exists (select from public.kept_delivery_forwards k
				where k.post_id = d.comment_id and public.kept_copy_is_for(k.role, d.target)
					and (d.send_ended_envelopes -> k.envelope_id ->> 'session_id') is null)`,
		write: `update public.comment_deliveries d
			set send_ended_envelopes = coalesce(d.send_ended_envelopes, '{}') || forwarded.copies
			from (
				select own.comment_id, own.target, own.attempt, jsonb_object_agg(notice.envelope_id,
					public.kept_copy_forwarded(own.send_ended_envelopes -> notice.envelope_id, notice.session_id)) as copies
				from unnest($1::uuid[], $2::text[], $3::int[]) as held(comment_id, target, attempt)
				join public.comment_deliveries own on own.comment_id = held.comment_id and own.target = held.target and own.attempt = held.attempt
				cross join lateral (select distinct on (k.envelope_id) k.envelope_id, k.session_id from public.kept_delivery_forwards k
					where k.post_id = own.comment_id and public.kept_copy_is_for(k.role, own.target)
					order by k.envelope_id, k.recorded_at, k.post_kind, k.role) notice
				group by own.comment_id, own.target, own.attempt
			) forwarded
			where d.comment_id = forwarded.comment_id and d.target = forwarded.target and d.attempt = forwarded.attempt`,
	}
)

// AttemptSends is what a run of CopyAttemptSends wrote: how many attempts got their place in the queue, how many got the ends
// of their kept copies, and how many the sessions that such copies reached.
type AttemptSends struct{ Queued, Ended, Forwarded int64 }

// CopyAttemptSends gives each attempt to deliver a post what delivery_intents, kept_delivery_expiries and kept_delivery_forwards
// say of it: its place in the queue, the ends of its kept copies and the sessions that they reached, as the columns send_* of
// comment_deliveries hold them. The triggers of 20270102081000_attempt_in_one_row_functions and 20270102081400_attempt_kept_copies
// do so for each later write, so only what was stored before them is left, and no run is needed after one that has ended.
//
// The server sends from these columns alone. So it may not serve before a run has ended, or a post that waited in the queue would
// stay there.
//
// It commits in batches, and a run that stops leaves the rest to the next one. A batch locks its attempts first and reads the
// old rows in a later statement, so that it reads what the last holder of an attempt left. It never waits for an attempt
// that another transaction holds, because it holds others meanwhile: it passes over that one, and walks again until nothing is
// left. So a write of the build before waits for one batch at most, and no two of them wait for each other in a circle.
// One attempt that stays locked for a minute ends the run with an error.
//
// Where two rows of the queue name one attempt, it takes the first, as the triggers do. Of two rows that name one kept copy it
// takes what the triggers keep of two notices: the first cause with its mode, the first keep time and the first session. A row whose attempt is gone stays
// where it is, because nobody can answer such a post. The old rows do not change: each batch tells the triggers that the
// attempt follows them.
func CopyAttemptSends(ctx context.Context, pool *Pool) (AttemptSends, error) {
	return copyAttemptSends(ctx, pool, attemptSendsPatience)
}

func copyAttemptSends(ctx context.Context, pool *Pool, patience time.Duration) (copied AttemptSends, err error) {
	if copied.Queued, err = queuedAttemptsStep.run(ctx, pool, patience); err != nil {
		return copied, fmt.Errorf("copy the places in the queue to their attempts: %w", err)
	}
	if copied.Ended, err = endedCopiesStep.run(ctx, pool, patience); err != nil {
		return copied, fmt.Errorf("copy the ends of kept copies to their attempts: %w", err)
	}
	if copied.Forwarded, err = forwardedCopiesStep.run(ctx, pool, patience); err != nil {
		return copied, fmt.Errorf("copy the sessions that kept copies reached to their attempts: %w", err)
	}
	return copied, nil
}

type attemptPlace struct {
	Post, Target string
	Number       int32
}

var beforeEachAttempt = attemptPlace{Post: "00000000-0000-0000-0000-000000000000"}

func (s attemptSendsStep) run(ctx context.Context, pool *Pool, patience time.Duration) (written int64, err error) {
	after, pause, moved := beforeEachAttempt, attemptSendsPause, time.Now()
	for {
		held, err := s.batch(ctx, pool, after)
		if err != nil {
			return written, err
		}
		if len(held) > 0 {
			written += int64(len(held))
			after, pause, moved = held[len(held)-1], attemptSendsPause, time.Now()
		}
		if len(held) == attemptSendsBatch {
			continue
		}
		busy, err := s.left(ctx, pool)
		if err != nil || busy == "" {
			return written, err
		}
		if time.Since(moved) >= patience {
			return written, fmt.Errorf("another transaction has held %s for %s", busy, patience)
		}
		if err := clock.Real().Sleep(ctx, pause); err != nil {
			return written, err
		}
		after, pause = beforeEachAttempt, min(2*pause, attemptSendsPauseMax)
	}
}

func (s attemptSendsStep) batch(ctx context.Context, pool *Pool, after attemptPlace) (held []attemptPlace, err error) {
	err = pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `select d.comment_id::text, d.target, d.attempt `+s.owed+`
			and (d.comment_id, d.target, d.attempt) > ($1::uuid, $2::text, $3::int)
			order by d.comment_id, d.target, d.attempt limit $4 for no key update of d skip locked`,
			after.Post, after.Target, after.Number, attemptSendsBatch)
		if err != nil {
			return err
		}
		if held, err = pgx.CollectRows(rows, pgx.RowToStructByPos[attemptPlace]); err != nil || len(held) == 0 {
			return err
		}
		posts, targets, numbers := make([]string, len(held)), make([]string, len(held)), make([]int32, len(held))
		for n, attempt := range held {
			posts[n], targets[n], numbers[n] = attempt.Post, attempt.Target, attempt.Number
		}
		if _, err := tx.Exec(ctx, `select set_config('dispatch.attempt_followed', 'on', true)`); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, s.write, posts, targets, numbers)
		return err
	})
	return held, err
}

func (s attemptSendsStep) left(ctx context.Context, pool *Pool) (attempt string, err error) {
	err = pool.QueryRow(ctx, `select coalesce((select 'attempt ' || d.attempt || ' of post ' || d.comment_id || ' to ' || d.target `+s.owed+` limit 1), '')`).Scan(&attempt)
	return attempt, err
}
