package api

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"golang.org/x/sync/semaphore"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/listenerwire"
)

// NativeRemoval is how a follow removal reaches catch-up and the sessions' transfer states where the
// native removal step is on: the creation time of the transfer bucket (KV_envoy_transfers), one
// session's transfer state, and catch-up's removal of the session's native contexts for the removed
// topics. It holds no test of whether a session id can be native: catch-up alone decides that, and
// answers ErrNotNative. Deps.NativeRemoval is nil in a process that builds none; there a removal
// whose step reads on stays pending and answers 503.
type NativeRemoval interface {
	TransferBucket(ctx context.Context) (created time.Time, present bool, err error)
	Transfer(ctx context.Context, sessionID string) (TransferState, error)
	Remove(ctx context.Context, request NativeRemovalRequest) (NativeRemovalResult, error)
}

// TransferState is a session's state in the transfer bucket, as NativeRemoval.Transfer reads it.
type TransferState int

const (
	TransferAbsent TransferState = iota
	TransferNoBucket
	TransferPrepared
	TransferCommitted
	TransferOpen
	TransferActivated
	TransferAborted
)

// The answers of NativeRemoval that are no result.
var (
	// ErrTransferUnreadable is a transfer read that failed, a permission refusal among them.
	ErrTransferUnreadable = errors.New("the session's transfer state could not be read")
	// ErrNoResponders is a removal request that NATS found no responder for.
	ErrNoResponders = errors.New("catch-up's removal found no responders")
	// ErrNativeTimeout is a removal request that got no answer within its wait.
	ErrNativeTimeout = errors.New("catch-up did not answer the removal within its wait")
	// ErrNotNative is catch-up's not_native: the session cannot be native, so it holds no native
	// context.
	ErrNotNative = errors.New("catch-up answered that the session cannot be native")
	// ErrNativePermission is a removal request, or its reply subject, that NATS refused for
	// permission: an outage that a grant fixes, never catch-up's own refusal.
	ErrNativePermission = errors.New("NATS refused the removal's request or its reply subject for permission")
)

// NativeUnavailableError is catch-up's unavailable: it could not remove now, and names when to ask
// again where it does.
type NativeUnavailableError struct {
	RetryAfter time.Duration
}

func (e *NativeUnavailableError) Error() string {
	return fmt.Sprintf("catch-up answered unavailable (retry after %s)", e.RetryAfter)
}

// NativeRefusedError is catch-up's final refusal of a removal, other than not_native.
type NativeRefusedError struct {
	Code, Reason string
}

func (e *NativeRefusedError) Error() string {
	return fmt.Sprintf("catch-up refused the removal: %s: %s", e.Code, e.Reason)
}

// AskerKind is who asked for a removal, as catch-up is told.
type AskerKind int

const (
	AskerPerson AskerKind = iota + 1
	AskerSession
)

// Wire is the kind's spelling on catch-up's request and in subscription.removed.
func (k AskerKind) Wire() string {
	switch k {
	case AskerPerson:
		return "person"
	case AskerSession:
		return "session"
	default:
		return ""
	}
}

// Asker is who asked for a removal: a person by id, or the session whose own credential asked.
type Asker struct {
	Kind AskerKind
	ID   string
}

// NativeRemovalRequest is catch-up's removal: the session, the topics to remove from its native
// contexts, the change id catch-up applies once in each context, and who asked.
type NativeRemovalRequest struct {
	SessionID string
	Topics    []string
	Change    string
	Asker     Asker
}

// NativeRemovalResult is catch-up's success: how many contexts it removed the topics from, which may
// be zero, and its sequence where its answer carried one.
type NativeRemovalResult struct {
	Contexts uint64
	Seq      *uint64
}

const removalChangeTag = "dispatch.subscription.remove_requested.change.v1"

