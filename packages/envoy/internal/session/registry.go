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
	"github.com/sjawhar/envoy/eventline"
	"github.com/sjawhar/envoy/internal/bus"
	envoyclock "github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/listenerwire"
)

// entryWriteLosses bounds the writes one write of a session's entry may lose (writeEntryAt's stop
// rule), a registration's (write) and a change of the stored entry's (rewriteStoredEntry) alike: far
// more than the writers of one session's entry at once - its processes registering and heartbeating
// through any pod of the machine, a relay marking the entry, an outage renewal - each of which lands
// in turn, so a write that reaches it is one a run of other writers kept from landing, and it ends
// rather than holding a registration, or a relay and the session's frames behind it, at the
// bucket's round trip for as long as the caller's context lasts. A copy of the bucket that answers
// a write behind spends one of them at most: a write reads the leader after it lost one
// (readLatest).
const entryWriteLosses = 32

// ErrWriteConflict is a write of a session's entry whose compare-and-set lost to another writer on
// each of its entryWriteLosses attempts: every time it wrote, the stored revision had moved since
// it read. Nothing was written; the caller may retry, and the listener answers a registration's as
// a 503 with Retry-After.
var ErrWriteConflict = errors.New("the session registration changed under every write attempt")

// ErrEntryUnbound is a stored session record that is not the registration of the key it is stored
// under (DecodeEntry): one naming another key or the empty key, or naming its key with no machine,
// registration time or projects. Every reader reads it as no record.
var ErrEntryUnbound = errors.New("the session record is not the registration of its key")

type SessionEntry struct {
	// SessionID is the key the record is written under, which every writer sets (PutWithin). A
	// record naming another key is read as absent (DecodeEntry): it is not that session's
	// registration but a copy of another session's, which the server itself stores when a request
	// names the key's subject as its reply subject, so a direct get of one session's record can
	// lay that session's machine and projects over another's key. It is empty only on a record
	// an earlier build wrote, which names no key and is read as before by every reader here; a
	// reader that grants a session's scope across a project reads such an entry as no project's
	// (cmd/listener's edgeScope.shows). An entry naming no key encodes none, so it reads as
	// such a record and never as one naming the empty key, which every reader refuses.
	SessionID string `json:"session_id,omitempty"`
	// Port is always 0 for an entry this build writes: a registration naming a serving port is
	// refused (cmd/listener's subscribeHandler), and no delivery opens a connection to a
	// session. The field is kept because every released client parses it in the listener's
	// answers, and because an entry an older listener stored can still carry a port until it
	// lapses (at the session bucket's TTL).
	Port           int      `json:"port"`
	MachineID      string   `json:"machine_id"`
	Dir            string   `json:"dir"`
	Title          string   `json:"title"`
	Capabilities   []string `json:"capabilities"`
	UpdatedAt      int64    `json:"updated_at"`
	SelfSubscribed bool     `json:"self_subscribed,omitempty"`
	// AdmissionToken is new at each admitted registration, on the full path (cmd/listener's
	// registerPass) and on the unchanged path (registerUnchanged) alike, and at no other write,
	// unlike UpdatedAt, which a role claim or a refused edge heartbeat can renew.
	AdmissionToken string `json:"admission_token,omitempty"`
	// WrittenAt distinguishes this build's timestamp changes from an older build's writes.
	// writeEntryAt stamps a changed UpdatedAt and otherwise keeps the prior stamp, so a gap-only
	// rewrite preserves the missing or mismatched stamp an older build left.
	WrittenAt int64 `json:"written_at,omitempty"`
	// Host is the machine the client-reported `machineID()` (envoy-client's
	// os.hostname()/ENVOY_MACHINE_ID) names as where the session process actually runs, as
	// opposed to MachineID, which is the registering listener's own ENVOY_MACHINE_ID, whether
	// every session registers through one shared listener or each machine runs its own; a
	// re-registration through another listener moves both, this entry's and the machine the
	// stored subscription names (store's mergeForUpsert). No delivery reads Host: a message
	// reaches the session from its own consumer, relayed by the listener the entry names,
	// wherever its process runs. Host is empty for a session whose plugin predates this field
	// (its registration had no "host"), and HostOrMachine falls back to MachineID so every display
	// caller sees a populated value.
	Host string `json:"host,omitempty"`
	// MachineLabel is the registration's machine label (listenerwire.SubscribeRequest.MachineLabel),
	// empty where it named none.
	MachineLabel string `json:"machine_label,omitempty"`
	// TmuxPlace is where the session's process sits in tmux, as its own client read it and sent
	// it with this registration. Nil for a session that is in no pane — one started outside
	// tmux, or one whose tmux server has gone — and for a session whose plugin predates the
	// field. A registration that carries no place clears one a previous registration stored,
	// since the entry is built fresh from each body (cmd/listener's sessionEntryFromSubscribe).
	TmuxPlace *TmuxPlace `json:"tmux_place,omitempty"`
	// Delivery is DeliveryConsumer when the session registered for consumer delivery and the
	// listener it registered through holds its session consumer (bus.SessionConsumers): the
	// session's stored messages reach it from that consumer, relayed by the listener that owns it,
	// so the topic fan-out acknowledges them with nothing to deliver and no exception (Resolve).
	// Empty for a session on the core path: a plugin that did not ask, an older listener, or a
	// hub that refused the consumer.
	Delivery string `json:"delivery,omitempty"`
	// Epoch is the session's delivery epoch while Delivery is DeliveryConsumer: a random string per
	// plugin NATS connection, so a new one tells the relay the session reconnected and its consumer
	// restarts at its ack floor.
	Epoch string `json:"epoch,omitempty"`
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
	ConsumerStart uint64 `json:"consumer_start,omitempty"`
	// Plugin is the npm package the session registered through and PluginVersion that plugin's
	// build; both empty for a session whose plugin predates the fields.
	Plugin        string `json:"plugin,omitempty"`
	PluginVersion string `json:"plugin_version,omitempty"`
	// ClientInstanceID identifies the client instance that registered this session: one Oh My
	// Pi Envoy extension instance, one Claude Code channel-server process, each minting the id
	// at its own start and sending it on every registration. A soft claim that names this
	// session as its predecessor takes the role only when the claimant carries the same id, or
	// when either side carries none: the same conversation continues inside the instance that
	// held it, while another instance's live session keeps its role however it is named. Empty
	// for a client that predates the field.
	ClientInstanceID string `json:"client_instance_id,omitempty"`
	// Projects is the projects the token that wrote this registration lists: the broker
	// token's own list, sorted, each once, and [] for a registration that presented none or
	// whose token lists none. Every listener that verifies broker tokens writes it at each
	// registration (cmd/listener's sessionEntryFromSubscribe), and an entry an earlier build
	// wrote decodes it as nil, which every reader takes as none. The edge listener reads it to
	// hold a send and a read to the target's projects (cmd/listener's project_scope.go). It is
	// the registry's own record: no answer of the listener's API carries it.
	Projects []string `json:"projects"`
	// BrokerToken says the token that wrote this registration was a broker token, written beside
	// Projects by the same writes, which stamp CredentialAt: a listener that is not an edge one
	// holds such a session's frames to the private projects Projects names (cmd/listener's
	// privateWithholds), and relays a session registered with no broker token, a service's, every
	// frame.
	BrokerToken bool `json:"broker_token,omitempty"`
	// CredentialAt is the registration time (UpdatedAt) of the write that recorded BrokerToken and
	// Projects as its own token's: a registration (stampClaim) stamps it with the UpdatedAt it
	// writes, a role claim that landed (ClaimCredentialWithin) with the entry's UpdatedAt, and a
	// write that keeps the record's credential - a claim's refresh (PutClearingGap) and the edge's
	// renewal (RenewWithin) - moves it with UpdatedAt where it stood there. An entry an earlier
	// build wrote carries none, and a write of an earlier build stamps UpdatedAt and carries this
	// key over among those it does not know, so it is left behind UpdatedAt: CredentialRecorded
	// reads both as an entry whose credential nobody recorded, never as one a service registered.
	CredentialAt int64 `json:"credential_at,omitempty"`
	// RepositoryGap is the gap mark the session is owed, "" for none: an edge listener withheld a
	// GitHub event of the session while no fresh repository answer stood, and no frame carrying
	// the mark has been sent since (cmd/listener's sessionRelays). It lives on the entry so the
	// next listener to relay the session, after a move or a restart, sends the mark. Its value is
	// the id the relay that set it gave it. SetRepositoryGap and ClearRepositoryGap raise and clear
	// it, and PutClearingGap writes it empty for a claim refresh over a record no writer's stands
	// for, while keeping a standing writer's record's mark; every other write of the entry carries
	// over the mark of the entry it replaces (PutWithin). It is the registry's own record: no
	// answer of the listener's API carries it.
	RepositoryGap string `json:"repository_gap,omitempty"`
	// ToldResumeGap is the resume point whose gap a registration's answer told the session, nil
	// for none: the answer said that the next sequence that point is owed, its sequence plus 1, is
	// below the stream's first sequence (cmd/listener's consumerFor, or for an unchanged heartbeat
	// the first sequence the listener holds, heldResumeGap). A later registration that
	// sends the same point on the same stream, a heartbeat among them, is told no gap from it; one
	// that sends another point, or names another stream, is compared again. The registration whose
	// answer told the gap writes it, and every other write of the entry carries over the one of the
	// entry it replaces (PutWithin), so a heartbeat keeps it; PutAt writes the entry its caller
	// built, which carries the told point of the entry at the revision it writes over, or the point
	// the unchanged heartbeat's own answer tells; PutSettingTold writes the point its caller set,
	// none included, for a registration that sets back a point its own earlier write recorded and
	// its answer did not tell, where the entry still records that point. An older listener keeps it
	// among the keys it does not know (unknown). It is the registry's own record: no answer of the
	// listener's API carries it.
	ToldResumeGap *ToldResumePoint `json:"told_resume_gap,omitempty"`

	// unknown holds the JSON of every key a stored registration carries that SessionEntry does not
	// name: a field a newer build writes. encodeSessionEntry writes it back beside the known fields,
	// so a heartbeat through this build keeps it while pods of two builds take turns writing one
	// session during a roll. It is never modified once decoded, so copies of an entry may share it.
	unknown map[string]json.RawMessage
}

// ToldResumePoint names a session's resume point whose gap a registration's answer told
// (SessionEntry.ToldResumeGap): the identity of the stream the point names, and the stream
// sequence the session said it had taken.
type ToldResumePoint struct {
	StreamID string `json:"stream_id"`
	Seq      uint64 `json:"seq"`
}

// sessionEntryKeys are SessionEntry's JSON keys; any other key of a stored registration is kept in
// SessionEntry.unknown.
var sessionEntryKeys = store.JSONKeys(reflect.TypeFor[SessionEntry]())

// storedEntry is a session record as DecodeEntry reads it: the entry, with the key it names and
// its projects kept raw, so a record naming the empty key or null is told apart from one naming no
// key at all, and one naming null projects from one naming none. The outer fields are the
// shallower of the two tagged session_id and projects, so they are the ones decoded.
type storedEntry struct {
	SessionEntry
	SessionID json.RawMessage `json:"session_id"`
	Projects  json.RawMessage `json:"projects"`
}

