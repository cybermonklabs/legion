package session

import (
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

	envoyclock "github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/eventline"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/ctxlock"
	"github.com/sjawhar/envoy/internal/kvchunk"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/store"
)

const KnownSessionRetention = bus.KnownSessionBucketMaxAge

const KnownSessionRefreshAge = 10 * time.Minute

const knownSessionSweepInterval = time.Hour

const knownSessionTouchAge = 24 * time.Hour

const knownBucketOpenWait = 2 * time.Second

const knownBucketServeWait = 10 * time.Second

const (
	knownBucketRetryFirst = time.Second
	knownBucketRetryMax   = 5 * time.Minute
)

const repairAttemptTimeout = 30 * time.Second

type KnownSession struct {
	SessionID    string   `json:"session_id"`
	Title        string   `json:"title"`
	Capabilities []string `json:"capabilities"`
	Topics       []string `json:"topics"`
	LastSeen     int64    `json:"last_seen"`
	Principal    string   `json:"principal,omitempty"`
	// PrincipalRecorded says Principal is a registration's, none included: every registration of
	// this build sets it, and every other write keeps it with the principal. A listener of an
	// earlier build reads a record with both fields unknown and writes one without them, so a
	// record such a listener rewrote reads as one whose principal nobody knows - not as one that
	// names none - until the session's next registration through this build, and the handover
	// gate refuses it.
	PrincipalRecorded      bool                     `json:"principal_recorded,omitempty"`
	Scope                  *KnownScope              `json:"scope,omitempty"`
	KeyThumbprint          string                   `json:"key_thumbprint,omitempty"`
	KeyPrincipal           string                   `json:"key_principal,omitempty"`
	KeyPrincipalThumbprint string                   `json:"key_principal_thumbprint,omitempty"`
	ProofHash              string                   `json:"proof_hash,omitempty"`
	PendingMove            *pendingRegistrationMove `json:"pending_registration_move,omitempty"`
	Expiry                 *KnownExpiry             `json:"expiry,omitempty"`
	Returned               *KnownReturn             `json:"returned,omitempty"`
}

type KnownScope struct {
	projects     []string
	refused      []string
	principal    string
	registration string
	credential   scopeCredential
}

type scopeCredential struct{ recorded, brokerToken bool }

func (c scopeCredential) mayBe(brokerToken bool) bool {
	return !c.recorded || c.brokerToken == brokerToken
}

func NewKnownScope(principal string, projects TokenProjects) *KnownScope {
	return &KnownScope{projects: slices.Clone(projects.Named), refused: slices.Clone(projects.Refused), principal: principal}
}

// WithCredential records on the scope whether its projects come from a broker token, and answers
// the scope. A record that an earlier build wrote says nothing of it.
func (s *KnownScope) WithCredential(brokerToken bool) *KnownScope {
	s.credential = scopeCredential{recorded: true, brokerToken: brokerToken}
	return s
}

func (s *KnownScope) Projects() []string { return slices.Clone(s.projects) }

func (s *KnownScope) tokenProjects() TokenProjects {
	return TokenProjects{Named: s.projects, Refused: s.refused}
}

func (s *KnownScope) Principal() string { return s.principal }

func (s *KnownScope) Registration() string { return s.registration }

type knownScopeWire struct {
	Projects     []string `json:"projects"`
	Refused      []string `json:"refused_projects,omitempty"`
	Principal    string   `json:"principal"`
	Registration string   `json:"registration,omitempty"`
	BrokerToken  *bool    `json:"broker_token,omitempty"`
	RecordedAt   int64    `json:"recorded_at"`
}

type knownSessionFields KnownSession

func (k KnownSession) MarshalJSON() ([]byte, error) {
	wire := struct {
		knownSessionFields
		Scope *knownScopeWire `json:"scope,omitempty"`
	}{knownSessionFields: knownSessionFields(k)}
	if k.Scope != nil {
		wire.Scope = &knownScopeWire{Projects: k.Scope.projects, Refused: k.Scope.refused, Principal: k.Scope.principal, Registration: k.Scope.registration, RecordedAt: k.LastSeen}
		if k.Scope.credential.recorded {
			wire.Scope.BrokerToken = &k.Scope.credential.brokerToken
		}
	}
	return json.Marshal(wire)
}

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
		k.Scope = &KnownScope{projects: wire.Scope.Projects, refused: wire.Scope.Refused, principal: wire.Scope.Principal, registration: wire.Scope.Registration}
		if wire.Scope.BrokerToken != nil {
			k.Scope.WithCredential(*wire.Scope.BrokerToken)
		}
	}
	return nil
}

