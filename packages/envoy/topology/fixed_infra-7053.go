package topology

import (
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/listenerwire/native"
)

// MailboxFixedSettings declares ENVOY_MAILBOXES without capacity. It is not a row of Declared: its
// owner must supply capacity before adding a row derived from this value. Each call returns
// independently mutable settings.
func MailboxFixedSettings() Store {
	return Store{
		Stream: &nats.StreamConfig{
			Name:        "ENVOY_MAILBOXES",
			Subjects:    []string{"notifications.envoy.mailbox.>"},
			Retention:   nats.LimitsPolicy,
			Discard:     nats.DiscardNew,
			Storage:     nats.FileStorage,
			Replicas:    3,
			Duplicates:  72 * time.Hour,
			AllowMsgTTL: true,
			DenyPurge:   true,
			RePublish: &nats.RePublish{
				Source:      "notifications.envoy.mailbox.session.>",
				Destination: "envoy.live.session.>",
			},
		},
		AllowAtomic: true,
		Owner:       "INFRA-7053",
		Source:      "dispatch://INFRA-7053/spec v39 (Shared identities/subjects, Fan-out storage and recovery, Role mail); dispatch://INFRA-7052/artifact/plan-md@v129 Decision 76; duplicate window, direct reads, purge and backup from dispatch://INFRA-7053/comment/1b2b81a3-51de-4b23-91b5-35a44c74c8a8",
	}
}

// TransfersFixedSettings declares envoy_transfers without byte or value-size capacity. It stays
// outside Declared until its owner supplies capacity in a row derived from it. Each call returns
// independently mutable settings.
func TransfersFixedSettings() Store {
	return Store{
		Bucket: &nats.KeyValueConfig{
			Bucket:   "envoy_transfers",
			History:  1,
			Storage:  nats.FileStorage,
			Replicas: 3,
		},
		Owner:  "INFRA-7053",
		Source: "dispatch://INFRA-7053/spec v39 (Cohorts and rollback); dispatch://INFRA-7052/artifact/plan-md@v129 Decision 76; backup from dispatch://INFRA-7053/comment/1b2b81a3-51de-4b23-91b5-35a44c74c8a8",
	}
}

// PresenceFixedSettings declares native.PresenceBucket without capacity: one version of each key
// on file storage at three replicas, the facts its readers rely on. It is not a row of Declared:
// its byte limit is capacity sized from the presence records of the live sessions at the presence
// codec's encoded maximum, inputs not yet measured, so production provisions none of it until the
// provisioning table's owner adds a row derived from this value. Each call returns fresh values,
// which a caller may change.
func PresenceFixedSettings() Store {
	return Store{
		Bucket: &nats.KeyValueConfig{
			Bucket:   native.PresenceBucket,
			History:  1,
			Storage:  nats.FileStorage,
			Replicas: 3,
		},
		Owner:  "INFRA-7053",
		Source: "dispatch://INFRA-7053/spec v38, Presence, positions and the legacy bridge (the presence bucket in the store account: file storage, three replicas, one history); capacity is the provisioning table's row, from dispatch://INFRA-7052/spec#b-storage-bytes",
	}
}
