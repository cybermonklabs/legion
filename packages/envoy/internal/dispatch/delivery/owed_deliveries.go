package delivery

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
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
	owedDeliveryBatch = 100
	maxOwedBackoff    = time.Hour
)

var errWorkflowRedeliveryOwed = errors.New("workflow delivery awaits stream redelivery after its route changed")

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

// owedSince is the time the intake parked delivery guid in delivery_owed_envelopes (owed_since),
// and whether a row owes it. A read that fails answers no row, with its error.
func owedSince(ctx context.Context, pool *store.Pool, guid string) (time.Time, bool, error) {
	var parked time.Time
	err := pool.QueryRow(ctx, `select owed_since from delivery_owed_envelopes where delivery_guid = $1`, guid).Scan(&parked)
	if errors.Is(err, pgx.ErrNoRows) {
		return time.Time{}, false, nil
	}
	return parked, err == nil, err
}

func matchingOwedWorkflow(ctx context.Context, pool *store.Pool, guid string, payload map[string]string) (string, bool, error) {
	if guid == "" {
		return "", false, nil
	}
	var raw string
	var awaitingRedelivery bool
	err := pool.QueryRow(ctx, `select payload, coalesce(last_error = $2, false)
		from delivery_owed_envelopes where delivery_guid = $1 and kind = 'workflow'`,
		guid, errWorkflowRedeliveryOwed.Error()).Scan(&raw, &awaitingRedelivery)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal([]byte(raw), &fields) != nil {
		return "", false, nil
	}
	parked := flatPayload(fields)
	if parked["kind"] == "workflow" && strings.EqualFold(parked["repo"], payload["repo"]) &&
		sameWorkflow(parked["path"], payload["path"]) && parked["run_id"] == payload["run_id"] &&
		parked["run_attempt"] == payload["run_attempt"] && parked["action"] == payload["action"] {
		return raw, awaitingRedelivery, nil
	}
	return "", false, nil
}

func clearHandledWorkflowDebt(ctx context.Context, pool *store.Pool, settings DeliverySettings, kind DeliveryRunKind, payload map[string]string) error {
	guid := deliveryIDOf(ctx)
	raw, _, err := matchingOwedWorkflow(ctx, pool, guid, payload)
	if err != nil {
		return fmt.Errorf("read owed workflow %s: %w", guid, err)
	}
	if raw == "" {
		return nil
	}
	runID, err := strconv.ParseInt(payload["run_id"], 10, 64)
	if err != nil {
		return err
	}
	tx, err := beginWindowWrite(ctx, pool)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `delete from delivery_owed_envelopes
		where delivery_guid = $1 and kind = 'workflow' and payload = $2
			and exists (select 1 from delivery_runs where repo = $3 and run_id = $4 and kind = $5)
			and exists (select 1 from delivery_settings where singleton and deploy_repo = $3
				and deploy_workflow_path = $6 and pr_checks_workflow_path = $7)`,
		guid, raw, settings.DeployRepo, runID, string(kind), settings.DeployWorkflowPath, settings.PRChecksWorkflowPath); err != nil {
		return fmt.Errorf("clear handled workflow debt %s: %w", guid, err)
	}
	return tx.Commit(ctx)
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
	saved, err := saveOwedEnvelope(writeCtx, in.pool, envelope.SourceEventID, msg.Subject, envelope.Payload, shown.Error(), envelopeReceivedAt(envelope))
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

// expireOwedDeliveries deletes the owed envelopes parked before cutoff, up to owedDeliveryBatch a
// pass, and logs each at ERROR with its last error. It keeps an authority envelope
// (owedAuthorityKinds) whatever its age: a revocation it deleted would leave the user's
// connections and reader proofs standing. The reconcile replays such an envelope until it applies
// (replayOwedDeliveries), so one whose transaction never succeeds stays owed, and is tried again
// once each maxOwedBackoff.
func expireOwedDeliveries(ctx context.Context, pool *store.Pool, cutoff time.Time, log *slog.Logger) error {
	rows, err := pool.Query(ctx, `
		delete from delivery_owed_envelopes where delivery_guid in (
			select delivery_guid from delivery_owed_envelopes where owed_since < $1 and not (kind = any($3))
				and (kind <> 'workflow' or last_error is distinct from $4)
			order by owed_since, delivery_guid limit $2
		) returning delivery_guid, subject, owed_since, coalesce(last_error, '')`,
		cutoff, owedDeliveryBatch, owedAuthorityKinds, errWorkflowRedeliveryOwed.Error())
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
	GUID               string
	Payload            []byte
	Attempts           int64
	ReceivedAt         time.Time
	OwedSince          time.Time
	AwaitingRedelivery bool
}

type connectionsWrittenByKey struct{}

// withConnectionsWrittenBy carries, for an envelope the intake parked, the time of the park
// (delivery_owed_envelopes.owed_since): in the reconcile's replay, and in a delivery of the
// envelope after the park (Intake.applyGitHubAuthority). A parked revocation then ends only the
// connections linked by that time (store.GitHubAuthorityChange.ConnectionsWrittenBy). A delivery
// of an envelope no row owes carries none, nor does one whose read of the row failed or did not
// answer within owedReadWithin, so a revocation it delivers ends every connection of its user.
func withConnectionsWrittenBy(ctx context.Context, parked time.Time) context.Context {
	return context.WithValue(ctx, connectionsWrittenByKey{}, parked)
}

