package session

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	envoyclock "github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/ctxlock"
	"github.com/sjawhar/envoy/internal/kvchunk"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/store"
)

// KnownSessionRetention is how long a session stays known after the last write of its record: a
// full registration, an interest change, a clean stop, the session reaper's write of a gone
// session's last heartbeat, or the sweep's touch of the record of a session of the listener's
// machine that is not gone (knownSessionTouchAge). It is the
// envoy_known_sessions bucket's TTL, and the window a record's own last_seen is read against
// (KnownSessions.Get). It is well past the 72 hours Envoy keeps a session's messages, so a
// suspended Legion session that resumes under the same id is still known when its queued messages
// are delivered. It is the same retention interval the interest reaper uses for a stopped
// session's subscriptions (store.StoppedInterestRetention). The copied bucket's configuration
// reads bus.KnownSessionBucketMaxAge, since no store creates the bucket.
const KnownSessionRetention = bus.KnownSessionBucketMaxAge

// KnownSessionRefreshAge is how young a stored record must be for a write of the same content to
// be skipped (KnownSessions.RecordWithin, RecordRegistrationWithin): a full registration rewrites
// an unchanged record once it is this old, whatever the number of registrations and however many
// listeners serve the session. A heartbeat that changes nothing writes no record at all (the
// listener's unchanged path), so a record's last_seen is not the session's last heartbeat, and
// nothing reads it as liveness: the session entry (SessionBucket) is the store that answers that.
// While the session changes nothing, last_seen lags its heartbeat until the sweep's touch, which
// writes the record once no write has moved its last_seen for knownSessionTouchAge, with the
// session's last heartbeat as last_seen where that is later, so a session that is not gone stays
// known whether or not its heartbeat rewrites its record; and the session reaper writes a gone
// session's last heartbeat into the record before it deletes the entry
// (SessionRegistry.ReapSessions).
const KnownSessionRefreshAge = 10 * time.Minute

// knownSessionSweepInterval is how often the store's sweep makes its pass (sweepUntilStopped): it
// drops the records that have aged out of KnownSessionRetention, touches the records of this
// machine's sessions that are due (touchDue), and collects the chunks no record names. One
// periodic pass is the whole expiry machinery here, rather than a timer per record as the session
// registry arms (expiry.go): that registry holds the live sessions, a few thousand at most, each
// with a deadline a read must not overshoot, while this store holds up to ~100,000 records whose
// deadline is 30 days away and whose only readers are a publish count and a send to a stopped
// session. 100,000 armed timers would cost more than the records do; a read filters a record past
// its deadline out on its own (Get, MatchEach), so the drop is only there to give the memory back,
// and an hour's delay in doing that changes no answer. Nor does an hour's delay in a touch, which
// comes once the record's last_seen is a day old, at least 29 days before the bucket's TTL removes
// it.
const knownSessionSweepInterval = time.Hour

// knownSessionTouchAge is how old a record's last_seen must be, in this listener's copy and at the
// bucket's stream leader both, before the sweep touches it (touchDue): a day. The touch writes as
// last_seen the later of the record's own and the session's last heartbeat (touch), never the
// store's own time, so once the heartbeat is all that moves the record, this age is read off the
// session's last heartbeat. A session whose last heartbeat is younger than a day at a touch gets
// one touch a day from each listener process of its machine, each moving last_seen to that
// heartbeat. One whose last heartbeat is itself a day old or older - an unresponsive session under
// a gone horizon past a day - leaves last_seen as it was, so its record stays due and the touch
// writes the same last_seen again at every pass (knownSessionSweepInterval), each write restarting
// the bucket's age, until the session is gone. While a listener of the machine runs, the record
// lasts at least KnownSessionRetention less this and one interval past the session's last
// heartbeat.
const knownSessionTouchAge = 24 * time.Hour

// knownBucketOpenWait bounds the first JetStream read if the server does not answer. On a bus
// client, a publish refusal ends the read immediately. This wait is shorter than the other stores'
// because the listener's start waits for this attempt at a store that no delivery depends on.
const knownBucketOpenWait = 2 * time.Second

// knownBucketServeWait is the wait every bucket call made after the open gets unless a test sets
// another (WithKnownSessionServeWait), which no deployment does: the handle the cache watcher
// reads and a write (RecordWithin) goes through, which its caller's own context and the connection
// each call went out on bound besides (bus.BoundedOn). It is the 10 seconds the listener's other
// stores give their bucket calls (store.Open, OpenSessionRegistry, kvwatch.Watcher.Rewatch): the
// short wait above is for the attempt a start waits on, and giving a write or a watch that wait
// would make a cluster that is merely slow look like one that refuses.
const knownBucketServeWait = 10 * time.Second

// knownBucketRetryFirst and knownBucketRetryMax bound the doubling delay for missing buckets,
// unanswered opens and failed watcher moves. A permission refusal waits out the client's
// grant backoff, even across a reconnect.
const (
	knownBucketRetryFirst = time.Second
	knownBucketRetryMax   = 5 * time.Minute
)

// repairAttemptTimeout bounds one background repair's hold of repairMu, independently of the
// store's lifetime. A lookup, create or watcher move that outlasts it is left for a later attempt.
const repairAttemptTimeout = 30 * time.Second

// KnownSession is one record of the envoy_known_sessions bucket, keyed by session id: a session
// that registered within KnownSessionRetention, whether it is registered now or not. Its Topics
// are the topics the session's interest row stores (store.Interest.Topics), and its session
// consumer's filter holds each of them a consumer can filter on (bus.CanFilterOn,
// cmd/listener's sessionConsumerFilter), a topic no stream subject captures yet among them: such a
// topic matches no stored publish until a subject captures it, and the consumer delivers each one
// from then on. A record can still name a topic that filter's rule drops since it was written, the
// notice lane of a controller role its session no longer holds among them, which no write rewrites
// while the session is stopped, so a publish's count judges each record's topics by that rule
// (cmd/listener's recipientCounts, store.LaneHolders.Keeps).
//
// Beside those it holds the principal the session last registered as (Principal, with
// PrincipalRecorded), which a role claim that names the session as the one it replaces reads, and
// the handover passes and successor read that claim's record starts (cmd/listener's handover
// gate), and the projects that registration's token listed (Scope, read by ScopeRecorded), which a
// listener that is not an edge one holds a read of and a send to the stopped session to, and
// nothing else: not the client instance id in particular, which only a role claim's arbitration
// reads (cmd/listener/role_holder.go), and that reads the live session entry.
type KnownSession struct {
	SessionID    string   `json:"session_id"`
	Title        string   `json:"title"`
	Capabilities []string `json:"capabilities"`
	Topics       []string `json:"topics"`
	// LastSeen is when the record was last written, in unix milliseconds, as
	// SessionEntry.UpdatedAt is.
	LastSeen int64 `json:"last_seen"`
	// Principal is the principal of the credential the session last registered on
	// (cmd/listener's requestPrincipal), in the form that names the credential's kind and scope
	// beside the person or service (internal/ciphertoken's Caller.Principal and
	// IdentityPrincipal), and empty for a credential that proves none, the shared token and an
	// open /v1. The registration writes it (RecordRegistrationWithin), and every other write that
	// carries none keeps the one the bucket holds (RecordWithin, TouchWithin, the sweep's touch).
	Principal string `json:"principal,omitempty"`
	// PrincipalRecorded says Principal is a registration's, none included: every registration of
	// this build sets it, and every other write keeps it with the principal. A listener of an
	// earlier build reads a record with both fields unknown and writes one without them, so a
	// record such a listener rewrote reads as one whose principal nobody knows - not as one that
	// names none - until the session's next registration through this build, and the handover
	// gate refuses it.
	PrincipalRecorded bool `json:"principal_recorded,omitempty"`
	// Scope is the projects the token the session last registered or claimed a role with listed,
	// as the live entry's SessionEntry.Projects, and the principal a write of this build recorded
	// them under; nil for a record no such write recorded one on. A registration writes it
	// (RecordRegistrationWithin), a broker token's role claim that landed writes its projects
	// (RecordClaimScopeWithin), and every other write keeps the one the bucket holds, as it keeps
	// Principal. On the bucket it carries the last_seen of the write that recorded it, and every
	// write of this build stamps it with its own (MarshalJSON): a record whose scope's stamp is not
	// its last_seen - an earlier build's write moved last_seen and carried the scope's key over
	// among those it does not know - is decoded with no scope (UnmarshalJSON). ScopeRecorded says
	// whether a reader may take its projects as the scope of the session's last registration. A
	// record the store answers shares its Scope with every record of the same scope (knownRow), and
	// no caller can change it (KnownScope).
	Scope *KnownScope `json:"scope,omitempty"`
}

// KnownScope is the scope a write of this build recorded on a session's known-session record
// (KnownSession.Scope): the projects its token listed, none included, and the principal the
// session registered as, none included. Its fields are read through its methods, so records may
// share one scope and no reader changes another's.
//
// Beside them, a scope a clean stop or a claim wrote carries the admission token of the live
// registration the record stands for then (Registration): the stop's, the token of the live entry
// it copied onto the record before it deleted that entry (RecordStopScopeWithin), and a claim's,
// the token of the registration its refresh left (RecordClaimScopeWithin). A claim whose session
// stopped before its scope was written reads it to tell the registration it refreshed from a
// newer one. A registration's write records none, so no heartbeat changes the record for it, and
// a record naming no token is a registration's own. Only a read of the bucket's leader carries it:
// the store's copy of a record shares its scope with every record of the same projects and
// principal (knownRow), and every write keeps the scope the leader holds, its token with it
// (leaderRegistration).
type KnownScope struct {
	projects     []string
	principal    string
	registration string
}

// NewKnownScope is a scope listing projects under principal, holding its own copy of projects.
// A registration's write records it under the principal the registration names
// (RecordRegistrationWithin), whatever principal it carries.
func NewKnownScope(principal string, projects []string) *KnownScope {
	return &KnownScope{projects: slices.Clone(projects), principal: principal}
}

// Projects is a copy of the projects s lists.
func (s *KnownScope) Projects() []string { return slices.Clone(s.projects) }

// Principal is the principal s was recorded under.
func (s *KnownScope) Principal() string { return s.principal }

// Registration is the admission token of the live registration a clean stop or a claim recorded s
// for, empty where none did (KnownScope).
func (s *KnownScope) Registration() string { return s.registration }

// knownScopeWire is a scope as the bucket holds it: its projects, its principal, the admission
// token of the registration a clean stop or a claim recorded it for, and the last_seen of the
// write that recorded it.
type knownScopeWire struct {
	Projects     []string `json:"projects"`
	Principal    string   `json:"principal"`
	Registration string   `json:"registration,omitempty"`
	RecordedAt   int64    `json:"recorded_at"`
}

// knownSessionFields is KnownSession without its methods, which its codecs encode and decode the
// fields through.
type knownSessionFields KnownSession

// MarshalJSON encodes k with its scope stamped with k's last_seen: k is the record this write
// stores, so the scope it carries is recorded at it.
func (k KnownSession) MarshalJSON() ([]byte, error) {
	wire := struct {
		knownSessionFields
		Scope *knownScopeWire `json:"scope,omitempty"`
	}{knownSessionFields: knownSessionFields(k)}
	if k.Scope != nil {
		wire.Scope = &knownScopeWire{Projects: k.Scope.projects, Principal: k.Scope.principal, Registration: k.Scope.registration, RecordedAt: k.LastSeen}
	}
	return json.Marshal(wire)
}

