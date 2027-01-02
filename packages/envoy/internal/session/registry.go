package session

import (
	"cmp"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nats-io/nats.go"
	envoyclock "github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/eventline"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/listenerwire"
)

const entryWriteLosses = 32

var ErrWriteConflict = errors.New("the session registration changed under every write attempt")

var ErrEntryUnbound = errors.New("the session record is not the registration of its key")

// SessionEntry is a session's registration, as its bucket holds it. ConsumerStay is the number of the session's stay on
// this path that ConsumerStart and ConsumerCreatedAt are of (bus.SessionReturn), and 0 where the session had never come
// back from another path. Once it has come back again, neither of the two counts.
type SessionEntry struct {
	SessionID      string     `json:"session_id,omitempty"`
	Port           int        `json:"port"`
	MachineID      string     `json:"machine_id"`
	Dir            string     `json:"dir"`
	Title          string     `json:"title"`
	Capabilities   []string   `json:"capabilities"`
	UpdatedAt      int64      `json:"updated_at"`
	SelfSubscribed bool       `json:"self_subscribed,omitempty"`
	AdmissionToken string     `json:"admission_token,omitempty"`
	Host           string     `json:"host,omitempty"`
	MachineLabel   string     `json:"machine_label,omitempty"`
	TmuxPlace      *TmuxPlace `json:"tmux_place,omitempty"`
	Delivery       string     `json:"delivery,omitempty"`
	Epoch          string     `json:"epoch,omitempty"`
	// ConsumerStart is the stream sequence the session's consumer starts at, as the registration
	// that wrote this entry read it (bus.SessionConsumers.Ensure). Every stored message at or after
	// it is the consumer's to deliver. The record places one below it in no consumer, and the topic
	// fan-out skips it with a log line (fanoutDelivery in cmd/listener/delivery.go;
	// ErrBeforeConsumerStart).
	// A message on the session's own agent subject is not judged by this
	// field: the listener acknowledges it while the session has a record (cmd/listener's
	// agentSubjectNeedsDelivery). A restart of the consumer normally moves its start forward, to
	// the sequence after its ack floor, past messages it has acked, so a start recorded before that
	// restart still names a sequence the consumer covers from. Only a registration writes this
	// field (cmd/listener sessionEntryFromSubscribe), though, so a repair or a relay restart that
	// creates the consumer below it leaves it above the consumer's real start until the session's
	// next registration rewrites it. A create that clamps a start past the stream's end to the
	// stream's first sequence does that where an earlier build or a restored stream left a start
	// past the end here, and so does a restart at an ack floor the server lowered after the stream
	// lost data, or at the stream's first sequence after its sequences went back
	// (bus.SessionConsumers.create, bus.SessionConsumers.RestartAtFloor). Until then a message
	// between the two starts reads as in no consumer to the topic fan-out. The consumer holds
	// that message all the same and its relay delivers it, and once the next registration has
	// rewritten the start, ConsumerHoldsStored answers that the consumer holds it. Zero for a
	// session on the core path, and for one whose entry an earlier release wrote, which the
	// fan-out reads as today: the consumer holds every stored message of it.
	ConsumerStart     uint64    `json:"consumer_start,omitempty"`
	ConsumerCreatedAt time.Time `json:"consumer_created_at,omitzero"`
	ConsumerStay      uint64    `json:"consumer_stay,omitempty"`
	// ConsumerUnconfirmed marks a registration that was answered ConsumerStart before it knew its
	// consumer (MarkConsumerUnconfirmed, PromisedStart).
	ConsumerUnconfirmed string   `json:"consumer_unconfirmed,omitempty"`
	Plugin              string   `json:"plugin,omitempty"`
	PluginVersion       string   `json:"plugin_version,omitempty"`
	ClientInstanceID    string   `json:"client_instance_id,omitempty"`
	Projects            []string `json:"projects"`
	BrokerToken         bool     `json:"broker_token,omitempty"`
	CredentialAt        int64    `json:"credential_at,omitempty"`
	// NarrowedUntil is set while Projects holds only what a registration that is still under way
	// left of them (SessionRegistry.NarrowTokenProjectsWithin): the latest moment that registration
	// can end, in Unix milliseconds on the clock that stamps UpdatedAt. Narrowing reads it. A role
	// claim that records its credential moves it on by one, so a registration judged before that claim
	// can tell that it landed (EntryCredential); on an entry that nothing narrows the mark stays long
	// past.
	NarrowedUntil int64 `json:"narrowed_until,omitempty"`
	// ClaimedAt is the UpdatedAt that the refresh of a role claim stamped, of the claim that last
	// recorded its projects on the entry. A claim that refreshed the entry before that one records
	// nothing (ClaimCredentialWithin). It is 0 until a claim records its projects there.
	ClaimedAt int64 `json:"claimed_at,omitempty"`
	// KeylessAdmission is set by a role claim with a broker token on the entry of a registration that
	// had none, before it sets BrokerToken there: the AdmissionToken of that registration. It counts
	// only while it equals AdmissionToken, since a listener of an earlier build copies a field that it
	// does not know into the entry of the next registration.
	KeylessAdmission   string           `json:"keyless_admission,omitempty"`
	ElsewhereAdmission string           `json:"elsewhere_admission,omitempty"`
	RepositoryGap      string           `json:"repository_gap,omitempty"`
	ToldResumeGap      *ToldResumePoint `json:"told_resume_gap,omitempty"`
	ConfirmsGap        bool             `json:"confirms_gap,omitempty"`
	EndDoubt           string           `json:"end_doubt,omitempty"`

	RefusedProjects   []string `json:"refused_projects,omitempty"`
	ProjectsCheckedAt int64    `json:"projects_checked_at,omitempty"`

	unknown map[string]json.RawMessage
}

// TokenProjects is what a registration or a role claim says of its access token's projects. Named
// are the projects the token names, which decide who may see the session. Refused are those among
// them that Dispatch refused the token's person at the check of CheckedAt (Unix milliseconds, 0
// where nobody asked), whose private mail the session no longer receives. One value carries the
// three, so that no write of an entry leaves one of them from an earlier token.
type TokenProjects struct {
	Named     []string
	Refused   []string
	CheckedAt int64
}

// Same reports whether p and other name and refuse the same projects, whenever each was checked.
func (p TokenProjects) Same(other TokenProjects) bool {
	return slices.Equal(p.Named, other.Named) && slices.Equal(p.Refused, other.Refused)
}

// Received answers those of the named projects that Dispatch did not refuse, so those whose
// records a session with p receives.
func (p TokenProjects) Received() []string {
	return slices.DeleteFunc(slices.Clone(p.Named), func(project string) bool { return slices.Contains(p.Refused, project) })
}

func (p TokenProjects) sameCheck(other TokenProjects) bool {
	return p.Same(other) && p.CheckedAt == other.CheckedAt
}

// TokenProjects answers what the entry's last registration or role claim said of its token's
// projects.
func (e SessionEntry) TokenProjects() TokenProjects {
	return TokenProjects{Named: e.Projects, Refused: e.RefusedProjects, CheckedAt: e.ProjectsCheckedAt}
}

// SetTokenProjects records projects on the entry, in place of all that it held of them.
func (e *SessionEntry) SetTokenProjects(projects TokenProjects) {
	e.Projects, e.RefusedProjects, e.ProjectsCheckedAt = projects.Named, projects.Refused, projects.CheckedAt
}

// ToldResumePoint names a session's resume point whose gap a registration's answer told
// (SessionEntry.ToldResumeGap): the identity of the stream the point names, and the stream
// sequence the session said it had taken.
type ToldResumePoint struct {
	StreamID string `json:"stream_id"`
	Seq      uint64 `json:"seq"`
}

var sessionEntryKeys = store.JSONKeys(reflect.TypeFor[SessionEntry]())

type storedEntry struct {
	SessionEntry
	SessionID json.RawMessage `json:"session_id"`
	Projects  json.RawMessage `json:"projects"`
}

func DecodeEntry(key string, value []byte) (SessionEntry, error) {
	var stored storedEntry
	unknown, err := store.DecodeKeeping(value, &stored, sessionEntryKeys)
	if err != nil {
		return SessionEntry{}, err
	}
	entry := stored.SessionEntry
	entry.unknown = unknown
	if stored.Projects != nil {
		if err := json.Unmarshal(stored.Projects, &entry.Projects); err != nil {
			return SessionEntry{}, err
		}
	}
	if stored.SessionID == nil {
		return entry, nil
	}
	switch {
	case json.Unmarshal(stored.SessionID, &entry.SessionID) != nil || entry.SessionID != key:
		return SessionEntry{}, fmt.Errorf("%w: stored under %s, it names session %s", ErrEntryUnbound, key, stored.SessionID)
	case entry.MachineID == "":
		return SessionEntry{}, fmt.Errorf("%w: stored under %s, it names no machine", ErrEntryUnbound, key)
	case entry.UpdatedAt <= 0:
		return SessionEntry{}, fmt.Errorf("%w: stored under %s, it names no registration time", ErrEntryUnbound, key)
	case stored.Projects == nil:
		return SessionEntry{}, fmt.Errorf("%w: stored under %s, it names no projects", ErrEntryUnbound, key)
	}
	return entry, nil
}

func encodeSessionEntry(entry SessionEntry) ([]byte, error) {
	return store.EncodeKeeping(entry, entry.unknown)
}

func (e SessionEntry) CredentialRecorded() bool {
	return e.CredentialAt != 0 && e.CredentialAt == e.UpdatedAt
}

func (e SessionEntry) ScopeRecorded() bool {
	return len(e.Projects) > 0 || e.CredentialRecorded()
}

type TmuxPlace = listenerwire.TmuxPlace

const DeliveryConsumer = "consumer"

// ConsumerHoldsStored reports whether the session's own consumer holds the stored message of stream
// sequence storedSeq, so no delivery path owes it anything: a session on consumer delivery is held
// every message at or after the sequence its consumer starts at (ConsumerStart). The topic fan-out
// skips a stored message below that start (ErrBeforeConsumerStart) with a log line (fanoutDelivery
// in cmd/listener/delivery.go). For a message on the session's own agent subject
// it says whether the listener holds the message until the consumer takes it (cmd/listener's
// agentSubjectNeedsDelivery and decideConsumerCopy), or acknowledges it for the consumer the
// session's next registration starts. storedSeq 0 names a message that is
// not the durable's copy of a stored one (a core frame), whose stored copy the consumer holds
// whatever its sequence.
func (e SessionEntry) ConsumerHoldsStored(storedSeq uint64) bool {
	return e.Delivery == DeliveryConsumer && (storedSeq == 0 || storedSeq >= e.ConsumerStart)
}

func (e SessionEntry) HostOrMachine() string {
	return cmp.Or(e.Host, e.MachineID)
}

// MarkConsumerUnconfirmed records that e's registration is answered its ConsumerStart while its
// consumer is not known yet.
func (e *SessionEntry) MarkConsumerUnconfirmed() {
	e.ConsumerUnconfirmed = e.unconfirmedMark()
}

// PromisedStart is the stream sequence that the session was told and that its consumer must start no
// later than, and 0 where its registration knew its consumer. The mark counts only for the
// registration and the start that it names: an earlier build carries the mark over as a field that it
// does not know when it writes a registration of its own.
func (e SessionEntry) PromisedStart() uint64 {
	if e.Delivery != DeliveryConsumer || e.ConsumerUnconfirmed == "" || e.ConsumerUnconfirmed != e.unconfirmedMark() {
		return 0
	}
	return e.ConsumerStart
}

// OwedSince is the start that a consumer of e's session must have at the latest when a call makes it
// again after read, its last read of the one before, and 0 where e is no later than that read. A mark
// (PromisedStart) from before the read counts for nothing here: the position that was read holds what
// the session has confirmed since, and only a registration makes a consumer that starts too late again.
func (e SessionEntry) OwedSince(read bus.ConsumerRead) uint64 {
	order, named := e.ConsumerOrder(read.Created)
	// A registration can be answered before its create lands, and its record then names no consumer.
	// Only the record's own time tells whether such a record came after the read.
	if order > 0 || !named && e.UpdatedAt >= read.At.UnixMilli() {
		return e.ConsumerStart
	}
	return 0
}

// ConsumerOrder compares the consumer that e names with the one that a call read, by their creation
// times, since each consumer of a session has the same name: 0 is the same consumer, and 1 is one that
// was created after it. named is false where one of the two times is not known.
func (e SessionEntry) ConsumerOrder(read time.Time) (order int, named bool) {
	if e.ConsumerCreatedAt.IsZero() || read.IsZero() {
		return 0, false
	}
	return e.ConsumerCreatedAt.Compare(read), true
}

