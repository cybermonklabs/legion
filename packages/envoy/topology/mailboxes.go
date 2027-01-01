package topology

import (
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/listenerwire/native"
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
			Replicas:   Replicas,
			Duplicates: 2 * time.Minute,
			RePublish:  &nats.RePublish{Source: sessions, Destination: native.SessionLivePrefix + ">"},
		},
		Consumers: []Consumer{CatchupOldMail()},
		Reserved:  true,
		Writer:    "fan-out",
		WriteRule: "one message for each session copy, each conditional on the session's last copy; a message leaves only by the 72-hour age, since the stream takes no Nats-TTL and nobody deletes one; a full stream refuses a new one (discard new)",
		BackedUp:  true,
		Sizing:    mailboxSizing(),
		Subjects: &Number{
			Value:  "85220",
			Source: "dispatch://INFRA-7052/spec, \"Behavioral contract of the shared stream rows\": one subject for each session with a copy less than 72 hours old, also after the session ended, 8,522 today, at ten times",
		},
		Source: "dispatch://INFRA-7052/comment/eed906e2-d375-4f2a-afce-ce2c0ca62f4f: session mail alone, a 72-hour age, no per-message TTL, no denied purge, no atomic batch, no message-count or message-size limit; no copy carries a message id, so the duplicate window is the server's default, 2 minutes; the republish of the session copies to envoy.live.session.>; direct reads off",
	}
}