func (k KnownSession) ScopeRecorded() bool {
	return k.Scope != nil && k.PrincipalRecorded && k.Scope.principal == k.Principal
}

// ScopeCredential answers whether the scope's projects come from a broker token, and whether the
// record says so.
func (k KnownSession) ScopeCredential() (brokerToken, recorded bool) {
	if k.Scope == nil {
		return false, false
	}
	return k.Scope.credential.brokerToken, k.Scope.credential.recorded
}

// ScopeHolds answers whether the record's scope holds a registration's: a recorded scope of the same
// named and refused projects, a credential the registration's may be (a record an earlier build wrote
// says nothing of it), and the same key thumbprint.
func (k KnownSession) ScopeHolds(projects TokenProjects, brokerToken bool, keyThumbprint string) bool {
	return k.ScopeRecorded() && k.tokenProjects().Same(projects) && k.Scope.credential.mayBe(brokerToken) && k.KeyThumbprint == keyThumbprint
}

func (k KnownSession) ScopeProjects() []string {
	return slices.Clone(k.tokenProjects().Named)
}

// ScopeRefusedProjects answers those of ScopeProjects that Dispatch had refused the session's
// person when the scope was recorded.
func (k KnownSession) ScopeRefusedProjects() []string {
	return slices.Clone(k.tokenProjects().Refused)
}

func (k KnownSession) tokenProjects() TokenProjects {
	if k.Scope == nil {
		return TokenProjects{}
	}
	return k.Scope.tokenProjects()
}

func (k KnownSession) covers(registration SessionEntry) bool {
	switch {
	case !k.ScopeRecorded():
		return true
	case !registration.ScopeRecorded():
		return false
	case len(registration.Projects) == 0:
		return true
	}
	return len(k.Scope.projects) > 0 && !slices.ContainsFunc(k.Scope.projects, func(project string) bool { return !slices.Contains(registration.Projects, project) })
}

var knownSessionKeys = store.JSONKeys(reflect.TypeFor[KnownSession]())

type KnownSessionsOption func(*knownSessionsOpts)

type knownSessionsOpts struct {
	replicas   int
	log        *slog.Logger
	now        func() time.Time
	clock      envoyclock.Clock
	retryFirst time.Duration
	retryMax   time.Duration
	openWait   time.Duration
	serveWait  time.Duration
	watch      []kvwatch.Option
	touches    KnownSessionTouches
	counters   KnownSessionCounters
	bucketWrap bus.KeyValueWrap
	liveWindow time.Duration
	knownHooks
}

func WithKnownSessionReplicas(n int) KnownSessionsOption {
	return func(o *knownSessionsOpts) { o.replicas = n }
}

func WithKnownSessionLogger(log *slog.Logger) KnownSessionsOption {
	return func(o *knownSessionsOpts) { o.log = log }
}

func WithKnownSessionClock(now func() time.Time) KnownSessionsOption {
	return func(o *knownSessionsOpts) { o.now = now }
}

func WithKnownSessionTimers(c envoyclock.Clock) KnownSessionsOption {
	return func(o *knownSessionsOpts) { o.clock = c }
}

type KnownSessionTouches struct {
	Sessions func() []ListEntry
	Ready    func(context.Context) error
}

func WithKnownSessionTouches(touches KnownSessionTouches) KnownSessionsOption {
	return func(o *knownSessionsOpts) { o.touches = touches }
}

type KnownSessionCounters struct {
	Refreshes, ChunksCollected kvchunk.Sent
}

func WithKnownSessionCounters(counters KnownSessionCounters) KnownSessionsOption {
	return func(o *knownSessionsOpts) { o.counters = counters }
}

func WithKnownSessionOpenWait(d time.Duration) KnownSessionsOption {
	return func(o *knownSessionsOpts) {
		if d > 0 {
			o.openWait = d
		}
	}
}

func WithKnownSessionServeWait(d time.Duration) KnownSessionsOption {
	return func(o *knownSessionsOpts) {
		if d > 0 {
			o.serveWait = d
		}
	}
}

// WithKnownSessionLiveWindow is the session registry's live window (WithSessionLiveWindow),
// LiveWindow by default. A topic change moves a record's last_seen to now only for a registration
// written within it: only a session that runs is seen now (knownWrite.reconciled).
func WithKnownSessionLiveWindow(d time.Duration) KnownSessionsOption {
	return func(o *knownSessionsOpts) { o.liveWindow = d }
}