func (e SessionEntry) unconfirmedMark() string {
	return e.AdmissionToken + "/" + strconv.FormatUint(e.ConsumerStart, 10)
}

type SessionRegistryOption func(*sessionRegistryOpts)

const sessionBucketRequestWait = 10 * time.Second

type sessionRegistryOpts struct {
	replicas          int
	ttl               time.Duration
	maxAge            time.Duration
	liveWindow        time.Duration
	goneHorizon       time.Duration
	lastSeenRetention time.Duration
	requestWait       time.Duration
	scanIdle          time.Duration
	rereadDelay       time.Duration
	staleBound        time.Duration
	log               *slog.Logger
	now               func() time.Time
	clock             envoyclock.Clock
	bucketWrap        bus.KeyValueWrap
	unreadable        *metrics.Counter
	guard             guardRequests
}

func WithSessionReplicas(n int) SessionRegistryOption {
	return func(o *sessionRegistryOpts) { o.replicas = n }
}

// WithSessionUnreadableSubjects names the process's envoy_unreadable_subject_total counter
// (bus.RegisterUnreadableSubjects). A registration's write over no entry counts on it through the
// guard of a write that expects its subject empty (bus.CreateIfAbsent), under the writer
// session_registration, and RefreshFromLeader's confirmation of an absent session through the
// same reads (bus.ReadSubject), under the writer session_read. A process that opens the registry
// names both series (SessionRegistryUnreadableSeries) when it registers the counter, so they read 0
// from the process's start; OpenSessionRegistry exports them at 0 too. A registry opened without it
// counts nothing.
func WithSessionUnreadableSubjects(counter *metrics.Counter) SessionRegistryOption {
	return func(o *sessionRegistryOpts) { o.unreadable = counter }
}

const BucketMaxAge = bus.SessionBucketMaxAge

// DefaultLastSeenWindow is the LastSeenWindow of a registry opened with no TTL or last-seen
// retention option over a bucket it created: BucketMaxAge, the life of the session's last
// registration, and then the retention, LastSeenMemory and never less than that TTL
// (retention), 4 hours at these values. The last-seen bucket must keep its records for no less
// than this and the interest reaper's allowance (cmd/listener's lastSeenMaxAge).
const DefaultLastSeenWindow = BucketMaxAge + max(LastSeenMemory, BucketMaxAge)

func WithSessionTTL(d time.Duration) SessionRegistryOption {
	return func(o *sessionRegistryOpts) { o.ttl = d }
}

func WithSessionMaxAge(d time.Duration) SessionRegistryOption {
	return func(o *sessionRegistryOpts) { o.maxAge = d }
}

func WithLastSeenRetention(d time.Duration) SessionRegistryOption {
	return func(o *sessionRegistryOpts) { o.lastSeenRetention = d }
}

func WithSessionLiveWindow(d time.Duration) SessionRegistryOption {
	return func(o *sessionRegistryOpts) { o.liveWindow = d }
}

func WithSessionGoneHorizon(d time.Duration) SessionRegistryOption {
	return func(o *sessionRegistryOpts) { o.goneHorizon = d }
}

func WithSessionLogger(log *slog.Logger) SessionRegistryOption {
	return func(o *sessionRegistryOpts) { o.log = log }
}

func WithSessionClock(now func() time.Time) SessionRegistryOption {
	return func(o *sessionRegistryOpts) { o.now = now }
}

func WithSessionRequestWait(d time.Duration) SessionRegistryOption {
	return func(o *sessionRegistryOpts) {
		if d > 0 {
			o.requestWait = d
		}
	}
}

func WithSessionScanIdleTimeout(d time.Duration) SessionRegistryOption {
	return func(o *sessionRegistryOpts) {
		if d > 0 {
			o.scanIdle = d
		}
	}
}

func WithSessionRereadDelay(d time.Duration) SessionRegistryOption {
	return func(o *sessionRegistryOpts) {
		if d > 0 {
			o.rereadDelay = d
		}
	}
}

func WithSessionStaleBound(d time.Duration) SessionRegistryOption {
	return func(o *sessionRegistryOpts) {
		if d > 0 {
			o.staleBound = d
		}
	}
}

type cachedSession struct {
	entry     SessionEntry
	expiresAt time.Time
}

func (c cachedSession) expired(now time.Time) bool {
	return !c.expiresAt.IsZero() && now.After(c.expiresAt)
}

type lastSeenSession struct {
	entry     SessionEntry
	expiresAt time.Time
}

func (s lastSeenSession) expired(now time.Time) bool {
	return !s.expiresAt.IsZero() && now.After(s.expiresAt)
}

type SessionRegistry struct {
	now               func() time.Time
	clock             envoyclock.Clock
	liveWindow        time.Duration
	goneHorizon       time.Duration
	lastSeenRetention time.Duration
	conn              *nats.Conn
	js                nats.JetStreamContext
	maxAge            time.Duration

	mu             sync.RWMutex
	ttl            time.Duration
	cache          kvwatch.Copy[*cachedSession]
	lastSeen       map[string]lastSeenSession
	followingSince time.Time

	seen      bus.KeyValue
	seenBound seenRecordBound

	expiries       expiryHeap
	expiryIndex    map[expiryKey]*expiryItem
	expiryTimer    envoyclock.Timer
	expiryArmedFor time.Time

	watcher *kvwatch.Watcher

	log *slog.Logger

	changeMu   sync.Mutex
	onChange   map[uint64]func(Change)
	onLapse    map[uint64]func(sessionID string)
	onDelete   map[uint64]func(sessionID string)
	nextChange uint64

	changed    []Change
	changes    uint64
	lapsed     []string
	deleted    []string
	ownDeletes map[string]int
	leaderSeam storedByWriterSeam
	unreadable *metrics.Counter
	guard      guardRequests
}

// Change is one change of a session's cached entry, as OnChange reports it: the session, the entry
// the cache held for it before the change, nil where it held none (an entry it first loads), and
// the entry the change left, nil where the change removed it. Both point into rows the cache no
// longer changes, and are for reading only. Order is the change's place among all that this cache
// recorded, from 1 on (GetOrdered): the calls can run out of order, and an entry's revision orders
// none across a bucket that was made again.
type Change struct {
	SessionID string
	Order     uint64
	Previous  *SessionEntry
	Entry     *SessionEntry
}

// OnChange registers changed to be called with each change to a session's cached entry: a write
// (Put, Refresh, or the watcher delivering another listener's write), a delete or purge, an
// eviction of a malformed value, a row of a recreated bucket's first read (each id it held: the new
// bucket's record replaces the row the copy kept, which is the change's previous entry), a completed
// read removing a row it found no evidence of, and a lapse. A lapse has no watch event (JetStream
// MaxAge expiry is not delivered, see cachedSession), so the registry finds it from the entry's
// deadline (expireDue, PruneLapsed) or from a completed read that finds no record or delete marker
// (sessionCache.CompleteRead).
//
// The change's previous entry is the one this cache held, which trails the bucket: a value the
// watcher never delivered, because a newer one replaced it in the bucket first (the bucket keeps one
// value of each key), or because a new watcher's read of the bucket delivers only each key's newest
// value, is no change's previous entry.
//
// changed runs outside the registry's lock, on the goroutine that made the change: the watcher's,
// the expiry timer's, or a caller's of Put, Delete, Refresh or PruneLapsed. Calls can therefore run
// concurrently and out of their order (Change.Order), so a caller that acts on the session's current state reads
// it (Get) rather than trusting the order of its calls, and changed must not block. stop
// unregisters it.
func (r *SessionRegistry) OnChange(changed func(Change)) (stop func()) {
	return addHook(r, &r.onChange, changed)
}

func (r *SessionRegistry) OnLapse(lapsed func(sessionID string)) (stop func()) {
	return addHook(r, &r.onLapse, lapsed)
}

func (r *SessionRegistry) OnDelete(deleted func(sessionID string)) (stop func()) {
	return addHook(r, &r.onDelete, deleted)
}

func addHook[F any](r *SessionRegistry, hooks *map[uint64]F, f F) (stop func()) {
	r.changeMu.Lock()
	defer r.changeMu.Unlock()
	if *hooks == nil {
		*hooks = map[uint64]F{}
	}
	r.nextChange++
	id := r.nextChange
	(*hooks)[id] = f
	return func() {
		r.changeMu.Lock()
		delete(*hooks, id)
		r.changeMu.Unlock()
	}
}

func (r *SessionRegistry) PruneLapsed() {
	r.mu.Lock()
	defer r.unlockAndNotify()
	if !r.following() {
		return
	}
	now := r.now()
	for sessionID, cs := range r.cache.All() {
		if !cs.expired(now) {
			continue
		}
		r.scheduleLocked(sessionID, expireLastSeen, r.retireLocked(sessionID, cs, now))
		r.cache.Remove(sessionID)
		r.lapsedLocked(Change{SessionID: sessionID, Previous: &cs.entry})
	}
}

func callHooks[T any](r *SessionRegistry, hooks *map[uint64]func(T), events []T) {
	if len(events) == 0 {
		return
	}
	r.changeMu.Lock()
	if len(*hooks) == 0 {
		r.changeMu.Unlock()
		return
	}
	callbacks := make([]func(T), 0, len(*hooks))
	for _, f := range *hooks {
		callbacks = append(callbacks, f)
	}
	r.changeMu.Unlock()
	for _, event := range events {
		for _, f := range callbacks {
			f(event)
		}
	}
}

func (r *SessionRegistry) changedLocked(change Change) {
	r.changes++
	change.Order = r.changes
	r.changed = append(r.changed, change)
}

func (r *SessionRegistry) lapsedLocked(change Change) {
	r.lapsed = append(r.lapsed, change.SessionID)
	r.changedLocked(change)
}

func (r *SessionRegistry) unlockAndNotify() {
	changed, lapsed, deleted := r.changed, r.lapsed, r.deleted
	r.changed, r.lapsed, r.deleted = nil, nil, nil
	r.mu.Unlock()
	callHooks(r, &r.onLapse, lapsed)
	callHooks(r, &r.onDelete, deleted)
	callHooks(r, &r.onChange, changed)
}

func OpenSessionRegistry(ctx context.Context, conn *nats.Conn, options ...SessionRegistryOption) (*SessionRegistry, error) {
	opts := sessionRegistryOpts{replicas: 1, ttl: BucketMaxAge, liveWindow: LiveWindow, goneHorizon: GoneHorizon, lastSeenRetention: LastSeenMemory, requestWait: sessionBucketRequestWait, now: time.Now}
	for _, o := range options {
		o(&opts)
	}
	js, err := bus.JetStreamOn(conn, nats.MaxWait(opts.requestWait))
	if err != nil {
		return nil, err
	}
	kv, err := bus.EnsureKeyValue(ctx, conn, js, &nats.KeyValueConfig{
		Bucket:   bus.SessionBucket,
		TTL:      opts.ttl,
		Replicas: opts.replicas,
		Storage:  nats.FileStorage,
	})
	if err != nil {
		return nil, err
	}
	kv = opts.bucketWrap.Apply(kv)
	if _, err := bus.SetKeyValueMaxAge(ctx, conn, js, bus.SessionBucket, opts.maxAge); err != nil {
		return nil, err
	}
	ttl := opts.ttl
	status, statusErr := kv.Status()
	eventline.APIError("OpenSessionRegistry", "STREAM.INFO", statusErr)
	if statusErr == nil {
		if bucketTTL := status.TTL(); bucketTTL > 0 {
			ttl = bucketTTL
		}
	}
	r := &SessionRegistry{
		now:               opts.now,
		clock:             opts.clock,
		liveWindow:        opts.liveWindow,
		goneHorizon:       opts.goneHorizon,
		lastSeenRetention: opts.lastSeenRetention,
		conn:              conn,
		js:                js,
		maxAge:            opts.maxAge,
		ttl:               ttl,
		lastSeen:          map[string]lastSeenSession{},
		log:               opts.log,
		unreadable:        opts.unreadable,
		guard:             opts.guard,
	}
	r.subjectGuard(kv).RegisterUnreadableSeries(SessionRegistryUnreadableSeries()...)
	r.cache = newSessionCopy(r)
	watchOptions := []kvwatch.Option{kvwatch.WithLogger(opts.log), kvwatch.WithRequestWait(opts.requestWait)}
	if opts.scanIdle > 0 {
		watchOptions = append(watchOptions, kvwatch.WithScanIdleTimeout(opts.scanIdle))
	}
	if opts.rereadDelay > 0 {
		watchOptions = append(watchOptions, kvwatch.WithRereadDelay(opts.rereadDelay))
	}
	if opts.staleBound > 0 {
		watchOptions = append(watchOptions, kvwatch.WithStaleBound(opts.staleBound))
	}
	r.watcher = kvwatch.New("session registry", kv, sessionCache{r}, watchOptions...)
	r.watcher.Start()
	return r, nil
}

