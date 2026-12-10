package topology

import "github.com/nats-io/nats.go"

// rowsINFRA3862 are INFRA-3862's rows: the private projects bucket.
func rowsINFRA3862() []Store {
	return []Store{
		{
			Bucket: &nats.KeyValueConfig{
				Bucket:   PrivateProjectsBucket,
				History:  1,
				MaxBytes: floorMaxBytes,
				Storage:  nats.FileStorage,
				Replicas: 3,
			},
			Owner:     "INFRA-3862",
			Writer:    "Dispatch, through the auth service's grant alone",
			WriteRule: "one key per private project, its value the project's repositories; the key exists exactly while the project is private",
			Source:    "internal/bus.PrivateProjectsBucket; no production readings, so the 64 MiB floor",
		},
	}
}