func removalChangeID(requestID int64, createdAt time.Time) string {
	digest := sha256.New()
	for _, part := range []string{
		removalChangeTag, strconv.FormatInt(requestID, 10), createdAt.UTC().Format("2006-01-02T15:04:05.000000Z"),
	} {
		var length [4]byte
		binary.BigEndian.PutUint32(length[:], uint32(len(part)))
		digest.Write(length[:])
		digest.Write([]byte(part))
	}
	return hex.EncodeToString(digest.Sum(nil)[:16])
}

func askerOf(stored model.Actor, sessionID string) (Asker, bool) {
	switch {
	case stored.Kind == "user" && stored.Proven && stored.ID != "":
		return Asker{Kind: AskerPerson, ID: stored.ID}, true
	case stored.Kind == "session" && stored.Proven && stored.ID != "" && stored.ID == sessionID:
		return Asker{Kind: AskerSession, ID: stored.ID}, true
	default:
		return Asker{}, false
	}
}

type transferRoute int

const (
	routeNoTransfer transferRoute = iota
	routeActivated
	routeTransfer
	routeTransferBucket
)

type transferRead struct {
	State         TransferState
	Err           error
	Sighted       bool
	BucketChanged bool
}

func routeTransferRead(read transferRead) transferRoute {
	switch {
	case read.Err != nil:
		return routeTransfer
	case read.State == TransferNoBucket:
		if read.Sighted {
			return routeTransferBucket
		}
		return routeNoTransfer
	case read.BucketChanged:
		return routeTransferBucket
	case read.State == TransferAbsent || read.State == TransferAborted:
		return routeNoTransfer
	case read.State == TransferActivated:
		return routeActivated
	default:
		return routeTransfer
	}
}

type pendingRemoval struct {
	RequestID      int64
	CreatedAt      time.Time
	Owner          owner
	SessionID      string
	Topics         []string
	By             model.Actor
	NoLegacyFollow bool
}

func (p pendingRemoval) change() string { return removalChangeID(p.RequestID, p.CreatedAt) }

const pendingRemovalColumns = `e.id, e.created_at, e.issue_key, e.artifact_id, e.payload`

func scanPendingRemoval(row pgx.Row) (pendingRemoval, error) {
	var (
		record     pendingRemoval
		issueKey   *string
		artifactID *string
		payload    []byte
	)
	if err := row.Scan(&record.RequestID, &record.CreatedAt, &issueKey, &artifactID, &payload); err != nil {
		return pendingRemoval{}, err
	}
	var stored subscriptionRemovedPayload
	if err := json.Unmarshal(payload, &stored); err != nil {
		return pendingRemoval{}, fmt.Errorf("read removal record %d: %w", record.RequestID, err)
	}
	record.Owner = ownerOf(issueKey, artifactID)
	record.SessionID, record.Topics, record.By, record.NoLegacyFollow = stored.SessionID, stored.Topics, stored.By, stored.NoLegacyFollow
	return record, nil
}

type removalBounds struct {
	legacy, transfer, catchUp time.Duration
	lockWait                  time.Duration
	sweep                     bool
}

var (
	removalRequestBounds = removalBounds{transfer: time.Second, catchUp: time.Second, lockWait: time.Second}
	removalSweepBounds   = removalBounds{legacy: 2 * time.Second, transfer: time.Second, catchUp: 10 * time.Second, sweep: true}
)

type removalEnd int

const (
	removalPending removalEnd = iota
	removalCompleted
	removalRefused
	removalSkipped
)

const (
	removalCauseNoResponders   = "no_responders"
	removalCauseTimeout        = "timeout"
	removalCauseUnavailable    = "unavailable"
	removalCauseLegacy         = "legacy"
	removalCauseTransfer       = "transfer"
	removalCauseTransferBucket = "transfer_bucket"
	removalCauseBusy           = "busy"
	removalCausePermission     = "permission"
	removalCauseNoCatchUp      = "no_catch_up"
	removalCauseStepTurnedOn   = "step_turned_on"
)

type removalOutcome struct {
	end         removalEnd
	cause       string
	retryAfter  time.Duration
	timedOut    bool
	code        string
	reason      string
	noneRemoved bool
	event       *model.Event
}