type KnownSessions struct {
	now              func() time.Time
	clock            envoyclock.Clock
	log              *slog.Logger
	replicas         int
	openWait         time.Duration
	serveWait        time.Duration
	retryFirst       time.Duration
	retryMax         time.Duration
	watchOptions     []kvwatch.Option
	chunkBarrierWait time.Duration
	bucketMissing    atomic.Bool
	touches          KnownSessionTouches
	counters         KnownSessionCounters
	bucketWrap       bus.KeyValueWrap
	hooks            knownHooks
	writeFault       registrationWriteFault
	liveWindow       time.Duration

	mu                sync.RWMutex
	records           kvwatch.Copy[knownRow]
	chunks            *kvchunk.Chunks
	markers           *kvchunk.Markers
	topics            *store.TopicMatcher
	unknown           map[string]map[string]json.RawMessage
	expiryWalk        kvwatch.Copy[ExpiryWalk]
	markerPurgeFailed atomic.Bool

	openMu  sync.RWMutex
	conn    *nats.Conn
	watcher *kvwatch.Watcher
	asked   uint64
	covered uint64

	repairMu   ctxlock.Mutex
	repairing  bool
	moveFailed bool

	wake      chan struct{}
	firstRead chan struct{}
	stopped   chan struct{}
	stopOnce  sync.Once
}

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
		liveWindow:   cmp.Or(opts.liveWindow, LiveWindow),
		hooks:        opts.knownHooks,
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
		Stored: func(key string, row, _ knownRow, _ bool) { s.topics.Set(key, row.Topics) },
		Removed: func(key string, _ knownRow) {
			s.topics.Remove(key)
			delete(s.unknown, key)
		},
	})
	s.expiryWalk = kvwatch.NewCopy(kvwatch.Rows[ExpiryWalk]{Decode: decodeExpiryWalk})
	return s
}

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

func (s *KnownSessions) startWatch(kv bus.KeyValue) {
	s.openMu.Lock()
	defer s.openMu.Unlock()
	select {
	case <-s.stopped:
		return
	default:
	}
	options := append([]kvwatch.Option{kvwatch.WithLogger(s.log), kvwatch.WithRequestWait(s.serveWait)}, s.watchOptions...)
	s.watcher = kvwatch.New("known session store", kv, knownCache{s}, options...)
	s.watcher.Start()
}

type repairResult int

const (
	repairNothing repairResult = iota
	repairOpened
	repairMoved
)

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
		s.hooks.repairEnded(err)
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

func (s *KnownSessions) repairOnce(ctx context.Context) (repairResult, error) {
	if err := s.repairMu.LockContext(ctx); err != nil {
		return repairNothing, err
	}
	defer s.repairMu.Unlock()
	return s.attemptRepair(ctx)
}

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

func (s *KnownSessions) cover(asked uint64) {
	s.openMu.Lock()
	if asked > s.covered {
		s.covered = asked
	}
	s.openMu.Unlock()
}

func (s *KnownSessions) armRepair(wait time.Duration) {
	s.repairMu.Lock()
	defer s.repairMu.Unlock()
	s.armRepairLocked(wait)
}

func (s *KnownSessions) armRepairWithin(ctx context.Context, wait time.Duration) {
	if s.repairMu.LockContext(ctx) != nil {
		return
	}
	defer s.repairMu.Unlock()
	s.armRepairLocked(wait)
}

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

func (s *KnownSessions) retireRepair() {
	s.repairMu.Lock()
	s.repairing = false
	s.repairMu.Unlock()
}

func (s *KnownSessions) awaitOpened() {
	if s.awaitFirstRead() {
		s.logger().Info("the known-session bucket is open; this listener writes and reads the 30-day records from now on",
			slog.String("bucket", bus.KnownSessionBucket))
	}
}

func (s *KnownSessions) awaitFirstRead() bool {
	watcher := s.watch()
	if watcher == nil {
		return false
	}
	ctx, cancel := s.untilStopped()
	defer cancel()
	if err := watcher.WaitComplete(ctx); err != nil {
		s.armRepair(s.retryFirst)
		return false
	}
	return true
}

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

func (s *KnownSessions) watch() *kvwatch.Watcher {
	if s == nil {
		return nil
	}
	s.openMu.RLock()
	defer s.openMu.RUnlock()
	return s.watcher
}