func newSessionCopy(r *SessionRegistry) kvwatch.Copy[*cachedSession] {
	return kvwatch.NewCopy(kvwatch.Rows[*cachedSession]{
		Decode: r.decodeLocked, Stored: r.storedLocked, Removed: r.removedLocked, Swept: r.sweptLocked,
	})
}

func (r *SessionRegistry) Ping() error {
	if err := r.watcher.Check(); err != nil {
		return err
	}
	return r.watcher.Err()
}

func (r *SessionRegistry) Rewatch(ctx context.Context, conn *nats.Conn) error {
	return r.watcher.Rewatch(ctx, conn)
}

func (r *SessionRegistry) Servable() error {
	return r.watcher.Servable()
}

func (r *SessionRegistry) NeedsRead() bool {
	return r.watcher.NeedsRead()
}

func (r *SessionRegistry) Disconnected() {
	r.watcher.Disconnected()
}

func (r *SessionRegistry) following() bool {
	return r.watcher == nil || r.watcher.Following()
}

func (r *SessionRegistry) judgedAtLocked(now time.Time) time.Time {
	if r.watcher == nil {
		return now
	}
	since, servable := r.watcher.StaleEpisode()
	if !servable || since.IsZero() || !since.Before(now) {
		return now
	}
	return since
}

func (r *SessionRegistry) logger() *slog.Logger {
	if r.log == nil {
		return slog.Default()
	}
	return r.log
}

type sessionCache struct{ r *SessionRegistry }

func (c sessionCache) BeginRead(read kvwatch.Read) {
	r := c.r
	r.mu.Lock()
	defer r.unlockAndNotify()
	r.cache.BeginRead(read)
	if read.MaxAge > 0 {
		r.ttl = read.MaxAge
	}
}

// Apply takes one record the read delivered (kvwatch.Copy.Delivered), and logs a value it could not
// decode, which evicted the session. A delete or purge marker that removed the entry the copy held
// is reported to OnDelete, unless a delete of this registry's own is in flight for the session
// (beginOwnDeleteLocked), whose marker it can be.
func (c sessionCache) Apply(entry kvwatch.Entry, _ kvwatch.Read) {
	aroundMoveHeard(c.apply)(entry)
}

func (c sessionCache) apply(entry kvwatch.Entry) {
	r := c.r
	r.mu.Lock()
	defer r.unlockAndNotify()
	held := false
	if entry.Op != kvwatch.OpPut {
		_, held = r.cache.Get(entry.Key)
	}
	if err := r.cache.Delivered(entry); err != nil {
		r.logger().Warn("session registry watcher evicted malformed value", slog.String("key", entry.Key), slog.Uint64("revision", entry.Revision), slog.String("error", err.Error()))
	}
	if held && r.ownDeletes[entry.Key] == 0 {
		if _, kept := r.cache.Get(entry.Key); !kept {
			r.deleted = append(r.deleted, entry.Key)
		}
	}
}

func (c sessionCache) CompleteRead(kvwatch.Read) {
	r := c.r
	r.mu.Lock()
	defer r.unlockAndNotify()
	r.followingSince = r.now()
	r.cache.CompleteRead()
}

func (r *SessionRegistry) decodeLocked(entry kvwatch.Entry) (*cachedSession, bool, error) {
	item, err := DecodeEntry(entry.Key, entry.Value)
	if err != nil {
		return nil, false, err
	}
	return &cachedSession{entry: item, expiresAt: r.expiryFor(entry.Created, item.UpdatedAt)}, true, nil
}

func (r *SessionRegistry) expiryFor(created time.Time, updatedAtMillis int64) time.Time {
	if r.ttl <= 0 {
		return time.Time{}
	}
	if !created.IsZero() {
		return created.Add(r.ttl)
	}
	if updatedAtMillis > 0 {
		return time.UnixMilli(updatedAtMillis).Add(r.ttl)
	}
	return r.now().Add(r.ttl)
}

func (r *SessionRegistry) StopWatch() {
	r.watcher.Stop()
}

func (r *SessionRegistry) EndWatch(ctx context.Context) {
	r.watcher.End(ctx)
}

func (r *SessionRegistry) WaitForCacheReady(ctx context.Context) error {
	return r.watcher.WaitReady(ctx)
}

func (r *SessionRegistry) WaitForCompleteRead(ctx context.Context) error {
	return r.watcher.WaitComplete(ctx)
}

// CaughtUp answers whether the registry's copy holds every write that the leader of its bucket had
// stored when it answered this call. It waits for the copy, for bound at most. It answers false while the
// registry's watch is read anew: that scan brings the newest entry of each session alone, so it can pass
// the leader's sequence before it brings a session written again since, whose earlier entry the copy
// still holds.
func (r *SessionRegistry) CaughtUp(ctx context.Context, bound time.Duration) (bool, error) {
	observed, err := r.watcher.Observe(ctx, bound)
	return observed.CaughtUp, err
}

func (r *SessionRegistry) TTL() time.Duration {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.ttl
}

// LastSeenWindow is the time after a session's last registration write during which LastSeenEntry
// reports it from the last-seen bucket (SetLastSeenBucket).
func (r *SessionRegistry) LastSeenWindow() time.Duration {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.ttl + r.retention()
}

func (r *SessionRegistry) SetTTL(ttl time.Duration) {
	r.mu.Lock()
	defer r.mu.Unlock()
	was := r.ttl
	if ttl == was {
		return
	}
	r.ttl = ttl
	for id, cs := range r.cache.All() {
		switch {
		case ttl <= 0:
			cs.expiresAt = time.Time{}
		case cs.expiresAt.IsZero():
			cs.expiresAt = r.expiryFor(time.Time{}, cs.entry.UpdatedAt)
		default:
			cs.expiresAt = cs.expiresAt.Add(ttl - was)
		}
		if !cs.expiresAt.IsZero() {
			r.setExpiryLocked(id, expireLive, cs.expiresAt)
		}
	}
	r.armExpiryLocked()
}

func (r *SessionRegistry) windows() (live, horizon time.Duration) {
	return cmp.Or(r.liveWindow, LiveWindow), cmp.Or(r.goneHorizon, GoneHorizon)
}

func (r *SessionRegistry) stateOf(entry SessionEntry, now time.Time) State {
	live, horizon := r.windows()
	return StateOf(entry, now, live, horizon)
}

func (r *SessionRegistry) Windows() (live, horizon time.Duration) {
	return r.windows()
}

func (r *SessionRegistry) EntryState(entry SessionEntry) State {
	return r.stateOf(entry, r.now())
}

func (r *SessionRegistry) applyMaxAge(ctx context.Context) error {
	if r.js != nil && r.maxAge > 0 {
		written, err := bus.SetKeyValueMaxAge(ctx, r.conn, r.js, bus.SessionBucket, r.maxAge)
		if err != nil {
			return err
		}
		r.adoptMaxAge(written)
		return nil
	}
	kv, _ := r.watcher.Handle()
	status, err := kv.Status()
	eventline.APIError("SessionRegistry.applyMaxAge", "STREAM.INFO", err)
	if err != nil {
		return fmt.Errorf("read the %s bucket's maximum age: %w", bus.SessionBucket, err)
	}
	r.adoptMaxAge(status.TTL())
	return nil
}

func (r *SessionRegistry) adoptMaxAge(age time.Duration) {
	if age > 0 && age != r.TTL() {
		r.SetTTL(age)
	}
}

func (r *SessionRegistry) retention() time.Duration {
	return max(r.lastSeenRetention, r.ttl)
}

func (r *SessionRegistry) CacheReady() bool {
	return r.watcher.Ready()
}

func (r *SessionRegistry) CacheSize() int {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.cache.Len()
}

func (r *SessionRegistry) LiveCount(include ...ListOption) int {
	opts := listOptions(include)
	now := r.now()
	r.mu.RLock()
	defer r.mu.RUnlock()
	at := r.judgedForLocked(opts, now)
	live := 0
	for _, cs := range r.cache.All() {
		if r.stateOf(cs.entry, at) == Live {
			live++
		}
	}
	return live
}

func (r *SessionRegistry) WatchErr() error {
	return r.watcher.Err()
}

// ReadErr is the cache watcher's report of its reads of the session bucket that have not
// completed, as kvwatch.Watcher.ReadErr counts them, or nil: Ping reads the bucket's stream and
// the terminal error only, so without this a copy whose reads ReadErr counts would ping healthy.
func (r *SessionRegistry) ReadErr() error {
	return r.watcher.ReadErr()
}

func (r *SessionRegistry) Put(sessionID string, entry SessionEntry) error {
	_, err := r.PutWithin(context.Background(), sessionID, entry, nil)
	return err
}

// PutWithin writes entry as sessionID's registration and returns the revision the bucket stored it
// at, or 0 on error. Each bucket call waits no longer than ctx (bus.BoundedOn): an HTTP route passes
// its request's own context. While nats.go reconnects the bucket's connection a call waits for it
// within ctx, and a ctx that ends first fails it as bus.ErrReconnecting with nothing sent, so it
// never lands after this answer. Several live
// processes can hold the same session (shared on-disk state) - a harness can keep a session's
// state on shared disk - and each heartbeats a claim of its own. The route follows whichever wrote
// last: the write stamps the entry with the moment it was made (stampClaim), so StateOf judges
// the latest heartbeat on the registry's live/gone windows, whose defaults are LiveWindow and
// GoneHorizon. It is written by compare-and-set (write), so the registration it ran on is the one
// replaced. A write over no entry at all goes out only through the guard of a write that expects
// its subject empty (bus.CreateIfAbsent, updateEntry), which every writer of an entry shares: a
// value the guard finds is a write lost to another writer, and a subject the stream's leader lists
// but cannot read stores nothing and is the error (bus.ErrUnreadableSubject, counted under the
// writer session_registration, WithSessionUnreadableSubjects). A write the stream refused over a
// subject that then holds no value (bus.ErrWriteUnknown) is made again from the leader's read, as a
// lost one is, and is the error, never ErrWriteConflict, where it is the last attempt's answer. The
// entry written carries the gap mark of the registration it replaces (SessionEntry.RepositoryGap),
// whatever entry's own field says (write), and its told resume point
// (SessionEntry.ToldResumeGap) where entry records none: only a registration whose answer told a
// resume point's gap records one, so every other write, a heartbeat's among them, keeps the point
// its session was told. It also carries the fields this build does not know of a registration
// bound to sessionID (stampClaim), and an earlier start that the registration it replaces promised in
// the same stay (SessionEntry.PromisedStart, SessionEntry.ConsumerStay), marked again. Every other
// field is entry's, so against another listener's write it is last-writer-wins, as it always was.
//
// The entry is written naming sessionID (SessionEntry.SessionID) and stamped with this moment, so
// every reader reads it as sessionID's registration (DecodeEntry). A caller that writes back an
// entry it read keeps that entry's Projects only where the entry names sessionID already: one
// naming no key may be another session's record the server copied under this one, and this write
// would bind its projects to sessionID. A role claim's refresh, which writes back the record it
// reads, writes through PutClearingGap, which keeps that rule. An entry naming no machine is
// refused with ErrEntryUnbound and nothing is written: every reader would read it as no record,
// while this registry's own copy held it until its watcher delivered it (write).
//
// It answers what the write that landed did, and the zero Written with an error. cmd/listener's
// subscribeHandler renews the session's role claims at its UpdatedAt
// (store.Registry.RenewRoleClaims), so a claim's renewal is the very time a role lookup judges
// its holder's registration by. sent is the series the caller counts this write's attempts on, nil
// for none: each compare-and-swap it sends, a refused one and a retry after it included, counted
// as it is sent (write, writeEntryAt).
//
// entry.NarrowedUntil is the mark that this registration's own narrowing wrote, 0 for none
// (NarrowTokenProjectsWithin). The write takes that mark away, and keeps any other the stored
// registration carries, since the registration that wrote it may still run (stampClaim).
//
// Each of checks judges the entry that the write replaces, on every attempt. An entry that one
// refuses in this registry's copy is read from the leader and judged again, and the refusal of the
// leader's entry is the error, with nothing written.
func (r *SessionRegistry) PutWithin(ctx context.Context, sessionID string, entry SessionEntry, sent bus.Sent, checks ...EntryCheck) (Written, error) {
	return r.write(ctx, sessionID, func(cur SessionEntry, found bool, now int64) SessionEntry {
		next := stampClaim(sessionID, cur, found, entry, now)
		if next.ToldResumeGap == nil && found {
			next.ToldResumeGap = cur.ToldResumeGap
		}
		return next
	}, sent, checks)
}

