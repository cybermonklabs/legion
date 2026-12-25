package delivery

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/specresults"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/metrics"
)

const (
	owedDeliveryBatch = 100
	maxOwedBackoff    = time.Hour
)

type owedPayload struct {
	Kind   string `json:"kind"`
	Action string `json:"action"`
	Merged string `json:"merged"`
	Path   string `json:"path"`
	Repo   string `json:"repo"`
}

const lostEnvelopesMetric = "envoy_dispatch_delivery_envelopes_lost_total"

const (
	lostEnvelopeMissing         = "missing"
	lostEnvelopeArtifactExpired = "artifact_expired"
)

var (
	lostEnvelopeCounters sync.Map
	lostEnvelopeReasons  = [...]string{"unsaved", "expired", lostEnvelopeMissing, lostEnvelopeArtifactExpired}
	lostEnvelopeKinds    = [...]string{"ci_results", "pr", "workflow", "other"}
)

func lostEnvelopesCounter(registry *metrics.Registry) *metrics.Counter {
	if registry == nil {
		return nil
	}
	counter, _ := lostEnvelopeCounters.LoadOrStore(registry, sync.OnceValue(func() *metrics.Counter {
		counter := registry.NewCounter(lostEnvelopesMetric,
			"Envelopes the delivery intake owed and lost, or never received, by reason (unsaved: the owed table refused the envelope or stayed unreachable past twice the deliveries allowed, so the intake acknowledged it; expired: the delivery reconcile deleted it with its work still owed after 28 days; missing: the delivery reconcile found in the event store a CI-results run completed an hour ago or more that no read is recorded of; artifact_expired: a read of a CI-results run recorded in the last 7 days found its report expired) and kind (ci_results for a completed run of a CI-results workflow, pr, workflow or other); a lost or missing ci_results envelope of a repository a project defaults to requests a CI-results catch-up (ci_results_catchups)")
		for _, reason := range lostEnvelopeReasons {
			for _, kind := range lostEnvelopeKinds {
				counter.Declare([2]string{"reason", reason}, [2]string{"kind", kind})
			}
		}
		return counter
	}))
	return counter.(func() *metrics.Counter)()
}

func lostEnvelopeOf(raw string) (kind, ciResultsRepo string) {
	payload, ok := readOwedPayload(raw)
	switch {
	case !ok:
		return "other", ""
	case payload.Kind == "workflow" && payload.Action == "completed" && contracts.IsCIResultsPath(payload.Path):
		return "ci_results", payload.Repo
	case payload.Kind == "pr", payload.Kind == "workflow":
		return payload.Kind, ""
	}
	return "other", ""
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

func envelopeReceivedAt(envelope *contracts.Envelope) time.Time {
	if envelope.IssuedAt <= 0 {
		return time.Time{}
	}
	return time.UnixMilli(envelope.IssuedAt)
}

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
	case errors.Is(cause, errCIResultsPending):
		handBack = "dispatch delivery: a CI-results run is not completed at GitHub, so its read is pending; handing the envelope back"
	}
	_, limited := githubapp.AsRateLimit(cause)
	oweNow := errors.Is(cause, githubapp.ErrRepositoryUnreadable) || errors.Is(cause, ErrRunRefused) || errors.Is(cause, errDeployNotInstalled) ||
		errors.Is(cause, errCIResultsNotRead)
	if !limited && !oweNow && in.notStoredHandBack(msg, cause,
		"dispatch delivery: the delivery could not be applied in the attempts allowed; retaining the envelope for reconcile",
		handBack) {
		return true
	}
	writeCtx, cancel := context.WithTimeout(ctx, intakeMessageTimeout)
	defer cancel()
	shown := githubapp.ShownErr(cause)
	saved, err := saveOwedEnvelope(writeCtx, in.pool, envelope.SourceEventID, msg.Subject, envelope.Payload, shown.Error(), envelopeReceivedAt(envelope))
	if err != nil {
		delivered, _ := headWriteDeliveriesSpent(in.tuning.log, msg, in.tuning.headWriteMaxDeliveries)
		state := store.ReadSQLState(err)
		if state.DataException() || state.IntegrityConstraintViolation() || delivered >= 2*in.tuning.headWriteMaxDeliveries {
			in.tuning.log.Error("dispatch delivery: could not retain the owed envelope; acknowledging it, and the facts it carries are lost",
				"delivery_guid", envelope.SourceEventID, "subject", msg.Subject, "deliveries", delivered, "error", err, "cause", shown)
			in.loseOwedEnvelope(ctx, msg.Subject, envelope)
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

func (in *Intake) loseOwedEnvelope(ctx context.Context, subject string, envelope *contracts.Envelope) {
	kind, repo := lostEnvelopeOf(envelope.Payload)
	in.tuning.lostEnvelopes.Inc([2]string{"reason", "unsaved"}, [2]string{"kind", kind})
	if repo == "" {
		return
	}
	received := envelopeReceivedAt(envelope)
	if received.IsZero() {
		received = in.tuning.clock.Now()
	}
	since := received.Add(-CIResultsDeliveryReach)
	writeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), intakeMessageTimeout)
	defer cancel()
	requested, err := oweCIResultsCatchUps(writeCtx, in.pool, ciResultsLossOwedUnsaved, &since, repo, false)
	if err != nil {
		in.tuning.log.Error("dispatch delivery: could not request a CI-results catch-up for the CI-results envelope it acknowledged unsaved; its run stays unread until a catch-up of its repository is requested by hand",
			"delivery_guid", envelope.SourceEventID, "subject", subject, "repo", repo, "error", err)
		return
	}
	in.tuning.log.Warn("dispatch delivery: requested a CI-results catch-up for the CI-results envelope it acknowledged unsaved",
		"delivery_guid", envelope.SourceEventID, "subject", subject, "repo", repo, "since", since.UTC().Format(time.RFC3339), "catchups", requested)
}

