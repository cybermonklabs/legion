package topology

import "github.com/nats-io/nats.go"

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
			Source:    "INFRA-4015's held commands; no production readings, so the 64 MiB floor",
		},
	}
}
