// Package topology declares JetStream stores of Envoy's hub, each with its consumers and the
// source of its settings (Declared). A serving program makes four of them for itself where the
// hub lacks them and its ENVOY_STREAMS_OPERATOR_MADE is unset: the listener its state bucket, the
// webhook listener the CI events stream with ClickHouse's durable and the merge-state bucket, and
// Dispatch the webhook redelivery bucket. Each call to Declared returns fresh values that callers
// may change.
//
// The hub grant is built from this table; keep the stream declarations independent of bus and
// natsgrant.
//
// It also holds the form of the entries that keep the hub's servers from restarting (StopsRestarts).
package topology

import (
	"slices"
	"strings"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/legiontasks"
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
	// HostedCIDurable is Dispatch's durable pull consumer of CICopiesStream, which the topology
	// provisioner makes where a deployment names repositories (DeclaredFor), and Dispatch binds and
	// never creates, changes or deletes.
	HostedCIDurable = "dispatch-hosted-ci"
	// HostedCIRepositoriesEnv is the topology provisioner's input of the repositories, as
	// comma-separated lower-case owner/name, whose workflow run and job copies HostedCIDurable
	// delivers (DeclaredFor).
	HostedCIRepositoriesEnv = "ENVOY_TOPOLOGY_HOSTED_CI_REPOSITORIES"
	// MergeStateBucket holds the merge-state reads owed to pull requests with a subscribed session
	// (internal/mergestate). It has no age: its records must outlive the expiring CI observations.
	MergeStateBucket = "envoy_merge_state"
	// WebhookRedeliveryBucket holds the cursor and records of Dispatch's sweep of the GitHub App
	// webhook's failed deliveries (internal/dispatch/redeliver), for GitHub's three-day horizon.
	WebhookRedeliveryBucket = "envoy_webhook_redelivery"
	// PresenceBucket holds each session instance's presence under the key <sid>.<instance>, removed
	// at the one-hour gone horizon by the bucket's age. The listener and the read service of session
	// heartbeats (cmd/catchup) write it.
	PresenceBucket = "envoy_presence"
)

// RecoveryMetadataPrefix starts each metadata key that an operator's recovery writes on a store that
// carries an identity (Store.CarriesStreamID). The provisioner keeps those keys.
const RecoveryMetadataPrefix = "envoy_recovery."

// ListenerStateMaxAge is how long ListenerStateBucket keeps a record after its last write. The
// listener opens the bucket with it too (cmd/listener), whichever of the two makes the bucket.
const ListenerStateMaxAge = 20 * time.Minute

const measureSubjects = "envoy-measure.>"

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
	Config nats.ConsumerConfig
	Owner  string
	Source string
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
	// FromBigQuery is BigQuery, read by a SQL query.
	FromBigQuery = "BigQuery"
	// FromLogs is a program's log lines, read by a log query.
	FromLogs = "logs"
	// FromModel is a model of a value no source holds yet, such as a test that stores an example
	// as the deployed program would.
	FromModel = "model"
)

type Reading struct {
	Value       string
	Source      string
	Query       string
	EvaluatedAt time.Time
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
			Bucket: &nats.KeyValueConfig{
				Bucket:   ListenerStateBucket,
				History:  1,
				TTL:      ListenerStateMaxAge,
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
			Owner:  "dispatch://INFRA-6179",
			Source: "internal/bus/private_projects_writer.go, Dispatch's private-projects writer",
		},
		{
			Bucket: &nats.KeyValueConfig{
				Bucket:   PrivacyAnswerBucket,
				History:  1,
				Storage:  nats.FileStorage,
				Replicas: 3,
			},
			Owner:  "dispatch://INFRA-10021",
			Source: "internal/bus/privacy_answer.go, Dispatch's stored privacy answer",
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
		SessionRecords(),
		{
			Stream: waitingItemsStream(),
			Owner:  "dispatch://INFRA-10021",
			Source: "WaitingItemsBucket's comment; the byte limit is about three days of everything that the notification stream takes, at the 16,823 bytes a second of deploy/README.md, Waiting-items store",
		},
		{
			Stream: &nats.StreamConfig{
				Name:       CICopiesStream,
				Subjects:   []string{CICopiesSubjects},
				Retention:  nats.LimitsPolicy,
				Storage:    nats.FileStorage,
				Replicas:   3,
				Discard:    nats.DiscardNew,
				MaxAge:     12 * time.Hour,
				MaxBytes:   1_002_000_000_000,
				DenyDelete: true,
				Duplicates: 12 * time.Hour,
			},
			Consumers: []Consumer{{
				Config: nats.ConsumerConfig{
					Durable:       cievidence.CopiesDurable,
					FilterSubject: CICopiesSubjects,
					AckPolicy:     nats.AckExplicitPolicy,
					DeliverPolicy: nats.DeliverAllPolicy,
					ReplayPolicy:  nats.ReplayInstantPolicy,
					MaxDeliver:    -1,
					MaxAckPending: 1000,
					AckWait:       2 * time.Minute,
				},
				Owner:  "dispatch://INFRA-3663",
				Source: "dispatch://INFRA-3663/artifact/plan-ci-from-events-md, Dedicated CI copy stream",
			}},
			Owner:  "dispatch://INFRA-3663",
			Source: "dispatch://INFRA-3663/ask/b4cc56c7-e2ce-4ac4-ab23-bcf38799cb13; capacity based on the measured peak 12-hour mix and public fixtures",
		},
		{
			Stream: &nats.StreamConfig{
				Name:       CIReceiptsStream,
				Subjects:   []string{CIReceiptsSubjects},
				Retention:  nats.LimitsPolicy,
				Storage:    nats.FileStorage,
				Replicas:   3,
				Discard:    nats.DiscardNew,
				MaxAge:     72 * time.Hour,
				MaxBytes:   303_000_000_000,
				DenyDelete: true,
				Duplicates: 72 * time.Hour,
			},
			Consumers: []Consumer{{
				Config: nats.ConsumerConfig{
					Durable:       cievidence.ReceiptsDurable,
					FilterSubject: CIReceiptsSubjects,
					AckPolicy:     nats.AckExplicitPolicy,
					DeliverPolicy: nats.DeliverAllPolicy,
					ReplayPolicy:  nats.ReplayInstantPolicy,
					MaxDeliver:    -1,
					MaxAckPending: 1000,
					AckWait:       2 * time.Minute,
				},
				Owner:  "dispatch://INFRA-3663",
				Source: "dispatch://INFRA-7055/comment/8b434892-9453-4e25-9e84-f7bddd80d437",
			}},
			Owner:  "dispatch://INFRA-3663",
			Source: "dispatch://INFRA-7055/comment/8b434892-9453-4e25-9e84-f7bddd80d437",
		},
	}
}

