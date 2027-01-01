// Package topology declares every JetStream store of Envoy's hub: each stream, key-value bucket
// and object store, with its declared consumers, its owner, its writer and write rule, whether the
// backup takes it, its measured size or stated sizing input, and the source of its settings
// (Declared, DeclaredFor). Each owner's rows sit in a file of their own, rows_<owner key in lower
// case>.go, intake's in intake.go. Where ENVOY_STREAMS_OPERATOR_MADE is
// unset, serving programs can make their own stores if the hub lacks them. Each call to Declared
// returns fresh values that callers may change.
//
// Each byte limit is at least twice its stock at ten times today's load, so that ten times that
// stock fills at most half of it: a row production has held for 7 days takes ⌈10 × its 7-day
// maximum ÷ 0.5⌉ bytes, rounded up to a whole MiB (Measured), or 64 MiB where that maximum is 0;
// every other row takes at least ⌈its stated input at ten times ÷ 0.5⌉, rounded up to a MiB
// (Sizing), or its owner's recorded bound (Bound). A keyed bucket keeps 64 MiB where its input ÷ 0.5
// is smaller, or while a number of it is owed. A stream whose input waits for its owners declares no
// byte limit at all: it is unresolved (Store.Unresolved), and no apply makes it.
//
// The hub grant is built from this table; keep the stream declarations independent of bus and
// natsgrant.
//
// It also holds the form of the entries that keep the hub's servers from restarting (StopsRestarts).
package topology

