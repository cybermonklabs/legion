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
	"sync/atomic"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/kvchunk"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/metrics"
)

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
	requestWait            time.Duration
	rewatchMu              sync.Mutex
	kvMu                   sync.RWMutex
	roleKV                 bus.KeyValue
	interestReadKV         atomic.Pointer[bus.KeyValue]
	controllerDelivery     *bus.Client
	controllerClaimMachine string
	log                    *slog.Logger
	now                    func() time.Time
	epochNow               func() time.Time
	started                time.Time
	serviceSince           func() time.Time
	mu                     sync.RWMutex
	cache                  kvwatch.Copy[storedRow]
	unanswered             map[string]unansweredWrite
	chunks                 *kvchunk.Chunks
	index                  *subjectIndex
	watcher                *kvwatch.Watcher
	roleWatcher            *kvwatch.Watcher
	holdersMu              sync.RWMutex
	roleHolders            kvwatch.Copy[string]
	roleRepair             roleClaimRepair
	renewalFailures        renewalFailures
	sharedFailures         *sharedRenewalFailures
	removals               openRemovals
	legacySubjects         LegacySubjectCounter
	timers                 clock.Clock
	reaperCounters         ReaperCounters
	subjectGuard           bus.JetStreamAPI
	roleGuard              bus.KeyGuard
	holderElsewhere        HolderElsewhere
	roleFreeing            RoleFreeing
}

type OpenOption func(*openOpts)

type openOpts struct {
	replicas               int
	now                    func() time.Time
	epochNow               func() time.Time
	timers                 clock.Clock
	log                    *slog.Logger
	serviceSince           func() time.Time
	roleWatch              []kvwatch.Option
	legacySubjects         LegacySubjectCounter
	reaperCounters         ReaperCounters
	bucketWrap             bus.KeyValueWrap
	requestWait            time.Duration
	controllerDelivery     *bus.Client
	controllerClaimMachine string
	staleBound             time.Duration
	unreadable             *metrics.Counter
	scanIdle               time.Duration
	sharedFailures         string
}

func newOpenOpts(options []OpenOption) openOpts {
	opts := openOpts{replicas: 1, now: time.Now, epochNow: time.Now, log: slog.Default(), requestWait: registryRequestWait}
	for _, o := range options {
		o(&opts)
	}
	return opts
}

func WithLogger(log *slog.Logger) OpenOption {
	return func(o *openOpts) { o.log = log }
}

// HolderElsewhere says whether sessionID holds a role which another program serves.
type HolderElsewhere func(ctx context.Context, role, sessionID string) (bool, error)

// GuardRoles has guard say, for each read and each write of a role's claim from now on, whether this
// registry may act on that role now. A refusal is the error of the read or the write, as a claim that nobody
// can read is, and nothing was written. A renewal, the release of the roles that a rule refuses, and the
// reaper pass over such a role and report no failure. A session's interest row keeps the notice lane of
// such a role where elsewhere names the session as its holder, and as it is where elsewhere cannot say.
// The watched copy of the claims and a scan of the bucket ask no guard.
func (r *Registry) GuardRoles(guard bus.KeyGuard, elsewhere HolderElsewhere) {
	r.kvMu.Lock()
	defer r.kvMu.Unlock()
	r.roleGuard, r.holderElsewhere = guard, elsewhere
}

// RoleFreeing is what a program does before its registry frees a role that nobody then holds. Each
// function gets the role and the session that holds it. Where it answers an error, the claim stays.
// Release runs once in each release that frees a role, before the release's first delete of the claim.
// Reap begins a pass of the reaper and answers what the pass runs before it deletes a claim.
type RoleFreeing struct {
	Release func(ctx context.Context, role, holder string) error
	Reap    func() func(ctx context.Context, role, holder string) error
}

// BeforeRolesAreFreed has freeing run before each release and each reap of a role's claim from now on. A
// claim of another session over the holder's is no release. The delete of a claim that the reaper cannot
// read names no holder, so nothing runs before it.
func (r *Registry) BeforeRolesAreFreed(freeing RoleFreeing) {
	r.kvMu.Lock()
	defer r.kvMu.Unlock()
	r.roleFreeing = freeing
}

func (r *Registry) freeing() RoleFreeing {
	r.kvMu.RLock()
	defer r.kvMu.RUnlock()
	return r.roleFreeing
}

func WithReplicas(n int) OpenOption {
	return func(o *openOpts) { o.replicas = n }
}

func WithClock(now func() time.Time) OpenOption {
	return func(o *openOpts) { o.now = now }
}