// connectionsWrittenBy is the time withConnectionsWrittenBy carries, zero when ctx carries none.
func connectionsWrittenBy(ctx context.Context) time.Time {
	parked, _ := ctx.Value(connectionsWrittenByKey{}).(time.Time)
	return parked
}

type owedFailure struct {
	delivery owedDelivery
	err      error
}

// owedAuthorityKinds are the kinds of a GitHub authority envelope, which the intake parks once the
// envelope's age reaches envelopeParkAge (githubAuthorityHandBack). Their replay reads no setting,
// so every pass replays them, with or without settings, and whatever their age: the expiry keeps
// them (expireOwedDeliveries), and the replay selects them also when they were parked before
// BackfillWindow.
var owedAuthorityKinds = []string{contracts.GitHubAuthorityKindRepository, contracts.GitHubAuthorityKindInstallation,
	contracts.GitHubAuthorityKindInstallationRepositories, contracts.GitHubAuthorityKindAuthorization}

func (r *Reconcile) replayOwedDeliveries(ctx context.Context, settings *DeliverySettings, now time.Time, timeline bool, kept []owedFailure) ([]owedFailure, error) {
	keptGUIDs := make([]string, 0, len(kept))
	for _, failure := range kept {
		keptGUIDs = append(keptGUIDs, failure.delivery.GUID)
	}
	rows, err := r.pool.Query(ctx, `
		select delivery_guid, payload, attempts, received_at, owed_since,
			coalesce(kind = 'workflow' and last_error = $7, false)
		from delivery_owed_envelopes
		where ((owed_since >= $1 or kind = any($6) or (kind = 'workflow' and last_error = $7))
			and next_attempt_at <= $2 and ($4 or kind = 'pr' or kind = any($6))) or delivery_guid = any($5)
		order by next_attempt_at, owed_since, delivery_guid limit $3`,
		now.Add(-BackfillWindow), now, owedDeliveryBatch+len(keptGUIDs), timeline && settings != nil,
		keptGUIDs, owedAuthorityKinds, errWorkflowRedeliveryOwed.Error())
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
		replay := withConnectionsWrittenBy(withReceivedAt(withDeliveryID(readCtx, delivery.GUID), delivery.ReceivedAt), delivery.OwedSince)
		err := r.replayOwedDelivery(replay, settings, delivery, timeline)
		cancel()
		retry := errors.Is(err, errTimelineNotStored) || errors.Is(err, ErrHeadNotStored) || errors.Is(err, errMergedHeadCINotKept)
		// A pull request applied without the timeline stays owed for the timeline pass, which
		// applies it with the settings. An authority event has no timeline part.
		if fields, _ := readOwedPayload(string(delivery.Payload)); err == nil && keepForTimeline && !contracts.IsGitHubAuthorityKind(fields.Kind) {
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

func (r *Reconcile) replayOwedDelivery(ctx context.Context, settings *DeliverySettings, delivery owedDelivery, timeline bool) error {
	raw := delivery.Payload
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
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
		if _, err := writer.apply(ctx, applied, payload); err != nil {
			return err
		}
		if payload["action"] == "closed" && r.mergedHeadRecords == nil && (timeline || settings == nil) {
			return fmt.Errorf("%w: this server has no reader of the listener's CI records", errMergedHeadCINotKept)
		}
		return nil
	case "workflow":
		if delivery.AwaitingRedelivery {
			return errWorkflowRedeliveryOwed
		}
		kind := workflowRunKind(settings, payload)
		if kind != DeliveryRunKindDeploy {
			runID, idErr := strconv.ParseInt(payload["run_id"], 10, 64)
			if kind != "" && idErr == nil {
				_, handled, err := workflowDeliveryReceipt(ctx, r.pool, settings.DeployRepo, runID, kind, payload)
				if err != nil {
					slog.Warn("dispatch delivery: could not verify local proof for an owed workflow", "delivery_guid", delivery.GUID, "error", err)
				} else if handled {
					return nil
				}
			}
			return errWorkflowRedeliveryOwed
		}
		_, err := storeWorkflowDelivery(ctx, r.clock, r.pool, r.github, *settings, kind, payload)
		return deployTimelineRetry(err, payload["repo"], *settings)
	case contracts.GitHubAuthorityKindRepository, contracts.GitHubAuthorityKindInstallation,
		contracts.GitHubAuthorityKindInstallationRepositories, contracts.GitHubAuthorityKindAuthorization:
		envelope := &contracts.Envelope{Source: "github", SourceEventID: deliveryIDOf(ctx), Payload: string(raw)}
		return applyGitHubAuthority(ctx, r.pool, r.events, slog.Default(), envelope, payload["repo"])
	default:
		return fmt.Errorf("unexpected owed delivery kind %q", payload["kind"])
	}
}
