package topology

import "github.com/nats-io/nats.go"

// consumerNamesBranch is the branch whose consumernames package writes SessionConsumersBucket.
const consumerNamesBranch = "cybermonklabs/legion#6660 at 9d33d659"

// sessionConsumersSizing is SessionConsumersBucket's input: one selection record per session id
// and the sentinel envoy.bucket, which the bucket keeps for good, so no finite bound on its keys is
// known; and the hold barrier.
func sessionConsumersSizing() *Sizing {
	return &Sizing{
		Terms: []Term{
			{
				What:    "selection records and the sentinel",
				Size:    Number{Owed: "INFRA-4015: a bound on a selection record's bytes. Its retired and abandoned lists keep each replaced name until a cleanup drops it, and no code bounds them (" + consumerNamesBranch + ", consumernames/README.md, \"The record\")"},
				Count:   &Number{Owed: "INFRA-4015: a finite bound on the keys. One selection record per session id and the sentinel envoy.bucket are kept for good, with no age and no delete (" + consumerNamesBranch + ", consumernames/kv.go SessionBucketConfig: \"kept for good (no age, no size limit)\"; consumernames/README.md: \"A record is never deleted and never expires\")"},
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
			Owner:     "INFRA-4015",
			Writer:    "the operator alone, inside a writer hold (envoy-infra consumer-names)",
			WriteRule: "one key per listener session holding its consumer name on the notification stream",
			BackedUp:  true,
			Source:    "INFRA-4015's held commands; the byte limit is Sizing's, and the 64 MiB floor while its keys have no finite bound",
			Sizing:    sessionConsumersSizing(),
		},
	}
}