// WithServiceSince sets where the registry reads the machine's service start for a role claim's
// grace (releaseReadExpiredRoleClaim): since a time from which this machine's listener pods have
// served without a gap. The listener passes its delivery lease's service_since, which every pod of
// the machine reads from one record, so every pod gives a claim the same grace. since answers the
// zero time while there is no record to read it from (a standby that has not read the record yet),
// and without this option it is never set: the registry then takes its own start as the service
// start.
func WithServiceSince(since func() time.Time) OpenOption {
	return func(o *openOpts) { o.serviceSince = since }
}

func WithEpochClock(now func() time.Time) OpenOption {
	return func(o *openOpts) { o.epochNow = now }
}

func WithTimerClock(c clock.Clock) OpenOption {
	return func(o *openOpts) { o.timers = c }
}

type ReaperCounters struct {
	Stopped, Deleted, ChunksCollected kvchunk.Sent
}

func WithReaperCounters(counters ReaperCounters) OpenOption {
	return func(o *openOpts) { o.reaperCounters = counters }
}

func WithRoleClaimWatch(options ...kvwatch.Option) OpenOption {
	return func(o *openOpts) { o.roleWatch = append(o.roleWatch, options...) }
}

const registryRequestWait = 10 * time.Second

func WithRequestWait(d time.Duration) OpenOption {
	return func(o *openOpts) {
		if d > 0 {
			o.requestWait = d
		}
	}
}

func WithInterestStaleBound(d time.Duration) OpenOption {
	return func(o *openOpts) {
		if d > 0 {
			o.staleBound = d
		}
	}
}

func WithInterestScanIdleTimeout(d time.Duration) OpenOption {
	return func(o *openOpts) {
		if d > 0 {
			o.scanIdle = d
		}
	}
}

type LegacySubjectCounter interface {
	Inc(labels ...[2]string)
}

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
	kv = opts.bucketWrap.Apply(kv)
	roleKV, err := bus.EnsureKeyValue(ctx, conn, js, &nats.KeyValueConfig{Bucket: bus.RoleClaimBucket, Replicas: opts.replicas, Storage: nats.FileStorage})
	if err != nil {
		return nil, err
	}
	r := &Registry{
		requestWait:            opts.requestWait,
		roleKV:                 roleKV,
		controllerDelivery:     opts.controllerDelivery,
		controllerClaimMachine: opts.controllerClaimMachine,
		log:                    opts.log,
		index:                  newSubjectIndex(),
		now:                    opts.now,
		epochNow:               opts.epochNow,
		timers:                 opts.timers,
		started:                opts.now(),
		serviceSince:           opts.serviceSince,
		legacySubjects:         opts.legacySubjects,
		reaperCounters:         opts.reaperCounters,
	}
	r.subjectGuard = bus.JetStreamAPI{Requests: roleStreamRequests{registry: r}, Unreadable: opts.unreadable}
	r.subjectGuard.RegisterUnreadableSeries(roleClaimStream(roleKV), roleClaimWriter)
	r.cache = newInterestCopy(r)
	r.chunks = kvchunk.NewChunks(r.now)
	r.roleHolders = newRoleHolderCopy(r)
	interestWatch := []kvwatch.Option{kvwatch.WithLogger(opts.log), kvwatch.WithRequestWait(opts.requestWait)}
	if opts.staleBound > 0 {
		interestWatch = append(interestWatch, kvwatch.WithStaleBound(opts.staleBound))
	}
	if opts.scanIdle > 0 {
		interestWatch = append(interestWatch, kvwatch.WithScanIdleTimeout(opts.scanIdle))
	}
	r.watcher = kvwatch.New("interest registry", kv, interestCache{r}, interestWatch...)
	r.roleWatcher = r.newRoleWatcher(roleKV, opts.roleWatch...)
	if opts.sharedFailures != "" {
		r.sharedFailures = newSharedRenewalFailures(r, conn, opts.sharedFailures)
	}
	r.watcher.Start()
	r.roleWatcher.Start()
	return r, nil
}

func (r *Registry) serviceStart() time.Time {
	if r.serviceSince != nil {
		if since := r.serviceSince(); !since.IsZero() {
			return since
		}
	}
	return r.started
}

func (r *Registry) newRoleWatcher(kv bus.KeyValue, options ...kvwatch.Option) *kvwatch.Watcher {
	options = append([]kvwatch.Option{kvwatch.WithLogger(r.log), kvwatch.WithScheduledRead(roleClaimRepairInterval), kvwatch.WithRequestWait(r.requestWait)}, options...)
	return kvwatch.New("role claims", kv, roleCache{r}, options...)
}

func (r *Registry) Ping() error {
	if err := r.watcher.Check(); err != nil {
		return err
	}
	if err := r.roleWatcher.Check(); err != nil {
		return err
	}
	return r.WatchErr()
}

func (r *Registry) Servable() error {
	return r.watcher.Servable()
}

func (r *Registry) NeedsRead() bool {
	return r.watcher.NeedsRead() || r.roleWatcher.NeedsRead()
}

