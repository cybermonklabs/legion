package delivery

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const owedDeliveryBatch = 100

func isMergedDelivery(raw string) bool {
	var payload struct {
		Kind   string `json:"kind"`
		Action string `json:"action"`
		Merged string `json:"merged"`
	}
	return json.Unmarshal([]byte(raw), &payload) == nil &&
		payload.Kind == "pr" && payload.Action == "closed" && payload.Merged == "true"
}

// A failed GitHub delivery can come back through the sweep. Once the listener accepted it, only
// Dispatch can retry it. Release the consumer's slot only after PostgreSQL takes over that retry.
func (in *Intake) handBackOrOweDelivery(ctx context.Context, msg *nats.Msg, envelope *contracts.Envelope, cause error) bool {
	if ctx.Err() != nil {
		return true
	}
	handBack := "dispatch delivery: the timeline row was not stored; handing the envelope back"
	switch {
	case errors.Is(cause, errMergedHeadCINotKept):
		handBack = mergedHeadHandBackLine
	case errors.Is(cause, ErrHeadNotStored):
		handBack = "dispatch delivery: a pull request's head row was not stored; handing the envelope back"
	}
	_, limited := githubapp.AsRateLimit(cause)
	refused := errors.Is(cause, githubapp.ErrRepositoryUnreadable) || errors.Is(cause, ErrRunRefused)
	if !limited && !refused && in.notStoredHandBack(msg, cause,
		"dispatch delivery: the timeline row could not be stored in the deliveries allowed; retaining the envelope for reconcile",
		handBack) {
		return true
	}
	// The handler may have run out of time. The write gets its own bound but still ends on stop.
	writeCtx, cancel := context.WithTimeout(ctx, intakeMessageTimeout)
	defer cancel()
	shown := githubapp.ShownErr(cause)
	tag, err := in.pool.Exec(writeCtx, `
		insert into delivery_owed_envelopes (delivery_guid, subject, payload, last_error)
		values ($1, $2, $3::jsonb, $4) on conflict (delivery_guid) do nothing`,
		envelope.SourceEventID, msg.Subject, envelope.Payload, shown.Error())
	if err != nil {
		in.tuning.log.Error("dispatch delivery: could not retain the owed envelope; handing it back",
			"delivery_guid", envelope.SourceEventID, "subject", msg.Subject, "error", err)
		return true
	}
	if tag.RowsAffected() != 0 {
		in.tuning.log.Info("dispatch delivery: saved an envelope for reconcile",
			"delivery_guid", envelope.SourceEventID, "subject", msg.Subject, "error", shown)
	}
	return false
}

func expireOwedDeliveries(ctx context.Context, pool *store.Pool, cutoff time.Time) error {
	rows, err := pool.Query(ctx, `
		delete from delivery_owed_envelopes where delivery_guid in (
			select delivery_guid from delivery_owed_envelopes where owed_since < $1
			order by owed_since, delivery_guid limit $2
		) returning delivery_guid, subject, owed_since, last_error`, cutoff, owedDeliveryBatch)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var guid, subject string
		var since time.Time
		var lastError *string
		if err := rows.Scan(&guid, &subject, &since, &lastError); err != nil {
			return err
		}
		slog.Error("dispatch delivery: owed envelope expired without being stored",
			"delivery_guid", guid, "subject", subject, "owed_since", since, "last_error", lastError)
	}
	return rows.Err()
}

type owedDelivery struct {
	GUID    string
	Payload []byte
}

func (r *Reconcile) replayOwedDeliveries(ctx context.Context, settings DeliverySettings, now time.Time) error {
	rows, err := r.pool.Query(ctx, `
		select delivery_guid, payload from delivery_owed_envelopes
		where owed_since >= $1 and next_attempt_at <= $2
		order by owed_since, delivery_guid limit $3`, now.Add(-BackfillWindow), now, owedDeliveryBatch)
	if err != nil {
		return err
	}
	// Release the query connection before a replay tries to write through the pool.
	owed, err := pgx.CollectRows(rows, pgx.RowToStructByPos[owedDelivery])
	if err != nil || len(owed) == 0 {
		return err
	}
	// Do not start another row after the batch budget, but give each row its full read deadline.
	deadline := time.Now().Add(intakeMessageTimeout)
	var firstError error
	for _, delivery := range owed {
		if time.Now().After(deadline) {
			break
		}
		readCtx, cancel := context.WithTimeout(ctx, intakeMessageTimeout)
		wrote, err := r.replayOwedDelivery(withDeliveryID(readCtx, delivery.GUID), settings, delivery.Payload)
		cancel()
		if err == nil || errors.Is(err, ErrPullRequestNotFound) || errors.Is(err, githubapp.ErrNoInstallation) || errors.Is(err, ErrRunNotFound) {
			if _, err := r.pool.Exec(ctx, `delete from delivery_owed_envelopes where delivery_guid = $1`, delivery.GUID); err != nil {
				return fmt.Errorf("clear owed delivery %s: %w", delivery.GUID, err)
			}
			if wrote && err == nil {
				slog.Info("dispatch delivery: stored an owed envelope", "delivery_guid", delivery.GUID)
			}
			continue
		}
		// Leave room for newer deliveries on the next pass even if a full batch is still failing.
		if _, writeErr := r.pool.Exec(ctx, `
			update delivery_owed_envelopes set last_error = $2, next_attempt_at = $3 where delivery_guid = $1`,
			delivery.GUID, githubapp.ShownErr(err).Error(), r.clock.Now().Add(2*r.tickInterval())); writeErr != nil {
			return errors.Join(err, fmt.Errorf("retain owed delivery %s: %w", delivery.GUID, writeErr))
		}
		if firstError == nil {
			firstError = fmt.Errorf("replay delivery %s: %w", delivery.GUID, err)
		}
		if _, limited := githubapp.AsRateLimit(err); limited {
			return fmt.Errorf("replay delivery %s: %w", delivery.GUID, err)
		}
	}
	return firstError
}

func (r *Reconcile) replayOwedDelivery(ctx context.Context, settings DeliverySettings, raw []byte) (bool, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return false, err
	}
	payload := flatPayload(fields)
	switch payload["kind"] {
	case "pr":
		number, err := strconv.Atoi(payload["number"])
		if err != nil {
			return false, fmt.Errorf("read owed pull request number: %w", err)
		}
		return r.attributor.storeMergedDelivery(ctx, r.clock, r.pool, r.github, settings, payload, number, nil)
	case "workflow":
		if payload["repo"] != settings.DeployRepo || payload["path"] != settings.DeployWorkflowPath {
			return false, nil
		}
		return storeWorkflowDelivery(ctx, r.clock, r.pool, r.github, settings, DeliveryRunKindDeploy, payload)
	default:
		return false, fmt.Errorf("unexpected owed delivery kind %q", payload["kind"])
	}
}
