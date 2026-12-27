package topology

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/legiontasks"
)

const notificationRetention = 72 * time.Hour

const notificationMaxConsumers = 24_000

const notificationMaxBytes = 104_854 << 20

const controlRetention = 48 * time.Hour

const spentProofRetention = 181 * time.Second

const spentProofMaxBytes = 31 << 20

const measureSubjects = "envoy-measure.>"

const measureMaxBytes = 1 << 20

const mailboxMaxMsgs = 4_000_000

const mailboxMaxBytes = 30_518 << 20

const roleMailboxMaxBytes = 12_065 << 20

const catchupSource = `dispatch://INFRA-8632/spec@v36, "Limits, sizes and times", as dispatch://INFRA-7052/spec, "Behavioral contract of the shared stream rows", carries it`

const catchupRecordBytes = 512

const (
	retirementRequests   = "notifications.envoy.retire.*"
	catchupVisibility    = "notifications.envoy.catchup.visibility"
	catchupWitness       = "notifications.envoy.catchup.witness"
	brokerWakeCaptures   = "notifications.envoy.brokerwake.>"
	noticeCaptures       = "notifications.envoy.notice.>"
	markOwnerCaptures    = "notifications.envoy.mark.owner.>"
	ownerWakeCaptures    = "notifications.envoy.ownerwake.>"
	notificationsBarrier = "notifications.envoy.hold.barrier"
	sessionMailboxes     = "notifications.envoy.mailbox.session.>"
	mailboxFences        = "notifications.envoy.mailbox.fence.>"
	mailboxBarrier       = "notifications.envoy.mailbox.hold.barrier"
	roleMailboxes        = "notifications.envoy.mailbox.role.>"
	roleMailboxBarrier   = "notifications.envoy.mailbox.role.hold.barrier"
)

func notificationSubjects() []string {
	return []string{
		"notifications.agent.>",
		"notifications.dispatch.>",
		"notifications.github.>",
		"notifications.slack.>",
		"notifications.legion.>",
		"notifications.ghostwispr.>",
		"notifications.whatsapp.>",
		"notifications.team.>",
		"notifications.envoy.exceptions.notifications.agent.>",
		"notifications.envoy.exceptions.notifications.team.>",
		"notifications.envoy.kept.>",
		"notifications.envoy.resume.>",
		"notifications.envoy.takeover.>",
		"envoy.private.direct_send.>",
		"notifications.envoy.github_rate.>",
		"private.*.notifications.legion.*.wake",
		"notifications.envoy.agentinput.cut",
		"notifications.envoy.context.>",
		retirementRequests,
		"notifications.envoy.fanout.owner.>",
		"notifications.envoy.authority.>",
		"notifications.envoy.deadletter.*.*",
		"notifications.envoy.deadletter.r.*.*",
		catchupVisibility,
		catchupWitness,
		notificationsBarrier,
		brokerWakeCaptures,
		noticeCaptures,
		markOwnerCaptures,
		ownerWakeCaptures,
	}
}

func heldNotificationSubjects() []string {
	return []string{brokerWakeCaptures, noticeCaptures}
}

func ownerNotificationCaptures() []string {
	return []string{markOwnerCaptures, ownerWakeCaptures}
}

func clickHouseNotificationFilters() []string {
	return []string{
		"notifications.dispatch.>",
		"notifications.legion.*.state",
		"notifications.legion.*.worker",
		"notifications.github.>",
		"notifications.envoy.refused_message_end.>",
		"notifications.envoy.github_rate.>",
	}
}

