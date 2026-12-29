package topology

import (
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/cievidence"
)

const (
	ciEventsRetention = 72 * time.Hour
	// ciDuplicateWindow is how long the three CI streams keep a message id. The redelivery sweep
	// looks every 2 minutes and waits at most an hour between two tries, and a hold lasts at most 10
	// minutes, so a resend comes well inside it. A later one is stored again and nothing is lost.
	ciDuplicateWindow = 6 * time.Hour
	ciEventsMaxBytes  = 284_772 << 20
	ciEventsModel     = "dispatch://INFRA-8514/artifact/ci-census-model-b2eaf9dd549baaad79d1f768db5230aef31c1b9787ab469fde13b06243c18a6d@v1"
	ciEventsAccepted  = "dispatch://INFRA-7052/comment/c96cfd65-009e-4f28-b463-7c19a38f0bf9"
	ciWindowDecision  = "dispatch://INFRA-7052/comment/93d4bd22-2d0b-44f1-b13e-019ef52c3f9b"
	ciWindowsDecision = "dispatch://INFRA-7052/comment/bb48c89e-95de-45ef-a37c-d3659a9bdfa4"
	ciEventsMessages  = "130565347"
	// ciDeliveryMessages is ten times the 14,720,533 deliveries of 72 hours: each makes one copy and
	// one receipt.
	ciDeliveryMessages = "147205330"
	ciDeliveryRecord   = "dispatch://INFRA-7052/comment/fd45073d-1246-4142-8d27-4d1850c35411"
	// ciStoreKeyCharacters is what internal/webhook's ciWebhookStoreKey gives, and the colon before
	// the subject (internal/bus.ForwardMsgID).
	ciStoreKeyCharacters = len("ci-webhook.") + 64 + len(":")
)

// busiestCIWindow is the largest part of 72 hours of ENVOY_CI_EVENTS' messages that fell inside
// ciDuplicateWindow.
func busiestCIWindow() Number {
	return Number{
		Value:  "0.1431",
		Source: "dispatch://INFRA-7052/artifact/ci-events-busiest-window-md: 14.31%, rounded up, the largest part of any 72 hours of ENVOY_CI_EVENTS' stored messages that fell inside 6 hours, 589,972 of 4,124,942 in the 72 hours from 2026-12-25T00:00Z, over production's 8 days to 2026-12-29T00:30Z",
	}
}

func ciDeliveryIDs(messages, subject string) *MessageIDs {
	share := busiestCIWindow()
	share.Source += "; that stream's part, since this one held no message yet, and as there a part of 72 hours, whatever this stream's own age"
	return &MessageIDs{
		Messages:   Number{Value: ciDeliveryMessages, Source: messages},
		Share:      share,
		Characters: ciStoreKeyCharacters + len(subject),
	}
}

func ciEventsSizing() *Sizing {
	return &Sizing{
		Terms: []Term{{
			What: "the CI lane's 72-hour population",
			Size: Number{
				Value:  "149302142710/130565347",
				Source: ciEventsModel + ", a model, not a measurement, as " + ciEventsAccepted + " accepts it: the encoded bytes of one 72-hour copy at ten times, 149,302,142,710 B (14,930,214,271 B at today's demand), over its 130,565,347 messages",
			},
			Count: &Number{
				Value:  ciEventsMessages,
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
				Duplicates: ciDuplicateWindow,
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
			WriteRule: "one message per delivery on notifications.ci.<owner>.<repo>.<kind> inside the 6-hour duplicate window; a message leaves by its 72-hour age, and a full stream refuses a new one (discard new)",
			BackedUp:  true,
			Source:    "dispatch://INFRA-3663/artifact/github-design-md, 5.4 item 2; dispatch://INFRA-7052/spec#b-storage-ci-stream (R11): limits retention, a 72-hour age, discard new and three copies on file storage; the 6-hour duplicate window from " + ciWindowDecision + "; the byte limit is Sizing's",
			Sizing:    ciEventsSizing(),
			Subjects: &Number{
				Value: "12120",
				Source: ciEventsModel + ": the subjects of R11's family notifications.ci.<owner>.<repo>.<kind>, each of the census model's 404 repositories times each event kind it counts, workflow_job, check_run and workflow_run, 1,212 today and ten times that; " +
					"the model's cardinality, not a bound a setting enforces, which holds while no serving permission set and no static user of the hub may publish under notifications.ci. (dispatch://INFRA-7052/spec#b-storage-memory)",
			},
			MessageIDs: &MessageIDs{
				Messages:   Number{Value: ciEventsMessages, Source: ciEventsModel + ": the messages of one 72-hour copy at ten times"},
				Share:      busiestCIWindow(),
				Characters: len("00000000-0000-0000-0000-000000000000"),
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
				Duplicates: ciDuplicateWindow,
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
			WriteRule: "one message per delivery on envoy.ci.copies.<owner>.<repo>.<event>.<action> inside the 6-hour duplicate window; a message leaves by its 12-hour age or the operator's held purge (envoy-dispatch ci-purge), deletes are refused, and a full stream refuses a new one (discard new)",
			Source:    "dispatch://INFRA-3663/ask/b4cc56c7-e2ce-4ac4-ab23-bcf38799cb13; capacity based on the measured peak 12-hour mix and public fixtures; the 6-hour duplicate window from " + ciWindowsDecision,
			Bound:     &SourcedBound{Owner: "INFRA-3663", Source: "dispatch://INFRA-3663/ask/b4cc56c7-e2ce-4ac4-ab23-bcf38799cb13"},
			MessageIDs: ciDeliveryIDs(ciDeliveryRecord+": ten times the 14,720,533 GitHub CI deliveries of 72 hours, 20 to 23 December 2026, one copy for each",
				"envoy.ci.copies.cybermonklabs.legion.workflow_job.in_progress"),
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
				Duplicates: ciDuplicateWindow,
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
			WriteRule: "one message per delivery on envoy.ci.receipts.<owner>.<repo>.<event>.<action> inside the 6-hour duplicate window; a message leaves only by its 72-hour age, deletes are refused, and a full stream refuses a new one (discard new)",
			Source:    "dispatch://INFRA-7055/comment/8b434892-9453-4e25-9e84-f7bddd80d437; the 6-hour duplicate window from " + ciWindowsDecision,
			Bound:     &SourcedBound{Owner: "INFRA-3663", Source: "dispatch://INFRA-7055/comment/8b434892-9453-4e25-9e84-f7bddd80d437"},
			MessageIDs: ciDeliveryIDs(ciDeliveryRecord+": ten times the 14,720,533 GitHub CI deliveries of 72 hours, 20 to 23 December 2026, one receipt for each; no id at all from cybermonklabs/legion#13897 on, whose receipts carry none, so that change takes this count to 0",
				"envoy.ci.receipts.cybermonklabs.legion.workflow_job.in_progress"),
		},
	}
}
