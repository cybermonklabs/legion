// Package topology declares JetStream stores of Envoy's hub, each with its consumers and the
// source of its settings (Declared): the CI revisions stream with Dispatch's durable, the listener
// state bucket, the measurement job's stream, the Legion task bucket and the CI events stream with
// ClickHouse's and Dispatch's durables. No serving program makes these stores for itself but the
// webhook listener, which creates the CI events stream and its two durables when the hub lacks
// them, and raises a held CI events stream's byte limit to its row's. Each call to Declared returns
// fresh values that callers may change.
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
	// CIEventsStream is the CI lane's stream: every message published on CIEventsSubjects, today
	// each workflow_job and workflow_run delivery the webhook listener takes, of every action,
	// GitHub's body whole in its envelope. Its byte limit is sized for every kind the lane will
	// carry (ciEventsLimit). Until the provisioning Job applies this table, the webhook listener
	// creates it when it is absent and raises a held one's byte limit to its row's, changing
	// nothing else of it (cmd/listener, ENVOY_CI_LANE).
	CIEventsStream = "ENVOY_CI_EVENTS"
	// CIEventsSubjects is CIEventsStream's one subject, the CI lane's family
	// notifications.ci.<owner>.<repo>.<kind> (contracts.CITopicPrefix), which the notification
	// stream does not capture.
	CIEventsSubjects = "notifications.ci.>"
	// ClickHouseCIDurable is ClickHouse's durable pull consumer of CIEventsStream, over every
	// subject of the lane, which the webhook listener creates when it is absent and never changes.
	ClickHouseCIDurable = "clickhouse-ci"
	// DispatchCIDurable is Dispatch's durable pull consumer of CIEventsStream, over the six kinds
	// its CI record reads (dispatchCISubjects), which the webhook listener creates when it is
	// absent and never changes, so a held durable keeps the filters it was made with until
	// `envoy-infra topology apply` updates it. Dispatch binds to it and never creates it.
	DispatchCIDurable = "dispatch-ci"
)

// ciRevisionsSubjects is the one subject of CIRevisionsStream, and the filter of its durable.
const ciRevisionsSubjects = cievidence.RevisionsSubjects

// measureSubjects is the one subject of MeasureStream.
const measureSubjects = "envoy-measure.>"

// dispatchCISubjects are DispatchCIDurable's six filter subjects, one for each kind on the CI lane
// that Dispatch's CI record reads, of every repository: check runs, check suites, statuses,
// workflow runs, workflow jobs and the repairs Dispatch publishes
// (dispatch://INFRA-3663/artifact/plan-ci-from-events-md, D19). Each call returns a fresh slice.
func dispatchCISubjects() []string {
	return []string{
		"notifications.ci.*.*.check_run",
		"notifications.ci.*.*.check_suite",
		"notifications.ci.*.*.status",
		"notifications.ci.*.*.workflow_run",
		"notifications.ci.*.*.workflow_job",
		"notifications.ci.*.*.repair",
	}
}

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

// ciEventsMaxBytes is CIEventsStream's byte limit, ⌈259,200 × 1 × Σ(rₖ × sₖ) ÷ 0.7⌉ rounded up
// to a whole MiB (ciEventsLimit), summed over the twelve kinds the lane will carry: their rates and
// sizes give Σ(rₖ × sₖ) = 1,038,097.12 B a second, so 384,392,533,680 B, 366,585.29 MiB, so
// 366,586 MiB, which is 384,393,281,536 bytes. At every kind's busiest hour held for 72 hours the
// stream holds 269.07 GB, 70% of it.
const ciEventsMaxBytes = 366_586 << 20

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
	// Limit is how the stream's byte limit is sized, for a row whose limit comes from readings,
	// and nil for every other row.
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

