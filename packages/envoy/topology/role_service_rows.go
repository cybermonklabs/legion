package topology

import (
	"time"

	"github.com/nats-io/nats.go"
)

const (
	roleRecordLimit   = "the byte limit is twice what its records take at ten times today's load, by the counts of dispatch://INFRA-7052/comment/0edb1573-b33b-464a-9656-78964ff0b0d7 and the sizes of dispatch://INFRA-7052/comment/fce8d446-363f-4ff9-9f4e-b12632c001ca"
	roleStoreSettings = "internal/rolestore (Open) refuses other settings; "
)

// roleRecordStream is the stream of a bucket that keeps three values of each key and allows deletes, so that a
// spoiled value can be put back. A bucket's own configuration cannot say that it allows them.
func roleRecordStream(bucket string, maxBytes int64) *nats.StreamConfig {
	stream := bucketStream(&nats.KeyValueConfig{Bucket: bucket, History: 3, MaxBytes: maxBytes, Storage: nats.FileStorage, Replicas: 3})
	stream.AllowRollup, stream.DenyDelete = false, false
	return &stream
}

// roleServiceStores ends with the two stores of the role groups, which stand beside the log. The others stand on the
// native servers.
func roleServiceStores() []Store {
	outcomes := bucketStream(&nats.KeyValueConfig{
		Bucket: RoleOutcomesBucket, History: 1, TTL: 72 * time.Hour, MaxBytes: 2_801 << 20, Storage: nats.FileStorage, Replicas: 3,
	})
	outcomes.AllowRollup = false
	stores := []Store{
		{Stream: roleRecordStream(RoleLeasesBucket, 2_060<<20), Source: roleStoreSettings + roleRecordLimit},
		{Stream: roleRecordStream(RoleSuccessionBucket, 824<<20), Source: roleStoreSettings + roleRecordLimit},
		{Stream: &outcomes, Source: roleStoreSettings + roleRecordLimit},
	}
	for n := range RoleMailStreams {
		stores = append(stores, roleMailStore(n))
	}
	for _, bucket := range []string{RoleGroupsBucket, RoleGroupsCopyBucket} {
		stores = append(stores, Store{
			Stream: roleRecordStream(bucket, 64<<20),
			Source: roleStoreSettings + "the byte limit is far above three values of its two keys, each below 64 KiB (dispatch://INFRA-8535/spec)",
		})
	}
	return stores
}

func roleMailStore(n RoleMailStream) Store {
	return Store{
		Stream: &nats.StreamConfig{
			Name:                 n.Name(),
			Subjects:             []string{n.Prefix() + ">"},
			MaxMsgsPerSubject:    1,
			MaxBytes:             4_957 << 20,
			Discard:              nats.DiscardNew,
			DiscardNewPerSubject: true,
			Storage:              nats.FileStorage,
			Replicas:             3,
			Duplicates:           2 * time.Minute,
			AllowDirect:          true,
			Metadata:             n.Metadata(),
		},
		Source: "internal/rolemailbox/jsstore (Check) refuses other settings; the byte limit is twice what the stream takes with all of its mail unread, 962,500 messages of 2,700 B at ten times today's load (dispatch://INFRA-7052/comment/f012f81e-d5a3-46bf-9526-285eead96c35, dispatch://INFRA-7052/spec#b-storage-bytes)",
	}
}
