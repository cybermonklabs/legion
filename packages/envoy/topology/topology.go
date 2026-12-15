// Package topology declares JetStream stores of Envoy's hub that no serving program makes for
// itself, each with its consumers and the source of its settings (Declared): the CI revisions
// stream with Dispatch's durable, the listener state bucket, the measurement job's stream, the
// Legion task bucket and the CI events stream. Each call to Declared returns fresh values that
// callers may change.
//
// The package imports the standard library, nats.go, cievidence for the CI names and legiontasks
// for the task bucket's name, and nothing else of the Envoy module. natsgrant builds the topology
// service's grant from this table and imports internal/bus, and internal/bus takes the listener
// state bucket's name from here, so an import of either package would make a cycle.
package topology

import (
	"crypto/sha256"
	"encoding/hex"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/legiontasks"
)

// The names of the stores the table declares, taking CI's names from its public contract.
const (
	// CIRevisionsStream holds each CI revision until Dispatch's durable, DispatchCIRevisionsDurable,
	// acknowledges it.
	CIRevisionsStream = cievidence.RevisionsStream
	// CIRevisionsSubjectPrefix begins the subject of every revision CIRevisionsStream stores.
	CIRevisionsSubjectPrefix = cievidence.RevisionsSubjectPrefix
	// DispatchCIRevisionsDurable is Dispatch's pull durable on CIRevisionsStream.
	DispatchCIRevisionsDurable = cievidence.DispatchDurable
	// ListenerStateBucket is the bucket of a machine's delivery lease, its stopping pods'
	// clean-hand-back marks and its delivery ledger (internal/bus names its keys).
	ListenerStateBucket = "envoy_listener"
	// MeasureStream is the measurement job's stream, on subjects of its own that no grant
	// publishes on.
	MeasureStream = "ENVOY_MEASURE"
	// CIEventsStream is the CI lane's stream: each workflow_job delivery the webhook listener
	// takes, of every action and every repository, kept raw on CIEventsSubjects for the event
	// store's writer to read.
	CIEventsStream = "ENVOY_CI_EVENTS"
	// CIEventsSubjects is CIEventsStream's one subject, the CI lane's family
	// notifications.ci.<owner>.<repo>.<kind>, which the notification stream does not capture.
	CIEventsSubjects = "notifications.ci.>"
)

// ciRevisionsSubjects is the one subject of CIRevisionsStream, and the filter of its durable.
const ciRevisionsSubjects = cievidence.RevisionsSubjects

// measureSubjects is the one subject of MeasureStream.
const measureSubjects = "envoy-measure.>"

// Version is the version of the table's rules, which CIRevisionsStream carries under
// VersionMetadataKey.
const Version = "1"

// The metadata keys of CIRevisionsStream, the one store whose row declares metadata: nats.go
// v1.55.0's KeyValueConfig has no metadata to give a bucket (kv.go:280-297).
const (
	// VersionMetadataKey holds Version.
	VersionMetadataKey = "envoy.topology.version"
	// InputsMetadataKey holds "sha256:" and the lowercase hex SHA-256 of the canonical JSON of the
	// inputs the apply took (inputsDigest).
	InputsMetadataKey = "envoy.topology.inputs"
)

// noInputs is the canonical JSON of the inputs an apply of this table takes: none.
const noInputs = "{}"

// inputsDigest is the value of InputsMetadataKey for an apply that takes no inputs.
func inputsDigest() string {
	sum := sha256.Sum256([]byte(noInputs))
	return "sha256:" + hex.EncodeToString(sum[:])
}

// revisionsMaxBytes is CIRevisionsStream's byte limit, ⌈3,600 × 10 × r × s ÷ 0.7⌉ rounded up to a
// whole MiB (ciRevisionsLimit): r = 84.73025210084033 writes a second and s =
// 11,652.436880503144 B give 50,776,144,172.96 B, 48,423.90 MiB, so 48,424 MiB, which is
// 50,776,244,224 bytes.
const revisionsMaxBytes = 48_424 << 20

// measureMaxBytes is MeasureStream's byte limit: the stream stores nothing, and an account may
// require a limit.
const measureMaxBytes = 1 << 20

// ciEventsMaxAge is CIEventsStream's age. The event store's writer reads each message within a
// minute, so the age is what the stream keeps through a stopped writer: a rollout and its
// rollback, and an operator's repair after the writer's freshness alert, within one working
// session.
const ciEventsMaxAge = 6 * time.Hour

// ciEventsDuplicates is CIEventsStream's duplicate window. The one repeat of a delivery the
// stream sees is the listener's own resend after a lost acknowledgement, seconds later: GitHub
// sends a delivery again only when asked, and the webhook route answers every workflow_job 200,
// so the redelivery sweep asks for none. Each message id in the window costs each server about
// 147 bytes of heap, so a 6-hour window at ten times would hold 6.3 million of them.
const ciEventsDuplicates = 2 * time.Minute

