package topology

import (
	"crypto/sha256"
	"encoding/hex"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/legiontasks"
)

const (
	CIRevisionsStream          = cievidence.RevisionsStream
	CIRevisionsSubjectPrefix   = cievidence.RevisionsSubjectPrefix
	DispatchCIRevisionsDurable = cievidence.DispatchDurable
	ListenerStateBucket        = "envoy_listener"
	PrivateProjectsBucket      = "envoy_private_projects"
	MeasureStream              = "ENVOY_MEASURE"
	CIEventsStream             = "ENVOY_CI_EVENTS"
	CIEventsSubjects           = "notifications.ci.>"
	ClickHouseCIDurable        = "clickhouse-ci"
)

const ciRevisionsSubjects = cievidence.RevisionsSubjects

const measureSubjects = "envoy-measure.>"

const Version = "1"

const (
	VersionMetadataKey = "envoy.topology.version"
	InputsMetadataKey  = "envoy.topology.inputs"
)

const noInputs = "{}"

func InputsDigest() string {
	sum := sha256.Sum256([]byte(noInputs))
	return "sha256:" + hex.EncodeToString(sum[:])
}

const revisionsMaxBytes = 48_424 << 20

const measureMaxBytes = 1 << 20

const ciEventsMaxBytes = 128_590 << 20

type Store struct {
	Stream    *nats.StreamConfig
	Bucket    *nats.KeyValueConfig
	Object    *nats.ObjectStoreConfig
	Consumers []Consumer
	Owner     string
	Source    string
	Limit     *ByteLimit
}

type Consumer struct {
	Config       nats.ConsumerConfig
	Owner        string
	Source       string
	FreshlyNamed bool
}

type ByteLimit struct {
	Loads      []Load
	Multiplier int
	Budget     time.Duration
	Fill       float64
	Source     string
}

type Load struct {
	Kind string
	Size Reading
	Rate Reading
}

const (
	FromPrometheus = "Managed Prometheus"
	FromBigQuery   = "BigQuery"
	FromLogs       = "logs"
	FromModel      = "model"
)

type Reading struct {
	Value       string
	Source      string
	Query       string
	EvaluatedAt time.Time
}

var readingsTakenAt = time.Unix(1796845598, 0).UTC()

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
	}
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
	if s.Bucket != nil {
		return bucketStream(s.Bucket)
	}
	if s.Object != nil {
		return objectStream(s.Object)
	}
	return *s.Stream
}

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