func (s *KnownSessions) Opened() bool {
	watcher := s.watch()
	return watcher != nil && watcher.Servable() == nil
}

// ReadErr is the store's watcher's report of its reads that have not completed, as
// kvwatch.Watcher.ReadErr counts them, or nil before the store opens its bucket.
func (s *KnownSessions) ReadErr() error {
	if watcher := s.watch(); watcher != nil {
		return watcher.ReadErr()
	}
	return nil
}

func (s *KnownSessions) Unreadable() bool {
	return s != nil && s.watch() == nil && !s.bucketMissing.Load()
}

func (s *KnownSessions) BucketMissing() bool {
	return s != nil && s.watch() == nil && s.bucketMissing.Load()
}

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

func (s *KnownSessions) logger() *slog.Logger {
	if s.log == nil {
		return slog.Default()
	}
	return s.log
}

func (s *KnownSessions) Get(sessionID string) (KnownSession, bool) {
	record, held, _ := s.Lookup(sessionID)
	return record, held
}

// Lookup answers a session's record, or that the store holds none, from a copy that could be served, and
// the error of Look where it could not.
func (s *KnownSessions) Lookup(sessionID string) (KnownSession, bool, error) {
	return s.Look().Lookup(sessionID)
}

// KnownLook is one look at whether the store's copy can be served. A request that reads several sessions
// takes one and judges each of them by that state, also where the copy turns under the request.
type KnownLook struct {
	store   *KnownSessions
	err     error
	missing bool
	unread  []string
}

// Look looks at the copy. A missing bucket holds no record, which can be served.
func (s *KnownSessions) Look() KnownLook {
	look := KnownLook{store: s}
	if watcher := s.watch(); watcher == nil {
		if look.missing = s.BucketMissing(); !look.missing {
			look.err = ErrKnownSessionsUnavailable
		}
	} else if err := watcher.Servable(); err != nil {
		look.err = fmt.Errorf("%w: %w", ErrKnownSessionsUnavailable, err)
	} else {
		look.unread = watcher.Unread()
	}
	return look
}

// Err is ErrKnownSessionsUnavailable where the copy could not be served, and kvwatch.ErrRefilling too
// where the copy of an opened bucket fills again.
func (l KnownLook) Err() error { return l.err }

// BucketMissing says that the store had found no bucket.
func (l KnownLook) BucketMissing() bool { return l.missing }

// Lookup answers a session's record, or that the store holds none, and Err where the copy could not be
// served. A copy that fills again keeps its records until the new read has completed. A look at a missing
// bucket finds no record, also once the bucket has opened, since that copy can be half filled.
func (l KnownLook) Lookup(sessionID string) (KnownSession, bool, error) {
	if l.err != nil || l.missing {
		return KnownSession{}, false, l.err
	}
	row, held := l.store.cached(sessionID)
	return row.session(), held, nil
}

// Unread says that the stream's leader lists the session's record and cannot read it, so a row that the copy
// holds for the session may be older than that record.
func (l KnownLook) Unread(sessionID string) bool { return slices.Contains(l.unread, sessionID) }

func (s *KnownSessions) cached(sessionID string) (knownRow, bool) {
	row, _, _, ok := s.cachedAt(sessionID, 0)
	return row, ok
}

func (s *KnownSessions) cachedAt(sessionID string, epoch uint64) (knownRow, map[string]json.RawMessage, uint64, bool) {
	cutoff := s.cutoff()
	s.mu.RLock()
	defer s.mu.RUnlock()
	row, ok := s.rowSinceLocked(sessionID, cutoff)
	if !ok {
		return knownRow{}, nil, 0, false
	}
	return row, s.unknown[sessionID], s.records.FenceFor(epoch, sessionID), true
}

func (s *KnownSessions) rowSinceLocked(sessionID string, cutoff int64) (knownRow, bool) {
	row, ok := s.records.Get(sessionID)
	if !ok || row.LastSeen < cutoff {
		return knownRow{}, false
	}
	return row, true
}

func (s *KnownSessions) MatchEach(topic string, visit func(KnownSession)) {
	if !s.Opened() {
		return
	}
	s.eachMatch(topic, visit)
}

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

// RestoredTopics is the topics that a caller took out of a session's interest row and stored there
// again. Allowed answers which of them a record may name. Before is the record that named them before
// they were taken out: a topic that comes back keeps the start that it had there, unless the session
// has come back from the native path since, which begins the account of its topics anew.
type RestoredTopics struct {
	Allowed func(record KnownSession) []string
	Before  KnownSession
}

