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
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/retry"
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

func saveOwedEnvelope(ctx context.Context, db dbWriter, guid, subject, payload, lastError string, received time.Time) (bool, error) {
	fields, _ := readOwedPayload(payload)
	var receivedAt *time.Time
	if !received.IsZero() {
		receivedAt = &received
	}
	tag, err := db.Exec(ctx, `
		insert into delivery_owed_envelopes (delivery_guid, subject, payload, kind, action, last_error, received_at, owed_since, next_attempt_at)
		values ($1, $2, $3, $4, $5, $6, coalesce($7::timestamptz, statement_timestamp()), statement_timestamp(), statement_timestamp())
		on conflict (delivery_guid) do nothing`, guid, subject, payload, fields.Kind, fields.Action, lastError, receivedAt)
	return tag.RowsAffected() != 0, err
}

func owedSince(ctx context.Context, db store.Queryer, guid string) (time.Time, error) {
	var parked time.Time
	err := db.QueryRow(ctx, `select owed_since from delivery_owed_envelopes where delivery_guid = $1`, guid).Scan(&parked)
	if errors.Is(err, pgx.ErrNoRows) {
		return time.Time{}, nil
	}
	return parked, err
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
// (replayAuthorityOwedDeliveries), so a failed transaction leaves the envelope due for a later try.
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
	PendingRevocation  bool
	AwaitingRedelivery bool
}

type owedFailure struct {
	delivery owedDelivery
	err      error
}

var owedAuthorityKinds = []string{contracts.GitHubAuthorityKindRepository, contracts.GitHubAuthorityKindInstallation,
	contracts.GitHubAuthorityKindInstallationRepositories, contracts.GitHubAuthorityKindAuthorization}

func (r *Reconcile) replayOwedDeliveries(ctx context.Context, settings *DeliverySettings, now time.Time, timeline bool, kept []owedFailure) ([]owedFailure, error) {
	keptGUIDs := make([]string, 0, len(kept))
	for _, failure := range kept {
		keptGUIDs = append(keptGUIDs, failure.delivery.GUID)
	}
	rows, err := r.pool.Query(ctx, `
		select delivery_guid, payload, attempts, received_at, false,
			coalesce(kind = 'workflow' and last_error = $7, false)
		from delivery_owed_envelopes
		where not (kind = any($6)) and (((owed_since >= $1 or (kind = 'workflow' and last_error = $7))
			and next_attempt_at <= $2 and ($4 or kind = 'pr')) or delivery_guid = any($5))
		order by next_attempt_at, owed_since, delivery_guid limit $3`,
		now.Add(-BackfillWindow), now, owedDeliveryBatch+len(keptGUIDs), timeline && settings != nil,
		keptGUIDs, owedAuthorityKinds, errWorkflowRedeliveryOwed.Error())
	if err != nil {
		return nil, err
	}
	return r.replayOwedRows(ctx, rows, !timeline && settings != nil, func(ctx context.Context, delivery owedDelivery) error {
		return r.replayOwedDelivery(ctx, settings, delivery, timeline)
	})
}

func (r *Reconcile) replayAuthorityOwedDeliveries(ctx context.Context, now time.Time) error {
	rows, err := r.pool.Query(ctx, `
		select delivery_guid, payload, attempts, received_at, pending_revocation, false from (
			select delivery_guid, payload, attempts, received_at, false as pending_revocation, next_attempt_at, owed_since
			from delivery_owed_envelopes where kind = any($1) and next_attempt_at <= $2
			union all
			select p.delivery_guid, json_build_object('kind', $4::text, 'action', 'revoked', 'github_user_id', p.github_user_id::text)::text,
				p.attempts, p.received_at, true, p.next_attempt_at, p.received_at
			from github_revocations_pending p where p.next_attempt_at <= $2
			and not exists (select from delivery_owed_envelopes o where o.delivery_guid = p.delivery_guid)
		) as due
		order by next_attempt_at, owed_since, delivery_guid limit $3`,
		owedAuthorityKinds, now, owedDeliveryBatch, contracts.GitHubAuthorityKindAuthorization)
	if err != nil {
		return err
	}
	_, err = r.replayOwedRows(ctx, rows, false, func(ctx context.Context, delivery owedDelivery) error {
		return r.replayOwedAuthority(ctx, delivery.Payload)
	})
	return err
}