func pendingOutcome(cause string) removalOutcome {
	return removalOutcome{end: removalPending, cause: cause}
}

type removalHooks struct {
	beforeCompletion func(ctx context.Context, record pendingRemoval)
	beforeRefusal    func(ctx context.Context, record pendingRemoval)
	afterRead        func(context.Context, pendingRemoval, bool)
}

type removalMarks struct {
	unavailable, overdue, refused *metrics.Counter
}

type serverRemovalState struct {
	removalLocks *semaphore.Weighted
	removalMarks removalMarks
	removalHooks removalHooks
}

const (
	removalUnavailableMetric      = "envoy_dispatch_follow_removal_unavailable_total"
	followRemovalNoRespondersLine = "dispatch: follow removal unavailable: catch-up found no responders for the removal"
	removalsOverdueMetric         = "envoy_dispatch_follow_removals_overdue_total"
	followRemovalOverdueLine      = "dispatch: follow removal overdue: still pending one sweep interval after its first answer"
	removalsRefusedMetric         = "envoy_dispatch_follow_removals_refused_total"
	followRemovalRefusedLine      = "dispatch: follow removal refused: subscription.remove_refused recorded"
)

var removalRefusedCodes = []string{
	string(listenerwire.CatchupRefusalTransferPending), string(listenerwire.CatchupRefusalRetired),
	string(listenerwire.CatchupRefusalUnknown), string(listenerwire.CatchupRefusalRestrictedLane),
	string(listenerwire.CatchupRefusalSubjectNotVisible), string(listenerwire.CatchupRefusalOtherProject),
	string(listenerwire.CatchupRefusalCopyNotFound), string(listenerwire.CatchupRefusalBadRequest),
	apicode.OAuthScopeRequired.Name(),
}

func registerRemovalMarks(registry *metrics.Registry) removalMarks {
	if registry == nil {
		return removalMarks{}
	}
	marks := removalMarks{
		unavailable: registry.NewCounter(removalUnavailableMetric,
			"Subscriber DELETEs answered 503 because catch-up's removal found no responders"),
		overdue: registry.NewCounter(removalsOverdueMetric,
			"Follow removals still pending one sweep interval after their first answer, each counted once"),
		refused: registry.NewCounter(removalsRefusedMetric,
			"Follow removals ended with subscription.remove_refused, by code"),
	}
	marks.unavailable.Declare([2]string{"cause", removalCauseNoResponders})
	marks.overdue.Declare()
	for _, code := range removalRefusedCodes {
		marks.refused.Declare([2]string{"code", code})
	}
	return marks
}

func (s *server) advanceRemoval(
	ctx context.Context, step TurnOnState, record pendingRemoval, completer model.Actor, bounds removalBounds,
) (removalOutcome, error) {
	if err := s.markRemovalAttempt(ctx, record.RequestID); err != nil {
		return removalOutcome{}, err
	}
	if hook := s.removalHooks.afterRead; hook != nil {
		hook(ctx, record, bounds.sweep)
	}
	if !step.On() {
		if outcome, _, stop, err := s.runLegacyPart(ctx, record, completer, bounds); err != nil || stop {
			return outcome, err
		}
		return s.completeSubscriptionRemoval(ctx, record, completer, step, nil, false)
	}
	asker, ok := askerOf(record.By, record.SessionID)
	if !ok {
		return s.refuseRemoval(ctx, record, completer, apicode.OAuthScopeRequired.Name(),
			"the removal's stored actor proves no session of its own and holds no person scope")
	}
	remover := s.deps.NativeRemoval
	if remover == nil {
		return pendingOutcome(removalCauseNoCatchUp), nil
	}
	sighted, err := s.transfersSighting(ctx)
	if err != nil {
		return removalOutcome{}, err
	}
	route, timedOut := s.readTransferRoute(ctx, remover, record.SessionID, sighted, bounds.transfer)
	if outcome, stop := transferRouteOutcome(route, timedOut); stop {
		return outcome, nil
	}
	if route != routeActivated {
		outcome, wrote, stop, err := s.runLegacyPart(ctx, record, completer, bounds)
		if err != nil || stop {
			return outcome, err
		}
		if wrote {
			second, timedOut := s.readTransferRoute(ctx, remover, record.SessionID, sighted, bounds.transfer)
			if second == routeActivated {
				second = routeTransfer
			}
			if outcome, stop := transferRouteOutcome(second, timedOut); stop {
				return outcome, nil
			}
		}
	}
	return s.askCatchUp(ctx, step, remover, record, completer, asker, bounds)
}

