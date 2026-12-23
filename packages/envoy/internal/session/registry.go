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
	"github.com/sjawhar/envoy/internal/bus"
	envoyclock "github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/listenerwire"
)

const entryWriteLosses = 32

var ErrWriteConflict = errors.New("the session registration changed under every write attempt")

var ErrEntryUnbound = errors.New("the session record is not the registration of its key")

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
	WrittenAt      int64      `json:"written_at,omitempty"`
	Host           string     `json:"host,omitempty"`
	MachineLabel   string     `json:"machine_label,omitempty"`
	TmuxPlace      *TmuxPlace `json:"tmux_place,omitempty"`
	Delivery       string     `json:"delivery,omitempty"`
	Epoch          string     `json:"epoch,omitempty"`
	// ConsumerStart is the stream sequence the session's consumer starts at, as the registration
	// that wrote this entry read it (bus.SessionConsumers.Ensure). Every stored message at or after
	// it is the consumer's to deliver. One below it is in no consumer, and the topic fan-out
	// counts it as a delivery that failed (fanoutDelivery in cmd/listener/delivery.go; Resolve,
	// ConsumerHoldsStored). A message on the session's own agent subject is not judged by this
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
	ConsumerStart    uint64   `json:"consumer_start,omitempty"`
	Plugin           string   `json:"plugin,omitempty"`
	PluginVersion    string   `json:"plugin_version,omitempty"`
	ClientInstanceID string   `json:"client_instance_id,omitempty"`
	Projects         []string `json:"projects"`
	BrokerToken      bool     `json:"broker_token,omitempty"`
	CredentialAt     int64    `json:"credential_at,omitempty"`
	RepositoryGap    string   `json:"repository_gap,omitempty"`

	unknown map[string]json.RawMessage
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

type TmuxPlace = listenerwire.TmuxPlace

const DeliveryConsumer = "consumer"

// ConsumerHoldsStored reports whether the session's own consumer holds the stored message of stream
// sequence storedSeq, so no delivery path owes it anything: a session on consumer delivery is held
// every message at or after the sequence its consumer starts at (ConsumerStart). A stored message
// below that start is in no consumer, and the topic fan-out counts it as a delivery that failed
// (fanoutDelivery in cmd/listener/delivery.go). For a message on the session's own agent subject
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
	bucketWrap        func(bus.KeyValue) bus.KeyValue
}

func WithSessionReplicas(n int) SessionRegistryOption {
	return func(o *sessionRegistryOpts) { o.replicas = n }
}

func WithSessionBucketWrap(wrap func(bus.KeyValue) bus.KeyValue) SessionRegistryOption {
	return func(o *sessionRegistryOpts) { o.bucketWrap = wrap }
}

const BucketMaxAge = bus.SessionBucketMaxAge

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
	lastSeen  int64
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

	expiries       expiryHeap
	expiryIndex    map[expiryKey]*expiryItem
	expiryTimer    envoyclock.Timer
	expiryArmedFor time.Time

	watcher *kvwatch.Watcher

	log *slog.Logger

	changeMu   sync.Mutex
	onChange   map[uint64]func(sessionID string)
	onLapse    map[uint64]func(sessionID string)
	onDelete   map[uint64]func(sessionID string)
	nextChange uint64

	changed    []string
	lapsed     []string
	deleted    []string
	ownDeletes map[string]int

	leaderSeam storedByWriterSeam
}

func (r *SessionRegistry) OnChange(changed func(sessionID string)) (stop func()) {
	return r.register(&r.onChange, changed)
}

func (r *SessionRegistry) OnLapse(lapsed func(sessionID string)) (stop func()) {
	return r.register(&r.onLapse, lapsed)
}

func (r *SessionRegistry) OnDelete(deleted func(sessionID string)) (stop func()) {
	return r.register(&r.onDelete, deleted)
}

func (r *SessionRegistry) register(hooks *map[uint64]func(string), f func(sessionID string)) (stop func()) {
	r.changeMu.Lock()
	defer r.changeMu.Unlock()
	if *hooks == nil {
		*hooks = map[uint64]func(string){}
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
		r.lapsedLocked(sessionID)
	}
}