type expiredEnvelope struct {
	GUID, Subject string
	OwedSince     time.Time
	LastError     string
	Payload       string
	ReceivedAt    time.Time
}

func expireOwedDeliveries(ctx context.Context, pool *store.Pool, cutoff time.Time, log *slog.Logger, lost *metrics.Counter) error {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer rollbackOnItsOwnContext(ctx, tx)
	rows, err := tx.Query(ctx, `
		delete from delivery_owed_envelopes where delivery_guid in (
			select delivery_guid from delivery_owed_envelopes where owed_since < $1
			order by owed_since, delivery_guid limit $2
		) returning delivery_guid, subject, owed_since, coalesce(last_error, ''), payload, received_at`, cutoff, owedDeliveryBatch)
	if err != nil {
		return err
	}
	expired, err := pgx.CollectRows(rows, pgx.RowToStructByPos[expiredEnvelope])
	if err != nil || len(expired) == 0 {
		return err
	}
	kinds := make([]string, len(expired))
	earliest := map[string]time.Time{}
	for i, envelope := range expired {
		var repo string
		kinds[i], repo = lostEnvelopeOf(envelope.Payload)
		if at, seen := earliest[repo]; repo != "" && (!seen || envelope.ReceivedAt.Before(at)) {
			earliest[repo] = envelope.ReceivedAt
		}
	}
	requested := make(map[string]int64, len(earliest))
	for repo, received := range earliest {
		since := received.Add(-CIResultsDeliveryReach)
		if requested[repo], err = oweCIResultsCatchUps(ctx, tx, ciResultsLossOwedExpired, &since, repo, false); err != nil {
			return fmt.Errorf("request a CI-results catch-up of %s for its expired CI-results envelopes: %w", repo, err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	for i, envelope := range expired {
		log.Error("dispatch delivery: owed envelope expired with its work still owed",
			"delivery_guid", envelope.GUID, "subject", envelope.Subject, "owed_since", envelope.OwedSince, "last_error", envelope.LastError)
		if lost != nil {
			lost.Inc([2]string{"reason", "expired"}, [2]string{"kind", kinds[i]})
		}
	}
	for repo, received := range earliest {
		log.Warn("dispatch delivery: requested a CI-results catch-up for the CI-results envelopes that expired owed",
			"repo", repo, "since", received.Add(-CIResultsDeliveryReach).UTC().Format(time.RFC3339), "catchups", requested[repo])
	}
	return nil
}

type owedDelivery struct {
	GUID       string
	Payload    []byte
	Attempts   int64
	ReceivedAt time.Time
	CIResults  bool
}

var ciResultsOwedSubjects = func() []string {
	patterns := make([]string, 0, len(ciResultsPaths))
	for _, path := range ciResultsPaths {
		file := strings.ReplaceAll(contracts.SanitizeSubjectSegment(path[strings.LastIndex(path, "/")+1:]), "_", `\_`)
		patterns = append(patterns, "%.workflow."+file+".completed")
	}
	return patterns
}()

var errOwedCIResultsFinal = errors.New("an owed CI-results envelope names a run no read can record")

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
		select delivery_guid, payload, attempts, received_at, subject like any($6::text[]) from delivery_owed_envelopes
		cross join lateral (select case when subject like any($6::text[]) then `+owedRunAt+` end as run_at) run
		where (owed_since >= $1 and next_attempt_at <= $2 and ($4 or kind = 'pr' or subject like any($6::text[]))) or delivery_guid = any($5)
		order by (run.run_at <= $7 and run.run_at > $8) is true desc, next_attempt_at, owed_since, delivery_guid
		limit $3`,
		now.Add(-BackfillWindow), now, owedDeliveryBatch+len(keptGUIDs), timeline && settings != nil, keptGUIDs, ciResultsOwedSubjects,
		now.Add(-(CIResultsRetention - CIResultsRetentionMargin)), now.Add(-CIResultsRetention))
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
		keep := keepForTimeline && !delivery.CIResults
		readCtx, cancel := context.WithTimeout(ctx, intakeMessageTimeout)
		err := r.replayOwedDelivery(withReceivedAt(withDeliveryID(readCtx, delivery.GUID), delivery.ReceivedAt), settings, delivery.Payload, timeline)
		cancel()
		retry := errors.Is(err, errTimelineNotStored) || errors.Is(err, ErrHeadNotStored) || errors.Is(err, errMergedHeadCINotKept)
		if err == nil && keep {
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
		if keep {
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
		if payload["action"] == "closed" && r.mergedHeadRecords == nil && (timeline || settings == nil) {
			return fmt.Errorf("%w: this server has no reader of the listener's CI records", errMergedHeadCINotKept)
		}
		return nil
	case "workflow":
		if payload["action"] == "completed" && contracts.IsCIResultsPath(payload["path"]) {
			return r.replayOwedCIResults(ctx, payload)
		}
		if settings == nil || !strings.EqualFold(payload["repo"], settings.DeployRepo) || !workflowPathIs(payload["path"], settings.DeployWorkflowPath) {
			return nil
		}
		_, err := storeDeployDelivery(ctx, r.clock, r.pool, r.github, *settings, payload)
		return err
	default:
		return fmt.Errorf("unexpected owed delivery kind %q", payload["kind"])
	}
}

func (r *Reconcile) replayOwedCIResults(ctx context.Context, payload map[string]string) error {
	read, project, key, taken, err := readCIResultsEnvelope(ctx, r.pool, r.ciResults, payload)
	switch {
	case !taken:
		return fmt.Errorf("%w: no project defaults to %s", errOwedCIResultsFinal, payload["repo"])
	case err == nil:
		if read.Outcome == specresults.ReadRecorded || read.Outcome == specresults.ReadRefused {
			r.logger().Info("dispatch delivery: read an owed CI-results run", "repo", key.Repository, "run_id", key.RunID, "attempt", key.Attempt,
				"project", project, "outcome", read.Outcome, "results", read.Results, "code", read.Code)
		}
		return nil
	case errors.Is(err, errCIResultsNotRead), errors.Is(err, errCIResultsPending), timelineFinal(err):
		return err
	}
	return fmt.Errorf("%w: %w", errOwedCIResultsFinal, err)
}