func transferRouteOutcome(route transferRoute, timedOut bool) (removalOutcome, bool) {
	switch route {
	case routeTransfer:
		outcome := pendingOutcome(removalCauseTransfer)
		outcome.timedOut = timedOut
		return outcome, true
	case routeTransferBucket:
		outcome := pendingOutcome(removalCauseTransferBucket)
		outcome.timedOut = timedOut
		return outcome, true
	default:
		return removalOutcome{}, false
	}
}

func (s *server) askCatchUp(
	ctx context.Context, step TurnOnState, remover NativeRemoval, record pendingRemoval, completer model.Actor, asker Asker,
	bounds removalBounds,
) (removalOutcome, error) {
	request := NativeRemovalRequest{SessionID: record.SessionID, Topics: record.Topics, Change: record.change(), Asker: asker}
	callCtx, cancel := s.clock().WithTimeout(ctx, bounds.catchUp)
	result, err := remover.Remove(callCtx, request)
	expired := errors.Is(callCtx.Err(), context.DeadlineExceeded)
	cancel()
	var unavailable *NativeUnavailableError
	var refused *NativeRefusedError
	switch {
	case err == nil:
		return s.completeSubscriptionRemoval(ctx, record, completer, step,
			&nativeCompletion{asker: asker, change: request.Change, seq: result.Seq, noneRemoved: result.Contexts == 0}, false)
	case errors.Is(err, ErrNotNative):
		return s.completeSubscriptionRemoval(ctx, record, completer, step,
			&nativeCompletion{asker: asker, change: request.Change, noneRemoved: true}, false)
	case errors.Is(err, ErrNoResponders):
		return pendingOutcome(removalCauseNoResponders), nil
	case errors.Is(err, ErrNativeTimeout) || expired:
		outcome := pendingOutcome(removalCauseTimeout)
		outcome.timedOut = true
		return outcome, nil
	case errors.Is(err, ErrNativePermission):
		s.log().Warn("dispatch: NATS refused a follow removal's request to catch-up for permission; the removal stays pending",
			"request_event_id", record.RequestID, "session", record.SessionID, "error", err)
		return pendingOutcome(removalCausePermission), nil
	case errors.As(err, &unavailable):
		outcome := pendingOutcome(removalCauseUnavailable)
		outcome.retryAfter = unavailable.RetryAfter
		return outcome, nil
	case errors.As(err, &refused):
		return s.refuseRemoval(ctx, record, completer, refused.Code, refused.Reason)
	default:
		s.log().Warn("dispatch: catch-up's removal failed; the removal stays pending",
			"request_event_id", record.RequestID, "session", record.SessionID, "error", err)
		return pendingOutcome(removalCauseUnavailable), nil
	}
}

type nativeCompletion struct {
	asker       Asker
	change      string
	seq         *uint64
	noneRemoved bool
}

