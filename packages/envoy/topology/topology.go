<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
// Package topology declares JetStream stores of Envoy's hub, each with its consumers and the
// source of its settings (Declared). The webhook listener is the only serving program that
// creates stores in this table: it makes the CI events stream and ClickHouse's durable if absent.
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
// Package topology declares JetStream stores of Envoy's hub that no serving program makes for
// itself, each with its consumers and the source of its settings (Declared): the CI revisions
// stream with Dispatch's durable, the listener state bucket, the measurement job's stream and the
// Legion task bucket. Each call to Declared returns fresh values that callers may change.
=======
// Package topology declares every JetStream store of Envoy's hub: each stream, key-value bucket
// and object store, with its declared consumers, its owner, its writer and write rule, whether the
// backup takes it, its size in production where production holds it, and the source of its
// settings (Declared, DeclaredFor). Each owner's rows sit in a file of their own,
// rows_<owner key in lower case>.go, and each row's Owner is that key, so a change to a row is a
// change to its owner's file. Each call to Declared returns fresh values that callers may change.
//
// Each byte limit keeps 30% of itself free at ten times today's load. A row production has held
// for 7 days takes ⌈10 × its 7-day maximum ÷ 0.7⌉ bytes, rounded up to a whole MiB (Measured), or
// 64 MiB where that maximum is 0. Every other row takes at least ⌈its stated input at ten times ÷
// 0.7⌉, rounded up to a MiB (Sizing), each number of the input with its source: the bytes of its
// terms, or of the population a stream states whole (Population), CIEventsStream's. The two rows
// sized by a rate, CIRevisionsStream and DPoPProofBucket, keep their stated input once measured too
// and take the larger of the two limits. A key-value bucket production does not hold states its
// input as a bound on every key it keeps, its system keys and the inactive records and markers it
// keeps among them, each key's largest record and the records it keeps of each key (Term.History),
// and keeps 64 MiB where that input ÷ 0.7 is smaller.
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
//
// The package imports the standard library, nats.go, cievidence for the CI names and legiontasks
// for the task bucket's name, and nothing else of the Envoy module
// (TestTopologyImportsNoServingPackage). natsgrant builds the topology service's grant from this
// table and imports internal/bus, and internal/bus takes its store names from here, so an import
// of either package would make a cycle.
package topology

import (
	"crypto/sha256"
	"encoding/hex"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/cievidence"
)

// The names of the stores the table declares, and the metadata keys of the notification stream.
// CI's names come from its public contract; internal/bus, natsgrant and every other package
// take the table's names from here.
const (
	// Stream is the notification stream: every notification Envoy stores, the listener's own
	// kept, resume and takeover lanes, and the reserved store-service records
	// (internal/bus.StreamCarriedSubjects).
	Stream = "ENVOY_NOTIFICATIONS"
	// StreamIDMetadataKey holds a stream's identity. Apply gives a new stream its identity;
	// streams update fills a missing one. A restore or explicit new-epoch command changes it,
	// so readers can report a gap even where the recovered sequence reaches an old cursor.
	StreamIDMetadataKey = "envoy_stream_id"
	// ServerMetadataPrefix names metadata owned by nats-server, not the declaration.
	ServerMetadataPrefix = "_nats."
	// StreamGenerationMetadataKey holds the notification stream's settings generation.
	// Older owning builds read it before changing the stream and leave a higher generation alone.
	StreamGenerationMetadataKey = "dispatch.stream-generation"
	// CatchupRetirementsDurable is the catch-up service's one durable on Stream, a pull consumer
	// of the retirement requests (notifications.envoy.retire.*) that Stream's row declares, so the
	// topology's provisioning makes it and no serving process creates it. Every grant natsgrant
	// builds denies its delete by this exact name.
	CatchupRetirementsDurable = "catchup-retirements"

	// InterestBucket holds each session's interests, keyed by session id (internal/store).
	InterestBucket = "envoy_interests"
	// RoleClaimBucket holds each role lane's claim, its holder session, keyed by role
	// (internal/store).
	RoleClaimBucket = "envoy_roles"
	// SessionBucket holds each live session's registration, keyed by session id
	// (internal/session).
	SessionBucket = "envoy_sessions"
	// KnownSessionBucket holds one record per session that registered in the last 30 days, keyed
	// by session id (internal/session).
	KnownSessionBucket = "envoy_known_sessions"
	// CIStateBucket holds the CI state of each commit of a pull request (internal/cistore).
	CIStateBucket = cievidence.BucketName
	// CIEvidenceBucket holds each pull request head's CI evidence record, its kept revision text
	// and its sending state, apart from CIStateBucket.
	CIEvidenceBucket = cievidence.EvidenceBucketName
	// LegionAgentBucket holds the Legion agent registry (internal/legionagents).
	LegionAgentBucket = "legion_agents"
	// DPoPProofBucket holds one record per RFC 9449 proof a listener has already spent, keyed by
	// the proof's jti and target URI (cmd/listener/brokerauth.go).
	DPoPProofBucket = "envoy_dpop_proofs"
	// WebhookRedeliveryBucket holds the cursor and records of the sweep of the GitHub App
	// webhook's failed deliveries (internal/dispatch/redeliver).
	WebhookRedeliveryBucket = "envoy_webhook_redelivery"
	// ListenerStateBucket is the bucket of a machine's delivery lease, its stopping pods'
	// clean-hand-back marks and its delivery ledger (internal/bus names its keys).
	ListenerStateBucket = "envoy_listener"
	// LastSeenBucket holds each session's last-seen record (internal/bus.LastSeenPrefix).
	LastSeenBucket = "envoy_last_seen"
	// PrivateProjectsBucket holds one key per private project, its value the repositories Dispatch
	// names for it.
	PrivateProjectsBucket = "envoy_private_projects"
	// SessionConsumersBucket records each listener session's consumer name on the notification
	// stream (envoy-infra consumer-names).
	SessionConsumersBucket = "envoy_session_consumers"

	// CIRevisionsStream holds each CI revision until Dispatch's durable, DispatchCIRevisionsDurable,
	// acknowledges it.
	CIRevisionsStream = cievidence.RevisionsStream
	// CIRevisionsSubjectPrefix begins the subject of every revision CIRevisionsStream stores.
	CIRevisionsSubjectPrefix = cievidence.RevisionsSubjectPrefix
	// DispatchCIRevisionsDurable is Dispatch's pull durable on CIRevisionsStream.
	DispatchCIRevisionsDurable = cievidence.DispatchDurable
	// CIEventsStream is the CI events stream: each CI event of a pull request's checks and
	// workflows, on its subject under CIEventsSubjectPrefix
	// (notifications.ci.<owner>.<repository>.<kind>), none of which Stream carries. Its row sizes
	// it from the CI lane's 72-hour population (Population). natsgrant's inventory of the grants
	// that reach the stream (TestNoGrantButTopologyJSReadAndBackupReachesTheCIEventsStream) reads
	// its name and subjects from here.
	CIEventsStream = "ENVOY_CI_EVENTS"
	// CIEventsSubjectPrefix begins the subject of every event CIEventsStream stores.
	CIEventsSubjectPrefix = "notifications.ci."
	// MeasureStream is the measurement job's stream, on subjects of its own that no grant
	// publishes on.
	MeasureStream = "ENVOY_MEASURE"
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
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
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
=======

	// IntakeDeliveriesStream holds each stored attempt of a GitHub or Slack delivery until the
	// intake processor's durable for its sender acknowledges it (INFRA-8421).
	IntakeDeliveriesStream = "ENVOY_INTAKE_DELIVERIES"
	// IntakeBodiesObjectStore holds each delivery body above 512 KiB, one object for each attempt
	// of the receiver.
	IntakeBodiesObjectStore = "envoy_intake_bodies"
	// IntakeHeldBucket holds each whole delivery that NATS refused an envelope of for good.
	IntakeHeldBucket = "envoy_intake_held"
	// IntakeCIPendingStream holds a copy of each stored GitHub delivery whose CI-lane publications
	// the lane did not take.
	IntakeCIPendingStream = "ENVOY_INTAKE_CI_PENDING"
	// IntakeCIPendingBodiesObjectStore holds each body above 512 KiB of a pending copy.
	IntakeCIPendingBodiesObjectStore = "envoy_intake_ci_pending_bodies"
	// IntakeStateBucket holds the intake processor's hand-over, lease, back-off, pacing, call and
	// reconcile records.
	IntakeStateBucket = "envoy_intake_state"
	// IntakeGitHubDurable is the processor's durable on IntakeDeliveriesStream for GitHub.
	IntakeGitHubDurable = "envoy-intake-github"
	// IntakeSlackDurable is the processor's durable on IntakeDeliveriesStream for Slack.
	IntakeSlackDurable = "envoy-intake-slack"
	// IntakeCIPendingDurable is the processor's durable on IntakeCIPendingStream.
	IntakeCIPendingDurable = "envoy-intake-ci-pending"
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
)