// Written is what a registration's write did. Revision is the revision the entry landed at, and
// UpdatedAt the registration time that the write stamped on it (SessionEntry.UpdatedAt, Unix
// milliseconds). Replaced is the record that the write replaced, nil where the bucket held none
// that decodes: the write is a compare-and-swap on that record, so no other record of the session
// came between the two.
type Written struct {
	Revision  uint64
	UpdatedAt int64
	Replaced  *SessionEntry
}

// PutSettingTold is PutWithin writing entry's told resume point (SessionEntry.ToldResumeGap) as it
// is, none included, where the stored registration still records recorded, compared by value: a
// registration whose earlier write recorded that point as told, and whose answer then tells no gap
// from it, sets back the point that write replaced (cmd/listener's registerPass), so a later
// registration with the point is compared again rather than read as told. Where another write
// since recorded another point, or none, the write keeps the stored one, as that write's answer
// told it.
func (r *SessionRegistry) PutSettingTold(ctx context.Context, sessionID string, entry SessionEntry, recorded *ToldResumePoint, sent bus.Sent, checks ...EntryCheck) (Written, error) {
	return r.write(ctx, sessionID, func(cur SessionEntry, found bool, now int64) SessionEntry {
		next := stampClaim(sessionID, cur, found, entry, now)
		if found && !sameToldPoint(cur.ToldResumeGap, recorded) {
			next.ToldResumeGap = cur.ToldResumeGap
		}
		return next
	}, sent, checks)
}

func sameToldPoint(a, b *ToldResumePoint) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

func (r *SessionRegistry) write(ctx context.Context, sessionID string, merge func(cur SessionEntry, found bool, now int64) SessionEntry, sent bus.Sent, checks []EntryCheck) (Written, error) {
	kv, epoch := r.watcher.Handle()
	cur, revision, found := r.cachedEntry(epoch, sessionID)
	read, fromLeader := !found, false
	var unknown error
	for range entryWriteLosses {
		if read {
			var err error
			if cur, revision, found, err = r.readStored(ctx, kv, epoch, sessionID, fromLeader); err != nil {
				return Written{}, err
			}
		}
		if err := checkEntry(checks, cur, found); err != nil {
			if fromLeader {
				return Written{}, err
			}
			read, fromLeader = true, true
			continue
		}
		entry := merge(cur, found, r.now().UnixMilli())
		entry.SessionID = sessionID
		if entry.MachineID == "" {
			return Written{}, fmt.Errorf("write session %s to the bucket: %w: the entry names no machine", sessionID, ErrEntryUnbound)
		}
		entry.RepositoryGap = ""
		if found {
			entry.RepositoryGap = cur.RepositoryGap
		}
		written, lost, err := r.writeEntryAt(ctx, kv, epoch, sessionID, entry, cur.UpdatedAt, revision, sent)
		if err != nil && !errors.Is(err, bus.ErrWriteUnknown) {
			return Written{}, fmt.Errorf("write session %s to the bucket: %w", sessionID, err)
		}
		if err == nil && !lost {
			r.recordSeen(ctx, kv, sessionID, written)
			answer := Written{Revision: written, UpdatedAt: entry.UpdatedAt}
			if found {
				answer.Replaced = &cur
			}
			return answer, nil
		}
		unknown = err
		read, fromLeader = true, true
	}
	return Written{}, lastWriteRefused(sessionID, unknown)
}

func lastWriteRefused(sessionID string, unknown error) error {
	if unknown != nil {
		return fmt.Errorf("write session %s to the bucket: %w", sessionID, unknown)
	}
	return fmt.Errorf("%w: session %s", ErrWriteConflict, sessionID)
}

func (r *SessionRegistry) cachedEntry(epoch uint64, sessionID string) (SessionEntry, uint64, bool) {
	now := r.now()
	r.mu.RLock()
	defer r.mu.RUnlock()
	cs, ok := r.cache.Get(sessionID)
	if !ok || cs.expired(now) {
		return SessionEntry{}, 0, false
	}
	revision := r.cache.FenceFor(epoch, sessionID)
	if revision == 0 {
		return SessionEntry{}, 0, false
	}
	return cs.entry, revision, true
}

func (r *SessionRegistry) CachedWithRevision(sessionID string) (SessionEntry, uint64, bool) {
	_, epoch := r.watcher.Handle()
	return r.cachedEntry(epoch, sessionID)
}

func (r *SessionRegistry) readStored(ctx context.Context, kv bus.KeyValue, epoch uint64, sessionID string, fromLeader bool) (SessionEntry, uint64, bool, error) {
	read, err := readLatest(ctx, kv, sessionID, fromLeader)
	if errors.Is(err, nats.ErrKeyNotFound) {
		return SessionEntry{}, read.Revision, false, nil
	}
	if err != nil {
		return SessionEntry{}, 0, false, fmt.Errorf("read session %s from the bucket: %w", sessionID, err)
	}
	stored := read.Entry
	revision := stored.Revision()
	r.mu.Lock()
	_, malformed := r.cache.Apply(r.watcher, epoch, kvwatch.LegacyEntry(stored))
	r.unlockAndNotify()
	item, decoded := DecodeEntry(sessionID, stored.Value())
	if malformed == nil && decoded == nil {
		return item, revision, true, nil
	}
	r.logger().Warn("session registry read a malformed value for a registration write",
		slog.String("key", sessionID), slog.Uint64("revision", revision), slog.String("error", cmp.Or(malformed, decoded).Error()))
	return SessionEntry{}, revision, false, nil
}

func readLatest(ctx context.Context, kv bus.KeyValue, sessionID string, fromLeader bool) (bus.LatestEntry, error) {
	read, _, err := bus.BoundedOn(ctx, kv, func() (bus.LatestEntry, error) {
		if fromLeader {
			return kv.GetLatestFromLeader(ctx, sessionID)
		}
		return kv.GetLatest(sessionID)
	})
	return read, err
}

const (
	sessionStream             = "KV_" + bus.SessionBucket
	sessionRegistrationWriter = "session_registration"
	sessionReader             = "session_read"
)

// SessionRegistryUnreadableSeries names the envoy_unreadable_subject_total series of the session
// registry's guarded write and read (WithSessionUnreadableSubjects), which OpenSessionRegistry also
// exports at 0.
func SessionRegistryUnreadableSeries() []bus.UnreadableSeries {
	return []bus.UnreadableSeries{{Stream: sessionStream, Writer: sessionRegistrationWriter}, {Stream: sessionStream, Writer: sessionReader}}
}

type guardRequests interface {
	RequestWithContext(ctx context.Context, subject string, data []byte) (*nats.Msg, error)
}

type leaderRequests struct{ conn *nats.Conn }

func (l leaderRequests) RequestWithContext(ctx context.Context, subject string, data []byte) (*nats.Msg, error) {
	return bus.RequestConfirmedOnConn(ctx, l.conn, subject, data)
}

func subjectGuard(requests guardRequests, unreadable *metrics.Counter, kv bus.KeyValue) bus.JetStreamAPI {
	if requests == nil {
		requests = leaderRequests{conn: kv.Conn()}
	}
	return bus.JetStreamAPI{Requests: requests, Unreadable: unreadable}
}

func (r *SessionRegistry) subjectGuard(kv bus.KeyValue) bus.JetStreamAPI {
	return subjectGuard(r.guard, r.unreadable, kv)
}

func createIfAbsent(ctx context.Context, api bus.JetStreamAPI, kv bus.KeyValue, key, writer string, value []byte) (uint64, error) {
	written, err := bus.CreateIfAbsent(ctx, api, "KV_"+kv.Bucket(), "$KV."+kv.Bucket()+"."+key, writer, func(ctx context.Context, expected uint64) (uint64, error) {
		return kv.UpdateWithin(ctx, key, value, expected)
	})
	if errors.Is(err, bus.ErrSubjectExists) {
		return 0, fmt.Errorf("%w: %w", err, nats.ErrKeyExists)
	}
	return written, err
}

func confirmAbsent(ctx context.Context, api bus.JetStreamAPI, kv bus.KeyValue, key, reader string) error {
	stream, subject := "KV_"+kv.Bucket(), "$KV."+kv.Bucket()+"."+key
	read, err := bus.ReadSubject(ctx, api, stream, subject, reader)
	switch {
	case err != nil:
		return err
	case read.Listed && !read.Marker:
		return fmt.Errorf("bus: stream %s, subject %s holds a value at sequence %d stored after the read that found none: %w", stream, subject, read.Seq, bus.ErrSubjectExists)
	}
	return nil
}

// readIndex makes, of a key that holds a record, the request that confirmAbsent makes of one that
// holds none.
func readIndex(ctx context.Context, api bus.JetStreamAPI, kv bus.KeyValue, key string) error {
	for range 4 {
		_, err := bus.ListSubjects(ctx, api, "KV_"+kv.Bucket(), "$KV."+kv.Bucket()+"."+key)
		if !errors.Is(err, bus.ErrNotFromLeader) && !errors.Is(err, bus.ErrOtherAnswer) {
			return err
		}
	}
	return bus.ErrNoLeaderAnswer
}

type causeUntold struct{ err error }

func (causeUntold) Error() string {
	return "the session's record could not be read from its stream's leader"
}

func (e causeUntold) Unwrap() error { return e.err }

func untold(logger *slog.Logger, sessionID string, err error) error {
	if err == nil || errors.Is(err, nats.ErrKeyNotFound) || errors.Is(err, bus.ErrRefused) {
		return err
	}
	logger.Warn("session read failed for a caller who may not see every session; its answer names no cause",
		slog.String("session_id", sessionID), slog.String("error", err.Error()))
	return causeUntold{err}
}

func (r *SessionRegistry) writeEntryAt(ctx context.Context, kv bus.KeyValue, epoch uint64, sessionID string, entry SessionEntry, priorUpdatedAt int64, revision uint64, sent bus.Sent) (written uint64, lost bool, err error) {
	buf, err := encodeSessionEntry(entry)
	if err != nil {
		return 0, false, err
	}
	written, _, err = r.updateEntry(ctx, kv, epoch, sessionID, entry, buf, revision, sent)
	if err != nil {
		if bus.IsCASConflict(err) {
			return 0, true, nil
		}
		return 0, false, err
	}
	if priorUpdatedAt == 0 {
		eventline.NewSessionStart(sessionID).Write()
	}
	return written, false, nil
}

func (r *SessionRegistry) updateEntry(ctx context.Context, kv bus.KeyValue, epoch uint64, sessionID string, entry SessionEntry, value []byte, revision uint64, sent bus.Sent) (written uint64, answered bool, err error) {
	written, answered, err = bus.BoundedOn(ctx, kv, func() (uint64, error) {
		counting := kv.CountingSends(sent)
		if revision == 0 {
			return createIfAbsent(ctx, r.subjectGuard(counting), counting, sessionID, sessionRegistrationWriter, value)
		}
		return counting.UpdateWithin(ctx, sessionID, value, revision)
	})
	if err != nil {
		return 0, answered, err
	}
	r.mu.Lock()
	r.cache.Put(r.watcher, epoch, sessionID, &cachedSession{entry: entry, expiresAt: r.expiryFor(time.Time{}, entry.UpdatedAt)}, written)
	r.unlockAndNotify()
	return written, true, nil
}