func (s *server) readTransferRoute(
	ctx context.Context, remover NativeRemoval, sessionID string, sighted *time.Time, bound time.Duration,
) (transferRoute, bool) {
	readCtx, cancel := s.clock().WithTimeout(ctx, bound)
	defer cancel()
	state, err := remover.Transfer(readCtx, sessionID)
	read := transferRead{State: state, Err: err, Sighted: sighted != nil}
	if err == nil && sighted != nil && state != TransferNoBucket {
		created, present, err := remover.TransferBucket(readCtx)
		read.Err = err
		read.BucketChanged = err == nil && (!present || !created.Truncate(time.Microsecond).Equal(*sighted))
	}
	expired := errors.Is(readCtx.Err(), context.DeadlineExceeded)
	if read.Err != nil {
		s.log().Warn("dispatch: a follow removal's transfer read failed; the removal stays pending",
			"session", sessionID, "error", read.Err)
	}
	return routeTransferRead(read), expired
}

func (s *server) transfersSighting(ctx context.Context) (*time.Time, error) {
	var created time.Time
	err := s.deps.Store.Pool.QueryRow(ctx, `select created_at from envoy_transfers_sighting`).Scan(&created)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read the transfer bucket's sighting: %w", err)
	}
	return &created, nil
}

const removalLegacyDoneRead = `
	select count(*) from events
	where type = 'subscription.remove_legacy_done' and (payload ->> 'request_event_id')::bigint = $1`

func (s *server) runLegacyPart(
	ctx context.Context, record pendingRemoval, completer model.Actor, bounds removalBounds,
) (outcome removalOutcome, wrote, stop bool, err error) {
	busy := pendingOutcome(removalCauseBusy)
	if bounds.sweep {
		busy = removalOutcome{end: removalSkipped, cause: removalCauseBusy}
	}
	if !s.removalLocks.TryAcquire(1) {
		return busy, false, true, nil
	}
	defer s.removalLocks.Release(1)
	if s.deps.Envoy == nil {
		return pendingOutcome(removalCauseLegacy), false, true, nil
	}
	var listenerErr error
	timedOut := false
	lockErr := s.deps.Store.WithSessionKeyPair(ctx, store.FollowRemovalLockNamespace, strconv.FormatInt(record.RequestID, 10), bounds.lockWait,
		func(ctx context.Context, conn *pgxpool.Conn) error {
			var count int
			if err := conn.QueryRow(ctx, removalLegacyDoneRead, record.RequestID).Scan(&count); err != nil {
				return fmt.Errorf("read the legacy part of removal %d: %w", record.RequestID, err)
			}
			if count > 0 {
				return nil
			}
			callCtx, cancel := ctx, context.CancelFunc(func() {})
			if bounds.legacy > 0 {
				callCtx, cancel = s.clock().WithTimeout(ctx, bounds.legacy)
			}
			_, listenerErr = s.deps.Envoy.Unsubscribe(callCtx, record.SessionID, record.Topics)
			timedOut = listenerErr != nil && errors.Is(callCtx.Err(), context.DeadlineExceeded)
			cancel()
			if listenerErr != nil {
				return nil
			}
			wrote = true
			return pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
				if err := s.deps.Events.LockOwners(ctx, tx, record.Owner.event("", completer, nil)); err != nil {
					return err
				}
				_, err := s.appendEvent(ctx, tx, record.Owner.event("subscription.remove_legacy_done", completer,
					subscriptionRemoveLegacyDonePayload{RequestEventID: record.RequestID}))
				return err
			})
		})
	switch {
	case errors.Is(lockErr, store.ErrSessionKeyPairHeld):
		return busy, false, true, nil
	case lockErr != nil:
		return removalOutcome{}, false, true, lockErr
	case listenerErr != nil:
		s.log().Warn("dispatch: a follow removal's listener call failed; the removal stays pending",
			"request_event_id", record.RequestID, "session", record.SessionID, "error", listenerErr)
		outcome = pendingOutcome(removalCauseLegacy)
		outcome.timedOut = timedOut
		outcome.reason = listenerErr.Error()
		return outcome, false, true, nil
	default:
		return removalOutcome{}, wrote, false, nil
	}
}

