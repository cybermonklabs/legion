package delivery

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cistore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/duty"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/githubapp"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/retry"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

const (
	owedDeliveryBatch    = 100
	owedEnvelopeLifetime = 28 * 24 * time.Hour
	maxOwedBackoff       = time.Hour
)

func saveOwedEnvelope(ctx context.Context, pool *store.Pool, guid, subject, payload, lastError string, received time.Time) (bool, error) {
	var fields struct {
		Kind   string `json:"kind"`
		Action string `json:"action"`
	}
	_ = json.Unmarshal([]byte(payload), &fields)
	var receivedAt *time.Time
	if !received.IsZero() {
		receivedAt = &received
	}
	tag, err := duty.ExecFenced(ctx, pool, `
		insert into delivery_owed_envelopes (delivery_guid, subject, payload, kind, action, last_error, received_at)
		values ($1, $2, $3, $4, $5, $6, coalesce($7::timestamptz, now())) on conflict (delivery_guid) do nothing`,
		guid, subject, payload, fields.Kind, fields.Action, lastError, receivedAt)
	return tag.RowsAffected() != 0, err
}

func envelopeReceivedAt(envelope *contracts.Envelope) time.Time {
	if envelope.IssuedAt <= 0 {
		return time.Time{}
	}
	return time.UnixMilli(envelope.IssuedAt)
}

type expiredDelivery struct {
	GUID      string
	Subject   string
	Kind      string
	OwedSince time.Time
	LastError string
}

func (r *Reconcile) expireOwedDeliveries(ctx context.Context, cutoff time.Time) error {
	expired, err := duty.CollectFenced(ctx, r.pool, pgx.RowToStructByPos[expiredDelivery], `
		delete from delivery_owed_envelopes where delivery_guid in (
			select delivery_guid from delivery_owed_envelopes
			where owed_since < $1 and (not $3 or kind = 'pr')
			order by owed_since, delivery_guid limit $2
		) returning delivery_guid, subject, kind, owed_since, coalesce(last_error, '')`, cutoff, owedDeliveryBatch, r.pullReplayOnly())
	for _, delivery := range expired {
		part := cmp.Or(keptKinds[delivery.Kind].part, partEnvelope)
		r.logger().Error(eventTooOldLine, "delivery_guid", delivery.GUID, "subject", delivery.Subject, "part", part,
			"owed_since", delivery.OwedSince, "last_error", delivery.LastError)
		r.outcomes.count(part, outcomeTooOld)
	}
	return err
}

type owedDelivery struct {
	GUID       string
	Kind       string
	Payload    []byte
	Attempts   int64
	ReceivedAt time.Time
}

type owedAttempt struct {
	delivery owedDelivery
	err      error
}

type owedPullPosition struct {
	since time.Time
	guid  string
}

type owedPullHead struct {
	GUID       string
	Payload    []byte
	ReceivedAt time.Time
	OwedSince  time.Time
}

func (r *Reconcile) replayOwedPullHeads(ctx context.Context, now time.Time) error {
	ctx, cancel := context.WithTimeout(ctx, intakeMessageTimeout)
	defer cancel()
	rows, err := r.pool.Query(ctx, `
		select o.delivery_guid, o.payload, o.received_at, o.owed_since from delivery_owed_envelopes o
		where o.kind = 'pr' and o.owed_since >= $1 and (o.owed_since, o.delivery_guid) > ($2, $3)
		  and not exists (select from applied_deliveries a where a.delivery_id = o.delivery_guid and a.effect in ($4, $5))
		order by o.owed_since, o.delivery_guid limit $6`,
		now.Add(-BackfillWindow), r.pullReplayAfter.since, r.pullReplayAfter.guid, effectPullRequestEvent, effectPullRequestHead, owedDeliveryBatch)
	if err != nil {
		return err
	}
	owed, err := pgx.CollectRows(rows, pgx.RowToStructByPos[owedPullHead])
	if err != nil {
		return err
	}
	for _, pull := range owed {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		delivery := owedDelivery{GUID: pull.GUID, Kind: "pr", Payload: pull.Payload, ReceivedAt: pull.ReceivedAt}
		readCtx := withReceivedAt(withDeliveryID(ctx, pull.GUID), pull.ReceivedAt)
		if _, _, err := r.replayOwedDelivery(readCtx, nil, delivery); err != nil {
			r.logger().Warn("dispatch delivery: the saved pull request head is still owed", "delivery_guid", pull.GUID, "error", githubapp.ShownErr(err))
		}
		r.pullReplayAfter = owedPullPosition{since: pull.OwedSince, guid: pull.GUID}
	}
	if len(owed) < owedDeliveryBatch {
		r.pullReplayAfter = owedPullPosition{}
	}
	return nil
}