import (
	"crypto/sha256"
	"encoding/hex"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// The names of the stores the table declares.
const (
	// ListenerStateBucket is the bucket of a machine's delivery lease, its stopping pods'
	// clean-hand-back marks, its delivery ledger and the failed renewals of role claims its pods
	// share (internal/bus names its keys).
	ListenerStateBucket = "envoy_listener"
	// PrivateProjectsBucket holds the private-project keys written by Dispatch.
	PrivateProjectsBucket = "envoy_private_projects"
	// PrivacyAnswerBucket holds Dispatch's deployment-wide privacy answer.
	PrivacyAnswerBucket = "envoy_privacy_answer"
	// MeasureStream is the measurement job's stream, on subjects of its own that no grant
	// publishes on.
	MeasureStream = "ENVOY_MEASURE"
	// CIEventsStream is the CI lane's stream: each GitHub workflow_job and workflow_run delivery,
	// of every action, the webhook listener takes, GitHub's body whole in its envelope, on
	// CIEventsSubjects. Until the provisioning Job applies this table, the webhook listener
	// creates it when it is absent and never changes it (cmd/listener, ENVOY_CI_LANE).
	CIEventsStream = "ENVOY_CI_EVENTS"
	// CIEventsSubjects is CIEventsStream's one subject, the CI lane's family
	// notifications.ci.<owner>.<repo>.<kind> (contracts.CITopicPrefix), which the notification
	// stream does not capture.
	CIEventsSubjects = "notifications.ci.>"
	// ClickHouseCIDurable is ClickHouse's durable pull consumer of CIEventsStream, which the
	// webhook listener creates when it is absent and never changes.
	ClickHouseCIDurable = "clickhouse-ci"
	CICopiesStream      = cievidence.CopiesStream
	CICopiesSubjects    = cievidence.CopiesSubjects
	CIReceiptsStream    = cievidence.ReceiptsStream
	CIReceiptsSubjects  = cievidence.ReceiptsSubjects

	// Stream is the notification stream, internal/bus.Stream: every notification Envoy stores,
	// the listener's own lanes and the store records.
	Stream = "ENVOY_NOTIFICATIONS"
	// ClickHouseNotificationsDurable is ClickHouse's durable pull consumer of Stream, which Stream's
	// row declares with the configuration internal/bus.ClickHouseDurableConfig gives it.
	ClickHouseNotificationsDurable = "clickhouse-notifications"
	// MailboxStream is the stream of native session mail, a reserved row of the table.
	MailboxStream = "ENVOY_MAILBOXES"

	// InterestBucket holds each session's interests (internal/store).
	InterestBucket = "envoy_interests"
	// RoleClaimBucket holds each role lane's claim (internal/store).
	RoleClaimBucket = "envoy_roles"
	// SessionBucket holds each live session's registration (internal/session).
	SessionBucket = "envoy_sessions"
	// KnownSessionBucket holds one record per session that registered in the last 30 days
	// (internal/session).
	KnownSessionBucket = "envoy_known_sessions"
	// CIStateBucket holds the CI state of each commit of a pull request (internal/cistore).
	CIStateBucket = "envoy_ci_state"
	// CIEvidenceBucket holds each pull request head's CI evidence record, apart from
	// CIStateBucket (cievidence.EvidenceBucketName).
	CIEvidenceBucket = "envoy_ci_evidence"
	// LegionAgentBucket holds the Legion agent registry (internal/legionagents).
	LegionAgentBucket = "legion_agents"
	// DPoPProofBucket holds one record per RFC 9449 proof a listener has already spent
	// (cmd/listener/brokerauth.go).
	DPoPProofBucket = "envoy_dpop_proofs"
	// MergeStateBucket holds the merge-state reads owed to pull requests with a subscribed session
	// (internal/mergestate). It has no age: its records must outlive the expiring CI observations.
	MergeStateBucket = "envoy_merge_state"
	// WebhookRedeliveryBucket holds the cursor and records of Dispatch's sweep of the GitHub App
	// webhook's failed deliveries (internal/dispatch/redeliver), for GitHub's three-day horizon.
	WebhookRedeliveryBucket = "envoy_webhook_redelivery"
	// LastSeenBucket holds each session's last-seen record (internal/bus.LastSeenPrefix).
	LastSeenBucket = "envoy_last_seen"
	// SessionConsumersBucket records each listener session's consumer name on Stream
	// (consumernames.SessionBucket). The table declares no row for it.
	SessionConsumersBucket = "envoy_session_consumers"
	// WebhookHandledBucket retains delivery digests, handling state and pending CI publication IDs.
	WebhookHandledBucket = "envoy_webhook_handled"
	// PresenceBucket holds each session instance's presence under the key <sid>.<instance>
	// (listenerwire/native.PresenceBucket), removed at the one-hour gone horizon by the bucket's
	// age. The listener and the read service of session heartbeats (cmd/catchup) write it.
	PresenceBucket = "envoy_presence"
	// FanoutStateBucket holds fan-out's own state, a few keys for each slice and each session.
	FanoutStateBucket = "envoy_fanout"
)

// The metadata keys of a store's configuration that the table names.
const (
	// VersionMetadataKey holds Version on every store the table declares.
	VersionMetadataKey = "envoy.topology.version"
	// InputsMetadataKey holds the digest of the inputs the rows were declared for (InputsDigest)
	// on every store the table declares.
	InputsMetadataKey = "envoy.topology.inputs"
	// StreamIDMetadataKey holds a stream's identity (internal/bus.StreamIDMetadataKey). No row
	// declares it: Apply gives each store it makes a fresh one, keeps the one a store holds, and
	// gives one to a store that is there without it where a reader needs it (Store.AdoptsStreamID).
	StreamIDMetadataKey = "envoy_stream_id"
	// RecoveryMetadataPrefix begins the key of each record that a recovery writes beside the store's new
	// identity: envoy_recovery.before, the identity before it, and envoy_recovery.through, the highest
	// sequence that was left, in decimal. No row declares one, and Apply keeps every one.
	RecoveryMetadataPrefix = "envoy_recovery."
	// StreamGenerationMetadataKey holds the listener builds' stamp of Stream's compiled settings
	// (internal/bus), which no row declares and Apply keeps.
	StreamGenerationMetadataKey = "dispatch.stream-generation"
	// ServerMetadataPrefix begins each metadata key nats-server sets itself.
	ServerMetadataPrefix = "_nats."
)

// ListenerStateMaxAge is how long ListenerStateBucket keeps a record after its last write. The
// listener opens the bucket with it too (cmd/listener), whichever of the two makes the bucket.
const ListenerStateMaxAge = 20 * time.Minute

// Version is the version of the table's rules, which every store's rendered configuration carries
// under VersionMetadataKey. Each change of a row takes a new version and a new pinned rendering,
// testdata/version-<Version>.json.
const Version = "6"

// WebhookHandledMaxAge is the interval in which HTTP and queue readers share completed delivery IDs.
const WebhookHandledMaxAge = 72 * time.Hour

// WebhookHandledMaxBytes bounds each file replica of WebhookHandledBucket.
const WebhookHandledMaxBytes = 25 << 30

// WebhookHandledConfig returns the bucket settings for both operator and listener provisioning.
func WebhookHandledConfig(replicas int) *nats.KeyValueConfig {
	return &nats.KeyValueConfig{
		Bucket:   WebhookHandledBucket,
		History:  1,
		TTL:      WebhookHandledMaxAge,
		Storage:  nats.FileStorage,
		Replicas: replicas,
		MaxBytes: WebhookHandledMaxBytes,
	}
}

// Replicas is the copies the table keeps of every store, on file storage.
const Replicas = 3

// Inputs are what an apply takes beside the table: the session bucket's age, the one setting of
// the table a deployment chooses.
type Inputs struct {
	// SessionMaxAge is SessionBucket's age. 0 or less is the default, 2 hours
	// (internal/bus.SessionBucketMaxAge).
	SessionMaxAge time.Duration
}

const defaultSessionMaxAge = 2 * time.Hour

// DefaultInputs are the inputs of a deployment that sets none: a session age of 2 hours.
func DefaultInputs() Inputs { return Inputs{SessionMaxAge: defaultSessionMaxAge} }

func (i Inputs) resolved() Inputs {
	if i.SessionMaxAge <= 0 {
		i.SessionMaxAge = defaultSessionMaxAge
	}
	return i
}

// InputsDigest is the value of InputsMetadataKey for rows declared for inputs: "sha256:" and the
// lowercase hex SHA-256 of the inputs' canonical JSON, {"session_max_age":"<Go duration>"}, each
// unset input at its default.
func InputsDigest(inputs Inputs) string {
	canonical := `{"session_max_age":"` + inputs.resolved().SessionMaxAge.String() + `"}`
	sum := sha256.Sum256([]byte(canonical))
	return "sha256:" + hex.EncodeToString(sum[:])
}

type Store struct {
	Stream    *nats.StreamConfig
	Bucket    *nats.KeyValueConfig
	Object    *nats.ObjectStoreConfig
	Consumers []Consumer
	Owner     string
	Source    string
	// Bound is the byte limit as its owner recorded it, an upper bound with its source, for a row
	// that states no input of its own (Sizing).
	Bound *SourcedBound
	// Writer is the program that writes the store, or why none does.
	Writer string
	// WriteRule is what the writer writes: the store's keys or subjects, and when a record changes
	// or leaves.
	WriteRule string
	// BackedUp is whether the backup takes the store.
	BackedUp bool
	// Measured is the store's size in production over the 7 days before the readings of
	// testdata/measured-2026-12-10.json, for a store production held for those 7 days.
	Measured *MeasuredStore
	// Sizing is the row's stated input.
	Sizing *Sizing
	// Subjects is the store's subject count at ten times, where its row states one with its
	// source; SubjectCount takes it where the stream has no message-count limit.
	Subjects *Number
	// MessageIDs is the ids a stream's duplicate window holds, for a row whose writers give each
	// message one. Stream states none: its count follows the byte limit a hub gives it.
	MessageIDs *MessageIDs
	// AllowMsgTTL is, for a bucket, whether its stream takes a per-message TTL (Nats-TTL) on its
	// keys, with no subject delete-marker TTL; Config renders it.
	AllowMsgTTL bool
	// NoRollup makes a bucket refuse Nats-Rollup headers (allow_rollup_hdrs false).
	NoRollup bool
	// AllowAtomic is whether the store takes atomic batch publishes (allow_atomic), which
	// nats.go's StreamConfig cannot carry: each create sends it (CreateConfig).
	AllowAtomic bool
	// HeldSubjects are the keyed lanes of Stream's: Apply makes and updates the stream without each
	// one the stream does not hold, and keeps each one it holds, and Check reports one the stream
	// lacks as owed.
	HeldSubjects []string
	// Reserved is whether the topology Job's hold (ENVOY_TOPOLOGY_HOLD) covers the row,
	// ENVOY_MAILBOXES' or ENVOY_NOTIFICATIONS': under the hold, an apply sends no update of its
	// store or of its consumers, and makes only each declared consumer the store lacks. An apply makes
	// a missing one only where the deployment says that a missing store is made again.
	Reserved bool
	// Copied is whether the row's bucket is one a listener copies (internal/bus.CopiedBuckets). A
	// bucket made again empty loses each write a listener acknowledged, so an apply makes a missing
	// one only where the deployment says so, as with Reserved.
	Copied bool
	// LowersWhenEmpty is whether the topology Job may give the store's stream a smaller byte limit while the
	// stream holds no message. A store that is often empty in use, as one of role mail is, must not set it:
	// an apply of an older release would lower its limit.
	LowersWhenEmpty bool
	// Global is whether production's hub holds the store in $G, its one account until it has others. One that is
	// missing lost what it held, so a topology Job makes none while a person restores the hub.
	Global bool
	// MaxBytesCap is a run's cap on this store's byte limit, 0 for none. The table sets none. A store made
	// under a cap below its declared limit gets the cap, and one that stands between the two is as declared.
	MaxBytesCap int64

	stamps map[string]string
}

// SourcedBound is a byte limit its owner recorded, and the record that states it.
type SourcedBound struct {
	Owner  string
	Source string
}

type Consumer struct {
	Config nats.ConsumerConfig
	Owner  string
	Source string
}

// MeasuredStore is a store's size in production as Managed Prometheus reported it, and as
// testdata/measured-2026-12-10.json records it: its largest byte count and its largest subject
// count in the 7 days before EvaluatedAt.
type MeasuredStore struct {
	Bytes       uint64
	Subjects    uint64
	EvaluatedAt time.Time
}

var measuredAt = time.Unix(1796866529, 0).UTC()

var subjectsReadAt = time.Unix(1796866595, 0).UTC()

// Sizing is a row's stated input: the bytes its Terms hold at ten times today's load, each number
// with its source. The row's byte limit is at least ⌈those bytes ÷ 0.5⌉, rounded up to a whole
// MiB, so that ten times the stock fills at most half of it.
type Sizing struct {
	Terms  []Term
	Source string
}

// Term is one part of a Sizing: messages of Size bytes, as many as Rate writes in Hold or, for a
// part its owner bounds by a count rather than a rate, Count. Exactly one of Rate, with Hold, and
// Count is set. For a bucket's keys History is the records the bucket keeps of each key, so that
// the term holds Size × History bytes for each key.
type Term struct {
	What    string
	Size    Number
	Rate    *Rate
	Hold    *Number
	Count   *Number
	History *Number
}

// Rate is a rate of a stated input, in messages a second, with its basis.
type Rate struct {
	Number
	Basis Basis
}

// Basis is whether a stated rate is today's or ten times today's.
type Basis string

// The bases of a stated rate.
const (
	// Today is a rate of today's load: the input takes ten times it.
	Today Basis = "today"
	// TenTimes is a rate at ten times today's load: the input takes it as it is.
	TenTimes Basis = "ten times"
)

// Number is one number of a row's stated input, with its source. Value is the number with every
// digit, a decimal or a fraction a/b, and empty while it is not known, when Owed names the issue
// that owes it and the read that gives it.
type Number struct {
	Value       string
	Source      string
	Query       string
	EvaluatedAt time.Time
	Owed        string
}

const kvUpdateHeader = len("NATS/1.0\r\n") + len("Nats-Expected-Last-Subject-Sequence: ") + 20 + len("\r\n\r\n")

const floorMaxBytes = 64 << 20

func oneRecordPerKey() *Number {
	return &Number{Value: "1", Source: "the bucket's History, 1: one record per key, a write replacing the record before it"}
}

func Declared() []Store { return DeclaredFor(DefaultInputs()) }

// DeclaredFor is the table for inputs, each unset input at its default, in its owners' order. Its
// rendered configuration carries Version and the inputs' digest (Config). Each call returns fresh
// values, so a caller may change its copy.
func DeclaredFor(inputs Inputs) []Store {
	inputs = inputs.resolved()
	digest := InputsDigest(inputs)
	intake := Intake(IntakeCopies)
	stores := slices.Concat(
		rowsINFRA7052(),
		rowsINFRA3663(),
		rowsINFRA7053(inputs),
		rowsINFRA7051(),
		rowsINFRA7056(),
		intake[:],
		rowsINFRA557(inputs),
		rowsINFRA9386(),
		rowsINFRA10021(),
		rowsINFRA8376(),
		rowsINFRA8494(),
		[]Store{SessionRecords()},
		rowsINFRA8633(),
	)
	for i := range stores {
		stores[i].stamps = map[string]string{VersionMetadataKey: Version, InputsMetadataKey: digest}
	}
	return stores
}

func (s Store) Name() string {
	if s.Bucket != nil {
		return "KV_" + s.Bucket.Bucket
	}
	if s.Object != nil {
		return "OBJ_" + s.Object.Bucket
	}
	return s.Stream.Name
}

func (s Store) Config() nats.StreamConfig {
	var config nats.StreamConfig
	switch {
	case s.Bucket != nil:
		config = bucketStream(s.Bucket, s.NoRollup)
		config.AllowMsgTTL = s.AllowMsgTTL
	case s.Object != nil:
		config = objectStream(s.Object)
	default:
		config = *s.Stream
		config.Subjects = slices.Clone(config.Subjects)
	}
	config.Metadata = maps.Clone(config.Metadata)
	if len(s.stamps) > 0 {
		if config.Metadata == nil {
			config.Metadata = make(map[string]string, len(s.stamps))
		}
		maps.Copy(config.Metadata, s.stamps)
	}
	return config
}

// CreateConfig is the configuration a create of the row's store sends: Config without its keyed
// lanes (HeldSubjects), with the row's AllowAtomic.
func (s Store) CreateConfig() WireConfig {
	config := s.Config()
	config.Subjects = slices.DeleteFunc(config.Subjects, func(subject string) bool { return slices.Contains(s.HeldSubjects, subject) })
	return WireConfig{StreamConfig: config, AllowAtomicPublish: s.AllowAtomic}
}

// WireConfig is a stream configuration as a create of a store sends it: nats.go's StreamConfig
// and allow_atomic, which nats.go's lacks.
type WireConfig struct {
	nats.StreamConfig
	AllowAtomicPublish bool `json:"allow_atomic,omitempty"`
}

// Unresolved reports whether the row waits for a limit its owners owe: it declares no byte limit,
// its Sizing naming each owed number (Owed). Apply makes no such store.
func (s Store) Unresolved() bool {
	return s.Config().MaxBytes <= 0
}

// Owed lists each owed number of the row's Sizing, by the term it is in.
func (s Store) Owed() []string {
	if s.Sizing == nil {
		return nil
	}
	var owed []string
	for _, term := range s.Sizing.Terms {
		for _, number := range []*Number{&term.Size, term.Hold, term.Count, term.History} {
			if number != nil && number.Value == "" && number.Owed != "" {
				owed = append(owed, term.What+": "+number.Owed)
			}
		}
		if term.Rate != nil && term.Rate.Value == "" && term.Rate.Owed != "" {
			owed = append(owed, term.What+": "+term.Rate.Owed)
		}
	}
	return owed
}

// OwedBy lists, sorted and once each, the owners whose capacity bound the row's byte limit waits
// for: the issue key that begins each owed number of its Sizing (Number.Owed).
func (s Store) OwedBy() []string {
	if s.Sizing == nil {
		return nil
	}
	var owners []string
	owe := func(owed string) {
		if owner, _, ok := strings.Cut(owed, ":"); ok && !slices.Contains(owners, owner) {
			owners = append(owners, owner)
		}
	}
	for _, term := range s.Sizing.Terms {
		for _, number := range []*Number{&term.Size, term.Hold, term.Count, term.History} {
			if number != nil && number.Value == "" {
				owe(number.Owed)
			}
		}
		if term.Rate != nil && term.Rate.Value == "" {
			owe(term.Rate.Owed)
		}
	}
	slices.Sort(owners)
	return owners
}

// AdoptsStreamID reports whether Apply gives the row's store an identity in StreamIDMetadataKey
// where it is there without one: Stream and PresenceBucket's, against which a reader records
// positions; SessionRecordsBucket's, MailboxStream's and the transfer records', which the read
// service refuses without one; FanoutBucket's, which fan-out refuses without one; and
// PrivateProjectsBucket's, by which a reader tells a list made again from the one it replaced. Apply
// gives one only where the stream's leader answers that the store holds none, and has led for a minute.
func (s Store) AdoptsStreamID() bool {
	switch s.Name() {
	case Stream, "KV_" + PresenceBucket, "KV_" + SessionRecordsBucket, MailboxStream, "KV_" + native.TransfersBucket,
		"KV_" + PrivateProjectsBucket, "KV_" + native.FanoutBucket:
		return true
	}
	return false
}

// CarriesStreamID reports whether Apply takes the configuration of the row's store, its identity among
// it, from the stream's leader alone, and updates it only where that leader has led for a minute, also
// where the store holds an identity.
func (s Store) CarriesStreamID() bool {
	switch s.Name() {
	case "KV_" + PrivateProjectsBucket,
		"KV_" + SessionRecordsBucket,
		"KV_" + native.FanoutBucket:
		return true
	}
	return false
}

func bucketStream(kv *nats.KeyValueConfig, noRollup bool) nats.StreamConfig {
	history := int64(1)
	if kv.History > 0 {
		history = int64(kv.History)
	}
	replicas := kv.Replicas
	if replicas == 0 {
		replicas = 1
	}
	maxBytes := kv.MaxBytes
	if maxBytes == 0 {
		maxBytes = -1
	}
	maxMsgSize := kv.MaxValueSize
	if maxMsgSize == 0 {
		maxMsgSize = -1
	}
	duplicates := 2 * time.Minute
	if kv.TTL > 0 && kv.TTL < duplicates {
		duplicates = kv.TTL
	}
	return nats.StreamConfig{
		Name:              "KV_" + kv.Bucket,
		Subjects:          []string{"$KV." + kv.Bucket + ".>"},
		MaxMsgsPerSubject: history,
		MaxBytes:          maxBytes,
		MaxAge:            kv.TTL,
		MaxMsgSize:        maxMsgSize,
		Storage:           kv.Storage,
		Replicas:          replicas,
		AllowRollup:       !noRollup,
		DenyDelete:        true,
		Duplicates:        duplicates,
		MaxMsgs:           -1,
		MaxConsumers:      -1,
		AllowDirect:       true,
		Discard:           nats.DiscardNew,
	}
}

func objectStream(object *nats.ObjectStoreConfig) nats.StreamConfig {
	replicas := object.Replicas
	if replicas == 0 {
		replicas = 1
	}
	maxBytes := object.MaxBytes
	if maxBytes == 0 {
		maxBytes = -1
	}
	var compression nats.StoreCompression
	if object.Compression {
		compression = nats.S2Compression
	}
	return nats.StreamConfig{
		Name:        "OBJ_" + object.Bucket,
		Description: object.Description,
		Subjects:    []string{"$O." + object.Bucket + ".C.>", "$O." + object.Bucket + ".M.>"},
		MaxAge:      object.TTL,
		MaxBytes:    maxBytes,
		Storage:     object.Storage,
		Replicas:    replicas,
		Placement:   object.Placement,
		Discard:     nats.DiscardNew,
		AllowRollup: true,
		AllowDirect: true,
		Metadata:    object.Metadata,
		Compression: compression,
	}
}

// SubjectsOverlap reports whether some literal subject matches both a and b, each a subject or a
// subject pattern, by NATS's rule for wildcards: * matches exactly one token, and > as the last
// token matches one or more.
func SubjectsOverlap(a, b string) bool {
	x, y := strings.Split(a, "."), strings.Split(b, ".")
	for i := 0; ; i++ {
		if i == len(x) || i == len(y) {
			return len(x) == len(y)
		}
		if x[i] == ">" || y[i] == ">" {
			return true
		}
		if x[i] != "*" && y[i] != "*" && x[i] != y[i] {
			return false
		}
	}
}
