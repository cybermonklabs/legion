package topology

import (
	"strconv"

	"github.com/nats-io/nats.go"
)

// sessionConsumersDecision is the decision that gives SessionConsumersBucket its key TTL and its
// bounds (plan v92 decision 49, item 4).
const sessionConsumersDecision = "dispatch://INFRA-7052/comment/c4e29965-8206-4afa-9679-7994672ba44f item 4"

// The parts of SessionConsumersBucket's largest record, as consumernames writes it. Its longest key
// is a listener durable's, DurableKey("listener-<machine id>"): "durable.", "listener-" and a
// machine id of at most 223 bytes (internal/bus CheckFreshListenerMachineID: the fresh durable
// listener-<id>~<22 characters> keeps NATS's 255-byte consumer name limit), each byte DurableKey
// escapes written in three, 686 bytes; a session's key is at most 253 (consumernames CheckKey). A
// record's value is at most consumernames.MaxRecordBytes, 8 KiB, which KVStore.Write refuses past,
// and its write carries the expected-revision header of every conditional write (kvUpdateHeader)
// and the Nats-TTL consumernames.RecordTTL, "Nats-TTL: 720h0m0s". topology's tests hold each to
// consumernames.
const (
	sessionRecordKeyBytes   = len("durable.") + len("listener-") + 3*223
	sessionRecordValueBytes = 8 << 10
	sessionRecordTTLHeader  = len("Nats-TTL: ") + len("720h0m0s") + len("\r\n")
)

// sessionRecordBytes is SessionConsumersBucket's largest record of a session or a listener durable
// in nats-server 2.15.3's file store (recordBytes).
var sessionRecordBytes = recordBytes(len("$KV."+SessionConsumersBucket+".")+sessionRecordKeyBytes, kvUpdateHeader+sessionRecordTTLHeader, sessionRecordValueBytes)

// sessionSentinelBytes is the largest record of the bucket's sentinel envoy.bucket: a conditional
// write with no TTL, whose value the hub's maximum payload bounds, nats-server's default of 1 MiB,
// since no hub sets max_payload. Its orphan list is a recovery's, which no code caps.
var sessionSentinelBytes = recordBytes(len("$KV."+SessionConsumersBucket+".envoy.bucket"), kvUpdateHeader, 1<<20)

// sessionConsumersSizing is SessionConsumersBucket's input: one selection record per session and
// per listener durable, each leaving at its 30-day key TTL unless its owner writes it again; the
// sentinel envoy.bucket; and the hold barrier. The records' count stands only once the writer
// cutoff read passes: a record written with no TTL never leaves.
func sessionConsumersSizing() *Sizing {
	return &Sizing{
		Terms: []Term{
			{
				What: "session and listener durable selection records",
				Size: Number{
					Value:  strconv.Itoa(sessionRecordBytes),
					Source: "consumernames: the longest key a listener durable's, DurableKey(listener-<machine id>) of a 223-byte machine id escaped in three, 686 bytes (internal/bus CheckFreshListenerMachineID); a value of at most MaxRecordBytes, 8 KiB, which KVStore.Write refuses past (TestTheLongestRecordFitsTheRecordBound builds the longest record the families write under it); under the 71-byte expected-revision header and \"Nats-TTL: 720h0m0s\" (RecordTTL); in nats-server 2.15.3's file store record (server/filestore.go fileStoreMsgSizeRaw)",
				},
				Count:   &Number{Owed: "INFRA-7052: the writer cutoff read (dispatch://INFRA-7052/comment/6d5e01c3-3b02-4597-999b-009335b12d28). A record written without Nats-TTL never expires, and a writer of an older build still writes them, so the count stands only once every connection whose grant writes the bucket runs the TTL build and the audit after that read finds no record without the TTL. It is then 10 × 35,413 session records (KV_envoy_known_sessions' 7-day maximum key count, testdata/measured-2026-12-10.json, the sessions known in the 30 days a record lives) plus 29,140 listener durables' records (10 × 2,914, ENVOY_NOTIFICATIONS' 7-day maximum consumer count, testdata/notification-consumers-2026-12-10.json), 383,270 records, each leaving consumernames.RecordTTL, 30 days, after its owner's last write (" + sessionConsumersDecision + "); the sentinel and the barrier are the bucket's other two keys, each a term of its own"},
				History: oneRecordPerKey(),
			},
			{
				What: "the sentinel envoy.bucket",
				Size: Number{
					Value:  strconv.Itoa(sessionSentinelBytes),
					Source: "consumernames KVStore.WriteSentinel: a conditional write with no TTL on $KV.envoy_session_consumers.envoy.bucket, whose value, a recovery's orphan list among it, the hub's maximum payload bounds (nats-server's default 1 MiB; no hub sets max_payload), under the 71-byte expected-revision header; in nats-server 2.15.3's file store record (server/filestore.go fileStoreMsgSizeRaw)",
				},
				Count:   &Number{Value: "1", Source: "consumernames SentinelKey: the one key envoy.bucket, which create-bucket and replay write and nothing deletes"},
				History: oneRecordPerKey(),
			},
			holdBarrier(SessionConsumersBucket),
		},
		Source: keyedSizingSource,
	}
}

// rowsINFRA4015 are INFRA-4015's rows: the session consumers' records.
func rowsINFRA4015() []Store {
	return []Store{
		{
			Bucket: &nats.KeyValueConfig{
				Bucket:   SessionConsumersBucket,
				History:  1,
				MaxBytes: floorMaxBytes,
				Storage:  nats.FileStorage,
				Replicas: 3,
			},
			AllowMsgTTL: true,
			Owner:       "INFRA-4015",
			Writer:      "every listener, through consumernames.KVStore: the relay a session's record and each listener its own durable's (cybermonklabs/legion#6675); the operator's held consumer-names commands the sentinel and a restore's records; the topology apply makes the bucket",
			WriteRule:   "one key per session id holding its consumer name on the notification stream, and one per listener durable (durable.<name>), each written with a 30-day Nats-TTL (consumernames.RecordTTL) and written again by its owner once 15 days old (consumernames.RecordRenewAge); the sentinel envoy.bucket and the hold barrier carry none",
			BackedUp:    true,
			Source:      sessionConsumersDecision + ": a per-message TTL on the keys (AllowMsgTTL) with no age and no subject delete-marker TTL; the byte limit is Sizing's, and the 64 MiB floor until its records' count stands",
			Sizing:      sessionConsumersSizing(),
		},
	}
}