// DecodeEntry reads value, stored under key in the session bucket, as key's registration: the
// fields SessionEntry names, and every other key into its unknown map (store.DecodeKeeping), which
// encodeSessionEntry writes back. A value naming a key (session_id) is that registration only when
// the key it names is key, and it names a machine (machine_id), a registration time (updated_at
// above 0) and its projects (the projects key present, null or a list), which every registration
// this build writes names; any other is refused with an error wrapping ErrEntryUnbound. The server
// itself stores such a value when a request names key's subject as its reply subject: a direct
// get's copy of another session's record, or of the session's own interest row, which names its
// key, machine and time but no projects. A value naming no key is what every build before
// SessionEntry.SessionID wrote: it is read exactly as before, and its entry's SessionID is empty,
// which a reader of a session's scope reads as no project's. A value that is not JSON is the decode
// error itself, as before. A field this build does not know is no refusal: a newer build's record
// must not read as gone here for the length of a rolling deploy, and it is kept.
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

// encodeSessionEntry writes entry for the bucket: its known fields, and the unknown keys it was
// decoded with.
func encodeSessionEntry(entry SessionEntry) ([]byte, error) {
	return store.EncodeKeeping(entry, entry.unknown)
}

// CredentialRecorded reports whether e's BrokerToken is the token's of the write that stamped its
// UpdatedAt (CredentialAt): false for an entry no write of this build recorded the credential of,
// and for one a write of an earlier build stamped since. Projects stands either way where it names
// projects: only a broker token lists them, and every build writes them at each registration.
func (e SessionEntry) CredentialRecorded() bool {
	return e.CredentialAt != 0 && e.CredentialAt == e.UpdatedAt
}

// TmuxPlace is a session's pane and the window and tmux session holding it, as the listener's
// wire package declares it (listenerwire.TmuxPlace): a session outside tmux is a nil TmuxPlace on
// the entry, never a place with empty members.
type TmuxPlace = listenerwire.TmuxPlace

// DeliveryConsumer is SessionEntry.Delivery for a session whose stored messages its session consumer
// delivers.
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

// HostOrMachine is the session's real machine for display: Host when the registering plugin
// reported one, MachineID (the routing listener's own id) otherwise. MachineID keeps its
// routing meaning either way; this method only decides what a human sees.
func (e SessionEntry) HostOrMachine() string {
	return cmp.Or(e.Host, e.MachineID)
}

type SessionRegistryOption func(*sessionRegistryOpts)

// sessionBucketRequestWait is the wait every JetStream request the session registry makes gets
// unless a test sets another (WithSessionRequestWait), which no deployment does: the open, writes,
// reads (Refresh, RefreshFromLeader), bucket age updates and the cache watcher all go through that
// handle, while callers' own contexts bound them besides (bus.BoundedOn). The one exception is the
// delete-marker read of a key a read found missing (bus.KeyValue.GetLatest, through readLatest): it
// waits the request wait of the bus client that owns the handle's connection
// (bus.WithRequestWait), or bus.RequestTimeout where none does, so a test whose rows reach it
// gives that client the same wait.
const sessionBucketRequestWait = 10 * time.Second

type sessionRegistryOpts struct {
	replicas          int
	ttl               time.Duration
	maxAge            time.Duration
	liveWindow        time.Duration
	goneHorizon       time.Duration
	lastSeenRetention time.Duration
	// requestWait is the JetStream MaxWait OpenSessionRegistry gives its handle,
	// sessionBucketRequestWait unless a test sets it (WithSessionRequestWait).
	requestWait time.Duration
	// scanIdle is how long a read of the bucket may deliver nothing before it ends as timed out,
	// and rereadDelay how long the watcher then waits before it reads the bucket again:
	// kvwatch's defaults unless a test build sets them (WithSessionScanIdleTimeout,
	// WithSessionRereadDelay).
	scanIdle    time.Duration
	rereadDelay time.Duration
	log         *slog.Logger
	now         func() time.Time
	// clock arms the expiry timer (armExpiryLocked): the wall clock (clock.Real) unless a test
	// sets a fake (withSessionFakeClock, export_test.go).
	clock envoyclock.Clock
	// bucketWrap wraps the session bucket's handle (WithSessionBucketWrap), nil unless a test sets
	// it.
	bucketWrap func(bus.KeyValue) bus.KeyValue
}

func WithSessionReplicas(n int) SessionRegistryOption {
	return func(o *sessionRegistryOpts) { o.replicas = n }
}

// WithSessionBucketWrap wraps the handle of the session bucket OpenSessionRegistry opens, so a test
// sees or holds each call the registry makes through it: wrap is given the handle
// bus.EnsureKeyValue opened, and answers the handle the registry uses in its place, which a test
// builds over the given handle's own jetstream handle and connection (bus.NewKeyValue), wrapping
// its legacy handle and the jetstream handle a write under its caller's context goes through
// (bus.KeyValue.WatchHandle) alike. A watcher's move to another connection (Rewatch) opens a
// handle of its own, which the wrap does not reach. The listener passes none.
func WithSessionBucketWrap(wrap func(bus.KeyValue) bus.KeyValue) SessionRegistryOption {
	return func(o *sessionRegistryOpts) { o.bucketWrap = wrap }
}

// BucketMaxAge is the maximum age the envoy_sessions bucket is created with: by the operator's
// `envoy-infra buckets` and a test fixture's provisioning (bus.CopiedBucketConfig, through
// bus.CreateCopiedBucket), and, as the registry's default TTL (WithSessionTTL), by
// OpenSessionRegistry on a connection a test fixture marked as its own (bus.CreateCopiedBucketsOn),
// the only connection it creates the bucket on. It is the gone horizon plus one hour. A record the
// bucket expires reads gone, whatever its own age says, and at this age a stalled session's record
// stands past the gone horizon, so the session reads unresponsive and then gone before the bucket
// drops its record. So it is the age a registration record lives for in a deployment that sets no
// ENVOY_SESSION_MAX_AGE (WithSessionMaxAge). A bucket that already exists keeps its own age until
// that setting changes it, and a bucket an older build created was created at 5 minutes. bus holds
// the value, since bus cannot import this package, and TestANewSessionBucketOutlivesTheGoneHorizon
// holds it to the gone horizon plus one hour.
const BucketMaxAge = bus.SessionBucketMaxAge

func WithSessionTTL(d time.Duration) SessionRegistryOption {
	return func(o *sessionRegistryOpts) { o.ttl = d }
}

// WithSessionMaxAge sets the maximum age the registry writes on the session bucket, at open and on
// every pass of its reaper (bus.SetKeyValueMaxAge, ParseSessionMaxAge). The default, and any
// non-positive value, writes none and leaves the bucket's own age exactly as it is. It is not the
// TTL the registry expires a cached row by: that is always the age the bucket really carries,
// read back after this one is written (SetTTL).
func WithSessionMaxAge(d time.Duration) SessionRegistryOption {
	return func(o *sessionRegistryOpts) { o.maxAge = d }
}

// WithLastSeenRetention sets how long after a session leaves the cache LastSeen still answers its
// final heartbeat. The default is LastSeenMemory (2 hours), longer than the gone horizon so that
// a caller told a session is gone can still say when it was last seen; any value shorter than the
// bucket's TTL is one TTL.
func WithLastSeenRetention(d time.Duration) SessionRegistryOption {
	return func(o *sessionRegistryOpts) { o.lastSeenRetention = d }
}

// WithSessionLiveWindow sets how long a session's last registration keeps it live (LiveWindow by
// default). A test makes it short to reach the unresponsive state without waiting out five
// minutes.
func WithSessionLiveWindow(d time.Duration) SessionRegistryOption {
	return func(o *sessionRegistryOpts) { o.liveWindow = d }
}

// WithSessionGoneHorizon sets how long past the live window an unresponsive session's record
// still stands before the session is gone (GoneHorizon by default).
func WithSessionGoneHorizon(d time.Duration) SessionRegistryOption {
	return func(o *sessionRegistryOpts) { o.goneHorizon = d }
}

// WithSessionLogger sets the logger the registry and its cache watcher write through. The listener
// passes its own, so their lines are JSON records with machine_id, as internal/store's are
// (store.WithLogger says why the listener never sets the default instead); without it they log
// where slog.Default() points.
func WithSessionLogger(log *slog.Logger) SessionRegistryOption {
	return func(o *sessionRegistryOpts) { o.log = log }
}

// WithSessionClock sets the registry's clock, time.Now by default: the time a heartbeat records,
// and the time a row's expiry and a last-seen record's retention are measured against. Tests move
// it past a session's TTL without waiting it out. The expiry timer runs on the registry's timer
// clock, the wall clock unless a test sets a fake (withSessionFakeClock).
func WithSessionClock(now func() time.Time) SessionRegistryOption {
	return func(o *sessionRegistryOpts) { o.now = now }
}

// WithSessionRequestWait sets the JetStream MaxWait of the handle OpenSessionRegistry opens and
// of its watcher's move (Rewatch). It bounds every bucket open, read, write, age update and cache
// watch the registry makes on it, sessionBucketRequestWait (10 s) unless a test sets it, except the
// delete-marker read of GetLatest on a key that is missing. That read waits the owning bus
// client's request wait (bus.WithRequestWait), or bus.RequestTimeout where none owns the connection.
// A test whose rows need each call answered sets the time left to its shared give-up here and on
// that client, so a call the server answers late is not ended at 10 s. A d of zero or less keeps
// sessionBucketRequestWait. No deployment sets it.
func WithSessionRequestWait(d time.Duration) SessionRegistryOption {
	return func(o *sessionRegistryOpts) {
		if d > 0 {
			o.requestWait = d
		}
	}
}

// WithSessionScanIdleTimeout sets how long a read of the session bucket may deliver nothing before
// it ends as timed out (kvwatch.WithScanIdleTimeout), in place of kvwatch.ScanIdleTimeout (10 s).
// A d of zero or less keeps that default. No deployment sets it: the listener's test build for
// e2e-refill.sh's interrupt(stop) phase does (cmd/listener, sessionScanIdleBuild), so the read that
// phase stops ends after 2 s.
func WithSessionScanIdleTimeout(d time.Duration) SessionRegistryOption {
	return func(o *sessionRegistryOpts) {
		if d > 0 {
			o.scanIdle = d
		}
	}
}

// WithSessionRereadDelay sets how long the session registry's watcher waits before it reads the
// bucket again after a read that timed out (kvwatch.WithRereadDelay), in place of kvwatch's 5 s. A
// d of zero or less keeps that default. No deployment sets it: the listener's test build for
// e2e-refill.sh's interrupt(stop) phase does (cmd/listener, sessionRereadDelayBuild), so the read
// again after the stopped one begins 500 ms after it timed out.
func WithSessionRereadDelay(d time.Duration) SessionRegistryOption {
	return func(o *sessionRegistryOpts) {
		if d > 0 {
			o.rereadDelay = d
		}
	}
}