// HostedCIFilterSubjects are CICopiesStream's subjects of each owner/name repository's workflow run
// and job copies, sorted, each once: the stream's prefix, the repository's owner and name each one
// segment as GitHub's lane spells them (contracts.GithubRepositoryPrefix), the event, and a wildcard
// for the delivery's one action token (contracts.GithubCICopySubject,
// contracts.GitHubCICopyReferenceStreamSubject). The owner and name are sanitized, so neither is a
// wildcard. A value that is not owner/name gives none.
func HostedCIFilterSubjects(repositories []string) []string {
	var subjects []string
	for _, repository := range repositories {
		owner, repo, ok := strings.Cut(repository, "/")
		if !ok || owner == "" || repo == "" || strings.Contains(repo, "/") {
			continue
		}
		named := cievidence.CopiesSubjectPrefix + strings.TrimPrefix(contracts.GithubRepositoryPrefix(owner, repo), contracts.GithubTopicPrefix)
		subjects = append(subjects, named+"."+contracts.GithubWorkflowRun+".*", named+"."+contracts.GithubWorkflowJob+".*")
	}
	slices.Sort(subjects)
	return slices.Compact(subjects)
}

// HostedCIConsumer is HostedCIDurable over repositories' workflow runs and jobs
// (HostedCIFilterSubjects): a pull consumer with explicit acknowledgements, replayed at once, from
// the stream's next message at its creation, with no delivery limit, at most 1,000 messages
// unacknowledged and a minute for each acknowledgement. It is false where repositories give no
// subject.
func HostedCIConsumer(repositories []string) (Consumer, bool) {
	filters := HostedCIFilterSubjects(repositories)
	if len(filters) == 0 {
		return Consumer{}, false
	}
	return Consumer{
		Config: nats.ConsumerConfig{
			Durable:        HostedCIDurable,
			AckPolicy:      nats.AckExplicitPolicy,
			DeliverPolicy:  nats.DeliverNewPolicy,
			ReplayPolicy:   nats.ReplayInstantPolicy,
			MaxDeliver:     -1,
			MaxAckPending:  1000,
			AckWait:        60 * time.Second,
			FilterSubjects: filters,
		},
		Owner:  "dispatch://INFRA-3663",
		Source: "dispatch://INFRA-3663/artifact/store-route-decision-v2-20261230-md, Route and limits item 1; the exact filter of each deployment, POLL's decision B-exact",
	}, true
}

// DeclaredFor is the table the topology provisioner applies and checks for a deployment that names
// repositories (HostedCIRepositoriesEnv): Declared, with HostedCIConsumer on the CICopiesStream row
// where repositories give a subject.
func DeclaredFor(repositories []string) []Store {
	table := Declared()
	consumer, ok := HostedCIConsumer(repositories)
	if !ok {
		return table
	}
	for i := range table {
		if table[i].Name() == CICopiesStream {
			table[i].Consumers = append(slices.Clone(table[i].Consumers), consumer)
		}
	}
	return table
}

// ProvisionedDurables are the names of the durables the topology provisioner may make on store,
// whatever repositories a deployment names: each the store declares, then on CICopiesStream
// HostedCIDurable, which DeclaredFor adds. The provisioner's grant reaches these names and its
// listing prints them.
func ProvisionedDurables(store Store) []string {
	names := make([]string, 0, len(store.Consumers)+1)
	for _, consumer := range store.Consumers {
		names = append(names, consumer.Config.Durable)
	}
	if store.Name() == CICopiesStream && !slices.Contains(names, HostedCIDurable) {
		names = append(names, HostedCIDurable)
	}
	return names
}

func presenceStream() *nats.StreamConfig {
	stream := bucketStream(&nats.KeyValueConfig{Bucket: PresenceBucket, History: 1, TTL: time.Hour, Storage: nats.FileStorage, Replicas: 3})
	stream.AllowRollup = false
	return &stream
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

// CarriesStreamID reports whether the provisioner gives each making of the row's store an identity of
// its own, in the metadata key consumernames.StreamIdentityMetadataKey, by which a reader tells a
// store made again from the one it replaced. Config does not hold the identity.
func (s Store) CarriesStreamID() bool {
	switch s.Name() {
	case "KV_" + PrivateProjectsBucket,
		"KV_" + SessionRecordsBucket:
		return true
	}
	return false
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
