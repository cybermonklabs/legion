package topology

import (
	"time"

	"github.com/nats-io/nats.go"
)

// rowsINFRA557 are INFRA-557's rows: the listener state and last-seen buckets, which production
// holds no readings of, so each takes the 64 MiB floor.
func rowsINFRA557() []Store {
	return []Store{
		{
			Bucket: &nats.KeyValueConfig{
				Bucket:   ListenerStateBucket,
				History:  1,
				TTL:      20 * time.Minute,
				MaxBytes: floorMaxBytes,
				Storage:  nats.FileStorage,
				Replicas: 3,
			},
			Owner:     "INFRA-557",
			Writer:    "each machine's listener pods (internal/bus)",
			WriteRule: "a machine's delivery lease (ListenerLeaseKey), its stopping pods' clean-hand-back marks and its delivery ledger, each expiring with the bucket's TTL",
			Source:    "cybermonklabs/legion#2404 at 27931d48, cmd/listener/lease_bucket.go, ensureAgedBucket and listenerStateMaxAge",
		},
		{
			Bucket: &nats.KeyValueConfig{
				Bucket:   LastSeenBucket,
				History:  1,
				TTL:      4 * time.Hour,
				MaxBytes: floorMaxBytes,
				Storage:  nats.FileStorage,
				Replicas: 3,
			},
			Owner:     "INFRA-557",
			Writer:    "every listener pod of the fleet (internal/bus)",
			WriteRule: "one seen.<session token> key per session, outliving the session's 4-hour last-seen window",
			Source:    "internal/bus.LastSeenBucket: 4 hours at the listener's default session settings",
		},
	}
}