// UnmarshalJSON decodes a record, with its scope only where the scope's stamp is the record's
// last_seen: a scope the write that stored the record did not stamp is no scope this build
// recorded at that write.
func (k *KnownSession) UnmarshalJSON(data []byte) error {
	var wire struct {
		knownSessionFields
		Scope *knownScopeWire `json:"scope"`
	}
	if err := json.Unmarshal(data, &wire); err != nil {
		return err
	}
	*k = KnownSession(wire.knownSessionFields)
	k.Scope = nil
	if wire.Scope != nil && wire.Scope.RecordedAt == k.LastSeen {
		k.Scope = &KnownScope{projects: wire.Scope.Projects, principal: wire.Scope.Principal, registration: wire.Scope.Registration}
	}
	return nil
}

// ScopeRecorded reports whether k's scope is that of the registration that recorded k's principal:
// a write of this build recorded it, at the write that stored the record (UnmarshalJSON), and the
// principal it recorded it under is still k's, recorded. A record an earlier build wrote holds
// none; a write of an earlier build moves last_seen and keeps the scope's key among those it does
// not know, which leaves the scope unstamped by it; and an admission that cleared the principal
// (AdmitRegistration) leaves it standing for none. Each reads as a record whose scope nobody
// recorded, never as one whose token listed no project.
func (k KnownSession) ScopeRecorded() bool {
	return k.Scope != nil && k.PrincipalRecorded && k.Scope.principal == k.Principal
}

// ScopeProjects is a copy of the projects k's scope lists, nil for a record that holds none. Only a
// scope ScopeRecorded answers for is the scope of the session's last registration.
func (k KnownSession) ScopeProjects() []string {
	return slices.Clone(k.scopeProjects())
}

// scopeProjects is the projects k's scope lists, shared with every record of the same scope: the
// store's own reads, which change none of them.
func (k KnownSession) scopeProjects() []string {
	if k.Scope == nil {
		return nil
	}
	return k.Scope.projects
}

// keepRegistration sets k's principal and scope to registration's: what every write but a
// registration's keeps of the record the bucket holds (writeWithin).
func (k *KnownSession) keepRegistration(registration KnownSession) {
	k.Principal, k.PrincipalRecorded, k.Scope = registration.Principal, registration.PrincipalRecorded, registration.Scope
}

// knownSessionKeys are KnownSession's JSON keys; any other key of a stored record is kept beside
// the record (KnownSessions.unknown).
var knownSessionKeys = store.JSONKeys(reflect.TypeFor[KnownSession]())

type KnownSessionsOption func(*knownSessionsOpts)

type knownSessionsOpts struct {
	replicas int
	log      *slog.Logger
	now      func() time.Time
	// clock arms the background repair's waits and each attempt's deadline, and the sweep and
	// marker-pass ticks (repairUntilStopped, retryRepair, sweepUntilStopped): the wall clock unless
	// a test sets a fake (WithKnownSessionTimers).
	clock envoyclock.Clock
	// retryFirst and retryMax are the waits between the background repair's attempts,
	// knownBucketRetryFirst and knownBucketRetryMax unless a test shortens them
	// (withKnownSessionRetry, export_test.go).
	retryFirst time.Duration
	retryMax   time.Duration
	// openWait is the wait of each attempt's one request for the bucket (knownJetStream),
	// knownBucketOpenWait unless a test or a test build sets another (WithKnownSessionOpenWait).
	openWait time.Duration
	// serveWait is the wait of every bucket call after the open (openKnownBucket),
	// knownBucketServeWait unless a test sets it (WithKnownSessionServeWait).
	serveWait time.Duration
	// watch is what a test adds to the options the store's watcher is built with
	// (withKnownSessionWatch, export_test.go): a clock to move past the stale bound, or a short
	// scan idle timeout. No deployment sets it.
	watch []kvwatch.Option
	// touches are the sessions whose records the sweep touches (WithKnownSessionTouches), none
	// unless the listener passes them.
	touches KnownSessionTouches
	// counters are WithKnownSessionCounters', none unless the listener passes them.
	counters KnownSessionCounters
	// bucketWrap wraps the bucket's handle (WithKnownSessionBucketWrap), nil unless a test sets
	// it.
	bucketWrap func(bus.KeyValue) bus.KeyValue
	// censusView keeps the census's rows (WithKnownSessionCensusView).
	censusView bool
	// repairs is told each background repair attempt's end (WithKnownSessionRepairs). No
	// deployment sets it.
	repairs func(error)
}

// WithKnownSessionReplicas sets the copies the bucket is created with, as the deployment's replica
// count says (bus.EnsureKeyValue). The listener's keeper raises an existing bucket's copies
// (bus.ListenerBuckets).
func WithKnownSessionReplicas(n int) KnownSessionsOption {
	return func(o *knownSessionsOpts) { o.replicas = n }
}

// WithKnownSessionLogger sets the logger the store and its cache watcher write through. The
// listener passes its own, so their lines are JSON records with machine_id, as the session
// registry's are (WithSessionLogger).
func WithKnownSessionLogger(log *slog.Logger) KnownSessionsOption {
	return func(o *knownSessionsOpts) { o.log = log }
}

// WithKnownSessionClock sets the clock the store stamps each record's last_seen with and reads
// the refresh age, the sweep's touch age (knownSessionTouchAge) and the retention against;
// time.Now unless a test sets it. One clock drives all of them, so a test that drives heartbeats
// through the listener's own write path controls the throttle with it. The cache watcher's stale
// bound is measured on its own clock (kvwatch.WithNow). The background repair's waits and the
// sweep and marker-pass ticks run on the store's timer clock instead, the wall clock unless a test
// sets a fake (WithKnownSessionTimers).
func WithKnownSessionClock(now func() time.Time) KnownSessionsOption {
	return func(o *knownSessionsOpts) { o.now = now }
}

// WithKnownSessionTimers sets the clock the store's timers run on: the background repair's waits
// and each of its attempts' deadlines (repairUntilStopped, retryRepair), and the sweep's hourly and
// marker-pass ticks (sweepUntilStopped), the wall clock unless a test sets a fake it moves itself
// rather than wait an hour. It changes no record's time, which the store's clock stamps
// (WithKnownSessionClock). The listener passes none.
func WithKnownSessionTimers(c envoyclock.Clock) KnownSessionsOption {
	return func(o *knownSessionsOpts) { o.clock = c }
}

// KnownSessionTouches are the sessions whose known-session records the store's sweep touches
// (WithKnownSessionTouches). Sessions answers each session that is not gone and whose entry names
// this listener's machine, with the heartbeat its entry carried when it was listed
// (ListedSession): a session whose entry leaves after the listing is touched with that heartbeat,
// and one listed with none is touched with the last_seen its record holds. Ready waits for the
// session copy's first completed read, and answers ctx's error once ctx ends first: the sweep's
// start pass waits for it beside the store's own first read, so the pass after a start judges
// every session of the machine. Either may be nil: no Sessions touches nothing, and no Ready waits
// for nothing.
type KnownSessionTouches struct {
	Sessions func() []ListedSession
	Ready    func(context.Context) error
}

// ListedSession is one session KnownSessionTouches.Sessions lists: its id, and UpdatedAt, the
// last heartbeat its entry carried when it was listed (SessionEntry.UpdatedAt), 0 for none.
type ListedSession struct {
	SessionID string
	UpdatedAt int64
}

// WithKnownSessionTouches sets the sessions whose records the store's sweep touches once their
// last_seen is knownSessionTouchAge old (touchDue), so a session that is not gone stays known
// however long its registration writes nothing. Each touch writes the later of the record's
// last_seen and the session's listed heartbeat, so a record whose session's last heartbeat is
// itself that old is written again, unchanged but for the bucket's age, at every pass until the
// session is gone. The listener passes its session copy's (cmd/listener's knownTouchSessions). A
// store opened without it touches nothing, and its start pass waits for its own first read alone.
func WithKnownSessionTouches(touches KnownSessionTouches) KnownSessionsOption {
	return func(o *knownSessionsOpts) { o.touches = touches }
}

// KnownSessionCounters count the bucket writes the store's sweep sends on its two paths, each as it
// is sent (kvchunk.Sent): Refreshes the writes of a touch (touch), and ChunksCollected the deletes
// of the collection of the chunks no record names (collectChunks). A nil field counts nothing.
type KnownSessionCounters struct {
	Refreshes, ChunksCollected kvchunk.Sent
}

// WithKnownSessionCounters sets the counters of the sweep's bucket writes (KnownSessionCounters).
// No other write of the store - a registration, a subscription change, a clean stop
// (TouchWithin), a principal's clearing - moves them, and a store opened without it counts
// nothing. The listener passes its production-check counters (cmd/listener's
// productionCheckCounters).
func WithKnownSessionCounters(counters KnownSessionCounters) KnownSessionsOption {
	return func(o *knownSessionsOpts) { o.counters = counters }
}

// WithKnownSessionBucketWrap wraps the handle of the bucket each attempt of the store opens
// (openBucket), at the start and in the background repair alike, so a test sees or holds each call
// the store makes through it: wrap is given the handle the attempt opened, and answers the handle
// the store uses in its place, which a test builds over the given handle's own jetstream handle
// and connection (bus.NewKeyValue), wrapping its legacy handle and the jetstream handle a write
// under its caller's context goes through (bus.KeyValue.WatchHandle) alike. A watcher's move to
// another connection (Rewatch) opens a handle of its own, which the wrap does not reach. The
// listener passes none.
func WithKnownSessionBucketWrap(wrap func(bus.KeyValue) bus.KeyValue) KnownSessionsOption {
	return func(o *knownSessionsOpts) { o.bucketWrap = wrap }
}

// WithKnownSessionCensusView keeps the absence census's rows (CensusKeyPrefix) in a view of their
// own, for a listener whose census is enabled. Without it the watcher drops every census key at
// its prefix and holds nothing of it: Dispatch, a host listener and a listener with the census
// off pay no memory for the census.
func WithKnownSessionCensusView(enabled bool) KnownSessionsOption {
	return func(o *knownSessionsOpts) { o.censusView = enabled }
}

// WithKnownSessionRepairs has report called at the end of each attempt of the store's background
// repair (repairUntilStopped), with that attempt's error, nil for one that succeeded. A failed
// attempt logs nothing: its next attempt waits on the store's clock, so a test that moves that
// clock itself learns here that the attempt it waits on ended without the bucket, and fails at
// once naming the error rather than waiting for a retry its clock will never reach. report runs on
// the repair's goroutine and must not block. No deployment sets it.
func WithKnownSessionRepairs(report func(error)) KnownSessionsOption {
	return func(o *knownSessionsOpts) { o.repairs = report }
}

// WithKnownSessionOpenWait sets the wait of each attempt's one request for the bucket
// (openKnownBucket), knownBucketOpenWait unless a test or a test build sets another: a test whose
// user may not open the bucket shortens it to read the store that did not open without waiting out
// the production wait; a test whose rows need the bucket open sets the time left to its shared
// give-up (cmd/listener's untilGiveUp(t) in known_session_hook_test.go and send_state_test.go's
// openKnownSessionsOn), and cmd/listener/main.go passes storeRequestWait() for test builds (0 in
// every deployed build, which keeps 2 s). A d of zero or less keeps knownBucketOpenWait. No
// deployment sets it.
func WithKnownSessionOpenWait(d time.Duration) KnownSessionsOption {
	return func(o *knownSessionsOpts) {
		if d > 0 {
			o.openWait = d
		}
	}
}

// WithKnownSessionServeWait sets the wait every bucket call after the open gets, the JetStream
// MaxWait openKnownBucket gives the bucket's handle, knownBucketServeWait unless a test sets it: a
// test whose rows need each call answered sets the time left to its shared give-up, so a call the
// server answers late is not ended at 10 s. A d of zero or less keeps knownBucketServeWait. No
// deployment sets it.
func WithKnownSessionServeWait(d time.Duration) KnownSessionsOption {
	return func(o *knownSessionsOpts) {
		if d > 0 {
			o.serveWait = d
		}
	}
}