// ciEventsMaxBytes is CIEventsStream's byte limit: ten times the modelled raw workflow_job bytes
// of ciEventsMaxAge, as stored, fill 70% of it, rounded up to a whole MiB. The model gives
// 58,201,874,522 bytes of raw workflow_job deliveries per 72 hours at today's demand
// (ciEventsModel). The stream stores each as its envelope, subject and two headers, 36,945 bytes
// for the four recorded examples' 32,333 bytes of body. So ⌈58,201,874,522 × 10 × 6 ÷ 72 ×
// 36,945 ÷ 32,333 ÷ 0.7⌉ is 79,171,223,202 bytes, 75,503.6 MiB, so 75,504 MiB, 79,171,682,304
// bytes (73.73 GiB).
const ciEventsMaxBytes = 75_504 << 20

// ciEventsModel is the source of ciEventsMaxBytes' raw bytes: INFRA-8514's census model, a model
// and not a measurement, with no confidence interval and a provisional list of installations.
const ciEventsModel = "dispatch://INFRA-8514/artifact/ci-census-model-b2eaf9dd549baaad79d1f768db5230aef31c1b9787ab469fde13b06243c18a6d@v1 (sha256:b2eaf9dd549baaad79d1f768db5230aef31c1b9787ab469fde13b06243c18a6d), its workflow_job row as dispatch://INFRA-7052/comment/6f32fb7a-38f8-4b67-b5c8-f10d91175e6e states it"

// Store is one row of the table: a stream or a bucket, its declared consumers, its owner and the
// source of its settings. Exactly one of Stream and Bucket is set.
type Store struct {
	// Stream is a stream's declared configuration, nil for a bucket.
	Stream *nats.StreamConfig
	// Bucket is a bucket's declared configuration, as its program opens it, nil for a stream.
	// Apply and Check work on the bucket's stream, KV_<bucket>, with the configuration nats.go
	// gives it (Config).
	Bucket *nats.KeyValueConfig
	// Consumers are the stream's declared consumers, each a durable.
	Consumers []Consumer
	// Owner is the issue whose decision the row's values are.
	Owner string
	// Source is where the row's settings come from.
	Source string
	// Limit is how the stream's byte limit is sized, for a row whose limit comes from measured
	// readings, and nil for every other row.
	Limit *ByteLimit
}

// Consumer is one declared consumer of a store, with its owner and the source of its settings.
type Consumer struct {
	// Config is the consumer's declared configuration. Its Durable names it.
	Config nats.ConsumerConfig
	// Owner is the issue whose decision the consumer's values are.
	Owner string
	// Source is where the consumer's settings come from.
	Source string
}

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
	EvaluatedAt time.Time
}

// readingsTakenAt is the evaluation time of the readings ciRevisionsLimit takes:
// 2026-12-09T19:46:38Z.
var readingsTakenAt = time.Unix(1796845598, 0).UTC()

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
	}
}

// Declared is the table, in this order: CIRevisionsStream with its one consumer,
// DispatchCIRevisionsDurable; the bucket ListenerStateBucket; MeasureStream; the bucket
// legiontasks.Bucket; and CIEventsStream. Every row is on file storage at 3 replicas. Each call
// returns fresh values, so a caller may change its copy.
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
		{
			Stream: &nats.StreamConfig{
				Name:       CIEventsStream,
				Subjects:   []string{CIEventsSubjects},
				Retention:  nats.LimitsPolicy,
				Storage:    nats.FileStorage,
				Replicas:   3,
				Discard:    nats.DiscardNew,
				MaxAge:     ciEventsMaxAge,
				Duplicates: ciEventsDuplicates,
				MaxBytes:   ciEventsMaxBytes,
			},
			Owner:  "dispatch://LINUX-2194",
			Source: `dispatch://LINUX-2194/spec, Design, "The event store, and one record of each event (R23)", on dispatch://INFRA-6725/spec#b-ev-ci-job-capacity and dispatch://INFRA-7052/spec#b-storage-ci-stream: notifications.ci.> alone, limits retention, discard new, three file copies, a short age; the byte limit is ciEventsMaxBytes, from ` + ciEventsModel,
		},
	}
}

// Name is the name of the store's stream: Stream's name, or KV_<bucket> for a bucket.
func (s Store) Name() string {
	if s.Bucket != nil {
		return "KV_" + s.Bucket.Bucket
	}
	return s.Stream.Name
}

// Config is the stream configuration the row declares: Stream, or for a bucket the stream nats.go
// makes for it (bucketStream).
func (s Store) Config() nats.StreamConfig {
	if s.Bucket != nil {
		return bucketStream(s.Bucket)
	}
	return *s.Stream
}

// bucketStream is the stream nats.go v1.55.0's CreateKeyValue makes for kv, a bucket with no
// description, placement, republish, mirror, source or compression, on nats-server 2.7.2 or later
// (kv.go:422-534): one subject, $KV.<bucket>.>; its history, 1 when unset, as the per-subject
// limit; its TTL as the age; its byte and value-size limits, -1 when unset; roll-ups and direct
// gets allowed and deletes refused; a duplicate window of 2 minutes, or the TTL where that is
// shorter; no message or consumer limit; and discard new.
func bucketStream(kv *nats.KeyValueConfig) nats.StreamConfig {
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
		AllowRollup:       true,
		DenyDelete:        true,
		Duplicates:        duplicates,
		MaxMsgs:           -1,
		MaxConsumers:      -1,
		AllowDirect:       true,
		Discard:           nats.DiscardNew,
	}
}
