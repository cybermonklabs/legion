package topology

import "github.com/nats-io/nats.go"

// SenderBudgetFixedSettings declares SenderBudgetBucket without capacity, as the stream its bucket is:
// the stream nats.go makes for a bucket of one version per key with no age limit (bucketStream), and
// allowing a TTL on each message. Each write of a sender's record carries a TTL of one refill time
// (internal/senderbudget), so the bucket needs no age limit of its own. It places no delete marker
// when a TTL runs out, so an expired key reads as one never written.
//
// nats.go's bucket configuration allows the TTLs only beside those markers, so the store is created as
// this stream and a client opens the bucket on it by name. It is not a row of Declared: its byte limit
// is capacity sized from the senders that write within one refill time, an input not yet measured, so
// production provisions none of it until the table's owner adds a row derived from this value. Each
// call returns fresh values, which a caller may change.
func SenderBudgetFixedSettings() Store {
	budget := bucketStream(&nats.KeyValueConfig{
		Bucket:   SenderBudgetBucket,
		History:  1,
		Storage:  nats.FileStorage,
		Replicas: 3,
	})
	budget.AllowMsgTTL = true
	return Store{
		Stream: &budget,
		Owner:  "dispatch://INFRA-8632",
		Source: "dispatch://INFRA-8632/spec#b-catchup-budget (R4: one compare-and-set record per sender, each write with a per-message TTL of one refill time, in a bucket that allows message TTLs and places no delete marker); capacity is the provisioning table's row, from dispatch://INFRA-7052/spec#b-storage-bytes",
	}
}