// KnownSessions is a cache-backed view of the envoy_known_sessions bucket: every session that
// registered through any listener within KnownSessionRetention, keyed by session id. A long-lived
// watcher (kvwatch) keeps the records in memory (kvwatch.Copy) with a subject index of their
// topics (store.TopicMatcher), so every read - one record by id, or the records whose topics match
// a published topic - answers from memory and makes no JetStream call. A publish counts its
// recipients per request against up to ~100,000 records, which neither a per-key Get nor a linear
// scan can serve.
//
// The store answers only while its copy can be served (Opened): once the watcher's first read of
// the bucket has delivered every record, and for as long as the copy follows the bucket or
// stopped following it no longer ago than the watcher's stale bound, two minutes
// (kvwatch.Watcher.Servable), the rule every cache of the listener answers by. Past that bound,
// and before the bucket opens, it answers no record and no match, so a publish leaves its counts
// out and a send to a session with no entry answers 404, as on a listener that has no bucket.
//
// If the first open failed because the NATS user lacked the grant, the store keeps retrying and
// opens the bucket once the grant is in place (repairUntilStopped). If the bucket was missing
// at startup, an operator creates it with `envoy-infra buckets create`, and the next self-health
// tick that finds it wakes the retry (BucketPresent). If the bucket was deleted under a running
// store, the operator creates it the same way and the watcher follows the new bucket on its own.
//
// While the bucket is not open, a registration records no principal (AdmitRegistration and
// RecordRegistrationWithin return ErrKnownSessionsUnavailable). The registration route admits
// it with a warning, and the claim route refuses every handover while it reads
// ErrKnownSessionsUnavailable. A nil *KnownSessions answers nothing and writes nothing,
// returning nil even from a registration's write. It is used when the listener could not build
// a JetStream context at all or a test builds handlers without a store. Every method is safe
// on a nil receiver, so callers do not need a nil check.
type KnownSessions struct {
	now func() time.Time
	// clock arms the background repair's waits and each attempt's deadline, and the sweep and
	// marker-pass ticks; nil, as in a store built from a struct literal, is the wall clock
	// (repairUntilStopped, retryRepair, sweepUntilStopped).
	clock envoyclock.Clock
	log   *slog.Logger
	// replicas is the copies the bucket is created with, kept for the attempts that follow a
	// bucket that did not open, openWait the wait of each attempt's request for the bucket, and
	// serveWait the wait of every bucket call through the handle an attempt opens; retryFirst and
	// retryMax are the waits between the attempts, and watchOptions what a test adds to the
	// watcher's options. chunkBarrierWait bounds how long collectChunks waits for the copy to catch
	// up with the bucket's stream; zero uses kvchunk.WriteBound, and only tests set it.
	replicas         int
	openWait         time.Duration
	serveWait        time.Duration
	retryFirst       time.Duration
	retryMax         time.Duration
	watchOptions     []kvwatch.Option
	chunkBarrierWait time.Duration
	// bucketMissing is whether the last open found the bucket missing rather than unreadable.
	// The listener reports it as missing and wakes the next attempt when it finds it present.
	bucketMissing atomic.Bool
	// touches are the sessions whose records the sweep touches (touchDue), none unless the
	// listener passed them (WithKnownSessionTouches).
	touches KnownSessionTouches
	// counters count the sweep's bucket writes (WithKnownSessionCounters), and bucketWrap wraps
	// the handle each attempt opens (WithKnownSessionBucketWrap); neither is set unless the
	// listener or a test passed it.
	counters   KnownSessionCounters
	bucketWrap func(bus.KeyValue) bus.KeyValue
	repairs    func(error)

	// mu guards records, chunks, markers, topics and unknown, which are kept in step: every record
	// the copy stores or removes for the bucket's sake is indexed or unindexed, and its unknown keys
	// kept or dropped, through its rows (newKnownSessions) and the write-through (writeRecord), and
	// the sweep removes from records, topics and unknown alike. chunks is the copy of the bucket's
	// chunks (kvchunk.Chunks), fed and swept by the same reads as records: the copy joins a record
	// stored in chunks from it, and the sweep collects from it the chunks no record names. markers
	// is the chunk keys the watcher delivered as removed, which the marker pass purges
	// (purgeChunkMarkers).
	mu      sync.RWMutex
	records kvwatch.Copy[knownRow]
	chunks  *kvchunk.Chunks
	markers *kvchunk.Markers
	topics  *store.TopicMatcher
	// unknown holds the JSON of every key a record the copy holds carries that KnownSession does
	// not name - a field a newer build writes - for each record that carries one, by session id.
	// writeWithin writes them back beside the known fields (store.EncodeKeeping), so a rewrite
	// through this build (RecordWithin, TouchWithin) keeps them while pods of two builds take
	// turns writing one session's record during a roll, as a registration keeps a newer build's
	// keys of its session entry (SessionEntry.unknown). They are kept here rather than in a field
	// of KnownSession because nearly no record carries any: a field would widen every slot of the
	// copy's map by 8 bytes, 1 MiB over the 100,000 records
	// TestKnownSessionsMemoryForAHundredThousandRecords holds. A value is never modified once
	// decoded, so a write may carry it as it stands.
	unknown map[string]map[string]json.RawMessage
	// census is the copy of the absence census's rows (CensusKeyPrefix), which the watcher's
	// decode sends here instead of to records, so no known-session read and no sweep sees them.
	census kvwatch.Copy[CensusRow]
	// censusView says census keys go to census; without it they are dropped
	// (WithKnownSessionCensusView).
	censusView bool
	// markerPurgeFailed is set once a marker pass that failed has been logged, so a NATS user
	// without STREAM.PURGE on the bucket says so once per process rather than every pass, and
	// cleared by a pass that purged.
	markerPurgeFailed atomic.Bool

	// openMu guards conn, watcher, asked and covered. The watcher is installed when the bucket
	// opens, which is at OpenKnownSessions for a listener whose user may open it and at a later
	// attempt for one whose grant arrives while it runs.
	openMu sync.RWMutex
	// conn is the connection the bucket is opened on, the one the store was opened with until a
	// connection event moves the store to another (Rewatch).
	conn *nats.Conn
	// watcher feeds the records from the bucket and holds the handle the store writes through,
	// nil until the bucket opens.
	watcher *kvwatch.Watcher
	// asked counts the moves the listener has asked for, one per connection event (Rewatch), and
	// covered is the count the last attempt that succeeded carried out. They are counted rather
	// than compared as connections because nats.go reconnects in place: the connection such an
	// event hands back is the one the watcher is already on, and its subscriptions are gone all
	// the same. covered < asked is a store whose watcher and write handle are on a connection the
	// listener has left, which is what the background repair repairs and what a move that
	// succeeded takes away from it.
	asked   uint64
	covered uint64

	// repairMu serializes the attempts to repair the store, a reconnect hook's own (Rewatch) and
	// the background retry's, so the watcher is never moved by two callers at once; and it guards
	// repairing and moveFailed. Exactly one retry runs, or none: it is armed only under this lock
	// and only while none runs (armRepair), and only the goroutine itself retires it, in the same
	// hold as the attempt that found nothing left to repair. It is a ctxlock.Mutex so that a
	// reconnect hook's run waits for it only while the run lasts (LockContext): the retry holds it
	// through an attempt bounded by repairAttemptTimeout, and waiting out that attempt would hold
	// every other hook of the run behind it (TestTheHooksMoveDoesNotWaitOutTheRetrysAttempt).
	repairMu  ctxlock.Mutex
	repairing bool
	// moveFailed is set by a move to a recovered connection that failed and cleared by the next
	// that succeeds, whichever caller makes it, which is the move that logs the store back
	// (attemptRepair).
	moveFailed bool

	// wake makes the retry attempt at once and reset its delay after BucketPresent or a
	// reconnect without grant backoff (Rewatch).
	wake chan struct{}
	// firstRead is closed by the first read of the bucket that reached its end
	// (knownCache.CompleteRead), whichever watcher made it and whenever the bucket opened, under
	// mu, which makes the close once. The sweep's start pass waits for it (awaitStart).
	firstRead chan struct{}
	// stopped ends the sweep goroutine and the background repair; stopOnce closes it once,
	// whichever of StopWatch and EndWatch comes first.
	stopped  chan struct{}
	stopOnce sync.Once
	// registrationWriteFault, when set, runs before each registration's compare-and-swap write of
	// its record is sent (writeWithin), with the context that write is sent under, and an error it
	// returns fails that write unsent. It is unset outside tests (SetRegistrationWriteFault).
	registrationWriteFault atomic.Pointer[func(ctx context.Context, sessionID string) error]
}

// SetRegistrationWriteFault makes each registration's write of its record
// (RecordRegistrationWithin, RecordRegistrationAgainWithin) call fault first, with the context the
// write is sent under and the session's id, and fail, unsent, with the error it returns; nil
// removes it. It is a seam for tests, which stall a write past its bound or fail it as the bucket
// would; nothing else sets it.
func (s *KnownSessions) SetRegistrationWriteFault(fault func(ctx context.Context, sessionID string) error) {
	if fault == nil {
		s.registrationWriteFault.Store(nil)
		return
	}
	s.registrationWriteFault.Store(&fault)
}

// newKnownSessions is a store with no bucket open yet: no watcher, an empty copy and index, and
// the background goroutines not started.
func newKnownSessions(conn *nats.Conn, opts knownSessionsOpts) *KnownSessions {
	s := &KnownSessions{
		now:          opts.now,
		clock:        opts.clock,
		log:          opts.log,
		replicas:     opts.replicas,
		openWait:     opts.openWait,
		serveWait:    opts.serveWait,
		retryFirst:   opts.retryFirst,
		retryMax:     opts.retryMax,
		watchOptions: opts.watch,
		touches:      opts.touches,
		counters:     opts.counters,
		bucketWrap:   opts.bucketWrap,
		censusView:   opts.censusView,
		repairs:      opts.repairs,
		topics:       store.NewTopicMatcher(),
		chunks:       kvchunk.NewChunks(opts.now),
		markers:      kvchunk.NewMarkers(),
		conn:         conn,
		wake:         make(chan struct{}, 1),
		firstRead:    make(chan struct{}),
		stopped:      make(chan struct{}),
	}
	s.records = kvwatch.NewCopy(kvwatch.Rows[knownRow]{
		Decode: s.decodeKnownLocked,
		Stored: func(key string, row knownRow) { s.topics.Set(key, row.Topics) },
		Removed: func(key string, _ knownRow) {
			s.topics.Remove(key)
			delete(s.unknown, key)
		},
	})
	s.census = kvwatch.NewCopy(kvwatch.Rows[CensusRow]{
		Decode: func(entry kvwatch.Entry) (CensusRow, bool, error) {
			return CensusRow{Value: entry.Value, Written: entry.Created}, true, nil
		},
	})
	return s
}

// keepUnknown records unknown as the keys this build does not name of the record the copy holds
// for key, none when it is nil. The caller holds mu.
func (s *KnownSessions) keepUnknown(key string, unknown map[string]json.RawMessage) {
	if unknown == nil {
		delete(s.unknown, key)
		return
	}
	if s.unknown == nil {
		s.unknown = map[string]map[string]json.RawMessage{}
	}
	s.unknown[key] = unknown
}

// startWatch installs the watcher of the bucket kv is a handle on, and starts it: the watcher
// fills the records in the background, as the session registry's does, since a synchronous read
// of every key blocks for seconds when the bucket's leader is remote. A store already stopped
// installs nothing, so a bucket that opens during a shutdown leaves no watcher behind: StopWatch
// and EndWatch take openMu to read the watcher, so one installed here is theirs to stop and one
// installed after them is not installed at all.
//
// A read whose scan timed out completes nothing, so it leaves the store not open (Opened), and the
// watcher reads the bucket again itself (kvwatch.Watcher.readAgainLater): no rescan of the
// store's own is needed for a scan that stalled.
func (s *KnownSessions) startWatch(kv bus.KeyValue) {
	s.openMu.Lock()
	defer s.openMu.Unlock()
	select {
	case <-s.stopped:
		return
	default:
	}
	// The watcher's Rewatch opens the bucket again with the serve wait the open gave it, on the
	// legacy handle (WithRequestWait) and on the jetstream one (bus.KeyValue.DefaultWait).
	options := append([]kvwatch.Option{kvwatch.WithLogger(s.log), kvwatch.WithRequestWait(s.serveWait)}, s.watchOptions...)
	s.watcher = kvwatch.New("known session store", kv, knownCache{s}, options...)
	s.watcher.Start()
}

