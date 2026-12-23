// Package topology declares JetStream stores of Envoy's hub, each with its consumers and the
// source of its settings (Declared). A serving program makes three of them for itself where the
// hub lacks them and its ENVOY_STREAMS_OPERATOR_MADE is unset: the webhook listener the CI events
// stream with ClickHouse's durable and the merge-state bucket, and Dispatch the webhook redelivery
// bucket. Each call to Declared returns fresh values that callers may change.
//
// The package imports the standard library, nats.go, cievidence for the CI names and legiontasks
// for the task bucket's name, and nothing else of the Envoy module. natsgrant builds the topology
// service's grant from this table and imports internal/bus, and internal/bus takes the names of
// the listener state, merge-state and webhook redelivery buckets from here, so an import of either
// package would make a cycle.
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
	// PrivateProjectsBucket holds the private-project keys written by Dispatch.
	PrivateProjectsBucket = "envoy_private_projects"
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
	// MergeStateBucket holds the merge-state reads owed to pull requests with a subscribed session
	// (internal/mergestate). It has no age: its records must outlive the expiring CI observations.
	MergeStateBucket = "envoy_merge_state"
	// WebhookRedeliveryBucket holds the cursor and records of Dispatch's sweep of the GitHub App
	// webhook's failed deliveries (internal/dispatch/redeliver), for GitHub's three-day horizon.
	WebhookRedeliveryBucket = "envoy_webhook_redelivery"
	// PresenceBucket holds each session instance's presence under the key <sid>.<instance>, removed
	// at the one-hour gone horizon by the bucket's age. No program of this module opens it.
	PresenceBucket     = "envoy_presence"
	AuditControlBucket = "envoy_audit_control"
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
	// inputs the apply took (InputsDigest).
	InputsMetadataKey = "envoy.topology.inputs"
)

// noInputs is the canonical JSON of the inputs an apply of this table takes: none.
const noInputs = "{}"

// InputsDigest is the value of InputsMetadataKey for an apply that takes no inputs.
func InputsDigest() string {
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

// ciEventsMaxBytes is CIEventsStream's byte limit, ⌈259,200 × 1 × (r₁ × s₁ + r₂ × s₂) ÷ 0.7⌉
// rounded up to a whole MiB (ciEventsLimit): workflow_job at r₁ = 27.014722222222222 messages a
// second of s₁ = 10,615 B and workflow_run at r₂ = 3.099715531705423 messages a second of
// s₂ = 24,963 B give 134,835,645,676.59 B, 128,589.29 MiB, so 128,590 MiB, which is
// 134,836,387,840 bytes.
const ciEventsMaxBytes = 128_590 << 20

// Store is one row of the table. Exactly one of Stream, Bucket and Object is set.
type Store struct {
	Stream *nats.StreamConfig
	Bucket *nats.KeyValueConfig
	Object *nats.ObjectStoreConfig
	// Consumers are the stream's declared consumers, each a durable.
	Consumers []Consumer
	// Owner identifies the rule or component that owns the row's values.
	Owner string
	// Source is where the row's settings come from.
	Source string
	// Limit is how the stream's byte limit is sized, for a row whose limit comes from readings,
	// and nil for every other row.
	Limit *ByteLimit
}

// Consumer is one declared consumer of a store, with its owner and the source of its settings.
type Consumer struct {
	// Config is the consumer's declared configuration. Its Durable names it.
	Config nats.ConsumerConfig
	// Owner identifies the rule or component that owns the consumer's values.
	Owner string
	// Source is where the consumer's settings come from.
	Source string
	// FreshlyNamed is true for a consumer that its creator names by the hub's consumer-name mode:
	// under Durable in the fixed mode, and under a fresh name of its own in the fresh mode, where
	// nothing makes it under Durable. False is a consumer every mode makes under Durable.
	FreshlyNamed bool
}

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
	EvaluatedAt time.Time
}

// readingsTakenAt is the evaluation time of the readings ciRevisionsLimit takes:
// 2026-12-09T19:46:38Z.
var readingsTakenAt = time.Unix(1796845598, 0).UTC()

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
	}
}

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

// Declared returns the hub's ordered topology: the private-projects bucket, intake's stream and
// body store after the CI events stream, then the merge-state and webhook redelivery buckets and
// the presence bucket's stream (presenceStream). The merge-state and webhook redelivery rows take
// the settings their owning code gives the bucket, so an apply over a bucket that code made changes
// no more than its copies. Each call returns fresh values callers may change.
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
			Bucket: &nats.KeyValueConfig{
				Bucket:   PrivateProjectsBucket,
				History:  1,
				Storage:  nats.FileStorage,
				Replicas: 3,
			},
			Owner:  "dispatch://INFRA-9386",
			Source: "internal/bus/private_projects_writer.go, Dispatch's private-projects writer",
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
		{
			Bucket: &nats.KeyValueConfig{
				Bucket:   MergeStateBucket,
				History:  1,
				Storage:  nats.FileStorage,
				Replicas: 3,
			},
			Owner:  "dispatch://INFRA-8494",
			Source: "internal/mergestate/bound.go, Open: file storage, no age, and an age the hub holds set back to none",
		},
		{
			Bucket: &nats.KeyValueConfig{
				Bucket:   WebhookRedeliveryBucket,
				History:  1,
				TTL:      72 * time.Hour,
				Storage:  nats.FileStorage,
				Replicas: 3,
			},
			Owner:  "dispatch://INFRA-7173",
			Source: "internal/dispatch/redeliver/sweep.go, OpenState and its retention of 72 hours",
		},
		{
			Stream: presenceStream(),
			Owner:  "dispatch://INFRA-7053",
			Source: `dispatch://INFRA-7053/spec@v74, R9 ("The bucket removes presence at the one-hour gone horizon") and "Presence, positions and the legacy bridge": the bucket's name, its key form <sid>.<instance>, and its refusal of rollup headers and subject delete markers; the row's place here, dispatch://INFRA-7055/comment/03a97980-779e-4722-a9ec-273edaee8370`,
		},
		{
			Bucket: &nats.KeyValueConfig{
				Bucket:   AuditControlBucket,
				History:  1,
				Storage:  nats.FileStorage,
				Replicas: 3,
			},
			Owner:  "dispatch://INFRA-9444",
			Source: "scratch control",
		},
	}
}

// presenceStream is PresenceBucket's stream with rollup headers refused, which a bucket row always
// allows, and no subject delete marker; its subjects, history and age stay a bucket's, so a client
// opens it as the bucket.
func presenceStream() *nats.StreamConfig {
	stream := bucketStream(&nats.KeyValueConfig{Bucket: PresenceBucket, History: 1, TTL: time.Hour, Storage: nats.FileStorage, Replicas: 3})
	stream.AllowRollup = false
	return &stream
}

// Name is the JetStream name, including the KV_ or OBJ_ prefix for a bucket.
func (s Store) Name() string {
	if s.Bucket != nil {
		return "KV_" + s.Bucket.Bucket
	}
	if s.Object != nil {
		return "OBJ_" + s.Object.Bucket
	}
	return s.Stream.Name
}

// Config returns the declared stream configuration, translating buckets as nats.go does.
func (s Store) Config() nats.StreamConfig {
	if s.Bucket != nil {
		return bucketStream(s.Bucket)
	}
	if s.Object != nil {
		return objectStream(s.Object)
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