// ciEventsLimit is how CIEventsStream's byte limit, ciEventsMaxBytes, is sized: 72 hours of every
// kind the lane will carry, each at its busiest hour's rate and its size, fill 70% of the limit, so
// at those rates and sizes each message ages out (the stream's 72-hour age) before the limit drops
// it; larger messages or a higher rate make the limit drop the oldest sooner. Each load's size and
// rate are the readings of topology/testdata/ci-events-readings.json named <kind>.size and
// <kind>.rate, and each rate is the reading <kind>.busiestHourDeliveries ÷ 3,600. The kinds are
// the five GitHub delivers, then the seven Dispatch and the listener's ci-route route will write
// (dispatch://INFRA-3663/artifact/plan-ci-lane-ext-md, W1-C decisions C1 and C2b). GitHub's App is
// not subscribed to workflow_job, so its busiest hour is modelled from GitHub's job records; the
// busiest hours of workflow_run, check_run, check_suite and status are read from the webhook
// listener's log of every delivery; the seven written kinds are models until each one's pull
// request measures it. workflow_job's size is GitHub's documented completed example and
// workflow_run's a completed pull request run of the deployment, as the webhook route stores each;
// check_run's, check_suite's and status's are models from GitHub's documented examples until the
// pull requests that put them on the lane measure them, and raise the limit (internal/topology's
// RaiseByteLimit, at the webhook listener's start) only past 10% more.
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
					Value:       "37.331944444444446",
					Source:      FromBigQuery,
					Query:       "workflow_job.busiestHourDeliveries ÷ 3,600 s = 134395 ÷ 3,600",
					EvaluatedAt: time.Unix(1797642929, 0).UTC(),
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
					Value:       "4.1325",
					Source:      FromLogs,
					Query:       "workflow_run.busiestHourDeliveries ÷ 3,600 s = 14877 ÷ 3,600",
					EvaluatedAt: time.Unix(1797647090, 0).UTC(),
				},
			},
			{
				Kind: "check_run",
				Size: Reading{
					Value:       "14247",
					Source:      FromModel,
					Query:       "GitHub's documented check_run-created.json (scripts/fixtures/github/recorded/, octokit/webhooks), compact as GitHub sends a body, 12574 B, written as the envelope's payload string, 13592 B, plus the 655 B of envelope, subject and headers the documented completed run takes on the stream (workflow_run.exampleSize 22841 B less that body as a string, 22186 B): 14247 B; no delivery of the kind is on the lane yet",
					EvaluatedAt: time.Unix(1797643030, 0).UTC(),
				},
				Rate: Reading{
					Value:       "33.67",
					Source:      FromLogs,
					Query:       "check_run.busiestHourDeliveries ÷ 3,600 s = 121212 ÷ 3,600",
					EvaluatedAt: time.Unix(1797647090, 0).UTC(),
				},
			},
			{
				Kind: "check_suite",
				Size: Reading{
					Value:       "11056",
					Source:      FromModel,
					Query:       "GitHub's documented check_suite-completed.json (scripts/fixtures/github/recorded/, octokit/webhooks), compact as GitHub sends a body, 9673 B, written as the envelope's payload string, 10401 B, plus the 655 B of envelope, subject and headers the documented completed run takes on the stream (workflow_run.exampleSize 22841 B less that body as a string, 22186 B): 11056 B; no delivery of the kind is on the lane yet",
					EvaluatedAt: time.Unix(1797643030, 0).UTC(),
				},
				Rate: Reading{
					Value:       "1.6783333333333332",
					Source:      FromLogs,
					Query:       "check_suite.busiestHourDeliveries ÷ 3,600 s = 6042 ÷ 3,600",
					EvaluatedAt: time.Unix(1797647090, 0).UTC(),
				},
			},
			{
				Kind: "status",
				Size: Reading{
					Value:       "14247",
					Source:      FromModel,
					Query:       "taken as check_run.size, an upper bound: a status body holds a repository, a sender and a commit, and no App object",
					EvaluatedAt: time.Unix(1797643030, 0).UTC(),
				},
				Rate: Reading{
					Value:       "0.02861111111111111",
					Source:      FromLogs,
					Query:       "status.busiestHourDeliveries ÷ 3,600 s = 103 ÷ 3,600",
					EvaluatedAt: time.Unix(1797647090, 0).UTC(),
				},
			},
			{
				Kind: "repair",
				Size: Reading{
					Value:       "4000",
					Source:      FromModel,
					Query:       "dispatch://INFRA-3663/artifact/plan-ci-lane-ext-md, W1-C decision C2b: repairs Dispatch publishes: overdue repairs negligible, the backfill's one burst of about 1 GB inside 72 hours, taken as 4,000 B a second",
					EvaluatedAt: time.Unix(1797635824, 0).UTC(),
				},
				Rate: Reading{
					Value:       "1",
					Source:      FromModel,
					Query:       "repair.busiestHourDeliveries ÷ 3,600 s = 3600 ÷ 3,600",
					EvaluatedAt: time.Unix(1797635824, 0).UTC(),
				},
			},
			{
				Kind: "hook_deliveries",
				Size: Reading{
					Value:       "26000",
					Source:      FromModel,
					Query:       "dispatch://INFRA-3663/artifact/plan-ci-lane-ext-md, W1-C decision C2b: W1-D's delivery-log pages: 4,588 an hour (the plan's 1.2745 a second in whole deliveries) of 100 attempts of about 250 B and the 655 B envelope",
					EvaluatedAt: time.Unix(1797635824, 0).UTC(),
				},
				Rate: Reading{
					Value:       "1.2744444444444445",
					Source:      FromModel,
					Query:       "hook_deliveries.busiestHourDeliveries ÷ 3,600 s = 4588 ÷ 3,600",
					EvaluatedAt: time.Unix(1797635824, 0).UTC(),
				},
			},
			{
				Kind: "cancel_cause",
				Size: Reading{
					Value:       "3000",
					Source:      FromModel,
					Query:       "dispatch://INFRA-3663/artifact/plan-ci-lane-ext-md, W1-C decision C2b: W1-E's cancel causes: the busiest hour's cancelled attempts of both owners, 283, of 3,000 B",
					EvaluatedAt: time.Unix(1797635824, 0).UTC(),
				},
				Rate: Reading{
					Value:       "0.07861111111111112",
					Source:      FromModel,
					Query:       "cancel_cause.busiestHourDeliveries ÷ 3,600 s = 283 ÷ 3,600",
					EvaluatedAt: time.Unix(1797635824, 0).UTC(),
				},
			},
			{
				Kind: "repository_rules",
				Size: Reading{
					Value:       "12000",
					Source:      FromModel,
					Query:       "dispatch://INFRA-3663/artifact/plan-ci-lane-ext-md, W1-C decision C2b: W1-F's daily rules reads: 19 an hour (the plan's 0.0052 a second in whole deliveries) of 12,000 B",
					EvaluatedAt: time.Unix(1797635824, 0).UTC(),
				},
				Rate: Reading{
					Value:       "0.005277777777777778",
					Source:      FromModel,
					Query:       "repository_rules.busiestHourDeliveries ÷ 3,600 s = 19 ÷ 3,600",
					EvaluatedAt: time.Unix(1797635824, 0).UTC(),
				},
			},
			{
				Kind: "workflow_timeouts",
				Size: Reading{
					Value:       "6000",
					Source:      FromModel,
					Query:       "dispatch://INFRA-3663/artifact/plan-ci-lane-ext-md, W1-C decision C2b: W1-F's workflow timeouts at the busiest default-branch push hour and the daily pass: 192 an hour (the plan's 0.0533 a second in whole deliveries) of 6,000 B",
					EvaluatedAt: time.Unix(1797635824, 0).UTC(),
				},
				Rate: Reading{
					Value:       "0.05333333333333334",
					Source:      FromModel,
					Query:       "workflow_timeouts.busiestHourDeliveries ÷ 3,600 s = 192 ÷ 3,600",
					EvaluatedAt: time.Unix(1797635824, 0).UTC(),
				},
			},
			{
				Kind: "pull_request_files",
				Size: Reading{
					Value:       "20000",
					Source:      FromModel,
					Query:       "dispatch://INFRA-3663/artifact/plan-ci-lane-ext-md, W1-C decision C2b: W1-F's proof repositories' changed files: 104 an hour (the plan's 0.0289 a second in whole deliveries) of 20,000 B",
					EvaluatedAt: time.Unix(1797635824, 0).UTC(),
				},
				Rate: Reading{
					Value:       "0.028888888888888888",
					Source:      FromModel,
					Query:       "pull_request_files.busiestHourDeliveries ÷ 3,600 s = 104 ÷ 3,600",
					EvaluatedAt: time.Unix(1797635824, 0).UTC(),
				},
			},
			{
				Kind: "ci_route",
				Size: Reading{
					Value:       "3000",
					Source:      FromModel,
					Query:       "dispatch://INFRA-3663/artifact/plan-ci-lane-ext-md, W1-C decision C2b: W1-G's ci-route records: 2,000 an hour (the plan's 0.5556 a second in whole deliveries) of 3,000 B",
					EvaluatedAt: time.Unix(1797635824, 0).UTC(),
				},
				Rate: Reading{
					Value:       "0.5555555555555556",
					Source:      FromModel,
					Query:       "ci_route.busiestHourDeliveries ÷ 3,600 s = 2000 ÷ 3,600",
					EvaluatedAt: time.Unix(1797635824, 0).UTC(),
				},
			},
		},
		Multiplier: 1,
		Budget:     72 * time.Hour,
		Fill:       0.7,
		Source:     "dispatch://INFRA-3663/artifact/github-design-md, 5.4 steps 1-2, every action as LINUX-2194's spec R17 asks; the loss of the oldest messages after a store outage of about three days, dispatch://LINUX-2194/comment/6a7a62ff-fc21-4dca-a795-abc92494bb0c; the kinds, dispatch://INFRA-3663/artifact/plan-ci-lane-ext-md, W1-C",
	}
}