// Version is the version of the table's rules, which every store's rendered configuration carries
// under VersionMetadataKey. Each change of a row takes a new version and a new pinned rendering,
// testdata/version-<Version>.json (TestTheTopologyEqualsItsVersionsPinnedRendering).
const Version = "5"

// StreamGeneration is 1000 plus Version, stamped on Stream under StreamGenerationMetadataKey.
// This range is above the retired owning builds' generations, so they leave the stream unchanged.
const StreamGeneration = "1005"

// The metadata keys the table stamps on every store's rendered configuration (Config).
const (
	// VersionMetadataKey holds Version.
	VersionMetadataKey = "envoy.topology.version"
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
	// InputsMetadataKey holds "sha256:" and the lowercase hex SHA-256 of the canonical JSON of the
	// inputs the apply took (InputsDigest).
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
	// InputsMetadataKey holds "sha256:" and the lowercase hex SHA-256 of the canonical JSON of the
	// inputs the apply took (inputsDigest).
=======
	// InputsMetadataKey holds the digest of the inputs the rows were declared for (InputsDigest).
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
	InputsMetadataKey = "envoy.topology.inputs"
)

// Replicas is the copies the table keeps of every store and each declared consumer, on file
// storage, on a hub whose servers form a cluster (R6), however many of its servers run. Every row
// declares it (TestEveryStoreKeepsThreeFileCopies), and DeclaredFor renders every row at it unless
// its inputs name another count.
const Replicas = 3