// cachedSession is a SessionEntry plus its local expiry deadline. JetStream
// MaxAge TTL expiry is NOT delivered as a watcher delete event, so the registry
// enforces the TTL locally: a read reports an entry past expiresAt as absent, and
// the expiry timer removes it from the cache at that deadline (expireDue).
type cachedSession struct {
	entry     SessionEntry
	expiresAt time.Time // zero means never expires (ttl <= 0)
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

// SessionRegistry is a cache-backed view of the envoy_sessions KV bucket. A
// long-lived WatchAll() goroutine keeps an in-memory cache in sync so List()
// and Get() answer from memory with no per-key JetStream round-trips. The old
// implementation did kv.Keys() then a sequential kv.Get() per key, which took
// 12s+ with ~83 sessions over a ~150ms Tailscale RTT and timed out
// GET /v1/sessions. This mirrors store.Registry, which already solved the same
// problem for the interest registry.
//
// Every watcher the registry's watcher installs reads the whole bucket again (kvwatch.Cache): the
// cache keeps every row through the read and removes the rows the read found no evidence of only
// once it completes (sessionCache), so a list served during the read is the copy it had.
type SessionRegistry struct {
	now func() time.Time
	// clock arms the expiry timer; nil, as in a registry built from a struct literal, is the wall
	// clock (armExpiryLocked).
	clock envoyclock.Clock
	// liveWindow and goneHorizon are the windows this registry judges a record's age against
	// (StateOf); zero, as in a registry built from a struct literal, means the package's own
	// (windows). Both are fixed when the registry is opened, so no lock covers them.
	liveWindow  time.Duration
	goneHorizon time.Duration
	// lastSeenRetention is WithLastSeenRetention's value; zero, as in a registry built from a
	// struct literal, means one TTL (retention).
	lastSeenRetention time.Duration
	// conn and js are the connection and the JetStream context on it that the bucket was opened
	// through, which the maximum age is written through (applyMaxAge), and maxAge is
	// WithSessionMaxAge's value, zero when the deployment sets none and the bucket's own age
	// stands. All three are fixed when the registry is opened, and a registry built from a struct
	// literal, which only a test does, has none of them and writes no age.
	conn   *nats.Conn
	js     nats.JetStreamContext
	maxAge time.Duration

	mu sync.RWMutex
	// ttl is the bucket's MaxAge, the lifetime of a row's local expiry and of a last-seen record,
	// and nothing to do with a session's state, which its own registration time decides (StateOf).
	// A read of a bucket with another MaxAge moves it (sessionCache.BeginRead), and so does the
	// listener when a pass of its reaper reads one (SetTTL).
	ttl time.Duration
	// cache is the copy of the bucket: its rows, revision fence, marks and read epoch
	// (kvwatch.Copy), which every write site reaches through. A row it removes keeps its last
	// heartbeat in lastSeen (removedLocked), and one it stores drops it (storedLocked). Its rows
	// are pointers so that a changed TTL can move every deadline in place with no row copied and
	// no record decoded again (SetTTL).
	cache    kvwatch.Copy[*cachedSession]
	lastSeen map[string]lastSeenSession
	// followingSince is when the read that last restored following swept the copy
	// (sessionCache.CompleteRead), and the zero time until the first one does, as in a registry
	// built from a struct literal, which has no watcher and so misses no record. No row left the
	// live view before it: a deadline that passed while the copy did not follow its bucket is no
	// evidence that the session ended, since the copy could not see the heartbeats that renewed
	// it either, so the retention of such a row's last heartbeat runs from here (departedLocked).
	followingSince time.Time

	// expiries holds the deadline of each cached row and of each lastSeen record, earliest first;
	// expiryIndex finds an id's item so a write moves it in place. expiryTimer is armed for
	// expiryArmedFor, the earliest deadline when it was last armed, and runs expireDue. A registry
	// built from a struct literal starts with none of them (scheduleLocked).
	expiries       expiryHeap
	expiryIndex    map[expiryKey]*expiryItem
	expiryTimer    envoyclock.Timer
	expiryArmedFor time.Time

	// watcher feeds the cache from the session bucket and holds the handle the registry writes
	// through. Once a read has completed the cache is consistent with the bucket.
	watcher *kvwatch.Watcher

	log *slog.Logger

	// changeMu guards onChange, onLapse and onDelete, the functions OnChange, OnLapse and OnDelete
	// registered, each by its registration number.
	changeMu   sync.Mutex
	onChange   map[uint64]func(Change)
	onLapse    map[uint64]func(sessionID string)
	onDelete   map[uint64]func(sessionID string)
	nextChange uint64

	// changed is every change the work under r.mu made, lapsed every session whose entry it
	// dropped at its deadline or for lack of evidence in a completed read (lapsedLocked,
	// sweptLocked), and deleted every session whose entry a delivered delete or purge marker
	// removed while no delete of this registry's own was in flight for it (sessionCache.Apply).
	// unlockAndNotify reports them once the lock is released. Guarded by r.mu.
	changed []Change
	lapsed  []string
	deleted []string
	// ownDeletes counts, by session, the deletes of this registry's own in flight, from before the
	// bucket call that can send each one's delete until it has fixed the copy or returned any other
	// way (beginOwnDeleteLocked, endOwnDelete). Guarded by r.mu.
	ownDeletes map[string]int

	// leaderSeam is a test-only, per-session override of the leader read StoredByWriter makes
	// (bus.KeyValue.NewestFromLeader). Its zero value, the production value, overrides nothing, so
	// every StoredByWriter reads the bucket's stream leader; a cmd/listener handler test installs
	// overrides through SetStoredByWriterSeamForTest (testhooks.go).
	leaderSeam storedByWriterSeam
}

// Change is one change of a session's cached entry, as OnChange reports it: the session, the entry
// the cache held for it before the change, nil where it held none (an entry it first loads), and
// the entry the change left, nil where the change removed it. Both point into rows the cache no
// longer changes, and are for reading only.
type Change struct {
	SessionID string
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
// concurrently and out of revision order, so a caller that acts on the session's current state reads
// it (Get) rather than trusting the order of its calls, and changed must not block. stop
// unregisters it.
func (r *SessionRegistry) OnChange(changed func(Change)) (stop func()) {
	return addHook(r, &r.onChange, changed)
}

// OnLapse registers lapsed to be called with a session's id after the cache drops the session's
// entry without a delete: at its deadline, the bucket's maximum age (expireDue, PruneLapsed), or
// when a completed read finds no record or delete/purge marker (sweptLocked). Every such read
// removal reports a lapse, regardless of the cached deadline: the server and local clocks have
// no declared skew bound. A read may therefore report one after a bucket recreation or restore,
// or after an outage long enough for a delete marker to expire, as well as after MaxAge expiry.
// A delivered delete or purge raises no lapse: it reaches OnDelete, when it removed an entry while
// no delete of this registry's own was in flight for the session, and OnChange. This registry's
// own delete and an eviction of a malformed value report only OnChange. A caller whose work
// normally goes with a session's delete, such as its consumer's delete, hears here of the records
// no delete took, and from OnDelete of the deletes another listener made.
//
// lapsed runs as OnChange's functions run: outside the registry's lock, on the goroutine that
// dropped the entry, the watcher's, the expiry timer's or a caller's of PruneLapsed, and it must
// not block. For the work of one hold of the lock it runs before OnDelete's and OnChange's
// functions do, so a lapse reported to OnChange has reached OnLapse already. stop unregisters it.
func (r *SessionRegistry) OnLapse(lapsed func(sessionID string)) (stop func()) {
	return addHook(r, &r.onLapse, lapsed)
}

// OnDelete registers deleted to be called with a session's id after a delete or purge marker the
// watcher delivered removed the session's cached entry while this registry had no delete of its
// own in flight for the session (beginOwnDeleteLocked): a delete another listener made, whose work
// that listener may not have finished. A caller whose work goes with a session's delete, such as
// its consumer's delete, hears here of the deletes it did not make. Nothing else reports here: a
// lapse (OnLapse), a completed read's removal, an eviction of a malformed value or of a put that
// is not its key's registration, a marker for a key the copy held no entry for, and this
// registry's own delete (Delete, DeleteIf, the reaper's), whose marker the watcher can deliver
// before that delete has fixed the copy itself.
//
// deleted runs as OnChange's functions run: outside the registry's lock, on the watcher's
// goroutine, and it must not block. For the work of one hold of the lock it runs after OnLapse's
// functions and before OnChange's, so a delete reported to OnChange has reached OnDelete already.
// stop unregisters it.
func (r *SessionRegistry) OnDelete(deleted func(sessionID string)) (stop func()) {
	return addHook(r, &r.onDelete, deleted)
}

// addHook adds f to hooks, r's OnChange's, OnLapse's or OnDelete's, under a registration number
// of its own, and returns the function that removes it.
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

// PruneLapsed drops every cached entry whose deadline has passed, calling OnLapse's and OnChange's
// functions for each, instead of leaving each one to the expiry timer that holds its deadline
// (expireDue): a caller that must see a lapse promptly calls it on its own ticker. It removes an
// entry exactly as that timer would, through the copy's own removal (kvwatch.Copy.Remove), so the
// timer's item for it finds the entry gone and does nothing, and a deadline the heap never held (an
// entry a test placed in the cache itself) is dropped here too. While the copy does not follow its
// bucket it drops nothing, as that timer pops nothing: the copy could not see the heartbeats that
// renewed those rows either, so a deadline that passed there is no lapse. List answers the entries
// that remain, the sessions that are live.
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

// callHooks calls the functions hooks holds, r's OnChange's, OnLapse's or OnDelete's, for each of
// events: OnChange's are called with each change, the others with each session's id. Callers must
// not hold r.mu.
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

// changedLocked records change as made by the work under way, for unlockAndNotify to report once
// the lock is released. Callers hold r.mu for writing.
func (r *SessionRegistry) changedLocked(change Change) {
	r.changed = append(r.changed, change)
}

// lapsedLocked records change as made by the work under way and its session as dropped at its
// lapse (expireDue, PruneLapsed), for unlockAndNotify to report to OnLapse's functions too.
// Callers hold r.mu for writing.
func (r *SessionRegistry) lapsedLocked(change Change) {
	r.lapsed = append(r.lapsed, change.SessionID)
	r.changedLocked(change)
}

// unlockAndNotify releases r.mu and calls OnLapse's functions for every session whose entry the
// work under that lock dropped at its deadline or for lack of evidence in a completed read
// (lapsedLocked, sweptLocked), then OnDelete's for every session whose entry a delivered delete or
// purge marker removed while no delete of this registry's own was in flight for it
// (sessionCache.Apply), then OnChange's for every change that work made: each row the copy
// stored or removed for the bucket's sake and each the cache removed itself at its lapse. Every
// write site defers it in place of r.mu.Unlock, so no path changes the copy without reporting it.
// Callers hold r.mu for writing.
func (r *SessionRegistry) unlockAndNotify() {
	changed, lapsed, deleted := r.changed, r.lapsed, r.deleted
	r.changed, r.lapsed, r.deleted = nil, nil, nil
	r.mu.Unlock()
	callHooks(r, &r.onLapse, lapsed)
	callHooks(r, &r.onDelete, deleted)
	callHooks(r, &r.onChange, changed)
}

// OpenSessionRegistry opens the session bucket on conn, raises its copies to the registry's
// (bus.EnsureKeyValue) within ctx, and starts its cache. The session bucket is one a listener
// copies, so a missing one is bus.ErrBucketMissing, except on a connection a test fixture marked
// as its own (bus.CreateCopiedBucketsOn), where the open creates it with the registry's
// configuration.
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
	// The deployment's maximum age is written before the bucket's own is read, so the TTL below is
	// the age the bucket carries from here on. A bucket created by an older build at the 5-minute
	// default is raised here, and a record then stands past the gone horizon instead of being
	// dropped while its session is only unresponsive.
	if _, err := bus.SetKeyValueMaxAge(ctx, conn, js, bus.SessionBucket, opts.maxAge); err != nil {
		return nil, err
	}
	// Expire against the bucket's real MaxAge, not the hardcoded default. If the
	// envoy_sessions bucket was created with a different TTL (an older build, a
	// config change), expiring against opts.ttl would either hide live sessions
	// or surface expired ones. Status() is one round-trip; fall back to the
	// configured ttl if it fails or reports no TTL. Every read of the bucket adopts its MaxAge
	// again (sessionCache.BeginRead), so a bucket recreated with another TTL expires by its own.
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
	}
	r.cache = newSessionCopy(r)
	watchOptions := []kvwatch.Option{kvwatch.WithLogger(opts.log), kvwatch.WithRequestWait(opts.requestWait)}
	if opts.scanIdle > 0 {
		watchOptions = append(watchOptions, kvwatch.WithScanIdleTimeout(opts.scanIdle))
	}
	if opts.rereadDelay > 0 {
		watchOptions = append(watchOptions, kvwatch.WithRereadDelay(opts.rereadDelay))
	}
	r.watcher = kvwatch.New("session registry", kv, sessionCache{r}, watchOptions...)
	// The watcher populates the cache asynchronously. A synchronous Keys()+per-key Get() loop
	// blocks for seconds when the KV stream leader is on a remote node.
	r.watcher.Start()
	return r, nil
}