// repairResult is what one attempt to repair the store left behind (attemptRepair).
type repairResult int

const (
	// repairNothing is an attempt that found the store current already: its bucket is open and
	// its watcher is on the connection the store holds now, because the move a connection event
	// asked for was made by whoever got there first. It is what ends the background retry.
	repairNothing repairResult = iota
	// repairOpened is an attempt that opened a bucket that had never opened, and installed its
	// watcher.
	repairOpened
	// repairMoved is an attempt that moved the watcher, and the handle the store writes through,
	// to the connection the store holds now.
	repairMoved
)

// repairUntilStopped is the store's one background repair: it attempts the store again, waiting
// retryFirst and then twice the wait before it up to retryMax, until an attempt finds nothing
// left to repair or the store is stopped. An attempt that repaired something starts the waits
// over, so a move that fails after a long denial is not left waiting out the cap, and so does a
// connection event that found no bucket open and no active grant backoff (wake).
//
// It repairs both of the states the store can be left in - a bucket that never opened, and a
// watcher a failed move left on a connection the listener has left - because they are one
// repair, make the store current on the connection it holds now, and because one loop is what
// makes two of them impossible: it is armed only under repairMu and only while none runs
// (armRepair), and only this goroutine retires it. A second connection event while it runs is
// another move for the attempt it is already making or for the next one, not a retry of its own,
// and a stop ends it wherever it is.
//
// The store repairs a failed move itself, in this loop and nowhere else: it is kept out of the
// listener's self-health rebuild, so this loop is the whole repair.
//
// It goes on past the attempt that repaired the store rather than ending there, so a move asked
// for while that attempt ran - whose connection the attempt never saw - is repaired too. The
// attempt after it finds nothing to repair and ends the retry.
//
// A bucket that opens is not the end of it: the watcher it installs fills the records in the
// background, and until it has, the store answers for none of the sessions the bucket knows, so
// the open is reported only once the copy has become servable (awaitOpened). That wait runs on a
// goroutine of its own, never in this loop, which makes its next attempt after its first wait, as
// after any repair. The first read can last as long as the repair of a failed move: a disconnect
// during it completes nothing and wakes no waiter (kvwatch.Watcher.Disconnected), and nats.go
// keeps the watcher's subscription open, so no end of the watcher ends the wait either. A loop
// blocked in that wait would stay armed while it repaired nothing, so the move of the reconnect
// after that disconnect, when it failed, would arm no retry (armRepair), and the store would stay
// off the bucket until the next connection event. The next attempt instead moves the watcher such
// a move left behind, or finds nothing and retires the retry, and a move that fails after that
// arms a fresh one; a watch that ends before its first read completes arms one too (awaitOpened).
// The bucket opens once, so at most one such wait runs per store, and it ends at the stop.
//
// The loop logs successful repairs. The bus logs refusals once per bucket and request kind
// until the server answers a request of that kind; the store does not log each failed attempt.
func (s *KnownSessions) repairUntilStopped(wait time.Duration) {
	clk := cmp.Or[envoyclock.Clock](s.clock, envoyclock.Real())
	for {
		timer := clk.NewTimer(wait)
		select {
		case <-s.stopped:
			timer.Stop()
			s.retireRepair()
			return
		case <-s.wake:
			wait = s.retryFirst
		case <-timer.C():
		}
		timer.Stop()
		result, err := s.retryRepair()
		if s.repairs != nil {
			s.repairs(err)
		}
		switch {
		case errors.Is(err, bus.ErrCopiedBucketGrantBackoff), errors.Is(err, nats.ErrPermissionViolation):
			s.openMu.RLock()
			conn := s.conn
			s.openMu.RUnlock()
			wait = knownGrantWait(conn, err)
			continue
		case err != nil:
			wait = min(2*wait, s.retryMax)
			continue
		}
		wait = s.retryFirst
		switch result {
		case repairNothing:
			return
		case repairOpened:
			go s.awaitOpened()
		case repairMoved:
		}
	}
}

// retryRepair is the background retry's attempt (attemptRepair), which retires the retry when it
// found nothing left to repair. The retirement is made in the same hold as that reading, so no
// second retry is armed between this goroutine's last attempt and its end, and no attempt of
// another caller's lands between them either. The attempt ends repairAttemptTimeout after it
// began, on the store's clock, or when the store stops (untilStopped), so a stalled bucket lookup,
// create or watcher move releases repairMu without waiting for the store's lifetime to end.
func (s *KnownSessions) retryRepair() (repairResult, error) {
	s.repairMu.Lock()
	defer s.repairMu.Unlock()
	ctx, cancel := s.untilStopped()
	defer cancel()
	ctx, cancelAttempt := cmp.Or[envoyclock.Clock](s.clock, envoyclock.Real()).WithTimeout(ctx, repairAttemptTimeout)
	defer cancelAttempt()
	result, err := s.attemptRepair(ctx)
	if err == nil && result == repairNothing {
		s.repairing = false
	}
	return result, err
}

// repairOnce is one attempt a caller of its own makes, the reconnect hook's move (Rewatch), which
// waits on nothing past ctx, the hook's run. It leaves the retry as it found it: a caller that
// fails arms one (armRepair), and one that succeeds leaves the running retry to find at its next
// attempt that there is nothing left to repair, which is where a retry is retired. Its wait for
// repairMu ends with ctx too (repairMu's LockContext), since the retry holds that lock through an
// attempt of its own.
func (s *KnownSessions) repairOnce(ctx context.Context) (repairResult, error) {
	if err := s.repairMu.LockContext(ctx); err != nil {
		return repairNothing, err
	}
	defer s.repairMu.Unlock()
	return s.attemptRepair(ctx)
}

// attemptRepair makes one attempt to make the store current on the connection it holds now: it
// opens the bucket while that has never opened, and otherwise moves the watcher and the handle
// the store writes through to that connection, while a move is owed (covered, asked) or the
// watcher has ended without one (kvwatch.Watcher.Err), which the listener's self-health rebuild
// repairs for every other cache and nothing repairs for this one. Callers hold repairMu, so the
// connection it reads is the one the store holds for the whole attempt and no other attempt is
// moving the watcher meanwhile: the watcher cannot be put back onto a connection the store has
// already left.
//
// A move that succeeds after one that failed says so in one line, whichever caller makes it: the
// background retry, or the next connection event's own move (Rewatch). The line is the store's
// report that it is back, so it is written for every such repair and only for one: a move that
// follows a connection event with nothing failed before it is the ordinary path, and says nothing.
func (s *KnownSessions) attemptRepair(ctx context.Context) (repairResult, error) {
	s.openMu.RLock()
	conn, watcher, asked, covered := s.conn, s.watcher, s.asked, s.covered
	s.openMu.RUnlock()
	switch {
	case watcher == nil:
		kv, err := s.openBucket(ctx, conn)
		if err != nil {
			return repairNothing, err
		}
		s.startWatch(kv)
		s.cover(asked)
		return repairOpened, nil
	case covered < asked || watcher.Err() != nil:
		if err := watcher.Rewatch(ctx, conn); err != nil {
			s.moveFailed = true
			return repairNothing, err
		}
		s.cover(asked)
		if s.moveFailed {
			s.moveFailed = false
			s.logger().Info("the known-session cache is back on this listener's NATS connection; it answers its records and a publish's recipient count from the bucket again once its read of it completes",
				slog.String("bucket", bus.KnownSessionBucket))
		}
		return repairMoved, nil
	default:
		return repairNothing, nil
	}
}

// cover records that the attempt that just succeeded carried out every move asked for up to
// asked, the count it read before it began. A move asked for while it ran is not among them: it
// names the connection that attempt never read, so the attempt after it makes that one.
func (s *KnownSessions) cover(asked uint64) {
	s.openMu.Lock()
	if asked > s.covered {
		s.covered = asked
	}
	s.openMu.Unlock()
}

// armRepair starts the background repair unless one runs already or the store has stopped. A
// store that stopped repairs nothing: its watcher is retired and startWatch installs none.
func (s *KnownSessions) armRepair(wait time.Duration) {
	s.repairMu.Lock()
	defer s.repairMu.Unlock()
	s.armRepairLocked(wait)
}

// armRepairWithin is armRepair for a reconnect hook's run, whose wait for repairMu ends with ctx
// (LockContext). A run that ends first arms nothing: its connection is gone, the run is superseded
// and leaves the hooks due, and the run the next connection event brings asks again (Rewatch).
func (s *KnownSessions) armRepairWithin(ctx context.Context, wait time.Duration) {
	if s.repairMu.LockContext(ctx) != nil {
		return
	}
	defer s.repairMu.Unlock()
	s.armRepairLocked(wait)
}

// armRepairLocked is armRepair's step, for a caller holding repairMu.
func (s *KnownSessions) armRepairLocked(wait time.Duration) {
	if s.repairing {
		return
	}
	select {
	case <-s.stopped:
		return
	default:
	}
	s.repairing = true
	go s.repairUntilStopped(wait)
}

// retireRepair records that no background repair runs, for the goroutine that ended at the stop.
// A repair armed beside it is refused by the same stop (armRepair).
func (s *KnownSessions) retireRepair() {
	s.repairMu.Lock()
	s.repairing = false
	s.repairMu.Unlock()
}

// awaitOpened waits for the watcher an attempt installed to complete its first read, the state
// Opened reports, and logs the one line that says the store reads and writes the bucket from now
// on. Until that read the store answers for none of the sessions the bucket knows: the listener's
// start gates exactly this hazard with WaitForCacheReady before it serves, and nothing gates the
// attempt that opens the bucket later. The line is written after the wait, so it means what it
// says.
//
// The background retry runs it on a goroutine of its own once an attempt has opened the bucket
// (repairUntilStopped), and never waits on it, because the read it waits for can wait on that
// retry: a disconnect during the first read completes nothing, and the read that completes then
// is the one a move installs, the reconnect's own or, once that failed, the retry's. It waits
// until a read of the watcher completes, whichever move installed it, or until the store stops
// (untilStopped). The bucket opens once, so a store waits here once at most.
func (s *KnownSessions) awaitOpened() {
	watcher := s.watch()
	if watcher == nil {
		// The store stopped while the attempt ran, so startWatch installed nothing.
		return
	}
	ctx, cancel := s.untilStopped()
	defer cancel()
	if err := watcher.WaitComplete(ctx); err != nil {
		// The store stopped, or the watch ended before it had read the bucket. Opened stays false,
		// which leaves a publish's count out rather than answering it from a cache that holds part
		// of it. The retry went on without this wait and may have retired before the watch ended,
		// so a watch that ended arms it again, and its next attempt moves the watcher that ended
		// (attemptRepair); after a stop it arms nothing (armRepair).
		s.armRepair(s.retryFirst)
		return
	}
	s.logger().Info("the known-session bucket is open; this listener writes and reads the 30-day records from now on",
		slog.String("bucket", bus.KnownSessionBucket))
}

// untilStopped is a context that ends when the store does, for a background wait that must not
// outlive a shutdown, and its cancel, which the waiter calls once it is done. Its goroutine ends
// with either.
func (s *KnownSessions) untilStopped() (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		select {
		case <-s.stopped:
			cancel()
		case <-ctx.Done():
		}
	}()
	return ctx, cancel
}