// PutAt is the one write of a registration that changed nothing since the full registration its
// caller keeps: entry, as the caller built it with the gap mark, the told resume point and the
// unknown keys of the entry it wrote carried, stamped with this moment and naming sessionID,
// written as sessionID's registration by one compare-and-swap at revision, the revision that write
// landed at, with no read of the cache or of the bucket, no merge and no second attempt
// (writeEntryAt). An entry naming no machine is refused with ErrEntryUnbound and nothing is
// written, as PutWithin refuses it. written is the revision it lands at, and lost reports a write
// another writer landed first, which leaves the entry as that writer wrote it and is no error: the
// caller registers the session in full. Any other failure is the error, a write whose answer did
// not come among them, which may still land: it is fenced on revision, so it replaces only the
// entry the caller kept. updatedAt is the registration time the write that landed stamped on the
// entry (SessionEntry.UpdatedAt, Unix milliseconds), which the caller renews the session's role
// claims at as PutWithin's caller does, and 0 where the write was lost or failed. sent is the
// series the caller counts the registration on, nil for none: it is counted once for this call, on
// the first send of the write that goes out, and never again in it, so a send again of one no
// stream took is not counted again, while a refused one and one whose answer is lost are still
// counted once (firstSend, writeEntryAt). The write stamps that moment as the credential's too
// (SessionEntry.CredentialAt), as a registration's write does (stampClaim): entry's Projects and
// BrokerToken are the registering token's, and the caller writes no other (cmd/listener's
// registerUnchanged takes the full path for a token whose projects or broker mark differ from the
// registration it kept). With the last-seen bucket (SetLastSeenBucket) a write that landed also
// records the session's last-seen time, as every registration write does (recordSeen): a read back
// of the write, a read of its `seen.` record and that record's write, three bucket calls more per
// heartbeat, four where a copy behind the leader answers the read back, all within
// lastSeenRecordBudget. Without the bucket it sends none.
func (r *SessionRegistry) PutAt(ctx context.Context, sessionID string, entry SessionEntry, revision uint64, sent bus.Sent) (written uint64, updatedAt int64, lost bool, err error) {
	entry.SessionID = sessionID
	if entry.MachineID == "" {
		return 0, 0, false, fmt.Errorf("write session %s to the bucket: %w: the entry names no machine", sessionID, ErrEntryUnbound)
	}
	priorUpdatedAt := entry.UpdatedAt
	entry.UpdatedAt = r.now().UnixMilli()
	entry.CredentialAt = entry.UpdatedAt
	kv, epoch := r.watcher.Handle()
	written, lost, err = r.writeEntryAt(ctx, kv, epoch, sessionID, entry, priorUpdatedAt, revision, countedOnce(sent))
	if err != nil {
		return 0, 0, false, fmt.Errorf("write session %s to the bucket: %w", sessionID, err)
	}
	if lost {
		return written, 0, true, nil
	}
	r.recordSeen(ctx, kv, sessionID, written)
	return written, entry.UpdatedAt, false, nil
}

type firstSend struct {
	sent bus.Sent
	done atomic.Bool
}

func (s *firstSend) Inc(labels ...[2]string) {
	if s.done.CompareAndSwap(false, true) {
		s.sent.Inc(labels...)
	}
}

func countedOnce(sent bus.Sent) bus.Sent {
	if sent == nil {
		return nil
	}
	return &firstSend{sent: sent}
}

type RewriteOutcome int

const (
	RewriteLanded RewriteOutcome = iota + 1
	RewriteRefused
	RewriteAnswerLost
	RewriteEntryGone
	RewriteReadFailed
)

func (r *SessionRegistry) RewriteUnchanged(ctx context.Context, sessionID string, sent bus.Sent) (written uint64, outcome RewriteOutcome, err error) {
	kv, epoch := r.watcher.Handle()
	read, err := readLatest(ctx, kv, sessionID, true)
	switch {
	case errors.Is(err, nats.ErrKeyNotFound):
		return 0, RewriteEntryGone, nil
	case err != nil:
		return 0, RewriteReadFailed, fmt.Errorf("read session %s from the bucket's stream leader to write it back unchanged: %w", sessionID, err)
	}
	value := read.Entry.Value()
	entry, decodeErr := DecodeEntry(sessionID, value)
	if decodeErr != nil {
		return 0, RewriteEntryGone, nil
	}
	written, answered, err := r.updateEntry(ctx, kv, epoch, sessionID, entry, value, read.Revision, sent)
	switch {
	case err == nil:
		return written, RewriteLanded, nil
	case answered && bus.IsCASConflict(err):
		return 0, RewriteRefused, nil
	}
	return 0, RewriteAnswerLost, fmt.Errorf("write session %s back unchanged at revision %d: %w", sessionID, read.Revision, err)
}

func (r *SessionRegistry) rewriteStoredEntry(ctx context.Context, sessionID, what string, missing error, change func(*SessionEntry) bool, sent bus.Sent) (written uint64, err error) {
	kv, epoch := r.watcher.Handle()
	for range entryWriteLosses {
		entry, read, found, err := readEntryFromLeader(ctx, kv, sessionID)
		if err != nil {
			return 0, fmt.Errorf("read session %s to %s: %w", sessionID, what, err)
		}
		if !found {
			return 0, missing
		}
		priorUpdatedAt := entry.UpdatedAt
		if !change(&entry) {
			return 0, nil
		}
		written, lost, err := r.writeEntryAt(ctx, kv, epoch, sessionID, entry, priorUpdatedAt, read.Revision, sent)
		if err != nil {
			return 0, fmt.Errorf("write session %s to %s: %w", sessionID, what, err)
		}
		if !lost {
			return written, nil
		}
	}
	return 0, fmt.Errorf("%w: write session %s to %s", ErrWriteConflict, sessionID, what)
}

// PutClearingGap is a role claim's refresh of sessionID's registration (cmd/listener's
// roleSetHandler): it writes machineID and selfSubscribed, stamps UpdatedAt and writes the port
// out, over the record the one read of each pass finds, so a forged record is cleared and the
// session's own registration is kept. It writes no credential of the claim's: the claim may yet be
// refused, and a refused claim leaves the session's credential as it stood (ClaimCredentialWithin
// writes the credential of a claim that landed). Each pass reads the stream leader
// (readEntryFromLeader), never the cache or a direct get, since neither can tell a RePublish from a
// registration, decides from that read, and writes at that read's revision (writeEntryAt): a write
// the server, or any writer, lands between the read and the write moves the revision, so this write
// loses and the next pass reads and decides again, and no field of a record stored in between
// survives a decision made on the record before it. The record a pass reads decides what it writes:
//   - the session's own writer's record (DecodeEntry binds it and its SessionID is the key): that
//     record with machineID and selfSubscribed written, UpdatedAt stamped and Port
//     written out, and every other field kept - the gap mark, the delivery set (Delivery, Epoch,
//     ConsumerStart, read together so the record never reads as an earlier release's), the client
//     instance, capabilities, display fields, the keys this build does not know, and the
//     credential, recorded as it was (CredentialAt moving with UpdatedAt where it stood there) - so
//     a live session's own registration is never cleared by this write.
//   - a writer's record that names no key, one an earlier build wrote: the same, except its
//     credential, which it writes as none recorded (no projects, no broker-token mark, no
//     CredentialAt), and the keys this build does not know, which it drops: a record naming no key
//     may be another session's record the server copied under this one, so its projects would be
//     bound to sessionID, and nothing says its unknown keys are this session's (a registration
//     carries them only from a record naming its key and a machine, stampClaim).
//   - any other - a RePublish, a copy of another key's record, a record naming another key, a
//     marker, or no message at all: the session's key, machineID, selfSubscribed and UpdatedAt,
//     stamped, and nothing else - no credential recorded, no gap mark - so a forged record is
//     cleared at the sequence it is stored at.
//
// A record whose credential this writes as none recorded is a session whose scope every reader
// holds as unknown until a claim that lands, or the session's next registration, records one.
//
// The entry is rebuilt on every pass, so a pass that reads a forged record after one that read the
// writer's record clears, and never writes the earlier pass's record's fields. Its write is an
// Update at the revision the pass read, never a create (write says why), and with the last-seen
// bucket (SetLastSeenBucket) a write that lands is recorded as the session's last-seen time, as a
// registration's is (recordSeen). Several processes
// can run under one session id and refresh its claims at once, so a call that has lost
// entryWriteLosses writes (writeEntryAt's stop rule) answers ErrWriteConflict, also where another
// call has stored the same change by then: a claim is known by the time that its own refresh
// stamped, and two claims of one time could each record its projects over the other's. The claim
// route answers that 503 with Retry-After, and its client claims again. An empty machineID is
// refused with ErrEntryUnbound. A write whose answer is bus.ErrWriteUnknown counts as one of those
// losses, and is the error in place of ErrWriteConflict where it is the last one's answer.
//
// It answers prior, the record it decided on, as that read found it and so as it stood before this
// write, and own true, where that record is the session's own writer's record naming its key (the
// first case above). Any other record answers the zero entry and false, and so does an error. A
// caller that needs a field of the session's own registration as it stood before the refresh takes it
// from here rather than reading the record again: cmd/listener's roleSetHandler takes the claimant's
// registered client instance id from it.
//
// It answers registration too, the registration the session's record carries once it returns
// (ClaimRegistration): the machine the record names, the admission token the record kept, none for
// a record written bare, and the registration time (SessionEntry.UpdatedAt, Unix milliseconds) the
// pass whose write landed stamped, later than the one it found on the session's own record, so that
// two claims of one millisecond leave two registrations; and the zero registration with an error.
// cmd/listener's roleSetHandler stamps the claim it writes next at that time
// (store.RoleClaimRequest.RegisteredAt says why) and fences the claim's credential and scope writes
// to the registration (ClaimCredentialWithin, KnownSessions.RecordClaimScopeWithin).
//
// Each of checks judges the record that a pass reads before the pass writes over it. The refusal of
// one is the error, with nothing written.
func (r *SessionRegistry) PutClearingGap(ctx context.Context, sessionID, machineID string, selfSubscribed bool, checks ...EntryCheck) (prior SessionEntry, own bool, registration ClaimRegistration, err error) {
	return r.putClearingGap(ctx, sessionID, machineID, false, selfSubscribed, checks)
}

// PutClearingGapKeepingMachine is PutClearingGap for a listener that relays no session
// (cmd/listener's ENVOY_NO_SESSION_CONSUMER_GRANT), but for the machine: a record it keeps (the
// first two cases) keeps the machine it names, and gets machineID only where it names none, so the
// listener that relays the session goes on relaying it.
func (r *SessionRegistry) PutClearingGapKeepingMachine(ctx context.Context, sessionID, machineID string, selfSubscribed bool, checks ...EntryCheck) (prior SessionEntry, own bool, registration ClaimRegistration, err error) {
	return r.putClearingGap(ctx, sessionID, machineID, true, selfSubscribed, checks)
}

func (r *SessionRegistry) putClearingGap(ctx context.Context, sessionID, machineID string, keepMachine, selfSubscribed bool, checks []EntryCheck) (prior SessionEntry, own bool, registration ClaimRegistration, err error) {
	if machineID == "" {
		return SessionEntry{}, false, ClaimRegistration{}, fmt.Errorf("write session %s to the bucket: %w: the entry names no machine", sessionID, ErrEntryUnbound)
	}
	kv, epoch := r.watcher.Handle()
	var unknown error
	for range entryWriteLosses {
		stored, revision, found, err := r.readForClear(ctx, kv, sessionID)
		if err != nil {
			return SessionEntry{}, false, ClaimRegistration{}, fmt.Errorf("read session %s from the bucket's stream leader before writing it: %w", sessionID, err)
		}
		if err := checkEntry(checks, stored, found); err != nil {
			return SessionEntry{}, false, ClaimRegistration{}, err
		}
		// Every record but the two the switch keeps - none at all, a marker, one the server wrote -
		// is written bare: the machine, the self-subscription and the time stamped below, and no
		// credential and no delivery set. Until the session's next heartbeat
		// (contracts.SessionHeartbeat, 90 s) registers it again, its relay stops (cmd/listener's
		// sessionRelays.wanted relays only a record on consumer delivery), and a message sent to it
		// stays on its consumer - or, where a reap took that consumer, in the stream for the one the
		// registration creates at its resume point; the registration writes the full record and the
		// relay delivers the message then (cmd/listener's
		// TestARoleClaimOverAMissingRecordHoldsAMessageUntilTheHeartbeat).
		own = found && stored.SessionID == sessionID
		entry := SessionEntry{SelfSubscribed: selfSubscribed}
		switch {
		case own:
			entry = stored
			entry.SelfSubscribed, entry.Port = selfSubscribed, 0
		case found && stored.SessionID == "":
			entry = stored
			entry.SelfSubscribed, entry.Port, entry.unknown = selfSubscribed, 0, nil
			entry.BrokerToken, entry.CredentialAt, entry.ClaimedAt = false, 0, 0
			entry.SetTokenProjects(TokenProjects{})
		}
		if !keepMachine || entry.MachineID == "" {
			entry.MachineID = machineID
		}
		entry.SessionID = sessionID
		recorded := own && entry.CredentialRecorded()
		entry.UpdatedAt = r.now().UnixMilli()
		if own {
			entry.UpdatedAt = max(entry.UpdatedAt, stored.UpdatedAt+1, stored.ClaimedAt+1)
		}
		if recorded {
			entry.CredentialAt = entry.UpdatedAt
		}
		written, lost, err := r.writeEntryAt(ctx, kv, epoch, sessionID, entry, stored.UpdatedAt, revision, nil)
		if err != nil && !errors.Is(err, bus.ErrWriteUnknown) {
			return SessionEntry{}, false, ClaimRegistration{}, fmt.Errorf("write session %s to the bucket: %w", sessionID, err)
		}
		unknown = err
		if err == nil && !lost {
			r.recordSeen(ctx, kv, sessionID, written)
			if !own {
				return SessionEntry{}, false, claimRegistrationOf(entry), nil
			}
			return stored, true, claimRegistrationOf(entry), nil
		}
	}
	return SessionEntry{}, false, ClaimRegistration{}, lastWriteRefused(sessionID, unknown)
}