func catchupOldPairTerms() []Term {
	hold := &Number{Value: strconv.Itoa(int(notificationRetention / time.Second)), Source: "ENVOY_NOTIFICATIONS' age, 72 hours, which alone removes a message, since the stream allows no per-message TTL"}
	size := Number{Value: strconv.Itoa(catchupRecordBytes), Source: catchupSource + ": each record at most 512 B stored, headers included"}
	return []Term{
		{
			What: "catch-up's confirmation records " + catchupVisibility,
			Size: size,
			Rate: &Rate{Number: Number{Value: "2400/3600", Source: catchupSource + ": at most 20 × 120 = 2,400 an hour at ten times today's load, one for each replica and each copy fan-out writes each 30-second pass"}, Basis: TenTimes},
			Hold: hold,
		},
		{
			What: "catch-up's witnesses " + catchupWitness,
			Size: size,
			Rate: &Rate{Number: Number{Value: "1160/3600", Source: catchupSource + ": at most 1,160 an hour at ten times today's load, 20 × 2 × 12 = 480 from renewals and 20 × 2 × 17 = 680 from starts"}, Basis: TenTimes},
			Hold: hold,
		},
		{
			What:  "catch-up's witnesses of a restore " + catchupWitness,
			Size:  size,
			Count: &Number{Owed: "INFRA-8632: 40 witnesses for each restore of ENVOY_NOTIFICATIONS within its 72-hour age (" + catchupSource + "), n the restores in 72 hours, which catch-up's bound takes"},
		},
	}
}

func spentProofSizing() *Sizing {
	return &Sizing{
		Terms: []Term{{
			What: "spent proofs",
			Size: Number{
				Value:       "172",
				Source:      "Managed Prometheus, project theorem-agent-infra: KV_envoy_dpop_proofs' bytes over its messages, the largest over the day before 2026-12-24T00:00Z, as dispatch://INFRA-7052's Verification check storage-v-spent-proofs reads it: 172 B",
				Query:       `max_over_time((nats_stream_total_bytes{namespace='envoy',stream_name='KV_envoy_dpop_proofs'} / nats_stream_total_messages{namespace='envoy',stream_name='KV_envoy_dpop_proofs'})[1d:5m])`,
				EvaluatedAt: time.Date(2026, 12, 24, 0, 0, 0, 0, time.UTC),
			},
			Rate: &Rate{
				Number: Number{Value: "510", Source: "dispatch://INFRA-7052/spec#b-storage-bytes (R1): about 510 writes a second at ten times, one for each request once INFRA-6428 removes the shared token"},
				Basis:  TenTimes,
			},
			Hold: &Number{
				Value:  strconv.FormatInt(int64(spentProofRetention/time.Second), 10),
				Source: "the bucket's TTL, cmd/listener/brokerauth.go spentProofRetention: 2 × ciphertoken.ProofClockSkew + ciphertoken.ProofLifespan + 1 minute",
			},
		}},
		Source: "dispatch://INFRA-7052/spec#b-storage-bytes (R1)",
	}
}

func measureSizing() *Sizing {
	const none = "natsgrant.Measure: no grant publishes on envoy-measure.>, so the stream holds no message"
	return &Sizing{
		Terms:  []Term{{What: "messages", Size: Number{Value: "0", Source: none}, Count: &Number{Value: "0", Source: none}}},
		Source: "cybermonklabs/legion#6707 at a51db471, internal/streamset/streamset.go:93-96",
	}
}

func legionTasksSizing() *Sizing {
	const none = "no program reads or writes task values: legiontasks keeps only Bucket, and natsgrant.Listener keeps its reads for earlier listeners. The person retired its design (dispatch://INFRA-2811/ask/b7b7f3fb-40cc-4799-b08d-23cd0a4254da), and INFRA-8609's spec version 10 replaces it (" + keyedRowsDecision + ", item 3)"
	return &Sizing{
		Terms: []Term{
			{
				What:    "task keys",
				Size:    Number{Value: "0", Source: none},
				Count:   &Number{Value: "0", Source: none},
				History: oneRecordPerKey(),
			},
			holdBarrier(legiontasks.Bucket),
		},
		Source: keyedSizingSource,
	}
}

