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

const sessionRecordsSizes = "dispatch://INFRA-7052/comment/84fee414-6c11-4c39-8ca3-ca68b7c45b53"

// SessionRecords declares the records bucket. The read service refuses a store without an
// envoy_stream_id and never supplies one, so the topology Job does (Store.AdoptsStreamID).
func SessionRecords() Store {
	stream := bucketStream(&nats.KeyValueConfig{
		Bucket: SessionRecordsBucket, History: 1, TTL: 72 * time.Hour,
		Storage: nats.FileStorage, Replicas: Replicas, MaxBytes: SessionRecordsMaxBytes,
		MaxValueSize: SessionRecordsMaxValueBytes,
	}, true)
	stream.AllowDirect = false
	return Store{
		Stream:    &stream,
		Owner:     "INFRA-8632",
		Writer:    "catch-up's read service (internal/catchup/stores, WriteRecord and DeleteRecord), as the storage login natsgrant.CatchupStore",
		WriteRule: "one key for each record: session, list, replaced and look with a session's id, duty and compare with a name of the service's own; each write and each delete is conditional on the revision that was read, and a record leaves 72 hours after its last write",
		Source:    sessionRecordsSizes + ": the byte limit, and a value of at most 393,216 bytes with its headers",
		Bound:     &SourcedBound{Owner: "INFRA-8632", Source: sessionRecordsSizes + ": 40,232,676,000 B for 44,000 records of each of the four kinds that name a session, each at its largest value under a name of 1,905 bytes, fit once"},
		Subjects:  &Number{Value: "176005", Source: sessionRecordsSizes + ": 44,000 records of each of the four kinds that name a session and five control keys"},
	}
}
