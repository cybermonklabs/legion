package topology

import (
	"time"

	"github.com/nats-io/nats.go"
)

// SessionRecordsBucket holds the read service's records and copies of session lists.
const SessionRecordsBucket = "envoy_session_records"

// SessionRecordsMaxValueBytes includes the stored message's headers.
const SessionRecordsMaxValueBytes = 393_216

// SessionRecordsMaxBytes is independent of the read service's binary and value encoding.
const SessionRecordsMaxBytes = 64 << 30

// SessionRecords declares the records bucket. The provisioning apply owns its envoy_stream_id
// metadata; the read service refuses a store without that identity and never supplies one itself.
func SessionRecords() Store {
	stream := bucketStream(&nats.KeyValueConfig{
		Bucket: SessionRecordsBucket, History: 1, TTL: 72 * time.Hour,
		Storage: nats.FileStorage, Replicas: 3, MaxBytes: SessionRecordsMaxBytes,
		MaxValueSize: SessionRecordsMaxValueBytes,
	})
	stream.AllowRollup = false
	stream.AllowDirect = false
	stream.AllowMsgTTL = false
	return Store{
		Stream: &stream,
		Owner:  "dispatch://INFRA-8632",
		Source: "dispatch://INFRA-7052/comment/84fee414-6c11-4c39-8ca3-ca68b7c45b53",
	}
}
