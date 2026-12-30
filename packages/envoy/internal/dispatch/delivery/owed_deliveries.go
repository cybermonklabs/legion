package delivery

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	owedDeliveryBatch          = 100
	maxOwedBackoff             = time.Hour
	owedResultsSettlementField = "_dispatch_results_settlement_owed"
)

type owedPayload struct {
	Kind   string `json:"kind"`
	Action string `json:"action"`
	Merged string `json:"merged"`
}

func readOwedPayload(raw string) (owedPayload, bool) {
	var payload owedPayload
	return payload, json.Unmarshal([]byte(raw), &payload) == nil
}

func needsPullRequestReplay(raw string) bool {
	payload, ok := readOwedPayload(raw)
	return ok && payload.Kind == "pr" &&
		(payload.Action == "reopened" || (payload.Action == "closed" && payload.Merged == "true"))
}

// payloadForOwedEnvelope keeps the flat fields older delivery replayers can read.
// A parked pull request can no longer get its default branch from the GitHub body.
func payloadForOwedEnvelope(envelope *contracts.Envelope, cause error) (string, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal([]byte(envelope.Payload), &fields); err != nil {
		return envelope.Payload, nil
	}
	payload := flatPayload(fields)
	if payload["kind"] != "pr" {
		return envelope.Payload, nil
	}
	_, changed := fields[owedResultsSettlementField]
	delete(fields, owedResultsSettlementField)
	if errors.Is(cause, errMergeResultsNotSettled) {
		fields[owedResultsSettlementField] = json.RawMessage("true")
		changed = true
	}
	if payload[defaultBranchField] == "" {
		if branch := withBodyDefaultBranch(envelope, payload)[defaultBranchField]; branch != "" {
			fields[defaultBranchField], _ = json.Marshal(branch)
			changed = true
		}
	}
	if !changed {
		return envelope.Payload, nil
	}
	saved, err := json.Marshal(fields)
	return string(saved), err
}

func saveOwedEnvelope(ctx context.Context, pool *store.Pool, guid, subject, payload, lastError string, received time.Time) (bool, error) {
	fields, _ := readOwedPayload(payload)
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

const headRowHandBackLine = "dispatch delivery: a pull request's head row was not stored; handing the envelope back"

func (in *Intake) handBackOrOweDelivery(ctx context.Context, msg *nats.Msg, envelope *contracts.Envelope, cause error) deliverEnd {
	if ctx.Err() != nil {
		return deliverHandBack
	}
	handBack := "dispatch delivery: the timeline row was not stored; handing the envelope back"
	refused := false
	switch {
	case errors.Is(cause, errMergedHeadCINotKept):
		handBack = mergedHeadHandBackLine
	case errors.Is(cause, ErrHeadNotStored):
		handBack = headRowHandBackLine
	case errors.Is(cause, errResultsFactsNotStored) && !errors.Is(cause, errTimelineNotStored):
		handBack = "dispatch delivery: the results facts an event carries were not stored; handing the envelope back"
	default:
		refused = errors.Is(cause, githubapp.ErrRepositoryUnreadable) || errors.Is(cause, ErrRunRefused) || errors.Is(cause, errDeployNotInstalled) ||
			errors.Is(cause, errUnclassifiedPullRequest)
	}
	_, limited := githubapp.AsRateLimit(cause)
	if !limited && !refused && in.notStoredHandBack(msg, cause,
		"dispatch delivery: the delivery could not be applied in the attempts allowed; retaining the envelope for reconcile",
		handBack) == deliverHandBack {
		return deliverHandBack
	}
	writeCtx, cancel := context.WithTimeout(ctx, intakeMessageTimeout)
	defer cancel()
	shown := githubapp.ShownErr(cause)
	payload, err := payloadForOwedEnvelope(envelope, cause)
	var saved bool
	if err == nil {
		saved, err = saveOwedEnvelope(writeCtx, in.pool, envelope.SourceEventID, msg.Subject, payload, shown.Error(), envelopeReceivedAt(envelope))
	}
	if err != nil {
		delivered, _ := headWriteDeliveriesSpent(in.tuning.log, msg, in.tuning.headWriteMaxDeliveries)
		state := store.ReadSQLState(err)
		if state.DataException() || state.IntegrityConstraintViolation() || delivered >= 2*in.tuning.headWriteMaxDeliveries {
			in.tuning.log.Error("dispatch delivery: could not retain the owed envelope for reconcile",
				"delivery_guid", envelope.SourceEventID, "subject", msg.Subject, "deliveries", delivered, "error", err, "cause", shown)
			return deliverGiveUp
		}
		in.tuning.log.Error("dispatch delivery: could not retain the owed envelope; handing it back",
			"delivery_guid", envelope.SourceEventID, "subject", msg.Subject, "deliveries", delivered, "error", err)
		return deliverHandBack
	}
	if saved {
		in.tuning.log.Info("dispatch delivery: saved an envelope for reconcile",
			"delivery_guid", envelope.SourceEventID, "subject", msg.Subject, "error", shown)
	}
	return deliverAcknowledge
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
		err := r.replayOwedDelivery(withReceivedAt(withDeliveryID(readCtx, delivery.GUID), delivery.ReceivedAt), settings, &delivery, timeline)
		cancel()
		retry := errors.Is(err, errTimelineNotStored) || errors.Is(err, ErrHeadNotStored) ||
			errors.Is(err, errMergedHeadCINotKept) || errors.Is(err, errResultsFactsNotStored)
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
			update delivery_owed_envelopes set last_error = $2, next_attempt_at = $3, attempts = $4, payload = $5 where delivery_guid = $1`,
			failure.delivery.GUID, shown.Error(), next, attempts, string(failure.delivery.Payload)); err != nil {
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

func (r *Reconcile) replayOwedDelivery(ctx context.Context, settings *DeliverySettings, delivery *owedDelivery, timeline bool) error {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(delivery.Payload, &fields); err != nil {
		return err
	}
	payload := flatPayload(fields)
	switch payload["kind"] {
	case "pr":
		writer := pullRequestWriter{
			pool: r.pool, github: r.github, events: r.events, attributor: r.attributor,
			clock: r.clock, deadlines: clock.Real(), log: slog.Default(), mergedHeadRecords: r.mergedHeadRecords,
		}
		applied := settings
		if !timeline {
			applied = nil
		}
		settlementOwed := (timeline || settings == nil) && string(fields[owedResultsSettlementField]) == "true"
		if settlementOwed {
			writer.settler = r.resultsSettler
		}
		_, settled, err := writer.apply(ctx, applied, payload)
		if settlementOwed && r.resultsSettler == nil {
			err = errors.Join(err, resultsFactsNotStored(errMergeResultsNotSettled))
		}
		if settled {
			delete(fields, owedResultsSettlementField)
			saved, encodeErr := json.Marshal(fields)
			if encodeErr != nil {
				return errors.Join(err, resultsFactsNotStored(encodeErr))
			}
			delivery.Payload = saved
		}
		if err != nil {
			return err
		}
		if payload["action"] == "closed" && r.mergedHeadRecords == nil && (timeline || settings == nil) {
			return fmt.Errorf("%w: this server has no reader of the listener's CI records", errMergedHeadCINotKept)
		}
		return nil
	case "workflow":
		if !strings.EqualFold(payload["repo"], settings.DeployRepo) || !workflowPathIs(payload["path"], settings.DeployWorkflowPath) {
			return nil
		}
		_, err := storeDeployDelivery(ctx, r.clock, r.pool, r.github, *settings, payload)
		return err
	default:
		return fmt.Errorf("unexpected owed delivery kind %q", payload["kind"])
	}
}