// watch is the store's watcher, or nil while its bucket is not open. A nil store has none either,
// so one read of this covers both.
func (s *KnownSessions) watch() *kvwatch.Watcher {
	if s == nil {
		return nil
	}
	s.openMu.RLock()
	defer s.openMu.RUnlock()
	return s.watcher
}

// Opened reports whether the store answers: its bucket is open and its copy can be served
// (kvwatch.Watcher.Servable). A copy can be served once the watcher's first read of the bucket has
// delivered every record, and for as long as it follows the bucket or stopped following it - a
// disconnect, a move to a recovered connection that failed - no longer ago than the watcher's
// stale bound, two minutes, the rule every cache of the listener answers by. A store whose NATS
// user may not open the bucket answers false until an attempt of its own opens it and that read
// completes, and a nil store for good.
//
// Get and MatchEach answer nothing while this is false, so a caller whose answer would mean
// something narrower than it names - a publish's recipient count, which these records are half of
// - reads this and leaves that answer out instead of sending the live sessions alone, and a send
// to a session with no entry answers 404 as it does on a listener with no bucket.
//
// The completed read is half of this on purpose. A bucket is opened in one request and read in a
// pass over every key it holds, and between the two the store holds no record of a session the
// bucket knows: a send would be refused `404 no live session` for a session Envoy does know, and a
// publish would count its recipients low, which are the two failures this store exists to remove.
// A scan that timed out completes nothing, and neither does one a disconnect overlapped, so the
// store reports itself open only once a read has delivered every record.
func (s *KnownSessions) Opened() bool {
	watcher := s.watch()
	return watcher != nil && watcher.Servable() == nil
}

// Unreadable reports whether the store's bucket is not open and its last attempt found it not
// missing but unreadable: the listener's NATS user may not read it yet, a hub whose users were
// rendered before that bucket's grant. The server refuses and drops a request for that
// bucket's stream, so a read of it can find nothing, present or missing; the store's own retry
// asks again (repairUntilStopped), and the listener's self-health monitor leaves the bucket to it.
// A store whose bucket is open, or whose last attempt found it missing, answers false, and so does
// a nil store, which made no attempt.
func (s *KnownSessions) Unreadable() bool {
	return s != nil && s.watch() == nil && !s.bucketMissing.Load()
}

// BucketMissing reports whether the store's bucket is not open because its last attempt found it
// missing: the server says it holds none. The store then answers no record and writes none, as an
// unreadable one does, and retries the open (repairUntilStopped); a nil store answers false.
func (s *KnownSessions) BucketMissing() bool {
	return s != nil && s.watch() == nil && s.bucketMissing.Load()
}

// BucketPresent is the listener's word that a read of the store's bucket's stream found it there
// (the self-health monitor's tick). A store whose last attempt found the bucket missing, and so
// never opened it, then attempts again now, rather than at its retry's next attempt, which
// backs off to retryMax. It writes and answers records within a tick of the operator creating
// the bucket, not up to five minutes after the monitor and /healthz already read it there.
// An open store's watcher follows a recreated bucket by itself. If the store cannot read the
// bucket, it keeps its own retry schedule. The wait for the retry's lock ends with ctx.
func (s *KnownSessions) BucketPresent(ctx context.Context) {
	if s == nil || s.watch() != nil || !s.bucketMissing.Load() {
		return
	}
	select {
	case s.wake <- struct{}{}:
	default:
	}
	s.armRepairWithin(ctx, s.retryFirst)
}

// logger is the logger WithKnownSessionLogger set, or the default one.
func (s *KnownSessions) logger() *slog.Logger {
	if s.log == nil {
		return slog.Default()
	}
	return s.log
}

// Get returns sessionID's record, and whether the store holds one that has not aged out of
// KnownSessionRetention while it answers at all (Opened). It reads memory alone and makes no
// bucket call, so a caller on a request path pays nothing for it; a record past the retention
// answers as no record, whether or not the sweep has dropped it yet.
func (s *KnownSessions) Get(sessionID string) (KnownSession, bool) {
	if !s.Opened() {
		return KnownSession{}, false
	}
	row, ok := s.cached(sessionID)
	return row.session(), ok
}

// cached is the row the copy holds for sessionID within the retention, whether or not the store
// answers (cachedKeeping, without the keys it keeps): the record Get answers and the one a clean
// stop rewrites (TouchWithin). Callers hold no lock.
func (s *KnownSessions) cached(sessionID string) (knownRow, bool) {
	row, _, ok := s.cachedKeeping(sessionID)
	return row, ok
}

// cachedKeeping is the row the copy holds for sessionID within the retention, whether or not the
// store answers, with the keys of its record this build does not name (unknown): what a write
// (writeWithin) compares against for its throttle, replaces, deleting the chunks of its layout
// that no other record names (ownLayout), and carries those keys onto the record it writes.
// Callers hold no lock.
func (s *KnownSessions) cachedKeeping(sessionID string) (knownRow, map[string]json.RawMessage, bool) {
	cutoff := s.cutoff()
	s.mu.RLock()
	defer s.mu.RUnlock()
	row, ok := s.records.Get(sessionID)
	if !ok || row.LastSeen < cutoff {
		return knownRow{}, nil, false
	}
	return row, s.unknown[sessionID], true
}

// MatchEach calls visit with each record whose topics match topic (routing.Match's rules), once
// per record and in no order, looked up in the store's subject index, while the store answers at
// all (Opened). A record past the retention is left out, as Get leaves it out. visit runs under
// the store's read lock, so it must not call back into the store or block. A publish's recipient
// count reads the store this way, the only read of the matching records there is: it holds a set
// of the session ids it has counted either way, so a list and a sort of the records would be work
// it threw away.
func (s *KnownSessions) MatchEach(topic string, visit func(KnownSession)) {
	if !s.Opened() {
		return
	}
	s.eachMatch(topic, visit)
}

// eachMatch is MatchEach over the copy, whether or not the store answers.
func (s *KnownSessions) eachMatch(topic string, visit func(KnownSession)) {
	cutoff := s.cutoff()
	s.mu.RLock()
	defer s.mu.RUnlock()
	s.topics.Match(topic, func(key string) {
		if row, ok := s.records.Get(key); ok && row.LastSeen >= cutoff {
			visit(row.session())
		}
	})
}

// RecordWithin writes record, stamped with the store's clock, its bucket write waiting no longer
// than ctx, nor past the loss of the connection it goes out on (bus.BoundedOn): an HTTP route
// passes its request's own context. A record whose content equals the one the store holds is not
// written while that one is younger than KnownSessionRefreshAge, so writes that repeat the same
// content, a full registration's among them (RecordRegistrationWithin), cost one write per refresh
// age. What that skip compares is this listener's own copy of the record
// (cachedKeeping), never the bucket: the record as this listener's watcher last delivered it, or
// as this listener's own write left it (store.Registry.UpsertPlanned, by contrast, reads the stored
// row). A record another listener wrote is therefore compared as this listener's watcher last
// delivered it: the throttle holds across every listener that serves the session once each one's
// watcher has delivered the others' writes, and a write made before that compares an older copy,
// which costs at most one write of a record the bucket already holds.
//
// RecordWithin ignores the record's Principal, PrincipalRecorded and Scope, and writes the ones the
// bucket holds: the routes that write here - an interest change, a role claim's narrowing of the
// session it took the role from - are no registration and know no principal, which is a
// registration's alone to write, fenced on its admission (RecordRegistrationWithin). A write that
// keeps the stored principal reads the record from the bucket's stream leader and writes over that
// very revision (a compare-and-swap), so a registration another listener wrote a moment before -
// which this listener's copy may not hold yet - is never written back over with the principal it
// replaced; a write another one beat reads the leader again, up to knownKeepAttempts times. A
// leader read that did not answer writes nothing and is the error: the principal this listener's
// copy names can be one a later registration replaced, and no write may put it back.
//
// RecordWithin creates no record: where the bucket's leader holds no record of the session - its
// stream holds no message for the key, or a delete or purge marker, or a put the server wrote - it
// writes nothing and answers nil, whatever this listener's copy holds. Only a registration knows the
// principal a record names (RecordRegistrationWithin). A record this write created would name none
// recorded, and cmd/listener's handover gate refuses a handover from a session whose record says
// so (recordedPrincipal), while it holds a handover from a session with no record pending until a
// registration records one.
//
// A record whose encoding is past one NATS message is written in chunks and a manifest naming
// them (kvchunk.Write), and the chunks of the record it replaces, as this listener's copy holds
// it, are deleted once it lands; the store's sweep collects what a write that stopped part way
// left (collectChunks). That copy, not the bucket stream's leader, decides the delete:
// internal/bus/kv_leader_read.go names it among the deletes a copy decides, and why it is safe.
//
// A store whose bucket is not open - its user may not read it yet, a hub whose users were rendered
// before that bucket's grant, or its last attempt found it missing - writes nothing and
// answers nil, as a nil store does: its reads answer no record either, so nothing it could write
// would be read, and the listener serves without the bucket. So does a write that failed where a
// read of the bucket's stream then finds none, a bucket deleted under the store's watcher: nothing
// landed, and the listener names the bucket missing from its own read. Any other failure, a write
// past ctx among them, is answered as itself, and the registration logs it and is answered.
//
// sent is the series the caller counts this call's bucket writes on, nil for none: each chunk,
// head and delete of a replaced chunk it sends, a beaten head and each attempt after it included,
// counted as it is sent (writeWithin, kvchunk.Write).
func (s *KnownSessions) RecordWithin(ctx context.Context, record KnownSession, sent kvchunk.Sent) error {
	return s.writeWithin(ctx, record, true, nil, sent)
}