// Declared is the table, in this order: CIRevisionsStream with its one consumer,
// DispatchCIRevisionsDurable; the bucket ListenerStateBucket; MeasureStream; the bucket
// legiontasks.Bucket; and CIEventsStream with its two consumers, ClickHouseCIDurable and
// DispatchCIDurable. Every row is on file storage at 3 replicas. Each call returns fresh values,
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
			}, {
				Config: nats.ConsumerConfig{
					Durable:        DispatchCIDurable,
					AckPolicy:      nats.AckExplicitPolicy,
					DeliverPolicy:  nats.DeliverAllPolicy,
					ReplayPolicy:   nats.ReplayInstantPolicy,
					MaxDeliver:     -1,
					MaxAckPending:  1_000,
					AckWait:        2 * time.Minute,
					FilterSubjects: dispatchCISubjects(),
					// No replica count of its own, as ClickHouse's: the durable takes its stream's
					// three copies, and the webhook listener can create it on a held stream of
					// fewer.
				},
				Owner:  "dispatch://INFRA-3663",
				Source: "dispatch://INFRA-3663/artifact/plan-ci-from-events-md, D19 and W2-E1's Files (its six filters); declared and made by the webhook listener from W1-C (dispatch://INFRA-3663/artifact/plan-ci-lane-ext-md)",
			}},
			Owner:  "dispatch://INFRA-3663",
			Source: "dispatch://INFRA-3663/artifact/github-design-md, 5.4 item 2; the byte limit is Limit's",
			Limit:  ciEventsLimit(),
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
