package store

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"encoding/json/jsontext"
	"fmt"
	"log/slog"
	"maps"
	"reflect"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/kvchunk"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/metrics"
)

// JSONKeys are the object keys encoding/json writes for t's exported fields. A record type that
// keeps the keys of a newer build passes them to DecodeKeeping as the keys it knows.
func JSONKeys(t reflect.Type) []string {
	keys := make([]string, 0, t.NumField())
	for i := range t.NumField() {
		field := t.Field(i)
		if !field.IsExported() {
			continue
		}
		name, _, _ := strings.Cut(field.Tag.Get("json"), ",")
		switch name {
		case "-":
			continue
		case "":
			name = field.Name
		}
		keys = append(keys, name)
	}
	return keys
}

// DecodeKeeping reads data into value, the fields value's type names, and returns the JSON of every
// key of the object not in known, or nil when there is none: the fields a newer build writes, which
// EncodeKeeping writes back.
//
// The object's keys are read first, with no value decoded (onlyKnownKeys), and the object is
// decoded into a map only when one of them is not in known, so a record of this build's own -
// nearly every record - costs value's decode alone. That map's decode is not only work thrown
// away: each decoder encoding/json pools keeps the strings it made (makeString in
// encoding/json/v2), so a string many records repeat, such as a session's "aside" capability, is
// one allocation they share, and the map's keys decoded between two records' values take its
// place there ("topics" and "aside" share a slot), each record then keeping a copy of its own:
// 1.6 MB over the 100,000 records session.TestKnownSessionsMemoryForAHundredThousandRecords holds.
func DecodeKeeping(data []byte, value any, known []string) (map[string]json.RawMessage, error) {
	if err := json.Unmarshal(data, value); err != nil {
		return nil, err
	}
	if onlyKnownKeys(data, known) {
		return nil, nil
	}
	var all map[string]json.RawMessage
	if err := json.Unmarshal(data, &all); err != nil {
		return nil, err
	}
	for _, key := range known {
		delete(all, key)
	}
	if len(all) == 0 {
		return nil, nil
	}
	return all, nil
}

func onlyKnownKeys(data []byte, known []string) bool {
	scanner, held := keyScanners.Get().(*keyScanner)
	if !held {
		scanner = &keyScanner{}
		scanner.decoder = jsontext.NewDecoder(&scanner.reader)
	}
	defer keyScanners.Put(scanner)
	scanner.reader.Reset(data)
	scanner.decoder.Reset(&scanner.reader)
	if scanner.decoder.PeekKind() != '{' {
		return false
	}
	if _, err := scanner.decoder.ReadToken(); err != nil {
		return false
	}
	for scanner.decoder.PeekKind() == '"' {
		name, err := scanner.decoder.ReadValue()
		if err != nil || !slices.Contains(known, string(name[1:len(name)-1])) {
			return false
		}
		if err := scanner.decoder.SkipValue(); err != nil {
			return false
		}
	}
	_, err := scanner.decoder.ReadToken()
	return err == nil
}

type keyScanner struct {
	reader  bytes.Reader
	decoder *jsontext.Decoder
}

var keyScanners sync.Pool