// newSessionCopy is the copy of the session bucket r keeps: the one place its rows are decoded and
// the one place what it records beside them is kept in step (storedLocked, removedLocked,
// sweptLocked).
func newSessionCopy(r *SessionRegistry) kvwatch.Copy[*cachedSession] {
	return kvwatch.NewCopy(kvwatch.Rows[*cachedSession]{
		Decode: r.decodeLocked, Stored: r.storedLocked, Removed: r.removedLocked, Swept: r.sweptLocked,
	})
}

// Ping verifies the session KV bucket is reachable AND the cache watcher is
// still alive. It uses kv.Status() (one round-trip) so /healthz and the
// self-health monitor stay fast — they must never iterate keys. A dead watcher
// is reported so /healthz exposes the stale cache while NATS reconnects.
func (r *SessionRegistry) Ping() error {
	if err := r.watcher.Check(); err != nil {
		return err
	}
	return r.watcher.Err()
}

// Rewatch moves the cache's watcher and the handle the registry writes through to conn
// (kvwatch.Watcher.Rewatch), waiting on nothing past ctx, the reconnect hook's run.
func (r *SessionRegistry) Rewatch(ctx context.Context, conn *nats.Conn) error {
	return r.watcher.Rewatch(ctx, conn)
}

// Servable reports whether the copy List answers from can be served (kvwatch.Watcher.Servable):
// nil once a read of the bucket has completed and the copy follows it, or stopped following it no
// longer ago than the stale bound, and kvwatch.ErrRefilling otherwise. It reads the watcher's
// state only, never the cache.
func (r *SessionRegistry) Servable() error {
	return r.watcher.Servable()
}

// NeedsRead reports whether the copy does not follow its bucket with no read under way to make it,
// which only a Rewatch repairs (kvwatch.Watcher.NeedsRead).
func (r *SessionRegistry) NeedsRead() bool {
	return r.watcher.NeedsRead()
}

// Disconnected says the connection the cache's watcher reads through was lost
// (kvwatch.Watcher.Disconnected).
func (r *SessionRegistry) Disconnected() {
	r.watcher.Disconnected()
}

// following reports whether the copy follows its bucket (kvwatch.Watcher.Following). A registry
// built from a struct literal, which only a test does, has no watcher and so misses no record: its
// rows expire by their deadlines alone.
func (r *SessionRegistry) following() bool {
	return r.watcher == nil || r.watcher.Following()
}

// judgedAtLocked is the moment a listing or count with AtStaleEpisodeStart judges a row's state at
// (judgedForLocked, StateOf), for a reading taken at now. While the copy is served without
// following its bucket - a read under way, or a disconnect before one, inside the stale bound - it
// is the moment the copy stopped following, the start of its stale episode
// (kvwatch.Watcher.StaleEpisode), so those two drop no row for age while a re-read runs: a row that
// read live then still reads live to them until a read completes. The watcher says when the episode
// began and whether the copy is served in one reading, so a disconnect during a read's completion,
// which leaves the episode running, keeps that moment. Otherwise it is now: while the copy follows,
// while a cold copy has completed no read yet (StaleEpisode reports it not servable), and once the
// copy is refused past the stale bound: a caller that asks Servable first answers nothing then, but
// one that does not, or whose listing comes after the bound passed since it asked, would otherwise
// read a session live for as long as no read completes. A row the read delivers, or a write the
// copy takes meanwhile, carries a later registration and reads live by its own. A registry built
// from a struct literal, which only a test does, has no watcher and judges at now. Callers hold
// r.mu.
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

// logger is the logger WithSessionLogger set, or the default one.
func (r *SessionRegistry) logger() *slog.Logger {
	if r.log == nil {
		return slog.Default()
	}
	return r.log
}

// sessionCache is the registry as the cache its watcher feeds (kvwatch.Cache). The hooks are its
// own type's, not the registry's methods, so nothing but the watcher calls them.
type sessionCache struct{ r *SessionRegistry }

// BeginRead starts a read of the session bucket (kvwatch.Copy.BeginRead) with the bucket's MaxAge
// as the ttl when it has one, so a bucket recreated with another TTL expires its rows by its own.
// Every row stays.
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
// (beginOwnDeleteLocked), whose marker it can be. A record BeforeMoveHeard takes is applied when
// that hook applies it, and not here.
func (c sessionCache) Apply(entry kvwatch.Entry, _ kvwatch.Read) {
	if hold := BeforeMoveHeard; hold != nil && hold(entry.Key, func() { c.apply(entry) }) {
		return
	}
	c.apply(entry)
}

// apply is Apply's work, under the registry's lock: the cache takes entry, and every OnChange
// function hears it once that lock is released.
func (c sessionCache) apply(entry kvwatch.Entry) {
	r := c.r
	r.mu.Lock()
	defer r.unlockAndNotify()
	// held is whether a marker finds an entry to remove; a put is no delete.
	held := false
	if entry.Op != kvwatch.OpPut {
		_, held = r.cache.Get(entry.Key)
	}
	if err := r.cache.Delivered(entry); err != nil {
		r.logger().Warn("session registry watcher evicted malformed value", slog.String("key", entry.Key), slog.Uint64("revision", entry.Revision), slog.String("error", err.Error()))
	}
	if held && r.ownDeletes[entry.Key] == 0 {
		// A marker older than the entry's revision is fenced out and removes nothing.
		if _, kept := r.cache.Get(entry.Key); !kept {
			r.deleted = append(r.deleted, entry.Key)
		}
	}
}

// BeforeMoveHeard, when not nil, is offered each record the session cache's watcher delivers, by
// the session it is keyed by, before the cache applies it; nil, as everywhere but the listener's
// observation build, applies each record at once. It answers true when it takes the record: the
// cache then leaves the record unapplied, with every reader (Get, List, OnChange) still answering
// the session's earlier entry, until the hook calls apply, once, from a goroutine of its own. It
// answers false to have the cache apply the record at once. It runs on the watcher's goroutine and
// outside the registry's lock, so it must not block: a record it takes waits in the hook, and every
// other session's records apply meanwhile. A record that a whole read of the bucket delivers counts
// as that read's evidence of the session only once it is applied, so a read that completes while
// the hook holds the session's record removes the session's entry. The listener's observation build
// sets it before the registry opens (cmd/listener's relay-before-move-heard barrier), so no
// watcher reads it while it is written.
var BeforeMoveHeard func(sessionID string, apply func()) bool

// CompleteRead removes every row and fence entry the read found no evidence of: the bucket no
// longer holds that session. Each removed row keeps its last heartbeat and its retention deadline
// (removedLocked), and reports one lapse as well as one change (sweptLocked), whatever its cached
// deadline says. The copy follows its bucket from here (kvwatch.Watcher.finishRead calls this
// and only then records that it does), so a row retained past its deadline while the copy did not
// follow leaves the live view no earlier than this read (departedLocked). Rows the read keeps are
// judged against their age again from now. A recreated bucket's first read reports the rows of
// the bucket that went gone too, since the copy keeps them until this sweep.
func (c sessionCache) CompleteRead(kvwatch.Read) {
	r := c.r
	r.mu.Lock()
	defer r.unlockAndNotify()
	r.followingSince = r.now()
	r.cache.CompleteRead()
}

// decodeLocked is the row a put record of the bucket, delivered or read, leaves in the cache, with
// its local expiry measured from the record's Created (expiryFor). A record that is not the
// registration of its key (DecodeEntry) is an error, as
// one that does not decode is: the copy keeps no row for it and evicts the row it held
// (kvwatch.Rows.Decode), its caller logs it, and every read answers the session as having no
// record — Lookup gone, Get and Refresh nats.ErrKeyNotFound, List without it — so no reader takes
// another session's machine or projects from a record copied under this key.
//
// A record older than the row the copy removed at its deadline needs no test of its own here: the
// copy keeps that key's revision in its fence when it removes a row for the cache's own reasons
// (kvwatch.Copy.Remove), and drops the fence only at a completed read that found the bucket no
// longer holds the key, so such a replay is fenced out before it is decoded. A record the copy
// does keep is answered absent once it is past its deadline (Get) and removed at it (expireDue).
// Callers hold r.mu.
func (r *SessionRegistry) decodeLocked(entry kvwatch.Entry) (*cachedSession, bool, error) {
	item, err := DecodeEntry(entry.Key, entry.Value)
	if err != nil {
		return nil, false, err
	}
	return &cachedSession{entry: item, expiresAt: r.expiryFor(entry.Created, item.UpdatedAt)}, true, nil
}

// expiryFor computes the local TTL deadline for a cached entry. It prefers the
// KV revision's Created() timestamp (the JetStream MaxAge clock), falling back
// to the SessionEntry.UpdatedAt set by Put when no KV metadata is available
// (the write-through path). A non-positive ttl disables local expiry. Callers hold r.mu.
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

// StopWatch retires the cache's watcher for a shutdown (kvwatch.Watcher.Stop).
func (r *SessionRegistry) StopWatch() {
	r.watcher.Stop()
}

// EndWatch ends the cache's watchers at shutdown, within ctx, while the connection still carries
// requests (kvwatch.Watcher.End).
func (r *SessionRegistry) EndWatch(ctx context.Context) {
	r.watcher.End(ctx)
}

// WaitForCacheReady blocks until the watcher has delivered every existing session, or until ctx
// is done. Callers bound ctx; on error the caller logs and proceeds (fail open): Put write-through
// keeps local sessions visible and /healthz exposes an unavailable registry.
func (r *SessionRegistry) WaitForCacheReady(ctx context.Context) error {
	return r.watcher.WaitReady(ctx)
}

// WaitForCompleteRead blocks until a read of the watcher has delivered every session
// (kvwatch.Watcher.WaitComplete), or until ctx is done. A scan that timed out, which releases
// WaitForCacheReady, does not release it, so a caller that must judge every session - the
// known-session store's start pass (cmd/listener's knownTouchSessions) - waits on this. A watcher
// that ended or stopped ends it with its own error.
func (r *SessionRegistry) WaitForCompleteRead(ctx context.Context) error {
	return r.watcher.WaitComplete(ctx)
}

// TTL returns the maximum age of the backing session bucket, the backstop the registry expires a
// cached row by. It is not the window a session's state is measured in (LiveWindow).
func (r *SessionRegistry) TTL() time.Duration {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.ttl
}

