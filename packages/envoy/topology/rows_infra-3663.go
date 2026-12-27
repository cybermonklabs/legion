package topology

import (
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/cievidence"
)

const (
	ciEventsRetention = 72 * time.Hour
	ciEventsMaxBytes  = 284_772 << 20
	ciEventsModel     = "dispatch://INFRA-8514/artifact/ci-census-model-b2eaf9dd549baaad79d1f768db5230aef31c1b9787ab469fde13b06243c18a6d@v1"
	ciEventsAccepted  = "dispatch://INFRA-7052/comment/c96cfd65-009e-4f28-b463-7c19a38f0bf9"
)

func ciEventsSizing() *Sizing {
	return &Sizing{
		Terms: []Term{{
			What: "the CI lane's 72-hour population",
			Size: Number{
				Value:  "149302142710/130565347",
				Source: ciEventsModel + ", a model, not a measurement, as " + ciEventsAccepted + " accepts it: the encoded bytes of one 72-hour copy at ten times, 149,302,142,710 B (14,930,214,271 B at today's demand), over its 130,565,347 messages",
			},
			Count: &Number{
				Value:  "130565347",
				Source: ciEventsModel + ", a model, not a measurement, as " + ciEventsAccepted + " accepts it: the messages of one 72-hour copy at ten times (13,056,535 at today's demand), every workflow_job action of every repository of the configured App with the check_run and workflow_run publications and the redelivery sweep's writes",
			},
		}},
		Source: "dispatch://INFRA-7052/spec#b-storage-ci-stream (R11): ten times the input at most 50% of the byte limit, ⌈149,302,142,710 B ÷ 0.5⌉ rounded up to a MiB, 284,772 MiB",
	}
}

func rowsINFRA3663() []Store {
	return []Store{
		{
			Stream: &nats.StreamConfig{
				Name:       CIEventsStream,
				Subjects:   []string{CIEventsSubjects},
				Retention:  nats.LimitsPolicy,
				Storage:    nats.FileStorage,
				Replicas:   Replicas,
				Discard:    nats.DiscardNew,
				MaxAge:     ciEventsRetention,
				Duplicates: ciEventsRetention,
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
				Owner:  "LINUX-2194",
				Source: "dispatch://LINUX-2194/artifact/plan-md, task e1-durables; the settings of legion#10056's ClickHouseDurableConfig, internal/bus/clickhouse_durable.go:36-45 at 42879881",
			}},
			Owner:     "INFRA-3663",
			Writer:    "the webhook listener's CI lane (cmd/listener, ENVOY_CI_LANE): each GitHub workflow_job and workflow_run delivery",
			WriteRule: "one message per delivery on notifications.ci.<owner>.<repo>.<kind> inside the 72-hour duplicate window; a message leaves by its 72-hour age, and a full stream refuses a new one (discard new)",
			BackedUp:  true,
			Source:    "dispatch://INFRA-3663/artifact/github-design-md, 5.4 item 2; dispatch://INFRA-7052/spec#b-storage-ci-stream (R11): limits retention, a 72-hour age equal to its 72-hour duplicate window, discard new and three copies on file storage; the byte limit is Sizing's",
			Sizing:    ciEventsSizing(),
			Subjects: &Number{
				Value: "12120",
				Source: ciEventsModel + ": the subjects of R11's family notifications.ci.<owner>.<repo>.<kind>, each of the census model's 404 repositories times each event kind it counts, workflow_job, check_run and workflow_run, 1,212 today and ten times that; " +
					"the model's cardinality, not a bound a setting enforces, which holds while no serving permission set and no static user of the hub may publish under notifications.ci. (dispatch://INFRA-7052/spec#b-storage-memory)",
			},
		},
		{
			Stream: &nats.StreamConfig{
				Name:       CICopiesStream,
				Subjects:   []string{CICopiesSubjects},
				Retention:  nats.LimitsPolicy,
				Storage:    nats.FileStorage,
				Replicas:   Replicas,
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
				Owner:  "INFRA-3663",
				Source: "dispatch://INFRA-3663/artifact/plan-ci-from-events-md, Dedicated CI copy stream",
			}},
			Owner:     "INFRA-3663",
			Writer:    "the webhook listener's GitHub route (internal/webhook, ci_copy.go): each GitHub CI delivery's full body or its oversize marker",
			WriteRule: "one message per delivery on envoy.ci.copies.<owner>.<repo>.<kind> inside the 12-hour duplicate window; a message leaves by its 12-hour age or the operator's held purge (envoy-dispatch ci-purge), deletes are refused, and a full stream refuses a new one (discard new)",
			Source:    "dispatch://INFRA-3663/ask/b4cc56c7-e2ce-4ac4-ab23-bcf38799cb13; capacity based on the measured peak 12-hour mix and public fixtures",
			Bound:     &SourcedBound{Owner: "INFRA-3663", Source: "dispatch://INFRA-3663/ask/b4cc56c7-e2ce-4ac4-ab23-bcf38799cb13"},
		},
		{
			Stream: &nats.StreamConfig{
				Name:       CIReceiptsStream,
				Subjects:   []string{CIReceiptsSubjects},
				Retention:  nats.LimitsPolicy,
				Storage:    nats.FileStorage,
				Replicas:   Replicas,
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
				Owner:  "INFRA-3663",
				Source: "dispatch://INFRA-7055/comment/8b434892-9453-4e25-9e84-f7bddd80d437",
			}},
			Owner:     "INFRA-3663",
			Writer:    "the webhook listener's GitHub route (internal/webhook, ci_copy.go): a body-free receipt for Dispatch of each stored copy",
			WriteRule: "one message per delivery on envoy.ci.receipts.<owner>.<repo>.<kind> inside the 72-hour duplicate window; a message leaves only by its 72-hour age, deletes are refused, and a full stream refuses a new one (discard new)",
			Source:    "dispatch://INFRA-7055/comment/8b434892-9453-4e25-9e84-f7bddd80d437",
			Bound:     &SourcedBound{Owner: "INFRA-3663", Source: "dispatch://INFRA-7055/comment/8b434892-9453-4e25-9e84-f7bddd80d437"},
		},
	}
}
