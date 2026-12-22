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

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	owedDeliveryBatch = 100
	// maxOwedBackoff bounds the wait between two replays of one saved delivery, so one GitHub keeps
	// refusing, such as a merge in a repository the App cannot read, costs about a read an hour.
	maxOwedBackoff = time.Hour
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

// saveOwedEnvelope saves an envelope for the replay, and reports whether this call saved it.
// received is when the listener received it; a zero one saves the moment of the save, so every
// replay of the envelope reads one receipt time.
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

// envelopeReceivedAt is when the listener received envelope (IssuedAt, contracts.NowMillis), zero
// where it names no time.
func envelopeReceivedAt(envelope *contracts.Envelope) time.Time {
	if envelope.IssuedAt <= 0 {
		return time.Time{}
	}
	return time.UnixMilli(envelope.IssuedAt)
}

// A failed GitHub delivery can come back through the sweep. Once the listener accepted it, only
// Dispatch can retry it. Release the consumer's slot once PostgreSQL takes over that retry, or once
// saving it has failed past its bound, when the delivery is lost.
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
	refused := errors.Is(cause, githubapp.ErrRepositoryUnreadable) || errors.Is(cause, ErrRunRefused) || errors.Is(cause, errDeployNotInstalled)
	if !limited && !refused && in.notStoredHandBack(msg, cause,
		"dispatch delivery: the delivery could not be applied in the attempts allowed; retaining the envelope for reconcile",
		handBack) {
		return true
	}
	// The handler may have run out of time. The write gets its own bound but still ends on stop.
	writeCtx, cancel := context.WithTimeout(ctx, intakeMessageTimeout)
	defer cancel()
	shown := githubapp.ShownErr(cause)
	saved, err := saveOwedEnvelope(writeCtx, in.pool, envelope.SourceEventID, msg.Subject, envelope.Payload, shown.Error(), envelopeReceivedAt(envelope))
	if err != nil {
		// A row PostgreSQL refuses is refused on every delivery, and a hand-back holds one of the
		// intake's in-flight slots, so neither kind of failure is handed back without end.
		delivered, _ := headWriteDeliveriesSpent(in.tuning.log, msg, in.tuning.headWriteMaxDeliveries)
		state := store.ReadSQLState(err)
		if state.DataException() || state.IntegrityConstraintViolation() || delivered >= 2*in.tuning.headWriteMaxDeliveries {
			in.tuning.log.Error("dispatch delivery: could not retain the owed envelope; acknowledging it, and the facts it carries are lost",
				"delivery_guid", envelope.SourceEventID, "subject", msg.Subject, "deliveries", delivered, "error", err, "cause", shown)
			return false
		}
		in.tuning.log.Error("dispatch delivery: could not retain the owed envelope; handing it back",
			"delivery_guid", envelope.SourceEventID, "subject", msg.Subject, "deliveries", delivered, "error", err)
		return true
	}
	if saved {
		in.tuning.log.Info("dispatch delivery: saved an envelope for reconcile",
			"delivery_guid", envelope.SourceEventID, "subject", msg.Subject, "error", shown)
	}
	return false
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

// owedFailure is a saved delivery whose replay failed, with the error that failed it.
type owedFailure struct {
	delivery owedDelivery
	err      error
}

// replayOwedDeliveries replays the saved deliveries that are due. A delivery that still fails is
// logged and waits out its own backoff (owedBackoff) without failing the pass: one merge GitHub
// refuses in a repository outside the deploy repository's installation would otherwise fail every
// pass, and leave the Delivery page's freshness row red, until the row expires. The error it
// answers is its own database's.
//
// A pass replays in two steps around the deploy repository's permission check, as the intake
// writes a pull request's head and its final head's CI runs whatever the settings say: before it,
// with timeline false, a saved pull request's head write and CI keep alone; after it, with
// timeline true, every saved delivery whole. With no settings saved there is no timeline to
// write, so the first step finishes a saved pull request. With settings, a pull request that fails
// the first step is returned, not backed off, and the second step replays it whole (kept): its
// timeline row does not wait on its head write or CI keep. A pass that ends before the second step
// backs the kept rows off itself (oweAgain).
//
// Due rows are taken in the order they fell due, so rows that keep failing, each pushed out by its
// backoff, leave room for newer ones.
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
	// Release the query connection before a replay tries to write through the pool.
	owed, err := pgx.CollectRows(rows, pgx.RowToStructByPos[owedDelivery])
	if err != nil || len(owed) == 0 {
		return nil, err
	}
	keepForTimeline := !timeline && settings != nil
	var failed []owedFailure
	// Do not start another row after the batch budget, but give each row its full read deadline.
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
			// The timeline step after the permission check finishes it.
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
		// A rate limit is no failure of the delivery, and the pass starts no other row against it.
		if limited {
			break
		}
	}
	return failed, nil
}

// oweAgain records a failed replay on its saved row: its error and its next attempt. A rate limit
// is no failure of the delivery: it waits two passes, uncounted.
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

// owedBackoff is the wait after a saved delivery's attempts-th failed replay: two passes, doubling
// with each failure up to maxOwedBackoff.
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
	switch payload["kind"] {
	case "pr":
		writer := pullRequestWriter{
			pool: r.pool, github: r.github, events: r.events, attributor: r.attributor,
			clock: r.clock, log: slog.Default(), mergedHeadRecords: r.mergedHeadRecords,
		}
		applied := settings
		if !timeline {
			applied = nil
		}
		if _, err := writer.apply(ctx, applied, payload); err != nil {
			return err
		}
		// keepMergedHeadCI keeps nothing without the listener's reader, so the saved merge
		// stays for a server that has one once its head and timeline rows are written.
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