// SetTTL moves the bucket's maximum age the registry expires its rows by, for a caller that has
// just read one from the bucket itself. Every cached row's deadline moves with it, by the same
// amount, so each still stands one TTL from the moment its record was written: the registry keeps
// no other record of that moment, and decoding every row again to find it would cost a read of
// the whole bucket. A row whose new deadline has already passed is not removed here; it is
// scheduled like any other, and the expiry timer takes it at once through the one path that
// removes an expired row (expireDue), which keeps its last heartbeat for the retention and its
// revision in the fence. While the copy does not follow its bucket that timer expires nothing, so
// such a row waits for the read that restores following, as every other expiry does.
//
// A non-positive TTL turns local expiry off: the rows lose their deadlines and stay until a
// record or a completed read removes them.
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

// windows is the live window and the gone horizon this registry judges a record's age against:
// the options' values, and the package's own for a registry built from a struct literal, which
// only a test does. Both are fixed when the registry is opened, so no lock covers them.
func (r *SessionRegistry) windows() (live, horizon time.Duration) {
	return cmp.Or(r.liveWindow, LiveWindow), cmp.Or(r.goneHorizon, GoneHorizon)
}

// stateOf is entry's state on this registry's windows (StateOf).
func (r *SessionRegistry) stateOf(entry SessionEntry, now time.Time) State {
	live, horizon := r.windows()
	return StateOf(entry, now, live, horizon)
}

// Windows is the live window and the gone horizon this registry judges a record's age against,
// for a caller that must measure a session's age by the same windows: the listener's role-claim
// reaper gives a restored claim's holder one live window to register again, since that is how
// long a registration keeps a session live here.
func (r *SessionRegistry) Windows() (live, horizon time.Duration) {
	return r.windows()
}

// EntryState is entry's state on this registry's windows, as of now, for a caller holding a record
// it read itself: a role resolution's holder record, from the cache or the bucket alike
// (roles.ResolveHolder), a record a session lookup read from the bucket when the cache held none or
// one it did not accept, a role predecessor's record read from the bucket stream's leader, and the
// registration GET /v1/registry/<id> answers. A caller naming a session asks Lookup, which reads
// the record and judges it together.
func (r *SessionRegistry) EntryState(entry SessionEntry) State {
	return r.stateOf(entry, r.now())
}

// applyMaxAge writes the deployment's maximum age on the bucket when it has one (WithSessionMaxAge)
// and then adopts the age the bucket really carries, so a raise or a rollback another process made
// reaches this registry within one call and with no restart (SetTTL). The write is skipped on a
// registry built from a struct literal, which has no JetStream context, and on one whose
// deployment sets no age, which leaves the bucket's own standing.
//
// A write answers with the age the bucket carries once it has run (bus.SetKeyValueMaxAge), so
// only the registry that writes none reads the bucket's status for it: one stream read a pass,
// not two.
//
// It adopts only a positive age, as the open-time read does: a status read that reports none is
// as likely a bucket this build did not create as one that truly keeps its records for good, and
// turning local expiry off on that word would keep every row of a recreated bucket for the life
// of the process.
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

// adoptMaxAge expires cached rows by age, the bucket's own backstop, when that age is positive
// and is not the one this registry already runs with.
func (r *SessionRegistry) adoptMaxAge(age time.Duration) {
	if age > 0 && age != r.TTL() {
		r.SetTTL(age)
	}
}

// retention is how long after a session leaves the cache its lastSeen record is kept:
// WithLastSeenRetention's value, and never less than one TTL, so a registry built from a struct
// literal keeps it one TTL. It means nothing when the TTL is not positive: then nothing expires
// and no record is kept. Callers hold r.mu.
func (r *SessionRegistry) retention() time.Duration {
	return max(r.lastSeenRetention, r.ttl)
}

// CacheReady reports whether the cache is ready (kvwatch.Watcher.Ready). Observability for
// /healthz; it does not iterate keys, so it never hangs.
func (r *SessionRegistry) CacheReady() bool {
	return r.watcher.Ready()
}

// CacheSize returns the number of cached sessions. Observability only; reports
// the raw count, including expired entries the expiry timer has not removed yet.
func (r *SessionRegistry) CacheSize() int {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.cache.Len()
}

// LiveCount returns the number of live sessions List would answer under the same options, counted
// under the shared lock with no list built: the rows that read live at the moment the options name
// (judgedForLocked). It counts no unresponsive row, with or without IncludeUnresponsive, whatever
// the bucket's maximum age is — with a maximum age far longer than the live window, the rows that
// have not expired are every row the bucket holds, and counting those would report a box full of
// stalled sessions as a box full of working ones.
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

// WatchErr is the cache watcher's terminal error, or nil while it runs, so the listener can tell a
// rebuildable dead cache from a transient KV timeout.
func (r *SessionRegistry) WatchErr() error {
	return r.watcher.Err()
}

// Put is PutWithin with no deadline of its own, for a caller that answers no request and so has no
// use for the revision the write landed at or the registration time it stamped, and no series to
// count its writes on.
func (r *SessionRegistry) Put(sessionID string, entry SessionEntry) error {
	_, _, err := r.PutWithin(context.Background(), sessionID, entry, nil)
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
// replaced. The entry written carries the gap mark of the registration it replaces
// (SessionEntry.RepositoryGap), whatever entry's own field says (write), and its told resume point
// (SessionEntry.ToldResumeGap) where entry records none: only a registration whose answer told a
// resume point's gap records one, so every other write, a heartbeat's among them, keeps the point
// its session was told. It also carries the fields this build does not know of a registration
// bound to sessionID (stampClaim). Every other field is entry's, so against another listener's
// write it is last-writer-wins, as it always was.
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
// It answers revision, the revision the entry landed at, and updatedAt, the registration time the
// write that landed stamped on the entry (SessionEntry.UpdatedAt, Unix milliseconds), and 0 for
// both with an error. cmd/listener's subscribeHandler renews the session's role claims at that
// time (store.Registry.RenewRoleClaims), so a claim's renewal is the very time a role lookup judges
// its holder's registration by. sent is the series the caller counts this write's attempts on, nil
// for none: each compare-and-swap it sends, a refused one and a retry after it included, counted
// as it is sent (write, writeEntryAt).
func (r *SessionRegistry) PutWithin(ctx context.Context, sessionID string, entry SessionEntry, sent bus.Sent) (revision uint64, updatedAt int64, err error) {
	return r.write(ctx, sessionID, func(cur SessionEntry, found bool, now int64) SessionEntry {
		next := stampClaim(sessionID, cur, found, entry, now)
		if next.ToldResumeGap == nil && found {
			next.ToldResumeGap = cur.ToldResumeGap
		}
		return next
	}, sent)
}

// PutSettingTold is PutWithin writing entry's told resume point (SessionEntry.ToldResumeGap) as it
// is, none included, where the stored registration still records recorded, compared by value: a
// registration whose earlier write recorded that point as told, and whose answer then tells no gap
// from it, sets back the point that write replaced (cmd/listener's registerPass), so a later
// registration with the point is compared again rather than read as told. Where another write
// since recorded another point, or none, the write keeps the stored one, as that write's answer
// told it.
func (r *SessionRegistry) PutSettingTold(ctx context.Context, sessionID string, entry SessionEntry, recorded *ToldResumePoint, sent bus.Sent) (revision uint64, updatedAt int64, err error) {
	return r.write(ctx, sessionID, func(cur SessionEntry, found bool, now int64) SessionEntry {
		next := stampClaim(sessionID, cur, found, entry, now)
		if found && !sameToldPoint(cur.ToldResumeGap, recorded) {
			next.ToldResumeGap = cur.ToldResumeGap
		}
		return next
	}, sent)
}

// sameToldPoint reports whether two told resume points name the same stream and sequence, none
// being the same as none.
func sameToldPoint(a, b *ToldResumePoint) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

// write writes sessionID's registration by compare-and-set on its KV revision, so a write another
// listener made between this one's read and its write is never overwritten. merge computes the value
// to write from the stored registration (found false when there is none) and the time, and the value
// written carries the stored registration's gap mark (SessionEntry.RepositoryGap), none where there
// is none, whatever merge answers: the mark is not write's to change (SetRepositoryGap and
// ClearRepositoryGap raise and clear it, and PutClearingGap writes it empty over a record no
// writer's stands for), so a registration written over an entry never clears a mark no frame has
// carried, nor raises one no withheld event owes, and a mark another listener set since this one's
// read refuses the write, which carries that mark on its next attempt. The told resume point
// written (SessionEntry.ToldResumeGap) is merge's: PutWithin's keeps the stored one where its
// entry records none, and PutSettingTold's writes its entry's where the stored entry still records
// the point its caller names. The value written names sessionID (SessionEntry.SessionID), and one
// that names no machine is refused with ErrEntryUnbound before anything is written, since
// DecodeEntry reads such a record as no registration.
// The first attempt merges onto the cache. A cache miss, or a write the bucket refuses because the
// revision moved (another listener wrote, or MaxAge removed the key under a cached revision), reads
// the bucket entry and merges onto that (readStored): Update at the revision of the key's newest
// entry, the stored value's, a delete marker's when a deregistration or a reap ended the
// registration, or 0 when the key holds no entry at all. Every read after a refused write is the
// bucket stream's leader's (readLatest). After entryWriteLosses refused writes it returns
// ErrWriteConflict, having written nothing. It answers the revision the write that landed stored
// the entry at and that entry's UpdatedAt (PutWithin says what a caller does with each), and 0, 0
// with every error.
//
// The first attempt's record, the cache's or a direct get's, cannot be told from a RePublish whose
// body names the key, a machine, a time and projects, and the write can land at that record's
// revision on any listener: the copy holds each record at the sequence its watcher delivered it at,
// the one it is stored at (kvwatch.Copy.FenceFor), and so does an edge listener's direct get, a
// stream message get. Another listener's direct get reports a RePublish at its source stream's
// sequence, from the Nats-Sequence header it carries first, so a write at that is refused and the
// next attempt reads the leader, which answers it as no record. Where the write lands, the
// registration carries that record's gap mark, which every relay reads (cmd/listener's
// sessionRelays.owedRepositoryGap): the session's next frame then carries a false gap marked
// repository_withheld, and the mark is cleared once that frame is sent (repositoryGapSent). The
// keys this build does not know ride only from a record bound to the key, one naming it and a
// machine (stampClaim), so a RePublish whose body names no key carries none. Every other field
// written is the registration's own, and a role claim's refresh, which decides from the leader's
// read and writes at its revision, carries nothing of such a record (PutClearingGap).
//
// Each bucket call waits no longer than ctx (bus.BoundedOn). A write ctx abandoned may still land after
// this answer. That is safe: it is a compare-and-set on the very entry it read, a marker or no entry
// included, so it replaces only that entry and never a write or a delete that landed since, and it
// writes the entry the caller's retry merges again. A create would not be: refused over a marker,
// nats.go's Create updates at the marker's revision (nats.go@v1.55.0 kv.go:729-739), so a write that
// read no registration and landed after a deregistration's delete would bring the entry back. The
// write reaches the cache through the handle's epoch (kvwatch.Copy.Put), so a write made through a
// handle on a bucket since recreated is dropped rather than fencing out the new bucket's rows.
// It answers the revision the write landed at beside that UpdatedAt; sent is passed to each attempt
// (writeEntryAt).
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

// cachedEntry is sessionID's live cached registration and the revision the copy's fence holds for
// it, read through a handle of epoch. An entry past its deadline reads as absent, as Get, Refresh
// and RefreshFromLeader report it, and so does one whose revision belongs to another epoch, so the
// write reads the bucket and writes at the revision it finds there.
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

// CachedWithRevision returns the current cached writer's entry and its bucket revision without
// a read. A caller retaining its own write checks the revision before keeping the entry's
// immutable unknown fields and gap mark.
func (r *SessionRegistry) CachedWithRevision(sessionID string) (SessionEntry, uint64, bool) {
	_, epoch := r.watcher.Handle()
	return r.cachedEntry(epoch, sessionID)
}

// readStored reads sessionID's registration from the bucket, within ctx (readLatest, from the
// bucket stream's leader where fromLeader asks it), and applies it to the cache as a delivered
// record is applied (kvwatch.Copy.Apply: the read answers only a stored value, never a delete
// marker). revision is the revision the read reports for the key's newest entry: the stored
// value's, a delete or purge marker's when that is the newest entry, and 0 when the key holds no
// entry at all. write reads for a write and writes at that revision, so it lands only over what
// this read found. A direct get reports a value or a marker the server copied under the key at its
// source's sequence, from the Nats-Sequence header the copy carries first, so the bucket refuses
// the write at it, and write's next pass reads the leader, which reports the sequence a message is
// stored at (bus.KeyValue.NewestFromLeader). A value that does not decode as sessionID's
// registration (DecodeEntry, which refuses, among others, a value that is no JSON, one naming
// another key the server copied under this one, and one naming this key but no machine, no
// registration time or no projects, as the server's copy of the session's own interest row does)
// is found false, as the cache, which evicts it, sees no registration either, and so is a put the
// server wrote, which only the leader's read tells apart (readLatest): write replaces either at
// the sequence it is stored at, carrying no mark and no field of it.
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

// readLatest reads sessionID's newest entry from the bucket through kv, waiting no longer than ctx
// and ending at the loss of the connection the read went out on (bus.BoundedOn), as
// bus.KeyValue.GetLatest answers it: the stored value and its revision, or nats.ErrKeyNotFound
// with a delete or purge marker's revision, or with 0 for a key that holds no entry at all. Any
// other error is the read's. fromLeader reads it from the bucket stream's leader
// (bus.KeyValue.GetLatestFromLeader), which holds every write the bucket took, rather than by a
// direct get, which any copy near enough to current answers (Refresh): a write that lost to
// another reads so, since a copy that keeps answering a write behind would hand it the revision it
// just lost on, and would spend the write's bound of lost writes (entryWriteLosses). The leader's
// read also reports a put the server wrote as no entry, at the sequence it is stored at: a record
// the server stored carries another stream's first Nats-Sequence header, so a direct get's
// revision fences a write out for good, and only the leader's read carries the headers that tell
// it from a writer's record. The leader read is bounded as the direct get is: nats.go fails no
// request its connection drops, so a leader read lost with its connection would otherwise hold the
// write that lost until ctx ends.
func readLatest(ctx context.Context, kv bus.KeyValue, sessionID string, fromLeader bool) (bus.LatestEntry, error) {
	read, _, err := bus.BoundedOn(ctx, kv, func() (bus.LatestEntry, error) {
		if fromLeader {
			return kv.GetLatestFromLeader(ctx, sessionID)
		}
		return kv.GetLatest(sessionID)
	})
	return read, err
}

// writeEntryAt is the one write of sessionID's entry every write of it sends (write,
// PutClearingGap, rewriteStoredEntry): entry, with the keys this build does not know that its
// caller put in it (SessionEntry.unknown, encodeSessionEntry), each caller deciding which keys of
// the record it read it keeps, written as an Update at revision, the revision of the key's
// newest entry its caller read, and never as a create (write says why), waiting no longer than ctx
// (bus.BoundedOn) and sent under it (bus.KeyValue.UpdateWithin), so no part of it is sent once ctx
// has ended, while the lag of a deadline's timer stays under 100 ms, and put in the copy through
// epoch once it lands (kvwatch.Copy.Put), so a write made through a handle on a bucket since
// recreated is dropped rather than fencing out the new bucket's rows. written is the revision it
// landed at. lost reports a write another writer landed first, as bus.IsCASConflict reads it (it
// reads a replicated bucket's answer too): the entry is left as that writer wrote it, and the
// error is nil. It also owns the written_at stamp: a write that moves UpdatedAt from the
// revision it read stamps it, and one that keeps UpdatedAt keeps the stamp it read, so no caller
// can forget the stamp and no gap-only rewrite can hide an older build's write.
//
// The stop rule of every caller: a conditional write loses to a write that landed, which is
// another writer's progress, or to a read that a copy of a replicated bucket answered a write
// behind (a direct get is answered by any copy near enough to current, Refresh), which only the
// first read can be, since every read after a lost write is the leader's (readLatest). The caller
// reads the entry again and writes again until its write lands, ctx ends, or it has lost
// entryWriteLosses writes, when it ends with ErrWriteConflict, but for PutClearingGap, which then
// reads the leader once more and answers success where the session's own record already carries
// its change. Several processes of one session claiming and heartbeating at once, through any pod
// of the machine, and a relay marking the session's entry beside them, each land in turn well
// inside that bound.
//
// sent is the series the caller counts this attempt on, nil for none (updateEntry).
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
	// A write that weighed no prior registration time read no registration of the session, so the
	// entry it landed is the session's start.
	if priorUpdatedAt == 0 {
		eventline.NewSessionStart(sessionID).Write()
	}
	return written, false, nil
}