// writeWithin is the write every one of this store's write paths makes. throttled is
// RecordWithin's skip of an unchanged record younger than the refresh age; TouchWithin passes
// false, since a clean stop is one write per session lifetime and the whole point of it is to move
// last_seen. admission is a registration's (RecordRegistrationWithin), whose write is fenced on
// it and records the record's principal; every other write passes nil, a write that keeps the
// stored principal: the principal the bucket holds, whatever principal the record carries
// (RecordWithin, TouchWithin), so no write but a registration's ever writes a principal, or
// creates a record.
//
// A write that keeps the stored principal skips an unchanged record on this listener's copy
// alone, since it changes no principal. A registration's skip is confirmed by its admission,
// which found the record naming its principal, and the projects this registration's token lists
// recorded under it, at the bucket's leader (Admission), and by one more
// leader read that finds the record still at the admission's revision (leaderAt): the copy can
// be behind a registration of the session as another principal, or as this one with another
// token's projects, through another listener, made before the admission or after it, and skipping
// on it alone would answer the registration as recorded while that registration stands as the
// session's last. That costs each registration the copy throttles one leader read. A skip the
// leader does not confirm, or does not answer for, is the registration's compare-and-swap write
// instead.
//
// A registration's write is one compare-and-swap at its admission's revision: a write another one
// beat writes nothing and is ErrPrincipalUnrecorded and ErrRecordWrittenSince
// (RecordRegistrationWithin). A write that keeps the stored principal reads the record from the
// bucket's leader, writes the principal the leader holds over that very revision, and reads the
// leader again after a write another one beat, up to knownKeepAttempts times. Where the leader
// holds no record of the session, it writes nothing (RecordWithin says why).
//
// It returns nil after a successful write or a skipped write, when there is no watcher or the
// record names no session, and when a write that keeps the stored principal finds that the bucket
// was deleted or that its leader holds no record of the session. A registration's write that finds
// the bucket deleted returns ErrKnownSessionsUnavailable; other failures return their error. A nil
// result does not promise that a record was written.
// RecordRegistrationWithin says what a registration's failure is read as, and cmd/listener's
// answerRegistration how the registration route answers it. A subscription change (RecordWithin)
// and a clean stop (TouchWithin) each answer whatever the write did, and the error is for the call
// site's WARN. sent is the series the caller counts each bucket write this sends on, nil for none
// (writeRecord).
func (s *KnownSessions) writeWithin(ctx context.Context, record KnownSession, throttled bool, admission *Admission, sent kvchunk.Sent) error {
	watcher := s.watch()
	if record.SessionID == "" || watcher == nil {
		return nil
	}
	now := s.now()
	// The keys this write carries that this build does not know - a newer build's fields
	// (unknown) - come from this listener's copy of the record (cachedKeeping), while the revision
	// the write lands at is not the copy's: it is the admission's, or the one the bucket's leader
	// answered. A copy behind another listener's write that added such keys carries none of them,
	// and this write drops them. A record the copy does not hold yet carries none, as in the
	// throttle below.
	held, unknown, holds := s.cachedKeeping(record.SessionID)
	if admission == nil && holds {
		record.keepRegistration(held.session())
	}
	record.LastSeen = now.UnixMilli()
	buf, err := store.EncodeKeeping(record, unknown)
	if err != nil {
		return err
	}
	if throttled && holds && now.UnixMilli()-held.LastSeen < KnownSessionRefreshAge.Milliseconds() {
		// What the skip asks is whether this write would store the record already there, so it
		// compares the two encodings rather than the fields one by one: a field added to
		// KnownSession, and the difference between a null and an empty list, are then covered by
		// the encoding itself. The stored record is stamped with this write's last_seen, the one
		// field a write of unchanged content would move.
		unchanged := held.session()
		unchanged.LastSeen = record.LastSeen
		stored, err := store.EncodeKeeping(unchanged, unknown)
		if err != nil {
			return err
		}
		if bytes.Equal(buf, stored) && (admission == nil || (admission.holds && admission.holdsScope(record.ScopeProjects()) && s.leaderAt(ctx, watcher, record.SessionID, admission.revision))) {
			return nil
		}
	}
	kv, epoch := watcher.Handle()
	if admission != nil {
		written, err := s.writeRecord(ctx, watcher, kv, epoch, record.SessionID, record, buf, unknown, held.stored(), func(ctx context.Context, kv bus.KeyValue, value []byte) (uint64, error) {
			if fault := s.registrationWriteFault.Load(); fault != nil {
				if err := (*fault)(ctx, record.SessionID); err != nil {
					return 0, err
				}
			}
			return kv.UpdateWithin(ctx, record.SessionID, value, admission.revision)
		}, sent)
		if err != nil {
			return err
		}
		if !written.Stored {
			// The message names no principal: the route answers it to the registering caller.
			return fmt.Errorf("%w: %w (session %s, revision %d), and nothing is written over it, so register again", ErrPrincipalUnrecorded, ErrRecordWrittenSince, record.SessionID, admission.revision)
		}
		return nil
	}
	for attempt := 1; ; attempt++ {
		stored, err := kv.ReadFromLeader(ctx, record.SessionID)
		if err != nil {
			if knownBucketGone(ctx, kv) {
				return nil
			}
			return fmt.Errorf("session: keep the principal of the known-session record of %s: %w", record.SessionID, err)
		}
		if stored.Kind != bus.LeaderPut {
			return nil
		}
		record.keepRegistration(leaderRegistration(stored))
		if buf, err = store.EncodeKeeping(record, unknown); err != nil {
			return err
		}
		head := func(ctx context.Context, kv bus.KeyValue, value []byte) (uint64, error) {
			return kv.UpdateWithin(ctx, record.SessionID, value, stored.Revision)
		}
		written, err := s.writeRecord(ctx, watcher, kv, epoch, record.SessionID, record, buf, unknown, held.stored(), head, sent)
		if errors.Is(err, ErrKnownSessionsUnavailable) {
			return nil
		}
		if err != nil {
			return err
		}
		if written.Stored {
			return nil
		}
		// Another write of the record landed between the leader read and this write.
		if attempt == knownKeepAttempts {
			return fmt.Errorf("session: the known-session record of %s was written by another write before each of %d writes over the revision the bucket's leader held", record.SessionID, knownKeepAttempts)
		}
	}
}

// RecordClaimScopeWithin writes, as sessionID's scope, projects, the projects the broker token of
// a role claim that landed listed, under the principal the session last registered as, so a
// stopped session is judged by the credential that last claimed with it, as its live entry was
// (session.SessionRegistry.ClaimCredentialWithin): a claim that moved the session to a private
// project leaves no older scope standing for its stop. cmd/listener's roleSetHandler calls it for
// a broker token's claim alone: a claim with no broker token keeps the session's credential, its
// record's scope among it.
//
// It is fenced to registration, the registration the claim's refresh left (PutClearingGap), and
// writes only through rewriteScopeWithin's read order: the record first, then the live entry:
//   - a live entry that holds the claim's registration (ClaimRegistration.Holds) stands, and the
//     claim writes its scope;
//   - a live entry that holds another registration, a registration admitted since or another
//     claim's refresh, has its own scope, and the claim writes nothing;
//   - no live entry is a session whose stop deleted it. The stop copied the live entry's scope and
//     admission token onto the record before it deleted the entry (RecordStopScopeWithin), so the
//     claim writes its scope only where the record names the claim's registration's token: that
//     stop stopped the claim's own registration, and no registration has written the record since
//     (each registration writes its own scope, naming no token). A record naming another token,
//     or none, is another registration's, and is left as it is.
//
// The write's scope carries the claim's registration's admission token. sent is the series the
// caller counts each bucket write of it on, as it is sent (rewriteScopeWithin), nil for none.
func (s *KnownSessions) RecordClaimScopeWithin(ctx context.Context, sessionID string, projects []string, registration ClaimRegistration, live func(context.Context) (SessionEntry, bool, error), sent kvchunk.Sent) error {
	return s.rewriteScopeWithin(ctx, sessionID, "the claim's scope", true, live, func(record KnownSession, entry SessionEntry, found bool) (*KnownScope, error) {
		switch {
		case found && !registration.Holds(entry):
			return nil, nil
		case !found && (registration.AdmissionToken == "" || record.Scope == nil || record.Scope.registration != registration.AdmissionToken):
			return nil, nil
		}
		return &KnownScope{projects: slices.Clone(projects), principal: record.Principal, registration: registration.AdmissionToken}, nil
	}, sent)
}

// RecordStopScopeWithin copies the credential of stopping.Entry, the live revision the stop is
// about to delete - its projects - onto sessionID's known-session record as the record's scope,
// under the principal the record names, with that entry's admission token. The stop runs it on the
// very revision it then deletes, fenced on that revision (SessionRegistry.StopWithin), and runs it
// again on the newer revision a lost delete reads, so the record holds the scope of the
// registration that stopped, a claim that landed on it included, whatever order the stop's delete
// and a claim's two writes come in, and the token says which registration that was, for a claim
// whose scope write comes after the delete (RecordClaimScopeWithin).
//
// It writes through rewriteScopeWithin: the record read at the bucket's leader, then the live
// entry read again at the session bucket's leader (Stopping.Stands), then the record written back
// by one compare-and-swap at the revision it was read at. A live entry that is no longer the
// revision the stop read - a newer registration, a claim's credential, or a newer registration
// that registered and stopped while this stop paused, leaving its own record - writes nothing and
// answers ErrStopRevisionMoved, which StopWithin reads again from the live entry: the copy never
// writes an older revision's scope over a newer registration's record. While that revision stands
// its scope is the session's, and is copied over whatever registration the record names: a
// registration whose own record write lost to a claim of the registration before it leaves a
// record naming that older one, and the stop must still end it. A record that moves between the
// read and the write makes the write lose, and the next attempt reads both again. A value that is
// no record of sessionID's registration (stopping.Record false), and a live entry whose credential
// nothing recorded (entryScope's unknown: an earlier build's entry naming no project), write
// nothing: the stop then deletes no credential the record lacks. A record already holding that
// scope and token is left as it is. The copy keeps the record's last_seen, which the touch after
// the delete moves (TouchWithin); the scope is stamped at that time, which the write stores. sent
// is the series the caller counts each bucket write of the copy on, as it is sent, nil for none.
func (s *KnownSessions) RecordStopScopeWithin(ctx context.Context, sessionID string, stopping Stopping, sent kvchunk.Sent) error {
	live := func(ctx context.Context) (SessionEntry, bool, error) {
		stands, err := stopping.Stands(ctx)
		switch {
		case err != nil:
			return SessionEntry{}, false, err
		case !stands:
			return SessionEntry{}, false, ErrStopRevisionMoved
		}
		return stopping.Entry, stopping.Record, nil
	}
	return s.rewriteScopeWithin(ctx, sessionID, "the stopping registration's scope", false, live, func(held KnownSession, entry SessionEntry, found bool) (*KnownScope, error) {
		if !found || (len(entry.Projects) == 0 && !entry.CredentialRecorded()) {
			return nil, nil
		}
		return &KnownScope{projects: slices.Clone(entry.Projects), principal: held.Principal, registration: entry.AdmissionToken}, nil
	}, sent)
}

// rewriteScopeWithin writes, as sessionID's known-session record's scope, what scope answers for
// the record and the live entry, or nothing where it answers nil; an error scope or live answers
// ends it with nothing written, as that error. Each attempt reads the record
// from the bucket's stream leader first, joined from the leader's chunks (kvchunk.Read) and never
// from this listener's copy, then asks live for the session's live entry as the session bucket's
// leader holds it, and only then writes, one compare-and-swap at the revision the record was read
// at. So a registration that lands while the write is made - its live entry, then its record - is
// seen either by the live read or by the compare-and-swap, which loses to its record, and the next
// attempt reads both again and judges afresh.
//
// The write changes the scope alone, and last_seen to now where moveSeen is set; every other field
// and every key this build does not name is written as the leader holds it. An attempt another write
// beat is made again, up to knownKeepAttempts times, and so is one whose write the bucket did not
// answer, which may have landed: the next attempt reads the record again and writes nothing over a
// record that holds the scope already; a write the bucket refused (bus.ErrRefused) is not made
// again. A key the leader holds no record of, a record
// whose scope is the one scope answers already, and a record this build cannot decode are left as
// they are: every reader reads an undecodable record as none, which holds the session as one whose
// scope nothing recorded, and a write over it would drop what it holds; the last is logged. A store
// whose bucket is not open writes nothing and answers nil, as RecordWithin does. A read of the record
// or of the live entry that did not answer, a record whose chunks no read can join, and a write every
// attempt of which lost are the error, naming what, the scope written. sent is the series each
// bucket write an attempt sends is counted on as it is sent, a beaten one's included (writeRecord),
// nil for none.
func (s *KnownSessions) rewriteScopeWithin(ctx context.Context, sessionID, what string, moveSeen bool, live func(context.Context) (SessionEntry, bool, error), scope func(record KnownSession, entry SessionEntry, found bool) (*KnownScope, error), sent kvchunk.Sent) error {
	if s == nil {
		return nil
	}
	watcher := s.watch()
	if watcher == nil {
		return nil
	}
	for attempt := 1; ; attempt++ {
		kv, epoch := watcher.Handle()
		stored, err := kv.ReadFromLeader(ctx, sessionID)
		if err != nil {
			if knownBucketGone(ctx, kv) {
				return nil
			}
			return fmt.Errorf("session: record %s on the known-session record of %s: %w", what, sessionID, err)
		}
		if stored.Kind != bus.LeaderPut {
			return nil
		}
		value, layout, revision, err := kvchunk.Read(ctx, kv, sessionID, stored.Value, stored.Revision)
		switch {
		case errors.Is(err, nats.ErrKeyNotFound):
			return nil
		case err != nil:
			return fmt.Errorf("session: record %s on the known-session record of %s: read it whole: %w", what, sessionID, err)
		}
		var record KnownSession
		unknown, err := store.DecodeKeeping(value, &record, knownSessionKeys)
		if err != nil {
			s.logger().Warn("the known-session store left a record it cannot decode as it was, and wrote no scope on it",
				slog.String("session_id", sessionID), slog.String("scope", what), slog.String("error", err.Error()))
			return nil
		}
		entry, found, err := live(ctx)
		if err != nil {
			return fmt.Errorf("session: record %s on the known-session record of %s: read the live entry: %w", what, sessionID, err)
		}
		next, err := scope(record, entry, found)
		if err != nil {
			return err
		}
		if next == nil {
			return nil
		}
		if record.Scope != nil && record.Scope.principal == next.principal && record.Scope.registration == next.registration && slices.Equal(record.Scope.projects, next.projects) {
			return nil
		}
		record.Scope = next
		if moveSeen {
			record.LastSeen = s.now().UnixMilli()
		}
		buf, err := store.EncodeKeeping(record, unknown)
		if err != nil {
			return err
		}
		written, err := s.writeRecord(ctx, watcher, kv, epoch, sessionID, record, buf, unknown, layout, func(ctx context.Context, kv bus.KeyValue, value []byte) (uint64, error) {
			return kv.UpdateWithin(ctx, sessionID, value, revision)
		}, sent)
		switch {
		case errors.Is(err, ErrKnownSessionsUnavailable):
			return nil
		case err != nil && attempt < knownKeepAttempts && ctx.Err() == nil && !errors.Is(err, bus.ErrRefused):
			// A write whose answer did not come may have landed: the next attempt reads the
			// record again, and one that holds this scope already writes nothing.
			continue
		case err != nil:
			return err
		case written.Stored:
			return nil
		case attempt == knownKeepAttempts:
			return fmt.Errorf("session: the known-session record of %s was written by another write before each of %d writes of %s", sessionID, knownKeepAttempts, what)
		}
	}
}

