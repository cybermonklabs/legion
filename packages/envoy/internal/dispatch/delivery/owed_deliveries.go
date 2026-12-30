package delivery

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/retry"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	owedDeliveryBatch = 100
	maxOwedBackoff    = time.Hour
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
			select delivery_guid from delivery_owed_envelopes where owed_since < $1
			order by owed_since, delivery_guid limit $2
		) returning delivery_guid, subject, kind, owed_since, coalesce(last_error, '')`, cutoff, owedDeliveryBatch)
	for _, delivery := range expired {
		// A newer build can have kept a kind that this build does not know.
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

type owedFailure struct {
	delivery owedDelivery
	err      error
}

// replayOwedDeliveries does the work of the kept events of kinds that are due, and of those in kept.
// With keepRows each row stays for a later call of the pass, which has the settings, and the failures
// are returned for that call.
func (r *Reconcile) replayOwedDeliveries(ctx context.Context, settings *DeliverySettings, kinds []string, now time.Time, keepRows bool, kept []owedFailure) ([]owedFailure, error) {
	keptGUIDs := make([]string, 0, len(kept))
	for _, failure := range kept {
		keptGUIDs = append(keptGUIDs, failure.delivery.GUID)
	}
	rows, err := r.pool.Query(ctx, `
		select delivery_guid, kind, payload, attempts, received_at from delivery_owed_envelopes
		where (owed_since >= $1 and next_attempt_at <= $2 and kind = any($4)) or delivery_guid = any($5)
		order by next_attempt_at, owed_since, delivery_guid limit $3`,
		now.Add(-BackfillWindow), now, owedDeliveryBatch+len(keptGUIDs), kinds, keptGUIDs)
	if err != nil {
		return nil, err
	}
	owed, err := pgx.CollectRows(rows, pgx.RowToStructByPos[owedDelivery])
	if err != nil || len(owed) == 0 {
		return nil, err
	}
	var failed []owedFailure
	deadline := time.Now().Add(intakeMessageTimeout)
	for _, delivery := range owed {
		if time.Now().After(deadline) {
			break
		}
		readCtx, cancel := context.WithTimeout(ctx, intakeMessageTimeout)
		final, err := r.replayOwedDelivery(withReceivedAt(withDeliveryID(readCtx, delivery.GUID), delivery.ReceivedAt), settings, delivery)
		cancel()
		_, limited := githubapp.AsRateLimit(err)
		switch {
		case keepRows:
			if err != nil {
				failed = append(failed, owedFailure{delivery: delivery, err: err})
			}
		case err == nil || final:
			if _, err := duty.ExecFenced(ctx, r.pool, `delete from delivery_owed_envelopes where delivery_guid = $1`, delivery.GUID); err != nil {
				return failed, fmt.Errorf("clear owed delivery %s: %w", delivery.GUID, err)
			}
			if err == nil {
				r.logger().Info("dispatch delivery: applied an owed envelope", "delivery_guid", delivery.GUID)
			} else {
				part := keptKinds[delivery.Kind].part
				r.logger().Error(eventGivenUpLine, "delivery_guid", delivery.GUID, "part", part, "error", githubapp.ShownErr(err))
				r.outcomes.count(part, outcomeGaveUp)
			}
		default:
			if err := r.oweAgain(ctx, owedFailure{delivery: delivery, err: err}); err != nil {
				return failed, err
			}
		}
		if limited {
			break
		}
	}
	return failed, nil
}

func (r *Reconcile) oweAgain(ctx context.Context, failures ...owedFailure) error {
	for _, failure := range failures {
		_, limited := githubapp.AsRateLimit(failure.err)
		attempts, wait := failure.delivery.Attempts, 2*r.tickInterval()
		if !limited {
			attempts++
			wait = r.owedBackoff(attempts)
		}
		next := r.clock.Now().Add(wait)
		shown := githubapp.ShownErr(failure.err)
		if _, err := duty.ExecFenced(ctx, r.pool, `
			update delivery_owed_envelopes set last_error = $2, next_attempt_at = $3, attempts = $4 where delivery_guid = $1`,
			failure.delivery.GUID, shown.Error(), next, attempts); err != nil {
			return fmt.Errorf("retain owed delivery %s: %w", failure.delivery.GUID, err)
		}
		r.logger().Warn("dispatch delivery: an owed envelope is still owed", "delivery_guid", failure.delivery.GUID,
			"attempts", attempts, "next_attempt_at", next, "error", shown)
	}
	return nil
}

func (r *Reconcile) owedBackoff(attempts int64) time.Duration {
	return retry.Backoff{Base: min(2*r.tickInterval(), maxOwedBackoff), Cap: maxOwedBackoff}.Ceiling(int(attempts))
}

// replayOwedDelivery does the work of one kept event. final says that no later try can do what failed.
func (r *Reconcile) replayOwedDelivery(ctx context.Context, settings *DeliverySettings, delivery owedDelivery) (final bool, err error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(delivery.Payload, &fields); err != nil {
		return false, err
	}
	apply := eventApply{pullRequestWriter: pullRequestWriter{
		pool: r.pool, github: r.github, events: r.events, attributor: r.attributor,
		clock: r.clock, deadlines: clock.Real(), log: r.logger(), mergedHeadRecords: r.mergedHeadRecords,
	}, pushes: r.pushes}
	if apply.mergedHeadRecords == nil {
		apply.mergedHeadRecords = noCIRecords{}
	}
	work := keptKinds[delivery.Kind]
	_, errs := work.apply(apply, ctx, settings, flatPayload(fields))
	final = true
	for _, err := range errs {
		final = final && fateOf(partFailure{work.part, err}, true) == giveUp
	}
	return final, errors.Join(errs...)
}

// noCIRecords stands for the reader that a server without NATS lacks, so that an event whose work
// needs that reader stays kept.
type noCIRecords struct{}

func (noCIRecords) Head(context.Context, string, string, string, string) (cistore.State, bool, error) {
	return cistore.State{}, false, errors.New("this server has no reader of the listener's CI records")
}