// ReconcileTopicsWithin intersects a known record's full topic evidence with row's leader topics,
// reading the record first and both again after a conditional-write conflict.
// rowChanged forces a record write even when the intersection is unchanged, including a named
// removal whose topic is already absent. A false judgment means the session is gone; an
// unjudgeable row must return an error. No absent or undecodable record is created or replaced.
//
// restored is nil where the caller stored no topic again. Another write of the record can have left
// those topics out in between, so a full record takes back those that Allowed answers and the row holds.
// Allowed is called for each record that is read, again after a conflict, and never for a damaged one.
func (s *KnownSessions) ReconcileTopicsWithin(ctx context.Context, sessionID string, registration SessionEntry, rowChanged bool, row func(context.Context) ([]string, bool, error), sent kvchunk.Sent, restored *RestoredTopics) error {
	return s.reconcileTopics(ctx, sessionID, knownWrite{kind: knownInterest, registration: registration, rowChanged: rowChanged, rows: row, restored: restored}, sent)
}

// ReconcileTopicsGoneWithin is ReconcileTopicsWithin for a registration that the session bucket's
// leader no longer holds: the record's last_seen does not move.
func (s *KnownSessions) ReconcileTopicsGoneWithin(ctx context.Context, sessionID string, registration SessionEntry, rowChanged bool, row func(context.Context) ([]string, bool, error), sent kvchunk.Sent, restored *RestoredTopics) error {
	return s.reconcileTopics(ctx, sessionID, knownWrite{kind: knownInterest, registration: registration, rowChanged: rowChanged, rows: row, restored: restored, gone: true}, sent)
}

// ReconcileTopicsReadingWithin is ReconcileTopicsWithin for a caller that did not read the session
// bucket's leader. copied is the registration that its copy of the bucket holds; registration reads
// the leader's, and answers the zero entry where the leader holds none or did not answer. A write
// that changes the record's topics or moves its last_seen judges the leader's registration, which it
// reads then and only then: a copy that missed the session's stop would take a session that stopped
// for one that runs and move last_seen to now. A reconcile that changes nothing reads nothing more.
func (s *KnownSessions) ReconcileTopicsReadingWithin(ctx context.Context, sessionID string, copied SessionEntry, registration func(context.Context) SessionEntry, rowChanged bool, row func(context.Context) ([]string, bool, error), sent kvchunk.Sent, restored *RestoredTopics) error {
	return s.reconcileTopics(ctx, sessionID, knownWrite{kind: knownInterest, registration: copied, registrationOf: registration, rowChanged: rowChanged, rows: row, restored: restored}, sent)
}

func (s *KnownSessions) reconcileTopics(ctx context.Context, sessionID string, write knownWrite, sent kvchunk.Sent) error {
	watcher := s.watch()
	if sessionID == "" || watcher == nil {
		return nil
	}
	write.liveWindow = s.liveWindow
	return s.writeOverLeader(ctx, watcher, sessionID, "reconcile the topics of", write, sent)
}

func (s *KnownSessions) recordRegistration(ctx context.Context, admission Admission, record KnownSession, sent kvchunk.Sent) error {
	watcher := s.watch()
	if record.SessionID == "" || watcher == nil {
		return nil
	}
	now := s.now().UnixMilli()
	held := admission.admitted
	held.kv, held.epoch = watcher.Handle()
	merged := record
	merged.keepExpiry(held.record, true, held.unreadAt, held.unreadTopics || held.unreadAt > 0)
	confirms := record.Expiry != nil && record.Expiry.Confirming != nil
	brokerToken, _ := record.ScopeCredential()
	if !admission.wroteRow && !confirms && held.full && !held.damaged &&
		storedWithinRefresh(held.record, merged, held.unknown, now) &&
		admission.Holds(record.tokenProjects(), brokerToken, record.KeyThumbprint) &&
		s.leaderAt(ctx, watcher, record.SessionID, admission.revision) == nil {
		return nil
	}
	for attempt := 1; ; attempt++ {
		if attempt > 1 {
			var err error
			held, err = s.readHeld(ctx, watcher, record.SessionID)
			if err != nil {
				if errors.Is(err, kvchunk.ErrDamaged) || errors.Is(err, errKnownUndecodable) {
					return admission.writtenSince(record.SessionID)
				}
				return err
			}
			if !admission.standsOn(held) {
				return admission.writtenSince(record.SessionID)
			}
			held.unreadTopics = admission.admitted.unreadAt > 0
		}
		written, _, err := s.write(ctx, watcher, record.SessionID, held, knownWrite{kind: knownRegistration, record: record, admission: &admission}, sent)
		if err != nil {
			return err
		}
		if written.Stored {
			return nil
		}
		if attempt == knownRegistrationAttempts {
			return admission.writtenSince(record.SessionID)
		}
	}
}