func (r *Registry) Disconnected() {
	r.watcher.Disconnected()
	r.roleWatcher.Disconnected()
}

func (r *Registry) WatchErr() error {
	if err := r.watcher.Err(); err != nil {
		return err
	}
	return r.roleWatcher.Err()
}

// ReadErr is the interest watcher's report of its reads that have not completed, as
// kvwatch.Watcher.ReadErr counts them, or nil. It answers for the interest watcher alone, unlike
// WatchErr: the listener's tests hand the registry to the listener as its interest cache
// (cmd/listener's kvCache), and the listener leaves the role claim watcher's reads to the role
// claim view's and repair's reports (RoleViewErr, RoleClaimRepair).
func (r *Registry) ReadErr() error {
	return r.watcher.ReadErr()
}

func (r *Registry) StopWatch() {
	r.watcher.Stop()
	r.roleWatcher.Stop()
	r.sharedFailures.close()
}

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

func (r *Registry) Logger() *slog.Logger {
	return r.logger()
}

// Serves says whether the guard lets this registry act on role now.
func (r *Registry) Serves(role string) bool { return r.refusal(role) == nil }

func (r *Registry) refusal(role string) error {
	if guard, _ := r.guards(); guard != nil {
		return guard(role)
	}
	return nil
}

func (r *Registry) guards() (bus.KeyGuard, HolderElsewhere) {
	r.kvMu.RLock()
	defer r.kvMu.RUnlock()
	return r.roleGuard, r.holderElsewhere
}

func (r *Registry) roles() bus.KeyValue {
	r.kvMu.RLock()
	defer r.kvMu.RUnlock()
	return r.roleKV.WithKeyGuard(r.roleGuard)
}

func (r *Registry) rewatchInterest(ctx context.Context, conn *nats.Conn, rolesRequired bool) error {
	js, err := bus.JetStreamOn(conn, nats.MaxWait(r.requestWait))
	if err != nil {
		return fmt.Errorf("open interest registry JetStream: %w", err)
	}
	var roleKV bus.KeyValue
	if rolesRequired {
		roleKV, err = bus.OpenKeyValue(ctx, conn, js, r.roles().Bucket())
		if err != nil {
			return fmt.Errorf("open role KV bucket: %w", err)
		}
	}
	interestKV, err := bus.OpenKeyValue(ctx, conn, js, r.interests().Bucket())
	if err != nil {
		return fmt.Errorf("open interest registry KV bucket: %w", err)
	}
	if rolesRequired {
		r.kvMu.Lock()
		r.roleKV = roleKV
		r.kvMu.Unlock()
	}
	r.interestReadKV.Store(&interestKV)
	err = r.watcher.Rewatch(ctx, conn)
	if err == nil || conn.IsClosed() {
		r.interestReadKV.Store(nil)
	}
	return err
}

func (r *Registry) Rewatch(ctx context.Context, conn *nats.Conn) error {
	r.rewatchMu.Lock()
	defer r.rewatchMu.Unlock()
	if conn.IsClosed() {
		return nats.ErrConnectionClosed
	}
	if err := r.rewatchInterest(ctx, conn, true); err != nil {
		return err
	}
	return r.roleWatcher.Rewatch(ctx, conn)
}

type WatcherCache struct {
	r     *Registry
	roles bool
}

func (r *Registry) InterestCache() WatcherCache { return WatcherCache{r: r} }

func (r *Registry) RoleClaimCache() WatcherCache { return WatcherCache{r: r, roles: true} }

func (c WatcherCache) watcher() *kvwatch.Watcher {
	if c.roles {
		return c.r.roleWatcher
	}
	return c.r.watcher
}

func (c WatcherCache) Ping() error {
	if err := c.watcher().Check(); err != nil {
		return err
	}
	return c.watcher().Err()
}

func (c WatcherCache) WatchErr() error { return c.watcher().Err() }

// ReadErr is the watcher's report of its reads that have not completed, as
// kvwatch.Watcher.ReadErr counts them, or nil.
func (c WatcherCache) ReadErr() error { return c.watcher().ReadErr() }

func (c WatcherCache) NeedsRead() bool { return c.watcher().NeedsRead() }

func (c WatcherCache) Disconnected() { c.watcher().Disconnected() }

func (c WatcherCache) StopWatch() { c.watcher().Stop() }

func (c WatcherCache) EndWatch(ctx context.Context) { c.watcher().End(ctx) }

func (c WatcherCache) Rewatch(ctx context.Context, conn *nats.Conn) error {
	c.r.rewatchMu.Lock()
	defer c.r.rewatchMu.Unlock()
	if conn.IsClosed() {
		return nats.ErrConnectionClosed
	}
	if !c.roles {
		return c.r.rewatchInterest(ctx, conn, false)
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

func (r *Registry) CachedInterest(sessionID string) (Interest, bool) {
	return r.Cached(sessionID)
}
