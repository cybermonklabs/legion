package delivery

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/contracts"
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
	tag, err := pool.Exec(ctx, `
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

func expireOwedDeliveries(ctx context.Context, pool *store.Pool, cutoff time.Time, log *slog.Logger) error {
	rows, err := pool.Query(ctx, `
		delete from delivery_owed_envelopes where delivery_guid in (
			select delivery_guid from delivery_owed_envelopes where owed_since < $1
			order by owed_since, delivery_guid limit $2
		) returning delivery_guid, subject, owed_since, coalesce(last_error, '')`, cutoff, owedDeliveryBatch)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var guid, subject, lastError string
		var since time.Time
		if err := rows.Scan(&guid, &subject, &since, &lastError); err != nil {
			return err
		}
		log.Error("dispatch delivery: owed envelope expired with its work still owed",
			"delivery_guid", guid, "subject", subject, "owed_since", since, "last_error", lastError)
	}
	return rows.Err()
}

type owedDelivery struct {
	GUID       string
	Payload    []byte
	Attempts   int64
	ReceivedAt time.Time
}

type owedFailure struct {
	delivery owedDelivery
	err      error
}

func (r *Reconcile) replayOwedDeliveries(ctx context.Context, settings *DeliverySettings, now time.Time, timeline bool, kept []owedFailure) ([]owedFailure, error) {
	keptGUIDs := make([]string, 0, len(kept))
	for _, failure := range kept {
		keptGUIDs = append(keptGUIDs, failure.delivery.GUID)
	}
	rows, err := r.pool.Query(ctx, `
		select delivery_guid, payload, attempts, received_at from delivery_owed_envelopes
		where (owed_since >= $1 and next_attempt_at <= $2 and ($4 or kind = 'pr')) or delivery_guid = any($5)
		order by next_attempt_at, owed_since, delivery_guid limit $3`,
		now.Add(-BackfillWindow), now, owedDeliveryBatch+len(keptGUIDs), timeline && settings != nil, keptGUIDs)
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
		err := r.replayOwedDelivery(withReceivedAt(withDeliveryID(readCtx, delivery.GUID), delivery.ReceivedAt), settings, delivery.Payload, timeline)
		cancel()
		retry := errors.Is(err, errTimelineNotStored) || errors.Is(err, ErrHeadNotStored) || errors.Is(err, errMergedHeadCINotKept)
		if err == nil && keepForTimeline {
			continue
		}
		if err == nil || (!retry && timelineFinal(err)) {
			if _, err := r.pool.Exec(ctx, `delete from delivery_owed_envelopes where delivery_guid = $1`, delivery.GUID); err != nil {
				return failed, fmt.Errorf("clear owed delivery %s: %w", delivery.GUID, err)
			}
			if err == nil {
				slog.Info("dispatch delivery: applied an owed envelope", "delivery_guid", delivery.GUID)
			} else {
				slog.Warn("dispatch delivery: dropped an owed envelope GitHub has no answer for", "delivery_guid", delivery.GUID, "error", githubapp.ShownErr(err))
			}
			continue
		}
		_, limited := githubapp.AsRateLimit(err)
		if keepForTimeline {
			failed = append(failed, owedFailure{delivery: delivery, err: err})
		} else if writeErr := r.oweAgain(ctx, owedFailure{delivery: delivery, err: err}); writeErr != nil {
			return failed, writeErr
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
		if _, err := r.pool.Exec(ctx, `
			update delivery_owed_envelopes set last_error = $2, next_attempt_at = $3, attempts = $4 where delivery_guid = $1`,
			failure.delivery.GUID, shown.Error(), next, attempts); err != nil {
			return fmt.Errorf("retain owed delivery %s: %w", failure.delivery.GUID, err)
		}
		slog.Warn("dispatch delivery: an owed envelope is still owed", "delivery_guid", failure.delivery.GUID,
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

func (r *Reconcile) replayOwedDelivery(ctx context.Context, settings *DeliverySettings, raw []byte, timeline bool) error {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return err
	}
	payload := flatPayload(fields)
	apply := eventApply{pullRequestWriter: pullRequestWriter{
		pool: r.pool, github: r.github, events: r.events, attributor: r.attributor,
		clock: r.clock, deadlines: clock.Real(), log: slog.Default(), mergedHeadRecords: r.mergedHeadRecords,
	}}
	switch payload["kind"] {
	case "pr":
		applied := settings
		if !timeline {
			applied = nil
		}
		if _, errs := apply.pullRequest(ctx, applied, payload); len(errs) != 0 {
			return errors.Join(errs...)
		}
		if payload["action"] == "closed" && r.mergedHeadRecords == nil && (timeline || settings == nil) {
			return fmt.Errorf("%w: this server has no reader of the listener's CI records", errMergedHeadCINotKept)
		}
		return nil
	case "workflow":
		_, err := apply.workflowRun(ctx, settings, payload)
		return err
	default:
		return fmt.Errorf("unexpected owed delivery kind %q", payload["kind"])
	}
}
