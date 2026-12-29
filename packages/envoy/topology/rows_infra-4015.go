package topology

import (
	"strconv"

	"github.com/nats-io/nats.go"
)

const sessionConsumersDecision = "dispatch://INFRA-7052/comment/c4e29965-8206-4afa-9679-7994672ba44f item 4"

const (
	sessionRecordKeyBytes   = len("durable.") + len("listener-") + 3*223
	sessionRecordValueBytes = 8 << 10
	sessionRecordTTLHeader  = len("Nats-TTL: ") + len("720h0m0s") + len("\r\n")
)

var sessionRecordBytes = StoredRecordBytes(len("$KV."+SessionConsumersBucket+".")+sessionRecordKeyBytes, kvUpdateHeader+sessionRecordTTLHeader, sessionRecordValueBytes)

var sessionSentinelBytes = StoredRecordBytes(len("$KV."+SessionConsumersBucket+".envoy.bucket"), kvUpdateHeader, 1<<20)

func sessionConsumersSizing() *Sizing {
	return &Sizing{
		Terms: []Term{
			{
				What: "session and listener durable selection records",
				Size: Number{
					Value:  strconv.Itoa(sessionRecordBytes),
					Source: "consumernames: the longest key a listener durable's, DurableKey(listener-<machine id>) of a 223-byte machine id escaped in three, 686 bytes (internal/bus CheckFreshListenerMachineID); a value of 8 KiB, which no build enforces: KVStore.Write writes a record of any size, and INFRA-8993 bounds it and builds the longest one in a test; under the 71-byte expected-revision header and the \"Nats-TTL: 720h0m0s\" that INFRA-8993 adds; in nats-server 2.15.3's file store record (server/filestore.go fileStoreMsgSizeRaw)",
				},
				Count:   &Number{Owed: "INFRA-7052: the writer cutoff read (dispatch://INFRA-7052/comment/6d5e01c3-3b02-4597-999b-009335b12d28). A record written without Nats-TTL never expires, and a writer of an older build still writes them, so the count stands only once every connection whose grant writes the bucket runs the build that sets the TTL (INFRA-8993), which no release has yet, and the audit after that read finds no record without the TTL. It is then 10 × 35,413 session records (KV_envoy_known_sessions' 7-day maximum key count, testdata/measured-2026-12-10.json, the sessions known in the 30 days a record lives) plus 29,140 listener durables' records (10 × 2,914, ENVOY_NOTIFICATIONS' 7-day maximum consumer count, testdata/notification-consumers-2026-12-10.json), 383,270 records, each leaving 30 days after its owner's last write (" + sessionConsumersDecision + "); the sentinel and the barrier are the bucket's other two keys, each a term of its own"},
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

// SessionConsumersInput is the session consumers' bucket's row, with its input and its source,
// which the table keeps beside its rows, outside Declared and DeclaredFor, until the bucket's owner
// adds it to the table. Each call returns fresh values.
func SessionConsumersInput() Store {
	return Store{
		Bucket: &nats.KeyValueConfig{
			Bucket:   SessionConsumersBucket,
			History:  1,
			MaxBytes: floorMaxBytes,
			Storage:  nats.FileStorage,
			Replicas: Replicas,
		},
		AllowMsgTTL: true,
		Owner:       "INFRA-4015",
		Writer:      "every listener, through consumernames.KVStore: the relay a session's record and each listener its own durable's (cybermonklabs/legion#6675); the operator's held consumer-names commands the sentinel and a restore's records; the topology apply makes the bucket",
		WriteRule:   "one key per session id holding its consumer name on the notification stream, one per listener durable (durable.<name>), and the sentinel envoy.bucket and the hold barrier; no write carries a Nats-TTL today, so a record stays for good. INFRA-8993 gives each session's and durable's record one of 30 days and has its owner write it again once 15 days old, and the sentinel and the barrier keep none",
		BackedUp:    true,
		Source:      sessionConsumersDecision + ": a per-message TTL on the keys (AllowMsgTTL) with no age and no subject delete-marker TTL; the byte limit is Sizing's, and the 64 MiB floor until its records' count stands; kept beside the table until INFRA-8493's gate opens (dispatch://INFRA-7052/spec#b-storage-bucket-table)",
		Sizing:      sessionConsumersSizing(),
	}
}
