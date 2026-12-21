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
)

// NativeRemoval is how a follow removal reaches catch-up and the sessions' transfer states where the
// native removal step is on: the creation time of the transfer bucket (KV_envoy_transfers), one
// session's transfer state, and catch-up's removal of the session's native contexts for the removed
// topics. It holds no test of whether a session id can be native: catch-up alone decides that, and
// answers ErrNotNative. Deps.NativeRemoval is nil in a process that builds none; there a removal
// whose step reads on stays pending and answers 503.
type NativeRemoval interface {
	// TransferBucket reads the transfer bucket's stream: its creation time, and whether it exists.
	TransferBucket(ctx context.Context) (created time.Time, present bool, err error)
	// Transfer reads the transfer state of sessionID: TransferAbsent where no key exists, for an id
	// the transfer codec forms no key subject for among them, TransferNoBucket where the bucket does
	// not exist, and ErrTransferUnreadable for any read error, a permission refusal included.
	Transfer(ctx context.Context, sessionID string) (TransferState, error)
	// Remove asks catch-up to remove request's topics from every native context of its session,
	// waiting at most wait for the answer.
	Remove(ctx context.Context, request NativeRemovalRequest, wait time.Duration) (NativeRemovalResult, error)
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

// removalChangeTag opens the input of every change id, so an id of this derivation never equals one
// of another.
const removalChangeTag = "dispatch.subscription.remove_requested.change.v1"

// removalChangeID is the change id of the removal record whose subscription.remove_requested is the
// event requestID created at createdAt: the first 16 bytes of SHA-256 over the tag, the event id in
// decimal and the creation time in UTC with microseconds, each part led by its length as four bytes
// big-endian, as 32 lowercase hexadecimal characters, the form catch-up's codec checks. It is drawn
// from the committed record alone, so every attempt of one removal, the client's and the sweep's,
// also after a restart, sends the same id, and a record an older build committed has one too.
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

// askerOf is the asker of a removal of sessionID's follow recorded as stored: a person, by the
// actor's id, where the actor is a person the credential proved (a person at a browser, or a
// credential holding the person scope: actingPerson), and the session where the actor is that
// session as its own broker-issued credential proved it. Any other stored actor proves no asker.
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

// transferRoute is where one transfer read sends a removal.
type transferRoute int

const (
	// routeNoTransfer goes on: no key, aborted, or no bucket before the sighting.
	routeNoTransfer transferRoute = iota
	// routeActivated skips the legacy part: the session's follows are its native contexts.
	routeActivated
	// routeTransfer answers 503, cause transfer: a transfer in progress, or a read that failed.
	routeTransfer
	// routeTransferBucket answers 503, cause transfer_bucket: the bucket is gone or was made again
	// after Dispatch's sighting of it.
	routeTransferBucket
)

// transferRead is one read of a session's transfer state: Transfer's answer, whether
// envoy_transfers_sighting holds a sighting, and, where it does, whether the bucket's read found it
// absent or created at another time than the sighting's.
type transferRead struct {
	State         TransferState
	Err           error
	Sighted       bool
	BucketChanged bool
}

// routeTransferRead routes a removal by one transfer read. A read that failed routes as a transfer
// in progress. A missing bucket routes as no transfer until a sighting exists, and as a changed
// bucket after; so does a present bucket whose creation time differs from the sighting.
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

// pendingRemoval is one removal record, its subscription.remove_requested as the store holds it.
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

// pendingRemovalColumns are the columns of events a pendingRemoval is read from (scanPendingRemoval).
const pendingRemovalColumns = `e.id, e.created_at, e.issue_key, e.artifact_id, e.payload`

// scanPendingRemoval reads one pendingRemoval from a row of pendingRemovalColumns.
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

// removalBounds are the bounds of one attempt's calls, each a deadline on its own call: the legacy
// part's listener call (zero is the listener client's own window, as at main), each transfer read,
// and catch-up's removal, whose wait is also its request's. lockWait is how long the attempt polls
// for the record's legacy lock (zero: one try). sweep is whether the maintenance sweep makes the
// attempt.
type removalBounds struct {
	legacy, transfer, catchUp time.Duration
	lockWait                  time.Duration
	sweep                     bool
}

// removalRequestBounds are a subscriber DELETE's, which root R2 holds to 2 s at p99, and
// removalSweepBounds the sweep's, each shorter than catch-up's own bound for one context
// operation, so catch-up can still finish a removal whose request timed out and a later attempt
// counts it under the same change id. One sweep attempt waits at most 14 s.
var (
	removalRequestBounds = removalBounds{transfer: time.Second, catchUp: time.Second, lockWait: time.Second}
	removalSweepBounds   = removalBounds{legacy: 2 * time.Second, transfer: time.Second, catchUp: 10 * time.Second, sweep: true}
)

// removalEnd is how one attempt of a removal ended.
type removalEnd int

const (
	// removalPending leaves the record pending; the request answers 503.
	removalPending removalEnd = iota
	// removalCompleted ended the record with subscription.removed.
	removalCompleted
	// removalRefused ended the record with subscription.remove_refused.
	removalRefused
	// removalLegacyFailed is a step-off request's failed listener call: main's 502, the record
	// pending.
	removalLegacyFailed
	// removalSkipped is a sweep attempt that found the record's legacy lock held, or every slot of
	// the legacy locks taken: no attempt, and the record waits for the next pass.
	removalSkipped
)

// The causes of a pending removal, each named in its 503 and its log line. Only
// removalCauseNoResponders is counted (removalUnavailableMetric).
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

// removalOutcome is the end of one attempt: a pending one's cause, catch-up's retry interval where it
// gave one, and whether a call of the attempt ran out its bound; a refused one's code and reason; and
// a completed one's subscription.removed, nil where another attempt had ended the record first, with
// whether the subscription.removed that ended it says the removal removed nothing (noneRemoved, its
// none_removed).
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

// removalHooks let a test step one attempt, each nil in production: beforeCompletion runs before the
// completion's transaction, and beforeRefusal before the transaction of refuseRemoval, each with the
// record.
type removalHooks struct {
	beforeCompletion func(ctx context.Context, record pendingRemoval)
	beforeRefusal    func(ctx context.Context, record pendingRemoval)
}

// removalMarks are the native removal step's counters, each nil, which counts nothing, where
// Deps.Metrics is nil.
type removalMarks struct {
	unavailable, overdue, refused *metrics.Counter
}

// serverRemovalState is what a server keeps of its follow removals: the slots of the legacy locks,
// which the request path and the sweep share (store.FollowRemovalLockConnections), the counters, and
// a test's hooks.
type serverRemovalState struct {
	removalLocks *semaphore.Weighted
	removalMarks removalMarks
	removalHooks removalHooks
}

// The counters of the follow removals, each declared at 0 for every label value when the server
// registers (registerRemovalMarks), and the line each of R6's three events writes through the
// server's log beside its count. Each line names its event in its message, so no other 503 or 502
// cause and no access-log line carries it; each message holds a space, so the text handler quotes
// it, and no backslash, double quote, apostrophe or RE2 metacharacter but the dot.
const (
	// removalUnavailableMetric counts each subscriber DELETE answered 503 because catch-up's
	// removal found no responders, under cause no_responders.
	removalUnavailableMetric = "envoy_dispatch_follow_removal_unavailable_total"
	// followRemovalNoRespondersLine is the WARN line of each such 503. A deployment's log-match
	// alert matches it whole, as msg="<this text>", so it never changes.
	followRemovalNoRespondersLine = "dispatch: follow removal unavailable: catch-up found no responders for the removal"
	// removalsOverdueMetric counts each removal still pending one sweep interval after its first
	// answer, once.
	removalsOverdueMetric = "envoy_dispatch_follow_removals_overdue_total"
	// followRemovalOverdueLine is the WARN line of each such count. A deployment's log-match alert
	// matches it whole, as msg="<this text>", so it never changes.
	followRemovalOverdueLine = "dispatch: follow removal overdue: still pending one sweep interval after its first answer"
	// removalsRefusedMetric counts each subscription.remove_refused, by its code.
	removalsRefusedMetric = "envoy_dispatch_follow_removals_refused_total"
	// followRemovalRefusedLine is the ERROR line of each subscription.remove_refused, with its code
	// as an attribute. A deployment's log-match alert matches it whole, as msg="<this text>", so it
	// never changes.
	followRemovalRefusedLine = "dispatch: follow removal refused: subscription.remove_refused recorded"
)

// removalRefusedCodes are the codes the refused counter declares at 0: catch-up's final refusal and
// the refusal of a stored actor that proves no asker.
var removalRefusedCodes = []string{"bad_request", apicode.OAuthScopeRequired.Name()}

// registerRemovalMarks adds the three counters to registry, each label value at 0, and answers them;
// a nil registry adds none.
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

// advanceRemoval is the one place that advances a removal record: one attempt of record, as step,
// the attempt's read of the turn-on record, found the native removal step, with completer as the
// writer of what it ends the record with, each call bounded by bounds. It first upserts the record's
// attempt row (subscription_removal_attempts), before its first call.
//
// With the step off it runs the legacy part under the record's lock unless
// subscription.remove_legacy_done names the record, and completes it. With the step on: a stored
// actor that maps to no asker ends the record with subscription.remove_refused under
// OAUTH_SCOPE_REQUIRED, before any call; a process with no NativeRemoval leaves it pending; then the
// transfer read routes it (routeTransferRead); then, unless the read was activated, the legacy part
// runs under the record's lock unless done, and where this attempt wrote it the state is read again;
// then catch-up's removal, and the completion on its success, or on ErrNotNative with no seq. Every
// completion reads the turn-on record under the owner's lock (completeSubscriptionRemoval).
func (s *server) advanceRemoval(
	ctx context.Context, step TurnOnState, record pendingRemoval, completer model.Actor, bounds removalBounds,
) (removalOutcome, error) {
	if err := s.markRemovalAttempt(ctx, record.RequestID); err != nil {
		return removalOutcome{}, err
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

// transferRouteOutcome is the pending outcome of a route that answers 503, and whether route stops
// the attempt.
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

// askCatchUp sends catch-up the removal of record's topics under its change id for asker, and
// completes the record, as an attempt that read step, on its success, or on ErrNotNative.
func (s *server) askCatchUp(
	ctx context.Context, step TurnOnState, remover NativeRemoval, record pendingRemoval, completer model.Actor, asker Asker,
	bounds removalBounds,
) (removalOutcome, error) {
	request := NativeRemovalRequest{SessionID: record.SessionID, Topics: record.Topics, Change: record.change(), Asker: asker}
	callCtx, cancel := s.clock().WithTimeout(ctx, bounds.catchUp)
	result, err := remover.Remove(callCtx, request, bounds.catchUp)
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

// nativeCompletion is what catch-up's part adds to subscription.removed: the asker, the change id,
// catch-up's sequence, where its answer carried one, and whether catch-up removed the topics from no
// context or answered not_native (noneRemoved).
type nativeCompletion struct {
	asker       Asker
	change      string
	seq         *uint64
	noneRemoved bool
}

// readTransferRoute reads sessionID's transfer state once, bounded at bound as a whole: Transfer,
// then, where sighted holds a sighting and the bucket is not absent, the bucket's creation time
// against it, both under the one deadline, so one read waits at most bound. It answers the route
// and whether the read ran out its bound.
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
		read.BucketChanged = err == nil && (!present || !created.Equal(*sighted))
	}
	expired := errors.Is(readCtx.Err(), context.DeadlineExceeded)
	if read.Err != nil {
		s.log().Warn("dispatch: a follow removal's transfer read failed; the removal stays pending",
			"session", sessionID, "error", read.Err)
	}
	return routeTransferRead(read), expired
}

// transfersSighting is the creation time of the transfer bucket that envoy_transfers_sighting
// recorded, nil where it holds no sighting.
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

// removalLegacyDoneRead counts the subscription.remove_legacy_done of one record, through the index
// of the events that name a request (migration 20261221123001).
const removalLegacyDoneRead = `
	select count(*) from events
	where type = 'subscription.remove_legacy_done' and (payload ->> 'request_event_id')::bigint = $1`

// runLegacyPart runs record's legacy part, the session's legacy follow removed at the listener, while
// a connection of the shared pool holds the record's legacy lock (store.WithSessionKeyPair, a request
// polling for bounds.lockWait and the sweep trying once), within the process's slots of such locks
// (store.FollowRemovalLockConnections). Under the lock it reads the record's events again, and runs
// nothing where subscription.remove_legacy_done names the record already, so a follow made after
// another attempt's legacy part stays. Otherwise it calls the listener, outside any transaction,
// bounded at bounds.legacy, and on its success appends subscription.remove_legacy_done at once, on
// the lock's connection, so the pool is asked for no second connection while the lock holds one.
// wrote is whether this attempt appended it. stop is true where the attempt stops there, with
// outcome its end: the lock or the slots held (busy, or skipped in the sweep), or a failed listener
// call (legacy).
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

// markRemovalAttempt upserts requestID's attempt row before an attempt's first call: last_tried_at
// now, and first_answered_at now where the row is new, else kept. It commits in a transaction of the
// pool, so a keyed request's commit step joins it.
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

// removalEnding is the event that ended a removal record, where one has: whether it is
// subscription.removed, a refusal's code, and a removal's none_removed.
type removalEnding struct {
	ended       bool
	removed     bool
	code        string
	noneRemoved bool
}

// readRemovalEnding reads the first subscription.removed or subscription.remove_refused that answers
// requestID, through q.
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

// endedOutcome is the outcome of an attempt that found its record already ended by another.
func endedOutcome(ending removalEnding) removalOutcome {
	if ending.removed {
		return removalOutcome{end: removalCompleted, noneRemoved: ending.noneRemoved}
	}
	return removalOutcome{end: removalRefused, code: ending.code}
}

// refuseRemoval is the one function that appends subscription.remove_refused: it ends record under
// code, as completer, under the owner's lock and only where no ending event answers the request yet,
// deleting its attempt row in the same transaction. Only once that transaction has committed the
// append does it count the refusal under code and write the refused line at ERROR with the code, so
// each end is counted and written once, whichever attempt makes it, and a commit that fails writes
// neither. A test's hook runs before the transaction (removalHooks.beforeRefusal).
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

// deleteRemovalAttempt deletes requestID's attempt row, in the transaction that ends the record.
func deleteRemovalAttempt(ctx context.Context, tx pgx.Tx, requestID int64) error {
	if _, err := tx.Exec(ctx, `delete from subscription_removal_attempts where request_event_id = $1`, requestID); err != nil {
		return fmt.Errorf("delete the attempts of removal %d: %w", requestID, err)
	}
	return nil
}

// removalNotRecordedRetryAfter is the Retry-After of every 503 ENVOY_UNAVAILABLE a subscriber
// DELETE answers where catch-up named none: the maintenance sweep's interval.
var removalNotRecordedRetryAfter = strconv.Itoa(int(MaintenanceSweepInterval / time.Second))

// writeRemovalNotRecorded answers a subscriber DELETE that recorded nothing before its 503: a read of
// the turn-on record, a write of the time of an unproven removal or a read of the listener's follow
// that failed. message says what failed; the answer says the caller should ask again.
func writeRemovalNotRecorded(w http.ResponseWriter, r *http.Request, message string) {
	w.Header().Set("Retry-After", removalNotRecordedRetryAfter)
	writeError(w, r, apicode.EnvoyUnavailable, message+", so nothing was recorded; ask again")
}

// writeRemovalOutcome answers a subscriber DELETE, or a keyed repeat of one, by the outcome of its
// record's attempt, and publishes the completion it made. A completed record answers 204, or 404
// SUBSCRIBER_NOT_FOUND where its subscription.removed says the removal removed nothing
// (none_removed). A refused one answers its refusal: 403 OAUTH_SCOPE_REQUIRED for a stored actor
// that proves no asker, and 502 ENVOY_UNSUBSCRIBE_FAILED for catch-up's. A step-off request's
// failed listener call answers main's 502. A pending one answers 503 ENVOY_UNAVAILABLE, with
// catch-up's retry interval rounded up to whole seconds as Retry-After where it gave one, else the
// sweep's interval, and a message that the removal is recorded and finishes by itself; a "no
// responders" cause is counted and written as the unavailable line, and every other cause is logged
// with its cause.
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
	case removalLegacyFailed:
		writeError(w, r, apicode.EnvoyUnsubscribeFailed, outcome.reason)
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

// removalRecovery is a removal's recovery point: the record a keyed subscriber DELETE committed, or
// took, where its attempt ran with the native removal step on. A repeat under the key resumes that
// record (replayRemoval) and never answers 409 KEY_COMMITTED.
type removalRecovery struct {
	Request int64 `json:"removal_request"`
}

// replayRemoval is the keyed replay of the /api/v2 subscriber DELETEs. A key that holds its first
// answer, a 204 or a 404 SUBSCRIBER_NOT_FOUND, replays it as stored. Otherwise its first answer was a
// 5xx the keyed layer keeps no copy of, and the repeat answers its record as it stands now: the
// refusal that ended it, 403 or 502, or for a completion 404 where its subscription.removed carries
// none_removed and 204 otherwise, and for a record still pending, its next attempt
// (advanceRemoval), with the record's stored actor as the completer.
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

// subscriptionRemoveLegacyDonePayload is subscription.remove_legacy_done's payload: the record whose
// legacy part succeeded.
type subscriptionRemoveLegacyDonePayload struct {
	RequestEventID int64 `json:"request_event_id"`
}

// subscriptionRemoveRefusedPayload is subscription.remove_refused's payload: the record it ended, and
// the refusal's code.
type subscriptionRemoveRefusedPayload struct {
	RequestEventID int64  `json:"request_event_id"`
	Code           string `json:"code"`
}

// removalAsker is subscription.removed's asker member.
type removalAsker struct {
	Kind string `json:"kind"`
	ID   string `json:"id"`
}

// nativeRemovalProtocolMark is the native removal step's mark, which every subscription.removed this
// build writes carries (subscriptionRemovedPayload.NativeRemovalProtocol): while the turn-on record
// exists, the trigger on events refuses one without it (migration 20261221123004).
const nativeRemovalProtocolMark = 1