func (r *SessionRegistry) readForClear(ctx context.Context, kv bus.KeyValue, sessionID string) (SessionEntry, uint64, bool, error) {
	stored, read, found, err := readEntryFromLeader(ctx, kv, sessionID)
	stored, found, err = r.leaderSeam.afterLeaderRead(sessionID, stored, found, err)
	return stored, read.Revision, found, err
}

type ClaimRegistration struct {
	AdmissionToken string
	UpdatedAt      int64
	MachineID      string
	authority      *claimAuthority
}

type claimAuthority struct {
	principal string
	key       string
	holder    string
	recorded  bool
}

func claimAuthorityOf(record KnownSession) claimAuthority {
	return claimAuthority{principal: record.Principal, key: record.KeyThumbprint, holder: record.keyHolder(), recorded: record.PrincipalRecorded}
}

// WithAuthority keeps the claim's known scope tied to the authority its check read.
func (c ClaimRegistration) WithAuthority(admission Admission) ClaimRegistration {
	authority := claimAuthorityOf(admission.admitted.record)
	c.authority = &authority
	return c
}

// NewAdmissionToken binds a fresh registration token to its principal and recorded key.
func NewAdmissionToken(principal, key string) string {
	var random [16]byte
	rand.Read(random[:])
	nonce := hex.EncodeToString(random[:])
	return "a1:" + nonce + ":" + admissionIdentity(nonce, "principal", principal) + ":" + admissionIdentity(nonce, "key", key)
}

func admissionIdentity(nonce, field, value string) string {
	sum := sha256.Sum256([]byte(nonce + "\x00" + field + "\x00" + value))
	return hex.EncodeToString(sum[:])
}

type admissionIdentities struct{ nonce, principal, key string }

func admissionOf(token string) (admission admissionIdentities, named bool) {
	parts := strings.Split(token, ":")
	if len(parts) != 4 || parts[0] != "a1" {
		return admissionIdentities{}, false
	}
	return admissionIdentities{nonce: parts[1], principal: parts[2], key: parts[3]}, true
}

func (a admissionIdentities) ofPrincipal(principal string) bool {
	return admissionIdentity(a.nonce, "principal", principal) == a.principal
}

func (a admissionIdentities) ofKey(key string) bool {
	return admissionIdentity(a.nonce, "key", key) == a.key
}

func (a admissionIdentities) names(principal, key string) bool {
	return a.ofPrincipal(principal) || key != "" && a.ofKey(key)
}

// EntryOwner is what a session's entry says of who may change the session, to one caller.
type EntryOwner uint8

const (
	// OwnerNone says that no key holds the session yet: a role claim alone wrote the entry, or the
	// session registered without a broker token.
	OwnerNone EntryOwner = iota
	// OwnerUnnamed says that the entry carries an earlier release's admission token, which names
	// nobody.
	OwnerUnnamed
	// OwnerCaller says that the entry's admission token names the caller's principal or its key.
	OwnerCaller
	// OwnerUnkeyed says that the entry's admission token names another principal, and no key.
	OwnerUnkeyed
	// OwnerAnother says that the entry's admission token names another principal and another key.
	OwnerAnother
)

// OwnerFor judges a caller of this principal and key, none for a caller without one, by the entry's
// admission token alone. BrokerToken tells a registration without a broker token from one whose key
// an earlier build left out, and only where the token names no key. A role claim sets that mark too,
// and KeylessAdmission then says that the registration had none.
func (e SessionEntry) OwnerFor(principal, key string) EntryOwner {
	if e.AdmissionToken == "" {
		return OwnerNone
	}
	admission, named := admissionOf(e.AdmissionToken)
	switch {
	case !named:
		return OwnerUnnamed
	case admission.names(principal, key):
		return OwnerCaller
	case admission.ofKey("") && (!e.BrokerToken || e.KeylessAdmission == e.AdmissionToken || admission.ofPrincipal("")):
		return OwnerNone
	case admission.ofKey(""):
		return OwnerUnkeyed
	}
	return OwnerAnother
}

// NamesKey says whether the entry's admission token names this key, whatever principal it names.
// An empty key names nothing.
func (e SessionEntry) NamesKey(key string) bool {
	admission, named := admissionOf(e.AdmissionToken)
	return named && key != "" && admission.ofKey(key)
}

// EntryCheck judges the entry that a write replaces or a deletion removes, and answers the error to
// refuse it with, nil to go on. A session with no entry is not judged.
type EntryCheck func(stored SessionEntry) error

func checkEntry(checks []EntryCheck, stored SessionEntry, found bool) error {
	if !found {
		return nil
	}
	for _, check := range checks {
		if err := check(stored); err != nil {
			return err
		}
	}
	return nil
}

// AuthoritySettled checks whether a bound token names the caller or the checked record.
// Legacy tokens stay unbound and follow the known-record continuity rule.
func (c ClaimRegistration) AuthoritySettled(admission Admission, principal, key string) bool {
	if !strings.HasPrefix(c.AdmissionToken, "a1:") {
		return true
	}
	token, named := admissionOf(c.AdmissionToken)
	if !named {
		return false
	}
	if token.names(principal, key) {
		return true
	}
	record := admission.admitted.record
	return token.ofPrincipal(record.Principal) && token.ofKey(record.KeyThumbprint)
}

func claimRegistrationOf(entry SessionEntry) ClaimRegistration {
	return ClaimRegistration{AdmissionToken: entry.AdmissionToken, UpdatedAt: entry.UpdatedAt, MachineID: entry.MachineID}
}

func (c ClaimRegistration) recordedOn(entry SessionEntry) bool {
	return entry.AdmissionToken == c.AdmissionToken && entry.ClaimedAt == c.UpdatedAt
}

// ClaimedCredential is what became of a role claim's credential on the session's entry.
type ClaimedCredential struct {
	// Recorded says that the entry holds it.
	Recorded bool
	// LaterClaimAt is the refresh time, in Unix milliseconds, of the later claim whose credential the
	// entry holds in its place, 0 for none.
	LaterClaimAt int64
}

// ClaimCredentialWithin records the credential of a role claim that landed on sessionID's entry:
// projects, those its token names, and whether that is a broker token. A broker token that names no
// project leaves the entry's credential as one nothing recorded, as NarrowTokenProjectsWithin does, so
// only a service's claim records a session as one of no project, which every token is shown. It
// writes only while the entry is that of registration, the one the claim's refresh left, and no claim
// that refreshed it later has recorded its own credential there (ClaimedAt), and answers whether the
// entry then holds the claim's credential, and the time of the later claim that kept it out. A later refresh alone takes nothing from it, since the
// claim that made it may be refused. It writes also where the entry holds that credential already,
// and moves NarrowedUntil on: the refresh, which a refused claim makes too, moves only the entry's
// times.
func (r *SessionRegistry) ClaimCredentialWithin(ctx context.Context, sessionID string, registration ClaimRegistration, projects TokenProjects, brokerToken bool) (ClaimedCredential, error) {
	missing := errors.New("the bucket holds no entry of the session")
	var claimed ClaimedCredential
	_, err := r.rewriteStoredEntry(ctx, sessionID, "record the claim's credential", missing, func(entry *SessionEntry) bool {
		claimed = ClaimedCredential{}
		if entry.AdmissionToken != registration.AdmissionToken {
			return false
		}
		if entry.ClaimedAt > registration.UpdatedAt {
			claimed.LaterClaimAt = entry.ClaimedAt
			return false
		}
		claimed.Recorded = true
		entry.ClaimedAt = registration.UpdatedAt
		if brokerToken && !entry.BrokerToken {
			entry.KeylessAdmission = entry.AdmissionToken
		}
		entry.BrokerToken, entry.CredentialAt = brokerToken, entry.UpdatedAt
		entry.SetTokenProjects(projects)
		if brokerToken && len(projects.Named) == 0 {
			entry.CredentialAt = 0
		}
		entry.NarrowedUntil++
		return true
	}, nil)
	if err == missing {
		return ClaimedCredential{}, nil
	}
	if err != nil {
		return ClaimedCredential{}, err
	}
	return claimed, nil
}

// KeptProjects answers what stays of the projects recorded for a session once it registers with a
// token that names named, whether that registration is admitted, refused or fails: those in both.
func KeptProjects(recorded, named []string) []string {
	return slices.DeleteFunc(slices.Clone(recorded), func(project string) bool { return !slices.Contains(named, project) })
}

// EntryCredential is the credential a session's entry records, as one read of the bucket's stream
// leader found it (ReadCredential), and the time the server stored that entry at. The zero value is
// that of a session the bucket holds no writer's record for.
type EntryCredential struct {
	StoredAt time.Time
	found    bool
	entry    SessionEntry
}

func (c EntryCredential) stands(entry SessionEntry) bool {
	return c.found && entry.AdmissionToken == c.entry.AdmissionToken && entry.BrokerToken == c.entry.BrokerToken &&
		entry.TokenProjects().sameCheck(c.entry.TokenProjects()) && entry.NarrowedUntil == c.entry.NarrowedUntil
}

func (c EntryCredential) SameRegistration(entry SessionEntry) bool {
	return entry.AdmissionToken == c.entry.AdmissionToken
}

// AdmissionToken is that of the registration that wrote the entry, none where the zero value stands
// for no entry.
func (c EntryCredential) AdmissionToken() string { return c.entry.AdmissionToken }

// Entry is the whole entry that was read, the zero value where there is none.
func (c EntryCredential) Entry() SessionEntry { return c.entry }

func (r *SessionRegistry) ReadCredential(ctx context.Context, sessionID string) (EntryCredential, error) {
	kv, _ := r.watcher.Handle()
	entry, read, found, err := readEntryFromLeader(ctx, kv, sessionID)
	if err != nil {
		return EntryCredential{}, fmt.Errorf("read the credential of session %s from the bucket's stream leader: %w", sessionID, err)
	}
	if !found {
		return EntryCredential{}, nil
	}
	return EntryCredential{StoredAt: read.Entry.Created(), found: true, entry: entry}, nil
}

// ErrCredentialReplaced says a session's entry records another credential than the one read.
var ErrCredentialReplaced = errors.New("the session's entry records a credential written since it was read")

// Narrowed is what NarrowTokenProjectsWithin wrote: the projects it left the entry, nil where it
// took none out, the mark that the registration's full write is to take away, 0 for none, and the
// revision the entry then has, 0 where nothing was written.
type Narrowed struct {
	Projects []string
	Mark     int64
	Revision uint64
}