// RecordClaimScopeWithin records projects, those the broker token of a role claim that landed names,
// as the scope of sessionID's known-session record. A token that names none leaves the record with
// no scope recorded, never with that of a session of no project, which every token is shown. It
// writes only while the live entry is that of registration, the one the claim's refresh left, and names
// this claim as the last that recorded its projects there (SessionEntry.ClaimedAt). Where the
// entry is gone it writes nothing: the stop that deleted the entry copied the scope the entry then had
// (RecordStopScopeWithin). A claim and a stop write the record also where it names their scope
// already, so that a claim which looked at the entry before them loses its write and looks again. A
// registration without a key leaves such a record unwritten (recordRegistration), and the write of one with a
// key can still be under way. So a claim that wrote reads the entry once
// more, and where a registration or a later claim has written its own projects there, copies those.
// Where nothing but an expiry write has written the record since, that write first takes back what the
// claim's write changed on it, so the topics that the registration found recorded stay. Every other field
// stays as the record then has it.
// Neither write touches a record of another person or key than the claim's check read: the registration
// that made it so records itself. The second one also leaves a record that names no person: a
// registration has cleared it and records itself too, and until then the record names the entry that it
// replaces (UnnamedRecord), which the claim must not take for the entry stored since.
func (s *KnownSessions) RecordClaimScopeWithin(ctx context.Context, sessionID string, projects TokenProjects, registration ClaimRegistration, live func(context.Context) (SessionEntry, bool, error), sent kvchunk.Sent) error {
	checked := func(record KnownSession) bool {
		return registration.authority == nil || *registration.authority == claimAuthorityOf(record)
	}
	replaced, claimed, err := s.rewriteScopeWithin(ctx, sessionID, "the claim's scope", live, func(held *knownHeld, entry SessionEntry, found bool) (knownWrite, bool) {
		if !checked(held.record) || !found || !registration.recordedOn(entry) {
			return knownWrite{}, false
		}
		w := knownWrite{kind: knownScope, registration: entry, moveSeen: true}
		if len(projects.Named) > 0 {
			w.scope = registrationScope(projects, true, registration.AdmissionToken)
		}
		return w, true
	}, sent)
	if err != nil || claimed == 0 {
		return err
	}
	entry, found, err := live(ctx)
	if err != nil {
		return fmt.Errorf("session: read the live entry of %s after the claim's scope was recorded: %w", sessionID, err)
	}
	if !found || registration.recordedOn(entry) {
		return nil
	}
	_, _, err = s.rewriteScopeWithin(ctx, sessionID, "the scope that replaced the claim's", live, func(held *knownHeld, entry SessionEntry, found bool) (knownWrite, bool) {
		if !held.record.PrincipalRecorded || !checked(held.record) {
			return knownWrite{}, false
		}
		if held.origin == claimed {
			held.record.Scope, held.record.Title, held.record.Capabilities = replaced.Scope, replaced.Title, replaced.Capabilities
			held.record.Topics = replaced.Topics
			held.record.takeStartsBack(replaced, replaced.Topics)
		}
		return entryScopeWrite(entry, found)
	}, sent)
	return err
}

// RecordStopScopeWithin copies the scope of the entry that a clean stop is about to delete onto
// sessionID's known-session record. A broker token's entry that has no scope recorded leaves the
// record with none, whatever it named before; any other such entry leaves the record as it is.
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
	_, _, err := s.rewriteScopeWithin(ctx, sessionID, "the stopping registration's scope", live, func(_ *knownHeld, entry SessionEntry, found bool) (knownWrite, bool) {
		return entryScopeWrite(entry, found)
	}, sent)
	return err
}

type scopeUnanswered struct {
	replaced, stored KnownSession
	over             uint64
}

func (u *scopeUnanswered) stands(held KnownSession) bool {
	return u != nil && u.stored.Scope != nil && held.Scope != nil && held.Scope.registration == u.stored.Scope.registration &&
		held.tokenProjects().Same(u.stored.tokenProjects())
}