// holdsIn72Hours is the writer holds that can run in 72 hours: the backup schedule's one every 30
// minutes, 144, and R7's lossy recoveries, n_r = 3.
const holdsIn72Hours = 72*2 + 3

func streamHoldBarriers(stream, subject string, header []string) Term {
	headerBytes, headerText := 0, ""
	if len(header) > 0 {
		headerBytes = len("NATS/1.0\r\n") + len("\r\n")
		for _, line := range header {
			headerBytes += len(line) + len("\r\n")
		}
		headerText = ", with the header " + strings.Join(header, ", ")
	}
	return Term{
		What: "the hold barriers " + subject,
		Size: Number{
			Value:  strconv.Itoa(StoredRecordBytes(len(subject), headerBytes, 22)),
			Source: "the writer hold's barrier on " + stream + " (dispatch://INFRA-7052/spec, \"What each decision rests on\", the floor rule; internal/holdrecord Barrier): a put on " + subject + " of the 22-character nuid hold id" + headerText + ", in nats-server 2.15.3's file store record (StoredRecordBytes)",
		},
		Count: &Number{
			Value:  strconv.Itoa(2 * holdsIn72Hours),
			Source: "dispatch://INFRA-7052/spec#b-storage-bytes (R1): each stream's input counts two barrier messages for each hold the schedule and R7 can run in 72 hours: the backup every 30 minutes (R7), 144, and the n_r = 3 lossy recoveries in 72 hours that R1's file-store headroom counts (INFRA-7055 v50 review, item 3)",
		},
	}
}

func notificationSizing() *Sizing {
	return &Sizing{
		Terms:  append(append(fanoutRowTerms(Stream), catchupOldPairTerms()...), streamHoldBarriers(Stream, notificationsBarrier, nil)),
		Source: "dispatch://INFRA-7052/spec, \"Behavioral contract of the shared stream rows\": catch-up's old pair, notifications.envoy.catchup.visibility and notifications.envoy.catchup.witness, at INFRA-8632's rates until the change that drops it, fan-out's parts at dispatch://INFRA-8633's rows (legion/INFRA-8633.storage-rows at 77eb8dfd), and the hold barriers (R1); the row's byte limit is its measured bytes' while a number of this input is owed",
	}
}

func controlSizing() *Sizing {
	return &Sizing{
		Terms:  fanoutRowTerms(ControlStream),
		Source: "dispatch://INFRA-7052/spec, \"Behavioral contract of the shared stream rows\", ENVOY_CONTROL: R1's rule, ten times its input at most 50% of the limit; with no complete UTC day of history, its input is the modeled retained bytes, fan-out's bound and catch-up's bound, each of which its owner states in its own pull request (Decision 71), so until both land the row declares no byte limit and production provisioning makes no store",
	}
}

func mailboxSizing() *Sizing {
	return &Sizing{
		Terms: []Term{
			fanoutMailboxFences().term,
			{
				What: "unread session copies and their markers `notifications.envoy.mailbox.session.>`",
				Size: Number{
					Value:  "4000",
					Source: "dispatch://INFRA-7052/spec#b-storage-bytes (R1): INFRA-8632's mean stored session copy, about 4,000 B, where the largest is ENVOY_NOTIFICATIONS' source limit plus 5,323 B of header (Envoy 2026-12-27: 89bcf21b)",
				},
				Count: &Number{
					Value:  "500000",
					Source: "dispatch://INFRA-7052/spec#b-storage-bytes (R1): about 500,000 unread copies at ten times today's load, INFRA-8632's estimate from production's metrics of 2026-12-27: 400,000 still owed when their session ended and kept 72 hours, and 110,000 stored for silent sessions (dispatch://INFRA-8632/comment/69f0e208-bf2a-4fce-95b9-c3f297281f07)",
					Owed:   "INFRA-8633: the copies and markers that fan-out's deciding run leaves unread at ten times",
				},
			},
			streamHoldBarriers(MailboxStream, mailboxBarrier, []string{"Nats-TTL: " + (72 * time.Hour).String()}),
		},
		Source: "dispatch://INFRA-7052/spec#b-storage-bytes (R1): max_msgs 4,000,000, and a byte limit that holds that many copies at twice their mean stored size, ⌈2 × 4,000 B × 4,000,000⌉ rounded up to a MiB, so that the count is reached before the bytes; each is more than twice the input at ten times",
	}
}

