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

	envoyclock "github.com/sjawhar/envoy/clock"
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
	PrincipalRecorded bool        `json:"principal_recorded,omitempty"`
	Scope             *KnownScope `json:"scope,omitempty"`
	KeyThumbprint     string      `json:"key_thumbprint,omitempty"`
	ProofHash         string      `json:"proof_hash,omitempty"`
}

type KnownScope struct {
	projects     []string
	principal    string
	registration string
}

func NewKnownScope(principal string, projects []string) *KnownScope {
	return &KnownScope{projects: slices.Clone(projects), principal: principal}
}

func (s *KnownScope) Projects() []string { return slices.Clone(s.projects) }

func (s *KnownScope) Principal() string { return s.principal }

func (s *KnownScope) Registration() string { return s.registration }

type knownScopeWire struct {
	Projects     []string `json:"projects"`
	Principal    string   `json:"principal"`
	Registration string   `json:"registration,omitempty"`
	RecordedAt   int64    `json:"recorded_at"`
}

type knownSessionFields KnownSession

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

func (k KnownSession) ScopeRecorded() bool {
	return k.Scope != nil && k.PrincipalRecorded && k.Scope.principal == k.Principal
}

func (k KnownSession) ScopeProjects() []string {
	return slices.Clone(k.scopeProjects())
}