func (u *scopeUnanswered) last(held knownHeld) bool {
	return u.stands(held.record) && held.over == u.over && slices.Equal(held.record.Topics, u.stored.Topics)
}

func (s *KnownSessions) rewriteScopeWithin(ctx context.Context, sessionID, what string, live func(context.Context) (SessionEntry, bool, error), build func(held *knownHeld, entry SessionEntry, found bool) (knownWrite, bool), sent kvchunk.Sent) (replaced KnownSession, written uint64, err error) {
	watcher := s.watch()
	if watcher == nil {
		return KnownSession{}, 0, nil
	}
	var unanswered *scopeUnanswered
	for attempt := 1; ; attempt++ {
		held, err := s.readHeld(ctx, watcher, sessionID)
		switch {
		case errors.Is(err, errKnownUndecodable):
			s.logger().Warn("the known-session store left a record it cannot decode as it was, and wrote no scope on it",
				slog.String("session_id", sessionID), slog.String("scope", what), slog.String("error", err.Error()))
			return KnownSession{}, 0, nil
		case err != nil && knownBucketGone(ctx, held.kv):
			return KnownSession{}, 0, nil
		case err != nil:
			return KnownSession{}, 0, fmt.Errorf("session: record %s on the known-session record of %s: %w", what, sessionID, err)
		case !held.found:
			return KnownSession{}, 0, nil
		}
		entry, found, err := live(ctx)
		if err != nil {
			return KnownSession{}, 0, fmt.Errorf("session: record %s on the known-session record of %s: read the live entry: %w", what, sessionID, err)
		}
		stands, last := unanswered.stands(held.record), unanswered.last(held)
		w, ok := build(&held, entry, found)
		switch {
		case last && (!ok || unanswered.stands(w.rescoped(held.record, 0))):
			return unanswered.replaced, held.origin, nil
		case !ok && stands:
			return held.record, held.revision, nil
		case !ok:
			return KnownSession{}, 0, nil
		}
		stored, attempted, err := s.write(ctx, watcher, sessionID, held, w, sent)
		switch {
		case errors.Is(err, ErrKnownSessionsUnavailable):
			return KnownSession{}, 0, nil
		case err != nil && attempt < knownKeepAttempts && ctx.Err() == nil && !errors.Is(err, bus.ErrRefused):
			unanswered = &scopeUnanswered{replaced: held.record, stored: w.rescoped(held.record, 0), over: held.revision}
		case err != nil:
			return KnownSession{}, 0, err
		case !attempted:
			return KnownSession{}, 0, nil
		case stored.Stored:
			return held.record, stored.Revision, nil
		case attempt == knownKeepAttempts:
			return KnownSession{}, 0, fmt.Errorf("session: the known-session record of %s was written by another write before each of %d writes of %s", sessionID, knownKeepAttempts, what)
		}
	}
}

type recordWrite func(ctx context.Context, kv bus.KeyValue, value []byte) (uint64, error)