func roleMailboxCopies() *Number {
	return &Number{
		Value:  "2750000",
		Source: "dispatch://INFRA-7052/spec#b-storage-bytes (R1): every role send of 72 hours at ten times today's load, all of them unread, since a full stream refuses role mail: 2.75 million copies at the most, each on a subject of its own (dispatch://INFRA-7052/comment/ec4aa969-9a8d-4489-896b-799f2be5fe43)",
	}
}

func roleMailboxSizing() *Sizing {
	return &Sizing{
		Terms: []Term{
			{
				What: "role copies `notifications.envoy.mailbox.role.<project>.<role>.<copy id>`",
				Size: Number{
					Value: "2300",
					Source: "dispatch://INFRA-7052/spec#b-storage-bytes (R1): about 2.3 KB a stored copy until INFRA-8535 gives the mean; beside its body a copy holds its subject and the role service's header value, " +
						"139 + 500 B for a usual role and 304 + 1,215 B for a large one, without the header names and what the server adds (dispatch://INFRA-7052/comment/fce8d446-363f-4ff9-9f4e-b12632c001ca)",
					Owed: "INFRA-8535: the mean stored size of a role copy, subject and headers included",
				},
				Count: roleMailboxCopies(),
			},
			streamHoldBarriers(RoleMailboxStream, roleMailboxBarrier, nil),
		},
		Source: "dispatch://INFRA-7052/spec#b-storage-bytes (R1): the role copies of 72 hours at ten times and the hold barriers of 72 hours; the stream has no age limit and no per-message TTL, so it keeps each barrier past them",
	}
}

const messageSizesSource = `dispatch://INFRA-7052/spec, Design, "Server-enforced message sizes"`

const notificationSourceFloor = 87_791

const fanoutCopyGrowth = 4_803 + 65*fanoutContextCap

func notificationMaxMsgSize() *OwedLimit {
	return &OwedLimit{
		Floor: notificationSourceFloor + int32(FastBatchRequestInfoHeaderMaxBytes),
		Owed: []string{"INFRA-7052: the largest retained source in ENVOY_NOTIFICATIONS as released clients produce it, each message's delivered header block plus its Nats-Msg-Size, " +
			"which the prepare-phase operator's headers-only read measures in production before the held lowering (" + messageSizesSource + ")"},
		Source: "the source limit, at least the measured ceiling and the context-head floor of 87,791 B, a context head body of at most 83,183 B and its 4,608-byte sourced header bound " +
			"from dispatch://INFRA-8632/spec@v45 (INFRA-7052's architect, Envoy 2026-12-24: 8c3adc94 and 78fab55a), plus the header an import adds to a fast batch's message (FastBatchRequestInfoHeaderMaxBytes), " +
			"which a three-copy stream counts before it removes it (" + messageSizesSource + ")",
	}
}

func mailboxMaxMsgSize(notifications Store) (declared int32, owed *OwedLimit) {
	const beyondSource = fanoutCopyGrowth + int32(RequestInfoHeaderMaxBytes) - int32(FastBatchRequestInfoHeaderMaxBytes)
	source := notifications.MaxMsgSizeOwed
	if source == nil {
		return notifications.Config().MaxMsgSize + beyondSource, nil
	}
	return 0, &OwedLimit{
		Floor: source.Floor + beyondSource,
		Owed:  slices.Clone(source.Owed),
		Source: fmt.Sprintf("ENVOY_NOTIFICATIONS' source limit plus the growth of fan-out's copy, its rebuilt header with `Nats-TTL: 72h`, 4,803 + 65 × %d = %d B at %s, "+
			"and the header the copy's import adds (RequestInfoHeaderMaxBytes), which a three-copy stream counts before it removes it (INFRA-7052's architect, Envoy 2026-12-24: 78fab55a; %s)", fanoutContextCap, fanoutCopyGrowth, fanoutContextCapSource, messageSizesSource),
	}
}