// EncodeKeeping writes value's fields and the unknown keys it was decoded with (DecodeKeeping) as one
// object, value's fields winning over an unknown key of the same name.
func EncodeKeeping(value any, unknown map[string]json.RawMessage) ([]byte, error) {
	known, err := json.Marshal(value)
	if err != nil || len(unknown) == 0 {
		return known, err
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(known, &fields); err != nil {
		return nil, err
	}
	all := maps.Clone(unknown)
	maps.Copy(all, fields)
	return json.Marshal(all)
}

type Registry struct {
	requestWait           time.Duration
	kvMu                  sync.RWMutex
	roleKV                bus.KeyValue
	log                   *slog.Logger
	now                   func() time.Time
	epochNow              func() time.Time
	openedAt              time.Time
	restoredRoleRevisions map[string]uint64
	mu                    sync.RWMutex
	cache                 kvwatch.Copy[storedRow]
	chunks                *kvchunk.Chunks
	index                 *subjectIndex
	watcher               *kvwatch.Watcher
	roleWatcher           *kvwatch.Watcher
	holdersMu             sync.RWMutex
	roleHolders           kvwatch.Copy[string]
	roleRepair            roleClaimRepair
	renewalFailures       renewalFailures
	legacySubjects        LegacySubjectCounter
	timers                clock.Clock
	reaperCounters        ReaperCounters
	unreadableSubjects    *metrics.Counter
	subjectGuardRequests  roleGuardRequests
}

// OpenOption configures the registry.
type OpenOption func(*openOpts)

type openOpts struct {
	replicas       int
	now            func() time.Time
	epochNow       func() time.Time
	timers         clock.Clock
	log            *slog.Logger
	roleWatch      []kvwatch.Option
	legacySubjects LegacySubjectCounter
	reaperCounters ReaperCounters
	bucketWrap     func(bus.KeyValue) bus.KeyValue
	roleScan       roleScanSeams
	requestWait    time.Duration
	staleBound     time.Duration
	unreadable     *metrics.Counter
	guardRequests  roleGuardRequests
}

func newOpenOpts(options []OpenOption) openOpts {
	opts := openOpts{replicas: 1, now: time.Now, epochNow: time.Now, log: slog.Default(), requestWait: registryRequestWait}
	for _, o := range options {
		o(&opts)
	}
	return opts
}

// WithLogger sets the logger the registry and its cache watcher write through. The listener passes
// its own, so the registry's lines and the watcher's (internal/kvwatch) are the JSON records with
// machine_id that the rest of its output is; the default is slog.Default(), which every other
// caller uses, and a test that reads the lines passes a logger of its own. The listener must not
// set that default instead: it also routes the stdlib log package's output into the same handler,
// and the deployed CloudWatch metric filters for publish failures, webhook refusals and dropped
// stream subjects are space-delimited text patterns anchored on that package's date and time prefix
// (defined in the deployment repository's listener infrastructure), so JSON there silently stops three
// alarms. No deployed pattern matches a line from this package or from internal/kvwatch.
func WithLogger(log *slog.Logger) OpenOption {
	return func(o *openOpts) { o.log = log }
}

// WithReplicas sets the deployment's replica count (bus.ReplicasEnvVar, default 1) for the interest
// and role buckets: the count a new bucket is created at, and the count an existing bucket with
// fewer copies is raised to at open (bus.EnsureKeyValue) and by the listener's keeper after it
// (bus.WithKeptBuckets). It stays there while every program of the deployment carries one count.
func WithReplicas(n int) OpenOption {
	return func(o *openOpts) { o.replicas = n }
}

// WithClock sets the registry's clock: the time every interest and role claim records, the reaper's
// staleness window, and a restored role claim's grace window, which starts when Open returns. Tests
// move it to end a window without waiting for it.
func WithClock(now func() time.Time) OpenOption {
	return func(o *openOpts) { o.now = now }
}

// WithEpochClock sets the clock a raise of a role's holder epoch reads (raiseHolderEpoch): the
// raise waits for it to pass the epoch of the record it replaces. It is a test seam apart from
// WithClock, which stamps and judges claims: a test whose registry stands still for those can still
// give each change of holder an epoch above the last, and a test of the epoch steers this one. The
// listener passes none, so both are the wall clock.
func WithEpochClock(now func() time.Time) OpenOption {
	return func(o *openOpts) { o.epochNow = now }
}

// WithTimerClock sets the clock the registry's own timers run on: a claim's tries
// (claimTriesContext) read the time left to their caller's deadline on it and arm their own deadline
// on it, since it is to be the clock that armed the caller's deadline. It is a test seam: the
// listener passes none, and the default is clock.Real(), the clock the listener's routes arm their
// budgets on. A test whose routes run on a clocktest fake (cmd/listener's listenerDeps.clock) hands
// the registry the same fake, so a claim those routes make ends its tries only where the test moves
// that fake.
//
// It also runs the tick of each pass of StartReaper, StartRoleClaimReaper and
// StartInterestMarkerCollector, the idle bound (kvwatch.ScanIdleTimeout) of the collector's scan
// of the interest bucket and of the role claim listing's scan of the role bucket (roleClaimsUntil,
// which the deregistration's fallback, ReleaseRefusedRoleClaims' fallback and the role claim
// reaper's pass run), and the window a claim's rollback or topic merge runs in when its caller's
// context has no deadline (claimCleanupWindow). A delete's read-back of the key's newest entry
// (reconcileDeleted) also runs its bus.RequestTimeout bound on it. A test moves its fake past a
// loop's tick once the loop has armed it, so it waits out no interval, and a bound it does not
// move past never ends under the test's load. WithClock is the time the registry records and
// judges windows by; a test that wants both on one fake passes that fake's Now to WithClock too.
func WithTimerClock(c clock.Clock) OpenOption {
	return func(o *openOpts) { o.timers = c }
}

// ReaperCounters count the bucket writes the interest reaper's three paths send, each as it is
// sent (kvchunk.Sent): Stopped the writes of a row's stop (stopInterest), Deleted the delete of a
// row and of its chunks (reapInterest), and ChunksCollected the deletes of the collection of the
// chunks no row names (collectInterestChunks). A nil field counts nothing.
type ReaperCounters struct {
	Stopped, Deleted, ChunksCollected kvchunk.Sent
}

// WithReaperCounters sets the counters of the interest reaper's bucket writes (ReaperCounters). No
// other write of the registry - a registration, an unsubscribe, a role claim's - moves them, and a
// registry opened without it counts nothing. The listener passes its production-check counters
// (cmd/listener's productionCheckCounters).
func WithReaperCounters(counters ReaperCounters) OpenOption {
	return func(o *openOpts) { o.reaperCounters = counters }
}

// WithBucketWrap wraps the handle of the interest bucket Open opens, so a test sees or holds each
// call the registry makes through it: wrap is given the handle bus.EnsureKeyValue opened, and
// answers the handle the registry uses in its place, which a test builds over the given handle's
// own jetstream handle and connection (bus.NewKeyValue), wrapping its legacy handle and the
// jetstream handle a write under its caller's context goes through (bus.KeyValue.WatchHandle)
// alike, so every call through it is bounded and watched as one through the handle itself. A
// watcher's move to another connection (Rewatch) opens a handle of its own, which the wrap does
// not reach. The listener passes none.
func WithBucketWrap(wrap func(bus.KeyValue) bus.KeyValue) OpenOption {
	return func(o *openOpts) { o.bucketWrap = wrap }
}

// WithRoleClaimWatch adds options to the role claim watcher's own, after them, so a test sets the
// watcher's AfterFunc (kvwatch.WithAfterFunc), its clock (kvwatch.WithNow) or the interval of its
// scheduled read (kvwatch.WithScheduledRead) and fires the scheduled read itself rather than wait
// a minute for it, without reaching into the registry. The listener passes none.
func WithRoleClaimWatch(options ...kvwatch.Option) OpenOption {
	return func(o *openOpts) { o.roleWatch = append(o.roleWatch, options...) }
}

const registryRequestWait = 10 * time.Second

// WithRequestWait sets the JetStream MaxWait of the interest and role claim bucket handles opened
// by Open and Rewatch, including each watcher's move (kvwatch.Watcher.Rewatch). It bounds every
// bucket open, read, write, claim and cache watch the registry makes on them, registryRequestWait
// (10 s) unless a test sets it, except the delete-marker read of GetLatest on a key that is missing.
// That read waits the owning bus client's request wait (bus.WithRequestWait), or bus.RequestTimeout
// where none owns the connection. A test whose rows need each call answered sets the time left to
// its shared give-up here and on that client, so a call the server answers late is not ended at
// 10 s. A d of zero or less keeps registryRequestWait. No deployment sets it.
func WithRequestWait(d time.Duration) OpenOption {
	return func(o *openOpts) {
		if d > 0 {
			o.requestWait = d
		}
	}
}

// WithInterestStaleBound sets the longest stale episode the interest registry's copy is served
// (kvwatch.WithStaleBound), in place of kvwatch's 2 minutes. A d of zero or less keeps that
// default. No deployment sets it.
func WithInterestStaleBound(d time.Duration) OpenOption {
	return func(o *openOpts) {
		if d > 0 {
			o.staleBound = d
		}
	}
}

// LegacySubjectCounter counts each name a caller gave in its old form, under a kind label: an
// interest a registration names (LegacyTopicWarnings) or a stored row holds when it is read into a
// session's consumer filter (CountStoredLegacyTopics), a role a claim names (ClaimedRole), or a
// role a publish to its lane, a message on the role lane or a holder lookup names (ReadRole). The
// listener passes its envoy_listener_legacy_subjects_total counter, whose movement is what tells
// an operator a reader or a writer of the old form is still about.
type LegacySubjectCounter interface {
	Inc(labels ...[2]string)
}

// WithLegacySubjectCounter sets the counter of the old-form names callers give the registry
// (LegacySubjectCounter). A registry opened without one counts nothing and names the old forms
// all the same.
func WithLegacySubjectCounter(counter LegacySubjectCounter) OpenOption {
	return func(o *openOpts) { o.legacySubjects = counter }
}

// WithUnreadableSubjects names the process's envoy_unreadable_subject_total counter
// (bus.RegisterUnreadableSubjects), which a role claim's write over no entry counts on through its
// guard (SetRoleWithPrevious), under the writer role_claim. Open exports that series at 0. A
// registry opened without it counts nothing.
func WithUnreadableSubjects(counter *metrics.Counter) OpenOption {
	return func(o *openOpts) { o.unreadable = counter }
}

// Open opens the interest and role claim buckets on conn, creating or raising each to the
// registry's copies (bus.EnsureKeyValue) for as long as ctx lasts, and restores the role claims:
// the role claim scan (scanRoleClaims) reads the revision of each claim, which a restored holder's
// grace is read from. A run of the scan during which conn reconnects is made again, from an empty
// result, up to four runs in all, and that path ends 70 s after the first run started
// (roleClaimScanDeadline); a run that meets no reconnect on a connection that stays connected keeps
// only the scan's idle bound (kvwatch.ScanIdleTimeout), however long it lasts. A scan that keeps no
// run fails Open with an error that names the role claim scan, which fails the listener's start.
func Open(ctx context.Context, conn *nats.Conn, options ...OpenOption) (*Registry, error) {
	opts := newOpenOpts(options)
	js, err := bus.JetStreamOn(conn, nats.MaxWait(opts.requestWait))
	if err != nil {
		return nil, err
	}
	kv, err := bus.EnsureKeyValue(ctx, conn, js, &nats.KeyValueConfig{Bucket: bus.InterestBucket, Replicas: opts.replicas, Storage: nats.FileStorage})
	if err != nil {
		return nil, err
	}
	if opts.bucketWrap != nil {
		kv = opts.bucketWrap(kv)
	}
	roleKV, err := bus.EnsureKeyValue(ctx, conn, js, &nats.KeyValueConfig{Bucket: bus.RoleClaimBucket, Replicas: opts.replicas, Storage: nats.FileStorage})
	if err != nil {
		return nil, err
	}
	restoredRoleRevisions, err := scanRoleClaims(conn, roleKV, kvwatch.ScanIdleTimeout, opts.log, opts.roleScan)
	if err != nil {
		return nil, err
	}
	r := &Registry{
		requestWait:           opts.requestWait,
		roleKV:                roleKV,
		log:                   opts.log,
		index:                 newSubjectIndex(),
		now:                   opts.now,
		epochNow:              opts.epochNow,
		timers:                opts.timers,
		openedAt:              opts.now(),
		restoredRoleRevisions: restoredRoleRevisions,
		legacySubjects:        opts.legacySubjects,
		reaperCounters:        opts.reaperCounters,
		unreadableSubjects:    opts.unreadable,
		subjectGuardRequests:  opts.guardRequests,
	}
	r.subjectGuard(roleKV).RegisterUnreadableSeries(roleClaimStream(roleKV), roleClaimWriter)
	r.cache = newInterestCopy(r)
	r.chunks = kvchunk.NewChunks(r.now)
	r.roleHolders = newRoleHolderCopy(r)
	interestWatch := []kvwatch.Option{kvwatch.WithLogger(opts.log), kvwatch.WithRequestWait(opts.requestWait)}
	if opts.staleBound > 0 {
		interestWatch = append(interestWatch, kvwatch.WithStaleBound(opts.staleBound))
	}
	r.watcher = kvwatch.New("interest registry", kv, interestCache{r}, interestWatch...)
	r.roleWatcher = r.newRoleWatcher(roleKV, opts.roleWatch...)
	r.watcher.Start()
	r.roleWatcher.Start()
	return r, nil
}

func (r *Registry) newRoleWatcher(kv bus.KeyValue, options ...kvwatch.Option) *kvwatch.Watcher {
	options = append([]kvwatch.Option{kvwatch.WithLogger(r.log), kvwatch.WithScheduledRead(roleClaimRepairInterval), kvwatch.WithRequestWait(r.requestWait)}, options...)
	return kvwatch.New("role claims", kv, roleCache{r}, options...)
}

// Ping verifies both KV buckets are reachable through the current NATS connection and reports
// either watcher's terminal error, including a bucket recreated under it (kvwatch.Watcher.Check).
// /healthz and the listener monitor use failures to report an unavailable dependency while NATS
// reconnects.
func (r *Registry) Ping() error {
	if err := r.watcher.Check(); err != nil {
		return err
	}
	if err := r.roleWatcher.Check(); err != nil {
		return err
	}
	return r.WatchErr()
}

// Servable reports whether the copy List answers from can be served (kvwatch.Watcher.Servable):
// nil once a read of the interest bucket has completed and the copy follows it, or stopped
// following it no longer ago than the stale bound, and kvwatch.ErrRefilling otherwise. It reads the
// watcher's state only, never the cache. The role claim view has its own answer (RolesHeldBy).
func (r *Registry) Servable() error {
	return r.watcher.Servable()
}

// NeedsRead reports whether either copy does not follow its bucket with no read under way to make
// it, which only a Rewatch repairs (kvwatch.Watcher.NeedsRead).
func (r *Registry) NeedsRead() bool {
	return r.watcher.NeedsRead() || r.roleWatcher.NeedsRead()
}

// Disconnected says the connection both caches' watchers read through was lost
// (kvwatch.Watcher.Disconnected).
func (r *Registry) Disconnected() {
	r.watcher.Disconnected()
	r.roleWatcher.Disconnected()
}

// WatchErr is the interest watcher's terminal error, else the role claim watcher's, or nil while
// both run, so the listener can tell a rebuildable dead cache from a transient KV timeout.
func (r *Registry) WatchErr() error {
	if err := r.watcher.Err(); err != nil {
		return err
	}
	return r.roleWatcher.Err()
}

// StopWatch retires both watchers for a shutdown (kvwatch.Watcher.Stop).
func (r *Registry) StopWatch() {
	r.watcher.Stop()
	r.roleWatcher.Stop()
}

// EndWatch ends both watchers at shutdown, together and within ctx, while the connection still
// carries requests (kvwatch.Watcher.End).
func (r *Registry) EndWatch(ctx context.Context) {
	var ended sync.WaitGroup
	ended.Go(func() { r.watcher.End(ctx) })
	ended.Go(func() { r.roleWatcher.End(ctx) })
	ended.Wait()
}

func (r *Registry) interests() bus.KeyValue {
	return r.watcher.KV()
}

func (r *Registry) logger() *slog.Logger {
	if r.log == nil {
		return slog.Default()
	}
	return r.log
}

func (r *Registry) timerClock() clock.Clock {
	return cmp.Or[clock.Clock](r.timers, clock.Real())
}

// Logger is the logger the registry logs through: the listener's own, which it passes to Open, so
// a route that reads the registry logs what it makes of a read there too.
func (r *Registry) Logger() *slog.Logger {
	return r.logger()
}

func (r *Registry) roles() bus.KeyValue {
	r.kvMu.RLock()
	defer r.kvMu.RUnlock()
	return r.roleKV
}

// Rewatch reopens both buckets on conn and replaces the cache's watcher with one there
// (kvwatch.Watcher.Rewatch). A NATS server restart loses the watcher's ordered consumer, and
// nats.go replaces it only once it notices the missed heartbeats, up to twenty seconds later;
// until then a cache misses every write another listener makes, and a drain deletes a consumer
// the server no longer has. The listener's reconnect hook calls this, so the caches follow their
// buckets from the reconnect on. A failure to open the role bucket or to rewatch the interest
// watcher moves nothing: both watchers and both handles stay where they were. The role claim
// watcher is rewatched last, once the interest watcher and the role handle have moved, and its
// failure is returned with the role claim view left on its previous watcher. The move waits on
// nothing past ctx, which a reconnect hook passes as the run's context (bus.OpenKeyValue,
// kvwatch.Watcher.Rewatch).
func (r *Registry) Rewatch(ctx context.Context, conn *nats.Conn) error {
	js, err := bus.JetStreamOn(conn, nats.MaxWait(r.requestWait))
	if err != nil {
		return fmt.Errorf("open role registry JetStream: %w", err)
	}
	roleKV, err := bus.OpenKeyValue(ctx, conn, js, r.roles().Bucket())
	if err != nil {
		return fmt.Errorf("open role KV bucket: %w", err)
	}
	if err := r.watcher.Rewatch(ctx, conn); err != nil {
		return err
	}
	r.kvMu.Lock()
	r.roleKV = roleKV
	r.kvMu.Unlock()
	return r.roleWatcher.Rewatch(ctx, conn)
}

// WatcherCache is one of the registry's two watchers, over its one bucket, as a cache the listener
// checks, rewatches and ends on its own (InterestCache, RoleClaimCache): a missing role bucket
// then leaves the interest watcher in every check and rewatch, as a missing interest bucket leaves
// the role claim watcher, where the registry as one cache (Ping, WatchErr, Rewatch) answers for
// both and was skipped whole while either bucket was missing. Its methods are the registry's, for
// its watcher alone.
type WatcherCache struct {
	r     *Registry
	roles bool
}

// InterestCache is the interest watcher over the interest bucket (WatcherCache).
func (r *Registry) InterestCache() WatcherCache { return WatcherCache{r: r} }

// RoleClaimCache is the role claim watcher over the role bucket (WatcherCache).
func (r *Registry) RoleClaimCache() WatcherCache { return WatcherCache{r: r, roles: true} }

func (c WatcherCache) watcher() *kvwatch.Watcher {
	if c.roles {
		return c.r.roleWatcher
	}
	return c.r.watcher
}

// Ping verifies the watcher's bucket is reachable and reports the watcher's terminal error, its
// bucket recreated under it included (kvwatch.Watcher.Check).
func (c WatcherCache) Ping() error {
	if err := c.watcher().Check(); err != nil {
		return err
	}
	return c.watcher().Err()
}

// WatchErr is the watcher's terminal error, or nil while it runs.
func (c WatcherCache) WatchErr() error { return c.watcher().Err() }

// NeedsRead reports whether the copy does not follow its bucket with no read under way to make it
// (kvwatch.Watcher.NeedsRead).
func (c WatcherCache) NeedsRead() bool { return c.watcher().NeedsRead() }

// Disconnected says the connection the watcher reads through was lost (kvwatch.Watcher.Disconnected).
func (c WatcherCache) Disconnected() { c.watcher().Disconnected() }

// StopWatch retires the watcher for a shutdown (kvwatch.Watcher.Stop).
func (c WatcherCache) StopWatch() { c.watcher().Stop() }

// EndWatch ends the watcher within ctx, while the connection still carries requests
// (kvwatch.Watcher.End).
func (c WatcherCache) EndWatch(ctx context.Context) { c.watcher().End(ctx) }

// Rewatch moves the watcher onto conn (kvwatch.Watcher.Rewatch), waiting on nothing past ctx. The
// role claim watcher's move opens the role bucket on conn first, which the registry's role writes go
// through, so a failure to open it moves nothing, as Registry.Rewatch's does; the interest handle
// moves with its watcher (interests).
func (c WatcherCache) Rewatch(ctx context.Context, conn *nats.Conn) error {
	if !c.roles {
		return c.r.watcher.Rewatch(ctx, conn)
	}
	js, err := bus.JetStreamOn(conn, nats.MaxWait(10*time.Second))
	if err != nil {
		return fmt.Errorf("open role registry JetStream: %w", err)
	}
	roleKV, err := bus.OpenKeyValue(ctx, conn, js, c.r.roles().Bucket())
	if err != nil {
		return fmt.Errorf("open role KV bucket: %w", err)
	}
	c.r.kvMu.Lock()
	c.r.roleKV = roleKV
	c.r.kvMu.Unlock()
	return c.r.roleWatcher.Rewatch(ctx, conn)
}

// CachedInterest returns sessionID's interest from the cache alone, and whether the cache holds
// one; it never reads the bucket. It is Cached, under the name the listener's durable delivery
// reads the cache by (cmd/listener/durable.go).
func (r *Registry) CachedInterest(sessionID string) (Interest, bool) {
	return r.Cached(sessionID)
}
