package topology

import "github.com/nats-io/nats.go"

// CatchupOldMailDurable is the read service's one reader of old mail, on native.MailboxStream.
const CatchupOldMailDurable = "catchup-old-mail"

// CatchupOldMail declares that reader, which the row of native.MailboxStream carries: the read service resets it, pulls
// from it and moves its lead, and never makes it.
//
// It has no filter, since a filter would search the whole store for each copy, and no acknowledgements, since a copy that
// is lost on its way is read again by its number. Its state is three copies in memory, so each of the three servers can
// lead it and read its own copy of the mailboxes.
func CatchupOldMail() Consumer {
	return Consumer{
		Config: nats.ConsumerConfig{
			Durable:       CatchupOldMailDurable,
			DeliverPolicy: nats.DeliverAllPolicy,
			AckPolicy:     nats.AckNonePolicy,
			ReplayPolicy:  nats.ReplayInstantPolicy,
			Replicas:      3,
			MemoryStorage: true,
		},
		Owner:  "dispatch://INFRA-8632",
		Source: "dispatch://INFRA-7053/comment/7c4b8ba4-e83a-4f57-8dbb-9b5a06ec6f78",
	}
}