func rowsINFRA7052() []Store {
	notifications := Store{
		Stream: &nats.StreamConfig{
			Name:              Stream,
			Subjects:          notificationSubjects(),
			Retention:         nats.LimitsPolicy,
			MaxConsumers:      notificationMaxConsumers,
			MaxBytes:          notificationMaxBytes,
			MaxMsgsPerSubject: -1,
			Discard:           nats.DiscardNew,
			MaxAge:            notificationRetention,
			Storage:           nats.FileStorage,
			Replicas:          Replicas,
			Duplicates:        notificationRetention,
		},
		Consumers: []Consumer{{
			Config: nats.ConsumerConfig{
				Durable:        ClickHouseNotificationsDurable,
				FilterSubjects: clickHouseNotificationFilters(),
				AckPolicy:      nats.AckExplicitPolicy,
				DeliverPolicy:  nats.DeliverAllPolicy,
				ReplayPolicy:   nats.ReplayInstantPolicy,
				MaxDeliver:     -1,
				MaxAckPending:  10_000,
				AckWait:        60 * time.Second,
			},
			Owner:  "LINUX-2194",
			Source: "dispatch://INFRA-7052/spec#b-storage-provisioning (R4): ClickHouse's clickhouse-notifications with the configuration internal/bus.ClickHouseDurableConfig gives it, every filter of internal/bus.ClickHouseFilters, at the stream's copies",
		}},
		AllowBatched:       true,
		HeldSubjects:       heldNotificationSubjects(),
		CreateOnlySubjects: ownerNotificationCaptures(),
		Reserved:           true,
		Owner:              "INFRA-7052",
		Writer:             "Envoy's publishers through internal/bus: the listener's publish route, Dispatch's outbox and the Legion daemon",
		WriteRule:          "one message per Nats-Msg-Id inside the 72-hour duplicate window; a message leaves only by age, and a full stream refuses a new one (discard new)",
		BackedUp:           true,
		Measured:           &MeasuredStore{Bytes: 5_497_365_664, Subjects: 149_620, EvaluatedAt: measuredAt},
		Sizing:             notificationSizing(),
		MaxMsgSizeOwed:     notificationMaxMsgSize(),
		Source:             "dispatch://INFRA-7052/spec#b-storage-bytes: ⌈10 × the 7-day maximum ÷ 0.5⌉ over testdata/measured-2026-12-10.json; age, duplicate window and consumer cap from internal/bus's streamCfg; subjects internal/bus.StreamCarriedSubjects and the captures of dispatch://INFRA-7052/spec, \"Behavioral contract of the shared stream rows\", the held ones only by the held streams update; max_msgs_per_subject -1, allow_atomic absent and allow_batched declared, owed to the held streams update; max_msg_size owed to production's measurement of the largest retained source (MaxMsgSizeOwed)",
	}
	mailboxMsgSize, mailboxMsgSizeOwed := mailboxMaxMsgSize(notifications)
	return []Store{
		notifications,
		{
			Stream: &nats.StreamConfig{
				Name:        MailboxStream,
				Subjects:    []string{sessionMailboxes, mailboxFences, mailboxBarrier},
				Retention:   nats.LimitsPolicy,
				MaxMsgs:     mailboxMaxMsgs,
				MaxBytes:    mailboxMaxBytes,
				MaxMsgSize:  mailboxMsgSize,
				Discard:     nats.DiscardNew,
				Storage:     nats.FileStorage,
				Replicas:    Replicas,
				Duplicates:  72 * time.Hour,
				AllowMsgTTL: true,
				RePublish: &nats.RePublish{
					Source:      sessionMailboxes,
					Destination: "envoy.live.session.>",
				},
			},
			Reserved:       true,
			Owner:          "INFRA-7052",
			Writer:         "fan-out alone, by single publishes; under a writer hold the held operator puts the hold's barrier",
			WriteRule:      "session copies, their markers and mailbox fences; Nats-TTL controls a copy's and a marker's expiry, and fan-out deletes older mailbox-fence versions",
			BackedUp:       true,
			Sizing:         mailboxSizing(),
			MaxMsgSizeOwed: mailboxMsgSizeOwed,
			Source:         "dispatch://INFRA-7052/spec, \"Behavioral contract of the shared stream rows\": ENVOY_MAILBOXES' three captures, max_msgs 4,000,000 beside its byte limit, its duplicate window of exactly 72 hours, the republish of notifications.envoy.mailbox.session.> to envoy.live.session.> and deny_purge false, which nats-server lets an update turn on and never back off; dispatch://INFRA-7053/spec v39 (Shared identities/subjects, Fan-out storage and recovery); direct reads off and backup from dispatch://INFRA-7053/comment/1b2b81a3-51de-4b23-91b5-35a44c74c8a8; max_msg_size the source limit plus the growth of fan-out's copy",
		},
		{
			Stream: &nats.StreamConfig{
				Name:       RoleMailboxStream,
				Subjects:   []string{roleMailboxes},
				Retention:  nats.LimitsPolicy,
				MaxBytes:   roleMailboxMaxBytes,
				MaxMsgSize: mailboxMsgSize,
				Discard:    nats.DiscardNew,
				Storage:    nats.FileStorage,
				Replicas:   Replicas,
			},
			Reserved:       true,
			Owner:          "INFRA-7052",
			Writer:         "the role service alone; under a writer hold the held operator puts the hold's barrier",
			WriteRule:      "one copy on a subject of its own, stored only where that subject holds none (Nats-Expected-Last-Subject-Sequence 0); the role service ends a settled copy by one purge of its subject up to its sequence, no copy leaves by age, and a full stream refuses a new one (discard new)",
			BackedUp:       true,
			Sizing:         roleMailboxSizing(),
			Subjects:       roleMailboxCopies(),
			MaxMsgSizeOwed: mailboxMsgSizeOwed,
			Source:         "dispatch://INFRA-7052/spec, \"Behavioral contract of the shared stream rows\": ENVOY_ROLE_MAILBOXES captures notifications.envoy.mailbox.role.> alone, with no age limit, message TTL, republish, atomic batch or direct read, deletes and purges allowed, and the server's default duplicate window; in R7's backup set; max_msg_size as ENVOY_MAILBOXES', which leaves no room for the role copy's wrapper, since the role service refuses a copy that does not fit",
		},
		{
			Stream: &nats.StreamConfig{
				Name:              ControlStream,
				Subjects:          slices.Clone(ControlSubjects),
				Retention:         nats.LimitsPolicy,
				MaxMsgsPerSubject: -1,
				Discard:           nats.DiscardNew,
				MaxAge:            controlRetention,
				Storage:           nats.FileStorage,
				Replicas:          Replicas,
				DenyDelete:        true,
				DenyPurge:         true,
			},
			Owner:     "INFRA-7052",
			Writer:    "fan-out's partition 0 owner, its pass copies, control fence and validation records, and catch-up's storage identity, its witness and confirmation records, from catch-up's moving change",
			WriteRule: "each record conditional on its subject's last sequence; a message leaves only by the 48-hour age, since deletes and purges are refused and no message carries a Nats-TTL; a full stream refuses a new one (discard new)",
			BackedUp:  true,
			Sizing:    controlSizing(),
			Source:    "dispatch://INFRA-7052/spec, \"Behavioral contract of the shared stream rows\", ENVOY_CONTROL: notifications.envoy.control.>, deny_delete and deny_purge true, allow_msg_ttl false, no per-subject message limit, discard new, ENVOY_NOTIFICATIONS' replicas and placement and max_age 48 hours; in R7's backup set; its byte limit unresolved until fan-out's and catch-up's bounds land",
		},
		{
			Bucket: &nats.KeyValueConfig{
				Bucket:   DPoPProofBucket,
				History:  1,
				TTL:      spentProofRetention,
				MaxBytes: spentProofMaxBytes,
				Storage:  nats.FileStorage,
				Replicas: Replicas,
			},
			Owner:     "INFRA-7052",
			Writer:    "every listener's broker auth (cmd/listener/brokerauth.go)",
			WriteRule: "a create of one key per spent proof, its jti and target URI, which expires with the bucket's TTL; the one delete gives a proof back after a 503 an edge listener answered before serving anything",
			Measured:  &MeasuredStore{Bytes: 15_480, Subjects: 165, EvaluatedAt: measuredAt},
			Sizing:    spentProofSizing(),
			Source:    "dispatch://INFRA-7052/spec#b-storage-bytes (R1): 510 writes a second at ten times × the 181-second TTL × the measured proof size ÷ 0.5, rounded up to a MiB (Sizing); the TTL is cmd/listener/brokerauth.go spentProofRetention",
		},
		{
			Bucket: &nats.KeyValueConfig{
				Bucket:   LegionAgentBucket,
				History:  1,
				MaxBytes: floorMaxBytes,
				Storage:  nats.FileStorage,
				Replicas: Replicas,
			},
			Owner:     "INFRA-7052",
			Writer:    "no program of this repository (register P-envoy-51); internal/legionagents reads it",
			WriteRule: "each Legion session under session.<id>, and the same entry under issue.<ISSUE>.<id> and role.<role_token>.<id>, never deleted",
			Measured:  &MeasuredStore{Bytes: 0, Subjects: 0, EvaluatedAt: measuredAt},
			Source:    "dispatch://INFRA-7052/spec#b-storage-bytes: no measured bytes, so the 64 MiB floor",
		},
		{
			Bucket: &nats.KeyValueConfig{
				Bucket:   legiontasks.Bucket,
				History:  1,
				MaxBytes: floorMaxBytes,
				Storage:  nats.FileStorage,
				Replicas: Replicas,
			},
			Owner:     "INFRA-7052",
			Writer:    "none: no program reads or writes task values; the listener's grant keeps reads for earlier listeners",
			WriteRule: "holds no key but the hold barrier; a later writer brings its own bound",
			Source:    "cybermonklabs/legion#6707 at a51db471, legiontasks/legiontasks.go:47-49 (Config): one history entry, file storage and no age limit; the byte limit is Sizing's 64 MiB floor, since no code writes the bucket (" + keyedRowsDecision + ", item 3)",
			Sizing:    legionTasksSizing(),
		},
		{
			Stream: &nats.StreamConfig{
				Name:       MeasureStream,
				Subjects:   []string{measureSubjects},
				Retention:  nats.LimitsPolicy,
				MaxBytes:   measureMaxBytes,
				Discard:    nats.DiscardNew,
				Storage:    nats.FileStorage,
				Replicas:   Replicas,
				Duplicates: 2 * time.Minute,
			},
			Owner:     "INFRA-7052",
			Writer:    "none: no grant publishes on envoy-measure.> (natsgrant.Measure)",
			WriteRule: "stores nothing",
			Source:    "cybermonklabs/legion#6707 at a51db471, internal/streamset/streamset.go:93-96, and measureMaxBytes at :50-51",
			Sizing:    measureSizing(),
		},
	}
}