<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
// InputsDigest is the value of InputsMetadataKey for an apply that takes no inputs.
func InputsDigest() string {
	sum := sha256.Sum256([]byte(noInputs))
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
// inputsDigest is the value of InputsMetadataKey for an apply that takes no inputs.
func inputsDigest() string {
	sum := sha256.Sum256([]byte(noInputs))
=======
// Inputs are what an apply takes beside the table: the session bucket's age, the one setting of
// the table a deployment chooses, and the copies every store takes, which no deployment chooses.
type Inputs struct {
	// SessionMaxAge is SessionBucket's age, the lifetime of a session's registration record. 0 or
	// less is the default, 2 hours (DefaultInputs).
	SessionMaxAge time.Duration
	// Replicas is the copies every store and each declared consumer takes. 0 or less is the
	// table's own, Replicas. No flag, setting or environment variable sets it: an apply reads it
	// from the server it reaches (internal/topology.Copies), one copy on a server in no cluster,
	// which refuses more, and Replicas on a server in a cluster; a test fixture of a cluster of
	// another size names its own (internal/testnats.WithReplicas).
	Replicas int
}

// defaultSessionMaxAge is SessionBucket's age when a deployment sets none: 2 hours, the
// ENVOY_SESSION_MAX_AGE production sets today (agent-infra envoy-cluster/listener.go) and
// internal/bus.SessionBucketMaxAge.
const defaultSessionMaxAge = 2 * time.Hour

// DefaultInputs are the inputs of a deployment that sets none: a session age of 2 hours, at the
// table's own copies.
func DefaultInputs() Inputs { return Inputs{SessionMaxAge: defaultSessionMaxAge, Replicas: Replicas} }

// resolved is i with each unset input at its default.
func (i Inputs) resolved() Inputs {
	if i.SessionMaxAge <= 0 {
		i.SessionMaxAge = defaultSessionMaxAge
	}
	if i.Replicas <= 0 {
		i.Replicas = Replicas
	}
	return i
}

// InputsDigest is the value of InputsMetadataKey for rows declared for inputs: "sha256:" and the
// lowercase hex SHA-256 of the inputs' canonical JSON, each unset input at its default:
// {"session_max_age":"<Go duration>"} at the table's own copies, Replicas, and
// {"replicas":<copies>,"session_max_age":"<Go duration>"} at any other count. So rows declared at
// the same version for another age, or at another count of copies, carry another digest on every
// store: a store made at one copy reads stale on a hub whose stores carry the table's own. The
// table at its own copies keeps the digest it carried before the copies entered the digest, the one
// testdata/version-2.json pins and every hub applied at that version holds. A Go duration's text
// holds no quote or backslash, so it needs no escape.
func InputsDigest(inputs Inputs) string {
	inputs = inputs.resolved()
	age := `"session_max_age":"` + inputs.SessionMaxAge.String() + `"`
	canonical := "{" + age + "}"
	if inputs.Replicas != Replicas {
		canonical = `{"replicas":` + strconv.Itoa(inputs.Replicas) + "," + age + "}"
	}
	sum := sha256.Sum256([]byte(canonical))
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
	return "sha256:" + hex.EncodeToString(sum[:])
}

<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
// revisionsMaxBytes is CIRevisionsStream's byte limit, ⌈3,600 × 10 × r × s ÷ 0.7⌉ rounded up to a
// whole MiB (ciRevisionsLimit): r = 84.73025210084033 writes a second and s =
// 11,652.436880503144 B give 50,776,144,172.96 B, 48,423.90 MiB, so 48,424 MiB, which is
// 50,776,244,224 bytes.
const revisionsMaxBytes = 48_424 << 20

// measureMaxBytes is MeasureStream's byte limit: the stream stores nothing, and an account may
// require a limit.
const measureMaxBytes = 1 << 20

// ciEventsMaxBytes is CIEventsStream's byte limit, ⌈259,200 × 1 × (r₁ × s₁ + r₂ × s₂) ÷ 0.7⌉
// rounded up to a whole MiB (ciEventsLimit): workflow_job at r₁ = 27.014722222222222 messages a
// second of s₁ = 10,615 B and workflow_run at r₂ = 3.099715531705423 messages a second of
// s₂ = 24,963 B give 134,835,645,676.59 B, 128,589.29 MiB, so 128,590 MiB, which is
// 134,836,387,840 bytes.
const ciEventsMaxBytes = 128_590 << 20

// Store is one row of the table. Exactly one of Stream, Bucket and Object is set.
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
// revisionsMaxBytes is CIRevisionsStream's byte limit, ⌈3,600 × 10 × r × s ÷ 0.7⌉ rounded up to a
// whole MiB (ciRevisionsLimit): r = 84.73025210084033 writes a second and s =
// 11,652.436880503144 B give 50,776,144,172.96 B, 48,423.90 MiB, so 48,424 MiB, which is
// 50,776,244,224 bytes.
const revisionsMaxBytes = 48_424 << 20

// measureMaxBytes is MeasureStream's byte limit: the stream stores nothing, and an account may
// require a limit.
const measureMaxBytes = 1 << 20

// Store is one row of the table: a stream or a bucket, its declared consumers, its owner and the
// source of its settings. Exactly one of Stream and Bucket is set.
=======
// Store is one row of the table: a stream, a bucket or an object store, its declared consumers,
// its owner, its writer and write rule, whether the backup takes it, its measured size and stated
// sizing input, and the source of its settings. Exactly one of Stream, Bucket and ObjectStore is
// set.
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
type Store struct {
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
	// Stream is a stream's declared configuration, nil for a bucket.
=======
	// Stream is a stream's declared configuration, nil for a bucket or an object store.
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
	Stream *nats.StreamConfig
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
	// Bucket is a bucket's declared configuration, as its program opens it, nil for a stream.
	// Apply and Check work on the bucket's stream, KV_<bucket>, with the configuration nats.go
	// gives it (Config).
=======
	// Bucket is a bucket's declared configuration, as its program opens it, nil for a stream or an
	// object store. Apply and Check work on the bucket's stream, KV_<bucket>, with the
	// configuration nats.go gives it (Config).
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
	Bucket *nats.KeyValueConfig
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
	Object *nats.ObjectStoreConfig
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
=======
	// ObjectStore is an object store's declared configuration, nil for a stream or a bucket.
	// Apply and Check work on the store's stream, OBJ_<store> (ObjectStoreStream), with the
	// configuration nats.go gives it (Config).
	ObjectStore *nats.ObjectStoreConfig
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
	// Consumers are the stream's declared consumers, each a durable.
	Consumers []Consumer
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
	// Owner identifies the rule or component that owns the row's values.
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
	// Owner is the issue whose decision the row's values are.
=======
	// ConsumerSource is the stream's one JetStream source, another row's stream read through a
	// durable consumer of it, nil for a row whose stream takes no source. A row declares its source
	// here alone and leaves its Stream's own Sources empty: a create sends no source (WireConfig).
	ConsumerSource *ConsumerSource
	// HeldSourceRestore marks an origin bucket for held restore payload reads of its one declared
	// consumer-source pair and publishes to its head and sync keys. ValidateSources requires the
	// exact head/sync transforms; ConsumerSource alone grants no such payload rights.
	HeldSourceRestore bool
	// Owner is the key of the issue whose decision the row's values are, such as INFRA-7052, and
	// the row sits in that issue's file, rows_<key in lower case>.go.
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
	Owner string
	// Source is where the row's settings come from.
	Source string
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
	// Limit is how the stream's byte limit is sized, for a row whose limit comes from readings,
	// and nil for every other row.
	Limit *ByteLimit
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
	// Limit is how the stream's byte limit is sized, for a row whose limit comes from measured
	// readings, and nil for every other row.
	Limit *ByteLimit
=======
	// Writer is the program that writes the store, or why none does.
	Writer string
	// WriteRule is what the writer writes: the store's keys or subjects, and when a record changes
	// or leaves.
	WriteRule string
	// BackedUp is whether the backup takes the store.
	BackedUp bool
	// Measured is the store's size in production over the 7 days before the readings of
	// testdata/measured-2026-12-10.json, for a store production held for those 7 days, and nil for
	// every other row.
	Measured *MeasuredStore
	// Sizing is the row's stated input: for each store production has not held for 7 days, and in
	// either class for the rows sized by a rate, CIRevisionsStream and DPoPProofBucket. Nil for a
	// row whose limit comes from its measured bytes alone.
	Sizing *Sizing
	// AllowMsgTTL is, for a bucket, whether its stream takes a per-message TTL (Nats-TTL) on its
	// keys (nats.StreamConfig.AllowMsgTTL), with no subject delete-marker TTL: nats.go's
	// KeyValueConfig allows the one only beside the other (the jetstream package's LimitMarkerTTL),
	// and no row sets a marker TTL, so the row states it here and Config renders it.
	AllowMsgTTL bool
	// NoRollup makes a bucket refuse Nats-Rollup headers (allow_rollup_hdrs false). Its stream
	// is created from Config rather than CreateKeyValue, which always allows roll-ups. A copied
	// bucket cannot set it: envoy-infra buckets create uses CreateKeyValue.
	NoRollup bool
	// AllowAtomic is whether the row's stream, a bucket's or an object store's among them, takes
	// atomic batch publishes (allow_atomic). nats.go v1.55.0's StreamConfig has no such field, so
	// the row states it here and Config does not render it: each create of the store sends it
	// beside Config (CreateConfig), and each update keeps the value the server holds (WireConfig).
	AllowAtomic bool

	// stamps are the metadata the row's rendered configuration carries (Config): VersionMetadataKey
	// and InputsMetadataKey, and on Stream StreamGenerationMetadataKey too. DeclaredFor sets them.
	stamps map[string]string
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
}

// Consumer is one declared consumer of a store, with its owner and the source of its settings.
type Consumer struct {
	// Config is the consumer's declared configuration. Its Durable names it.
	Config nats.ConsumerConfig
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
	// Owner identifies the rule or component that owns the consumer's values.
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
	// Owner is the issue whose decision the consumer's values are.
=======
	// Owner is the key of the issue whose decision the consumer's values are.
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
	Owner string
	// Source is where the consumer's settings come from.
	Source string
	// FreshlyNamed is true for a consumer that its creator names by the hub's consumer-name mode:
	// under Durable in the fixed mode, and under a fresh name of its own in the fresh mode, where
	// nothing makes it under Durable. False is a consumer every mode makes under Durable.
	FreshlyNamed bool
}

<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
// ByteLimit is how a stream's byte limit is sized from readings: Budget of the writes the stream
// holds (under interest retention, those no reader has acknowledged), written at Multiplier times
// the busiest hour's rate of each of Loads, each message of its load's size, fills Fill of the
// limit, so the limit is ⌈Budget × Multiplier × Σ(Rateₖ × Sizeₖ) ÷ Fill⌉ bytes, rounded up to a
// whole MiB. For a stream with no age limit Budget is a capacity, not an expiry; for one with an
// age limit it is that age, so at those rates and sizes the stream holds each message until it
// ages out. Larger messages or a higher rate fill it sooner.
type ByteLimit struct {
	// Loads are the kinds of message the stream holds, each with its size and rate.
	Loads []Load
	// Multiplier is how many times each load's Rate the limit holds.
	Multiplier int
	// Budget is how long the stream holds the writes of Multiplier times the loads' rates.
	Budget time.Duration
	// Fill is the share of the limit that Budget's writes fill.
	Fill float64
	// Source is where Multiplier, Budget and Fill come from.
	Source string
}

// Load is one kind of message a stream holds, with the bytes of one message and the busiest hour's
// rate of that kind.
type Load struct {
	// Kind names the kind of message; a file of topology/testdata names its readings
	// <Kind>.size and <Kind>.rate.
	Kind string
	// Size is the bytes of one message.
	Size Reading
	// Rate is the busiest hour's write rate, in messages a second.
	Rate Reading
}

// The sources a Reading is read from.
const (
	// FromPrometheus is Managed Prometheus, read by a PromQL query.
	FromPrometheus = "Managed Prometheus"
	// FromBigQuery is BigQuery, read by a SQL query.
	FromBigQuery = "BigQuery"
	// FromLogs is a program's log lines, read by a log query.
	FromLogs = "logs"
	// FromModel is a model of a value no source holds yet, such as a test that stores an example
	// as the deployed program would.
	FromModel = "model"
)

// Reading is one value a byte limit takes, as a file of topology/testdata records it beside the
// other readings of its time.
type Reading struct {
	// Value is the value as its source returned it, with every digit.
	Value string
	// Source is where it was read: FromPrometheus, FromBigQuery, FromLogs or FromModel.
	Source string
	// Query is the query that returned it, or for a model the test or the rule that gives it.
	Query string
	// EvaluatedAt is the time the query was evaluated at, or the model read.
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
// ByteLimit is how a stream's byte limit is sized from measured readings: Budget of messages that
// no reader has acknowledged, written at Multiplier times Rate, each of Size bytes, fills Fill of
// the limit, so the limit is ⌈Budget × Multiplier × Rate × Size ÷ Fill⌉ bytes, rounded up to a
// whole MiB. The stream has no age limit, so Budget is a capacity, not an expiry.
type ByteLimit struct {
	// Size is the bytes of one message.
	Size Reading
	// Rate is the busiest hour's write rate, in messages a second.
	Rate Reading
	// Multiplier is how many times Rate the limit holds.
	Multiplier int
	// Budget is how long the stream holds the writes of Multiplier times Rate.
	Budget time.Duration
	// Fill is the share of the limit that Budget's writes fill.
	Fill float64
	// Source is where Multiplier, Budget and Fill come from.
	Source string
}

// Reading is one value read from Managed Prometheus, as topology/testdata/revisions-measured.json records
// it beside the other readings of its time.
type Reading struct {
	// Value is the value as Prometheus returned it, with every digit.
	Value string
	// Query is the PromQL query that returned it.
	Query string
	// EvaluatedAt is the time the query was evaluated at, its time= parameter.
=======
// MeasuredStore is a store's size in production as Managed Prometheus reported it, and as
// testdata/measured-2026-12-10.json records it: its largest byte count and its largest subject
// count (a bucket's keys) in the 7 days before EvaluatedAt.
type MeasuredStore struct {
	// Bytes is the store's largest byte count in the 7 days.
	Bytes uint64
	// Subjects is the store's largest subject count in the 7 days.
	Subjects uint64
	// EvaluatedAt is the evaluation time of the byte reading; the fixture records the subject
	// reading's own time beside it.
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
	EvaluatedAt time.Time
}

// measuredAt is the evaluation time of the byte readings of testdata/measured-2026-12-10.json,
// 2026-12-10T01:35:29Z, which every measured row states. Its subject counts were read at
// 2026-12-10T01:36:35Z.
var measuredAt = time.Unix(1796866529, 0).UTC()

<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
// ciRevisionsLimit is how CIRevisionsStream's byte limit, revisionsMaxBytes, is sized: 1 hour of
// revisions that Dispatch has not acknowledged, at ten times the busiest hour's rate, fills 70% of
// the limit. The 1 hour covers a failed rollout of Dispatch's reader and its rollback; past it the
// stream refuses each new revision with its reason, and the publisher keeps the revision owed.
// Its one load's size and rate are the readings of topology/testdata/revisions-measured.json named
// "revision.size" and "revision.rate".
func ciRevisionsLimit() *ByteLimit {
	return &ByteLimit{
		Loads: []Load{{
			Kind: "revision",
			Size: Reading{
				Value:       "11652.436880503144",
				Source:      FromPrometheus,
				Query:       `max by (stream_name) (max_over_time((nats_stream_total_bytes{namespace="envoy",stream_name="KV_envoy_ci_state"} / nats_stream_total_messages{namespace="envoy",stream_name="KV_envoy_ci_state"})[7d:1h]))`,
				EvaluatedAt: readingsTakenAt,
			},
			Rate: Reading{
				Value:       "84.73025210084033",
				Source:      FromPrometheus,
				Query:       `max by (stream_name) (max_over_time(rate(nats_stream_last_seq{namespace="envoy",stream_name="KV_envoy_ci_state"}[1h])[7d:1h]))`,
				EvaluatedAt: readingsTakenAt,
			},
		}},
		Multiplier: 10,
		Budget:     time.Hour,
		Fill:       0.7,
		Source:     "dispatch://INFRA-8492/spec#b-rev-limit, from dispatch://INFRA-7052/spec#b-storage-bytes",
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
// ciRevisionsLimit is how CIRevisionsStream's byte limit, revisionsMaxBytes, is sized: 1 hour of
// revisions that Dispatch has not acknowledged, at ten times the busiest hour's rate, fills 70% of
// the limit. The 1 hour covers a failed rollout of Dispatch's reader and its rollback; past it the
// stream refuses each new revision with its reason, and the publisher keeps the revision owed.
// Size and Rate are the readings of topology/testdata/revisions-measured.json named "size" and "rate".
func ciRevisionsLimit() *ByteLimit {
	return &ByteLimit{
		Size: Reading{
			Value:       "11652.436880503144",
			Query:       `max by (stream_name) (max_over_time((nats_stream_total_bytes{namespace="envoy",stream_name="KV_envoy_ci_state"} / nats_stream_total_messages{namespace="envoy",stream_name="KV_envoy_ci_state"})[7d:1h]))`,
			EvaluatedAt: readingsTakenAt,
		},
		Rate: Reading{
			Value:       "84.73025210084033",
			Query:       `max by (stream_name) (max_over_time(rate(nats_stream_last_seq{namespace="envoy",stream_name="KV_envoy_ci_state"}[1h])[7d:1h]))`,
			EvaluatedAt: readingsTakenAt,
		},
		Multiplier: 10,
		Budget:     time.Hour,
		Fill:       0.7,
		Source:     "dispatch://INFRA-8492/spec#b-rev-limit, from dispatch://INFRA-7052/spec#b-storage-bytes",
=======
// Sizing is a row's stated input: the bytes its Terms hold at ten times today's load, or the bytes
// its Population holds at ten times, each number with its source. The row's byte limit is at least
// ⌈those bytes ÷ 0.7⌉, rounded up to a whole MiB, so that 30% of it stays free. Exactly one of
// Terms and Population is set.
type Sizing struct {
	// Terms are the parts of the input, whose bytes add up; nil where Population is set.
	Terms []Term
	// Population is a stream's whole population over its window, in place of Terms, for a stream
	// whose messages, subjects and bytes were counted or modelled together rather than as a size,
	// a rate and a hold time; nil for a row sized by its Terms.
	Population *Population
	// MaxMsgs is the message-count limit of a stream that sets one, its Stream.MaxMsgs, with its
	// source, and nil for every other row.
	MaxMsgs *Number
	// Source is where the input's rule comes from.
	Source string
}

// Population is the messages a stream holds over one window, the subjects they are on and their
// stored bytes, at today's load and at ten times it, each number with its source. The row's byte
// limit is at least ⌈TenTimes.Bytes ÷ 0.7⌉, rounded up to a whole MiB. Window is the stream's age,
// which its duplicate window equals, so TenTimes.Messages is also the message-id population
// for duplicate-map accounting at ten times.
type Population struct {
	// Window is the seconds one window lasts: the stream's age.
	Window Number
	// Today is one window's messages, subjects and bytes at today's load.
	Today Load
	// TenTimes is one window's messages, subjects and bytes at ten times today's load.
	TenTimes Load
}

// Load is a population's messages over one window, their bytes as the stream stores them, and the
// subjects they are on.
type Load struct {
	// Messages is how many messages the window holds.
	Messages Number
	// Bytes is their bytes.
	Bytes Number
	// Subjects is how many distinct subjects those messages are on: the subjects the window holds,
	// each an entry of the stream's subject index.
	Subjects Number
}

// Term is one part of a Sizing: messages of Size bytes, as many as Rate writes in Hold or, for a
// part its owner bounds by a count rather than a rate, Count. Exactly one of Rate, with Hold, and
// Count is set. For a bucket's keys the term counts keys: Rate is the rate its keys are made and
// Hold the time a key stays until the code deletes it or the bucket's age removes it, or Count is
// the code's cap on them, and History the records the bucket keeps of each key, so that the term
// holds Size × History bytes for each key.
type Term struct {
	// What names what the term counts, such as "GitHub deliveries".
	What string
	// Size is the bytes of one message: for a bucket's key, its largest record as the file store
	// keeps it, the subject, the headers and the value with the record's own bytes (recordBytes).
	Size Number
	// Rate is the messages written each second, or for a bucket the keys made each second, and its
	// basis.
	Rate *Rate
	// Hold is how long, in seconds, the store holds each message Rate writes: its age or TTL, or
	// for a store with no age limit the capacity budget its owner states; for a bucket's key, the
	// time the key stays until the code deletes it or the bucket's age removes it.
	Hold *Number
	// Count is how many messages the store holds at ten times today's load, for a part its owner
	// bounds by a count; for a bucket's keys, the code's cap on them, whose source says why it
	// covers every key of the part the bucket keeps.
	Count *Number
	// History is, for a bucket's keys, how many records the bucket keeps of each key, its
	// History; nil for a term of a stream or an object store.
	History *Number
}

// Rate is a rate of a stated input, in messages a second, with its basis.
type Rate struct {
	Number
	// Basis is whether Value is today's rate or ten times it.
	Basis Basis
}

// Basis is whether a stated rate is today's or ten times today's, so that no input multiplies a
// rate already at ten times by ten again.
type Basis string

const (
	// Today is a rate of today's load: the input takes ten times it.
	Today Basis = "today"
	// TenTimes is a rate at ten times today's load: the input takes it as it is.
	TenTimes Basis = "ten times"
)

// Number is one number of a row's stated input, with its source.
type Number struct {
	// Value is the number with every digit, a decimal or a fraction a/b, and empty while it is not
	// known.
	Value string
	// Source is where the number comes from: an owner's spec, the code, or a fixture of readings.
	Source string
	// Query is the query that returned Value, for a number read from a store of readings: the
	// PromQL query for Managed Prometheus, or the SQL query for Dispatch's database.
	Query string
	// EvaluatedAt is the time Query was evaluated at: its time= parameter, or the database's now()
	// in the read.
	EvaluatedAt time.Time
	// Owed names, while Value is empty, the issue that owes it and the read that gives it.
	Owed string
}

// recordBytes is the bytes nats-server 2.15.3's file store takes for one message whose subject,
// headers and value are subject, header and value bytes long (server/filestore.go
// fileStoreMsgSizeRaw): 22 bytes of the record's length, sequence, time and subject length, the
// subject, the headers and their 4-byte length where it has any, the value, and an 8-byte
// checksum.
func recordBytes(subject, header, value int) int {
	if header == 0 {
		return 22 + subject + value + 8
	}
	return 22 + subject + 4 + header + value + 8
}

// kvUpdateHeader is the most bytes of the headers nats.go v1.55.0 sends with a bucket's create or
// update (kv.go update: Nats-Expected-Last-Subject-Sequence), which nats-server stores with the
// value: "NATS/1.0\r\n", "Nats-Expected-Last-Subject-Sequence: " and a revision of at most 20
// digits with its "\r\n", and the closing "\r\n", 71 bytes (nats.go headerBytes).
const kvUpdateHeader = len("NATS/1.0\r\n") + len("Nats-Expected-Last-Subject-Sequence: ") + 20 + len("\r\n\r\n")

// oneRecordPerKey is the History of a keyed term of a bucket that keeps one record per key, as
// every declared bucket does (TestEveryDeclaredBucketKeepsOneRecordPerKey).
func oneRecordPerKey() *Number {
	return &Number{Value: "1", Source: "the bucket's History, 1: one record per key, a write replacing the record before it"}
}

// holdBarrier is the term of bucket's hold barrier, a system key the writer hold keeps in every
// bucket: internal/holdrecord's Barrier writes the one key $KV.<bucket>.hold.barrier with a plain
// put of the hold's id, a 22-character nuid (infra/writerhold's newHoldID), each put replacing the
// record before it, as infra/streams' BarrierRecordBytes counts it.
func holdBarrier(bucket string) Term {
	return Term{
		What: "the hold barrier",
		Size: Number{
			Value:  strconv.Itoa(recordBytes(len("$KV."+bucket+".hold.barrier"), 0, 22)),
			Source: "internal/holdrecord/client.go Barrier: a plain put on $KV.<bucket>.hold.barrier of a 22-character nuid hold id (infra/writerhold newHoldID), in nats-server 2.15.3's file store record (server/filestore.go fileStoreMsgSizeRaw), as infra/streams BarrierRecordBytes counts it",
		},
		Count:   &Number{Value: "1", Source: "internal/holdrecord/client.go Barrier writes the one key hold.barrier for every hold"},
		History: oneRecordPerKey(),
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
	}
}

<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
// ciEventsLimit is how CIEventsStream's byte limit, ciEventsMaxBytes, is sized: 72 hours of
// workflow_job and workflow_run deliveries, of every action, each kind at its busiest hour's rate
// and its size, fill 70% of the limit, so at those rates and sizes each message ages out (the
// stream's 72-hour age) before the limit drops it; larger messages or a higher rate make the limit
// drop the oldest sooner. Each load's size and rate are the readings of
// topology/testdata/ci-events-readings.json named <kind>.size and <kind>.rate. GitHub's App is not
// subscribed to workflow_job, so its rate is modelled from GitHub's job records, three deliveries
// for each job that ran and two for each skipped one, and its size is GitHub's documented
// completed example, the largest of the four actions, as the webhook route stores it. The App is
// subscribed to workflow_run, so its rate is the busiest hour's attempts in GitHub's job records
// times the deliveries per attempt the listener logged, and its size a completed pull request run
// of the deployment, with its commit message, as the webhook route stores it.
func ciEventsLimit() *ByteLimit {
	return &ByteLimit{
		Loads: []Load{
			{
				Kind: "workflow_job",
				Size: Reading{
					Value:       "10615",
					Source:      FromModel,
					Query:       "internal/webhook's TestACompletedJobTakesTheRowsSizeOnTheStream: the bytes the stream holds once the GitHub route has stored scripts/fixtures/github/recorded/workflow_job-completed.json, compact as GitHub sends a body, its envelope, subject and headers included",
					EvaluatedAt: time.Unix(1797460496, 0).UTC(),
				},
				Rate: Reading{
					Value:       "27.014722222222222",
					Source:      FromModel,
					Query:       "(3 × 15,451 jobs that ran + 2 × 25,450 jobs skipped before they ran) ÷ 3,600 s = 97,253 deliveries an hour; the counts are the busiest hour of completed jobs in `<project>.<dataset>.ci_job_times` over the 168 hours to 2026-12-16T18:00Z (2026-12-11T07:00Z: 40,901 completed, 40,415 queued, 15,451 in progress, 486 waiting), as the INFRA-3663 plan's W1-A section records them",
					EvaluatedAt: time.Unix(1797489007, 0).UTC(),
				},
			},
			{
				Kind: "workflow_run",
				Size: Reading{
					Value:       "24963",
					Source:      FromModel,
					Query:       "internal/webhook's TestACompletedRunTakesItsExampleSizeOnTheStream, run on scripts/fixtures/github/recorded/workflow_run-completed.json with its workflow_run replaced by GitHub's REST answer for a completed pull_request run of the deployment (read 2026-12-17T06:59:14Z), whose head_commit carries a commit message of 1,368 characters: the bytes the stream holds once the GitHub route has stored that body, compact as GitHub sends a body, its envelope, subject and headers included",
					EvaluatedAt: time.Unix(1797490951, 0).UTC(),
				},
				Rate: Reading{
					Value:       "3.099715531705423",
					Source:      FromModel,
					Query:       "workflow_run.attempts × workflow_run.logDeliveries ÷ workflow_run.logAttempts ÷ 3,600 s: 2,468 × 144,922 ÷ 32,052 ÷ 3,600 = 11,158.98 deliveries an hour",
					EvaluatedAt: time.Unix(1797494792, 0).UTC(),
				},
			},
		},
		Multiplier: 1,
		Budget:     72 * time.Hour,
		Fill:       0.7,
		Source:     "dispatch://INFRA-3663/artifact/github-design-md, 5.4 steps 1-2, every action as LINUX-2194's spec R17 asks; the loss of the oldest messages after a store outage of about three days, dispatch://LINUX-2194/comment/6a7a62ff-fc21-4dca-a795-abc92494bb0c",
	}
}

// Declared returns the hub's ordered topology, including intake's stream and body store.
func Declared() []Store {
	intake := Intake(IntakeCopies)
	return []Store{
		{
			Stream: &nats.StreamConfig{
				Name:       CIRevisionsStream,
				Subjects:   []string{ciRevisionsSubjects},
				Retention:  nats.InterestPolicy,
				Storage:    nats.FileStorage,
				Replicas:   3,
				Discard:    nats.DiscardNew,
				MaxAge:     0,
				Duplicates: 2 * time.Minute,
				MaxBytes:   revisionsMaxBytes,
				Metadata:   map[string]string{VersionMetadataKey: Version, InputsMetadataKey: InputsDigest()},
			},
			Consumers: []Consumer{{
				Config: nats.ConsumerConfig{
					Durable:       DispatchCIRevisionsDurable,
					AckPolicy:     nats.AckExplicitPolicy,
					FilterSubject: ciRevisionsSubjects,
					AckWait:       2 * time.Minute,
					Replicas:      3,
				},
				Owner:        "dispatch://INFRA-7399",
				Source:       `dispatch://INFRA-7399/spec, Design, "The consumer", item 2`,
				FreshlyNamed: true,
			}},
			Owner:  "dispatch://INFRA-7052",
			Source: "dispatch://INFRA-8492/spec#b-rev-table, from dispatch://INFRA-7052/spec#b-storage-provisioning; the byte limit is Limit's",
			Limit:  ciRevisionsLimit(),
		},
		{
			Bucket: &nats.KeyValueConfig{
				Bucket:   ListenerStateBucket,
				History:  1,
				TTL:      20 * time.Minute,
				Storage:  nats.FileStorage,
				Replicas: 3,
			},
			Owner:  "dispatch://INFRA-557",
			Source: "cybermonklabs/legion#2404 at 27931d48, cmd/listener/lease_bucket.go, ensureAgedBucket and listenerStateMaxAge",
		},
		{
			Stream: &nats.StreamConfig{
				Name:      MeasureStream,
				Subjects:  []string{measureSubjects},
				Retention: nats.LimitsPolicy,
				MaxBytes:  measureMaxBytes,
				Storage:   nats.FileStorage,
				Replicas:  3,
			},
			Owner:  "dispatch://INFRA-8492",
			Source: "cybermonklabs/legion#6707 at a51db471, internal/streamset/streamset.go:93-96, and measureMaxBytes at :50-51",
		},
		{
			Bucket: &nats.KeyValueConfig{
				Bucket:   legiontasks.Bucket,
				History:  1,
				Storage:  nats.FileStorage,
				Replicas: 3,
			},
			Owner:  "dispatch://INFRA-8492",
			Source: "cybermonklabs/legion#6707 at a51db471, legiontasks/legiontasks.go:47-49 (Config)",
		},
		{
			Stream: &nats.StreamConfig{
				Name:       CIEventsStream,
				Subjects:   []string{CIEventsSubjects},
				Retention:  nats.LimitsPolicy,
				Storage:    nats.FileStorage,
				Replicas:   3,
				Discard:    nats.DiscardOld,
				MaxAge:     72 * time.Hour,
				Duplicates: 2 * time.Minute,
				MaxBytes:   ciEventsMaxBytes,
			},
			Consumers: []Consumer{{
				Config: nats.ConsumerConfig{
					Durable:       ClickHouseCIDurable,
					AckPolicy:     nats.AckExplicitPolicy,
					DeliverPolicy: nats.DeliverAllPolicy,
					ReplayPolicy:  nats.ReplayInstantPolicy,
					MaxDeliver:    -1,
					MaxAckPending: 10_000,
					AckWait:       60 * time.Second,
					FilterSubject: CIEventsSubjects,
					// No replica count of its own: the durable takes its stream's, so the webhook
					// listener can create it on a held stream of fewer copies than this row's,
					// where nats-server refuses a consumer of more copies than its stream.
				},
				Owner:  "dispatch://LINUX-2194",
				Source: "dispatch://LINUX-2194/artifact/plan-md, task e1-durables; the settings of legion#10056's ClickHouseDurableConfig, internal/bus/clickhouse_durable.go:36-45 at 42879881",
			}},
			Owner:  "dispatch://INFRA-3663",
			Source: "dispatch://INFRA-3663/artifact/github-design-md, 5.4 item 2; the byte limit is Limit's",
			Limit:  ciEventsLimit(),
		},
		intake[0],
		intake[1],
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
// Declared is the table, in this order: CIRevisionsStream with its one consumer,
// DispatchCIRevisionsDurable; the bucket ListenerStateBucket; MeasureStream; and the bucket
// legiontasks.Bucket. Every row is on file storage at 3 replicas. Each call returns fresh values,
// so a caller may change its copy.
func Declared() []Store {
	return []Store{
		{
			Stream: &nats.StreamConfig{
				Name:       CIRevisionsStream,
				Subjects:   []string{ciRevisionsSubjects},
				Retention:  nats.InterestPolicy,
				Storage:    nats.FileStorage,
				Replicas:   3,
				Discard:    nats.DiscardNew,
				MaxAge:     0,
				Duplicates: 2 * time.Minute,
				MaxBytes:   revisionsMaxBytes,
				Metadata:   map[string]string{VersionMetadataKey: Version, InputsMetadataKey: inputsDigest()},
			},
			Consumers: []Consumer{{
				Config: nats.ConsumerConfig{
					Durable:       DispatchCIRevisionsDurable,
					AckPolicy:     nats.AckExplicitPolicy,
					FilterSubject: ciRevisionsSubjects,
					AckWait:       2 * time.Minute,
					Replicas:      3,
				},
				Owner:  "dispatch://INFRA-7399",
				Source: `dispatch://INFRA-7399/spec, Design, "The consumer", item 2`,
			}},
			Owner:  "dispatch://INFRA-7052",
			Source: "dispatch://INFRA-8492/spec#b-rev-table, from dispatch://INFRA-7052/spec#b-storage-provisioning; the byte limit is Limit's",
			Limit:  ciRevisionsLimit(),
		},
		{
			Bucket: &nats.KeyValueConfig{
				Bucket:   ListenerStateBucket,
				History:  1,
				TTL:      20 * time.Minute,
				Storage:  nats.FileStorage,
				Replicas: 3,
			},
			Owner:  "dispatch://INFRA-557",
			Source: "cybermonklabs/legion#2404 at 27931d48, cmd/listener/lease_bucket.go, ensureAgedBucket and listenerStateMaxAge",
		},
		{
			Stream: &nats.StreamConfig{
				Name:      MeasureStream,
				Subjects:  []string{measureSubjects},
				Retention: nats.LimitsPolicy,
				MaxBytes:  measureMaxBytes,
				Storage:   nats.FileStorage,
				Replicas:  3,
			},
			Owner:  "dispatch://INFRA-8492",
			Source: "cybermonklabs/legion#6707 at a51db471, internal/streamset/streamset.go:93-96, and measureMaxBytes at :50-51",
		},
		{
			Bucket: &nats.KeyValueConfig{
				Bucket:   legiontasks.Bucket,
				History:  1,
				Storage:  nats.FileStorage,
				Replicas: 3,
			},
			Owner:  "dispatch://INFRA-8492",
			Source: "cybermonklabs/legion#6707 at a51db471, legiontasks/legiontasks.go:47-49 (Config)",
		},
=======
// Declared is the table for a deployment that sets no input: DeclaredFor(DefaultInputs()).
func Declared() []Store { return DeclaredFor(DefaultInputs()) }

// DeclaredFor is the table for inputs, each unset input at its default, in its owners' order:
// INFRA-7052's rows (rows_infra-7052.go), then INFRA-7053's, INFRA-7051's, INFRA-7056's,
// INFRA-557's, INFRA-4015's, INFRA-3862's and INFRA-8376's, each file's rows in its own order.
// Every row is on file storage at the copies its owner declares, Replicas, and where inputs name
// another count every store and each declared consumer takes that count instead (setReplicas). Its
// rendered configuration carries Version and the inputs' digest (Config), which names any count but
// the table's own. Each call returns fresh values, so a caller may change its copy.
func DeclaredFor(inputs Inputs) []Store {
	inputs = inputs.resolved()
	digest := InputsDigest(inputs)
	stores := slices.Concat(
		rowsINFRA7052(),
		rowsINFRA7053(inputs),
		rowsINFRA7051(),
		rowsINFRA7056(),
		rowsINFRA557(),
		rowsINFRA4015(),
		rowsINFRA3862(),
		rowsINFRA8376(),
	)
	for i := range stores {
		if inputs.Replicas != Replicas {
			stores[i].setReplicas(inputs.Replicas)
		}
		stores[i].stamps = map[string]string{VersionMetadataKey: Version, InputsMetadataKey: digest}
		if stores[i].Name() == Stream {
			stores[i].stamps[StreamGenerationMetadataKey] = StreamGeneration
		}
	}
	return stores
}

// setReplicas gives the row's stream, bucket or object store and each of its declared consumers n
// copies.
func (s *Store) setReplicas(n int) {
	switch {
	case s.Bucket != nil:
		s.Bucket.Replicas = n
	case s.ObjectStore != nil:
		s.ObjectStore.Replicas = n
	default:
		s.Stream.Replicas = n
	}
	for i := range s.Consumers {
		s.Consumers[i].Config.Replicas = n
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
	}
}

<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
// Name is the JetStream name, including the KV_ or OBJ_ prefix for a bucket.
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
// Name is the name of the store's stream: Stream's name, or KV_<bucket> for a bucket.
=======
// Name is the name of the store's stream: Stream's name, KV_<bucket> for a bucket, or
// OBJ_<store> for an object store (ObjectStoreStream).
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
func (s Store) Name() string {
	switch {
	case s.Bucket != nil:
		return "KV_" + s.Bucket.Bucket
	case s.ObjectStore != nil:
		return ObjectStoreStream(s.ObjectStore.Bucket)
	default:
		return s.Stream.Name
	}
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
	if s.Object != nil {
		return "OBJ_" + s.Object.Bucket
	}
	return s.Stream.Name
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
	return s.Stream.Name
=======
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
}

<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
// Config returns the declared stream configuration, translating buckets as nats.go does.
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
// Config is the stream configuration the row declares: Stream, or for a bucket the stream nats.go
// makes for it (bucketStream).
=======
// ObjectStoreStreamPrefix begins the stream behind every object store: object store O is the
// stream OBJ_O (nats.go v1.55.0's object.go), as bucket B is KV_B (Name). A grant or a check
// that names a store's backing stream expands an object store's name with it.
const ObjectStoreStreamPrefix = "OBJ_"

// ObjectStoreStream is the stream behind the object store store, OBJ_<store>, the name Store.Name
// gives an object store's row.
func ObjectStoreStream(store string) string { return ObjectStoreStreamPrefix + store }

// Config is the stream configuration the row declares: Stream, or for a bucket or an object store
// the stream nats.go makes for it (bucketStream, objectStoreStream), with the row's stamps
// (VersionMetadataKey, InputsMetadataKey and, on Stream, StreamGenerationMetadataKey) over its own
// metadata. Each call returns fresh values.
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
func (s Store) Config() nats.StreamConfig {
	var config nats.StreamConfig
	switch {
	case s.Bucket != nil:
		config = bucketStream(s.Bucket, s.NoRollup)
	case s.ObjectStore != nil:
		config = objectStoreStream(s.ObjectStore)
	default:
		config = *s.Stream
		config.Subjects = slices.Clone(config.Subjects)
		config.Metadata = maps.Clone(config.Metadata)
	}
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
	if s.Object != nil {
		return objectStream(s.Object)
	}
	return *s.Stream
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
	return *s.Stream
=======
	if s.Bucket != nil && s.AllowMsgTTL {
		config.AllowMsgTTL = true
	}
	if len(s.stamps) > 0 {
		if config.Metadata == nil {
			config.Metadata = make(map[string]string, len(s.stamps))
		}
		maps.Copy(config.Metadata, s.stamps)
	}
	return config
}

// CreateConfig is the configuration a create of the row's stream sends: Config, with the row's
// AllowAtomic, and no source: a row's consumer source is added once its consumer is made
// (ConsumerSource).
func (s Store) CreateConfig() WireConfig {
	return WireConfig{StreamConfig: s.Config(), AllowAtomicPublish: s.AllowAtomic}
}

// WireConfig is a stream configuration as each create and update of a store sends it: nats.go's
// StreamConfig and the settings nats-server keeps that nats.go v1.55.0's lacks, a source's durable
// consumer, allow_msg_schedules and allow_atomic. nats.go's own create and update (AddStream,
// UpdateStream, CreateKeyValue) send its configuration alone, which makes a store without these
// settings, turns allow_atomic off on a store that holds it, replaces a durable source with one
// the server makes its own consumer for, and is refused on a store that holds message schedules,
// which nats-server turns off on no update. So a create sends the row's settings (CreateConfig,
// internal/streamset's Stream.CreateConfig), and an update the ones the server holds
// (internal/streamset's Info.UpdateConfig).
type WireConfig struct {
	nats.StreamConfig
	// Sources are the sources the create or update sends, each whole with the durable consumer it
	// reads through (WireSource). Being shallower, this key is the one encoding/json writes: a
	// create or update never sends StreamConfig's own Sources, whose nats.go type drops a source's
	// consumer and so would send another source. A create sends none (CreateConfig).
	Sources []WireSource `json:"sources,omitempty"`
	// AllowMsgSchedules is allow_msg_schedules: messages the server publishes later, on a subject
	// the message names. No row can set it.
	AllowMsgSchedules bool `json:"allow_msg_schedules,omitempty"`
	// AllowAtomicPublish is allow_atomic: atomic batch publishes (Store.AllowAtomic).
	AllowAtomicPublish bool `json:"allow_atomic,omitempty"`
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
}

// bucketStream is the stream nats.go v1.55.0's CreateKeyValue makes for kv, a bucket with no
// description, placement, republish, mirror, source or compression, on nats-server 2.7.2 or later
// (kv.go:422-534): one subject, $KV.<bucket>.>; its history, 1 when unset, as the per-subject
// limit; its TTL as the age; its byte and value-size limits, -1 when unset; roll-ups and direct
// gets allowed and deletes refused; a duplicate window of 2 minutes, or the TTL where that is
// shorter; no message or consumer limit; and discard new. noRollup instead refuses roll-up headers,
// which requires creating the rendered stream rather than calling CreateKeyValue.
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
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517

// objectStream matches nats.go's CreateObjectStore: chunks and metadata share one stream.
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
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
=======

// objectStoreStream is the stream nats.go v1.55.0's CreateObjectStore makes for store, an object
// store with no description, placement or compression (object.go:248-301): the stream
// OBJ_<store>, on its chunk subjects $O.<store>.C.> and its meta subjects $O.<store>.M.>; its TTL
// as the age; its byte limit, -1 when unset; its copies, 1 when unset; roll-ups and direct gets
// allowed; discard new; and its metadata.
func objectStoreStream(store *nats.ObjectStoreConfig) nats.StreamConfig {
	replicas := store.Replicas
	if replicas == 0 {
		replicas = 1
	}
	maxBytes := store.MaxBytes
	if maxBytes == 0 {
		maxBytes = -1
	}
	return nats.StreamConfig{
		Name:        ObjectStoreStream(store.Bucket),
		Subjects:    []string{"$O." + store.Bucket + ".C.>", "$O." + store.Bucket + ".M.>"},
		MaxAge:      store.TTL,
		MaxBytes:    maxBytes,
		Storage:     store.Storage,
		Replicas:    replicas,
		Discard:     nats.DiscardNew,
		AllowRollup: true,
		AllowDirect: true,
		Metadata:    maps.Clone(store.Metadata),
	}
}

// SubjectsOverlap reports whether some literal subject matches both a and b, each a subject or a
// subject pattern, by NATS's rule for wildcards: * matches exactly one token, and > as the last
// token matches one or more. Two patterns overlap where each token pair is equal or holds a *,
// until one of them ends in > with a token of the other still to match, or both end together.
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
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