// writeRecord writes record, encoded as buf, under key through kv with head, the write of the
// record's head - a compare-and-swap, or a put (kvchunk.Write) - sent under the context and through
// the handle kvchunk.Write hands it, ctx and kv counting on sent, and replaced the layout of the
// record head replaces, and puts a record the bucket stored in the copy, with unknown, the keys of
// it this build does not name that buf carries (store.EncodeKeeping). A head the bucket refused as
// a compare-and-swap another write beat stores nothing, and is Written.Stored false with no error.
// sent counts each send of each bucket write the write sends (kvchunk.Sent): each caller passes its
// own caller's series, and the sweep's touch its Refreshes counter.
// key is separate from the record's SessionID so a touch keeps a copied record's stored fields.
func (s *KnownSessions) writeRecord(ctx context.Context, watcher *kvwatch.Watcher, kv bus.KeyValue, epoch uint64, key string, record KnownSession, buf []byte,
	unknown map[string]json.RawMessage, replaced kvchunk.Layout, head func(ctx context.Context, kv bus.KeyValue, value []byte) (uint64, error), sent kvchunk.Sent) (kvchunk.Written, error) {
	// A chunked record's manifest carries the record with the topics it can fit in place of its
	// full list (store.ChunkedRecordView), which a listener of an earlier build reads as this
	// session: such a listener does not join chunks, and would otherwise know nothing of a
	// session whose topics outgrew one message.
	view := func(room int) ([]byte, error) {
		return store.ChunkedRecordView(room, record.Topics, func(topics []string) ([]byte, error) {
			seen := record
			seen.Topics = topics
			return json.Marshal(seen)
		})
	}
	written, err := kvchunk.Write(ctx, kv, key, buf, view, s.ownLayout(key, replaced), head, s.now, s.logger(), knownRecord, sent)
	if err != nil && knownBucketGone(ctx, kv) {
		// A write the bucket's stream did not take is the bucket missing only when a read of that
		// stream says the server holds none: a bucket deleted under the store's watcher, over which
		// the store writes nothing and the listener serves on (ErrKnownSessionsUnavailable).
		// Any other failure is that failure, which the caller logs and answers over.
		return written, ErrKnownSessionsUnavailable
	}
	if err != nil || !written.Stored {
		return written, err
	}
	// Write through, as the session registry's Put does: the next heartbeat then finds this
	// record whether or not the watcher has delivered it back yet, so the throttle holds from the
	// first write rather than from the first watch event. The copy takes it behind its revision
	// fence (kvwatch.Copy.Put): while this write was in flight the watcher can have applied a
	// newer revision another listener wrote - a re-registration of the same session through that
	// listener - and putting this record back over it would answer the older one until the next
	// write of the key. A write through a handle on a bucket since recreated is dropped there too.
	// A record the copy takes holds the keys this write carried.
	s.mu.Lock()
	if s.records.Put(watcher, epoch, key, newKnownRow(record, written.Layout), written.Revision) == kvwatch.Applied {
		s.keepUnknown(key, unknown)
	}
	s.mu.Unlock()
	return written, nil
}

// knownKeepAttempts bounds the writes over the revision the bucket's leader held that a write which
// keeps the stored principal makes (writeWithin) when another write of the record lands between
// each one's read of the leader and its own write.
const knownKeepAttempts = 3

// knownBucketGone reports whether a read of kv's stream says the server holds none, which is how a
// failed read or write of the bucket tells a bucket deleted under the store's watcher from any
// other failure.
func knownBucketGone(ctx context.Context, kv bus.KeyValue) bool {
	_, err := kv.ReadStreamState(ctx)
	return errors.Is(err, nats.ErrStreamNotFound)
}

// TouchWithin moves sessionID's record to now, keeping its content, which is what a clean stop
// writes: the session stopped, and a publish must still count it as a recipient of the topics it
// followed. Its principal and scope are the ones the bucket holds, as RecordWithin keeps them: the
// stop recorded the stopping registration's scope before it deleted the live entry
// (RecordStopScopeWithin). A session this listener's copy holds no record of writes nothing, since
// a stop carries no topics of its own to record, and so does one whose record the bucket's leader
// no longer holds, whatever the copy holds: as RecordWithin, a clean stop creates no record, which
// is a registration's alone to create.
//
// The write is made whatever the refresh-age throttle would say: a record a full registration
// wrote less than KnownSessionRefreshAge before the stop would be skipped as unchanged, leaving
// last_seen before the stop - which a send to the stopped session answers and both tools print. A
// stop is one write per session lifetime, so the throttle buys nothing here. sent is the series
// the caller counts this call's bucket writes on, nil for none (writeWithin).
func (s *KnownSessions) TouchWithin(ctx context.Context, sessionID string, sent kvchunk.Sent) error {
	if s == nil {
		return nil
	}
	held, ok := s.cached(sessionID)
	if !ok {
		return nil
	}
	return s.writeWithin(ctx, held.session(), false, nil, sent)
}

// Rewatch moves the cache's watcher and the handle the store writes through to conn
// (kvwatch.Watcher.Rewatch), after a connection event; the listener calls it from a reconnect
// hook of its own. If the bucket is not open, Rewatch keeps conn for the next attempt. It
// wakes the retry immediately unless a refused request is still in grant backoff.
//
// A move that failed is retried in the background, on the store's own backoff
// (repairUntilStopped): the store repairs a failed move itself, and the error is returned for the
// caller's WARN. Until a move succeeds the watcher is on a connection the listener has left: the
// copy answers for the watcher's stale bound and then Opened answers false over it, so a
// publish's recipient count is left out. The move that succeeds, this caller's or the retry's,
// logs the store back (attemptRepair).
//
// The move is made under the lock the retry's attempts take, so the hook's move and the retry's
// never run at once, and each reads the connection the store holds at the moment it runs, so
// neither can put the watcher back onto a connection the store has already left. A move that
// succeeds is what ends the retry: its next attempt finds every move the listener asked for made
// (covered, asked) and retires. The hook's move waits on nothing past ctx, the hook's run: not on
// its requests (kvwatch.Watcher.Rewatch), nor on repairMu, which the retry holds through an
// attempt of its own (repairMu's LockContext), so a move on a connection that drops ends at the
// drop; the retry's attempts are its own.
func (s *KnownSessions) Rewatch(ctx context.Context, conn *nats.Conn) error {
	if s == nil {
		return nil
	}
	s.openMu.Lock()
	s.conn = conn
	s.asked++
	watcher := s.watcher
	s.openMu.Unlock()
	if watcher == nil {
		// The bucket never opened, so the retry that is already attempting it covers this move
		// too: it opens on the connection just stored (attemptRepair).
		if wait := bus.CopiedBucketGrantWait(conn, bus.KnownSessionBucket); wait > 0 {
			s.armRepairWithin(ctx, wait)
			return nil
		}
		select {
		case s.wake <- struct{}{}:
		default:
		}
		s.armRepairWithin(ctx, s.retryFirst)
		return nil
	}
	if _, err := s.repairOnce(ctx); err != nil {
		// A move whose run is over (bus.RunEnded: its context ended, or conn left CONNECTED) is no
		// failure to repair in the background: the run is superseded, and the run the next
		// connection event brings moves the store again.
		if !bus.RunEnded(ctx, conn) {
			wait := s.retryFirst
			if errors.Is(err, nats.ErrPermissionViolation) {
				wait = knownGrantWait(conn, err)
			}
			s.armRepairWithin(ctx, wait)
		}
		return err
	}
	return nil
}

// Disconnected says the connection the cache's watcher reads through was lost
// (kvwatch.Watcher.Disconnected): the copy stops following its bucket and its stale episode
// begins, so the store answers for the stale bound and no longer unless a move reads the bucket
// again. The listener calls it from the bus's disconnect hook (bus.Client.AddDisconnectHook). A
// store whose bucket is not open has nothing to say it to.
func (s *KnownSessions) Disconnected() {
	if watcher := s.watch(); watcher != nil {
		watcher.Disconnected()
	}
}

// WaitForCacheReady blocks until the store answers (Opened), its watcher's first read having
// delivered every record (kvwatch.Watcher.WaitComplete), or until ctx is done. It waits for that
// state rather than for readiness, which a read whose scan timed out releases too: a caller
// released on such a scan would serve over a cache holding part of the bucket, which is the state
// this gate exists to keep away (store.Registry.WaitForCacheReady waits on the role claim view the
// same way, for the same reason). A watcher that ends on its own, and a stop, end it at once with
// their own error rather than at ctx.
//
// Callers bound ctx and proceed on error: the store answers nothing until Opened says the view is
// whole. A store whose bucket is not open waits for nothing and answers nil: it has no cache to
// fill, and the listener's start must not spend its caller's budget on a bucket it may not open.
func (s *KnownSessions) WaitForCacheReady(ctx context.Context) error {
	watcher := s.watch()
	if watcher == nil {
		return nil
	}
	return watcher.WaitComplete(ctx)
}

// StopWatch retires the cache's watcher and the sweep for a shutdown, and stops the background
// repair (repairUntilStopped).
func (s *KnownSessions) StopWatch() {
	if s == nil {
		return
	}
	s.stopSweep()
	if watcher := s.watch(); watcher != nil {
		watcher.Stop()
	}
}

// EndWatch ends the cache's watcher and the sweep at shutdown, within ctx, while the connection
// still carries requests (kvwatch.Watcher.End), and stops the background repair
// (repairUntilStopped). The listener adds it as a drain hook.
func (s *KnownSessions) EndWatch(ctx context.Context) {
	if s == nil {
		return
	}
	s.stopSweep()
	if watcher := s.watch(); watcher != nil {
		watcher.End(ctx)
	}
}

// stopSweep ends the sweep goroutine and the background repair, and keeps a bucket that opens
// after it from installing a watcher (startWatch).
func (s *KnownSessions) stopSweep() {
	s.stopOnce.Do(func() { close(s.stopped) })
}

// cutoff is the earliest last_seen a record may carry and still answer: anything older has aged
// out of KnownSessionRetention.
func (s *KnownSessions) cutoff() int64 {
	return s.now().Add(-KnownSessionRetention).UnixMilli()
}

