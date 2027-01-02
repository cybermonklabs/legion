package topology

import (
	"time"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

func mailboxes() Store {
	const sessions = native.SessionMailboxPrefix + ">"
	return Store{
		Stream: &nats.StreamConfig{
			Name:       native.MailboxStream,
			Subjects:   []string{sessions},
			Retention:  nats.LimitsPolicy,
			MaxBytes:   20_000_000_000,
			Discard:    nats.DiscardNew,
			MaxAge:     72 * time.Hour,
			Storage:    nats.FileStorage,
			Replicas:   3,
			Duplicates: 2 * time.Minute,
			RePublish:  &nats.RePublish{Source: sessions, Destination: native.SessionLivePrefix + ">"},
		},
		Consumers: []Consumer{CatchupOldMail()},
		Source:    "dispatch://INFRA-7052/comment/eed906e2-d375-4f2a-afce-ce2c0ca62f4f: session mail alone, for 72 hours; no copy carries a message id, so the duplicate window is the server's default. The byte limit is at least twice the copies of one session in ten at ten times today's load, which take 9,000,000,000 B (dispatch://INFRA-7053/comment/fac743b7-a474-4146-9389-6103e84be18d), and is raised before more sessions move (dispatch://INFRA-7052/spec#b-storage-bytes, R1)",
	}
}