func (r *Reconcile) replayOwedRows(ctx context.Context, rows pgx.Rows, keepForTimeline bool, apply func(context.Context, owedDelivery) error) ([]owedFailure, error) {
	owed, err := pgx.CollectRows(rows, pgx.RowToStructByPos[owedDelivery])
	if err != nil || len(owed) == 0 {
		return nil, err
	}
	var failed []owedFailure
	var pendingErr error
	deadline := time.Now().Add(intakeMessageTimeout)
	for _, delivery := range owed {
		if time.Now().After(deadline) {
			break
		}
		readCtx, cancel := context.WithTimeout(ctx, intakeMessageTimeout)
		replay := withReceivedAt(withDeliveryID(readCtx, delivery.GUID), delivery.ReceivedAt)
		err := apply(replay, delivery)
		cancel()
		retry := errors.Is(err, errTimelineNotStored) || errors.Is(err, ErrHeadNotStored) || errors.Is(err, errMergedHeadCINotKept)
		if err == nil && keepForTimeline {
			continue
		}
		if err == nil || (!retry && timelineFinal(err)) {
			if !delivery.PendingRevocation {
				if _, err := duty.ExecFenced(ctx, r.pool, `delete from delivery_owed_envelopes where delivery_guid = $1`, delivery.GUID); err != nil {
					return failed, fmt.Errorf("clear owed delivery %s: %w", delivery.GUID, err)
				}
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
			if !delivery.PendingRevocation || ctx.Err() != nil {
				return failed, errors.Join(pendingErr, writeErr)
			}
			pendingErr = errors.Join(pendingErr, writeErr)
		}
		if limited {
			break
		}
	}
	return failed, pendingErr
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
		var err error
		if failure.delivery.PendingRevocation {
			_, err = duty.ExecFenced(ctx, r.pool, `update github_revocations_pending
				set next_attempt_at = $2, attempts = $3 where delivery_guid = $1`, failure.delivery.GUID, next, attempts)
		} else {
			_, err = duty.ExecFenced(ctx, r.pool, `update delivery_owed_envelopes
				set last_error = $2, next_attempt_at = $3, attempts = $4 where delivery_guid = $1`,
				failure.delivery.GUID, shown.Error(), next, attempts)
		}
		if err != nil {
			return fmt.Errorf("retain owed delivery %s: %w", failure.delivery.GUID, err)
		}
		slog.Warn("dispatch delivery: an owed envelope is still owed", "delivery_guid", failure.delivery.GUID,
			"attempts", attempts, "next_attempt_at", next, "error", shown)
	}
	return nil
}

func (r *Reconcile) owedBackoff(attempts int64) time.Duration {
	return retry.Backoff{Base: min(2*r.tickInterval(), maxOwedBackoff), Cap: maxOwedBackoff}.Ceiling(int(attempts))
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
	default:
		return fmt.Errorf("unexpected owed delivery kind %q", payload["kind"])
	}
}

func (r *Reconcile) replayOwedAuthority(ctx context.Context, raw []byte) error {
	var payload struct {
		Kind string `json:"kind"`
		Repo string `json:"repo"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return err
	}
	if !contracts.IsGitHubAuthorityKind(payload.Kind) {
		return fmt.Errorf("unexpected owed GitHub authority kind %q", payload.Kind)
	}
	envelope := &contracts.Envelope{Source: "github", SourceEventID: deliveryIDOf(ctx), Payload: string(raw)}
	return applyGitHubAuthority(ctx, r.pool, r.events, r.logger(), envelope, payload.Repo, owedReadWithin(intakeMessageTimeout))
}