// updateEntry sends value, the bytes of entry as the bucket is to hold them, as sessionID's entry
// by one compare-and-swap at revision through kv, waiting no longer than ctx (bus.BoundedOn) and
// sent under it (bus.KeyValue.UpdateWithin), so no part of it is sent once ctx has ended, while the
// lag of a deadline's timer stays under 100 ms, and puts entry in the copy through epoch once it
// lands (kvwatch.Copy.Put). It is sent through kv counting on sent (bus.KeyValue.CountingSends),
// so each send of it is counted the moment it goes out, each send again of one no stream took
// included, before its answer and whether or not one comes, as kvchunk counts a record's writes;
// a key kv refuses before sending anything counts nothing, and a nil sent counts nothing.
// answered is bus.BoundedOn's: false for a send ctx or the loss of its connection ended before its
// answer came, which may still land.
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
// counted once (firstSend, writeEntryAt). The UpdatedAt and WrittenAt entry carries are the stamps
// writeEntryAt weighs as the prior record's, so a moment that moves UpdatedAt from the one the
// caller kept stamps written_at beside it. The write stamps that moment as the credential's too
// (SessionEntry.CredentialAt), as a registration's write does (stampClaim): entry's Projects and
// BrokerToken are the registering token's, and the caller writes no other (cmd/listener's
// registerUnchanged takes the full path for a token whose projects or broker mark differ from the
// registration it kept).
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

// firstSend is a series that counts only the first send of one write (countedOnce): its Inc moves
// sent on its first call, and does nothing on every call after it, from any goroutine.
type firstSend struct {
	sent bus.Sent
	done atomic.Bool
}

// Inc moves sent, with labels, on the first call alone.
func (s *firstSend) Inc(labels ...[2]string) {
	if s.done.CompareAndSwap(false, true) {
		s.sent.Inc(labels...)
	}
}

// countedOnce is sent counting only the first send it is given (firstSend), for one call's write.
// A nil sent stays nil, so it counts nothing.
func countedOnce(sent bus.Sent) bus.Sent {
	if sent == nil {
		return nil
	}
	return &firstSend{sent: sent}
}

// RewriteOutcome is how one attempt of RewriteUnchanged ended.
type RewriteOutcome int

const (
	// RewriteLanded is a compare-and-swap the bucket took and answered.
	RewriteLanded RewriteOutcome = iota + 1
	// RewriteRefused is a compare-and-swap the bucket refused: another write of the entry landed
	// between the attempt's read and its write, and nothing was stored.
	RewriteRefused
	// RewriteAnswerLost is a compare-and-swap sent whose answer did not come back, or came back
	// as a failure other than a refusal: it may have landed, and bytes that do not change cannot
	// show whether it did.
	RewriteAnswerLost
	// RewriteEntryGone is a leader read that found no writer's entry of the session - no
	// message, a delete or purge marker, a put the server wrote, or a value that does not bind
	// to the session (readEntryFromLeader) - so no write was sent.
	RewriteEntryGone
	// RewriteReadFailed is a leader read that failed or did not answer, so no write was sent.
	RewriteReadFailed
)

// RewriteUnchanged makes one attempt to write sessionID's entry back as the bucket holds it, so its
// revision moves and nothing else does: a read of the entry from the bucket's stream leader, as
// readEntryFromLeader reads it (readLatest, which answers a put the server wrote as no entry, and
// DecodeEntry, which binds the value to the session), and, for a writer's entry of the session, one
// compare-and-swap of the very bytes it read at the revision it read them at (updateEntry), so
// UpdatedAt, the gap mark, every key this build does not know and the encoding itself are written
// back as read. The listener that answers the session's heartbeats then loses its own
// compare-and-swap at the revision it keeps and registers the session in full. A key with no
// message, a delete or purge marker, a put the server wrote and a value that does not bind to the
// session are RewriteEntryGone, and nothing is sent.
//
// It makes one attempt and no more: each caller drives its own loop over the outcomes
// (RewriteOutcome), and nothing here renews the session. written is the revision a landed write
// landed at, and err is the failure of a read that failed or of a write whose answer was lost, nil
// for every other outcome. sent is the series the caller counts the compare-and-swap on, nil for
// none: it is counted as it is sent, before its answer, whether the bucket takes it, refuses it or
// its answer is lost.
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

// rewriteStoredEntry is the change of sessionID's entry as the bucket holds it that
// SetRepositoryGap, ClearRepositoryGap and RenewWithin share: the entry is read from the stream
// leader (readEntryFromLeader), handed to change, and written back at the revision read when change
// reports it changed (writeEntryAt), so a registration or another write that lands between the read
// and the write is never overwritten: the entry is read again and change asked again, by
// writeEntryAt's stop rule. The leader read, never a direct get, is what a bucket read by a stream
// message get (an edge listener's) needs so a record the server wrote is never written back as a
// writer's: a direct get reports such a record at the key's true sequence there, so a write fenced
// on it would land. The keys of the entry this build does not know are written back as read
// (DecodeEntry). A key the stream holds no writer's record for - absent, a marker, a record the
// server wrote, or one that does not bind to the key - is missing, the caller's error or nil, so no
// such record is rewritten. A read that did not answer is the error; what names the change in each,
// and sent is passed to each attempt (writeEntryAt).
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

// ClaimRegistration is the registration a role claim's refresh left on the session's live entry
// (PutClearingGap), which the claim's later writes are fenced to: the admission token of the
// registration it refreshed (SessionEntry.AdmissionToken), which only a registration's admission
// changes and every refresh, renewal and gap mark keeps, none for an entry the refresh wrote bare,
// and the registration time the refresh stamped (SessionEntry.UpdatedAt).
type ClaimRegistration struct {
	AdmissionToken string
	UpdatedAt      int64
}

// claimRegistrationOf is the registration entry, a write's of the session's entry, names.
func claimRegistrationOf(entry SessionEntry) ClaimRegistration {
	return ClaimRegistration{AdmissionToken: entry.AdmissionToken, UpdatedAt: entry.UpdatedAt}
}

// Holds reports whether entry is still the registration c names: its admission token is c's, so no
// registration was admitted since, whatever millisecond it was stamped in, and its registration
// time is c's, so no other refresh stamped it since.
func (c ClaimRegistration) Holds(entry SessionEntry) bool {
	return entry.AdmissionToken == c.AdmissionToken && entry.UpdatedAt == c.UpdatedAt
}

