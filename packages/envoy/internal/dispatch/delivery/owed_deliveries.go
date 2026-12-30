package delivery

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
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

func partOfKind(kind string) eventPart {
	switch kind {
	case "pr":
		return partPullRequest
	case "push":
		return partPush
	case "checks":
		return partChecks
	case "workflow":
		return partDeployRun
	}
	return partEnvelope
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
		part := partOfKind(delivery.Kind)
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
// Without timeline, settings only say that a later call of the pass writes what the events owe the
// timeline, so each row stays for that call.
func (r *Reconcile) replayOwedDeliveries(ctx context.Context, settings *DeliverySettings, kinds []string, now time.Time, timeline bool, kept []owedFailure) ([]owedFailure, error) {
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
	keepForTimeline := !timeline && settings != nil
	var failed []owedFailure
	deadline := time.Now().Add(intakeMessageTimeout)
	for _, delivery := range owed {
		if time.Now().After(deadline) {
			break
		}
		readCtx, cancel := context.WithTimeout(ctx, intakeMessageTimeout)
		final, err := r.replayOwedDelivery(withReceivedAt(withDeliveryID(readCtx, delivery.GUID), delivery.ReceivedAt), settings, delivery, timeline)
		cancel()
		_, limited := githubapp.AsRateLimit(err)
		switch {
		case keepForTimeline:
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
				part := partOfKind(delivery.Kind)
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
	wait := 2 * r.tickInterval()
	for i := int64(1); i < attempts && wait < maxOwedBackoff; i++ {
		wait *= 2
	}
	return min(wait, maxOwedBackoff)
}

// replayOwedDelivery does the work of one kept event. final says that no later try can do what failed.
func (r *Reconcile) replayOwedDelivery(ctx context.Context, settings *DeliverySettings, delivery owedDelivery, timeline bool) (final bool, err error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(delivery.Payload, &fields); err != nil {
		return false, err
	}
	payload := flatPayload(fields)
	apply := eventApply{pullRequestWriter: pullRequestWriter{
		pool: r.pool, github: r.github, events: r.events, attributor: r.attributor,
		clock: r.clock, deadlines: clock.Real(), log: r.logger(), mergedHeadRecords: r.mergedHeadRecords,
	}, pushes: r.pushes}
	var errs []error
	readsRecord := false
	switch delivery.Kind {
	case "pr":
		applied := settings
		if !timeline {
			applied = nil
		}
		_, errs = apply.pullRequest(ctx, applied, payload)
		readsRecord = payload["action"] == "closed" && (timeline || settings == nil)
	case "push":
		errs = apply.push(ctx, payload)
	case "checks":
		errs = apply.settlement(ctx, payload)
		readsRecord = true
	case "workflow":
		if _, err := apply.workflowRun(ctx, settings, payload); err != nil {
			errs = []error{err}
		}
	default:
		errs = []error{fmt.Errorf("unexpected owed delivery kind %q", delivery.Kind)}
	}
	if readsRecord && r.mergedHeadRecords == nil {
		errs = append(errs, fmt.Errorf("%w: this server has no reader of the listener's CI records", errMergedHeadCINotKept))
	}
	final = true
	for _, err := range errs {
		final = final && fateOf(partFailure{partOfKind(delivery.Kind), err}, true) == giveUp
	}
	return final, errors.Join(errs...)
}