// NarrowTokenProjectsWithin narrows what sessionID's entry records of its token's projects to token,
// the token of a registration (cmd/listener's narrowRecorded), so the relay of every listener
// withholds a project that token does not name, or that Dispatch refused it, from the moment its
// session cache holds the write (cmd/listener's privateCheckedWithholds and edgeCheckedWithholds). The entry keeps
// those of its projects that token names, and takes token's refused ones among them and the time of
// token's check, as one value. It never adds a project, and of the other fields it writes the mark
// below and at most the credential: the broker-token mark, the machine, the delivery, the
// registration time and the admission token stand as read, so the session's state and the listener
// that relays it read as before. Where token names none of the entry's projects, it writes the
// credential as one nothing recorded (CredentialAt 0): an entry recorded as a token of no project is
// shown to every token, which neither the token that wrote it nor the registration's may be, while a
// scope nothing recorded is held as a private project's the reader's token does not name, and its
// frames of a private project are given back, not dropped, until a registration, or a role claim
// that lands with a broker token that names a project, records a scope. An entry that names no
// project, a service's, keeps its credential.
//
// Each narrowing that takes a project from those the session receives (TokenProjects.Received)
// marks the entry as one that a registration still changes, for lasts from now on this registry's
// clock (SessionEntry.NarrowedUntil, Narrowing). marks is true where the caller takes a project
// away from its own admission of the session, and then the entry is marked although it loses no
// project itself. The registration's full write takes its mark away (PutWithin), and a mark whose
// registration makes no such write ends by itself. A narrowing that finds the mark of another
// registration replaces it with a later one that no registration takes away, since either can end
// first.
//
// It is fenced to held, the credential the caller read before it judged the registration: it writes
// at the revision of a read of its own (rewriteStoredEntry), and only while the entry that read
// finds, or the read after a write that lost, still carries held's admission token, broker-token
// mark, projects, refused projects, time of the check and NarrowedUntil. Otherwise it writes nothing
// and answers ErrCredentialReplaced. A registration admitted since held was read carries an admission
// token of its own, whatever millisecond it was stamped in, so it keeps the credential it wrote, a
// broader one among them, and so does a role claim's credential recorded since, whose write moved
// NarrowedUntil, one with held's own projects included. A write that keeps the credential - a role
// claim's refresh, the gap mark's - leaves the narrowing to land. An entry the bucket holds no
// writer's record for writes nothing and is no error, and a write every pass of which lost is
// ErrWriteConflict.
func (r *SessionRegistry) NarrowTokenProjectsWithin(ctx context.Context, sessionID string, held EntryCredential, token TokenProjects, lasts time.Duration, marks bool) (narrowed Narrowed, err error) {
	missing := errors.New("the bucket holds no entry of the session")
	replaced := false
	narrowed.Revision, err = r.rewriteStoredEntry(ctx, sessionID, "narrow its credential to a registration's projects", missing, func(entry *SessionEntry) bool {
		narrowed.Projects, narrowed.Mark = nil, 0
		if replaced = !held.stands(*entry); replaced {
			return false
		}
		recorded := entry.TokenProjects()
		left := TokenProjects{Named: KeptProjects(recorded.Named, token.Named), CheckedAt: token.CheckedAt}
		left.Refused = KeptProjects(token.Refused, left.Named)
		rechecks := len(recorded.Named) > 0 && !left.sameCheck(recorded)
		if !rechecks && !marks {
			return false
		}
		narrows := marks
		if rechecks {
			entry.SetTokenProjects(left)
			if len(left.Named) == 0 {
				entry.CredentialAt = 0
			}
			if len(left.Named) < len(recorded.Named) {
				narrowed.Projects = left.Named
			}
			received := recorded.Received()
			narrows = narrows || len(KeptProjects(received, left.Received())) < len(received)
		}
		if !narrows {
			return true
		}
		overlaps := r.Narrowing(*entry)
		entry.NarrowedUntil = max(r.now().Add(lasts).UnixMilli(), entry.NarrowedUntil+1)
		if !overlaps {
			narrowed.Mark = entry.NarrowedUntil
		}
		return true
	}, nil)
	switch {
	case err == missing:
		return Narrowed{}, nil
	case err != nil:
		return Narrowed{}, err
	case replaced:
		return Narrowed{}, ErrCredentialReplaced
	}
	return narrowed, nil
}

// Narrowing reports whether entry's projects are what a registration left of them that may still
// run (SessionEntry.NarrowedUntil), so a frame outside them may yet be the session's to read.
func (r *SessionRegistry) Narrowing(entry SessionEntry) bool {
	return entry.NarrowedUntil > r.now().UnixMilli()
}

func readEntryFromLeader(ctx context.Context, kv bus.KeyValue, sessionID string) (entry SessionEntry, read bus.LatestEntry, found bool, err error) {
	read, err = readLatest(ctx, kv, sessionID, true)
	switch {
	case errors.Is(err, nats.ErrKeyNotFound):
		return SessionEntry{}, read, false, nil
	case err != nil:
		return SessionEntry{}, bus.LatestEntry{}, false, err
	}
	entry, decodeErr := DecodeEntry(sessionID, read.Entry.Value())
	if decodeErr != nil {
		return SessionEntry{}, read, false, nil
	}
	return entry, read, true, nil
}

// ServedElsewhere reports whether the session's program has named another path than the listener's since
// the registration that wrote the entry. An older build copies a mark that it does not know into the entry
// of the next registration, so the mark counts only for the registration that it names.
func (e SessionEntry) ServedElsewhere() bool {
	return e.AdmissionToken != "" && e.ElsewhereAdmission == e.AdmissionToken
}

// MarkServedElsewhere says on sessionID's entry, and so to every listener, that the session's program has
// named another path since the registration of admission. It changes no entry of a later registration.
func (r *SessionRegistry) MarkServedElsewhere(ctx context.Context, sessionID, admission string, sent bus.Sent) error {
	_, err := r.rewriteStoredEntry(ctx, sessionID, "mark that another path serves it", nil, func(entry *SessionEntry) bool {
		if entry.AdmissionToken != admission || entry.ServedElsewhere() {
			return false
		}
		entry.ElsewhereAdmission = admission
		return true
	}, sent)
	return err
}

func (r *SessionRegistry) SetRepositoryGap(ctx context.Context, sessionID, mark string, sent bus.Sent) error {
	missing := fmt.Errorf("mark session %s's repository gap: the bucket holds no entry of it: %w", sessionID, nats.ErrKeyNotFound)
	_, err := r.rewriteStoredEntry(ctx, sessionID, "mark its repository gap", missing, func(entry *SessionEntry) bool {
		if entry.RepositoryGap == mark {
			return false
		}
		entry.RepositoryGap = mark
		return true
	}, sent)
	return err
}

func (r *SessionRegistry) ClearRepositoryGap(ctx context.Context, sessionID, mark string, sent bus.Sent) error {
	_, err := r.rewriteStoredEntry(ctx, sessionID, "clear its repository gap", nil, func(entry *SessionEntry) bool {
		if entry.RepositoryGap != mark {
			return false
		}
		entry.RepositoryGap = ""
		return true
	}, sent)
	return err
}

// RenewWithin stamps sessionID's stored entry with this moment, where owns accepts it, and answers that
// time, 0 where nothing was renewed. Where the entry has a later time already, it keeps it: a role claim
// is told from a later one by the time that its refresh stamped (SessionEntry.ClaimedAt), and the next
// refresh goes on from the time stored here (putClearingGap). With the last-seen bucket
// (SetLastSeenBucket) a renewal that lands also records the session's last-seen time, as a
// registration's write does (recordSeen).
func (r *SessionRegistry) RenewWithin(ctx context.Context, sessionID string, owns func(SessionEntry) bool, sent bus.Sent) (renewedAt int64, err error) {
	renewed, err := r.rewriteStoredEntry(ctx, sessionID, "renew it", nil, func(entry *SessionEntry) bool {
		if !owns(*entry) {
			return false
		}
		recorded := entry.CredentialRecorded()
		renewedAt = max(r.now().UnixMilli(), entry.UpdatedAt)
		entry.UpdatedAt = renewedAt
		if recorded {
			entry.CredentialAt = entry.UpdatedAt
		}
		return true
	}, sent)
	if renewed == 0 {
		return 0, err
	}
	kv, _ := r.watcher.Handle()
	r.recordSeen(ctx, kv, sessionID, renewed)
	return renewedAt, err
}

func (r *SessionRegistry) Get(sessionID string) (SessionEntry, error) {
	now := r.now()
	r.mu.RLock()
	cs, ok := r.cache.Get(sessionID)
	held := ok && !cs.expired(now)
	r.mu.RUnlock()
	if !held {
		return SessionEntry{}, nats.ErrKeyNotFound
	}
	return cs.entry, nil
}

// GetOrdered is Get with the Order of the newest change that this cache recorded, 0 where it
// recorded none. Both come from one read of the cache, so each change of a later Order came after
// the entry that it answers.
func (r *SessionRegistry) GetOrdered(sessionID string) (SessionEntry, uint64, error) {
	now := r.now()
	r.mu.RLock()
	cs, ok := r.cache.Get(sessionID)
	order := r.changes
	r.mu.RUnlock()
	if !ok || cs.expired(now) {
		return SessionEntry{}, order, nats.ErrKeyNotFound
	}
	return cs.entry, order, nil
}

// GetRevision is Get with the revision of the newest record of sessionID this cache took: its
// entry's; or, where it holds no entry, the delete or purge marker's that removed the entry, or the
// removed row's own where the cache removed it at its deadline; and 0 where the cache retains no
// revision, or its read of a recreated bucket has not begun yet (kvwatch.Copy.FenceFor). The entry and the
// revision come from one read of the cache, so a caller that judged the entry compares the revision
// of the very entry it judged: cmd/listener's relay loop holds a session's answered gap mark to the
// entry a pass rejected by it.
func (r *SessionRegistry) GetRevision(sessionID string) (SessionEntry, uint64, error) {
	now := r.now()
	r.mu.RLock()
	var epoch uint64
	if r.watcher != nil {
		epoch = r.watcher.Epoch()
	}
	cs, ok := r.cache.Get(sessionID)
	revision := r.cache.FenceFor(epoch, sessionID)
	held := ok && !cs.expired(now)
	r.mu.RUnlock()
	if !held {
		return SessionEntry{}, revision, nats.ErrKeyNotFound
	}
	return cs.entry, revision, nil
}

func (r *SessionRegistry) Lookup(sessionID string) (SessionEntry, State) {
	now := r.now()
	r.mu.RLock()
	cs, ok := r.cache.Get(sessionID)
	r.mu.RUnlock()
	if !ok {
		return SessionEntry{}, Gone
	}
	return cs.entry, r.stateOf(cs.entry, now)
}

func (r *SessionRegistry) Refresh(ctx context.Context, sessionID string) (SessionEntry, error) {
	kv, epoch := r.watcher.Handle()
	got, answered, err := bus.BoundedOn(ctx, kv, func() (nats.KeyValueEntry, error) { return kv.Get(sessionID) })
	eventline.APIError("SessionRegistry.Refresh", "DIRECT.GET", err)
	if !answered {
		return SessionEntry{}, fmt.Errorf("read session %s from the bucket: %w", sessionID, err)
	}
	return r.applyRead(sessionID, epoch, got, err)
}

// RefreshConfirmed is Refresh for a caller that acts on an absence. Any server of the stream answers
// Refresh's direct get, so where it finds no entry the session is missing (nats.ErrKeyNotFound) only
// if the stream's leader holds none. An entry that shown refuses is read as RefreshFromLeaderFor reads
// it; a nil shown refuses none.
func (r *SessionRegistry) RefreshConfirmed(ctx context.Context, sessionID string, shown func(SessionEntry) bool) (SessionEntry, error) {
	entry, err := r.Refresh(ctx, sessionID)
	if errors.Is(err, nats.ErrKeyNotFound) || err == nil && shown != nil && !shown(entry) {
		return r.RefreshFromLeaderFor(ctx, sessionID, shown)
	}
	return entry, err
}

func (r *SessionRegistry) RefreshFromLeader(ctx context.Context, sessionID string) (SessionEntry, error) {
	entry, _, err := r.refreshFromLeader(ctx, sessionID, nil)
	return entry, err
}

// RefreshNewestFromLeader is RefreshFromLeader that also reports absent: the key's newest message
// on the bucket's stream, which its read takes from the stream's leader
// (bus.KeyValue.NewestFromLeader), is none at all, neither a record nor a delete or purge marker
// nor a put the server wrote, and the leader's index lists none either (confirmAbsent). A record the
// bucket's maximum age drops leaves its key so, while a
// delete or a purge leaves its marker there until that age; that state of the bucket is the one
// thing that tells a session whose record lapsed from one a stop or the reaper ended, whatever any
// listener's copy heard. A marker is answered not found, as RefreshFromLeader answers it. A record that
// the registry's watch left out because the leader cannot read it (kvwatch.Watcher.Unread) is
// bus.ErrUnreadableSubject and not absent, for as long as the leader lists it.
func (r *SessionRegistry) RefreshNewestFromLeader(ctx context.Context, sessionID string) (entry SessionEntry, absent bool, err error) {
	return r.refreshFromLeader(ctx, sessionID, nil)
}

// RefreshFromLeaderFor is RefreshFromLeader for a caller who may not see every session: shown says
// which entries he may see. The leader gets the same two requests for a session he may not see and
// for one with no entry, so that they do not tell him which it is. An entry stored between the two is
// read again and judged as any other. The error names no subject, sequence or cause: the log does. A nil
// shown refuses none, and then the error is RefreshFromLeader's.
func (r *SessionRegistry) RefreshFromLeaderFor(ctx context.Context, sessionID string, shown func(SessionEntry) bool) (SessionEntry, error) {
	entry, _, err := r.refreshFromLeader(ctx, sessionID, shown)
	if errors.Is(err, bus.ErrSubjectExists) {
		entry, _, err = r.refreshFromLeader(ctx, sessionID, shown)
	}
	if shown == nil {
		return entry, err
	}
	return entry, untold(r.logger(), sessionID, err)
}