// ClaimCredentialWithin records the credential of a role claim that landed on sessionID's entry:
// projects, the projects the claim's token listed, and brokerToken, whether it was a broker token,
// recorded at the entry's registration time (CredentialAt), so every reader holds the session to
// the token that last claimed with it, the relay's private rule among them. cmd/listener's
// roleSetHandler calls it once a claim is taken or granted, never for a refused one, and only where
// the claim's credential is the session's: a broker token's, and any claim's over an entry the
// refresh wrote with none recorded (PutClearingGap); a claim with no broker token over the
// session's own registration keeps that registration's credential.
//
// It is fenced to the registration the claim's refresh left (registration, PutClearingGap's
// answer): it reads the entry from the stream leader and writes at that revision
// (rewriteStoredEntry) only while the entry still holds that registration (ClaimRegistration.Holds).
// A registration admitted since carries an admission token of its own, so it is never mistaken for
// the claim's, even when it was stamped in the very millisecond of the refresh: a broker
// registration over the bare entry a service claim's refresh wrote, and a narrower registration
// after a broader claim's refresh, keep their own credential. A write that loses to another write
// reads the entry again and judges it again, so it is never put over a newer registration either.
// Writes that keep the admission token and the registration time, the gap mark's, leave the fence
// standing. An entry the bucket holds no writer's record for writes nothing and is no error, and a
// write every pass of which lost is ErrWriteConflict.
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

// readEntryFromLeader reads sessionID's newest message from the bucket's stream leader through kv
// (readLatest, from the leader) and classifies it as sessionID's registration, with the revision a
// write-back is fenced on (the classification StoredByWriter answers by, which calls this function,
// with the revision added): the decoded entry and the revision the message is stored at, found
// true, when the leader's newest message is a writer's put DecodeEntry binds to sessionID; and the
// zero entry, found false, for a key the stream holds no message for, a delete or purge marker, a
// put the server wrote (bus.KeyValue.GetLatestFromLeader answers it as no entry), and a put
// DecodeEntry refuses for sessionID - a record the server stored at the key's subject, a direct
// get's copy or a RePublish among them, which no write of the entry may take for a writer's. A read
// the leader refused or did not answer, the loss of its connection among them (bus.BoundedOn), is
// the error, since no write may proceed over a key it could not read from the leader.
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

// readForClear reads sessionID's leader record for a clearing write (PutClearingGap), honoring the
// StoredByWriter seam so a cmd/listener handler test's forged-record cases reach this write as they
// reach the claim's own confirmation (SetStoredByWriterSeamForTest): a seamed session answers the
// seam's (entry, is-a-writer's, error) at the revision the stream leader holds now, and every other
// session answers the leader read (readEntryFromLeader). The real leader read is made either way, so
// the write still fences on the bucket and a lost compare-and-swap still reads a fresh revision.
func (r *SessionRegistry) readForClear(ctx context.Context, kv bus.KeyValue, sessionID string) (SessionEntry, uint64, bool, error) {
	stored, revision, found, err := readEntryFromLeader(ctx, kv, sessionID)
	if res, ok := r.leaderSeam.lookup(sessionID); ok {
		return res.entry, revision, res.written, res.err
	}
	return stored, revision, found, err
}

// SetRepositoryGap writes mark as sessionID's RepositoryGap and nothing else, over any mark the
// entry holds (rewriteStoredEntry). UpdatedAt is kept as read: the mark says nothing of whether
// the session answers. An entry that already carries mark is left as it is. An entry the bucket
// does not hold is the error, matching nats.ErrKeyNotFound: no mark is then stored where a move
// or a restart finds it, so its caller does not take the mark as kept (cmd/listener's
// noteRepositoryGap gives its event back). sent is the series the caller counts each write attempt
// on, nil for none (rewriteStoredEntry).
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

// ClearRepositoryGap clears sessionID's RepositoryGap while it is mark, the mark a frame carried,
// as SetRepositoryGap writes it. Any other mark is left as it is: a relay of the session set it
// since, for an event withheld later (each withheld event's mark is a new id), and a later frame
// clears it. An entry the bucket does not hold carries no mark to clear, and is no error. sent is
// the series the caller counts each write attempt on, nil for none (rewriteStoredEntry).
func (r *SessionRegistry) ClearRepositoryGap(ctx context.Context, sessionID, mark string, sent bus.Sent) error {
	return r.rewriteStoredEntry(ctx, sessionID, "clear its repository gap", nil, func(entry *SessionEntry) bool {
		if entry.RepositoryGap != mark {
			return false
		}
		entry.RepositoryGap = ""
		return true
	}, sent)
}

// RenewWithin writes sessionID's entry back as the bucket holds it, stamped now, while owns says
// the stored entry is the caller's to renew (rewriteStoredEntry): a registration another listener
// wrote between the read and the write is never overwritten with what was read, and owns is asked
// again of the entry read again. Every other field is kept as read, the gap mark and the keys this
// build does not know among them, and so is the credential the entry recorded: CredentialAt moves
// with UpdatedAt where it stood there (SessionEntry.CredentialRecorded), since a renewal registers
// no new token. An entry the bucket does not hold, and one owns refuses, are
// left as they are, and neither is an error. cmd/listener's edge listener renews a session so
// through a repository outage that refuses its heartbeats. sent is the series the caller counts
// each write attempt on, nil for none (rewriteStoredEntry).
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

// Get returns the entry sessionID's cached record carries, or nats.ErrKeyNotFound when the cache
// holds none or holds one past its deadline, even while the copy retains that row for List
// because it does not follow its bucket (expireDue). Its one measure is the bucket's maximum age
// — the age at which the bucket itself drops a record, which the registry expires its rows by
// (SetTTL) — and never the live window or the gone horizon: it answers the record of a session in
// any state while the bucket would still hold it, and nothing once the bucket would not. So it
// says nothing about whether a session is answering, and no caller may read its not-found as a
// session's death: with the deployed maximum age past the gone horizon, the shape this registry's
// windows are written for (WithSessionMaxAge), a record it does not find is one no state could be
// read from either.
//
// It is the read for a caller that enriches what it already holds (a title, a last registration)
// and asks nothing of the session's state. A caller that must tell an unresponsive session from
// a gone one, or that acts on a session being missing, asks Lookup or Refresh, which judge the
// record itself (StateOf), since a record this answers can be two hours old. It takes only the
// shared lock and changes nothing: the expiry timer, not a read, removes an expired entry.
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
	// The watcher field is read under r.mu, which a test holds for writing when it replaces the
	// field (useKV, cmd/listener's swapSessionHandle): the relay loop calls this beside such a swap.
	var epoch uint64
	if r.watcher != nil {
		epoch = r.watcher.Epoch()
	}
	cs, ok := r.cache.Get(sessionID)
	revision := r.cache.FenceFor(epoch, sessionID)
	r.mu.RUnlock()
	if !ok || cs.expired(now) {
		return SessionEntry{}, revision, nats.ErrKeyNotFound
	}
	return cs.entry, revision, nil
}

// Lookup answers sessionID's record and the state that record puts its session in (StateOf):
// live within the registry's live window of the last registration, unresponsive past it and
// within the gone horizon, and gone past that or with no record here at all. An unresponsive
// session is not a dead one — its claims stand, its messages are stored and no replacement is
// started for it — so every caller that would take something away from a session, or tell a
// sender its destination has ended, asks here rather than reading a not-found from Get as death.
//
// The state is the record's age alone, never its membership of this cache: a row the copy kept
// through a re-read is judged again, and a row past the bucket's backstop deadline, which Get
// reports absent, still reads unresponsive here while its registration is within the horizon. The
// entry is the record the cache holds, so a caller can report the last registration (UpdatedAt) of
// a gone session whose row is still here; a session with no row at all answers the zero entry, and
// LastSeen is what still knows when it was last seen. It takes only the shared lock and changes
// nothing.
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

// Refresh reads sessionID's entry from the session bucket itself, with the direct get nats.go
// answers a KV read with, applies it to the cache as a delivered record is applied, and then
// answers as Get does. The cache follows the bucket through a watcher and so trails it: a
// session another listener registered a moment ago, or one this listener has not re-read since
// its connection to the bus came back, can be in the bucket and not yet here. A caller that
// acts on a session being missing asks here — one about to take something away from a session
// because it looks gone, and one about to tell a sender that its destination is gone, which
// makes that sender route around the pane, report it, or stop. Get is the read for a caller that
// only enriches what it already holds, or that asks again anyway, since a cache miss cannot tell
// a session that ended from one this cache has not caught up with. A key no read may name is
// nats.ErrKeyNotFound, since no session can register under it: one bus.KeyValue refuses
// (bus.ErrRefused), `ses:bad` among them, which is outside nats.go's key alphabet and which an
// earlier build or a direct bucket write could leave as a role holder. Any other error is a read
// that did not answer, ctx's end among them: nats.go's KV read takes no context and waits out
// the JetStream MaxWait (sessionBucketRequestWait, 10 s, unless a test sets another with
// WithSessionRequestWait), so Refresh stops waiting when ctx ends, or when the read's connection
// is lost (bus.BoundedOn), and lets that read finish on its own.
//
// A direct get of a clustered bucket is answered by any copy near enough to current, so this
// read can report a record the bucket holds as missing while the copy answering catches up. A
// caller that cannot afford that miss asks RefreshFromLeader.
//
// A read the cache does not take is answered as read, uncached, as store.Registry.Get answers its
// own: one made before a watch moved the epoch (a probe or a Rewatch installed a recreated stream),
// or one the revision fence drops because the cache holds a higher revision of the key, which may
// belong to a bucket incarnation the watcher has not yet found replaced. The bucket answered for
// the session a moment ago, and answering from a cache that did not take that answer would tell
// the caller a live session is gone. It answers as Get would for the same row: a delete or purge
// marker, a value that does not decode and a row past its TTL are not found.
func (r *SessionRegistry) Refresh(ctx context.Context, sessionID string) (SessionEntry, error) {
	kv, epoch := r.watcher.Handle()
	got, answered, err := bus.BoundedOn(ctx, kv, func() (nats.KeyValueEntry, error) { return kv.Get(sessionID) })
	eventline.APIError("SessionRegistry.Refresh", "DIRECT.GET", err)
	if !answered {
		return SessionEntry{}, fmt.Errorf("read session %s from the bucket: %w", sessionID, err)
	}
	return r.applyRead(sessionID, epoch, got, err)
}

// RefreshFromLeader is Refresh with the leader of the session bucket's stream answering the read
// (bus.KeyValue.GetFromLeader) instead of whichever copy of the bucket a direct get reaches: it
// applies what it read to the cache as Refresh does, answers as Get would for that row, and maps
// every error the same way, ctx's end included. It is bounded as Refresh is (bus.BoundedOn):
// nats.go fails no request its connection drops, so a leader read lost with its connection ends
// at the loss, with bus.ErrRequestLostWithConnection, rather than holding its caller until ctx ends.
//
// It is the read for the callers that cannot afford a stale answer, which act on a miss: they take
// something away from the session, or pass it over, on the strength of the session having no
// record at all. A caller that only answers or waits on a session asks Refresh instead.
//
// A copy that has not applied a relaunch's registration, or the registration of a session that
// took a role a moment ago, would answer that read "not found", and a caller acting on that miss
// would act on a live session as if it were gone.
//
// The reads of a registration for its client instance id, which an entry a copy has not caught up
// with can lack or carry stale, ask here too: the claimant's own registration when a claim is set
// and the registration view of a session whose caller names that id in the delete that follows.
//
// Every other caller asks Refresh, which costs the server less: a direct get is answered by any
// copy that is near enough to current, where this read is one more thing for the leader to do.
func (r *SessionRegistry) RefreshFromLeader(ctx context.Context, sessionID string) (SessionEntry, error) {
	entry, _, err := r.RefreshNewestFromLeader(ctx, sessionID)
	return entry, err
}

