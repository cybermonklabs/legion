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
	ciEventsMaxBytes  = 1_724_941 << 20
	ciEventsModel     = "dispatch://INFRA-8514/artifact/ci-census-model-b2eaf9dd549baaad79d1f768db5230aef31c1b9787ab469fde13b06243c18a6d@v1"
	ciSizesDecision   = "dispatch://INFRA-7052/comment/acf3020d-e762-40ea-b7ff-207fe91518c5"
	ciSizesMeasured   = "dispatch://INFRA-7052/artifact/infra-3663-ci-streams-size-md"
	ciWindowDecision  = "dispatch://INFRA-7052/comment/93d4bd22-2d0b-44f1-b13e-019ef52c3f9b"
	ciWindowsDecision = "dispatch://INFRA-7052/comment/bb48c89e-95de-45ef-a37c-d3659a9bdfa4"
	ciReceiptsSized   = "cybermonklabs/legion#13897, \"The receipt stream's share\""
	// ciEventsMessages is ten times the 6,999,734 messages of 72 hours.
	ciEventsMessages       = "69997340"
	ciEventsMessagesSource = ciSizesMeasured + ", question 3: ten times the 6,999,734 messages production stored from 2026-12-21 to 2026-12-23, by the stream's sequence at each midnight UTC; " + ciSizesDecision + " takes it"
	// ciEventsIDs is the census model's count, which the spec takes for the memory of the ids: it is
	// above ciEventsMessages, the measured count that the byte limit takes.
	ciEventsIDs       = "130565347"
	ciEventsIDsSource = ciEventsModel + ": the messages the census model gives for 72 hours at ten times the load; dispatch://INFRA-7052/spec#b-storage-memory (R2) takes it for the ids"
	// ciDeliveryMessages is ten times the 14,720,533 deliveries of 72 hours: each makes one copy.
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
				Value:  "12920",
				Source: ciSizesMeasured + ", question 3: the mean stored size of production's messages, the 54.10 GB (51,593 MiB) the stream held at 2026-12-27T21:09Z over the 4,187,327 messages of its last 72 hours; " + ciSizesDecision + " takes it",
			},
			Count: &Number{
				Value:  ciEventsMessages,
				Source: ciEventsMessagesSource,
			},
		}},
		Source: "dispatch://INFRA-7052/spec#b-storage-ci-stream (R11): ten times the input at most 50% of the byte limit, ⌈904,365,632,800 B ÷ 0.5⌉ rounded up to a MiB, 1,724,941 MiB; " + ciSizesDecision,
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
			Global:    true,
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
				Messages:   Number{Value: ciEventsIDs, Source: ciEventsIDsSource},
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
				MaxBytes:   243_000_000_000,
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
			Global:    true,
			Owner:     "INFRA-3663",
			Writer:    "the webhook listener's GitHub route (internal/webhook, ci_copy.go): of each GitHub CI delivery, the fields of the body that Dispatch reads (githubbody.ProjectCICopy) or its oversize marker",
			WriteRule: "one message per delivery on envoy.ci.copies.<owner>.<repo>.<event>.<action> inside the 6-hour duplicate window, and the listener's write fences on envoy.ci.copies._f.<id>, which carry no message id; a message leaves by its 12-hour age or the operator's held purge (envoy-dispatch ci-purge), deletes are refused, and a full stream refuses a new one (discard new)",
			Source:    "dispatch://INFRA-3663/ask/b4cc56c7-e2ce-4ac4-ab23-bcf38799cb13: the 12-hour age; the byte limit from " + ciSizesDecision + ", 20 times about 12.2 GB, 12 hours of copies that hold only the fields Dispatch reads, each check run counted with a title and a summary of 2,000 characters, on the message counts of " + ciSizesMeasured + ", question 1; the 6-hour duplicate window from " + ciWindowsDecision,
			Bound:     &SourcedBound{Owner: "INFRA-3663", Source: ciSizesDecision},
			MessageIDs: ciDeliveryIDs(ciDeliveryRecord+": ten times the 14,720,533 GitHub CI deliveries of 72 hours, 20 to 23 December 2026, one copy for each",
				"envoy.ci.copies.cybermonklabs.legion.workflow_job.in_progress"),
			LowersWhenEmpty: true,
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
				MaxBytes:   627_000_000_000,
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
			Global:    true,
			Owner:     "INFRA-3663",
			Writer:    "the webhook listener's GitHub route (internal/webhook, ci_copy.go): for each delivery, a body-free receipt for Dispatch after the copy",
			WriteRule: "one message per delivery on envoy.ci.receipts.<owner>.<repo>.<event>.<action> inside the 6-hour duplicate window; a message leaves only by its 72-hour age, deletes are refused, and a full stream refuses a new one (discard new)",
			Source:    "dispatch://INFRA-7055/comment/8b434892-9453-4e25-9e84-f7bddd80d437; the byte limit from " + ciReceiptsSized + ": at most 1,885 B for the two receipts of each of 13,273,260 deliveries in 72 hours, 250.2 GB at ten times; that is room for two receipts of each delivery, of which the listener stores one today; the 6-hour duplicate window from " + ciWindowsDecision,
			Bound:     &SourcedBound{Owner: "INFRA-3663", Source: ciReceiptsSized},
			MessageIDs: &MessageIDs{
				Messages: Number{Value: "0", Source: "the row counts no message id, which holds once the listener stores its receipts without one; until then each receipt's id takes memory that the row leaves out"},
				Share:    busiestCIWindow(),
			},
		},
	}
}