func (k KnownSession) scopeProjects() []string {
	if k.Scope == nil {
		return nil
	}
	return k.Scope.projects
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

func (k KnownSession) scopedAs(other KnownSession) bool {
	return k.ScopeRecorded() == other.ScopeRecorded() && (!k.ScopeRecorded() || slices.Equal(k.Scope.projects, other.Scope.projects))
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
	bucketWrap func(bus.KeyValue) bus.KeyValue
	censusView bool
	repairs    func(error)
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

func WithKnownSessionBucketWrap(wrap func(bus.KeyValue) bus.KeyValue) KnownSessionsOption {
	return func(o *knownSessionsOpts) { o.bucketWrap = wrap }
}

func WithKnownSessionCensusView(enabled bool) KnownSessionsOption {
	return func(o *knownSessionsOpts) { o.censusView = enabled }
}

func WithKnownSessionRepairs(report func(error)) KnownSessionsOption {
	return func(o *knownSessionsOpts) { o.repairs = report }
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
	bucketWrap       func(bus.KeyValue) bus.KeyValue
	repairs          func(error)

	mu                sync.RWMutex
	records           kvwatch.Copy[knownRow]
	chunks            *kvchunk.Chunks
	markers           *kvchunk.Markers
	topics            *store.TopicMatcher
	unknown           map[string]map[string]json.RawMessage
	census            kvwatch.Copy[CensusRow]
	censusView        bool
	markerPurgeFailed atomic.Bool

	openMu  sync.RWMutex
	conn    *nats.Conn
	watcher *kvwatch.Watcher
	asked   uint64
	covered uint64

	repairMu   ctxlock.Mutex
	repairing  bool
	moveFailed bool

	wake                   chan struct{}
	firstRead              chan struct{}
	stopped                chan struct{}
	stopOnce               sync.Once
	registrationWriteFault atomic.Pointer[func(ctx context.Context, sessionID string) error]
}

func (s *KnownSessions) SetRegistrationWriteFault(fault func(ctx context.Context, sessionID string) error) {
	if fault == nil {
		s.registrationWriteFault.Store(nil)
		return
	}
	s.registrationWriteFault.Store(&fault)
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
		Stored: func(key string, row, _ knownRow, _ bool) { s.topics.Set(key, row.Topics) },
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
	watcher := s.watch()
	if watcher == nil {
		return
	}
	ctx, cancel := s.untilStopped()
	defer cancel()
	if err := watcher.WaitComplete(ctx); err != nil {
		s.armRepair(s.retryFirst)
		return
	}
	s.logger().Info("the known-session bucket is open; this listener writes and reads the 30-day records from now on",
		slog.String("bucket", bus.KnownSessionBucket))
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
	if !s.Opened() {
		return KnownSession{}, false
	}
	row, ok := s.cached(sessionID)
	return row.session(), ok
}

func (s *KnownSessions) cached(sessionID string) (knownRow, bool) {
	row, _, ok := s.cachedKeeping(sessionID)
	return row, ok
}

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

func (s *KnownSessions) RecordWithin(ctx context.Context, record KnownSession, registration SessionEntry, sent kvchunk.Sent) error {
	watcher := s.watch()
	if record.SessionID == "" || watcher == nil {
		return nil
	}
	return s.writeOverLeader(ctx, watcher, record.SessionID, "record the interest change on", knownWrite{kind: knownInterest, registration: registration, record: record, throttled: true}, sent)
}

func (s *KnownSessions) recordRegistration(ctx context.Context, admission Admission, record KnownSession, sent kvchunk.Sent) error {
	watcher := s.watch()
	if record.SessionID == "" || watcher == nil {
		return nil
	}
	now := s.now().UnixMilli()
	held, unknown, holds := s.cachedKeeping(record.SessionID)
	if holds && now-held.LastSeen < KnownSessionRefreshAge.Milliseconds() {
		fresh, unchanged := record, held.session()
		fresh.LastSeen, unchanged.LastSeen = now, now
		buf, err := store.EncodeKeeping(fresh, unknown)
		if err != nil {
			return err
		}
		stored, err := store.EncodeKeeping(unchanged, unknown)
		if err != nil {
			return err
		}
		if bytes.Equal(buf, stored) && admission.Holds(record.scopeProjects(), record.KeyThumbprint) && s.leaderAt(ctx, watcher, record.SessionID, admission.revision) {
			return nil
		}
	}
	kv, epoch := watcher.Handle()
	at := knownHeld{kv: kv, epoch: epoch, record: held.session(), found: holds, unknown: unknown, layout: held.stored(), revision: admission.revision}
	written, _, err := s.write(ctx, watcher, record.SessionID, at, knownWrite{kind: knownRegistration, record: record}, sent)
	if err != nil {
		return err
	}
	if !written.Stored {
		return fmt.Errorf("%w: %w (session %s, revision %d), and nothing is written over it, so register again", ErrPrincipalUnrecorded, ErrRecordWrittenSince, record.SessionID, admission.revision)
	}
	return nil
}

type knownWriteKind uint8

const (
	knownRegistration knownWriteKind = iota
	knownUnadmitted
	knownInterest
	knownScope
	knownSeen
)

type knownWrite struct {
	kind         knownWriteKind
	registration SessionEntry
	read         bool
	record       KnownSession
	scope        *KnownScope
	moveSeen     bool
	seen         func(held, now int64) (int64, bool)
	throttled    bool
}

func (w knownWrite) next(held KnownSession, found bool, now int64) (KnownSession, bool) {
	switch {
	case w.kind == knownRegistration:
		next := w.record
		next.LastSeen = now
		return next, true
	case w.kind == knownUnadmitted:
		next := held
		next.Principal, next.PrincipalRecorded = "", false
		return next, true
	case !found && w.kind == knownInterest:
		return KnownSession{Title: w.record.Title, Capabilities: w.record.Capabilities, Topics: w.record.Topics, LastSeen: now}, true
	case !found:
		return KnownSession{}, false
	case w.kind == knownScope:
		return w.rescoped(held, now)
	case w.kind == knownInterest && held.ScopeRecorded():
		return w.followed(held, now)
	case !held.covers(w.registration):
		return KnownSession{}, false
	}
	next := held
	switch w.kind {
	case knownInterest:
		next.Title, next.Capabilities, next.Topics, next.LastSeen = w.record.Title, w.record.Capabilities, w.record.Topics, now
	case knownSeen:
		lastSeen, due := w.seen(held.LastSeen, now)
		if !due {
			return KnownSession{}, false
		}
		next.LastSeen = lastSeen
	}
	return next, true
}

func (w knownWrite) followed(held KnownSession, now int64) (KnownSession, bool) {
	next := held
	next.Topics = slices.DeleteFunc(slices.Clone(held.Topics), func(topic string) bool { return !slices.Contains(w.record.Topics, topic) })
	if !held.covers(w.registration) {
		return next, len(next.Topics) < len(held.Topics)
	}
	next.LastSeen = now
	return next, true
}

func (w knownWrite) rescoped(held KnownSession, now int64) (KnownSession, bool) {
	scope := &KnownScope{projects: w.scope.projects, principal: held.Principal, registration: w.scope.registration}
	if held.Scope != nil && held.Scope.principal == scope.principal && held.Scope.registration == scope.registration && slices.Equal(held.Scope.projects, scope.projects) {
		return KnownSession{}, false
	}
	next := held
	next.Scope = scope
	switch {
	case !next.scopedAs(held):
		next.Title, next.Capabilities, next.Topics = "", nil, nil
		if w.read {
			next.Title, next.Capabilities = w.registration.Title, slices.Clone(w.registration.Capabilities)
		}
		next.LastSeen = now
	case w.moveSeen:
		next.LastSeen = now
	}
	return next, true
}

type knownHeld struct {
	kv       bus.KeyValue
	epoch    uint64
	record   KnownSession
	found    bool
	unknown  map[string]json.RawMessage
	layout   kvchunk.Layout
	revision uint64
	absent   bool
}

var errKnownUndecodable = errors.New("decode it")

func (s *KnownSessions) readHeld(ctx context.Context, watcher *kvwatch.Watcher, sessionID string) (knownHeld, error) {
	kv, epoch := watcher.Handle()
	held := knownHeld{kv: kv, epoch: epoch}
	stored, err := kv.ReadFromLeader(ctx, sessionID)
	if err != nil {
		return held, err
	}
	held.revision, held.absent = stored.Revision, stored.Kind == bus.LeaderAbsent
	if stored.Kind != bus.LeaderPut {
		return held, nil
	}
	read, err := readStored(ctx, held, sessionID, stored)
	if errors.Is(err, nats.ErrKeyNotFound) {
		return held, nil
	}
	return read, err
}

func readStored(ctx context.Context, held knownHeld, sessionID string, stored bus.LeaderEntry) (knownHeld, error) {
	value, layout, revision, err := kvchunk.Read(ctx, held.kv, sessionID, stored.Value, stored.Revision)
	switch {
	case errors.Is(err, kvchunk.ErrDamaged):
		var view KnownSession
		if json.Unmarshal(stored.Value, &view) != nil {
			return held, fmt.Errorf("%w: %w", errKnownUndecodable, err)
		}
		held.record, held.found, held.revision = view, true, stored.Revision
		return held, fmt.Errorf("read it whole: %w", err)
	case err != nil:
		return held, fmt.Errorf("read it whole: %w", err)
	}
	var record KnownSession
	unknown, err := store.DecodeKeeping(value, &record, knownSessionKeys)
	if err != nil {
		return held, fmt.Errorf("%w: %w", errKnownUndecodable, err)
	}
	held.record, held.found, held.unknown, held.layout, held.revision = record, true, unknown, layout, revision
	return held, nil
}

func (s *KnownSessions) write(ctx context.Context, watcher *kvwatch.Watcher, sessionID string, held knownHeld, w knownWrite, sent kvchunk.Sent) (kvchunk.Written, bool, error) {
	now := s.now().UnixMilli()
	next, ok := w.next(held.record, held.found, now)
	if !ok {
		return kvchunk.Written{}, false, nil
	}
	if next.SessionID == "" {
		next.SessionID = sessionID
	}
	buf, err := store.EncodeKeeping(next, held.unknown)
	if err != nil {
		return kvchunk.Written{}, false, err
	}
	if w.throttled && held.found && now-held.record.LastSeen < KnownSessionRefreshAge.Milliseconds() {
		unchanged := held.record
		unchanged.LastSeen = next.LastSeen
		stored, err := store.EncodeKeeping(unchanged, held.unknown)
		if err != nil {
			return kvchunk.Written{}, false, err
		}
		if bytes.Equal(buf, stored) {
			return kvchunk.Written{}, false, nil
		}
	}
	written, err := s.writeRecord(ctx, watcher, held.kv, held.epoch, sessionID, next, buf, held.unknown, held.layout, func(ctx context.Context, kv bus.KeyValue, value []byte) (uint64, error) {
		if fault := s.registrationWriteFault.Load(); fault != nil && w.kind == knownRegistration {
			if err := (*fault)(ctx, sessionID); err != nil {
				return 0, err
			}
		}
		if held.absent {
			return kv.CreateWithin(ctx, sessionID, value)
		}
		return kv.UpdateWithin(ctx, sessionID, value, held.revision)
	}, sent)
	return written, true, err
}

func (s *KnownSessions) writeOverLeader(ctx context.Context, watcher *kvwatch.Watcher, sessionID, what string, w knownWrite, sent kvchunk.Sent) error {
	cached, _ := s.cached(sessionID)
	for attempt := 1; ; attempt++ {
		held, err := s.readHeld(ctx, watcher, sessionID)
		switch {
		case w.kind == knownInterest && errors.Is(err, errKnownUndecodable):
			held.record, held.found, held.unknown = KnownSession{}, false, nil
		case w.kind == knownInterest && errors.Is(err, kvchunk.ErrDamaged):
		case err != nil && knownBucketGone(ctx, held.kv):
			return nil
		case err != nil:
			return fmt.Errorf("session: %s the known-session record of %s: %w", what, sessionID, err)
		}
		held.layout = cached.stored()
		written, attempted, err := s.write(ctx, watcher, sessionID, held, w, sent)
		switch {
		case errors.Is(err, ErrKnownSessionsUnavailable):
			return nil
		case err != nil:
			return err
		case !attempted || written.Stored:
			return nil
		case attempt == knownKeepAttempts:
			return fmt.Errorf("session: the known-session record of %s was written by another write before each of %d writes over the revision the bucket's leader held", sessionID, knownKeepAttempts)
		}
	}
}

func (s *KnownSessions) RecordClaimScopeWithin(ctx context.Context, sessionID string, projects []string, registration ClaimRegistration, live func(context.Context) (SessionEntry, bool, error), sent kvchunk.Sent) error {
	return s.rewriteScopeWithin(ctx, sessionID, "the claim's scope", live, func(held KnownSession, entry SessionEntry, found bool) (knownWrite, bool) {
		switch {
		case found && !registration.Holds(entry):
			return knownWrite{}, false
		case !found && (registration.AdmissionToken == "" || held.Scope == nil || held.Scope.registration != registration.AdmissionToken):
			return knownWrite{}, false
		}
		scope := &KnownScope{projects: slices.Clone(projects), registration: registration.AdmissionToken}
		return knownWrite{kind: knownScope, registration: entry, read: found, scope: scope, moveSeen: true}, true
	}, sent)
}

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
	return s.rewriteScopeWithin(ctx, sessionID, "the stopping registration's scope", live, func(_ KnownSession, entry SessionEntry, found bool) (knownWrite, bool) {
		if !found || !entry.ScopeRecorded() {
			return knownWrite{}, false
		}
		scope := &KnownScope{projects: slices.Clone(entry.Projects), registration: entry.AdmissionToken}
		return knownWrite{kind: knownScope, registration: entry, read: true, scope: scope}, true
	}, sent)
}

func (s *KnownSessions) rewriteScopeWithin(ctx context.Context, sessionID, what string, live func(context.Context) (SessionEntry, bool, error), build func(held KnownSession, entry SessionEntry, found bool) (knownWrite, bool), sent kvchunk.Sent) error {
	watcher := s.watch()
	if watcher == nil {
		return nil
	}
	for attempt := 1; ; attempt++ {
		held, err := s.readHeld(ctx, watcher, sessionID)
		switch {
		case errors.Is(err, errKnownUndecodable):
			s.logger().Warn("the known-session store left a record it cannot decode as it was, and wrote no scope on it",
				slog.String("session_id", sessionID), slog.String("scope", what), slog.String("error", err.Error()))
			return nil
		case err != nil && knownBucketGone(ctx, held.kv):
			return nil
		case err != nil:
			return fmt.Errorf("session: record %s on the known-session record of %s: %w", what, sessionID, err)
		case !held.found:
			return nil
		}
		entry, found, err := live(ctx)
		if err != nil {
			return fmt.Errorf("session: record %s on the known-session record of %s: read the live entry: %w", what, sessionID, err)
		}
		w, ok := build(held.record, entry, found)
		if !ok {
			return nil
		}
		written, attempted, err := s.write(ctx, watcher, sessionID, held, w, sent)
		switch {
		case errors.Is(err, ErrKnownSessionsUnavailable):
			return nil
		case err != nil && attempt < knownKeepAttempts && ctx.Err() == nil && !errors.Is(err, bus.ErrRefused):
			continue
		case err != nil:
			return err
		case !attempted || written.Stored:
			return nil
		case attempt == knownKeepAttempts:
			return fmt.Errorf("session: the known-session record of %s was written by another write before each of %d writes of %s", sessionID, knownKeepAttempts, what)
		}
	}
}

func (s *KnownSessions) writeRecord(ctx context.Context, watcher *kvwatch.Watcher, kv bus.KeyValue, epoch uint64, key string, record KnownSession, buf []byte,
	unknown map[string]json.RawMessage, replaced kvchunk.Layout, head func(ctx context.Context, kv bus.KeyValue, value []byte) (uint64, error), sent kvchunk.Sent) (kvchunk.Written, error) {
	view := func(room int) ([]byte, error) {
		return store.ChunkedRecordView(room, record.Topics, func(topics []string) ([]byte, error) {
			seen := record
			seen.Topics = topics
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

const knownKeepAttempts = 3

func knownBucketGone(ctx context.Context, kv bus.KeyValue) bool {
	_, err := kv.ReadStreamState(ctx)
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
	for key, row := range s.census.All() {
		if row.Written.UnixMilli() < cutoff {
			s.census.Remove(key)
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