func (r *SessionRegistry) refreshFromLeader(ctx context.Context, sessionID string, shown func(SessionEntry) bool) (entry SessionEntry, absent bool, err error) {
	kv, epoch := r.watcher.Handle()
	got, answered, err := bus.BoundedOn(ctx, kv, func() (nats.KeyValueEntry, error) { return r.newestFromLeader(ctx, kv, sessionID, shown != nil) })
	if !answered {
		return SessionEntry{}, false, fmt.Errorf("read session %s from the bucket: %w", sessionID, err)
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return SessionEntry{}, false, fmt.Errorf("read session %s from the bucket: %w", sessionID, err)
	}
	absent = errors.Is(err, nats.ErrKeyNotFound)
	if err == nil && got.Operation() != nats.KeyValuePut {
		got, err = nil, nats.ErrKeyNotFound
	}
	entry, err = r.applyRead(sessionID, epoch, got, err)
	if got == nil || shown == nil || err == nil && shown(entry) {
		return entry, absent, err
	}
	if indexErr := readIndex(ctx, r.subjectGuard(kv), kv, sessionID); indexErr != nil {
		return SessionEntry{}, false, fmt.Errorf("read session %s from the bucket: %w", sessionID, indexErr)
	}
	return entry, absent, err
}

// newestFromLeader is the key's newest message, a marker or a put the server wrote among them. With
// indexMarker it makes, for a message that holds no record, the request that confirmAbsent makes of a
// key that holds none.
func (r *SessionRegistry) newestFromLeader(ctx context.Context, kv bus.KeyValue, sessionID string, indexMarker bool) (nats.KeyValueEntry, error) {
	newest, err := kv.NewestFromLeader(ctx, sessionID)
	switch {
	case errors.Is(err, nats.ErrKeyNotFound):
		if slices.Contains(r.watcher.Unread(), sessionID) {
			return kv.GetListedFromLeader(ctx, sessionID)
		}
		if absentErr := confirmAbsent(ctx, r.subjectGuard(kv), kv, sessionID, sessionReader); absentErr != nil {
			return nil, fmt.Errorf("read session %s from the bucket: %w", sessionID, absentErr)
		}
		return nil, err
	case err != nil:
		return nil, err
	case indexMarker && newest.Operation() != nats.KeyValuePut:
		if indexErr := readIndex(ctx, r.subjectGuard(kv), kv, sessionID); indexErr != nil {
			return nil, fmt.Errorf("read session %s from the bucket: %w", sessionID, indexErr)
		}
	}
	return newest, nil
}

func (r *SessionRegistry) StoredByWriter(ctx context.Context, sessionID string) (SessionEntry, bool, error) {
	return r.leaderSeam.aroundStoredByWriter(sessionID, r.readStoredByWriter)(ctx, sessionID)
}

// ReadEntry reads sessionID's entry from the leader of the bucket's stream, and answers false where
// the bucket holds no writer's record of it. It answers a read that the bus client refuses as an
// error, where StoredByWriter answers it as no entry, so that a caller which judges by the entry never
// takes one that it could not read for none.
func (r *SessionRegistry) ReadEntry(ctx context.Context, sessionID string) (SessionEntry, bool, error) {
	kv, _ := r.watcher.Handle()
	entry, _, found, err := r.readForClear(ctx, kv, sessionID)
	if err != nil {
		return SessionEntry{}, false, fmt.Errorf("read session %s from the bucket's stream leader: %w", sessionID, err)
	}
	return entry, found, nil
}

type storedByWriterRead func(ctx context.Context, sessionID string) (SessionEntry, bool, error)

func (r *SessionRegistry) readStoredByWriter(ctx context.Context, sessionID string) (SessionEntry, bool, error) {
	kv, _ := r.watcher.Handle()
	entry, _, found, err := readEntryFromLeader(ctx, kv, sessionID)
	switch {
	case errors.Is(err, bus.ErrRefused):
		return SessionEntry{}, false, nil
	case err != nil:
		return SessionEntry{}, false, fmt.Errorf("read session %s from the bucket's stream leader: %w", sessionID, err)
	}
	return entry, found, nil
}

func (r *SessionRegistry) applyRead(sessionID string, epoch uint64, got nats.KeyValueEntry, err error) (SessionEntry, error) {
	if errors.Is(err, bus.ErrRefused) {
		return SessionEntry{}, fmt.Errorf("%w: %w", nats.ErrKeyNotFound, err)
	}
	if err != nil {
		return SessionEntry{}, err
	}
	entry := kvwatch.LegacyEntry(got)
	now := r.now()
	r.mu.Lock()
	outcome, malformed := r.cache.Apply(r.watcher, epoch, entry)
	if outcome != kvwatch.Applied {
		answer, err := r.uncachedLocked(entry, now)
		r.unlockAndNotify()
		return answer, err
	}
	if malformed != nil {
		r.logger().Warn("session registry watcher evicted malformed value", slog.String("key", entry.Key), slog.Uint64("revision", entry.Revision), slog.String("error", malformed.Error()))
	}
	r.unlockAndNotify()
	return r.Get(sessionID)
}

func (r *SessionRegistry) uncachedLocked(entry kvwatch.Entry, now time.Time) (SessionEntry, error) {
	if entry.Op != kvwatch.OpPut {
		return SessionEntry{}, nats.ErrKeyNotFound
	}
	cs, _, err := r.decodeLocked(entry)
	if err != nil || cs.expired(now) {
		return SessionEntry{}, nats.ErrKeyNotFound
	}
	return cs.entry, nil
}

func (r *SessionRegistry) goneIDsLocked(now time.Time) []string {
	ids := make([]string, 0, len(r.lastSeen))
	for id := range r.lastSeen {
		if _, cached := r.cache.Get(id); !cached && r.lastSeenLocked(id, now).UpdatedAt != 0 {
			ids = append(ids, id)
		}
	}
	for id, cs := range r.cache.All() {
		if r.stateOf(cs.entry, now) == Gone || r.lastSeenLocked(id, now).UpdatedAt != 0 {
			ids = append(ids, id)
		}
	}
	slices.Sort(ids)
	return ids
}

func (r *SessionRegistry) goneLocked(ids []string, opts listOpts, now, at time.Time) []ListEntry {
	gone := make([]ListEntry, 0, len(ids))
	for _, id := range ids {
		row := ListEntry{SessionID: id, State: Gone}
		if cs, cached := r.cache.Get(id); cached {
			if r.stateOf(cs.entry, now) != Gone || opts.includes(r.stateOf(cs.entry, at)) {
				continue
			}
			row.SessionEntry = cs.entry
		}
		gone = append(gone, row)
	}
	return gone
}

func (r *SessionRegistry) lastSeenLocked(sessionID string, now time.Time) SessionEntry {
	if cs, ok := r.cache.Get(sessionID); ok {
		if !cs.expired(now) {
			return SessionEntry{}
		}
		if !r.following() {
			return cs.entry
		}
		if seen, ok := r.lastSeenRecord(cs.entry, r.departedLocked(cs, now)); ok && !seen.expired(now) {
			return seen.entry
		}
	}
	seen, ok := r.lastSeen[sessionID]
	if !ok || seen.expired(now) {
		return SessionEntry{}
	}
	return seen.entry
}

type ListEntry struct {
	SessionID string `json:"session_id"`
	SessionEntry
	State State `json:"state"`
}

type ListOption func(*listOpts)

type listOpts struct {
	unresponsive, atStaleEpisodeStart bool
	gone                              *[]ListEntry
}

func IncludeUnresponsive() ListOption {
	return func(o *listOpts) { o.unresponsive = true }
}

func AtStaleEpisodeStart() ListOption {
	return func(o *listOpts) { o.atStaleEpisodeStart = true }
}

// WithGone fills gone, from the look that answers the list's rows, with the sessions that read Gone:
// of List each one that the registry still knows of, of ListByIDs each id asked for, one it knows
// nothing of included. A session that registers during the request is so in one of the two.
func WithGone(gone *[]ListEntry) ListOption {
	return func(o *listOpts) { o.gone = gone }
}

func (r *SessionRegistry) List(include ...ListOption) ([]ListEntry, error) {
	opts := listOptions(include)
	now := r.now()
	r.mu.RLock()
	at := r.judgedForLocked(opts, now)
	entries := make([]ListEntry, 0, r.cache.Len())
	for key, cs := range r.cache.All() {
		state := r.stateOf(cs.entry, at)
		if !opts.includes(state) {
			continue
		}
		entries = append(entries, ListEntry{SessionID: key, SessionEntry: cs.entry, State: state})
	}
	if opts.gone != nil {
		*opts.gone = r.goneLocked(r.goneIDsLocked(now), opts, now, at)
	}
	r.mu.RUnlock()
	sortListEntries(entries)
	return entries, nil
}

func (r *SessionRegistry) ListByIDs(ids []string, include ...ListOption) ([]ListEntry, error) {
	opts := listOptions(include)
	now := r.now()
	entries := make([]ListEntry, 0, len(ids))
	r.mu.RLock()
	at := r.judgedForLocked(opts, now)
	for _, id := range ids {
		cs, ok := r.cache.Get(id)
		if !ok {
			continue
		}
		state := r.stateOf(cs.entry, at)
		if !opts.includes(state) {
			continue
		}
		entries = append(entries, ListEntry{SessionID: id, SessionEntry: cs.entry, State: state})
	}
	if opts.gone != nil {
		*opts.gone = r.goneLocked(ids, opts, now, at)
	}
	r.mu.RUnlock()
	sortListEntries(entries)
	return entries, nil
}

func (r *SessionRegistry) judgedForLocked(opts listOpts, now time.Time) time.Time {
	if opts.atStaleEpisodeStart {
		return r.judgedAtLocked(now)
	}
	return now
}

func listOptions(include []ListOption) listOpts {
	var opts listOpts
	for _, option := range include {
		option(&opts)
	}
	return opts
}

func (opts listOpts) includes(state State) bool {
	return state != Gone && (state != Unresponsive || opts.unresponsive)
}

func sortListEntries(entries []ListEntry) {
	slices.SortFunc(entries, func(a, b ListEntry) int { return cmp.Compare(a.SessionID, b.SessionID) })
}

func (r *SessionRegistry) storedLocked(sessionID string, stored, previous *cachedSession, replaced bool) {
	delete(r.lastSeen, sessionID)
	r.scheduleLocked(sessionID, expireLive, stored.expiresAt)
	change := Change{SessionID: sessionID, Entry: &stored.entry}
	if replaced {
		change.Previous = &previous.entry
	}
	r.changedLocked(change)
}

func (r *SessionRegistry) removedLocked(sessionID string, removed *cachedSession) {
	r.scheduleLocked(sessionID, expireLastSeen, r.retireLocked(sessionID, removed, r.now()))
	r.changedLocked(Change{SessionID: sessionID, Previous: &removed.entry})
}

func (r *SessionRegistry) sweptLocked(sessionID string, removed *cachedSession) {
	r.removedLocked(sessionID, removed)
	r.lapsed = append(r.lapsed, sessionID)
}

func (r *SessionRegistry) retireLocked(sessionID string, row *cachedSession, now time.Time) time.Time {
	left := r.departedLocked(row, now)
	r.retainLastSeenLocked(sessionID, row.entry, left)
	return left.Add(r.retention())
}

func (r *SessionRegistry) departedLocked(row *cachedSession, now time.Time) time.Time {
	if !row.expired(now) {
		return now
	}
	if row.expiresAt.Before(r.followingSince) {
		return r.followingSince
	}
	return row.expiresAt
}

func (r *SessionRegistry) retainLastSeenLocked(sessionID string, entry SessionEntry, left time.Time) {
	seen, ok := r.lastSeenRecord(entry, left)
	if !ok {
		return
	}
	if r.lastSeen == nil {
		r.lastSeen = map[string]lastSeenSession{}
	}
	r.lastSeen[sessionID] = seen
}

func (r *SessionRegistry) lastSeenRecord(entry SessionEntry, left time.Time) (lastSeenSession, bool) {
	if r.ttl <= 0 || entry.UpdatedAt <= 0 {
		return lastSeenSession{}, false
	}
	return lastSeenSession{entry: entry, expiresAt: left.Add(r.retention())}, true
}