func (s *KnownSessions) writeRecord(ctx context.Context, watcher *kvwatch.Watcher, kv bus.KeyValue, epoch uint64, key string, record KnownSession, buf []byte,
	unknown map[string]json.RawMessage, replaced kvchunk.Layout, head recordWrite, sent kvchunk.Sent) (kvchunk.Written, error) {
	view := func(room int) ([]byte, error) {
		return store.ChunkedRecordView(room, record.Topics, func(topics []string) ([]byte, error) {
			seen := record
			seen.Topics = topics
			seen.Expiry = nil
			return json.Marshal(seen)
		})
	}
	written, err := kvchunk.Write(ctx, kv, key, buf, view, s.ownLayout(key, replaced), head, s.now, s.logger(), knownRecord, sent)
	if err != nil && knownBucketGone(ctx, kv) {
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

const (
	knownKeepAttempts         = 3
	knownRegistrationAttempts = 8
)

func knownBucketGone(ctx context.Context, kv bus.KeyValue) bool {
	_, err := kv.ReadStreamState(ctx)
	eventline.APIError("knownBucketGone", "STREAM.INFO", err)
	return errors.Is(err, nats.ErrStreamNotFound)
}

func (s *KnownSessions) TouchWithin(ctx context.Context, sessionID string, registration SessionEntry, sent kvchunk.Sent) error {
	watcher := s.watch()
	if watcher == nil {
		return nil
	}
	if _, ok := s.cached(sessionID); !ok {
		return nil
	}
	return s.writeOverLeader(ctx, watcher, sessionID, "touch", knownWrite{kind: knownSeen, registration: registration, seen: func(_, now int64) (int64, bool) {
		return now, true
	}}, sent)
}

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

func (s *KnownSessions) Disconnected() {
	if watcher := s.watch(); watcher != nil {
		watcher.Disconnected()
	}
}

func (s *KnownSessions) WaitForCacheReady(ctx context.Context) error {
	watcher := s.watch()
	if watcher == nil {
		return nil
	}
	return watcher.WaitComplete(ctx)
}

func (s *KnownSessions) StopWatch() {
	if s == nil {
		return
	}
	s.stopSweep()
	if watcher := s.watch(); watcher != nil {
		watcher.Stop()
	}
}

func (s *KnownSessions) EndWatch(ctx context.Context) {
	if s == nil {
		return
	}
	s.stopSweep()
	if watcher := s.watch(); watcher != nil {
		watcher.End(ctx)
	}
}

func (s *KnownSessions) stopSweep() {
	s.stopOnce.Do(func() { close(s.stopped) })
}

func (s *KnownSessions) cutoff() int64 {
	return s.now().Add(-KnownSessionRetention).UnixMilli()
}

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
}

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

func (s *KnownSessions) touch(ctx context.Context, watcher *kvwatch.Watcher, listed ListEntry, now time.Time) error {
	_, _, err := s.rewriteLastSeen(ctx, watcher, listed.SessionID, listed.SessionEntry, func(stored int64) bool {
		return now.UnixMilli()-stored >= knownSessionTouchAge.Milliseconds()
	}, s.counters.Refreshes)
	if err != nil {
		return fmt.Errorf("session: touch the known-session record of %s: %w", listed.SessionID, err)
	}
	return nil
}

func (s *KnownSessions) recordLastHeartbeat(ctx context.Context, sessionID string, registration SessionEntry, sent kvchunk.Sent) error {
	watcher := s.watch()
	if watcher == nil {
		return nil
	}
	written, attempted, err := s.rewriteLastSeen(ctx, watcher, sessionID, registration, func(stored int64) bool {
		return stored < registration.UpdatedAt
	}, sent)
	switch {
	case err != nil:
		return fmt.Errorf("session: write the last heartbeat %d of %s to its known-session record: %w", registration.UpdatedAt, sessionID, err)
	case attempted && !written.Stored:
		return fmt.Errorf("session: write the last heartbeat %d of %s to its known-session record: another write of the record landed since its read", registration.UpdatedAt, sessionID)
	}
	return nil
}

func (s *KnownSessions) rewriteLastSeen(ctx context.Context, watcher *kvwatch.Watcher, sessionID string, registration SessionEntry, due func(stored int64) bool, sent kvchunk.Sent) (kvchunk.Written, bool, error) {
	held, err := s.readHeld(ctx, watcher, sessionID)
	if err != nil {
		return kvchunk.Written{}, false, err
	}
	return s.write(ctx, watcher, sessionID, held, knownWrite{kind: knownSeen, registration: registration, seen: func(stored, _ int64) (int64, bool) {
		return max(stored, registration.UpdatedAt), due(stored)
	}}, sent)
}

// ReadKnownSession reads a session's whole known-session record from the leader of kv's stream, for a reader
// that keeps no KnownSessions and so opens no watch. It answers nats.ErrKeyNotFound for a session
// without one, and refuses a record that names another session, whose times say nothing about this one's mail.
func ReadKnownSession(ctx context.Context, kv bus.KeyValue, sessionID string) (KnownSession, error) {
	stored, err := kv.ReadFromLeader(ctx, sessionID)
	switch {
	case err != nil:
		return KnownSession{}, err
	case stored.Kind == bus.LeaderServerWritten:
		return KnownSession{}, fmt.Errorf("%w: the server wrote it", errKnownUndecodable)
	case stored.Kind != bus.LeaderPut:
		return KnownSession{}, nats.ErrKeyNotFound
	}
	value, head, _, _, err := kvchunk.ReadHead(ctx, kv, sessionID, stored.Value, stored.Revision)
	if err != nil {
		return KnownSession{}, fmt.Errorf("read it whole: %w", err)
	}
	record, _, err := decodeKnown(value, head)
	if err != nil {
		return KnownSession{}, err
	}
	if record.SessionID != sessionID {
		return KnownSession{}, fmt.Errorf("%w: it names another session", errKnownUndecodable)
	}
	return record, nil
}