// sweepUntilStopped runs the store's periodic passes until the store is stopped. The sweep's pass
// (pass) runs once after the start, when the store's first read of its bucket and the session
// copy's (KnownSessionTouches.Ready) have each completed (awaitStart), and every hour. Every
// kvchunk.MarkerGrace: the purge of the chunk markers past that grace (purgeChunkMarkers), so the
// bucket holds a chunk key's marker for at most two of those periods rather than for its 30-day
// MaxAge. Each tick arms its successor once its pass finishes. The start pass arms nothing and
// waits on a goroutine of its own, so a bucket that never opens, or a session copy whose first read
// never completes, holds back no hourly pass and no marker pass; that goroutine ends with this one.
// Each bucket call, and each wait of the start, waits no longer than the store's stop. A pass that
// failed is logged, and the next pass tries again.
func (s *KnownSessions) sweepUntilStopped() {
	clk := cmp.Or[envoyclock.Clock](s.clock, envoyclock.Real())
	ticker := envoyclock.NewTicker(clk, knownSessionSweepInterval, false)
	defer ticker.Stop()
	markerTicker := envoyclock.NewTicker(clk, kvchunk.MarkerGrace, false)
	defer markerTicker.Stop()
	ctx, cancel := s.untilStopped()
	defer cancel()
	started := make(chan struct{})
	go s.awaitStart(ctx, started)
	for {
		select {
		case <-s.stopped:
			return
		case <-started:
			// The start pass runs once: a nil channel is never ready again.
			started = nil
			s.pass(ctx)
		case <-ticker.C():
			ticker.Took()
			s.pass(ctx)
			ticker.Next()
		case <-markerTicker.C():
			markerTicker.Took()
			_, _ = s.purgeChunkMarkers(ctx)
			markerTicker.Next()
		}
	}
}

// awaitStart closes start once the store's first read of its bucket has completed, whenever the
// bucket opens, and the session copy's first read has too (KnownSessionTouches.Ready), for the
// sweep's start pass. The store's read is the one that first reached its end (firstRead), and the
// wait goes on until the copy can be served (kvwatch.Watcher.WaitComplete), so the start pass's
// collection judges a copy that follows its bucket. WaitForCacheReady is not that wait: it
// answers nil at once while the bucket is not open, and the start pass would judge an empty copy.
// Every wait ends with ctx, the sweep's own; a wait that fails short of it - a watcher that ended
// or stopped, Ready's own error - leaves the touches to the hourly passes, and closes nothing.
func (s *KnownSessions) awaitStart(ctx context.Context, start chan<- struct{}) {
	select {
	case <-s.firstRead:
	case <-ctx.Done():
		return
	}
	if s.watch().WaitComplete(ctx) != nil {
		return
	}
	if ready := s.touches.Ready; ready != nil && ready(ctx) != nil {
		return
	}
	close(start)
}

// pass is one pass of the sweep: the drop of the records that aged out (sweep), then the touches of
// the records of this machine's sessions that are due (touchDue), then the collection of the chunks
// no record names (collectChunks). A pass whose ctx ended, the store's stop, ends where it is.
func (s *KnownSessions) pass(ctx context.Context) {
	s.sweep()
	s.touchDue(ctx)
	if ctx.Err() != nil {
		return
	}
	if collected, err := s.collectChunks(ctx); err != nil {
		s.logger().Warn("the known-session store could not collect the chunks no record names",
			slog.Int("chunks_collected", collected), slog.String("error", err.Error()))
	}
}

// sweep drops every record that has aged out of KnownSessionRetention, giving back the strings and
// topic lists it held, the keys of it this build does not name, and the index nodes its topics
// alone kept, and every census row as old. The bucket's TTL removes such a record or row with no
// record of the removal a watcher delivers, so nothing else would ever drop it. The copy keeps the
// key's revision in its fence (kvwatch.Copy.Remove) until a completed read finds the bucket no
// longer holds the key. It writes nothing to the bucket: the touches that follow it in the pass are
// the sweep's only record writes (touchDue).
func (s *KnownSessions) sweep() {
	cutoff := s.cutoff()
	s.mu.Lock()
	defer s.mu.Unlock()
	for key, record := range s.records.All() {
		if record.LastSeen < cutoff {
			s.records.Remove(key)
			s.topics.Remove(key)
			delete(s.unknown, key)
		}
	}
	for key, row := range s.census.All() {
		if row.Written.UnixMilli() < cutoff {
			s.census.Remove(key)
		}
	}
}

// touchDue touches, one after another, the record of each session KnownSessionTouches.Sessions
// answers whose record this listener's copy holds with a last_seen knownSessionTouchAge old or
// older (touch), so a session that is not gone stays known however long its registration writes
// nothing. Each touch carries the heartbeat the listing gave its session, so one whose entry left
// after the listing is still touched with its own last heartbeat. The copy only picks the records
// to read: what each touch writes is read from the bucket's stream leader. A touch that failed is
// counted, and the pass logs the count in one WARN line, not a line for each session, while the
// store is running; the next pass tries each again. A touch that failed on ctx's end, the store's
// stop, ends the touches without logging a retry. A store opened without touches, and one whose
// bucket is not open, touches nothing.
func (s *KnownSessions) touchDue(ctx context.Context) {
	watcher := s.watch()
	if watcher == nil || s.touches.Sessions == nil {
		return
	}
	failed := 0
	var last error
	for _, listed := range s.touches.Sessions() {
		now := s.now()
		if held, ok := s.cached(listed.SessionID); !ok || now.UnixMilli()-held.LastSeen < knownSessionTouchAge.Milliseconds() {
			continue
		}
		if err := s.touch(ctx, watcher, listed, now); err != nil {
			failed++
			last = err
			if ctx.Err() != nil {
				break
			}
		}
	}
	if failed > 0 && ctx.Err() == nil {
		s.logger().Warn("the known-session store could not touch the records of some of this machine's sessions; the next pass tries them again",
			slog.Int("touches_failed", failed), slog.String("error", last.Error()))
	}
}

// touch writes listed's record again as the bucket's stream leader holds it (rewriteLastSeen),
// with last_seen the later of the record's own and listed's heartbeat (ListedSession.UpdatedAt),
// never the store's own time: a record's last_seen then never runs ahead of the session's last
// heartbeat, and a session listed with no heartbeat keeps the last_seen its record holds. The
// write is made even where that leaves last_seen as it was, since what the touch is for is the
// write itself, which restarts the bucket's age (KnownSessionRetention). A record the leader holds
// younger than knownSessionTouchAge is left as it is. A write another one beat is the other write's
// record, kept as it landed with no retry and no error. Each bucket write the touch sends, a beaten
// one's included, moves the store's Refreshes counter (WithKnownSessionCounters) as it is sent.
func (s *KnownSessions) touch(ctx context.Context, watcher *kvwatch.Watcher, listed ListedSession, now time.Time) error {
	_, _, err := s.rewriteLastSeen(ctx, watcher, listed.SessionID, func(stored int64) (int64, bool) {
		return max(stored, listed.UpdatedAt), now.UnixMilli()-stored >= knownSessionTouchAge.Milliseconds()
	}, s.counters.Refreshes)
	if err != nil {
		return fmt.Errorf("session: touch the known-session record of %s: %w", listed.SessionID, err)
	}
	return nil
}

// recordLastHeartbeat writes heartbeat, the UpdatedAt of sessionID's entry that the session
// reaper judged gone and is about to delete (SessionRegistry.ReapSessions), as the last_seen of the
// session's known-session record, where the record stands and holds an older one: a send to the
// session and its stopped answer read the record once the entry is gone, and with no registration
// rewriting the record of a session whose heartbeats changed nothing, its last_seen can be older
// than the session's last heartbeat. The record is written as the bucket's stream leader holds it,
// last_seen alone moved (rewriteLastSeen), by one compare-and-swap at the revision read; a record
// whose last_seen is the heartbeat or later, and a key the leader holds no record of, are sent
// nothing. Each bucket write it sends - each chunk, the head and each delete of a replaced chunk -
// is counted on sent as it is sent, whether or not its answer comes.
//
// A write that did not land - a write another one beat, a read or a write that failed or did not
// answer - is the error, and the reaper keeps the entry for its next pass, which reads the record
// again. A nil store, and one whose bucket is not open, hold no record to write, as their reads
// answer none, and answer nil, so the reaper is not held back by a bucket this listener may not
// open.
func (s *KnownSessions) recordLastHeartbeat(ctx context.Context, sessionID string, heartbeat int64, sent kvchunk.Sent) error {
	watcher := s.watch()
	if watcher == nil {
		return nil
	}
	written, attempted, err := s.rewriteLastSeen(ctx, watcher, sessionID, func(stored int64) (int64, bool) {
		return heartbeat, stored < heartbeat
	}, sent)
	switch {
	case err != nil:
		return fmt.Errorf("session: write the last heartbeat %d of %s to its known-session record: %w", heartbeat, sessionID, err)
	case attempted && !written.Stored:
		return fmt.Errorf("session: write the last heartbeat %d of %s to its known-session record: another write of the record landed since its read", heartbeat, sessionID)
	}
	return nil
}

// rewriteLastSeen writes sessionID's record again with last_seen set as next answers for the
// last_seen it holds, as the bucket's stream leader holds it rather than as this listener's copy
// does: a copy behind another listener's write would put an older record back, its principal with
// it. The record is read from the leader (bus.KeyValue.ReadFromLeader) and, stored in chunks,
// joined from the leader's chunks (kvchunk.Read), so every topic, the principal and whether a
// registration recorded it, and every key this build does not name (store.DecodeKeeping) are
// written as the leader holds them. A key the leader holds no record of - no message, a marker, a
// put the server wrote, or a manifest whose head moved since the read - and a record next leaves
// alone (write false) are left as they are, and nothing is sent. The write is one compare-and-swap
// at the revision read, through writeRecord with the layout read as the one it replaces, each
// bucket write of it counted on sent as it is sent (kvchunk.Write). attempted reports a write
// sent, and written what it stored: Stored false beside attempted is a write another one beat,
// which stored nothing. A leader read that did not answer, and a record no reader can join
// (kvchunk.ErrDamaged) or decode, are the error.
func (s *KnownSessions) rewriteLastSeen(ctx context.Context, watcher *kvwatch.Watcher, sessionID string, next func(stored int64) (lastSeen int64, write bool), sent kvchunk.Sent) (written kvchunk.Written, attempted bool, err error) {
	kv, epoch := watcher.Handle()
	stored, err := kv.ReadFromLeader(ctx, sessionID)
	if err != nil {
		return kvchunk.Written{}, false, err
	}
	if stored.Kind != bus.LeaderPut {
		return kvchunk.Written{}, false, nil
	}
	value, layout, revision, err := kvchunk.Read(ctx, kv, sessionID, stored.Value, stored.Revision)
	switch {
	case errors.Is(err, nats.ErrKeyNotFound):
		return kvchunk.Written{}, false, nil
	case err != nil:
		return kvchunk.Written{}, false, fmt.Errorf("read it whole: %w", err)
	}
	var record KnownSession
	unknown, err := store.DecodeKeeping(value, &record, knownSessionKeys)
	if err != nil {
		return kvchunk.Written{}, false, fmt.Errorf("decode it: %w", err)
	}
	lastSeen, write := next(record.LastSeen)
	if !write {
		return kvchunk.Written{}, false, nil
	}
	record.LastSeen = lastSeen
	buf, err := store.EncodeKeeping(record, unknown)
	if err != nil {
		return kvchunk.Written{}, false, err
	}
	written, err = s.writeRecord(ctx, watcher, kv, epoch, sessionID, record, buf, unknown, layout, func(ctx context.Context, kv bus.KeyValue, value []byte) (uint64, error) {
		return kv.UpdateWithin(ctx, sessionID, value, revision)
	}, sent)
	return written, true, err
}