func (r *Reconcile) replayOwedDeliveries(ctx context.Context, settings *DeliverySettings, kinds []string, now time.Time, settingsFollow bool, waiting []owedAttempt) ([]owedAttempt, error) {
	waitingGUIDs := make([]string, 0, len(waiting))
	for _, attempt := range waiting {
		waitingGUIDs = append(waitingGUIDs, attempt.delivery.GUID)
	}
	rows, err := r.pool.Query(ctx, `
		select delivery_guid, kind, payload, attempts, received_at from delivery_owed_envelopes
		where (owed_since >= $1 and next_attempt_at <= $2 and kind = any($4)) or delivery_guid = any($5)
		order by next_attempt_at, owed_since, delivery_guid limit $3`,
		now.Add(-owedEnvelopeLifetime), now, owedDeliveryBatch+len(waitingGUIDs), kinds, waitingGUIDs)
	if err != nil {
		return nil, err
	}
	owed, err := pgx.CollectRows(rows, pgx.RowToStructByPos[owedDelivery])
	if err != nil || len(owed) == 0 {
		return nil, err
	}
	waiting = nil
	deadline := time.Now().Add(intakeMessageTimeout)
	for _, delivery := range owed {
		if time.Now().After(deadline) {
			break
		}
		readCtx, cancel := context.WithTimeout(ctx, intakeMessageTimeout)
		merge, final, err := r.replayOwedDelivery(withReceivedAt(withDeliveryID(readCtx, delivery.GUID), delivery.ReceivedAt), settings, delivery)
		cancel()
		_, limited := githubapp.AsRateLimit(err)
		switch {
		case settingsFollow && (merge || err != nil && !final):
			waiting = append(waiting, owedAttempt{delivery: delivery, err: err})
		case err == nil || final:
			if _, err := duty.ExecFenced(ctx, r.pool, `delete from delivery_owed_envelopes where delivery_guid = $1`, delivery.GUID); err != nil {
				return waiting, fmt.Errorf("clear owed delivery %s: %w", delivery.GUID, err)
			}
			if err == nil {
				r.logger().Info("dispatch delivery: applied an owed envelope", "delivery_guid", delivery.GUID)
			} else {
				part := keptKinds[delivery.Kind].part
				r.logger().Error(eventGivenUpLine, "delivery_guid", delivery.GUID, "part", part, "error", githubapp.ShownErr(err))
				r.outcomes.count(part, outcomeGaveUp)
			}
		default:
			if err := r.oweAgain(ctx, owedAttempt{delivery: delivery, err: err}); err != nil {
				return waiting, err
			}
		}
		if limited {
			break
		}
	}
	return waiting, nil
}

func (r *Reconcile) oweTimelines(ctx context.Context, cause error, waiting []owedAttempt) error {
	for i := range waiting {
		if waiting[i].err == nil {
			waiting[i].err = fmt.Errorf("the merge is stored, and its timeline row waits: %w", cause)
		}
	}
	return r.oweAgain(ctx, waiting...)
}

func (r *Reconcile) oweAgain(ctx context.Context, attempts ...owedAttempt) error {
	for _, attempt := range attempts {
		_, limited := githubapp.AsRateLimit(attempt.err)
		made, wait := attempt.delivery.Attempts, 2*r.tickInterval()
		if !limited {
			made++
			wait = r.owedBackoff(made)
		}
		next := r.clock.Now().Add(wait)
		shown := githubapp.ShownErr(attempt.err)
		if _, err := duty.ExecFenced(ctx, r.pool, `
			update delivery_owed_envelopes set last_error = $2, next_attempt_at = $3, attempts = $4 where delivery_guid = $1`,
			attempt.delivery.GUID, shown.Error(), next, made); err != nil {
			return fmt.Errorf("retain owed delivery %s: %w", attempt.delivery.GUID, err)
		}
		r.logger().Warn("dispatch delivery: an owed envelope is still owed", "delivery_guid", attempt.delivery.GUID,
			"attempts", made, "next_attempt_at", next, "error", shown)
	}
	return nil
}

func (r *Reconcile) owedBackoff(attempts int64) time.Duration {
	return retry.Backoff{Base: min(2*r.tickInterval(), maxOwedBackoff), Cap: maxOwedBackoff}.Ceiling(int(attempts))
}

func (r *Reconcile) replayOwedDelivery(ctx context.Context, settings *DeliverySettings, delivery owedDelivery) (merge, final bool, err error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(delivery.Payload, &fields); err != nil {
		return false, false, err
	}
	payload := flatPayload(fields)
	apply := eventApply{pullRequestWriter: pullRequestWriter{
		pool: r.pool, github: cmp.Or(r.github, r.withoutApp), events: r.events, attributor: r.attributor,
		clock: r.clock, deadlines: clock.Real(), log: r.logger(), mergedHeadRecords: r.mergedHeadRecords,
	}, pushes: r.pushes}
	if apply.mergedHeadRecords == nil {
		apply.mergedHeadRecords = noCIRecords{}
	}
	work := keptKinds[delivery.Kind]
	_, errs := work.apply(apply, ctx, settings, payload)
	final = true
	for _, err := range errs {
		final = final && fateOf(partFailure{work.part, err}, true) == giveUp
	}
	return isMerge(payload), final, errors.Join(errs...)
}

type noCIRecords struct{}

func (noCIRecords) Head(context.Context, string, string, string, string) (cistore.State, bool, error) {
	return cistore.State{}, false, errors.New("this server has no reader of the listener's CI records")
}