func (r *SessionRegistry) notify(hooks *map[uint64]func(string), sessionIDs []string) {
	if len(sessionIDs) == 0 {
		return
	}
	r.changeMu.Lock()
	if len(*hooks) == 0 {
		r.changeMu.Unlock()
		return
	}
	callbacks := make([]func(string), 0, len(*hooks))
	for _, f := range *hooks {
		callbacks = append(callbacks, f)
	}
	r.changeMu.Unlock()
	for _, sessionID := range sessionIDs {
		for _, f := range callbacks {
			f(sessionID)
		}
	}
}

func (r *SessionRegistry) changedLocked(sessionID string) {
	r.changed = append(r.changed, sessionID)
}

func (r *SessionRegistry) lapsedLocked(sessionID string) {
	r.lapsed = append(r.lapsed, sessionID)
	r.changedLocked(sessionID)
}

func (r *SessionRegistry) unlockAndNotify() {
	changed, lapsed, deleted := r.changed, r.lapsed, r.deleted
	r.changed, r.lapsed, r.deleted = nil, nil, nil
	r.mu.Unlock()
	r.notify(&r.onLapse, lapsed)
	r.notify(&r.onDelete, deleted)
	r.notify(&r.onChange, changed)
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
	if opts.bucketWrap != nil {
		kv = opts.bucketWrap(kv)
	}
	if _, err := bus.SetKeyValueMaxAge(ctx, conn, js, bus.SessionBucket, opts.maxAge); err != nil {
		return nil, err
	}
	ttl := opts.ttl
	if status, statusErr := kv.Status(); statusErr == nil {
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
	}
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

func (c sessionCache) Apply(entry kvwatch.Entry, _ kvwatch.Read) {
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

func (r *SessionRegistry) TTL() time.Duration {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.ttl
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

func (r *SessionRegistry) Put(sessionID string, entry SessionEntry) error {
	_, _, err := r.PutWithin(context.Background(), sessionID, entry, nil)
	return err
}

func (r *SessionRegistry) PutWithin(ctx context.Context, sessionID string, entry SessionEntry, sent bus.Sent) (revision uint64, updatedAt int64, err error) {
	return r.write(ctx, sessionID, func(cur SessionEntry, found bool, now int64) SessionEntry {
		return stampClaim(sessionID, cur, found, entry, now)
	}, sent)
}

func (r *SessionRegistry) write(ctx context.Context, sessionID string, merge func(cur SessionEntry, found bool, now int64) SessionEntry, sent bus.Sent) (uint64, int64, error) {
	kv, epoch := r.watcher.Handle()
	cur, revision, found := r.cachedEntry(epoch, sessionID)
	read, fromLeader := !found, false
	for range entryWriteLosses {
		if read {
			var err error
			if cur, revision, found, err = r.readStored(ctx, kv, epoch, sessionID, fromLeader); err != nil {
				return 0, 0, err
			}
		}
		entry := merge(cur, found, r.now().UnixMilli())
		entry.SessionID = sessionID
		if entry.MachineID == "" {
			return 0, 0, fmt.Errorf("write session %s to the bucket: %w: the entry names no machine", sessionID, ErrEntryUnbound)
		}
		entry.RepositoryGap = ""
		if found {
			entry.RepositoryGap = cur.RepositoryGap
		}
		written, lost, err := r.writeEntryAt(ctx, kv, epoch, sessionID, entry, cur.UpdatedAt, cur.WrittenAt, revision, sent)
		if err != nil {
			return 0, 0, fmt.Errorf("write session %s to the bucket: %w", sessionID, err)
		}
		if !lost {
			return written, entry.UpdatedAt, nil
		}
		read, fromLeader = true, true
	}
	return 0, 0, fmt.Errorf("%w: session %s", ErrWriteConflict, sessionID)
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

func (r *SessionRegistry) writeEntryAt(ctx context.Context, kv bus.KeyValue, epoch uint64, sessionID string, entry SessionEntry, priorUpdatedAt, priorWrittenAt int64, revision uint64, sent bus.Sent) (written uint64, lost bool, err error) {
	entry.WrittenAt = priorWrittenAt
	if entry.UpdatedAt != priorUpdatedAt {
		entry.WrittenAt = entry.UpdatedAt
	}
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
	return written, false, nil
}

func (r *SessionRegistry) updateEntry(ctx context.Context, kv bus.KeyValue, epoch uint64, sessionID string, entry SessionEntry, value []byte, revision uint64, sent bus.Sent) (written uint64, answered bool, err error) {
	written, answered, err = bus.BoundedOn(ctx, kv, func() (uint64, error) {
		return kv.CountingSends(sent).UpdateWithin(ctx, sessionID, value, revision)
	})
	if err != nil {
		return 0, answered, err
	}
	r.mu.Lock()
	r.cache.Put(r.watcher, epoch, sessionID, &cachedSession{entry: entry, expiresAt: r.expiryFor(time.Time{}, entry.UpdatedAt)}, written)
	r.unlockAndNotify()
	return written, true, nil
}

func (r *SessionRegistry) PutAt(ctx context.Context, sessionID string, entry SessionEntry, revision uint64, sent bus.Sent) (written uint64, updatedAt int64, lost bool, err error) {
	entry.SessionID = sessionID
	if entry.MachineID == "" {
		return 0, 0, false, fmt.Errorf("write session %s to the bucket: %w: the entry names no machine", sessionID, ErrEntryUnbound)
	}
	priorUpdatedAt, priorWrittenAt := entry.UpdatedAt, entry.WrittenAt
	entry.UpdatedAt = r.now().UnixMilli()
	entry.CredentialAt = entry.UpdatedAt
	kv, epoch := r.watcher.Handle()
	written, lost, err = r.writeEntryAt(ctx, kv, epoch, sessionID, entry, priorUpdatedAt, priorWrittenAt, revision, countedOnce(sent))
	if err != nil {
		return 0, 0, false, fmt.Errorf("write session %s to the bucket: %w", sessionID, err)
	}
	if lost {
		return written, 0, true, nil
	}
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

func (r *SessionRegistry) rewriteStoredEntry(ctx context.Context, sessionID, what string, missing error, change func(*SessionEntry) bool, sent bus.Sent) error {
	kv, epoch := r.watcher.Handle()
	for range entryWriteLosses {
		entry, revision, found, err := readEntryFromLeader(ctx, kv, sessionID)
		if err != nil {
			return fmt.Errorf("read session %s to %s: %w", sessionID, what, err)
		}
		if !found {
			return missing
		}
		priorUpdatedAt, priorWrittenAt := entry.UpdatedAt, entry.WrittenAt
		if !change(&entry) {
			return nil
		}
		_, lost, err := r.writeEntryAt(ctx, kv, epoch, sessionID, entry, priorUpdatedAt, priorWrittenAt, revision, sent)
		if err != nil {
			return fmt.Errorf("write session %s to %s: %w", sessionID, what, err)
		}
		if !lost {
			return nil
		}
	}
	return fmt.Errorf("%w: write session %s to %s", ErrWriteConflict, sessionID, what)
}

// PutClearingGap is a role claim's refresh of sessionID's registration (cmd/listener's
// roleSetHandler): it writes machineID and selfSubscribed, stamps UpdatedAt and writes the port
// out, over the record the one read of each pass finds, so a forged record is cleared and the
// session's own registration is kept. It writes no credential of the claim's: the claim may yet be
// refused, and a refused claim leaves the session's credential as it stood (ClaimCredentialWithin
// writes the credential of a claim that landed). Each pass reads the stream leader (readForClear),
// never the cache or a direct get, since neither can tell a RePublish from a registration, decides
// from that read, and writes at that read's revision (writeEntryAt): a write the server, or any
// writer, lands between the read and the write moves the revision, so this write loses and the next
// pass reads and decides again, and no field of a record stored in between survives a decision made
// on the record before it. The record a pass reads decides what it writes:
//   - the session's own writer's record (DecodeEntry binds it and its SessionID is the key): that
//     record with machineID and selfSubscribed written, UpdatedAt stamped and Port written out, and
//     every other field kept - the gap mark, the delivery set (Delivery, Epoch, ConsumerStart, read
//     together so the record never reads as an earlier release's), the client instance,
//     capabilities, display fields, the keys this build does not know, and the credential, recorded
//     as it was (CredentialAt moving with UpdatedAt where it stood there) - so a live session's own
//     registration is never cleared by this write.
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
// Update at the revision the pass read, never a create (write says why). Several processes
// can run under one session id and refresh its claims at once, so once it has lost entryWriteLosses
// writes (writeEntryAt's stop rule) to what may be the session's own other processes, it reads the
// leader once more and succeeds where the session's own record already carries the change
// (machineID, selfSubscribed, no port) and a registration time no earlier than this call's start on
// this registry's clock: such a record was refreshed while the call ran, as a refresh that landed
// would have left it. Any other record answers ErrWriteConflict, a record stamped before the call
// among them, since nothing refreshed it. Writes that keep a record's time (SetRepositoryGap) can
// make every write lose, and a claim stamped with that older time would land already lapsed. A
// record another listener refreshed carries that listener's clock. Where that clock runs behind
// this one by more than the time between this call's start and that refresh, a record refreshed
// during the call reads as stamped before it and the call answers ErrWriteConflict too, which the
// claim route answers 503 with Retry-After for its client to claim again; where it runs ahead, a
// record refreshed just before the call can read as refreshed during it, and the call succeeds
// with that record's time, which is still a registration of the session's own. An empty
// machineID is refused with ErrEntryUnbound.
//
// It answers prior, the record it decided on, as that read found it and so as it stood before this
// write, and own true, where that record is the session's own writer's record naming its key (the
// first case above): the record of the pass whose write landed, or the record the read after the
// last lost write found already carrying the change. Any other record answers the zero entry and
// false, and so does an error. A caller that needs a field of the session's own registration as it
// stood before the refresh takes it from here rather than reading the record again: cmd/listener's
// roleSetHandler takes the claimant's registered client instance id from it.
//
// It answers registration too, the registration the session's record carries once it returns
// (ClaimRegistration): the admission token the record kept, none for a record written bare, and the
// registration time (SessionEntry.UpdatedAt, Unix milliseconds) the pass whose write landed stamped,
// or, where every write was lost, those the record the last read found already carrying the change
// carries; and the zero registration with an error. cmd/listener's roleSetHandler stamps the claim
// it writes next at that time (store.RoleClaimRequest.RegisteredAt says why), and fences the
// claim's credential and scope writes to the registration (ClaimCredentialWithin,
// KnownSessions.RecordClaimScopeWithin).
func (r *SessionRegistry) PutClearingGap(ctx context.Context, sessionID, machineID string, selfSubscribed bool) (prior SessionEntry, own bool, registration ClaimRegistration, err error) {
	if machineID == "" {
		return SessionEntry{}, false, ClaimRegistration{}, fmt.Errorf("write session %s to the bucket: %w: the entry names no machine", sessionID, ErrEntryUnbound)
	}
	kv, epoch := r.watcher.Handle()
	started := r.now().UnixMilli()
	for range entryWriteLosses {
		stored, revision, found, err := r.readForClear(ctx, kv, sessionID)
		if err != nil {
			return SessionEntry{}, false, ClaimRegistration{}, fmt.Errorf("read session %s from the bucket's stream leader before writing it: %w", sessionID, err)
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
		entry := SessionEntry{MachineID: machineID, SelfSubscribed: selfSubscribed}
		switch {
		case own:
			entry = stored
			entry.MachineID, entry.SelfSubscribed, entry.Port = machineID, selfSubscribed, 0
		case found && stored.SessionID == "":
			entry = stored
			entry.MachineID, entry.SelfSubscribed, entry.Port, entry.unknown = machineID, selfSubscribed, 0, nil
			entry.Projects, entry.BrokerToken, entry.CredentialAt = nil, false, 0
		}
		entry.SessionID = sessionID
		recorded := own && entry.CredentialRecorded()
		entry.UpdatedAt = r.now().UnixMilli()
		if recorded {
			entry.CredentialAt = entry.UpdatedAt
		}
		_, lost, err := r.writeEntryAt(ctx, kv, epoch, sessionID, entry, stored.UpdatedAt, stored.WrittenAt, revision, nil)
		if err != nil {
			return SessionEntry{}, false, ClaimRegistration{}, fmt.Errorf("write session %s to the bucket: %w", sessionID, err)
		}
		if !lost {
			if !own {
				return SessionEntry{}, false, claimRegistrationOf(entry), nil
			}
			return stored, true, claimRegistrationOf(entry), nil
		}
	}
	if stored, _, found, err := r.readForClear(ctx, kv, sessionID); err == nil && found && stored.SessionID == sessionID &&
		stored.MachineID == machineID && stored.SelfSubscribed == selfSubscribed && stored.Port == 0 && stored.UpdatedAt >= started {
		return stored, true, claimRegistrationOf(stored), nil
	}
	return SessionEntry{}, false, ClaimRegistration{}, fmt.Errorf("%w: session %s", ErrWriteConflict, sessionID)
}

type ClaimRegistration struct {
	AdmissionToken string
	UpdatedAt      int64
}

func claimRegistrationOf(entry SessionEntry) ClaimRegistration {
	return ClaimRegistration{AdmissionToken: entry.AdmissionToken, UpdatedAt: entry.UpdatedAt}
}

func (c ClaimRegistration) Holds(entry SessionEntry) bool {
	return entry.AdmissionToken == c.AdmissionToken && entry.UpdatedAt == c.UpdatedAt
}

func (r *SessionRegistry) ClaimCredentialWithin(ctx context.Context, sessionID string, registration ClaimRegistration, projects []string, brokerToken bool) error {
	return r.rewriteStoredEntry(ctx, sessionID, "record the claim's credential", nil, func(entry *SessionEntry) bool {
		if !registration.Holds(*entry) {
			return false
		}
		if entry.CredentialRecorded() && entry.BrokerToken == brokerToken && slices.Equal(entry.Projects, projects) {
			return false
		}
		entry.Projects, entry.BrokerToken, entry.CredentialAt = projects, brokerToken, entry.UpdatedAt
		return true
	}, nil)
}

func readEntryFromLeader(ctx context.Context, kv bus.KeyValue, sessionID string) (entry SessionEntry, revision uint64, found bool, err error) {
	read, err := readLatest(ctx, kv, sessionID, true)
	switch {
	case errors.Is(err, nats.ErrKeyNotFound):
		return SessionEntry{}, read.Revision, false, nil
	case err != nil:
		return SessionEntry{}, 0, false, err
	}
	entry, decodeErr := DecodeEntry(sessionID, read.Entry.Value())
	if decodeErr != nil {
		return SessionEntry{}, read.Revision, false, nil
	}
	return entry, read.Revision, true, nil
}

func (r *SessionRegistry) readForClear(ctx context.Context, kv bus.KeyValue, sessionID string) (SessionEntry, uint64, bool, error) {
	stored, revision, found, err := readEntryFromLeader(ctx, kv, sessionID)
	if res, ok := r.leaderSeam.lookup(sessionID); ok {
		return res.entry, revision, res.written, res.err
	}
	return stored, revision, found, err
}

func (r *SessionRegistry) SetRepositoryGap(ctx context.Context, sessionID, mark string, sent bus.Sent) error {
	missing := fmt.Errorf("mark session %s's repository gap: the bucket holds no entry of it: %w", sessionID, nats.ErrKeyNotFound)
	return r.rewriteStoredEntry(ctx, sessionID, "mark its repository gap", missing, func(entry *SessionEntry) bool {
		if entry.RepositoryGap == mark {
			return false
		}
		entry.RepositoryGap = mark
		return true
	}, sent)
}

func (r *SessionRegistry) ClearRepositoryGap(ctx context.Context, sessionID, mark string, sent bus.Sent) error {
	return r.rewriteStoredEntry(ctx, sessionID, "clear its repository gap", nil, func(entry *SessionEntry) bool {
		if entry.RepositoryGap != mark {
			return false
		}
		entry.RepositoryGap = ""
		return true
	}, sent)
}

func (r *SessionRegistry) RenewWithin(ctx context.Context, sessionID string, owns func(SessionEntry) bool, sent bus.Sent) error {
	return r.rewriteStoredEntry(ctx, sessionID, "renew it", nil, func(entry *SessionEntry) bool {
		if !owns(*entry) {
			return false
		}
		recorded := entry.CredentialRecorded()
		entry.UpdatedAt = r.now().UnixMilli()
		if recorded {
			entry.CredentialAt = entry.UpdatedAt
		}
		return true
	}, sent)
}

func (r *SessionRegistry) Get(sessionID string) (SessionEntry, error) {
	now := r.now()
	r.mu.RLock()
	cs, ok := r.cache.Get(sessionID)
	r.mu.RUnlock()
	if !ok || cs.expired(now) {
		return SessionEntry{}, nats.ErrKeyNotFound
	}
	return cs.entry, nil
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
	if !answered {
		return SessionEntry{}, fmt.Errorf("read session %s from the bucket: %w", sessionID, err)
	}
	return r.applyRead(sessionID, epoch, got, err)
}

func (r *SessionRegistry) RefreshFromLeader(ctx context.Context, sessionID string) (SessionEntry, error) {
	kv, epoch := r.watcher.Handle()
	got, answered, err := bus.BoundedOn(ctx, kv, func() (nats.KeyValueEntry, error) { return kv.GetFromLeader(ctx, sessionID) })
	if !answered {
		return SessionEntry{}, fmt.Errorf("read session %s from the bucket: %w", sessionID, err)
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return SessionEntry{}, fmt.Errorf("read session %s from the bucket: %w", sessionID, err)
	}
	return r.applyRead(sessionID, epoch, got, err)
}

func (r *SessionRegistry) StoredByWriter(ctx context.Context, sessionID string) (SessionEntry, bool, error) {
	if res, ok := r.leaderSeam.lookup(sessionID); ok {
		return res.entry, res.written, res.err
	}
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

func (r *SessionRegistry) LastSeen(sessionID string) int64 {
	now := r.now()
	r.mu.RLock()
	defer r.mu.RUnlock()
	if cs, ok := r.cache.Get(sessionID); ok {
		if !cs.expired(now) {
			return 0
		}
		if !r.following() {
			return cs.entry.UpdatedAt
		}
		if seen, ok := r.lastSeenRecord(cs.entry.UpdatedAt, r.departedLocked(cs, now)); ok && !seen.expired(now) {
			return seen.lastSeen
		}
	}
	seen, ok := r.lastSeen[sessionID]
	if !ok || seen.expired(now) {
		return 0
	}
	return seen.lastSeen
}

type ListEntry struct {
	SessionID string `json:"session_id"`
	SessionEntry
	State State `json:"state"`
}

type ListOption func(*listOpts)

type listOpts struct{ unresponsive, atStaleEpisodeStart bool }

func IncludeUnresponsive() ListOption {
	return func(o *listOpts) { o.unresponsive = true }
}

func AtStaleEpisodeStart() ListOption {
	return func(o *listOpts) { o.atStaleEpisodeStart = true }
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

func (r *SessionRegistry) storedLocked(sessionID string, stored *cachedSession) {
	delete(r.lastSeen, sessionID)
	r.scheduleLocked(sessionID, expireLive, stored.expiresAt)
	r.changedLocked(sessionID)
}

func (r *SessionRegistry) removedLocked(sessionID string, removed *cachedSession) {
	r.scheduleLocked(sessionID, expireLastSeen, r.retireLocked(sessionID, removed, r.now()))
	r.changedLocked(sessionID)
}

func (r *SessionRegistry) sweptLocked(sessionID string, removed *cachedSession) {
	r.removedLocked(sessionID, removed)
	r.lapsed = append(r.lapsed, sessionID)
}

func (r *SessionRegistry) retireLocked(sessionID string, row *cachedSession, now time.Time) time.Time {
	left := r.departedLocked(row, now)
	r.retainLastSeenLocked(sessionID, row.entry.UpdatedAt, left)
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

func (r *SessionRegistry) retainLastSeenLocked(sessionID string, lastSeen int64, left time.Time) {
	seen, ok := r.lastSeenRecord(lastSeen, left)
	if !ok {
		return
	}
	if r.lastSeen == nil {
		r.lastSeen = map[string]lastSeenSession{}
	}
	r.lastSeen[sessionID] = seen
}

func (r *SessionRegistry) lastSeenRecord(lastSeen int64, left time.Time) (lastSeenSession, bool) {
	if r.ttl <= 0 || lastSeen <= 0 {
		return lastSeenSession{}, false
	}
	return lastSeenSession{lastSeen: lastSeen, expiresAt: left.Add(r.retention())}, true
}