func (s *server) markRemovalAttempt(ctx context.Context, requestID int64) error {
	tx, err := s.begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if err := upsertRemovalAttempt(ctx, tx, requestID); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func upsertRemovalAttempt(ctx context.Context, tx pgx.Tx, requestID int64) error {
	if _, err := tx.Exec(ctx, `
		insert into subscription_removal_attempts (request_event_id, first_answered_at, last_tried_at)
		values ($1, now(), clock_timestamp())
		on conflict (request_event_id) do update set last_tried_at = excluded.last_tried_at
	`, requestID); err != nil {
		return fmt.Errorf("record an attempt of removal %d: %w", requestID, err)
	}
	return nil
}

type removalEnding struct {
	ended       bool
	removed     bool
	code        string
	noneRemoved bool
}

func readRemovalEnding(ctx context.Context, q queryer, requestID int64) (removalEnding, error) {
	var (
		typ         string
		code        *string
		noneRemoved bool
	)
	err := q.QueryRow(ctx, `
		select type, payload ->> 'code', coalesce((payload ->> 'none_removed')::boolean, false) from events
		where type in ('subscription.removed', 'subscription.remove_refused')
		  and (payload ->> 'request_event_id')::bigint = $1
		order by id
		limit 1
	`, requestID).Scan(&typ, &code, &noneRemoved)
	if errors.Is(err, pgx.ErrNoRows) {
		return removalEnding{}, nil
	}
	if err != nil {
		return removalEnding{}, fmt.Errorf("read the end of removal %d: %w", requestID, err)
	}
	ending := removalEnding{ended: true, removed: typ == "subscription.removed", noneRemoved: noneRemoved}
	if code != nil {
		ending.code = *code
	}
	return ending, nil
}

func endedOutcome(ending removalEnding) removalOutcome {
	if ending.removed {
		return removalOutcome{end: removalCompleted, noneRemoved: ending.noneRemoved}
	}
	return removalOutcome{end: removalRefused, code: ending.code}
}

// refuseRemoval is the one function that appends subscription.remove_refused: it ends record under
func (s *server) refuseRemoval(ctx context.Context, record pendingRemoval, completer model.Actor, code, reason string) (removalOutcome, error) {
	if hook := s.removalHooks.beforeRefusal; hook != nil {
		hook(ctx, record)
	}
	tx, err := s.begin(ctx)
	if err != nil {
		return removalOutcome{}, err
	}
	defer tx.Rollback(ctx)
	if err := s.deps.Events.LockOwners(ctx, tx, record.Owner.event("", completer, nil)); err != nil {
		return removalOutcome{}, err
	}
	ending, err := readRemovalEnding(ctx, tx, record.RequestID)
	if err != nil {
		return removalOutcome{}, err
	}
	if ending.ended {
		return endedOutcome(ending), tx.Commit(ctx)
	}
	if _, err := s.appendEvent(ctx, tx, record.Owner.event("subscription.remove_refused", completer,
		subscriptionRemoveRefusedPayload{RequestEventID: record.RequestID, Code: code})); err != nil {
		return removalOutcome{}, err
	}
	if err := deleteRemovalAttempt(ctx, tx, record.RequestID); err != nil {
		return removalOutcome{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return removalOutcome{}, err
	}
	s.removalMarks.refused.Inc([2]string{"code", code})
	s.log().Error(followRemovalRefusedLine, "code", code, "reason", reason,
		"request_event_id", record.RequestID, "session", record.SessionID)
	return removalOutcome{end: removalRefused, code: code, reason: reason}, nil
}

func deleteRemovalAttempt(ctx context.Context, tx pgx.Tx, requestID int64) error {
	if _, err := tx.Exec(ctx, `delete from subscription_removal_attempts where request_event_id = $1`, requestID); err != nil {
		return fmt.Errorf("delete the attempts of removal %d: %w", requestID, err)
	}
	return nil
}

var removalNotRecordedRetryAfter = strconv.Itoa(int(MaintenanceSweepInterval / time.Second))

func writeRemovalNotRecorded(w http.ResponseWriter, r *http.Request, message string) {
	w.Header().Set("Retry-After", removalNotRecordedRetryAfter)
	writeError(w, r, apicode.EnvoyUnavailable, message+", so nothing was recorded; ask again")
}

func (s *server) writeRemovalOutcome(w http.ResponseWriter, r *http.Request, record pendingRemoval, outcome removalOutcome) {
	switch outcome.end {
	case removalCompleted:
		if outcome.event != nil {
			s.publish(r.Context(), *outcome.event)
		}
		if outcome.noneRemoved {
			writeError(w, r, apicode.SubscriberNotFound, "session is not subscribed")
			return
		}
		w.WriteHeader(http.StatusNoContent)
	case removalRefused:
		if outcome.code == apicode.OAuthScopeRequired.Name() {
			refuseUnprovenRemoval(w, r)
			return
		}
		writeError(w, r, apicode.EnvoyUnsubscribeFailed, fmt.Sprintf("catch-up refused the follow removal (%s): %s", outcome.code, outcome.reason))
	default:
		if outcome.cause == removalCauseNoResponders {
			s.removalMarks.unavailable.Inc([2]string{"cause", removalCauseNoResponders})
			s.log().Warn(followRemovalNoRespondersLine, "request_event_id", record.RequestID, "session", record.SessionID)
		} else {
			s.log().Warn("dispatch: a follow removal stays pending", "cause", outcome.cause,
				"request_event_id", record.RequestID, "session", record.SessionID)
		}
		retryAfter := removalNotRecordedRetryAfter
		if outcome.retryAfter > 0 {
			retryAfter = strconv.Itoa(int(math.Ceil(outcome.retryAfter.Seconds())))
		}
		w.Header().Set("Retry-After", retryAfter)
		writeError(w, r, apicode.EnvoyUnavailable, fmt.Sprintf(
			"the follow removal is recorded and pending (cause %s); Dispatch finishes it by itself, and asking again answers its state", outcome.cause))
	}
}

type removalRecovery struct {
	Request int64 `json:"removal_request"`
}

func (s *server) replayRemoval(w http.ResponseWriter, r *http.Request, held heldRequestKey, _ []byte) {
	if held.status != nil {
		s.replayStoredAnswer(w, r, keyedRoute{}, held, false)
		return
	}
	var point removalRecovery
	if err := json.Unmarshal(held.recovery, &point); err != nil {
		s.writeHandlerError(w, r, fmt.Errorf("read a removal's recovery point: %w", err))
		return
	}
	ctx := r.Context()
	record, err := scanPendingRemoval(s.deps.Store.Pool.QueryRow(ctx,
		`select `+pendingRemovalColumns+` from events e where e.id = $1 and e.type = 'subscription.remove_requested'`, point.Request))
	if err != nil {
		s.writeHandlerError(w, r, fmt.Errorf("read removal %d: %w", point.Request, err))
		return
	}
	ending, err := readRemovalEnding(ctx, s.deps.Store.Pool, record.RequestID)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if ending.ended {
		s.writeRemovalOutcome(w, r, record, endedOutcome(ending))
		return
	}
	step, err := ReadTurnOnRecord(ctx, s.deps.Store.Pool)
	if err != nil {
		s.log().Warn("dispatch: a keyed repeat of a follow removal could not read the native removal step's turn-on record", "error", err)
		s.writeRemovalOutcome(w, r, record, pendingOutcome(removalCauseUnavailable))
		return
	}
	outcome, err := s.advanceRemoval(ctx, step, record, record.By, removalRequestBounds)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	s.writeRemovalOutcome(w, r, record, outcome)
}

type subscriptionRemoveLegacyDonePayload struct {
	RequestEventID int64 `json:"request_event_id"`
}

type subscriptionRemoveRefusedPayload struct {
	RequestEventID int64  `json:"request_event_id"`
	Code           string `json:"code"`
}

type removalAsker struct {
	Kind string `json:"kind"`
	ID   string `json:"id"`
}

const nativeRemovalProtocolMark = 1