// RefreshNewestFromLeader is RefreshFromLeader that also reports absent: the key's newest message
// on the bucket's stream, which its one read takes from the stream's leader
// (bus.KeyValue.NewestFromLeader), is none at all, neither a record nor a delete or purge marker
// nor a put the server wrote. A record the bucket's maximum age drops leaves its key so, while a
// delete or a purge leaves its marker there until that age; that state of the bucket is the one
// thing that tells a session whose record lapsed from one a stop or the reaper ended, whatever any
// listener's copy heard. A marker is answered not found, as RefreshFromLeader answers it.
func (r *SessionRegistry) RefreshNewestFromLeader(ctx context.Context, sessionID string) (entry SessionEntry, absent bool, err error) {
	kv, epoch := r.watcher.Handle()
	got, answered, err := bus.BoundedOn(ctx, kv, func() (nats.KeyValueEntry, error) { return kv.NewestFromLeader(ctx, sessionID) })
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
	return entry, absent, err
}

// StoredByWriter reads sessionID's newest message on the session bucket's stream from the stream's
// leader with the headers the stream stored with it (bus.KeyValue.NewestFromLeader) and returns the
// record a writer stored there: the message decoded as sessionID's registration (DecodeEntry) when
// it is a put carrying none of the headers the server writes (bus.KeyValue.GetLatestFromLeader), with true. A
// message the server wrote - a direct get's copy of another key's record, or a RePublish of another
// stream naming the key's subject, whatever body that stream was given - can read as a record of
// sessionID (DecodeEntry) naming any projects, and neither the watcher's entries nor a direct get
// carry the headers that tell it apart, so it answers the zero entry and false. A key the stream
// holds no message for, one whose newest message is a delete or purge marker, and one whose newest
// message is a put the server wrote or that does not decode as sessionID's registration are each no
// writer's record: the zero entry and false, no error. The entry it returns is the one the leader
// holds, so a caller judges its scope on the record the key is bound to now, not on a cached entry
// an older message left. It is the edge listener's confirmation of a session it is about to show,
// send to or name as a role's holder across what a cached entry says; a role claim's refresh makes
// the same read itself, with the revision it writes at (PutClearingGap, readForClear). Every other
// reader has no use for its cost, a read the leader alone answers.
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

// applyRead is what Refresh and RefreshFromLeader both do with the read they made: got and err
// are that read's answer, and epoch the watcher epoch it was taken in. A key the bucket refuses
// is not found, since no session can register under it; any other error is the read's own. The
// entry is applied to the cache as a delivered record is, and the answer is Get's for the row
// that leaves, or uncachedLocked's where the cache did not take it.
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

// uncachedLocked answers entry, a read of the bucket the cache did not take (applyRead, for
// Refresh and RefreshFromLeader alike), as Get would answer the row applying it leaves: a delete
// or purge marker, and a value that does not decode, which applying evicts, are not found, and
// so is a row past its TTL, measured as the cache measures one (decodeLocked). Callers hold
// r.mu.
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

// LastSeen returns a recently expired or explicitly removed session's final
// heartbeat time. It is retained for the registry's retention (one TTL unless
// WithLastSeenRetention set longer) after the session left the cache, so callers
// can report why an otherwise durable reference stopped resolving. A live
// session answers 0. It takes only the shared lock and changes nothing: an
// expired entry the expiry timer has not removed yet, which is also a row the copy retains while
// it does not follow its bucket, answers what its removal will record (its UpdatedAt until the
// retention past the moment it left the live view, departedLocked), so the answer is the same
// before and after the removal.
func (r *SessionRegistry) LastSeen(sessionID string) int64 {
	now := r.now()
	r.mu.RLock()
	defer r.mu.RUnlock()
	if cs, ok := r.cache.Get(sessionID); ok {
		if !cs.expired(now) {
			return 0
		}
		// A row past its deadline that the copy retains because it does not follow its bucket
		// answers its last heartbeat for as long as it is retained: no removal has recorded one,
		// and the read that restores following is what decides whether the session is gone.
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

// ListEntry is a single entry from List() or ListByIDs, keyed by session ID, with the state its
// record puts its session in. The row's last registration is its SessionEntry.UpdatedAt, which
// the listener's routes answer as last_seen.
type ListEntry struct {
	SessionID string `json:"session_id"`
	SessionEntry
	State State `json:"state"`
}

// ListOption selects which states List and ListByIDs answer for, and the moment they and LiveCount
// judge each row at. It is an option rather than an argument so that List() stays the live-only
// listing every caller already writes, and only the caller that wants more names what it wants.
type ListOption func(*listOpts)

type listOpts struct{ unresponsive, atStaleEpisodeStart bool }

// IncludeUnresponsive adds the unresponsive rows to the live ones List and ListByIDs answer with,
// for a caller that must show, or route to, a session that has stopped answering but is not gone.
func IncludeUnresponsive() ListOption {
	return func(o *listOpts) { o.unresponsive = true }
}

// AtStaleEpisodeStart judges each row at the moment judgedAtLocked names instead of the current
// time: while the copy is served without following its bucket, the moment it stopped following. The
// copy cannot see the heartbeats that renewed a session after that moment, so a listing that shows
// the sessions answering keeps listing a session that read live then, until a read completes or the
// copy passes its stale bound. Its cost is that a session that ended after that moment is listed
// live too. A caller that acts on a session being live or gone now passes no such option, and
// neither do Lookup, Get and LastSeen, which always judge at the current time.
func AtStaleEpisodeStart() ListOption {
	return func(o *listOpts) { o.atStaleEpisodeStart = true }
}

// List returns the sessions the in-memory cache holds that are live, each with its state and its
// last registration, and with IncludeUnresponsive the unresponsive ones as well. A row is judged by
// its own last registration (StateOf), never by its presence here: a row the copy kept through a
// re-read is judged again. It is judged at the current time, or with AtStaleEpisodeStart at the
// moment that option names. A gone row is never listed; the expiry timer and the session reaper are
// what remove it.
//
// It takes only the shared lock and changes nothing. Cache-only: no JetStream round-trips, so it
// can't hang on a slow KV leader the way the old Keys()+per-key Get() loop did. It never refuses:
// whether the copy can be served at all is Servable's to say.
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

// ListByIDs returns the cached registrations of the given distinct ids, sorted by SessionID.
// It looks up only those keys, leaving out missing and gone sessions. Like List, it judges each
// row at the current time or at the moment AtStaleEpisodeStart names, uses the shared lock, makes
// no bus read, and includes unresponsive sessions only when asked.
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

// judgedForLocked is the moment List, ListByIDs and LiveCount judge every row at under opts:
// judgedAtLocked's with AtStaleEpisodeStart, now otherwise. Each picks it once, under the same lock
// as its rows, so one answer never judges two rows at two moments (the watcher's episode can end
// between two reads of it). Callers hold r.mu.
func (r *SessionRegistry) judgedForLocked(opts listOpts, now time.Time) time.Time {
	if opts.atStaleEpisodeStart {
		return r.judgedAtLocked(now)
	}
	return now
}

// listOptions applies the caller's options to the default: live rows only, judged at now.
func listOptions(include []ListOption) listOpts {
	var opts listOpts
	for _, option := range include {
		option(&opts)
	}
	return opts
}

// includes reports whether either list answers a session in state under the caller's options.
func (opts listOpts) includes(state State) bool {
	return state != Gone && (state != Unresponsive || opts.unresponsive)
}

// sortListEntries orders both listings by the session ids they answer.
func sortListEntries(entries []ListEntry) {
	slices.SortFunc(entries, func(a, b ListEntry) int { return cmp.Compare(a.SessionID, b.SessionID) })
}

// storedLocked and removedLocked are what the cache records beside its copy when the copy stores
// or removes a row (kvwatch.Rows), and where each row's expiry is scheduled. A stored row's
// session is live, so its last-seen record goes and its own deadline is scheduled. A removed row's
// last heartbeat is kept for LastSeen, for the retention from the moment it left the live view
// (departedLocked), which is what its expiry would have recorded, so LastSeen answers the same
// before and after the removal. Neither walks the whole lastSeen map: a read applies every record
// of the bucket through them, and each record's own deadline is in the expiry heap, which removes
// the record for good (expireDue). Each records the change, with the row it replaced or removed as
// the change's previous entry, for OnChange's functions once the caller has released r.mu
// (unlockAndNotify). Callers hold r.mu for writing.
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

// sweptLocked records a row removed for lack of evidence in a completed read (kvwatch.Rows.Swept).
// No delivered delete or purge took it, so it reports a lapse regardless of its cached deadline.
// removedLocked already records the change and retention; adding the lapse must not report a
// second change. Callers hold r.mu for writing.
func (r *SessionRegistry) sweptLocked(sessionID string, removed *cachedSession) {
	r.removedLocked(sessionID, removed)
	r.lapsed = append(r.lapsed, sessionID)
}

// retireLocked keeps row's final heartbeat for the retention after the moment that row left the
// live view (departedLocked), and returns the deadline that record expires at, which its caller
// arms the way its own path arms deadlines: a removal schedules it (scheduleLocked), while the
// expiry sweep sets it and re-arms once at the end (setExpiryLocked). Callers hold r.mu for
// writing.
func (r *SessionRegistry) retireLocked(sessionID string, row *cachedSession, now time.Time) time.Time {
	left := r.departedLocked(row, now)
	r.retainLastSeenLocked(sessionID, row.entry.UpdatedAt, left)
	return left.Add(r.retention())
}

// departedLocked is the moment row left, or leaves, the live view, from which its last heartbeat
// is kept for the retention: its own deadline when it is past it, and now when it is not, for a
// row the bucket no longer holds. A deadline that passed while the copy did not follow its bucket
// is no such moment: the copy could not see the heartbeats that renewed the row either, so it
// expired nothing (expireDue), and the row leaves the live view no earlier than the read that
// restored following (followingSince). Callers hold r.mu.
func (r *SessionRegistry) departedLocked(row *cachedSession, now time.Time) time.Time {
	if !row.expired(now) {
		return now
	}
	if row.expiresAt.Before(r.followingSince) {
		return r.followingSince
	}
	return row.expiresAt
}

// retainLastSeenLocked records lastSeen as sessionID's final heartbeat until the retention after
// left, the time the session left the cache. Callers must hold r.mu for writing.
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

// lastSeenRecord is the record a session whose final heartbeat was lastSeen keeps for the
// retention after it left the cache at left, or false when none is kept (no TTL, or no heartbeat
// time). LastSeen answers an expired entry still in the cache from the same record, so it answers
// the same before and after the entry's removal.
func (r *SessionRegistry) lastSeenRecord(lastSeen int64, left time.Time) (lastSeenSession, bool) {
	if r.ttl <= 0 || lastSeen <= 0 {
		return lastSeenSession{}, false
	}
	return lastSeenSession{lastSeen: lastSeen, expiresAt: left.Add(r.retention())}, true
}
